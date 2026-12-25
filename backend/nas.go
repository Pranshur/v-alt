package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// The NAS page's requests: backups, network drives and health, answered from what the nas package keeps.

func (s *server) handleBackupStatus(w http.ResponseWriter, r *http.Request) error {
	st := LoadBackupState(s.cfg.state)
	// While a copy runs, what it's copying is what changed since the one before.
	since := st.Last
	if st.State == "running" || st.State == "failed" {
		since = st.Previous
	}
	leaveOut := map[string]string{MoviesDir: "Can be downloaded again", ShowsDir: "Can be downloaded again"}
	for _, p := range BackupLeaveOut(s.cfg.root, s.cfg.state) {
		if _, ok := leaveOut[p]; !ok && !strings.HasPrefix(p, ".vault") && p != "lost+found" && !strings.HasPrefix(p, usersDir+"/") {
			leaveOut[p] = "Downloads, which can be fetched again"
		}
	}
	names := map[string]member{}
	for _, m := range loadMembers(s.cfg.state) {
		names[m.ID] = m
	}
	var areas []BackupArea
	var waiting []BackupWaiting
	waitingTotal, waitingBytes := 0, int64(0)
	// walk sizes one area, and notes what's changed since the last copy in an area that's backed up.
	walk := func(a *BackupArea) {
		_ = fs.WalkDir(s.root.FS(), a.Path, func(p string, d fs.DirEntry, err error) error {
			if err != nil || r.Context().Err() != nil {
				return fs.SkipDir
			}
			if d.IsDir() && p != a.Path && strings.HasPrefix(d.Name(), ".vault") {
				return fs.SkipDir
			}
			if !d.Type().IsRegular() {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return nil
			}
			a.Size += info.Size()
			if a.In && info.ModTime().Unix() > since {
				a.Waiting++
				waitingTotal++
				waitingBytes += info.Size()
				// A person's files are theirs: counted and sized here, never named.
				if a.Kind != "person" {
					waiting = append(waiting, BackupWaiting{Path: p, Name: d.Name(), Size: info.Size(), MTime: info.ModTime().Unix()})
				}
			}
			return nil
		})
	}
	f, err := OpenRead(s.root, ".")
	if err != nil {
		return err
	}
	items, _ := f.ReadDir(-1)
	f.Close()
	loose := BackupArea{Path: ".", Name: "Files at the top of the NAS", Kind: "files", In: true}
	for _, it := range items {
		n := it.Name()
		switch {
		case !it.IsDir():
			if VisibleName(n) {
				if info, err := it.Info(); err == nil {
					loose.Size += info.Size()
					if info.ModTime().Unix() > since {
						loose.Waiting++
						waitingTotal++
						waitingBytes += info.Size()
						waiting = append(waiting, BackupWaiting{Path: n, Name: n, Size: info.Size(), MTime: info.ModTime().Unix()})
					}
				}
			}
		case n == usersDir:
			sub, err := OpenRead(s.root, n)
			if err != nil {
				continue
			}
			people, _ := sub.ReadDir(-1)
			sub.Close()
			for _, p := range people {
				m, ok := names[p.Name()]
				if !p.IsDir() || !ok {
					continue
				}
				a := BackupArea{Path: SpaceOf(m.ID), Name: m.Name, Kind: "person", In: !m.NoBackup}
				if m.NoBackup {
					a.Why = "Switched off in People"
				}
				walk(&a)
				areas = append(areas, a)
			}
		case s.netDriveFolder(n):
			areas = append(areas, BackupArea{Path: n, Name: n, Kind: "drive", Why: "A network drive, not part of this NAS's own drive"})
		case leaveOut[n] != "":
			a := BackupArea{Path: n, Name: map[string]string{MoviesDir: "Films", ShowsDir: "Series"}[n], Kind: "media", Why: leaveOut[n]}
			if a.Name == "" {
				a.Name = n
			}
			walk(&a)
			areas = append(areas, a)
		case VisibleName(n):
			a := BackupArea{Path: n, Name: n, Kind: "folder", In: true}
			walk(&a)
			areas = append(areas, a)
		}
	}
	if loose.Size > 0 {
		areas = append(areas, loose)
	}
	sort.SliceStable(areas, func(i, j int) bool {
		if areas[i].In != areas[j].In {
			return areas[i].In
		}
		return areas[i].Size > areas[j].Size
	})
	sort.Slice(waiting, func(i, j int) bool { return waiting[i].MTime > waiting[j].MTime })
	if len(waiting) > 200 {
		waiting = waiting[:200]
	}
	WriteJSON(w, map[string]any{"backup": st, "since": since, "areas": areas, "waiting": waiting, "waitingCount": waitingTotal, "waitingBytes": waitingBytes})
	return nil
}

// netDriveFolder says whether a top-level folder is a network drive. Walks over the whole NAS (the index behind the
// Gallery and Search) pass these by: they're read at the router's pace, often a few MB/s, and a drive with tens of
// thousands of files would keep the Gallery waiting for minutes. They're opened in Files like any folder.
func (s *server) netDriveFolder(p string) bool {
	if strings.Contains(p, "/") {
		return false
	}
	s.netMu.Lock()
	defer s.netMu.Unlock()
	if time.Since(s.netAt) > 30*time.Second {
		s.netDown = map[string]bool{}
		for _, d := range LoadNetDrives(s.cfg.state) {
			if !d.Backup {
				s.netDown[d.Name] = true
			}
		}
		s.netAt = time.Now()
	}
	return s.netDown[p]
}

func (s *server) handleNetDrives(w http.ResponseWriter, r *http.Request) error {
	out := map[string]any{"drives": LoadNetDrives(s.cfg.state), "suggest": Gateway(), "backup": LoadBackupState(s.cfg.state)}
	if id := r.URL.Query().Get("request"); id != "" {
		var res NetResult
		if ReadJSONFile(filepath.Join(s.cfg.state, NetResultFile), &res) && res.ID == id {
			out["result"] = res
		} else if b, err := os.ReadFile(filepath.Join(s.cfg.state, NetRequestFile)); err == nil && bytes.Contains(b, []byte(`"`+id+`"`)) {
			out["pending"] = true
		}
	}
	WriteJSON(w, out)
	return nil
}

// handleNetDriveAsk passes one request to the root side, checked first so nothing odd reaches a mount.
func (s *server) handleNetDriveAsk(w http.ResponseWriter, r *http.Request) error {
	var req NetRequest
	if err := ReadJSON(r, &req); err != nil {
		return err
	}
	bad := func(msg string) error { return httpError{Code: http.StatusBadRequest, Msg: msg} }
	drives := LoadNetDrives(s.cfg.state)
	switch req.Action {
	case "look", "add":
		if req.Action == "add" && req.Backup {
			if slices.ContainsFunc(drives, func(d NetDrive) bool { return d.Backup }) {
				return bad("There's a backup drive already. Disconnect it first to use another.")
			}
		}
		req.Host = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(req.Host, `\\`), "//"))
		if !ReHost.MatchString(req.Host) {
			return bad("That address isn't right. It's usually the router's, like 192.168.1.1.")
		}
		if strings.ContainsAny(req.User+req.Password, "\n\r\x00") || len(req.User) > 64 || len(req.Password) > 128 || strings.ContainsAny(req.User, ",=") {
			return bad("That username or password can't be used.")
		}
		if req.Action == "look" {
			break
		}
		if req.Share == "" || strings.ContainsAny(req.Share, "/\\\n\r\x00,") || len(req.Share) > 80 {
			return bad("Pick one of the drives found.")
		}
		req.Name = strings.TrimSpace(req.Name)
		if err := validName(req.Name); err != nil || !VisibleName(req.Name) || strings.ContainsAny(req.Name, `\,`) || len(req.Name) > 60 {
			return bad("That name can't be used for a folder.")
		}
		if Dirs[req.Name] != "" || req.Name == "Shared" || req.Name == usersDir {
			return bad("That name is taken.")
		}
		if s.root == nil && !req.Backup {
			return bad("Plug the NAS's own drive back in first: the network drive goes in its folders.")
		}
		if s.root == nil {
			// A backup drive isn't in the NAS's folders.
		} else if st, err := s.root.Lstat(req.Name); err == nil && !req.Backup && (!st.IsDir() || !EmptyDir(s.root, req.Name)) {
			return bad("There's already a folder called " + req.Name + ". Pick another name.")
		}
		for _, d := range drives {
			if strings.EqualFold(d.Name, req.Name) {
				return bad("There's already a network drive called " + req.Name + ".")
			}
			if strings.EqualFold(d.Host, req.Host) && strings.EqualFold(d.Share, req.Share) {
				return bad("That drive is connected already, as " + d.Name + ".")
			}
		}
	case "care":
		if !slices.Contains(CareJobs, req.Job) {
			return bad("That request wasn't understood.")
		}
		if (req.Job == "sd-backup" || req.Job == "verify") && !slices.ContainsFunc(drives, func(d NetDrive) bool { return d.Backup }) {
			return bad("Connect a backup drive first: this is copied onto it.")
		}
		req = NetRequest{Action: "care", Job: req.Job}
	case "remove", "speed", "backup-now", "erase", "use":
		i := slices.IndexFunc(drives, func(d NetDrive) bool { return d.ID == req.Drive && (req.Action != "backup-now" || d.Backup) })
		if i < 0 {
			return bad("That drive isn't connected.")
		}
		if req.Action == "use" {
			d := drives[i]
			if d.Backup == req.Backup {
				return bad("It's used that way already.")
			}
			if req.Backup && slices.ContainsFunc(drives, func(x NetDrive) bool { return x.Backup }) {
				return bad("There's a backup drive already. Switch it back to Files first.")
			}
			if !req.Backup && s.root == nil {
				return bad("Plug the NAS's own drive back in first: it shows in its folders.")
			}
			if !req.Backup {
				if st, err := s.root.Lstat(d.Name); err == nil && (!st.IsDir() || !EmptyDir(s.root, d.Name)) {
					return bad("There's already a folder called " + d.Name + " in Files. Rename it first.")
				}
			}
		}
		req = NetRequest{Action: req.Action, Drive: req.Drive, Backup: req.Backup}
	default:
		return bad("That request wasn't understood.")
	}
	// One request at a time: checked and written under the request's lock, so two asked at once can't both go in.
	req.ID, req.At = RandomID(), time.Now().Unix()
	if err := NetRequestDoc(s.cfg.state).Update(func(old *NetRequest) error {
		if old.ID != "" && time.Since(time.Unix(old.At, 0)) < NetRequestLimit {
			return httpError{Code: http.StatusConflict, Msg: "The NAS is still busy with the last network drive request. Try again in a moment."}
		}
		*old = req
		return nil
	}); err != nil {
		return err
	}
	WriteJSON(w, map[string]string{"request": req.ID})
	return nil
}

