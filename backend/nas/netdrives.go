package nas

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"vault/helpers"
	"vault/install"
)

// Network drives: a drive shared over the home network (one plugged into the router, or a computer's shared folder),
// added to the NAS as a folder beside the others. Vault can't mount anything or reach the network itself, so it
// leaves a request in its state folder and `vault netdrives`, Run as root when one appears (and every few minutes, to
// reconnect and to read how much room each has), does the work and writes back what happened. Passwords go from the
// request straight into a file only root can read; Vault keeps none.

// netCredsDir holds each drive's sign-in, for root only.
var netCredsDir = install.NetCreds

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
	Job      string `json:"job,omitempty"`    // for care: which job to Run now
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
	helpers.ReadJSONFile(filepath.Join(state, NetDrivesFile), &list)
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
	f, err := helpers.OpenRead(root, p)
	if err != nil {
		return false
	}
	defer f.Close()
	_, err = f.ReadDir(1)
	return errors.Is(err, io.EOF)
}

// RunNetDrives is `vault netdrives`, Run as root: it does what's asked, keeps each drive connected, and notes how
// each one is. Nothing on a drive is ever deleted here; disconnecting leaves its files where they are.
func RunNetDrives(args []string) {
	fl := flag.NewFlagSet("netdrives", flag.ExitOnError)
	state := fl.String("state", install.State, "V-alt's state folder")
	root := fl.String("root", install.Root, "the storage drive")
	units := fl.String("units", install.Units, "where the drives' mount units are written")
	_ = fl.Parse(args)
	n := &NetRoot{state: *state, root: *root, units: *units}
	if st, err := os.Stat(*state); err == nil {
		sys := st.Sys().(*syscall.Stat_t)
		n.uid, n.gid = int(sys.Uid), int(sys.Gid)
	}
	// What was asked is read first, whatever state the drive is in: it's removed either way, so the path unit that
	// started this isn't started again and again for a request nobody answers. With the drive out, only looking
	// after the NAS (mounting it again, turning off, updates) can be done.
	mounted := helpers.IsMounted(*root)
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
		log.Print("netdrives: the main drive isn't mounted; the drives are checked once it is")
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
func NetRequestDoc(state string) helpers.Doc[NetRequest] {
	return helpers.Doc[NetRequest]{Path: filepath.Join(state, NetRequestFile), Perm: 0o600}
}

type NetRoot struct {
	state, root, units string
	uid, gid           int
}

func (n *NetRoot) write(name string, v any) {
	b, _ := json.Marshal(v)
	p := filepath.Join(n.state, name)
	if err := helpers.WriteFileAtomic(p, b, 0o644); err != nil {
		log.Printf("netdrives: %v", err)
		return
	}
	_ = os.Chown(p, n.uid, n.gid)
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
		d := NetDrive{ID: helpers.RandomID(), Name: req.Name, Host: req.Host, Share: req.Share, User: req.User, Added: time.Now().Unix(), Backup: req.Backup}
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
			log.Printf("netdrives: %s", out)
			_ = os.Remove(creds)
			return fail("The NAS couldn't open that drive.")
		}
		folder, err := findWritable(netTestDir)
		_, _ = Run(UnmountLimit, "umount", netTestDir)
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
			n.write(BackupFile, backupState{State: "waiting", Drive: d.Name})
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
		if helpers.IsMounted(n.where(d)) {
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
		if helpers.IsMounted(n.where(d)) {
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
			n.write(BackupFile, backupState{State: "waiting", Drive: d.Name})
			_ = startBackupNow(n.state)
		}
		res.OK, res.Drive = true, d.ID
	case "erase":
		i := slices.IndexFunc(drives, func(d NetDrive) bool { return d.ID == req.Drive })
		if i < 0 || drives[i].State != "connected" || !helpers.IsMounted(n.where(drives[i])) {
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
			log.Printf("netdrives: erase: %v %s", err, out)
			return fail("The drive couldn't be erased.")
		}
		drives[i].Erasing = true
		if drives[i].Backup {
			n.write(BackupFile, backupState{State: "waiting", Drive: drives[i].Name})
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
			_, _ = Run(UnmountLimit, "umount", netTestDir)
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
	log.Printf("netdrives: couldn't mount %s: %s", smbWhat(d), last)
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
		log.Printf("netdrives: %s: %v", unit, err)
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
	if !helpers.IsMounted(where) {
		_ = Systemctl("restart", n.unitName(*d))
	}
	d.Checked = time.Now().Unix()
	if d.Erasing && !active("vault-erase-"+d.ID) {
		d.Erasing = false
	}
	if !helpers.IsMounted(where) {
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
