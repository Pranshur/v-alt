package nas

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
	"vault/statefile"

	"vault/helpers"
	"vault/install"
	"vault/media"
)

// The nightly backup: everything on the NAS copied onto the backup drive, as plain files any computer can open,
// changed and new files only after the first time. What a night's copy would delete or overwrite is moved aside
// into a dated folder on the backup drive and kept for a month, so a mistake on the NAS can still be undone from
// the backup for a while after the next copy. Run as root by vault-backup.timer, or when asked from the NAS page.

// BackupMount is where the backup drive is mounted; BackupMounted says whether it is (tests point both elsewhere).
var (
	BackupMount   = "/srv/vault-backup"
	BackupMounted = func() bool { return helpers.IsMounted(BackupMount) }
)

const (
	BackupFile = "backup.json"
	BackupDir  = "V-alt backup" // on the backup drive
	backupKeep = 30 * 24 * time.Hour
)

type backupState struct {
	State    string  `json:"state"` // "not-set-up", "waiting" (no copy yet), "running", "ok", "failed"
	Drive    string  `json:"drive,omitempty"`
	Started  int64   `json:"started,omitempty"`
	Last     int64   `json:"last,omitempty"` // when the last complete copy finished
	Took     int64   `json:"took,omitempty"` // seconds
	Copied   int64   `json:"copied,omitempty"`
	Skipped  int     `json:"skipped,omitempty"` // files the drive wouldn't take (names it can't hold, say)
	Done     float64 `json:"done,omitempty"`
	Error    string  `json:"error,omitempty"`
	Size     int64   `json:"size,omitempty"` // the backup drive's room, as of the last copy
	Free     int64   `json:"free,omitempty"`
	Previous int64   `json:"previous,omitempty"` // the copy before, when this one is running or failed
	// The last check of every file on the backup against the NAS, and how many it found wrong and copied again.
	Verified int64  `json:"verified,omitempty"`
	Repaired int    `json:"repaired,omitempty"`
	Checking bool   `json:"checking,omitempty"`
	CheckErr string `json:"checkError,omitempty"`
}

func LoadBackupState(state string) backupState {
	st := backupState{State: "not-set-up"}
	helpers.ReadJSONFile(filepath.Join(state, BackupFile), &st)
	return st
}

var (
	reProgress = regexp.MustCompile(`\s(\d{1,3})%\s`)
	reCopied   = regexp.MustCompile(`Total transferred file size: ([\d,]+)`)
)

func RunBackup(args []string) {
	fl := flag.NewFlagSet("backup", flag.ExitOnError)
	state := fl.String("state", install.State, "V-alt's state folder")
	root := fl.String("root", install.Root, "the storage drive")
	units := fl.String("units", install.Units, "where the drives' mount units are")
	_ = fl.Parse(args)
	n := &NetRoot{state: *state, root: *root, units: *units}
	if st, err := os.Stat(*state); err == nil {
		n.uid, n.gid = statOwner(st)
	}
	var drive *NetDrive
	for _, d := range LoadNetDrives(*state) {
		if d.Backup {
			drive = &d
			break
		}
	}
	prev := LoadBackupState(*state)
	if drive == nil {
		n.write(BackupFile, backupState{State: "not-set-up"})
		return
	}
	// The timer runs this every five minutes; it copies only when the chosen schedule says a copy is due, or when one
	// was asked for from the app.
	sched := LoadSchedule(*state)
	asked := takeFlag(*state, backupNowFile)
	verify := takeFlag(*state, VerifyNextFile) || sched.due(prev.Verified, sched.Check, *sched.CheckAt, sched.CheckMin)
	if !asked && !verify && !sched.due(prev.Last, sched.Files, sched.FilesAt, sched.FilesMin) {
		return
	}
	st := backupState{State: "running", Drive: drive.Name, Started: time.Now().Unix(), Last: prev.Last, Previous: prev.Last, Verified: prev.Verified, Repaired: prev.Repaired}
	fail := func(msg string) {
		st.State, st.Error, st.Done = "failed", msg, 0
		n.write(BackupFile, st)
		log.Printf("backup: %s", msg)
	}
	if !helpers.IsMounted(*root) {
		fail("The NAS's own drive isn't connected.")
		return
	}
	if !helpers.IsMounted(BackupMount) {
		_ = Systemctl("restart", n.unitName(*drive))
	}
	if !helpers.IsMounted(BackupMount) {
		fail("The backup drive can't be reached. Check that it's plugged into the router and the router is on.")
		return
	}
	n.write(BackupFile, st)
	dest := filepath.Join(BackupMount, BackupDir)
	aside := filepath.Join(dest, "Replaced or deleted", time.Now().Format("2006-01-02 1504"))
	_ = os.MkdirAll(filepath.Join(dest, "Files"), 0o755)

	leave := BackupLeaveOut(*root, *state)
	copied, skipped, err := backupCopy(*root, *state, dest, aside, leave, func(done float64) { st.Done = done; n.write(BackupFile, st) })
	if err != nil {
		fail(err.Error())
		return
	}
	if verify {
		// Every file read on both sides and compared by content: anything on the backup that no longer matches the
		// NAS (a bad sector, a file damaged in copying) is copied again.
		st.Checking, st.Done = true, 0
		n.write(BackupFile, st)
		repaired, err := backupVerify(*root, dest, aside, leave, func(done float64) { st.Done = done; n.write(BackupFile, st) })
		st.Checking = false
		if err != nil {
			st.CheckErr = err.Error()
		} else {
			st.Verified, st.Repaired, st.CheckErr = time.Now().Unix(), repaired, ""
		}
	}
	pruneAside(filepath.Join(dest, "Replaced or deleted"))
	now := time.Now()
	st.State, st.Done, st.Last, st.Took, st.Copied, st.Error, st.Previous, st.Skipped = "ok", 0, now.Unix(), now.Unix()-st.Started, copied, "", 0, skipped
	var fs statfsResult
	if statfsInto(BackupMount, &fs) {
		st.Size, st.Free = fs.size, fs.free
	}
	n.write(BackupFile, st)
}