func (s *server) handleHealth(w http.ResponseWriter, r *http.Request) error {
	var health json.RawMessage = []byte("null")
	if b, err := os.ReadFile(filepath.Join(s.cfg.state, HealthFile)); err == nil && json.Valid(b) {
		health = b
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	// The last check saw the drive one way and Vault sees it the other (it was just Ejected or mounted again): that
	// reading is out of date, so a new check starts now, and the page has it in a few seconds.
	var reading Status
	if json.Unmarshal(health, &reading) == nil && reading.Drive.State != "" && (reading.Drive.State == "ok") != (s.root != nil) {
		// At most every few seconds, written in place so the path unit sees it.
		now := time.Now().Unix()
		if last := LastCheckAsked.Load(); now-last >= 8 && LastCheckAsked.CompareAndSwap(last, now) {
			log.Printf("[health] reading is out of date (drive %s); asking for a check", reading.Drive.State)
			_ = os.WriteFile(filepath.Join(s.cfg.state, "refresh"), []byte("1"), 0o644)
		}
	}
	// Whether downloads work, asked of the downloader itself: running isn't enough (another program on its port, or
	// a changed password, and Vault can't use it). And the warnings the owner has dismissed, each until it changes.
	seen := map[string]string{}
	s.readJSONFile(AlertsSeenFile, &seen)
	// With the drive out, downloads are stopped on purpose, not broken.
	downloads := ""
	if s.root != nil {
		downloads = s.downloadsState()
	}
	WriteJSON(w, map[string]any{"now": time.Now().Unix(), "storage": s.root != nil, "health": health, "downloads": downloads, "seen": seen})
	return nil
}

// handleAlertSeen dismisses a warning as it reads now; it comes back if it changes (more errors, say).
func (s *server) handleAlertSeen(w http.ResponseWriter, r *http.Request) error {
	var req struct{ Key, Detail string }
	if err := ReadJSON(r, &req); err != nil {
		return err
	}
	if req.Key == "" || len(req.Key) > 64 || len(req.Detail) > 500 {
		return errBadPath
	}
	seen := map[string]string{}
	s.readJSONFile(AlertsSeenFile, &seen)
	seen[req.Key] = req.Detail
	if err := WriteJSONFile(filepath.Join(s.cfg.state, AlertsSeenFile), seen, 0o644); err != nil {
		return err
	}
	WriteJSON(w, map[string]any{"ok": true})
	return nil
}

func (s *server) handleRefresh(w http.ResponseWriter, r *http.Request) error {
	// Written in place, not replaced: the path unit watching it reacts to a write, not to a new file put over it.
	if err := os.WriteFile(filepath.Join(s.cfg.state, "refresh"), []byte("1"), 0o644); err != nil {
		return err
	}
	WriteJSONStatus(w, http.StatusAccepted, map[string]bool{"ok": true})
	return nil
}

// netState is what the server keeps of which network drives are down, read again every half minute.
type netState struct {
	netMu   sync.Mutex
	netAt   time.Time
	netDown map[string]bool
}

// `vault health` is the one part with root access. A systemd timer runs it, it reads the hardware, and it writes a
// status file the unprivileged web app can read. It lives outside the storage drive so it can report that drive missing.

const (
	historyLen   = 288 // a day at one sample every 5 minutes
	remindEvery  = 86400
	tempWarn     = 53 // conversions keep the drive between 48 and 54°C on purpose; warm is near the top of that
	tempCritical = 55
	cpuWarn      = 80
	lowSpace     = 0.10
	keyWarnDays  = 30
	certWarnDays = 14 // Tailscale renews a month ahead, so two weeks left means renewing has failed
	// The drive stops spinning after this long with nothing read or written, which keeps it cool.
	spinDownAfter = 20 * 60
)

type alertState struct {
	Title    string `json:"title"`
	Level    string `json:"level"`
	Since    int64  `json:"since"`
	Seen     int    `json:"seen"`
	Notified int64  `json:"notified"`
	Cleared  int64  `json:"cleared,omitempty"` // when it last went away; back within QuietAfterClear, it isn't said again
}

// QuietAfterClear is how long after an alert clears that its coming back isn't announced again: a drive hovering
// around a line mustn't send a message each time it crosses it.
const QuietAfterClear = 6 * 3600

// AnnounceRecovery says whether an alert's going away is worth a message: only a serious one (the drive gone, a
// service down). A warning that passes just leaves the list.
func AnnounceRecovery(level string) bool { return level == "critical" }

// Recovered is how an alert's going away is said: a short title and a line, in plain words.
func Recovered(key, title string) (string, string) {
	switch {
	case key == "drive-hot":
		return "Drive cooled down", fmt.Sprintf("It's back under %d°C.", tempCritical)
	case key == "drive-missing":
		return "Drive connected again", "Everything on it is available."
	case key == "drive-unmounted":
		return "Drive available again", "Everything on it can be opened."
	case key == "drive-readonly", key == "sd-readonly":
		return "Writing works again", "Files can be saved and changed."
	case strings.HasPrefix(key, "service-"):
		return strings.TrimSuffix(title, " isn't running") + " is running again", ""
	}
	return "Sorted: " + strings.ToLower(title[:1]) + title[1:], ""
}

// reconcileAlerts tracks what's active and returns only what deserves a message right now.
func reconcileAlerts(st map[string]*alertState, active []Alert, now int64) []Alert {
	var out []Alert
	current := map[string]bool{}
	for i := range active {
		a := &active[i]
		current[a.Key] = true
		s := st[a.Key]
		if s == nil {
			s = &alertState{Since: now}
			st[a.Key] = s
		}
		if s.Cleared != 0 {
			// Back after clearing: a fresh start, unless it cleared only a little while ago.
			if now-s.Cleared >= QuietAfterClear {
				s.Notified, s.Seen = 0, 0
			}
			s.Since, s.Cleared = now, 0
		}
		s.Seen++
		s.Title, s.Level = a.Title, a.Level
		a.Since = s.Since
		if s.Seen < a.AfterSeen {
			continue
		}
		if s.Notified == 0 || now-s.Notified >= remindEvery {
			s.Notified = now
			out = append(out, *a)
		}
	}
	for key, s := range st {
		if current[key] {
			continue
		}
		if s.Cleared != 0 {
			if now-s.Cleared >= QuietAfterClear {
				delete(st, key)
			}
			continue
		}
		if s.Notified != 0 && AnnounceRecovery(s.Level) {
			title, detail := Recovered(key, s.Title)
			out = append(out, Alert{Key: key, Level: "resolved", Title: title, Detail: detail})
		}
		s.Cleared, s.Seen = now, 0
	}
	return out
}

type DriveStatus struct {
	State         string `json:"state"` // ok, missing or unmounted
	Asleep        bool   `json:"asleep"`
	Model         string `json:"model,omitempty"`
	Total         uint64 `json:"total"`
	Free          uint64 `json:"free"`
	TempC         *int   `json:"tempC"`
	PeakTempC     *int   `json:"peakTempC"`
	Hours         *int64 `json:"hours"`
	Reallocated   *int64 `json:"reallocated"`
	Pending       *int64 `json:"pending"`
	Uncorrectable *int64 `json:"uncorrectable"`
	CableErrors   *int64 `json:"cableErrors"`
	SmartPassed   *bool  `json:"smartPassed"`
	LastTest      string `json:"lastTest,omitempty"`
	IOErrors      int    `json:"ioErrors"`
	ReadOnly      bool   `json:"readOnly"`
	IO            uint64 `json:"io"`
	IdleSince     int64  `json:"idleSince,omitempty"`
	SleptAt       int64  `json:"sleptAt,omitempty"`
}

type PowerStatus struct {
	LowNow       bool `json:"lowNow"`
	SlowedNow    bool `json:"slowedNow"`
	LowSinceBoot bool `json:"lowSinceBoot"`
	Dips         int  `json:"dips"`
}

type ServiceStatus struct {
	Name  string `json:"name"`
	Label string `json:"label"`
	State string `json:"state"`
}

type Sample struct {
	T    int64 `json:"t"`
	Temp *int  `json:"temp"`
}

// HealthFile is where the health check leaves its last reading, for V-alt and each person's V-alt to read.
const HealthFile = "health.json"

// LoadStatus reads the health check's last reading from a state folder, and says when it was written.
func LoadStatus(state string) (Status, time.Time, bool) {
	p := filepath.Join(state, HealthFile)
	st, err := os.Stat(p)
	if err != nil {
		return Status{}, time.Time{}, false
	}
	s, ok := Doc[Status]{Path: p}.Load()
	return s, st.ModTime(), ok
}

type Status struct {
	CollectedAt int64           `json:"collectedAt"`
	UptimeSec   int64           `json:"uptimeSec"`
	Drive       DriveStatus     `json:"drive"`
	SDTotal     uint64          `json:"sdTotal"`
	SDFree      uint64          `json:"sdFree"`
	SDReadOnly  bool            `json:"sdReadOnly"`
	Power       PowerStatus     `json:"power"`
	CPUTempC    *float64        `json:"cpuTempC"`
	Load1       float64         `json:"load1"`
	CPUPct      *float64        `json:"cpuPct"`    // busy, on average since the last check
	IOWaitPct   *float64        `json:"ioWaitPct"` // waiting on the drive, likewise
	MemTotal    uint64          `json:"memTotal"`
	MemAvail    uint64          `json:"memAvail"`
	Services    []ServiceStatus `json:"services"`
	TailOnline  bool            `json:"tailOnline"`
	KeyExpiry   string          `json:"keyExpiry,omitempty"`
	CertExpiry  string          `json:"certExpiry,omitempty"` // the HTTPS certificate Tailscale keeps renewed
	Backup      json.RawMessage `json:"backup"`
	Care        json.RawMessage `json:"care,omitempty"`
	Alerts      []Alert         `json:"alerts"`
	History     []Sample        `json:"history"`
}

// The result is named so the spin-down step, which runs last, can still change what is returned.
func collectDrive(mountPoint string, prev Status) (d DriveStatus) {
	d = DriveStatus{State: "missing", PeakTempC: prev.Drive.PeakTempC}
	src, _ := RunCommand(DiskLimit, "findmnt", "--fstab", "-no", "SOURCE", mountPoint)
	src = strings.TrimSpace(src)
	devPath := ""
	if uuid, ok := strings.CutPrefix(src, "UUID="); ok {
		devPath = "/dev/disk/by-uuid/" + uuid
	}
	_, statErr := os.Stat(devPath)
	present := devPath != "" && statErr == nil
	mounted := IsMounted(mountPoint)
	stale := false
	if mounted && present {
		from, err := RunCommand(DiskLimit, "findmnt", "-no", "SOURCE", mountPoint)
		now, err2 := filepath.EvalSymlinks(devPath)
		from = strings.TrimSpace(from)
		stale = err == nil && err2 == nil && from != "" && from != now
	}
	if stale {
		// The drive dropped off and came back under a new name (sda became sdb), leaving the old mount dead: every
		// read fails. Letting go of it lets the drive be mounted again below.
		log.Printf("[health] %s is mounted from a drive that has gone; mounting it again", mountPoint)
		_, _ = RunCommand(UnmountLimit, "umount", "-l", mountPoint)
		mounted = false
	}
	switch {
	case mounted && !present:
		// It was pulled out while in use. Letting go of the dead mount lets Vault report it and stops writes going nowhere.
		_, _ = RunCommand(UnmountLimit, "umount", "-l", mountPoint)
		mounted = false
	case !mounted && present:
		if _, err := RunCommand(MountLimit, "mount", mountPoint); err != nil {
			log.Printf("[health] couldn't mount %s: %v", mountPoint, err)
		}
		mounted = IsMounted(mountPoint)
		if mounted {
			// What needs the drive and gave up while it was missing: downloads, links, and each person's own V-alt.
			_ = Systemctl(append([]string{"start", "--no-block"}, NeedDrive...)...)
		}
	}
	if !present {
		return d
	}
	d.State = "unmounted"
	if mounted {
		d.State = "ok"
		var st syscall.Statfs_t
		if syscall.Statfs(mountPoint, &st) == nil {
			d.Total, d.Free = st.Blocks*uint64(st.Bsize), st.Bavail*uint64(st.Bsize)
		}
		opts, _ := RunCommand(DiskLimit, "findmnt", "-no", "OPTIONS", mountPoint)
		d.ReadOnly = strings.HasPrefix(strings.TrimSpace(opts), "ro")
	}
	dev, err := filepath.EvalSymlinks(devPath)
	if err != nil {
		return d
	}
	whole := regexp.MustCompile(`[0-9]+$`).ReplaceAllString(dev, "")
	kernel, _ := RunCommand(10*time.Second, "dmesg")
	d.IOErrors = strings.Count(kernel, "I/O error, dev "+filepath.Base(whole))

	// Sleep: the kernel's read and write counters show whether anything used the drive since the last check. Asking
	// it for SMART readings doesn't move them, but it would wake it, so a drive known to be asleep is left alone.
	now := time.Now().Unix()
	d.IO = diskIO(filepath.Base(whole))
	p := prev.Drive
	same := p.IO != 0 && d.IO == p.IO
	testing := careStateDir != "" && driveTesting(careStateDir)
	if same && p.SleptAt > 0 && !testing {
		d.Asleep, d.SleptAt, d.IdleSince = true, p.SleptAt, p.IdleSince
		d.Model, d.Hours, d.Reallocated, d.Pending, d.Uncorrectable, d.CableErrors, d.SmartPassed, d.LastTest =
			p.Model, p.Hours, p.Reallocated, p.Pending, p.Uncorrectable, p.CableErrors, p.SmartPassed, p.LastTest
		return d
	}
	d.IdleSince = now
	if same && p.IdleSince > 0 {
		d.IdleSince = p.IdleSince
	}
	defer func() {
		if d.State == "ok" && now-d.IdleSince >= spinDownAfter && !testing {
			// The drive's own timer too, so it also sleeps if something wakes it without the counters moving.
			_, _ = RunCommand(30*time.Second, "hdparm", "-S", "240", whole)
			if _, err := RunCommand(30*time.Second, "hdparm", "-y", whole); err == nil {
				d.Asleep, d.SleptAt, d.TempC = true, now, nil
				d.IO = diskIO(filepath.Base(whole))
			}
		}
	}()

	// USB adapters like this one can't report whether the drive is asleep, so -n standby may be ignored and this may wake it.
	out, _ := RunCommand(40*time.Second, "smartctl", "-j", "-n", "standby", "-d", "sat", "-a", whole)
	var sm struct {
		ModelName   string `json:"model_name"`
		SmartStatus *struct {
			Passed bool `json:"passed"`
		} `json:"smart_status"`
		Temperature *struct {
			Current int `json:"current"`
		} `json:"temperature"`
		PowerOn *struct {
			Hours int64 `json:"hours"`
		} `json:"power_on_time"`
		Attrs struct {
			Table []struct {
				ID  int `json:"id"`
				Raw struct {
					Value int64 `json:"value"`
				} `json:"raw"`
			} `json:"table"`
		} `json:"ata_smart_attributes"`
		SelfTest struct {
			Standard struct {
				Table []struct {
					Status struct {
						String string `json:"string"`
					} `json:"status"`
				} `json:"table"`
			} `json:"standard"`
		} `json:"ata_smart_self_test_log"`
	}
	if json.Unmarshal([]byte(out), &sm) != nil || sm.ModelName == "" {
		// Asleep, or the adapter didn't answer: keep the last readings rather than showing blanks.
		p := prev.Drive
		d.Asleep = strings.Contains(out, "STANDBY")
		d.Model, d.TempC, d.Hours, d.Reallocated, d.Pending, d.Uncorrectable, d.CableErrors, d.SmartPassed, d.LastTest =
			p.Model, p.TempC, p.Hours, p.Reallocated, p.Pending, p.Uncorrectable, p.CableErrors, p.SmartPassed, p.LastTest
		return d
	}
	d.Model = sm.ModelName
	if sm.SmartStatus != nil {
		d.SmartPassed = &sm.SmartStatus.Passed
	}
	if sm.Temperature != nil {
		t := sm.Temperature.Current
		d.TempC = &t
		if d.PeakTempC == nil || t > *d.PeakTempC {
			d.PeakTempC = &t
		}
	}
	if sm.PowerOn != nil {
		d.Hours = &sm.PowerOn.Hours
	}
	for _, a := range sm.Attrs.Table {
		v := a.Raw.Value
		switch a.ID {
		case 5:
			d.Reallocated = &v
		case 197:
			d.Pending = &v
		case 198:
			d.Uncorrectable = &v
		case 199:
			d.CableErrors = &v
		}
	}
	if t := sm.SelfTest.Standard.Table; len(t) > 0 {
		d.LastTest = t[0].Status.String
	}
	return d
}

// diskIO is the drive's total sectors read and written since boot.
// keepLogTail copies the end of this boot's log to the SD card. The Pi keeps its log in memory only, so after a freeze
// this copy, at most one check old, is the only account of what led up to it; the one from the boot before is kept too.
func keepLogTail(state string) {
	boot, _ := os.ReadFile("/proc/sys/kernel/random/boot_id")
	head := "boot " + strings.TrimSpace(string(boot)) + "\n"
	cur := filepath.Join(state, "log-tail.txt")
	old, err := os.ReadFile(cur)
	if err == nil && !strings.HasPrefix(string(old), head) {
		_ = os.Rename(cur, filepath.Join(state, "log-tail.previous-boot.txt"))
		old = nil
	}
	services, _ := RunCommand(20*time.Second, "journalctl", "-b", "-q", "--no-pager", "-o", "short-iso", "-n", "200", "-u", "vault*", "-u", "jackett*")
	kernel, _ := RunCommand(20*time.Second, "journalctl", "-b", "-q", "--no-pager", "-o", "short-iso", "-n", "60", "-k", "-p", "warning")
	text := head + services + "\n--- kernel warnings\n" + kernel
	if text != string(old) {
		_ = WriteFileAtomic(cur, []byte(text), 0o600)
	}
}

// diskIO is a count that grows whenever the disk reads or writes; 0 when it can't be read.
func diskIO(name string) uint64 {
	r, w, ok := DiskStats(name)
	if !ok {
		return 0
	}
	return uint64(r+w)/512 + 1
}

// readThrottled is the Pi's power flags (vcgencmd get_throttled), or false if they can't be read.
var readThrottled = func() (uint64, bool) {
	out, _ := RunCommand(5*time.Second, "vcgencmd", "get_throttled")
	if _, hex, ok := strings.Cut(strings.TrimSpace(out), "="); ok {
		if v, err := strconv.ParseUint(strings.TrimPrefix(hex, "0x"), 16, 64); err == nil {
			return v, true
		}
	}
	return 0, false
}

// powerRecheck is how long a dip is given to pass before it counts as low power now.
var powerRecheck = 8 * time.Second

// careStateDir is the state folder, for the drive check to see whether a self-test is running.
var careStateDir string

func collectPower() PowerStatus {
	var p PowerStatus
	if v, ok := readThrottled(); ok {
		// A drive spinning up dips the voltage for a few seconds; only power that's still low a moment later is low
		// now. A dip that passed is counted with the others.
		if v&1 != 0 {
			time.Sleep(powerRecheck)
			if again, ok := readThrottled(); ok {
				v = again
			}
		}
		p.LowNow = v&1 != 0
		p.SlowedNow = v&4 != 0
		p.LowSinceBoot = v&(1<<16) != 0
	}
	kernel, _ := RunCommand(10*time.Second, "dmesg")
	p.Dips = strings.Count(kernel, "Undervoltage detected")
	return p
}

func collectServices() []ServiceStatus {
	// Syncthing runs as whichever user set it up: the first one there is.
	syncthing := "syncthing@"
	if out, err := RunCommand(5*time.Second, "systemctl", "list-units", "--all", "--plain", "--no-legend", "syncthing@*"); err == nil {
		if f := strings.Fields(out); len(f) > 0 {
			syncthing = strings.TrimSuffix(f[0], ".service")
		}
	}
	known := []struct{ unit, label string }{
		{"vault", "V-alt app"}, {"vault-home", "Home controls"}, {"vault-downloads", "Downloads add-on"}, {"vault-torrents", "Download client"},
		{"tailscaled", "Remote access"}, {"smbd", "Network folder"}, {syncthing, "Phone backup"},
	}
	var out []ServiceStatus
	for _, k := range known {
		load, _ := RunCommand(5*time.Second, "systemctl", "show", "-p", "LoadState", "--value", k.unit)
		if strings.TrimSpace(load) != "loaded" {
			continue
		}
		state, _ := RunCommand(5*time.Second, "systemctl", "is-active", k.unit)
		out = append(out, ServiceStatus{Name: k.unit, Label: k.label, State: strings.TrimSpace(state)})
	}
	return out
}

func firstNumber(s string) float64 {
	f := strings.Fields(s)
	if len(f) == 0 {
		return 0
	}
	v, _ := strconv.ParseFloat(f[0], 64)
	return v
}

func collectSystem(st *Status) {
	if b, err := os.ReadFile("/proc/uptime"); err == nil {
		st.UptimeSec = int64(firstNumber(string(b)))
	}
	if l, ok := Load1(); ok {
		st.Load1 = l
	}
	if t, ok := CPUTempC(); ok {
		st.CPUTempC = &t
	}
	if b, err := os.ReadFile("/proc/meminfo"); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			name, rest, ok := strings.Cut(line, ":")
			if !ok {
				continue
			}
			switch name {
			case "MemTotal":
				st.MemTotal = uint64(firstNumber(rest)) * 1024
			case "MemAvailable":
				st.MemAvail = uint64(firstNumber(rest)) * 1024
			}
		}
	}
	var fsst syscall.Statfs_t
	if syscall.Statfs("/", &fsst) == nil {
		st.SDTotal, st.SDFree = fsst.Blocks*uint64(fsst.Bsize), fsst.Bavail*uint64(fsst.Bsize)
		st.SDReadOnly = fsst.Flags&1 != 0
	}
	out, _ := RunCommand(10*time.Second, "tailscale", "status", "--json")
	var ts struct {
		BackendState string `json:"BackendState"`
		Self         struct {
			Online    bool   `json:"Online"`
			KeyExpiry string `json:"KeyExpiry"`
		} `json:"Self"`
	}
	if json.Unmarshal([]byte(out), &ts) == nil {
		st.TailOnline = ts.BackendState == "Running" && ts.Self.Online
		st.KeyExpiry = ts.Self.KeyExpiry
	}
	st.CertExpiry = certExpiry(certDir)
}

var certDir = TailscaleCerts

// certExpiry is when the HTTPS certificate Tailscale fetched for this NAS runs out, or "" if there's none.
func certExpiry(dir string) string {
	files, _ := filepath.Glob(filepath.Join(dir, "*.crt"))
	var last time.Time
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		if block, _ := pem.Decode(b); block != nil {
			if c, err := x509.ParseCertificate(block.Bytes); err == nil && c.NotAfter.After(last) {
				last = c.NotAfter
			}
		}
	}
	if last.IsZero() {
		return ""
	}
	return last.UTC().Format(time.RFC3339)
}

