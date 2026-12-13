package nas

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vault/helpers"
)

func TestNewerValt(t *testing.T) {
	for _, c := range []struct {
		tag, have string
		want      bool
	}{
		{"v1.2.0", "v1.1.9", true},
		{"v1.10.0", "v1.9.0", true},
		{"v2.0.0", "v1.99.99", true},
		{"v1.2.0", "v1.2.0", false},
		{"v1.1.0", "v1.2.0", false},
		{"v1.2.0", "v1.2.0-3-gabc123", false}, // built past the release: not older
		{"v1.3.0", "v1.2.0-3-gabc123", true},
		{"v1.0.0", "dev", true}, // a build from source: older than any release
		{"v1.0.0", "abc1234", true},
		{"nonsense", "v1.0.0", false},
		{"v1.2", "v1.0.0", false},
	} {
		if got := newerValt(c.tag, c.have); got != c.want {
			t.Errorf("newerValt(%q, %q) = %v, want %v", c.tag, c.have, got, c.want)
		}
	}
}

// The scheduled run comes at its time once its period has gone by, as the backups' do; a NAS that was off then
// catches up when it's back.
func TestUpdatesDue(t *testing.T) {
	state := t.TempDir()
	write := func(st UpdateSettings) {
		if err := helpers.WriteJSONFile(filepath.Join(state, UpdateSettingsFile), st, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	at := func(s string) time.Time {
		tm, err := time.ParseInLocation("2006-01-02 15:04", s, time.Local)
		if err != nil {
			t.Fatal(err)
		}
		return tm
	}
	ran := func(s string) { updateCare(state, func(c *careState) { c.Updates.AutoRan = at(s).Unix() }) }
	write(UpdateSettings{Auto: true, Every: "weekly", At: 4, Min: 30})
	ran("2026-12-09 04:30")
	for _, c := range []struct {
		now  string
		want bool
	}{
		{"2026-12-10 04:30", false},
		{"2026-12-16 04:25", false}, // a week on, before its time
		{"2026-12-16 04:30", true},
		{"2026-12-19 12:00", true}, // the NAS was off then: it catches up
	} {
		if got := updatesDue(state, at(c.now)); got != c.want {
			t.Errorf("%s: due %v, want %v", c.now, got, c.want)
		}
	}
	if got := NextUpdate(state, at("2026-12-10 10:00")); !got.Equal(at("2026-12-16 04:30")) {
		t.Errorf("next: %v", got)
	}
	write(UpdateSettings{Auto: true, Every: "daily", At: 2})
	ran("2026-12-16 02:00")
	if !updatesDue(state, at("2026-12-17 02:00")) || updatesDue(state, at("2026-12-17 01:59")) {
		t.Error("daily at 2:00 isn't due at 2:00 the next day")
	}
	// Settings out of range fall back to weekly at 5.
	write(UpdateSettings{Every: "hourly", At: 30, Min: -1})
	if st := LoadUpdateSettings(state); st.Every != "weekly" || st.At != 5 || st.Min != 0 || st.Auto {
		t.Errorf("settings: %+v", st)
	}
}

// fakeReleases serves a release laid out like GitHub's: /latest/download/<name> and /download/<tag>/<name>.
func fakeReleases(t *testing.T, tag string, files map[string]string, badSum string) {
	sums := ""
	for n, body := range files {
		h := sha256.Sum256([]byte(body))
		s := hex.EncodeToString(h[:])
		if n == badSum {
			s = strings.Repeat("0", 64)
		}
		sums += fmt.Sprintf("%s  ./%s\n", s, n)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := filepath.Base(r.URL.Path)
		if r.URL.Path != "/latest/download/"+name && r.URL.Path != "/download/"+tag+"/"+name {
			http.NotFound(w, r)
			return
		}
		if name == "SHA256SUMS" {
			fmt.Fprint(w, sums)
			return
		}
		body, ok := files[name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("VALT_RELEASES", srv.URL)
}

func TestUpdateApp(t *testing.T) {
	rel := `{"version":"v1.4.0","app":{"version":31,"name":"1.30"}}`
	fakeReleases(t, "v1.4.0", map[string]string{"release.json": rel, "valt-android-arm64.apk": "apk64", "valt-android-armv7.apk": "apk32"}, "")
	state := t.TempDir()
	r, err := latestValt()
	if err != nil || r.Version != "v1.4.0" || r.App.Version != 31 {
		t.Fatalf("latest: %+v %v", r, err)
	}
	if err := updateApp(state, r); err != nil {
		t.Fatal(err)
	}
	for n, want := range map[string]string{"vault.apk": "apk64", "vault-armv7.apk": "apk32", "version.json": `{"name":"1.30","version":31}`} {
		if b, _ := os.ReadFile(filepath.Join(state, "app", n)); string(b) != want {
			t.Errorf("%s: %q", n, b)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(state, "app", ".new-*")); len(left) > 0 {
		t.Errorf("left behind: %v", left)
	}
	// Already there: nothing fetched (an APK changed on the server would show).
	_ = os.WriteFile(filepath.Join(state, "app", "vault.apk"), []byte("mine"), 0o644)
	if err := updateApp(state, r); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(state, "app", "vault.apk")); string(b) != "mine" {
		t.Error("fetched an app that wasn't newer")
	}
}

// A file whose checksum doesn't match is never put in place.
func TestUpdateAppChecksSums(t *testing.T) {
	fakeReleases(t, "v1.4.0", map[string]string{"release.json": `{"version":"v1.4.0","app":{"version":31,"name":"1.30"}}`,
		"valt-android-arm64.apk": "tampered", "valt-android-armv7.apk": "apk32"}, "valt-android-arm64.apk")
	state := t.TempDir()
	r, err := latestValt()
	if err != nil {
		t.Fatal(err)
	}
	if err := updateApp(state, r); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(state, "app", "version.json")); err == nil {
		t.Error("version.json written for an app that failed its check")
	}
}

// While a film is being converted, V-alt isn't restarted to update.
func TestUpgradeWaitsForConversion(t *testing.T) {
	state := t.TempDir()
	_ = os.WriteFile(filepath.Join(state, "everywhere-now.json"), []byte(`{"path":"x"}`), 0o644)
	if err := upgradeValt(state, valtRelease{Version: "v9.0.0"}); err != errConverting {
		t.Fatalf("err = %v", err)
	}
}