// backupCopy copies Vault's settings and then the drive into dest, what it replaces or deletes going to aside. It
// says how much was copied and how many files couldn't be; an error is put for the NAS page.
func backupCopy(root, state, dest, aside string, leaveOut []string, progress func(float64)) (int64, int, error) {
	_ = os.MkdirAll(filepath.Join(dest, "Files"), 0o755)
	// Vault's own settings and people first: small, and what's needed to set a new NAS up as this one was.
	_ = exec.Command("rsync", "-rt", "--modify-window=2", "--delete", "--exclude=/subcache/", state+"/", filepath.Join(dest, "V-alt settings")+"/").Run()

	copied, errs, err := rsyncFiles([]string{"--delete", "--delete-excluded"}, root, dest, aside, leaveOut, progress, reCopied)
	switch {
	case errors.Is(err, errNotStarted):
		return 0, 0, errors.New("The backup couldn't start.")
	case err == nil:
		return copied, 0, nil
	case strings.Contains(errs, "No space left"):
		return 0, 0, errors.New("The backup drive is full. Use a bigger drive, or free some room on it.")
	case partly(err):
		// Some files couldn't be copied (a name the drive can't hold) or vanished while copying: the rest is done.
		log.Printf("backup: partly: %s", helpers.Tail(errs, 2000))
		return copied, max(1, strings.Count(errs, "failed:")), nil
	default:
		log.Printf("backup: %v: %s", err, helpers.Tail(errs, 2000))
		return 0, 0, errors.New("The copy stopped part way. It's tried again tonight, or you can start it now.")
	}
}

var errNotStarted = errors.New("rsync didn't start")

// rsyncFiles copies the NAS's files to the backup's Files folder (as the backup's own copy, with what it replaces
// set aside), reporting progress, and says the number count matches in rsync's summary, and what it said went wrong.
func rsyncFiles(extra []string, root, dest, aside string, leaveOut []string, progress func(float64), count *regexp.Regexp) (int64, string, error) {
	args := append([]string{"-n", "15", "rsync", "-rt", "--modify-window=2", "--one-file-system", "--backup", "--backup-dir=" + aside,
		"--no-inc-recursive", "--info=progress2", "--stats", "--exclude=.vault-speed-test"}, extra...)
	for _, p := range leaveOut {
		args = append(args, "--exclude=/"+strings.Trim(p, "/")+"/")
	}
	cmd := exec.Command("nice", append(args, root+"/", filepath.Join(dest, "Files")+"/")...)
	out, err := cmd.StdoutPipe()
	var errs bytes.Buffer
	cmd.Stderr = &errs
	if err != nil || cmd.Start() != nil {
		return 0, "", errNotStarted
	}
	var n int64
	sc := bufio.NewScanner(out)
	sc.Split(helpers.ScanLinesOrCR)
	last := time.Time{}
	for sc.Scan() {
		line := sc.Text()
		if m := reProgress.FindStringSubmatch(" " + line + " "); m != nil && time.Since(last) > 10*time.Second {
			if p, err := strconv.Atoi(m[1]); err == nil {
				progress(float64(p) / 100)
				last = time.Now()
			}
		}
		if m := count.FindStringSubmatch(line); m != nil {
			n, _ = strconv.ParseInt(strings.ReplaceAll(m[1], ",", ""), 10, 64)
		}
	}
	err = cmd.Wait()
	return n, errs.String(), err
}