func BuildAlerts(st *Status, now time.Time) []Alert {
	var a []Alert
	add := func(key, level, title, detail string, after int) {
		a = append(a, Alert{Key: key, Level: level, Title: title, Detail: detail, AfterSeen: after})
	}
	d := st.Drive
	switch d.State {
	case "missing":
		var c careState
		if len(st.Care) > 0 && json.Unmarshal(st.Care, &c) == nil && c.Power.State == "ejected" {
			add("drive-ejected", "info", "Drive ejected", "It was ejected from V-alt and can be unplugged. Plug it back in and it's ready again within a few minutes.", 0)
		} else {
			add("drive-missing", "critical", "Drive not connected", "The storage drive has disappeared. Check its USB cable and power.", 0)
		}
	case "unmounted":
		add("drive-unmounted", "critical", "Drive connected but not available", "The Pi can see the drive but couldn't open it. It may need a disk check.", 0)
	}
	if d.ReadOnly {
		add("drive-readonly", "critical", "Drive switched to read-only", "The system stopped writing to protect your files, usually after a disk error.", 0)
	}
	if d.SmartPassed != nil && !*d.SmartPassed {
		add("drive-failing", "critical", "Drive reports it's failing", "Copy your important files off it now.", 0)
	}
	sectors := int64(0)
	for _, v := range []*int64{d.Reallocated, d.Pending, d.Uncorrectable} {
		if v != nil {
			sectors += *v
		}
	}
	if sectors > 0 {
		add("drive-sectors", "critical", "Drive has bad sectors", fmt.Sprintf("%d bad or unreadable sectors. This can be an early sign of failure, so make sure your backup is current.", sectors), 0)
	}
	for _, a := range careAlerts(st.Care) {
		add(a.Key, a.Level, a.Title, a.Detail, 0)
	}
	if t, detail := backupAlert(st.Backup, now); t != "" {
		add("backup", "warning", t, detail, 0)
	}
	if d.IOErrors > 0 {
		add("drive-io", "warning", "Drive read or write errors", fmt.Sprintf("%d errors since the Pi started. Check the cable and power.", d.IOErrors), 0)
	}
	if d.TempC != nil {
		if *d.TempC >= tempCritical {
			add("drive-hot", "critical", "Drive is too hot", fmt.Sprintf("It's at %d°C, at or over its %d°C limit. Give it more airflow.", *d.TempC, tempCritical), 0)
		} else if *d.TempC >= tempWarn {
			add("drive-warm", "warning", "Drive is running warm", fmt.Sprintf("It's at %d°C. Its limit is %d°C.", *d.TempC, tempCritical), 2)
		}
	}
	if d.State == "ok" && d.Total > 0 && float64(d.Free)/float64(d.Total) < lowSpace {
		add("drive-full", "warning", "Drive is nearly full", "Less than 10% of its space is left.", 0)
	}
	if st.Power.LowNow {
		add("power-low", "warning", "Low voltage", "The Pi isn't getting enough power right now. Check its charger and cable, or move the drive to the powered hub.", 2)
	}
	if st.SDReadOnly {
		add("sd-readonly", "critical", "SD card switched to read-only", "The system card may be failing.", 0)
	}
	if st.SDTotal > 0 && float64(st.SDFree)/float64(st.SDTotal) < lowSpace {
		add("sd-full", "warning", "SD card is nearly full", "Less than 10% of its space is left.", 0)
	}
	if st.CPUTempC != nil && *st.CPUTempC >= cpuWarn {
		add("cpu-hot", "warning", "Pi is overheating", fmt.Sprintf("Its processor is at %.0f°C.", *st.CPUTempC), 2)
	}
	for _, s := range st.Services {
		if s.State != "active" {
			add("service-"+s.Name, "critical", s.Label+" isn't running", "The Pi will keep trying to restart it.", 2)
		}
	}
	if !st.TailOnline {
		add("tailscale-off", "warning", "Remote access is offline", "You may not be able to reach the NAS away from home.", 2)
	}
	if st.KeyExpiry != "" {
		if t, err := time.Parse(time.RFC3339, st.KeyExpiry); err == nil && t.Sub(now) < keyWarnDays*24*time.Hour {
			add("tailscale-key", "warning", "Remote access expires soon", "Turn off key expiry for this device in Tailscale's Machines page.", 0)
		}
	}
	if st.CertExpiry != "" {
		if t, err := time.Parse(time.RFC3339, st.CertExpiry); err == nil && t.Sub(now) < certWarnDays*24*time.Hour {
			add("https-cert", "warning", "The secure connection certificate runs out soon",
				fmt.Sprintf("It ends %s and hasn't renewed by itself. Check the NAS is online; restarting Tailscale on it usually renews it.", t.Format("2 Jan")), 0)
		}
	}
	sort.SliceStable(a, func(i, j int) bool { return a[i].Level == "critical" && a[j].Level != "critical" })
	return a
}

// HealthHooks are what the health check asks of the rest of V-alt: phone messages, and missing subtitles.
type HealthHooks struct {
	SendPush       func(state, subject string, payload any, urgent bool) (int, error)
	SendOutbox     func(state, subject string)
	FetchSubtitles func(state, mount string, now time.Time)
}

func RunHealth(args []string, hooks HealthHooks) {
	fl := flag.NewFlagSet("health", flag.ExitOnError)
	state := fl.String("state", State, "state folder")
	mount := fl.String("mount", Root, "storage mount point")
	subject := fl.String("subject", "", "address sent to the push service to identify this sender")
	_ = fl.Parse(args)

	prev, _, _ := LoadStatus(*state)
	now := time.Now()
	st := Status{CollectedAt: now.Unix(), Backup: json.RawMessage(`{"state":"not-set-up"}`)}
	// Power comes first: asking the drive for its health can spin it up, and that dip isn't what's being measured.
	st.Power = collectPower()
	careStateDir = *state
	st.Drive = collectDrive(*mount, prev)
	// Back after being Ejected, or turned off and on again: no longer either.
	if p := LoadCare(*state).Power.State; st.Drive.State == "ok" && (p == "ejected" || p == "off") {
		updateCare(*state, func(c *careState) { c.Power.State, c.Power.Error = "", "" })
	}
	st.Services = collectServices()
	collectSystem(&st)
	st.CPUPct, st.IOWaitPct = cpuSince(filepath.Join(*state, "cpu.json"), readCPU)
	if b, err := os.ReadFile(filepath.Join(*state, BackupFile)); err == nil && json.Valid(b) {
		st.Backup = b
	}
	if b, err := os.ReadFile(filepath.Join(*state, careFile)); err == nil && json.Valid(b) {
		st.Care = b
	}

	// A refresh shouldn't add a sample, so the chart keeps even spacing.
	st.History = prev.History
	if len(st.History) == 0 || now.Unix()-st.History[len(st.History)-1].T >= 240 {
		st.History = append(st.History, Sample{T: now.Unix(), Temp: st.Drive.TempC})
		if len(st.History) > historyLen {
			st.History = st.History[len(st.History)-historyLen:]
		}
	}

	alertsPath := filepath.Join(*state, "alerts.json")
	tracked := map[string]*alertState{}
	ReadJSONFile(alertsPath, &tracked)
	active := BuildAlerts(&st, now)
	toSend := reconcileAlerts(tracked, active, now.Unix())
	st.Alerts = active
	if st.Alerts == nil {
		st.Alerts = []Alert{}
	}

	if b, err := json.Marshal(tracked); err == nil {
		if err := WriteFileAtomic(alertsPath, b, 0o644); err != nil {
			log.Printf("[health] saving alert state: %v", err)
		}
	}
	data, err := json.Marshal(st)
	if err != nil {
		log.Fatal(err)
	}
	if err := WriteFileAtomic(filepath.Join(*state, HealthFile), data, 0o644); err != nil {
		log.Fatal(err)
	}

	for _, a := range toSend {
		payload := map[string]string{"title": a.Title, "body": a.Detail, "tag": a.Key}
		if _, err := hooks.SendPush(*state, *subject, payload, a.Level == "critical"); err != nil {
			log.Printf("[health] sending alert: %v", err)
		}
	}
	hooks.SendOutbox(*state, *subject)
	keepLogTail(*state)
	// Missing subtitles, fetched only while the drive is awake anyway.
	hooks.FetchSubtitles(*state, *mount, now)
	testFile := filepath.Join(*state, "push-test")
	if _, err := os.Stat(testFile); err == nil {
		_ = os.Remove(testFile)
		sent, err := hooks.SendPush(*state, *subject, map[string]string{"title": "V-alt alerts are on", "body": "This is how you'll hear if something's wrong with the NAS.", "tag": "test"}, false)
		log.Printf("[health] test alert: reached %d device(s), error: %v", sent, err)
	} else if !errors.Is(err, fs.ErrNotExist) {
		log.Printf("[health] test alert: %v", err)
	}
}

const AlertsSeenFile = "alerts-seen.json"

var LastCheckAsked atomic.Int64

// cpuTimes is the first line of /proc/stat: time spent busy, idle, and idle while waiting on a disk.
type cpuTimes struct{ Busy, Idle, IOWait uint64 }

func readCPU() (cpuTimes, bool) {
	b, err := os.ReadFile("/proc/stat")
	if err != nil {
		return cpuTimes{}, false
	}
	line, _, _ := strings.Cut(string(b), "\n")
	f := strings.Fields(line)
	if len(f) < 6 || f[0] != "cpu" {
		return cpuTimes{}, false
	}
	var t cpuTimes
	for i, v := range f[1:] {
		n, _ := strconv.ParseUint(v, 10, 64)
		switch i {
		case 3:
			t.Idle = n
		case 4:
			t.IOWait = n
		case 7, 8, 9: // steal and guest time are already counted elsewhere or don't apply
		default:
			t.Busy += n
		}
	}
	return t, true
}

// cpuSince averages CPU use since the previous check, using counters saved then. The load average it replaces
// also counted programs waiting on the drive, so it read "3 of 4 cores" on an idle Pi.
func cpuSince(saved string, read func() (cpuTimes, bool)) (busy, iowait *float64) {
	now, ok := read()
	if !ok {
		return nil, nil
	}
	var then cpuTimes
	ReadJSONFile(saved, &then)
	_ = WriteJSONFile(saved, now, 0o644)
	total := func(t cpuTimes) uint64 { return t.Busy + t.Idle + t.IOWait }
	if then == (cpuTimes{}) || total(now) <= total(then) || now.Busy < then.Busy {
		return nil, nil // the first check, or the Pi restarted since
	}
	d := float64(total(now) - total(then))
	b := 100 * float64(now.Busy-then.Busy) / d
	w := 100 * float64(now.IOWait-then.IOWait) / d
	return &b, &w
}

// This part (nas) looks after the machine: its drives, its SD card, its updates, and what needs the owner's attention.
// Alert is something on the NAS that needs the owner's attention, shown on the NAS page and sent to their phone.
type Alert struct {
	Key       string `json:"key"`
	Level     string `json:"level"` // warning or critical
	Title     string `json:"title"`
	Detail    string `json:"detail"`
	Since     int64  `json:"since"`
	AfterSeen int    `json:"-"`
}

// Looking after the NAS, RunCommand as root by `vault care <job>` on a timer or when asked from the NAS page: the drive's
// own self-tests, a copy of the Pi's SD card onto the backup drive, a check that the backup matches the NAS, and
// security updates. Each notes how it went in care.json, which the app and the health check read.

// CareJobs are the jobs the NAS page may ask of the root side (RunCare does them). The rest of RunCare's jobs
// (sd-auto, updates-auto) run only on their own timers.
var CareJobs = []string{"drive-short", "drive-long", "sd-backup", "verify", "updates", "updates-check", "restart", "eject", "poweroff", "mount"}

const (
	careFile       = "care.json"
	VerifyNextFile = "backup-verify-next" // asks the next backup to check every file, not just changed ones
	sdDir          = "SD card"            // on the backup drive, beside the files
	sdKeep         = 2                    // SD card copies kept
)

type careTest struct {
	Kind   string `json:"kind"` // "Short" or "Extended", as the drive names them
	At     int64  `json:"at"`
	Passed bool   `json:"passed"`
	Status string `json:"status"`
}

type careJob struct {
	State   string `json:"state,omitempty"` // "running", "ok", "failed"
	Started int64  `json:"started,omitempty"`
	Last    int64  `json:"last,omitempty"` // when it last finished well
	Took    int64  `json:"took,omitempty"`
	Error   string `json:"error,omitempty"`
}

type careState struct {
	Drive struct {
		Running string     `json:"running,omitempty"` // "short" or "long" while one runs
		Started int64      `json:"started,omitempty"`
		Until   int64      `json:"until,omitempty"` // when it should be done by
		Tests   []careTest `json:"tests,omitempty"` // newest first
		Error   string     `json:"error,omitempty"`
	} `json:"drive"`
	SD struct {
		careJob
		Size int64  `json:"size,omitempty"`
		Name string `json:"name,omitempty"`
	} `json:"sd"`
	// Turning off or ejecting the drive, as asked from the app: "stopping", "ejected", "off" or "failed".
	Power struct {
		State string `json:"state,omitempty"`
		At    int64  `json:"at,omitempty"`
		Error string `json:"error,omitempty"`
	} `json:"power"`
	Updates struct {
		careJob
		Installed int      `json:"installed,omitempty"` // packages updated last time
		Reboot    bool     `json:"reboot,omitempty"`    // a restart is needed to finish them
		Checked   int64    `json:"checked,omitempty"`   // when the NAS last looked for updates
		Available []string `json:"available,omitempty"` // updates waiting, by name
		Checking  bool     `json:"checking,omitempty"`
		Valt      string   `json:"valt,omitempty"`    // the V-alt that's installed
		ValtNew   string   `json:"valtNew,omitempty"` // a newer V-alt that's out, waiting
		AutoRan   int64    `json:"autoRan,omitempty"` // when the scheduled run last ran
		// When V-alt's own releases were last looked for: every few hours, apart from the system's schedule.
		ValtChecked int64 `json:"valtChecked,omitempty"`
	} `json:"updates"`
}

func LoadCare(state string) careState {
	var c careState
	ReadJSONFile(filepath.Join(state, careFile), &c)
	return c
}

// updateCare changes care.json under a lock: jobs can finish at the same time.
func updateCare(state string, change func(*careState)) {
	lock, err := os.OpenFile(filepath.Join(state, ".care.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err == nil {
		defer lock.Close()
		_ = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX)
	}
	c := LoadCare(state)
	change(&c)
	b, _ := json.Marshal(c)
	p := filepath.Join(state, careFile)
	if WriteFileAtomic(p, b, 0o644) == nil {
		if st, err := os.Stat(state); err == nil {
			uid, gid := statOwner(st)
			_ = os.Chown(p, uid, gid)
		}
	}
}

// driveTesting says whether the drive is running a self-test, so the health check doesn't put it to sleep, which
// would stop the test.
func driveTesting(state string) bool {
	c := LoadCare(state)
	return c.Drive.Running != "" && time.Now().Unix() < c.Drive.Until
}

func RunCare(args []string) {
	fl := flag.NewFlagSet("care", flag.ExitOnError)
	state := fl.String("state", State, "V-alt's state folder")
	root := fl.String("root", Root, "the storage drive")
	_ = fl.Parse(args)
	switch fl.Arg(0) {
	case "drive-short", "drive-long":
		driveTest(*state, *root, strings.TrimPrefix(fl.Arg(0), "drive-"))
	case "sd-backup":
		sdBackup(*state)
	case "sd-auto":
		// The nightly Run: copies only when the chosen schedule says one is due.
		if sc := LoadSchedule(*state); sc.due(LoadCare(*state).SD.Last, sc.System, sc.SystemAt, sc.SystemMin) {
			sdBackup(*state)
		}
	case "verify":
		// The check runs as the backup's own job, after the copy, so the two never RunCommand at once.
		_ = os.WriteFile(filepath.Join(*state, VerifyNextFile), nil, 0o644)
		_ = Systemctl("start", "--no-block", "vault-backup.service")
	case "updates":
		installUpdates(*state)
	case "updates-check":
		checkUpdates(*state)
	case "updates-auto":
		// The scheduled run, looked at every few minutes: when it's due, installs if the owner left automatic updates
		// on, otherwise only looks.
		if !updatesDue(*state, time.Now()) {
			valtReleases(*state, time.Now())
			return
		}
		updateCare(*state, func(c *careState) { c.Updates.AutoRan = time.Now().Unix() })
		if AutoUpdates(*state) {
			installUpdates(*state)
		} else {
			checkUpdates(*state)
		}
	case "app":
		// The installer, once V-alt is in: the Android app from the same release, for phones to get from the NAS.
		if r, err := latestValt(); err != nil {
			log.Printf("[care] app: %v", err)
		} else if err := updateApp(*state, r); err != nil {
			log.Printf("[care] app: %v", err)
		}
	case "eject":
		safeStop(*state, *root, false)
	case "poweroff":
		safeStop(*state, *root, true)
	case "mount":
		remount(*state, *root)
	case "restart":
		// Asked from the NAS page, after updates that need it: a clean restart in a moment, so the answer gets back.
		_, _ = RunCommand(DiskLimit, "systemd-run", "--on-active=5", "--unit=vault-restart", "systemctl", "reboot")
	default:
		log.Fatalf("[care] unknown job %q", fl.Arg(0))
	}
}

// safeStop lets go of the drive the safe way before it's unplugged: everything that writes to it stops, what's
// in memory is written out, it's unmounted, and the drive parks its heads and is let go. Then the Pi turns off,
// or (ejecting) V-alt comes back without it, until it's plugged in again and the health check mounts it. Every step
// has a time limit (host.go): a drive that has stopped answering leaves things as they were, with ErrBusy said.
func safeStop(state, root string, off bool) {
	setPower := func(st, msg string) {
		updateCare(state, func(c *careState) { c.Power.State, c.Power.At, c.Power.Error = st, time.Now().Unix(), msg })
	}
	setPower("stopping", "")
	restartAll := func() {
		_ = Systemctl(append([]string{"start"}, with(DriveChecks, "vault.service", "vault-links.service")...)...)
	}
	giveUp := func(msg string, err error) {
		log.Printf("[care] letting go of the drive: %v", err)
		restartAll()
		_ = Systemctl(append([]string{"start"}, NeedDrive...)...)
		setPower("failed", msg)
	}
	// The checks first, so nothing mounts the drive again halfway; then what writes to it.
	_ = Systemctl(append([]string{"stop"}, DriveChecks...)...)
	if err := Systemctl(append([]string{"stop"}, DriveWriters...)...); errors.Is(err, ErrBusy) {
		giveUp(ErrBusy.Error(), err)
		return
	}
	// Network drives in the NAS's folders are mounts on top of it.
	for _, d := range LoadNetDrives(state) {
		if !d.Backup {
			n := &NetRoot{root: root}
			_ = Systemctl("stop", n.unitName(d))
		}
	}
	dev := mainDrive(root)
	if _, err := RunCommand(UnmountLimit, "sync"); err != nil {
		giveUp(ErrBusy.Error(), err)
		return
	}
	var err error
	for i := 0; i < 5 && IsMounted(root); i++ {
		if _, err = RunCommand(UnmountLimit, "umount", root); errors.Is(err, ErrBusy) {
			break
		} else if err != nil {
			time.Sleep(2 * time.Second)
		}
	}
	if errors.Is(err, ErrBusy) {
		giveUp(ErrBusy.Error(), err)
		return
	}
	if IsMounted(root) {
		users, _ := RunCommand(DiskLimit, "fuser", "-vm", root)
		giveUp("Something was still using the drive, so it was left as it was. Nothing was turned off. Try again in a minute.",
			fmt.Errorf("still in use: %v %s", err, users))
		return
	}
	if dev != "" {
		// Parking the heads before the power goes, then letting the drive go so it isn't mounted again until it's
		// plugged in again.
		_, _ = RunCommand(DiskLimit, "hdparm", "-y", dev)
		_ = os.WriteFile("/sys/block/"+filepath.Base(dev)+"/device/delete", []byte("1"), 0o200)
	}
	if off {
		setPower("off", "")
		_ = Systemctl("poweroff")
		return
	}
	setPower("ejected", "")
	restartAll()
	// The NAS page shows the drive gone straight away rather than at the next check.
	_ = Systemctl("start", "--no-block", "vault-health.service")
}

