package nas

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"vault/helpers"
	"vault/install"
)

// Looking after the NAS, Run as root by `vault care <job>` on a timer or when asked from the NAS page: the drive's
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
	} `json:"updates"`
}

func LoadCare(state string) careState {
	var c careState
	helpers.ReadJSONFile(filepath.Join(state, careFile), &c)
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
	if helpers.WriteFileAtomic(p, b, 0o644) == nil {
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
	state := fl.String("state", install.State, "V-alt's state folder")
	root := fl.String("root", install.Root, "the storage drive")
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
		// The check runs as the backup's own job, after the copy, so the two never Run at once.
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
			log.Printf("care: app: %v", err)
		} else if err := updateApp(*state, r); err != nil {
			log.Printf("care: app: %v", err)
		}
	case "eject":
		safeStop(*state, *root, false)
	case "poweroff":
		safeStop(*state, *root, true)
	case "mount":
		remount(*state, *root)
	case "restart":
		// Asked from the NAS page, after updates that need it: a clean restart in a moment, so the answer gets back.
		_, _ = Run(DiskLimit, "systemd-run", "--on-active=5", "--unit=vault-restart", "systemctl", "reboot")
	default:
		log.Fatalf("care: unknown job %q", fl.Arg(0))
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
		log.Printf("care: letting go of the drive: %v", err)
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
	if _, err := Run(UnmountLimit, "sync"); err != nil {
		giveUp(ErrBusy.Error(), err)
		return
	}
	var err error
	for i := 0; i < 5 && helpers.IsMounted(root); i++ {
		if _, err = Run(UnmountLimit, "umount", root); errors.Is(err, ErrBusy) {
			break
		} else if err != nil {
			time.Sleep(2 * time.Second)
		}
	}
	if errors.Is(err, ErrBusy) {
		giveUp(ErrBusy.Error(), err)
		return
	}
	if helpers.IsMounted(root) {
		users, _ := Run(DiskLimit, "fuser", "-vm", root)
		giveUp("Something was still using the drive, so it was left as it was. Nothing was turned off. Try again in a minute.",
			fmt.Errorf("still in use: %v %s", err, users))
		return
	}
	if dev != "" {
		// Parking the heads before the power goes, then letting the drive go so it isn't mounted again until it's
		// plugged in again.
		_, _ = Run(DiskLimit, "hdparm", "-y", dev)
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
	if helpers.IsMounted(root) {
		setPower("", "")
		return
	}
	setPower("mounting", "")
	src, _ := Run(DiskLimit, "findmnt", "--fstab", "-no", "SOURCE", root)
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
	if _, err := Run(MountLimit, "mount", root); err != nil || !helpers.IsMounted(root) {
		log.Printf("care: mount: %v", err)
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
	_, _ = Run(DiskLimit, "systemd-run", "--on-active=30", "--unit=vault-health-after-mount", "--collect", "systemctl", "start", "vault-health.service")
}

// mainDrive is the whole disk the NAS's drive is on, like /dev/sda.
func mainDrive(root string) string {
	out, err := Run(DiskLimit, "findmnt", "-no", "SOURCE", root)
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
	out, _ := Run(60*time.Second, "smartctl", append([]string{"-j", "-d", "sat"}, append(what, dev)...)...)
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
		log.Printf("care: drive test: %s", msg)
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
	if out, err := Run(60*time.Second, "smartctl", "-d", "sat", "-t", flag, dev); err != nil && !strings.Contains(out, "has begun") {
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
		log.Printf("care: sd backup: %s", msg)
	}
	setSD(func(c *careState) { c.SD.State, c.SD.Started, c.SD.Error = "running", start.Unix(), "" })
	if !helpers.IsMounted(BackupMount) {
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
	excludes := []string{"./var/swap", "./var/cache/apt/archives/*.deb", "./tmp/*", "./var/tmp/*", "." + install.State + "/subcache",
		"./var/lib/tailscale", "./root/vault.test", "./var/log/journal"}
	ex := ""
	for _, e := range excludes {
		ex += " --exclude=" + helpers.ShellQuote(e)
	}
	jobs := []struct{ dir, file string }{{"/", "system" + ext}, {"/boot/firmware", "boot" + ext}}
	var size int64
	for _, j := range jobs {
		out := filepath.Join(tmp, j.file)
		// tar reads the live system: a file changing while it's read is noted (exit 1) and still archived.
		script := fmt.Sprintf("set -o pipefail; nice -n 15 tar --one-file-system --numeric-owner --xattrs --acls -cpf - -C %s%s . | nice -n 15 %s > %s",
			helpers.ShellQuote(j.dir), ex, compress, helpers.ShellQuote(out))
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
		cmd := exec.CommandContext(ctx, "bash", "-c", script)
		msg, err := cmd.CombinedOutput()
		cancel()
		var exit *exec.ExitError
		if err != nil && !(errors.As(err, &exit) && exit.ExitCode() == 1) {
			log.Printf("care: sd backup: %v %s", err, helpers.Tail(string(msg), 1000))
			_ = os.RemoveAll(tmp)
			fail("The copy didn't finish. The backup drive may be full or was disconnected.")
			return
		}
		// Read back, to be sure what's on the backup drive is whole.
		test := "zstd -tq"
		if ext == ".tar.gz" {
			test = "gzip -t"
		}
		if err := exec.Command("bash", "-c", test+" "+helpers.ShellQuote(out)).Run(); err != nil {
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
	helpers.ReadJSONFile(filepath.Join(state, UpdateSettingsFile), &st)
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
		log.Printf("care: updates: check: %v %s", err, helpers.Tail(string(out), 1000))
		updateCare(state, func(c *careState) {
			c.Updates.Checking, c.Updates.Error = false, "The NAS couldn't reach the update servers. Check its internet connection."
		})
		return
	}
	list := waitingUpdates()
	r, verr := latestValt()
	if verr != nil {
		log.Printf("care: updates: V-alt: %v", verr)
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
		log.Printf("care: updates: %s %s", msg, helpers.Tail(out, 1500))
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
	if verr == nil && newerValt(r.Version, install.Version) {
		installed++
	}
	left := waitingUpdates()
	updateCare(state, func(c *careState) {
		c.Updates.State, c.Updates.Last, c.Updates.Took, c.Updates.Installed, c.Updates.Error = "ok", time.Now().Unix(), int64(time.Since(start).Seconds()), installed, ""
		c.Updates.Reboot, c.Updates.Checked, c.Updates.Available = restartNeeded(), time.Now().Unix(), left
		if errors.Is(verr, errConverting) { // still waiting: the next run installs it
			checkValt(c, r, nil)
			c.Updates.Error = "V-alt's update waits for a film to finish converting."
		} else if newerValt(r.Version, install.Version) {
			c.Updates.Valt, c.Updates.ValtNew = r.Version, ""
		} else {
			c.Updates.Valt, c.Updates.ValtNew = install.Version, ""
		}
	})
}

const restoreReadme = `This folder is a copy of the NAS's own system (its SD card), made by V-alt.

system.tar.* is everything on the card except swap and caches; boot.tar.* is the small start-up partition.

If the SD card ever fails:
 1. Write a fresh image of the same system the Pi ran (DietPi or Raspberry Pi OS; Raspberry Pi Imager works) onto
    a new card, and start the Pi with it.
 2. Copy this folder onto the Pi, and Run as root:  bash restore.sh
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

// Ejected says whether the drive was Ejected from the app, so its absence isn't an alarm.
func Ejected(raw []byte) bool {
	var c careState
	return len(raw) > 0 && json.Unmarshal(raw, &c) == nil && c.Power.State == "ejected"
}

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
