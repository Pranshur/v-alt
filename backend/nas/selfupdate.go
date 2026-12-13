package nas

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"vault/helpers"
	"vault/install"
)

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
	return "https://github.com/" + install.Repo + "/releases"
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
	req.Header.Set("User-Agent", "V-alt/"+install.Version)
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
		return r, fmt.Errorf("release.json: unexpected %q", helpers.Tail(b.String(), 200))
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
	if helpers.ReadJSONFile(filepath.Join(dir, "version.json"), &have) && have.Version >= r.App.Version {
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
	log.Printf("care: updates: the app is now %s", r.App.Name)
	return nil
}

// upgradeValt installs the release: its program and units, through the installer that came with it, which restarts
// V-alt. Not while a film is being converted.
func upgradeValt(state string, r valtRelease) error {
	if b, err := os.ReadFile(filepath.Join(state, "everywhere-now.json")); err == nil && len(strings.TrimSpace(string(b))) > 0 {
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
		return fmt.Errorf("installer: %v %s", err, helpers.Tail(string(out), 1500))
	}
	log.Printf("care: updates: V-alt is now %s", r.Version)
	return nil
}

// checkValt notes whether a newer V-alt is out, for the list of updates waiting.
func checkValt(c *careState, r valtRelease, err error) {
	c.Updates.Valt, c.Updates.ValtNew = install.Version, ""
	if err == nil && newerValt(r.Version, install.Version) {
		c.Updates.ValtNew = r.Version
		c.Updates.Available = append(c.Updates.Available, "V-alt "+r.Version)
	}
}

// installValt brings V-alt and its app up to the newest release, if they aren't. The error is for the owner.
func installValt(state string) (valtRelease, error) {
	r, err := latestValt()
	if err != nil {
		log.Printf("care: updates: V-alt: %v", err)
		return r, errors.New("The NAS couldn't reach GitHub for V-alt's updates. It tries again next week.")
	}
	if err := updateApp(state, r); err != nil {
		log.Printf("care: updates: the app: %v", err)
		return r, errors.New("V-alt's app didn't update. The NAS tries again next week.")
	}
	if !newerValt(r.Version, install.Version) {
		return r, nil
	}
	if err := upgradeValt(state, r); err != nil {
		if errors.Is(err, errConverting) {
			return r, err
		}
		log.Printf("care: updates: V-alt %s: %v", r.Version, err)
		return r, errors.New("V-alt's update didn't install. The NAS tries again next week.")
	}
	return r, nil
}