// remount brings back a drive that was Ejected but is still plugged in: the Pi looks for it again, mounts it, and
// starts what needs it. V-alt notices the drive and restarts itself with it.
func remount(state, root string) {
	setPower := func(st, msg string) {
		updateCare(state, func(c *careState) { c.Power.State, c.Power.At, c.Power.Error = st, time.Now().Unix(), msg })
	}
	if IsMounted(root) {
		setPower("", "")
		return
	}
	setPower("mounting", "")
	src, _ := RunCommand(DiskLimit, "findmnt", "--fstab", "-no", "SOURCE", root)
	dev := ""
	if uuid, ok := strings.CutPrefix(strings.TrimSpace(src), "UUID="); ok {
		dev = "/dev/disk/by-uuid/" + uuid
	}
	present := func() bool { _, err := os.Stat(dev); return dev != "" && err == nil }
	if !present() {
		// Ejecting let the drive go; asking the USB adapters to look again finds it if it's still plugged in.
		hosts, _ := filepath.Glob("/sys/class/scsi_host/host*/scan")
		for _, h := range hosts {
			_ = os.WriteFile(h, []byte("- - -"), 0o200)
		}
		for i := 0; i < 20 && !present(); i++ {
			time.Sleep(time.Second)
		}
	}
	if !present() {
		setPower("ejected", "The drive isn't plugged in. Plug it in and it's mounted within a few minutes, or tap Mount again.")
		return
	}
	if _, err := RunCommand(MountLimit, "mount", root); err != nil || !IsMounted(root) {
		log.Printf("[care] mount: %v", err)
		setPower("ejected", "The drive was found but couldn't be mounted. It may need a disk check; restarting the NAS runs one.")
		return
	}
	_ = Systemctl(append([]string{"start"}, NeedDrive...)...)
	for _, d := range LoadNetDrives(state) {
		if !d.Backup {
			n := &NetRoot{root: root}
			_ = Systemctl("start", n.unitName(d))
		}
	}
	setPower("", "")
	// V-alt restarts itself about ten seconds after the drive is back; the NAS page is brought up to date once it has.
	_, _ = RunCommand(DiskLimit, "systemd-run", "--on-active=30", "--unit=vault-health-after-mount", "--collect", "systemctl", "start", "vault-health.service")
}

// mainDrive is the whole disk the NAS's drive is on, like /dev/sda.
func mainDrive(root string) string {
	out, err := RunCommand(DiskLimit, "findmnt", "-no", "SOURCE", root)
	if err != nil {
		return ""
	}
	return strings.TrimRight(strings.TrimSpace(out), "0123456789")
}

type smartJSON struct {
	PowerOn *struct {
		Hours int64 `json:"hours"`
	} `json:"power_on_time"`
	Data struct {
		SelfTest struct {
			Status struct {
				Value int `json:"value"`
			} `json:"status"`
			Polling struct {
				Short    int `json:"short"`
				Extended int `json:"extended"`
			} `json:"polling_minutes"`
		} `json:"self_test"`
	} `json:"ata_smart_data"`
	Log struct {
		Standard struct {
			Table []struct {
				Type struct {
					String string `json:"string"`
				} `json:"type"`
				Status struct {
					String string `json:"string"`
					Passed *bool  `json:"passed"`
				} `json:"status"`
				Hours int64 `json:"lifetime_hours"`
			} `json:"table"`
		} `json:"standard"`
	} `json:"ata_smart_self_test_log"`
}

func readSmart(dev string, what ...string) smartJSON {
	var sm smartJSON
	out, _ := RunCommand(60*time.Second, "smartctl", append([]string{"-j", "-d", "sat"}, append(what, dev)...)...)
	_ = json.Unmarshal([]byte(out), &sm)
	return sm
}

// testsFrom turns the drive's self-test log into dated results: the drive notes its own powered-on hours for each.
func testsFrom(sm smartJSON, now time.Time) []careTest {
	var out []careTest
	if sm.PowerOn == nil {
		return nil
	}
	for _, t := range sm.Log.Standard.Table {
		passed := t.Status.Passed != nil && *t.Status.Passed
		at := now.Add(-time.Duration(sm.PowerOn.Hours-t.Hours) * time.Hour).Unix()
		kind := strings.TrimSuffix(t.Type.String, " offline")
		out = append(out, careTest{Kind: kind, At: at, Passed: passed, Status: t.Status.String})
		if len(out) == 10 {
			break
		}
	}
	return out
}

// driveTest runs the drive's own self-test, short (a couple of minutes) or long (reads every sector, about two
// hours here), and waits for its result.
func driveTest(state, root, kind string) {
	dev := mainDrive(root)
	fail := func(msg string) {
		updateCare(state, func(c *careState) { c.Drive.Running, c.Drive.Error = "", msg })
		log.Printf("[care] drive test: %s", msg)
	}
	if dev == "" {
		fail("The drive isn't connected.")
		return
	}
	sm := readSmart(dev, "-c")
	minutes := sm.Data.SelfTest.Polling.Short
	flag := "short"
	if kind == "long" {
		minutes, flag = sm.Data.SelfTest.Polling.Extended, "long"
	}
	if minutes <= 0 {
		minutes = map[string]int{"short": 2, "long": 120}[kind]
	}
	start := time.Now()
	until := start.Add(time.Duration(float64(minutes)*1.5)*time.Minute + 10*time.Minute)
	updateCare(state, func(c *careState) {
		c.Drive.Running, c.Drive.Started, c.Drive.Until, c.Drive.Error = kind, start.Unix(), until.Unix(), ""
	})
	if out, err := RunCommand(60*time.Second, "smartctl", "-d", "sat", "-t", flag, dev); err != nil && !strings.Contains(out, "has begun") {
		fail("The drive didn't start its test.")
		return
	}
	// The drive reports a test in progress as 240 to 249 (the last digit is how much is left, in tenths).
	time.Sleep(30 * time.Second)
	for time.Now().Before(until) {
		if v := readSmart(dev, "-c").Data.SelfTest.Status.Value; v>>4 != 15 {
			break
		}
		time.Sleep(time.Minute)
	}
	tests := testsFrom(readSmart(dev, "-a"), time.Now())
	updateCare(state, func(c *careState) {
		c.Drive.Running, c.Drive.Tests = "", tests
		if len(tests) == 0 {
			c.Drive.Error = "The drive didn't report a result."
		}
	})
}

// sdBackup copies the Pi's own system (its SD card) onto the backup drive as two archives (the system, and the
// small start-up partition) with a script to put them back on a new card. Tailscale's identity is left out, so
// the copy can't stand in for the NAS on your tailnet; after a restore it's signed in again once.
func sdBackup(state string) {
	start := time.Now()
	setSD := func(f func(c *careState)) { updateCare(state, f) }
	fail := func(msg string) {
		setSD(func(c *careState) { c.SD.State, c.SD.Error = "failed", msg })
		log.Printf("[care] sd backup: %s", msg)
	}
	setSD(func(c *careState) { c.SD.State, c.SD.Started, c.SD.Error = "running", start.Unix(), "" })
	if !IsMounted(BackupMount) {
		fail("The backup drive isn't connected. The SD card is copied onto it.")
		return
	}
	base := filepath.Join(BackupMount, BackupDir, sdDir)
	name := start.Format("2006-01-02")
	tmp := filepath.Join(base, "."+name+".partial")
	_ = os.RemoveAll(tmp)
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		fail("The backup drive wouldn't take the copy.")
		return
	}
	compress := "gzip -1"
	ext := ".tar.gz"
	if _, err := exec.LookPath("zstd"); err == nil {
		compress, ext = "zstd -3 -T2 -q", ".tar.zst"
	}
	excludes := []string{"./var/swap", "./var/cache/apt/archives/*.deb", "./tmp/*", "./var/tmp/*", "." + State + "/subcache",
		"./var/lib/tailscale", "./root/vault.test", "./var/log/journal"}
	ex := ""
	for _, e := range excludes {
		ex += " --exclude=" + ShellQuote(e)
	}
	jobs := []struct{ dir, file string }{{"/", "system" + ext}, {"/boot/firmware", "boot" + ext}}
	var size int64
	for _, j := range jobs {
		out := filepath.Join(tmp, j.file)
		// tar reads the live system: a file changing while it's read is noted (exit 1) and still archived.
		script := fmt.Sprintf("set -o pipefail; nice -n 15 tar --one-file-system --numeric-owner --xattrs --acls -cpf - -C %s%s . | nice -n 15 %s > %s",
			ShellQuote(j.dir), ex, compress, ShellQuote(out))
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
		cmd := exec.CommandContext(ctx, "bash", "-c", script)
		msg, err := cmd.CombinedOutput()
		cancel()
		var exit *exec.ExitError
		if err != nil && !(errors.As(err, &exit) && exit.ExitCode() == 1) {
			log.Printf("[care] sd backup: %v %s", err, Tail(string(msg), 1000))
			_ = os.RemoveAll(tmp)
			fail("The copy didn't finish. The backup drive may be full or was disconnected.")
			return
		}
		// Read back, to be sure what's on the backup drive is whole.
		test := "zstd -tq"
		if ext == ".tar.gz" {
			test = "gzip -t"
		}
		if err := exec.Command("bash", "-c", test+" "+ShellQuote(out)).Run(); err != nil {
			_ = os.RemoveAll(tmp)
			fail("The copy on the backup drive didn't read back whole.")
			return
		}
		if st, err := os.Stat(out); err == nil {
			size += st.Size()
		}
	}
	_ = os.WriteFile(filepath.Join(tmp, "restore.sh"), []byte(restoreScript), 0o755)
	_ = os.WriteFile(filepath.Join(tmp, "README.txt"), []byte(restoreReadme), 0o644)
	final := filepath.Join(base, name)
	_ = os.RemoveAll(final)
	if err := os.Rename(tmp, final); err != nil {
		_ = os.RemoveAll(tmp)
		fail("The copy couldn't be put in place.")
		return
	}
	// Only the newest few are kept.
	if items, err := os.ReadDir(base); err == nil {
		var names []string
		for _, it := range items {
			if it.IsDir() && !strings.HasPrefix(it.Name(), ".") {
				names = append(names, it.Name())
			}
		}
		sort.Sort(sort.Reverse(sort.StringSlice(names)))
		for i, n := range names {
			if i >= sdKeep {
				_ = os.RemoveAll(filepath.Join(base, n))
			}
		}
	}
	setSD(func(c *careState) {
		c.SD.State, c.SD.Last, c.SD.Took, c.SD.Size, c.SD.Name, c.SD.Error = "ok", time.Now().Unix(), int64(time.Since(start).Seconds()), size, name, ""
	})
}

const UpdateSettingsFile = "update-settings.json"

// UpdateSettings: whether updates install by themselves, and how often and at what time the NAS looks for them,
// chosen like the backups' (and in the owner's time zone, which the backup schedule keeps).
type UpdateSettings struct {
	Auto  bool   `json:"auto"`
	Every string `json:"every"` // "daily", "weekly" or "monthly"
	At    int    `json:"at"`    // the hour
	Min   int    `json:"min"`   // minutes past it
}

func LoadUpdateSettings(state string) UpdateSettings {
	st := UpdateSettings{Auto: true, Every: "weekly", At: 5}
	ReadJSONFile(filepath.Join(state, UpdateSettingsFile), &st)
	if SchedulePeriod[st.Every] == 0 {
		st.Every = "weekly"
	}
	if st.At < 0 || st.At > 23 {
		st.At = 5
	}
	if st.Min < 0 || st.Min > 59 {
		st.Min = 0
	}
	return st
}

// AutoUpdates says whether updates install by themselves (they do unless switched off).
func AutoUpdates(state string) bool { return LoadUpdateSettings(state).Auto }

// NextUpdate is when the scheduled run comes next: at its time, once its period has gone by since the last one.
func NextUpdate(state string, now time.Time) time.Time {
	c, st := LoadCare(state), LoadUpdateSettings(state)
	last := c.Updates.AutoRan
	if last == 0 {
		last = c.Updates.Last
	}
	return LoadSchedule(state).NextRun(last, st.Every, st.At, st.Min, now)
}

// updatesDue says whether the scheduled run is due. If the NAS was off at its time, it's due as soon as it's back.
func updatesDue(state string, now time.Time) bool { return !now.Before(NextUpdate(state, now)) }

// checkUpdates fetches the list of updates and notes which are waiting, installing nothing.
func checkUpdates(state string) {
	updateCare(state, func(c *careState) { c.Updates.Checking, c.Updates.Error = true, "" })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "apt-get", "-q", "update")
	cmd.Env = append(os.Environ(), "DEBIAN_FRONTEND=noninteractive")
	if out, err := cmd.CombinedOutput(); err != nil {
		log.Printf("[care] updates: check: %v %s", err, Tail(string(out), 1000))
		updateCare(state, func(c *careState) {
			c.Updates.Checking, c.Updates.Error = false, "The NAS couldn't reach the update servers. Check its internet connection."
		})
		return
	}
	list := waitingUpdates()
	r, verr := latestValt()
	if verr != nil {
		log.Printf("[care] updates: V-alt: %v", verr)
	}
	updateCare(state, func(c *careState) {
		c.Updates.Checking, c.Updates.Checked, c.Updates.Available, c.Updates.Error = false, time.Now().Unix(), list, ""
		checkValt(c, r, verr)
		if verr != nil {
			c.Updates.Error = "The NAS couldn't reach GitHub for V-alt's updates."
		}
		c.Updates.Reboot = restartNeeded()
		if c.Updates.State == "failed" {
			c.Updates.State = ""
		}
	})
}

// restartNeeded says whether updates wait on a restart: Debian says so, or a newer kernel is installed than the one
// running (Raspberry Pi kernels don't say so themselves).
func restartNeeded() bool {
	if _, err := os.Stat("/var/run/reboot-required"); err == nil {
		return true
	}
	running, err := os.ReadFile("/proc/sys/kernel/osrelease")
	if err != nil {
		return false
	}
	entries, _ := os.ReadDir("/lib/modules")
	var installed []string
	for _, e := range entries {
		installed = append(installed, e.Name())
	}
	return newerKernel(strings.TrimSpace(string(running)), installed)
}

// newerKernel says whether one of the installed kernels (6.18.65+rpt-rpi-v7) is a newer version of the same kind
// as the running one.
func newerKernel(running string, installed []string) bool {
	ver := func(k string) ([]int, string) {
		v, kind, _ := strings.Cut(k, "+")
		var out []int
		for _, p := range strings.Split(strings.SplitN(v, "-", 2)[0], ".") {
			n, err := strconv.Atoi(p)
			if err != nil {
				return nil, ""
			}
			out = append(out, n)
		}
		return out, kind
	}
	have, kind := ver(running)
	if have == nil {
		return false
	}
	for _, k := range installed {
		v, kd := ver(k)
		if v == nil || kd != kind {
			continue
		}
		for i := 0; i < len(v) && i < len(have); i++ {
			if v[i] != have[i] {
				if v[i] > have[i] {
					return true
				}
				break
			}
		}
	}
	return false
}

// waitingUpdates lists the packages with an update waiting, by name.
func waitingUpdates() []string {
	out, _ := exec.Command("apt", "list", "--upgradable").Output()
	var list []string
	for _, l := range strings.Split(string(out), "\n") {
		if name, _, ok := strings.Cut(l, "/"); ok && !strings.HasPrefix(l, "Listing") {
			list = append(list, name)
		}
	}
	return list
}

// installUpdates installs the system's waiting updates (Debian's stable updates are its security and bug fixes),
// keeping every setting file as it is, and notes whether a restart is needed to finish them. It never restarts.
func installUpdates(state string) {
	start := time.Now()
	updateCare(state, func(c *careState) { c.Updates.State, c.Updates.Started, c.Updates.Error = "running", start.Unix(), "" })
	env := append(os.Environ(), "DEBIAN_FRONTEND=noninteractive")
	runApt := func(args ...string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, "nice", append([]string{"-n", "10", "apt-get", "-q"}, args...)...)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	fail := func(msg, out string) {
		updateCare(state, func(c *careState) { c.Updates.State, c.Updates.Error = "failed", msg })
		log.Printf("[care] updates: %s %s", msg, Tail(out, 1500))
	}
	if out, err := runApt("update"); err != nil {
		fail("The update list couldn't be fetched. The NAS tries again next week.", out)
		return
	}
	// --with-new-pkgs: an update that needs a new package beside it (a new kernel does) is installed too, rather than
	// kept back and left waiting for ever. Nothing is ever removed.
	out, err := runApt("-y", "-o", "Dpkg::Options::=--force-confold", "-o", "Dpkg::Options::=--force-confdef", "--with-new-pkgs", "upgrade")
	if err != nil {
		fail("Some updates didn't install. The NAS tries again next week.", out)
		return
	}
	installed := 0
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "Setting up ") {
			installed++
		}
	}
	// Debian's own downloader must stay off: Vault's runs instead, and both can't have its port.
	_ = Systemctl("disable", "--now", "transmission-daemon")
	_ = Systemctl(append([]string{"start"}, with(Services, "vault-torrents.service")...)...)
	// Then V-alt itself and its app, from its newest release. Its installer restarts V-alt, not this job.
	r, verr := installValt(state)
	if verr != nil && !errors.Is(verr, errConverting) {
		fail(verr.Error(), "")
		return
	}
	if verr == nil && newerValt(r.Version, Version) {
		installed++
	}
	left := waitingUpdates()
	updateCare(state, func(c *careState) {
		c.Updates.State, c.Updates.Last, c.Updates.Took, c.Updates.Installed, c.Updates.Error = "ok", time.Now().Unix(), int64(time.Since(start).Seconds()), installed, ""
		c.Updates.Reboot, c.Updates.Checked, c.Updates.Available = restartNeeded(), time.Now().Unix(), left
		if errors.Is(verr, errConverting) { // still waiting: the next run installs it
			checkValt(c, r, nil)
			c.Updates.Error = "V-alt's update waits for a film to finish converting."
		} else if newerValt(r.Version, Version) {
			c.Updates.Valt, c.Updates.ValtNew = r.Version, ""
		} else {
			c.Updates.Valt, c.Updates.ValtNew = Version, ""
		}
	})
}