// partly says rsync finished all it could: some files couldn't be copied, or vanished while copying.
func partly(err error) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) && (exit.ExitCode() == 23 || exit.ExitCode() == 24)
}

// How often each backup runs: "daily", "weekly" or "monthly", chosen on the Backup page.
type BackupSchedule struct {
	Files    string `json:"files"`   // the NAS's files onto the backup drive
	System   string `json:"system"`  // the Pi's SD card
	Check    string `json:"check"`   // every file compared with the NAS, after a copy
	FilesAt  int    `json:"filesAt"` // the hour each runs at, in the owner's time zone
	SystemAt int    `json:"systemAt"`
	CheckAt  *int   `json:"checkAt,omitempty"` // the check's own hour; unset, it runs with the files
	// The minutes past each hour, in steps of five.
	FilesMin  int    `json:"filesMin"`
	SystemMin int    `json:"systemMin"`
	CheckMin  int    `json:"checkMin"`
	Zone      string `json:"zone"` // the owner's time zone, as their browser names it
}

const (
	ScheduleFile  = "backup-schedule.json"
	backupNowFile = "backup-now" // asks the next backup Run to copy whatever the schedule says
)

func LoadSchedule(state string) BackupSchedule {
	sc := BackupSchedule{Files: "daily", System: "weekly", Check: "monthly", FilesAt: 3, SystemAt: 4, Zone: "Local"} // the Pi's own time zone until the owner's device says theirs
	helpers.ReadJSONFile(filepath.Join(state, ScheduleFile), &sc)
	for _, p := range []*string{&sc.Files, &sc.System, &sc.Check} {
		if SchedulePeriod[*p] == 0 {
			*p = "weekly"
		}
	}
	for _, h := range []*int{&sc.FilesAt, &sc.SystemAt} {
		if *h < 0 || *h > 23 {
			*h = 3
		}
	}
	if sc.CheckAt == nil || *sc.CheckAt < 0 || *sc.CheckAt > 23 {
		h := sc.FilesAt
		sc.CheckAt = &h
	}
	for _, m := range []*int{&sc.FilesMin, &sc.SystemMin, &sc.CheckMin} {
		if *m < 0 || *m > 59 {
			*m = 0
		}
	}
	return sc
}

func (sc BackupSchedule) zone() *time.Location {
	if loc, err := time.LoadLocation(sc.Zone); err == nil {
		return loc
	}
	return time.Local
}

// nextRun is when a job last done at last runs next: at its hour, once its period has gone by. Half a day's
// slack lets a daily job that ran late come back to its hour the next day.
func (sc BackupSchedule) NextRun(last int64, every string, hour, minute int, now time.Time) time.Time {
	loc := sc.zone()
	from := now.Add(-24 * time.Hour)
	if last > 0 {
		from = time.Unix(last, 0).Add(SchedulePeriod[every] - 12*time.Hour)
	}
	from = from.In(loc)
	slot := time.Date(from.Year(), from.Month(), from.Day(), hour, minute, 0, 0, loc)
	if slot.Before(from) {
		slot = slot.AddDate(0, 0, 1)
	}
	return slot
}

func (sc BackupSchedule) due(last int64, every string, hour, minute int) bool {
	return !time.Now().Before(sc.NextRun(last, every, hour, minute, time.Now()))
}

var SchedulePeriod = map[string]time.Duration{"daily": 24 * time.Hour, "weekly": 7 * 24 * time.Hour, "monthly": 30 * 24 * time.Hour}

