package nas

import (
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"vault/workload"

	"vault/helpers"
	"vault/install"
)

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
	s, ok := helpers.Doc[Status]{Path: p}.Load()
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

// staleMount says whether mountPoint is mounted from something other than the drive that's there now.
func staleMount(mountPoint, devPath string) bool {
	from, err := Run(DiskLimit, "findmnt", "-no", "SOURCE", mountPoint)
	now, err2 := filepath.EvalSymlinks(devPath)
	from = strings.TrimSpace(from)
	return err == nil && err2 == nil && from != "" && from != now
}

// The result is named so the spin-down step, which runs last, can still change what is returned.
func collectDrive(mountPoint string, prev Status) (d DriveStatus) {
	d = DriveStatus{State: "missing", PeakTempC: prev.Drive.PeakTempC}
	src, _ := Run(DiskLimit, "findmnt", "--fstab", "-no", "SOURCE", mountPoint)
	src = strings.TrimSpace(src)
	devPath := ""
	if uuid, ok := strings.CutPrefix(src, "UUID="); ok {
		devPath = "/dev/disk/by-uuid/" + uuid
	}
	_, statErr := os.Stat(devPath)
	present := devPath != "" && statErr == nil
	mounted := helpers.IsMounted(mountPoint)
	if mounted && present && staleMount(mountPoint, devPath) {
		// The drive dropped off and came back under a new name (sda became sdb), leaving the old mount dead: every
		// read fails. Letting go of it lets the drive be mounted again below.
		log.Printf("%s is mounted from a drive that has gone; mounting it again", mountPoint)
		_, _ = Run(UnmountLimit, "umount", "-l", mountPoint)
		mounted = false
	}
	switch {
	case mounted && !present:
		// It was pulled out while in use. Letting go of the dead mount lets Vault report it and stops writes going nowhere.
		_, _ = Run(UnmountLimit, "umount", "-l", mountPoint)
		mounted = false
	case !mounted && present:
		if _, err := Run(MountLimit, "mount", mountPoint); err != nil {
			log.Printf("couldn't mount %s: %v", mountPoint, err)
		}
		mounted = helpers.IsMounted(mountPoint)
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
		opts, _ := Run(DiskLimit, "findmnt", "-no", "OPTIONS", mountPoint)
		d.ReadOnly = strings.HasPrefix(strings.TrimSpace(opts), "ro")
	}
	dev, err := filepath.EvalSymlinks(devPath)
	if err != nil {
		return d
	}
	whole := regexp.MustCompile(`[0-9]+$`).ReplaceAllString(dev, "")
	kernel, _ := Run(10*time.Second, "dmesg")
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
			_, _ = Run(30*time.Second, "hdparm", "-S", "240", whole)
			if _, err := Run(30*time.Second, "hdparm", "-y", whole); err == nil {
				d.Asleep, d.SleptAt, d.TempC = true, now, nil
				d.IO = diskIO(filepath.Base(whole))
			}
		}
	}()

	// USB adapters like this one can't report whether the drive is asleep, so -n standby may be ignored and this may wake it.
	out, _ := Run(40*time.Second, "smartctl", "-j", "-n", "standby", "-d", "sat", "-a", whole)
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
	services, _ := Run(20*time.Second, "journalctl", "-b", "-q", "--no-pager", "-o", "short-iso", "-n", "200", "-u", "vault*", "-u", "jackett*")
	kernel, _ := Run(20*time.Second, "journalctl", "-b", "-q", "--no-pager", "-o", "short-iso", "-n", "60", "-k", "-p", "warning")
	text := head + services + "\n--- kernel warnings\n" + kernel
	if text != string(old) {
		_ = helpers.WriteFileAtomic(cur, []byte(text), 0o600)
	}
}

// diskIO is a count that grows whenever the disk reads or writes; 0 when it can't be read.
func diskIO(name string) uint64 {
	r, w, ok := workload.DiskStats(name)
	if !ok {
		return 0
	}
	return uint64(r+w)/512 + 1
}

// readThrottled is the Pi's power flags (vcgencmd get_throttled), or false if they can't be read.
var readThrottled = func() (uint64, bool) {
	out, _ := Run(5*time.Second, "vcgencmd", "get_throttled")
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
	kernel, _ := Run(10*time.Second, "dmesg")
	p.Dips = strings.Count(kernel, "Undervoltage detected")
	return p
}

func collectServices() []ServiceStatus {
	// Syncthing runs as whichever user set it up: the first one there is.
	syncthing := "syncthing@"
	if out, err := Run(5*time.Second, "systemctl", "list-units", "--all", "--plain", "--no-legend", "syncthing@*"); err == nil {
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
		load, _ := Run(5*time.Second, "systemctl", "show", "-p", "LoadState", "--value", k.unit)
		if strings.TrimSpace(load) != "loaded" {
			continue
		}
		state, _ := Run(5*time.Second, "systemctl", "is-active", k.unit)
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
	if l, ok := workload.Load1(); ok {
		st.Load1 = l
	}
	if t, ok := workload.CPUTempC(); ok {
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
	out, _ := Run(10*time.Second, "tailscale", "status", "--json")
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

var certDir = install.TailscaleCerts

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
		if Ejected(st.Care) {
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
	state := fl.String("state", install.State, "state folder")
	mount := fl.String("mount", install.Root, "storage mount point")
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
	if b, err := os.ReadFile(filepath.Join(*state, "backup.json")); err == nil && json.Valid(b) {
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
	helpers.ReadJSONFile(alertsPath, &tracked)
	active := BuildAlerts(&st, now)
	toSend := reconcileAlerts(tracked, active, now.Unix())
	st.Alerts = active
	if st.Alerts == nil {
		st.Alerts = []Alert{}
	}

	if b, err := json.Marshal(tracked); err == nil {
		if err := helpers.WriteFileAtomic(alertsPath, b, 0o644); err != nil {
			log.Printf("saving alert state: %v", err)
		}
	}
	data, err := json.Marshal(st)
	if err != nil {
		log.Fatal(err)
	}
	if err := helpers.WriteFileAtomic(filepath.Join(*state, HealthFile), data, 0o644); err != nil {
		log.Fatal(err)
	}

	for _, a := range toSend {
		payload := map[string]string{"title": a.Title, "body": a.Detail, "tag": a.Key}
		if _, err := hooks.SendPush(*state, *subject, payload, a.Level == "critical"); err != nil {
			log.Printf("sending alert: %v", err)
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
		log.Printf("test alert: reached %d device(s), error: %v", sent, err)
	} else if !errors.Is(err, fs.ErrNotExist) {
		log.Printf("test alert: %v", err)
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
	helpers.ReadJSONFile(saved, &then)
	_ = helpers.WriteJSONFile(saved, now, 0o644)
	total := func(t cpuTimes) uint64 { return t.Busy + t.Idle + t.IOWait }
	if then == (cpuTimes{}) || total(now) <= total(then) || now.Busy < then.Busy {
		return nil, nil // the first check, or the Pi restarted since
	}
	d := float64(total(now) - total(then))
	b := 100 * float64(now.Busy-then.Busy) / d
	w := 100 * float64(now.IOWait-then.IOWait) / d
	return &b, &w
}