const restoreReadme = `This folder is a copy of the NAS's own system (its SD card), made by V-alt.

system.tar.* is everything on the card except swap and caches; boot.tar.* is the small start-up partition.

If the SD card ever fails:
 1. Write a fresh image of the same system the Pi ran (DietPi or Raspberry Pi OS; Raspberry Pi Imager works) onto
    a new card, and start the Pi with it.
 2. Copy this folder onto the Pi, and RunCommand as root:  bash restore.sh
 3. The Pi restarts as it was. Sign in to Tailscale again once (tailscale up): its identity isn't kept here.

Your files are on the NAS's drive and on this backup, not on the card, so nothing of yours is lost with it.
`

const restoreScript = `#!/bin/bash
# Puts this copy of the NAS's system back onto a freshly started Pi. The new card keeps its own partition IDs.
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
[ "$(id -u)" = 0 ] || { echo "Run as root."; exit 1; }
sys=$(ls "$here"/system.tar.* | head -1); boot=$(ls "$here"/boot.tar.* | head -1)
case "$sys" in *.zst) dec="zstd -dc";; *) dec="gzip -dc";; esac
command -v zstd >/dev/null || [ "$dec" = "gzip -dc" ] || apt-get install -y zstd
read -r -p "This replaces this Pi's system with the copy from $(basename "$here"). Type yes to go on: " ok
[ "$ok" = yes ] || exit 1
keep=$(mktemp -d); cp /etc/fstab "$keep/"; cp /boot/firmware/cmdline.txt "$keep/"
$dec "$sys" | tar --numeric-owner --xattrs --acls -xpf - -C / --exclude=./etc/fstab
$dec "$boot" | tar -xf - -C /boot/firmware --exclude=./cmdline.txt
cp "$keep/fstab" /etc/fstab; cp "$keep/cmdline.txt" /boot/firmware/cmdline.txt
sync; echo "Done. Restarting."; reboot
`

// careAlerts is what the NAS page warns of from looking after it: a drive that failed its own test, a system copy
// that failed, updates that failed or wait on a restart.
func careAlerts(raw []byte) []Alert {
	var c careState
	if len(raw) == 0 || json.Unmarshal(raw, &c) != nil {
		return nil
	}
	var out []Alert
	if len(c.Drive.Tests) > 0 && !c.Drive.Tests[0].Passed && !strings.Contains(strings.ToLower(c.Drive.Tests[0].Status), "abort") && !strings.Contains(strings.ToLower(c.Drive.Tests[0].Status), "interrupt") {
		out = append(out, Alert{Key: "drive-test", Level: "critical", Title: "The drive failed its self-test", Detail: "It found a problem reading itself (" + c.Drive.Tests[0].Status + "). Make sure the backup is current, and plan to replace the drive."})
	}
	if c.Power.State == "failed" {
		out = append(out, Alert{Key: "power", Level: "warning", Title: "The drive wasn't ejected", Detail: c.Power.Error})
	}
	if c.SD.State == "failed" {
		out = append(out, Alert{Key: "sd-backup", Level: "warning", Title: "The system copy didn't finish", Detail: c.SD.Error})
	}
	if c.Updates.State == "failed" {
		out = append(out, Alert{Key: "updates", Level: "warning", Title: "Updates didn't install", Detail: c.Updates.Error})
	}
	if c.Updates.Reboot {
		out = append(out, Alert{Key: "updates-restart", Level: "warning", Title: "Restart to finish updates", Detail: "Security updates were installed and need a restart. Restart from the Raspberry Pi tile when nothing is playing."})
	}
	return out
}

// The nightly backup: everything on the NAS copied onto the backup drive, as plain files any computer can open,
// changed and new files only after the first time. What a night's copy would delete or overwrite is moved aside
// into a dated folder on the backup drive and kept for a month, so a mistake on the NAS can still be undone from
// the backup for a while after the next copy. RunCommand as root by vault-backup.timer, or when asked from the NAS page.

// BackupMount is where the backup drive is mounted; BackupMounted says whether it is (tests point both elsewhere).
var (
	BackupMount   = "/srv/vault-backup"
	BackupMounted = func() bool { return IsMounted(BackupMount) }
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
	ReadJSONFile(filepath.Join(state, BackupFile), &st)
	return st
}

var (
	reProgress = regexp.MustCompile(`\s(\d{1,3})%\s`)
	reCopied   = regexp.MustCompile(`Total transferred file size: ([\d,]+)`)
)

func RunBackup(args []string) {
	fl := flag.NewFlagSet("backup", flag.ExitOnError)
	state := fl.String("state", State, "V-alt's state folder")
	root := fl.String("root", Root, "the storage drive")
	units := fl.String("units", Units, "where the drives' mount units are")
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
		log.Printf("[backup] %s", msg)
	}
	if !IsMounted(*root) {
		fail("The NAS's own drive isn't connected.")
		return
	}
	if !IsMounted(BackupMount) {
		_ = Systemctl("restart", n.unitName(*drive))
	}
	if !IsMounted(BackupMount) {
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
		// Every file compared by its contents, and any that differ copied again.
		started := time.Now()
		repaired, errs, err := rsyncFiles([]string{"--checksum"}, *root, dest, aside, leave, func(done float64) {
			st.Done = done
			n.write(BackupFile, st)
		}, reTransferred)
		st.Checking = false
		switch {
		case errors.Is(err, errNotStarted):
			log.Printf("[backup] check couldn't start: %v", err)
			st.CheckErr = "The check couldn't start."
		case err != nil && !partly(err):
			log.Printf("[backup] check stopped after %v: %v: %s", time.Since(started).Round(time.Second), err, Tail(errs, 2000))
			st.CheckErr = "The check stopped part way. It's tried again next month, or you can start it now."
		default:
			log.Printf("[backup] check done in %v, %d files copied again", time.Since(started).Round(time.Second), repaired)
			st.Verified, st.Repaired, st.CheckErr = time.Now().Unix(), int(repaired), ""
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
		log.Printf("[backup] partly: %s", Tail(errs, 2000))
		return copied, max(1, strings.Count(errs, "failed:")), nil
	default:
		log.Printf("[backup] %v: %s", err, Tail(errs, 2000))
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
	sc.Split(ScanLinesOrCR)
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
	backupNowFile = "backup-now" // asks the next backup RunCommand to copy whatever the schedule says
)

func LoadSchedule(state string) BackupSchedule {
	sc := BackupSchedule{Files: "daily", System: "weekly", Check: "monthly", FilesAt: 3, SystemAt: 4, Zone: "Local"} // the Pi's own time zone until the owner's device says theirs
	ReadJSONFile(filepath.Join(state, ScheduleFile), &sc)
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
	out := []string{MoviesDir, ShowsDir, ".vault/thumbs", ".vault/tmp", ".vault/incomplete", ".vault/trash", "lost+found"}
	// People the owner left out of the backup, as they're kept in users.json.
	users, _ := UsersFile(state).Load()
	for _, m := range users.Members {
		if m.NoBackup {
			out = append(out, SpaceOf(m.ID))
		}
	}
	return out
}

var reTransferred = regexp.MustCompile(`Number of regular files transferred: ([\d,]+)`)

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

// Getting files back from the backup: a file's or folder's copies on the backup drive (the latest, and the ones a
// nightly copy replaced or deleted, kept for a month), and putting one back. A restore never overwrites what's on
// the NAS: if something is there now, the copy comes back beside it, named for its date.

const asideDir = "Replaced or deleted"

type backupVersion struct {
	ID    string `json:"id"` // "" for the latest copy, or the night it was set aside
	At    int64  `json:"at"` // when it was copied or set aside
	Size  int64  `json:"size"`
	MTime int64  `json:"mtime"`
	Dir   bool   `json:"dir"`
}

// openBackup is the backup's folder on the backup drive, read-only, or an error if there's no backup drive.
func openBackup() (*os.Root, error) {
	if !BackupMounted() {
		return nil, errors.New("The backup drive isn't connected.")
	}
	return os.OpenRoot(filepath.Join(BackupMount, BackupDir))
}

// asideTimes lists the nights things were set aside, newest first.
func asideTimes(b *os.Root) []string {
	f, err := b.Open(asideDir)
	if err != nil {
		return nil
	}
	items, _ := f.ReadDir(-1)
	f.Close()
	var out []string
	for _, it := range items {
		if _, err := time.ParseInLocation("2006-01-02 1504", it.Name(), time.Local); it.IsDir() && err == nil {
			out = append(out, it.Name())
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(out)))
	return out
}

func asideAt(id string) int64 {
	t, _ := time.ParseInLocation("2006-01-02 1504", id, time.Local)
	return t.Unix()
}

func (s *server) handleBackupVersions(w http.ResponseWriter, r *http.Request) error {
	p, err := safePath(r.URL.Query().Get("path"))
	if err != nil || p == "." {
		return errBadPath
	}
	b, err := openBackup()
	if err != nil {
		WriteJSON(w, map[string]any{"available": false, "error": err.Error()})
		return nil
	}
	defer b.Close()
	last := LoadBackupState(s.cfg.state).Last
	versions := []backupVersion{}
	if st, err := b.Lstat("Files/" + p); err == nil {
		versions = append(versions, backupVersion{At: last, Size: st.Size(), MTime: st.ModTime().Unix(), Dir: st.IsDir()})
	}
	for _, id := range asideTimes(b) {
		if st, err := b.Lstat(asideDir + "/" + id + "/" + p); err == nil {
			versions = append(versions, backupVersion{ID: id, At: asideAt(id), Size: st.Size(), MTime: st.ModTime().Unix(), Dir: st.IsDir()})
		}
	}
	_, here := s.root.Lstat(p)
	// Why this path isn't on the backup, if it's left out on purpose.
	leftOut := ""
	top, _, _ := strings.Cut(p, "/")
	switch {
	case top == MoviesDir || top == ShowsDir:
		leftOut = "Films and series aren't backed up: they can be downloaded again."
	case s.netDriveFolder(top):
		leftOut = "This is on a network drive, which isn't part of the backup."
	}
	for _, m := range loadMembers(s.cfg.state) {
		if leftOut == "" && m.NoBackup && (p == SpaceOf(m.ID) || strings.HasPrefix(p, SpaceOf(m.ID)+"/")) {
			leftOut = m.Name + "'s files are left out of the backup, as set in People."
		}
	}
	WriteJSON(w, map[string]any{"available": true, "versions": versions, "onNAS": here == nil, "leftOut": leftOut})
	return nil
}

func (s *server) handleBackupRestore(w http.ResponseWriter, r *http.Request) error {
	var req struct{ Path, Version string }
	if err := ReadJSON(r, &req); err != nil {
		return err
	}
	p, err := safePath(req.Path)
	if err != nil || p == "." || strings.ContainsAny(req.Version, "/\\") {
		return errBadPath
	}
	b, err := openBackup()
	if err != nil {
		return httpError{Code: http.StatusConflict, Msg: err.Error()}
	}
	src := "Files/" + p
	if req.Version != "" {
		src = asideDir + "/" + req.Version + "/" + p
	}
	_, err = b.Lstat(src)
	if err != nil {
		b.Close()
		return httpError{Code: http.StatusNotFound, Msg: "That copy isn't on the backup any more."}
	}
	when := time.Now()
	if req.Version != "" {
		when = time.Unix(asideAt(req.Version), 0)
	} else if last := LoadBackupState(s.cfg.state).Last; last > 0 {
		when = time.Unix(last, 0)
	}
	dest, id := s.restoreDest(p, when), RandomID()
	if started, _ := s.restoring.Start(s.life, id, map[string]any{"dest": dest}, func(ctx context.Context, progress JobProgress) (map[string]any, error) {
		defer b.Close()
		defer s.changed()
		return nil, s.restore(ctx, b, src, dest, progress)
	}); !started {
		b.Close()
		return httpError{Code: http.StatusConflict, Msg: "Something is being restored already. Try again when it's done."}
	}
	WriteJSON(w, map[string]string{"id": id, "dest": dest})
	return nil
}

func (s *server) handleBackupRestoreState(w http.ResponseWriter, r *http.Request) error {
	WriteJSON(w, s.restoring.Status(r.URL.Query().Get("id")))
	return nil
}

// restoreDest is where a restored copy goes: its own place if that's free, or beside what's there now, as
// "name (restored 21 Nov 2026).ext".
func (s *server) restoreDest(p string, when time.Time) string {
	if _, err := s.root.Lstat(p); errors.Is(err, fs.ErrNotExist) {
		return p
	}
	dir, name := path.Dir(p), path.Base(p)
	ext := path.Ext(name)
	if ext == name {
		ext = ""
	}
	stem := strings.TrimSuffix(name, ext)
	for i := 1; ; i++ {
		n := stem + " (restored " + when.Format("2 Jan 2006") + ")" + ext
		if i > 1 {
			n = stem + " (restored " + when.Format("2 Jan 2006") + " " + strconv.Itoa(i) + ")" + ext
		}
		q := path.Join(dir, n)
		if _, err := s.root.Lstat(q); errors.Is(err, fs.ErrNotExist) {
			return q
		}
	}
}

// restore copies from the backup into a hidden folder beside the destination, then moves it into place, so a
// restore that fails part way leaves nothing half-made.
func (s *server) restore(ctx context.Context, b *os.Root, src, dest string, progress JobProgress) error {
	var total, done int64
	_ = fs.WalkDir(b.FS(), src, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if info, err := d.Info(); err == nil {
				total += info.Size()
			}
		}
		return nil
	})
	progress(0, float64(total))
	parent := path.Dir(dest)
	if parent != "." {
		if err := s.root.MkdirAll(parent, 0o755); err != nil {
			return errors.New("The folder it was in couldn't be made again.")
		}
	}
	tmp := path.Join(parent, ".vault-restoring-"+RandomID())
	// Noted, so a power cut mid-restore doesn't leave the half-made copy on the drive for good.
	_ = os.WriteFile(filepath.Join(s.cfg.state, restoringFile), []byte(tmp), 0o600)
	defer os.Remove(filepath.Join(s.cfg.state, restoringFile))
	err := fs.WalkDir(b.FS(), src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err() // V-alt is stopping: nothing half-made is left
		}
		to := tmp + strings.TrimPrefix(p, src)
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			return s.root.MkdirAll(to, 0o755)
		case d.Type().IsRegular():
			in, err := b.Open(p)
			if err != nil {
				return err
			}
			defer in.Close()
			out, err := s.root.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
			if err != nil {
				return err
			}
			n, err := io.Copy(out, &countingReader{in, func(k int) {
				done += int64(k)
				progress(float64(done), float64(total))
			}})
			if cerr := out.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				return err
			}
			if n != info.Size() {
				return errors.New("a file came back short")
			}
			_ = s.root.Chtimes(to, info.ModTime(), info.ModTime())
		}
		return nil
	})
	if err != nil {
		_ = s.root.RemoveAll(tmp)
		return errors.New("The restore didn't finish: the backup drive may have been disconnected. Nothing was changed.")
	}
	if err := s.root.Rename(tmp, dest); err != nil {
		_ = s.root.RemoveAll(tmp)
		return errors.New("The restored copy couldn't be put in place.")
	}
	return nil
}

type countingReader struct {
	r    io.Reader
	tick func(int)
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.tick(n)
	return n, err
}

// handleBackupDeleted lists what a nightly copy set aside that isn't on the NAS any more: deleted things that can
// still be brought back, newest first.
func (s *server) handleBackupDeleted(w http.ResponseWriter, r *http.Request) error {
	b, err := openBackup()
	if err != nil {
		WriteJSON(w, map[string]any{"available": false, "items": []any{}})
		return nil
	}
	defer b.Close()
	type item struct {
		Path    string `json:"path"`
		Name    string `json:"name"`
		Version string `json:"version"`
		At      int64  `json:"at"`
		Size    int64  `json:"size"`
		Dir     bool   `json:"dir"`
	}
	items := []item{}
	seen := map[string]bool{}
	for _, id := range asideTimes(b) {
		base := asideDir + "/" + id
		_ = fs.WalkDir(b.FS(), base, func(p string, d fs.DirEntry, err error) error {
			if err != nil || r.Context().Err() != nil || len(items) >= 300 {
				return fs.SkipDir
			}
			if p == base {
				return nil
			}
			rel := strings.TrimPrefix(p, base+"/")
			if seen[rel] {
				if d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if _, err := s.root.Lstat(rel); err == nil {
				return nil // still on the NAS: what was set aside is an older version, found from the file itself
			}
			// Gone from the NAS: offered as one thing, a whole folder rather than each file in it.
			seen[rel] = true
			info, _ := d.Info()
			it := item{Path: rel, Name: d.Name(), Version: id, At: asideAt(id), Dir: d.IsDir()}
			if info != nil && !d.IsDir() {
				it.Size = info.Size()
			}
			items = append(items, it)
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		})
	}
	WriteJSON(w, map[string]any{"available": true, "items": items})
	return nil
}

func (s *server) handleCare(w http.ResponseWriter, r *http.Request) error {
	WriteJSON(w, map[string]any{"care": LoadCare(s.cfg.state), "backupDrive": BackupMounted(), "autoUpdates": AutoUpdates(s.cfg.state), "updateSchedule": updateScheduleView(s.cfg.state), "schedule": scheduleView(s.cfg.state, LoadSchedule(s.cfg.state))})
	return nil
}

// handleBackupSchedule sets how often each backup runs.
func (s *server) handleBackupSchedule(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Files, System, Check, Zone    string
		FilesAt, SystemAt, CheckAt    *int
		FilesMin, SystemMin, CheckMin *int
	}
	if err := ReadJSON(r, &req); err != nil {
		return err
	}
	sc := LoadSchedule(s.cfg.state)
	for _, c := range []struct {
		to *string
		v  string
	}{{&sc.Files, req.Files}, {&sc.System, req.System}, {&sc.Check, req.Check}} {
		if c.v == "" {
			continue
		}
		if SchedulePeriod[c.v] == 0 {
			return httpError{Code: http.StatusBadRequest, Msg: "Pick daily, weekly or monthly."}
		}
		*c.to = c.v
	}
	for _, c := range []struct {
		to *int
		v  *int
	}{{&sc.FilesAt, req.FilesAt}, {&sc.SystemAt, req.SystemAt}, {sc.CheckAt, req.CheckAt}} {
		if c.v == nil {
			continue
		}
		if *c.v < 0 || *c.v > 23 {
			return httpError{Code: http.StatusBadRequest, Msg: "Pick an hour of the day."}
		}
		*c.to = *c.v
	}
	// The device's time zone, if it's one this knows (iPhones still say Asia/Calcutta for Asia/Kolkata, which
	// Go's own list has): an unknown one leaves the last one as it is rather than refuse the change.
	for _, c := range []struct {
		to *int
		v  *int
	}{{&sc.FilesMin, req.FilesMin}, {&sc.SystemMin, req.SystemMin}, {&sc.CheckMin, req.CheckMin}} {
		if c.v == nil {
			continue
		}
		if *c.v < 0 || *c.v > 59 || *c.v%5 != 0 {
			return httpError{Code: http.StatusBadRequest, Msg: "Pick a time in five-minute steps."}
		}
		*c.to = *c.v
	}
	if _, err := time.LoadLocation(req.Zone); req.Zone != "" && err == nil {
		sc.Zone = req.Zone
	}
	if err := WriteJSONFile(filepath.Join(s.cfg.state, ScheduleFile), sc, 0o644); err != nil {
		return err
	}
	WriteJSON(w, scheduleView(s.cfg.state, sc))
	return nil
}