// takeFlag says whether a one-off request file is there, removing it.
func takeFlag(state, name string) bool {
	if _, err := os.Stat(filepath.Join(state, name)); err != nil {
		return false
	}
	_ = os.Remove(filepath.Join(state, name))
	return true
}

// startBackupNow runs a backup now, whatever the schedule says.
func startBackupNow(state string) error {
	_ = os.WriteFile(filepath.Join(state, backupNowFile), nil, 0o644)
	return Systemctl("start", "--no-block", "vault-backup.service")
}

// BackupLeaveOut is what the backup passes over: the film and series library, where downloads land (they can be
// downloaded again, and would fill the backup drive), Vault's caches and bin, and the space of anyone the owner left out.
func BackupLeaveOut(root, state string) []string {
	out := []string{media.MoviesDir, media.ShowsDir, ".vault/thumbs", ".vault/tmp", ".vault/incomplete", ".vault/trash", "lost+found"}
	// People the owner left out of the backup, as they're kept in users.json.
	users, _ := statefile.UsersFile(state).Load()
	for _, m := range users.Members {
		if m.NoBackup {
			out = append(out, helpers.SpaceOf(m.ID))
		}
	}
	return out
}

var reTransferred = regexp.MustCompile(`Number of regular files transferred: ([\d,]+)`)

// backupVerify compares every file on the backup with the NAS by content, copying again any that differ, and
// says how many did.
func backupVerify(root, dest, aside string, leaveOut []string, progress func(float64)) (int, error) {
	repaired, errs, err := rsyncFiles([]string{"--checksum"}, root, dest, aside, leaveOut, progress, reTransferred)
	if errors.Is(err, errNotStarted) {
		return 0, errors.New("The check couldn't start.")
	}
	if err != nil && !partly(err) {
		log.Printf("backup: check: %v: %s", err, helpers.Tail(errs, 2000))
		return 0, errors.New("The check stopped part way. It's tried again next month, or you can start it now.")
	}
	return int(repaired), nil
}

// pruneAside removes what was set aside more than a month ago.
func pruneAside(dir string) {
	items, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, it := range items {
		t, err := time.ParseInLocation("2006-01-02 1504", it.Name(), time.Local)
		if err == nil && time.Since(t) > backupKeep {
			_ = os.RemoveAll(filepath.Join(dir, it.Name()))
		}
	}
}

// backupAlert is what the NAS page warns of: a backup that failed, or hasn't finished one for a while.
func backupAlert(raw []byte, now time.Time) (title, detail string) {
	var st backupState
	if json.Unmarshal(raw, &st) != nil {
		return "", ""
	}
	switch {
	case st.State == "failed":
		return "Backup didn't finish", st.Error
	case (st.State == "ok" || st.State == "running") && st.Last > 0 && now.Sub(time.Unix(st.Last, 0)) > 3*24*time.Hour:
		return "Backup is out of date", fmt.Sprintf("The last complete copy was %d days ago.", int(now.Sub(time.Unix(st.Last, 0)).Hours()/24))
	}
	return "", ""
}

func statOwner(st os.FileInfo) (int, int) {
	sys := st.Sys().(*syscall.Stat_t)
	return int(sys.Uid), int(sys.Gid)
}

type statfsResult struct{ size, free int64 }

func statfsInto(p string, r *statfsResult) bool {
	var st syscall.Statfs_t
	if syscall.Statfs(p, &st) != nil {
		return false
	}
	r.size, r.free = int64(st.Blocks)*int64(st.Bsize), int64(st.Bavail)*int64(st.Bsize)
	return true
}

// What the backup covers, for the NAS page: every folder at the top of the NAS and every person's space, each on
// the backup or left out (and why), and the files added or changed since the last complete copy, which the next
// one takes.
type BackupArea struct {
	Path    string `json:"path"`
	Name    string `json:"name"`
	Kind    string `json:"kind"` // "folder", "person", "media", "drive", "files"
	In      bool   `json:"in"`
	Why     string `json:"why,omitempty"`
	Size    int64  `json:"size"`
	Waiting int    `json:"waiting,omitempty"` // files changed since the last copy
}

type BackupWaiting struct {
	Path  string `json:"path"`
	Name  string `json:"name"`
	Size  int64  `json:"size"`
	MTime int64  `json:"mtime"`
}