// scheduleView is the schedule with when each job runs next, for the Backup page.
func scheduleView(state string, sc BackupSchedule) map[string]any {
	now := time.Now()
	bk, care := LoadBackupState(state), LoadCare(state)
	return map[string]any{"files": sc.Files, "system": sc.System, "check": sc.Check, "filesAt": sc.FilesAt, "systemAt": sc.SystemAt, "checkAt": *sc.CheckAt, "filesMin": sc.FilesMin, "systemMin": sc.SystemMin, "checkMin": sc.CheckMin, "zone": sc.Zone,
		"next": map[string]int64{
			"files":  sc.NextRun(bk.Last, sc.Files, sc.FilesAt, sc.FilesMin, now).Unix(),
			"system": sc.NextRun(care.SD.Last, sc.System, sc.SystemAt, sc.SystemMin, now).Unix(),
			"check":  sc.NextRun(bk.Verified, sc.Check, *sc.CheckAt, sc.CheckMin, now).Unix(),
		}}
}

// updateScheduleView is when updates run, and next, for the NAS page.
func updateScheduleView(state string) map[string]any {
	st := LoadUpdateSettings(state)
	return map[string]any{"every": st.Every, "at": st.At, "min": st.Min, "next": NextUpdate(state, time.Now()).Unix()}
}

// handleCareSettings changes how updates run: on their own or not, how often and at what time.
func (s *server) handleCareSettings(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		AutoUpdates *bool
		Every       *string
		At, Min     *int
	}
	if err := ReadJSON(r, &req); err != nil {
		return err
	}
	if req.AutoUpdates == nil && req.Every == nil && req.At == nil && req.Min == nil {
		return httpError{Code: http.StatusBadRequest, Msg: "That setting wasn't understood."}
	}
	st := LoadUpdateSettings(s.cfg.state)
	if req.Every != nil {
		if SchedulePeriod[*req.Every] == 0 {
			return httpError{Code: http.StatusBadRequest, Msg: "That schedule wasn't understood."}
		}
		st.Every = *req.Every
	}
	for _, c := range []struct {
		v      *int
		to     *int
		lo, hi int
	}{{req.At, &st.At, 0, 23}, {req.Min, &st.Min, 0, 59}} {
		if c.v != nil {
			if *c.v < c.lo || *c.v > c.hi {
				return httpError{Code: http.StatusBadRequest, Msg: "That time wasn't understood."}
			}
			*c.to = *c.v
		}
	}
	if req.AutoUpdates != nil {
		st.Auto = *req.AutoUpdates
	}
	if err := WriteJSONFile(filepath.Join(s.cfg.state, UpdateSettingsFile), st, 0o644); err != nil {
		return err
	}
	WriteJSON(w, map[string]any{"autoUpdates": st.Auto, "updateSchedule": updateScheduleView(s.cfg.state)})
	return nil
}

// restoringFile names the copy a restore is making, while it makes it.
const restoringFile = "restoring"

// removeRestoreLeftovers deletes a copy a restore was making when V-alt stopped (a power cut, say).
func (s *server) removeRestoreLeftovers() {
	b, err := os.ReadFile(filepath.Join(s.cfg.state, restoringFile))
	if err != nil {
		return
	}
	if p := string(b); strings.HasPrefix(path.Base(p), ".vault-restoring-") {
		log.Printf("[cleanup] removing a restore cut short: %s", p)
		_ = s.root.RemoveAll(p)
	}
	_ = os.Remove(filepath.Join(s.cfg.state, restoringFile))
}

// Network drives: a drive shared over the home network (one plugged into the router, or a computer's shared folder),
// added to the NAS as a folder beside the others. Vault can't mount anything or reach the network itself, so it
// leaves a request in its state folder and `vault netdrives`, RunCommand as root when one appears (and every few minutes, to
// reconnect and to read how much room each has), does the work and writes back what happened. Passwords go from the
// request straight into a file only root can read; Vault keeps none.

// netCredsDir holds each drive's sign-in, for root only.
var netCredsDir = NetCreds

const (
	NetDrivesFile   = "netdrives.json"        // the drives and how each is, written by the root side only
	NetRequestFile  = "netdrive-request.json" // one thing asked of the root side, password and all; removed once read
	NetResultFile   = "netdrive-result.json"  // what came of it
	netTestDir      = "/run/vault-netdrive"   // where a drive is tried before it's added
	netStaleAfter   = 6 * time.Minute         // the root side reads each drive every few minutes; longer means it's stopped
	NetRequestLimit = 2 * time.Minute
)

type NetDrive struct {
	ID    string `json:"id"`
	Name  string `json:"name"` // its folder on the NAS
	Host  string `json:"host"`
	Share string `json:"share"`
	// Folder: where in the share the drive itself is, when a router shares its own small space with each drive as a
	// folder inside ("usb1_1"); empty for the share itself.
	Folder  string `json:"folder,omitempty"`
	User    string `json:"user,omitempty"`
	Version string `json:"version,omitempty"` // the SMB version it answered to
	Added   int64  `json:"added"`
	// Backup: the NAS is copied onto it every night, and it's kept out of Files, mounted outside the NAS's folders.
	Backup bool `json:"backup,omitempty"`
	// How it is, as of Checked: "connected", "offline" (can't be reached; tried again every few minutes).
	State   string  `json:"state"`
	Error   string  `json:"error,omitempty"`
	Size    int64   `json:"size,omitempty"`
	Free    int64   `json:"free,omitempty"`
	ReadMB  float64 `json:"readMB,omitempty"` // speed when last measured, MB/s
	WriteMB float64 `json:"writeMB,omitempty"`
	Checked int64   `json:"checked"`
	Erasing bool    `json:"erasing,omitempty"` // everything on it being deleted, as asked from the NAS page
}

type NetRequest struct {
	ID       string `json:"id"`
	Action   string `json:"action"` // "look" (which drives a computer shares), "add", "remove", "speed"
	Host     string `json:"host,omitempty"`
	Share    string `json:"share,omitempty"`
	User     string `json:"user,omitempty"`
	Password string `json:"password,omitempty"`
	Name     string `json:"name,omitempty"`
	Drive    string `json:"drive,omitempty"`  // for remove, speed and backup-now
	Backup   bool   `json:"backup,omitempty"` // add it as the backup drive
	Job      string `json:"job,omitempty"`    // for care: which job to RunCommand now
	At       int64  `json:"at"`
}

type NetResult struct {
	ID     string   `json:"id"`
	OK     bool     `json:"ok"`
	Error  string   `json:"error,omitempty"`
	Shares []string `json:"shares,omitempty"`
	Drive  string   `json:"drive,omitempty"`
}

func LoadNetDrives(state string) []NetDrive {
	list := []NetDrive{}
	ReadJSONFile(filepath.Join(state, NetDrivesFile), &list)
	return list
}

// Gateway is the home router's address, the likeliest place for a shared drive, from the system's routes.
func Gateway() string {
	f, err := os.Open("/proc/net/route")
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		x := strings.Fields(sc.Text())
		if len(x) > 2 && x[1] == "00000000" {
			if v, err := strconv.ParseUint(x[2], 16, 32); err == nil && v != 0 {
				return net.IPv4(byte(v), byte(v>>8), byte(v>>16), byte(v>>24)).String()
			}
		}
	}
	return ""
}

var ReHost = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`)

func EmptyDir(root *os.Root, p string) bool {
	f, err := OpenRead(root, p)
	if err != nil {
		return false
	}
	defer f.Close()
	_, err = f.ReadDir(1)
	return errors.Is(err, io.EOF)
}

// RunNetDrives is `vault netdrives`, RunCommand as root: it does what's asked, keeps each drive connected, and notes how
// each one is. Nothing on a drive is ever deleted here; disconnecting leaves its files where they are.
func RunNetDrives(args []string) {
	fl := flag.NewFlagSet("netdrives", flag.ExitOnError)
	state := fl.String("state", State, "V-alt's state folder")
	root := fl.String("root", Root, "the storage drive")
	units := fl.String("units", Units, "where the drives' mount units are written")
	_ = fl.Parse(args)
	n := &NetRoot{state: *state, root: *root, units: *units}
	if st, err := os.Stat(*state); err == nil {
		sys := st.Sys().(*syscall.Stat_t)
		n.uid, n.gid = int(sys.Uid), int(sys.Gid)
	}
	// What was asked is read first, whatever state the drive is in: it's removed either way, so the path unit that
	// started this isn't started again and again for a request nobody answers. With the drive out, only looking
	// after the NAS (mounting it again, turning off, updates) can be done.
	mounted := IsMounted(*root)
	drives := LoadNetDrives(*state)
	if req, ok, err := NetRequestDoc(*state).Take(); ok {
		if err == nil && time.Since(time.Unix(req.At, 0)) < NetRequestLimit {
			res := NetResult{ID: req.ID}
			if mounted || req.Action == "care" {
				drives, res = n.do(req, drives, res)
			} else {
				res.Error = "Plug the NAS's own drive back in first, or mount it again from the NAS page."
			}
			n.write(NetResultFile, res)
		}
	}
	if !mounted {
		log.Print("[netdrives] the main drive isn't mounted; the drives are checked once it is")
		return
	}
	for i := range drives {
		n.refresh(&drives[i], false)
	}
	n.write(NetDrivesFile, drives)
	if !slices.ContainsFunc(drives, func(d NetDrive) bool { return d.Backup }) && LoadBackupState(*state).State != "not-set-up" {
		n.write(BackupFile, backupState{State: "not-set-up"})
	}
}

// NetRequestDoc is the one request waiting for the root side: V-alt writes it, RunNetDrives takes it.
func NetRequestDoc(state string) Doc[NetRequest] {
	return Doc[NetRequest]{Path: filepath.Join(state, NetRequestFile), Perm: 0o600}
}

type NetRoot struct {
	state, root, units string
	uid, gid           int
}

// write replaces a record in the state folder, under its lock (Doc), handing it to V-alt's user.
func (n *NetRoot) write(name string, v any) {
	b, _ := json.Marshal(v)
	p := filepath.Join(n.state, name)
	unlock := Doc[json.RawMessage]{Path: p}.Lock()
	defer unlock()
	if err := WriteFileAtomic(p, b, 0o644); err != nil {
		log.Printf("[netdrives] %v", err)
		return
	}
	_ = os.Chown(p, n.uid, n.gid)
}

// backup changes the backup's record under its lock: the drives side and the copy itself (RunBackup) both write
// it, and the drives side never puts "waiting" over a copy that's running.
func (n *NetRoot) backup(change func(*backupState)) {
	p := filepath.Join(n.state, BackupFile)
	unlock := Doc[backupState]{Path: p}.Lock()
	st := LoadBackupState(n.state)
	change(&st)
	b, _ := json.Marshal(st)
	err := WriteFileAtomic(p, b, 0o644)
	unlock()
	if err != nil {
		log.Printf("[backup] %v", err)
		return
	}
	_ = os.Chown(p, n.uid, n.gid)
}

// waitingFor is the record of a backup drive with no copy yet, unless one is being made right now.
func waitingFor(drive string) func(*backupState) {
	return func(st *backupState) {
		if st.State == "running" {
			log.Printf("[backup] a copy is running: %s waits for it", drive)
			return
		}
		*st = backupState{State: "waiting", Drive: drive}
	}
}

func (n *NetRoot) do(req NetRequest, drives []NetDrive, res NetResult) ([]NetDrive, NetResult) {
	fail := func(msg string) ([]NetDrive, NetResult) { res.Error = msg; return drives, res }
	switch req.Action {
	case "look":
		shares, err := listShares(req.Host, req.User, req.Password)
		if err != nil {
			return fail(err.Error())
		}
		res.OK, res.Shares = true, shares
	case "add":
		d := NetDrive{ID: RandomID(), Name: req.Name, Host: req.Host, Share: req.Share, User: req.User, Added: time.Now().Unix(), Backup: req.Backup}
		creds := filepath.Join(netCredsDir, d.ID)
		if err := os.MkdirAll(netCredsDir, 0o700); err != nil {
			return fail("The NAS couldn't keep the sign-in.")
		}
		if err := os.WriteFile(creds, CredsText(req.User, req.Password), 0o600); err != nil {
			return fail("The NAS couldn't keep the sign-in.")
		}
		v, err := n.tryVersions(d, creds)
		if err != nil {
			_ = os.Remove(creds)
			return fail(err.Error())
		}
		d.Version = v
		if out, err := exec.Command("mount", "-t", "cifs", smbWhat(d), netTestDir, "-o", n.options(d, creds, v)).CombinedOutput(); err != nil {
			log.Printf("[netdrives] %s", out)
			_ = os.Remove(creds)
			return fail("The NAS couldn't open that drive.")
		}
		folder, err := findWritable(netTestDir)
		_, _ = RunCommand(UnmountLimit, "umount", netTestDir)
		if err != nil {
			_ = os.Remove(creds)
			return fail(err.Error())
		}
		d.Folder = folder
		if err := n.mountUnit(d, creds); err != nil {
			_ = os.Remove(creds)
			return fail(err.Error())
		}
		n.refresh(&d, true)
		drives = append(drives, d)
		res.OK, res.Drive = true, d.ID
		if d.Backup {
			// The first copy starts now rather than tonight.
			n.backup(waitingFor(d.Name))
			_ = startBackupNow(n.state)
		}
	case "remove":
		i := slices.IndexFunc(drives, func(d NetDrive) bool { return d.ID == req.Drive })
		if i < 0 {
			return fail("That drive isn't connected.")
		}
		d := drives[i]
		unit := n.unitName(d)
		_ = Systemctl("disable", "--now", unit)
		if IsMounted(n.where(d)) {
			return fail("The drive is in use. Close anything playing from it and try again.")
		}
		_ = os.Remove(filepath.Join(n.units, unit))
		_ = Systemctl("daemon-reload")
		_ = os.Remove(filepath.Join(netCredsDir, d.ID))
		_ = os.Remove(n.where(d)) // only goes if it's the empty folder the drive was on
		drives = slices.Delete(drives, i, i+1)
		res.OK = true
	case "use":
		// Moving a drive between Files and the backup: mounted again in its new place; nothing on it changes.
		i := slices.IndexFunc(drives, func(d NetDrive) bool { return d.ID == req.Drive })
		if i < 0 {
			return fail("That drive isn't connected.")
		}
		d := drives[i]
		if req.Backup && active("vault-erase-"+d.ID) {
			return fail("It's being erased. Try again once that's done.")
		}
		if d.Backup && active("vault-backup.service") {
			return fail("A backup is being copied onto it. Try again once it's done.")
		}
		old := n.unitName(d)
		_ = Systemctl("disable", "--now", old)
		if IsMounted(n.where(d)) {
			return fail("The drive is in use. Close anything open from it and try again.")
		}
		_ = os.Remove(filepath.Join(n.units, old))
		_ = os.Remove(n.where(d))
		d.Backup = req.Backup
		if err := n.mountUnit(d, filepath.Join(netCredsDir, d.ID)); err != nil {
			return fail(err.Error())
		}
		n.refresh(&d, false)
		drives[i] = d
		if d.Backup {
			n.backup(waitingFor(d.Name))
			_ = startBackupNow(n.state)
		}
		res.OK, res.Drive = true, d.ID
	case "erase":
		i := slices.IndexFunc(drives, func(d NetDrive) bool { return d.ID == req.Drive })
		if i < 0 || drives[i].State != "connected" || !IsMounted(n.where(drives[i])) {
			return fail("The drive can't be reached right now.")
		}
		if drives[i].Erasing {
			return fail("It's being erased already.")
		}
		if drives[i].Backup && active("vault-backup.service") {
			return fail("A backup is being copied onto it. Try again once it's done.")
		}
		// Deleting tens of thousands of files over the network takes a while, so it runs on its own.
		if out, err := exec.Command("systemd-run", "--unit=vault-erase-"+drives[i].ID, "--collect", "--quiet", "--nice=10",
			"find", n.where(drives[i]), "-mindepth", "1", "-delete").CombinedOutput(); err != nil {
			log.Printf("[netdrives] erase: %v %s", err, out)
			return fail("The drive couldn't be erased.")
		}
		drives[i].Erasing = true
		if drives[i].Backup {
			n.backup(waitingFor(drives[i].Name))
		}
		res.OK, res.Drive = true, req.Drive
	case "care":
		if err := Systemctl("start", "--no-block", "vault-care@"+req.Job+".service"); err != nil {
			return fail("That couldn't be started.")
		}
		res.OK = true
	case "backup-now":
		if err := startBackupNow(n.state); err != nil {
			return fail("The backup couldn't be started.")
		}
		res.OK, res.Drive = true, req.Drive
	case "speed":
		i := slices.IndexFunc(drives, func(d NetDrive) bool { return d.ID == req.Drive })
		if i < 0 {
			return fail("That drive isn't connected.")
		}
		n.refresh(&drives[i], true)
		if drives[i].State != "connected" {
			return fail("The drive can't be reached right now.")
		}
		res.OK, res.Drive = true, req.Drive
	}
	return drives, res
}

func CredsText(user, pass string) []byte {
	if user == "" {
		user = "guest"
	}
	return []byte("username=" + user + "\npassword=" + pass + "\n")
}

// listShares asks a computer which folders it shares.
func listShares(host, user, pass string) ([]string, error) {
	auth, err := os.CreateTemp("", "vault-smb")
	if err != nil {
		return nil, err
	}
	defer os.Remove(auth.Name())
	_ = auth.Chmod(0o600)
	if user == "" {
		user = "guest"
	}
	fmt.Fprintf(auth, "username = %s\npassword = %s\n", user, pass)
	auth.Close()
	var out []byte
	for _, opts := range [][]string{nil, {"--option=client min protocol=NT1"}} {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		cmd := exec.CommandContext(ctx, "smbclient", append([]string{"-g", "-L", "//" + host, "-A", auth.Name()}, opts...)...)
		out, err = cmd.CombinedOutput()
		cancel()
		if err == nil {
			break
		}
	}
	text := string(out)
	switch {
	case strings.Contains(text, "LOGON_FAILURE") || strings.Contains(text, "ACCESS_DENIED"):
		return nil, errors.New("The username or password wasn't accepted.")
	case err != nil && (strings.Contains(text, "Connection refused") || strings.Contains(text, "timed out") || strings.Contains(text, "UNREACHABLE")):
		return nil, errors.New("Nothing at that address shares drives. Check that sharing (Samba) is on and the drive is plugged in.")
	}
	var shares []string
	for _, l := range strings.Split(text, "\n") {
		if name, ok := strings.CutPrefix(l, "Disk|"); ok {
			name, _, _ = strings.Cut(name, "|")
			if name != "" && !strings.HasSuffix(name, "$") {
				shares = append(shares, name)
			}
		}
	}
	if len(shares) == 0 {
		if err != nil {
			return nil, errors.New("The NAS couldn't reach anything shared at that address.")
		}
		return nil, errors.New("It answered, but shares no drives. Check that the drive is plugged in.")
	}
	return shares, nil
}

func smbWhat(d NetDrive) string {
	if d.Folder != "" {
		return "//" + d.Host + "/" + d.Share + "/" + d.Folder
	}
	return "//" + d.Host + "/" + d.Share
}

// writable says whether a folder takes a few MB: a router's own space takes the first one and then is full, and a
// drive it shares read-only takes none.
func writable(dir string) bool {
	p := filepath.Join(dir, ".vault-write-test")
	defer os.Remove(p)
	f, err := os.Create(p)
	if err != nil {
		return false
	}
	buf := make([]byte, 1<<20)
	for i := 0; i < 4; i++ {
		if _, err := f.Write(buf); err != nil {
			f.Close()
			return false
		}
	}
	return f.Sync() == nil && f.Close() == nil
}

// findWritable looks, on the share mounted at dir, for where files can be kept: the share itself, or the drive's
// folder within it (the biggest that takes files, when a router shares several).
func findWritable(dir string) (string, error) {
	if writable(dir) {
		return "", nil
	}
	items, _ := os.ReadDir(dir)
	best, bestSize := "", int64(-1)
	for _, it := range items {
		if !it.IsDir() || strings.HasPrefix(it.Name(), ".") || strings.ContainsAny(it.Name(), ",\\") {
			continue
		}
		sub := filepath.Join(dir, it.Name())
		if !writable(sub) {
			continue
		}
		var r statfsResult
		statfsInto(sub, &r)
		if r.free > bestSize {
			best, bestSize = it.Name(), r.free
		}
	}
	if best == "" {
		return "", errors.New("The drive only lets files be read, not added. If it came from a Windows PC, format it (NTFS) and plug it in again.")
	}
	return best, nil
}

func (n *NetRoot) options(d NetDrive, creds, version string) string {
	return fmt.Sprintf("credentials=%s,vers=%s,uid=%d,gid=%d,file_mode=0664,dir_mode=0775,iocharset=utf8,soft,echo_interval=10,noserverino,nobrl,_netdev,nofail",
		creds, version, n.uid, n.gid)
}

// tryVersions finds the newest SMB the drive answers to: a router may offer only the first one.
func (n *NetRoot) tryVersions(d NetDrive, creds string) (string, error) {
	_ = os.MkdirAll(netTestDir, 0o700)
	var last string
	for _, v := range []string{"3.0", "2.1", "2.0", "1.0"} {
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		out, err := exec.CommandContext(ctx, "mount", "-t", "cifs", smbWhat(d), netTestDir, "-o", n.options(d, creds, v)).CombinedOutput()
		cancel()
		if err == nil {
			_, _ = RunCommand(UnmountLimit, "umount", netTestDir)
			return v, nil
		}
		last = string(out)
		if strings.Contains(last, "Permission denied") || strings.Contains(last, "error(13)") {
			return "", errors.New("The username or password wasn't accepted.")
		}
		if strings.Contains(last, "No such file") || strings.Contains(last, "error(2)") {
			return "", errors.New("That drive isn't shared any more.")
		}
	}
	log.Printf("[netdrives] couldn't mount %s: %s", smbWhat(d), last)
	return "", errors.New("The NAS couldn't open that drive.")
}

// where a drive is mounted: in the NAS's folders, or for the backup, outside them.
func (n *NetRoot) where(d NetDrive) string {
	if d.Backup {
		return BackupMount
	}
	return filepath.Join(n.root, d.Name)
}

func (n *NetRoot) unitName(d NetDrive) string {
	out, err := exec.Command("systemd-escape", "--path", "--suffix=mount", n.where(d)).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// mountUnit has systemd keep the drive mounted at its folder, from start-up on.
func (n *NetRoot) mountUnit(d NetDrive, creds string) error {
	unit := n.unitName(d)
	if unit == "" {
		return errors.New("The NAS couldn't set the drive up.")
	}
	where := n.where(d)
	if err := os.MkdirAll(where, 0o755); err != nil {
		return errors.New("The NAS couldn't make the drive's folder.")
	}
	_ = os.Chown(where, n.uid, n.gid)
	text := fmt.Sprintf(`[Unit]
Description=Network drive %s for V-alt
After=network-online.target
Wants=network-online.target

[Mount]
What=%s
Where=%s
Type=cifs
Options=%s
TimeoutSec=40

[Install]
WantedBy=remote-fs.target
`, d.Name, strings.ReplaceAll(smbWhat(d), " ", `\x20`), where, n.options(d, creds, d.Version))
	if err := os.WriteFile(filepath.Join(n.units, unit), []byte(text), 0o644); err != nil {
		return errors.New("The NAS couldn't set the drive up.")
	}
	_ = Systemctl("daemon-reload")
	if err := Systemctl("enable", "--now", unit); err != nil {
		log.Printf("[netdrives] %s: %v", unit, err)
		_ = Systemctl("disable", unit)
		_ = os.Remove(filepath.Join(n.units, unit))
		_ = Systemctl("daemon-reload")
		_ = os.Remove(where)
		return errors.New("The NAS couldn't keep the drive connected.")
	}
	return nil
}

// refresh reconnects a drive that dropped (the router restarted, say), reads its room, and, if asked, its speed.
func (n *NetRoot) refresh(d *NetDrive, speed bool) {
	where := n.where(*d)
	if !IsMounted(where) {
		_ = Systemctl("restart", n.unitName(*d))
	}
	d.Checked = time.Now().Unix()
	if d.Erasing && !active("vault-erase-"+d.ID) {
		d.Erasing = false
	}
	if !IsMounted(where) {
		d.State, d.Error = "offline", "Can't be reached. The NAS tries again every few minutes."
		return
	}
	done := make(chan bool, 1)
	var st syscall.Statfs_t
	go func() { done <- syscall.Statfs(where, &st) == nil }()
	select {
	case ok := <-done:
		if !ok {
			d.State, d.Error = "offline", "Connected, but not answering."
			return
		}
	case <-time.After(20 * time.Second):
		d.State, d.Error = "offline", "Connected, but not answering."
		return
	}
	d.State, d.Error = "connected", ""
	if d.Erasing {
		d.Error = "Erasing everything on it…"
	}
	d.Size, d.Free = int64(st.Blocks)*int64(st.Bsize), int64(st.Bavail)*int64(st.Bsize)
	if speed {
		d.WriteMB, d.ReadMB = measureSpeed(where)
	}
}

// measureSpeed writes 32 MB to the drive and reads it back, past the Pi's memory, and removes it.
func measureSpeed(dir string) (write, read float64) {
	const size = 32 << 20
	p := filepath.Join(dir, ".vault-speed-test")
	defer os.Remove(p)
	f, err := os.Create(p)
	if err != nil {
		return 0, 0
	}
	buf := make([]byte, 1<<20)
	for i := range buf {
		buf[i] = byte(i * 7)
	}
	start := time.Now()
	for i := 0; i < size/len(buf); i++ {
		if _, err := f.Write(buf); err != nil {
			f.Close()
			return 0, 0
		}
	}
	if f.Sync() != nil || f.Close() != nil {
		return 0, 0
	}
	write = size / 1e6 / time.Since(start).Seconds()
	_ = os.WriteFile("/proc/sys/vm/drop_caches", []byte("1"), 0o200)
	start = time.Now()
	if f, err = os.Open(p); err != nil {
		return write, 0
	}
	got, _ := io.Copy(io.Discard, f)
	f.Close()
	if got == size {
		read = size / 1e6 / time.Since(start).Seconds()
	}
	return float64(int(write*10)) / 10, float64(int(read*10)) / 10
}

// V-alt's systemd units, by what they're for. The care jobs and the health check use these lists, and deploy.sh
// asks for them (vault units <group>), so a unit is named in one place.
var (
	// Services are always running and are restarted when V-alt is updated.
	Services = []string{"vault.service", "vault-links.service", "vault-home.service"}
	// Triggers start V-alt's jobs on a timer or when a file changes. All are on.
	Triggers = []string{"vault-health.timer", "vault-health.path", "vault-users.path", "vault-netdrives.path", "vault-netdrives.timer",
		"vault-backup.timer", "vault-care-drive-short.timer", "vault-care-drive-long.timer", "vault-care-sd-backup.timer", "vault-care-updates.timer"}
	// DriveChecks would mount the drive again, so they stop first while it's being let go.
	DriveChecks = []string{"vault-health.timer", "vault-health.path", "vault-backup.timer", "vault-care-sd-backup.timer", "vault-netdrives.timer"}
	// DriveWriters are everything that may be writing to the drive.
	DriveWriters = []string{"vault-backup.service", "vault-care@sd-backup.service", "vault-care@sd-auto.service", "vault-care@drive-short.service",
		"vault-care@drive-long.service", "vault-health.service", "vault-torrents.service", "vault-downloads.service", "vault@*.service",
		"vault-links.service", "vault.service"}
	// NeedDrive start once the drive is mounted.
	NeedDrive = []string{"vault-torrents.service", "vault-downloads.service", "vault-users.service", "vault-links.service"}
)

var unitGroups = map[string][]string{"services": Services, "triggers": Triggers, "drive-checks": DriveChecks,
	"drive-writers": DriveWriters, "need-drive": NeedDrive}

// with adds units to a list without changing it.
func with(list []string, more ...string) []string {
	return append(append([]string{}, list...), more...)
}

// How long a step on the Pi may take before it's given up on. A drive that has stopped answering can leave any of
// these waiting for ever; V-alt says so and carries on rather than hanging with it.
const (
	StopLimit    = 60 * time.Second // starting or stopping services, which may have to let go of the drive first
	UnmountLimit = 30 * time.Second // writing out what's in memory and unmounting
	DiskLimit    = 15 * time.Second // asking about a disk or telling it to park
	MountLimit   = 90 * time.Second // mounting, which may first replay the drive's journal
)

// ErrBusy is a step that ran out of time. Nothing was half done: each step either happens or doesn't.
var ErrBusy = errors.New("The drive is busy. Nothing was lost; try again.")

// RunCommand runs a command on the Pi, for at most limit, and says what it printed. If it fails, the error says what it
// said; if it ran out of time, the error is ErrBusy.
func RunCommand(limit time.Duration, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).Output()
	switch {
	case ctx.Err() != nil:
		return string(out), fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), ErrBusy)
	case err != nil:
		var ee *exec.ExitError
		if errors.As(err, &ee) && len(ee.Stderr) > 0 {
			return string(out), fmt.Errorf("%s %s: %v: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(ee.Stderr)))
		}
		return string(out), fmt.Errorf("%s %s: %v", name, strings.Join(args, " "), err)
	}
	return string(out), nil
}

// Systemctl starts, stops or asks about services, within StopLimit.
func Systemctl(args ...string) error {
	_, err := RunCommand(StopLimit, "systemctl", args...)
	return err
}

// active says whether a service is running.
func active(unit string) bool { return Systemctl("is-active", "--quiet", unit) == nil }

// V-alt updates itself from its GitHub releases, with the system's updates and under the same switch. A release
// carries release.json (its version, and its Android app's), one download per processor (the program, its units and
// the installer), the app for 64-bit phones and for 32-bit TVs, and SHA256SUMS. The NAS fetches what it needs, checks
// each file against SHA256SUMS, puts the app where phones get it (they never go to GitHub themselves), then runs the
// release's own installer, which replaces the program and its units and restarts V-alt.

// releases is where releases come from: GitHub's, or a mirror laid out the same way (VALT_RELEASES).
func releases() string {
	if u := os.Getenv("VALT_RELEASES"); u != "" {
		return strings.TrimSuffix(u, "/")
	}
	return "https://github.com/" + Repo + "/releases"
}

type valtRelease struct {
	Version string `json:"version"` // its tag: v1.2.3
	App     struct {
		Version int    `json:"version"` // the APK's versionCode
		Name    string `json:"name"`
	} `json:"app"`
}

var releaseClient = &http.Client{Timeout: 15 * time.Minute}

// errConverting: a film is being converted, and restarting V-alt would start it again from the beginning.
var errConverting = errors.New("a film is being converted")

func fetchTo(url string, w io.Writer, limit int64) error {
	req, _ := http.NewRequest("GET", url, nil)
	req.Header.Set("User-Agent", "V-alt/"+Version)
	resp, err := releaseClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", url, resp.Status)
	}
	n, err := io.Copy(w, io.LimitReader(resp.Body, limit+1))
	if err == nil && n > limit {
		err = fmt.Errorf("%s: larger than %d bytes", url, limit)
	}
	return err
}

// latestValt reads the newest release's release.json.
func latestValt() (valtRelease, error) {
	var b strings.Builder
	var r valtRelease
	if err := fetchTo(releases()+"/latest/download/release.json", &b, 64<<10); err != nil {
		return r, err
	}
	if err := json.Unmarshal([]byte(b.String()), &r); err != nil || !strings.HasPrefix(r.Version, "v") {
		return r, fmt.Errorf("release.json: unexpected %q", Tail(b.String(), 200))
	}
	return r, nil
}

// semver reads v1.2.3 (and v1.2.3-anything, as 1.2.3).
func semver(v string) ([3]int, bool) {
	var out [3]int
	v, _, _ = strings.Cut(strings.TrimPrefix(v, "v"), "-")
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return out, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

// newerValt says whether the release tag is newer than the running version. A build from source that isn't a
// release ("dev", a bare commit) counts as older than any; one built past a release (v1.2.3-4-gabc) as that release.
func newerValt(tag, have string) bool {
	t, ok := semver(tag)
	if !ok {
		return false
	}
	h, ok := semver(have)
	if !ok {
		return true
	}
	for i := range t {
		if t[i] != h[i] {
			return t[i] > h[i]
		}
	}
	return false
}

// valtArch names this machine's download, as install.sh does.
func valtArch() (string, error) {
	out, err := exec.Command("uname", "-m").Output()
	if err != nil {
		return "", err
	}
	switch m := strings.TrimSpace(string(out)); m {
	case "armv6l":
		return "armv6", nil
	case "armv7l":
		return "armv7", nil
	case "aarch64", "arm64":
		return "arm64", nil
	case "x86_64", "amd64":
		return "amd64", nil
	default:
		return "", fmt.Errorf("no V-alt download for %s", m)
	}
}

// fetchChecked downloads each named file of the release into dir, and checks it against the release's SHA256SUMS.
func fetchChecked(tag, dir string, names ...string) error {
	base := releases() + "/download/" + tag + "/"
	var sums strings.Builder
	if err := fetchTo(base+"SHA256SUMS", &sums, 64<<10); err != nil {
		return err
	}
	want := map[string]string{}
	sc := bufio.NewScanner(strings.NewReader(sums.String()))
	for sc.Scan() {
		if f := strings.Fields(sc.Text()); len(f) == 2 {
			want[strings.TrimPrefix(strings.TrimPrefix(f[1], "*"), "./")] = f[0]
		}
	}
	for _, n := range names {
		if want[n] == "" {
			return fmt.Errorf("%s isn't in the release's SHA256SUMS", n)
		}
		f, err := os.Create(filepath.Join(dir, n))
		if err != nil {
			return err
		}
		h := sha256.New()
		err = fetchTo(base+n, io.MultiWriter(f, h), 512<<20)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return err
		}
		if got := hex.EncodeToString(h.Sum(nil)); got != want[n] {
			return fmt.Errorf("%s: its checksum doesn't match the release's", n)
		}
	}
	return nil
}

// updateApp puts the release's Android app where phones get it, when it's newer than the one there: both APKs
// first, version.json last, so a phone never sees a version before its file is there. Owned by V-alt's user.
func updateApp(state string, r valtRelease) error {
	if r.App.Version == 0 {
		return nil // a release without the app
	}
	dir := filepath.Join(state, "app")
	var have struct{ Version int }
	if ReadJSONFile(filepath.Join(dir, "version.json"), &have) && have.Version >= r.App.Version {
		return nil
	}
	st, err := os.Stat(state)
	if err != nil {
		return err
	}
	uid, gid := int(st.Sys().(*syscall.Stat_t).Uid), int(st.Sys().(*syscall.Stat_t).Gid)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	_ = os.Chown(dir, uid, gid)
	tmp, err := os.MkdirTemp(dir, ".new-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if err := fetchChecked(r.Version, tmp, "valt-android-arm64.apk", "valt-android-armv7.apk"); err != nil {
		return err
	}
	b, _ := json.Marshal(map[string]any{"version": r.App.Version, "name": r.App.Name})
	if err := os.WriteFile(filepath.Join(tmp, "version.json"), b, 0o644); err != nil {
		return err
	}
	for _, m := range [][2]string{{"valt-android-arm64.apk", "vault.apk"}, {"valt-android-armv7.apk", "vault-armv7.apk"}, {"version.json", "version.json"}} {
		p := filepath.Join(tmp, m[0])
		_ = os.Chmod(p, 0o644)
		_ = os.Chown(p, uid, gid)
		if err := os.Rename(p, filepath.Join(dir, m[1])); err != nil {
			return err
		}
	}
	log.Printf("[care] updates: the app is now %s", r.App.Name)
	return nil
}

// upgradeValt installs the release: its program and units, through the installer that came with it, which restarts
// V-alt. Not while a film is being converted.
func upgradeValt(state string, r valtRelease) error {
	if nasConverting(state) {
		return errConverting
	}
	arch, err := valtArch()
	if err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("/var/tmp", "valt-update-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	name := "valt-linux-" + arch + ".tar.gz"
	if err := fetchChecked(r.Version, tmp, name); err != nil {
		return err
	}
	files := filepath.Join(tmp, "files")
	if err := os.Mkdir(files, 0o755); err != nil {
		return err
	}
	if out, err := exec.Command("tar", "-xzf", filepath.Join(tmp, name), "-C", files).CombinedOutput(); err != nil {
		return fmt.Errorf("unpacking: %v %s", err, out)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", filepath.Join(files, "install.sh"))
	cmd.Env = append(os.Environ(), "VALT_UPGRADE=1", "VALT_FROM="+files, "DEBIAN_FRONTEND=noninteractive")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("installer: %v %s", err, Tail(string(out), 1500))
	}
	log.Printf("[care] updates: V-alt is now %s", r.Version)
	return nil
}

// checkValt notes whether a newer V-alt is out, for the list of updates waiting.
func checkValt(c *careState, r valtRelease, err error) {
	c.Updates.Valt, c.Updates.ValtNew = Version, ""
	if err == nil && newerValt(r.Version, Version) {
		c.Updates.ValtNew = r.Version
		c.Updates.Available = append(c.Updates.Available, "V-alt "+r.Version)
	}
}

// valtEvery is how often V-alt's own releases are looked for: fixes reach the NAS within hours, not at the next
// weekly run. valtNight is when one installs by itself (with automatic updates on): V-alt restarts for a few
// seconds, so not while anyone is likely to be watching.
const valtEvery = 6 * time.Hour

func valtNight(t time.Time) bool { return t.Hour() >= 1 && t.Hour() < 7 }

// valtReleases looks for a newer V-alt every few hours. With automatic updates on, one found installs at night
// (found during the day, it waits for the night: the check runs every few minutes then); otherwise it's shown
// waiting, for the owner's tap. Quiet when GitHub can't be reached: looked for again later.
func valtReleases(state string, now time.Time) {
	c := LoadCare(state)
	if c.Updates.State == "running" || c.Updates.Checking {
		return
	}
	auto := AutoUpdates(state)
	waiting := c.Updates.ValtNew != "" && newerValt(c.Updates.ValtNew, Version)
	if now.Sub(time.Unix(c.Updates.ValtChecked, 0)) < valtEvery && !(waiting && auto && valtNight(now)) {
		return
	}
	updateCare(state, func(c *careState) { c.Updates.ValtChecked = now.Unix() })
	r, err := latestValt()
	if err != nil {
		log.Printf("[care] V-alt releases: %v", err)
		return
	}
	if !newerValt(r.Version, Version) {
		updateCare(state, func(c *careState) { c.Updates.Valt, c.Updates.ValtNew = Version, "" })
		return
	}
	if !auto || !valtNight(now) {
		log.Printf("[care] V-alt %s is out: waiting (%s)", r.Version, map[bool]string{true: "installs tonight", false: "for the owner"}[auto])
		updateCare(state, func(c *careState) {
			c.Updates.Available = slices.DeleteFunc(c.Updates.Available, func(a string) bool { return strings.HasPrefix(a, "V-alt ") })
			checkValt(c, r, nil)
		})
		return
	}
	log.Printf("[care] V-alt %s is out: installing", r.Version)
	_, err = installValt(state)
	updateCare(state, func(c *careState) {
		c.Updates.Available = slices.DeleteFunc(c.Updates.Available, func(a string) bool { return strings.HasPrefix(a, "V-alt ") })
		switch {
		case errors.Is(err, errConverting):
			checkValt(c, r, nil) // tried again in a few minutes, once the film is done
		case err != nil:
			checkValt(c, r, nil)
			c.Updates.Error = err.Error()
		default:
			c.Updates.Valt, c.Updates.ValtNew = r.Version, ""
		}
	})
}

// installValt brings V-alt and its app up to the newest release, if they aren't. The error is for the owner.
func installValt(state string) (valtRelease, error) {
	r, err := latestValt()
	if err != nil {
		log.Printf("[care] updates: V-alt: %v", err)
		return r, errors.New("The NAS couldn't reach GitHub for V-alt's updates. It tries again in a few hours.")
	}
	if err := updateApp(state, r); err != nil {
		log.Printf("[care] updates: the app: %v", err)
		return r, errors.New("V-alt's app didn't update. The NAS tries again in a few hours.")
	}
	if !newerValt(r.Version, Version) {
		return r, nil
	}
	if err := upgradeValt(state, r); err != nil {
		if errors.Is(err, errConverting) {
			return r, err
		}
		log.Printf("[care] updates: V-alt %s: %v", r.Version, err)
		return r, errors.New("V-alt's update didn't install. The NAS tries again in a few hours.")
	}
	return r, nil
}

// This part (workload) is the Pi's rules for long drive work: repackaging films, putting subtitles inside them,
// trickplay frames, previews made ahead. A Pi 2 shares one power supply with its USB drive, and heavy drive work
// at the wrong moment has made the drive drop off and the Pi freeze. So long work runs one job at a time (the heavy
// lane), starts only when the Pi is calm and nobody is watching, and steps aside when that changes.
//
// The rules read the Pi through Sensors: the real ones on the Pi, made-up ones in tests.
// The drive: long work starts only at StartDriveMax °C or cooler, and pauses once it reaches StopDriveTemp, so a
// drive in a warm case cools between jobs rather than climbing to its limit (55 °C).
const (
	StartDriveMax = 48
	StopDriveTemp = 54
)

// The Pi: how busy it may be (its 1-minute load) for long work to start, and for work already running (which raises
// the load itself) to carry on; and how hot its processor may get.
const (
	startLoad = 2.5
	keepLoad  = 6
	maxCPUC   = 65
)

// watchingFor is how long after the last request for a film someone still counts as watching: players pause
// between requests.
const watchingFor = 2 * time.Minute

// filmInUseFor is how long after anyone last had a film open its file may be replaced (by a converted copy).
const filmInUseFor = 10 * time.Minute

// Sensors are what the rules read. Each says false when it can't tell, and the rules then don't hold anything back.
type Sensors struct {
	CPUTempC    func() (float64, bool)
	Load1       func() (float64, bool)
	PowerShort  func() bool        // the supply has dipped too low: heavy disk work can freeze the Pi
	DriveTempC  func() (int, bool) // as the health check last read it
	DriveAsleep func() bool        // spun down, as the health check last saw it
	// Every V-alt on the Pi (the owner's and each person's) runs its own heavy work: each notes when it's sending a
	// film (Stamp, every 30 s while it is, with the films sent in the last filmInUseFor), and each one's work steps
	// aside while any of them is (OthersWatching).
	Stamp          func(films []string)
	OthersWatching func() bool
	Previews       func() int64 // thumbnails being made now for someone browsing
	Night          func() bool  // the night window (1 to 7 in the morning) the nightly jobs keep to
}

// Workload holds the heavy lane and who is watching, and answers the rules.
type Workload struct {
	Sensors Sensors
	// Lane is a file every V-alt on the Pi can open (the owner's state folder): whoever holds a lock on it runs the
	// one heavy job on the Pi, so the owner's and each person's V-alt take turns. "": this V-alt's own lane only.
	Lane       string
	heavy      chan struct{}
	streams    atomic.Int64
	lastStream atomic.Int64
	sent       sync.Map // library path → when it was last being sent (unix seconds)
}

func NewWorkload(s Sensors) *Workload {
	return &Workload{Sensors: s, heavy: make(chan struct{}, 1)}
}

// Take waits for the heavy lane; release gives it back. ok is false if ctx ended first.
func (w *Workload) Take(ctx context.Context) (release func(), ok bool) {
	select {
	case w.heavy <- struct{}{}:
	case <-ctx.Done():
		return func() {}, false
	}
	if w.Lane == "" {
		return func() { <-w.heavy }, true
	}
	// Then the Pi's lane, shared by every V-alt: a lock on the file, taken through a read-only handle (a person's
	// V-alt can't write the owner's folder, and needn't to lock).
	f, err := os.Open(w.Lane)
	if err != nil {
		return func() { <-w.heavy }, true // no lane file (an older owner's V-alt): its own lane only
	}
	for waited := 0; ; waited++ {
		if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
			break
		}
		if waited == 0 {
			log.Printf("[work] another V-alt on the Pi is running a heavy job: waiting for it")
		}
		select {
		case <-ctx.Done():
			f.Close()
			<-w.heavy
			return func() {}, false
		case <-time.After(2 * time.Second):
		}
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
		<-w.heavy
	}, true
}

// Streaming notes that a file (a library path, or "") is being sent to someone, until done is called.
func (w *Workload) Streaming(film string) (done func()) {
	if film != "" {
		w.sent.Store(film, time.Now().Unix())
	}
	if w.streams.Add(1) == 1 && w.Sensors.Stamp != nil {
		// Said to the other V-alts while anything is being sent, every 30 s (and once more when it ends).
		go func() {
			for w.streams.Load() > 0 {
				w.Sensors.Stamp(w.recentFilms())
				time.Sleep(30 * time.Second)
			}
			w.Sensors.Stamp(w.recentFilms())
		}()
	}
	return func() {
		if film != "" {
			w.sent.Store(film, time.Now().Unix())
		}
		w.streams.Add(-1)
		w.lastStream.Store(time.Now().Unix())
	}
}

// recentFilms is what was sent in the last filmInUseFor.
func (w *Workload) recentFilms() []string {
	out := []string{}
	w.sent.Range(func(k, v any) bool {
		if time.Since(time.Unix(v.(int64), 0)) < filmInUseFor {
			out = append(out, k.(string))
		} else {
			w.sent.Delete(k)
		}
		return true
	})
	return out
}

// Watching says someone is playing or downloading a file, or was a moment ago.
func (w *Workload) Watching() bool {
	if w.streams.Load() > 0 || time.Since(time.Unix(w.lastStream.Load(), 0)) < watchingFor {
		return true
	}
	return w.Sensors.OthersWatching != nil && w.Sensors.OthersWatching()
}

// Night says whether it's the nightly jobs' window.
func (w *Workload) Night() bool { return w.Sensors.Night() }

// Quiet says long drive work may start: the Pi is calm, the drive awake, and nobody watching or browsing.
func (w *Workload) Quiet() bool {
	return w.Calm() && !w.Sensors.DriveAsleep() && !w.Watching() && w.Sensors.Previews() == 0
}

// Calm says the Pi has room to spare to start: the drive cool enough, the Pi not hot, busy or short on power.
func (w *Workload) Calm() bool { return w.calm(false) }

// calm is Calm for work about to start, or (running) for work already under way, which carries on until the drive
// reaches StopDriveTemp and past a higher load.
func (w *Workload) calm(running bool) bool {
	if t, ok := w.Sensors.DriveTempC(); ok {
		if running && t >= StopDriveTemp || !running && t > StartDriveMax {
			return false
		}
	}
	maxLoad := float64(startLoad)
	if running {
		maxLoad = keepLoad
	}
	if c, ok := w.Sensors.CPUTempC(); ok && c > maxCPUC {
		return false
	}
	if l, ok := w.Sensors.Load1(); ok && l > maxLoad {
		return false
	}
	return !w.Sensors.PowerShort()
}

// PauseReason says why work under way should step aside now, or "" if it needn't: "hot" (the drive has reached
// StopDriveTemp), "watching", "previews" (someone browsing), "disk" (othersReading: something else reading the drive
// hard) or "busy" (the Pi short of room or power).
func (w *Workload) PauseReason(othersReading bool) string {
	switch t, ok := w.Sensors.DriveTempC(); {
	case ok && t >= StopDriveTemp:
		return "hot"
	case w.Watching():
		return "watching"
	case w.Sensors.Previews() > 0:
		return "previews"
	case othersReading:
		return "disk"
	case !w.calm(true):
		return "busy"
	}
	return ""
}

// MayResume says paused work may carry on: what paused it (why) has passed. After heat, the drive must be back at
// StartDriveMax or cooler.
func (w *Workload) MayResume(why string) bool {
	if why == "hot" {
		return w.Calm() && !w.Watching() && w.Sensors.Previews() == 0
	}
	return w.PauseReason(false) == ""
}

// The Pi's own readings, shared with the health check.

// CPUTempC is the processor's temperature.
func CPUTempC() (float64, bool) {
	return firstNumberIn("/sys/class/thermal/thermal_zone0/temp", 1000)
}

// Load1 is the Pi's 1-minute load.
func Load1() (float64, bool) { return firstNumberIn("/proc/loadavg", 1) }

// PowerShort says the supply is under the Pi's limit now (the firmware's under-voltage alarm).
func PowerShort() bool {
	alarms, _ := filepath.Glob("/sys/devices/platform/soc/soc:firmware/raspberrypi-hwmon/hwmon/hwmon*/in0_lcrit_alarm")
	if len(alarms) == 0 {
		return false
	}
	b, err := os.ReadFile(alarms[0])
	return err == nil && strings.TrimSpace(string(b)) != "0"
}

// NightWindow is 1 to 7 in the morning, when the nightly jobs run so the drive rests by day.
func NightWindow() bool {
	h := time.Now().Hour()
	return h >= 1 && h < 7
}

func firstNumberIn(file string, scale float64) (float64, bool) {
	b, err := os.ReadFile(file)
	if err != nil {
		return 0, false
	}
	f := strings.Fields(string(b))
	if len(f) == 0 {
		return 0, false
	}
	v, err := strconv.ParseFloat(f[0], 64)
	if err != nil {
		return 0, false
	}
	return v / scale, true
}

// DiskStats is how many bytes a partition or disk (as /proc/diskstats names it, say "sda1") has read and written.
func DiskStats(name string) (read, written int64, ok bool) {
	b, _ := os.ReadFile("/proc/diskstats")
	for _, line := range strings.Split(string(b), "\n") {
		if f := strings.Fields(line); len(f) > 9 && name != "" && f[2] == name {
			r, _ := strconv.ParseInt(f[5], 10, 64)
			w, _ := strconv.ParseInt(f[9], 10, 64)
			return r * 512, w * 512, true
		}
	}
	return 0, 0, false
}

// PartitionOf names the partition a file is on, as /proc/diskstats calls it; empty where unknown.
func PartitionOf(file string) string {
	var st syscall.Stat_t
	if syscall.Stat(file, &st) != nil {
		return ""
	}
	dev := uint64(st.Dev)
	major := (dev>>8)&0xfff | (dev>>32)&^0xfff
	minor := dev&0xff | (dev>>12)&^0xff
	b, _ := os.ReadFile("/proc/diskstats")
	for _, line := range strings.Split(string(b), "\n") {
		if f := strings.Fields(line); len(f) > 5 && f[0] == strconv.FormatUint(major, 10) && f[1] == strconv.FormatUint(minor, 10) {
			return f[2]
		}
	}
	return ""
}

// How a command runs beside what people are doing: its processor and drive priority.
type Priority int

const (
	// ForSomeone: made while someone waits for it (a preview being looked at).
	ForSomeone Priority = iota
	// Background: long work nobody is waiting on (repackaging, trickplay frames, PDF previews).
	Background
	// Idle: only ever in time nobody else wants (previews made ahead, checks).
	Idle
)

// Command is a command line run at priority p.
func Command(p Priority, args ...string) []string {
	var pre []string
	switch p {
	case ForSomeone:
		pre = []string{"nice", "-n", "5", "ionice", "-c", "2", "-n", "4"}
	case Background:
		pre = []string{"nice", "-n", "10", "ionice", "-c", "2", "-n", "7"}
	default:
		pre = []string{"nice", "-n", "19", "ionice", "-c", "3"}
	}
	return append(pre, args...)
}
