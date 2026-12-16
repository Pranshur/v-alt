package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The nightly copy: everything but caches, changes only after the first time, and what it replaces kept aside.
func TestBackupCopy(t *testing.T) {
	if out, err := exec.Command("rsync", "--version").Output(); err != nil || !strings.Contains(string(out), "version 3") {
		t.Skip("no rsync 3 here")
	}
	root, state, drive := t.TempDir(), t.TempDir(), t.TempDir()
	put := func(p, s string) {
		_ = os.MkdirAll(filepath.Dir(filepath.Join(root, p)), 0o755)
		_ = os.WriteFile(filepath.Join(root, p), []byte(s), 0o644)
	}
	put("Photos/a.jpg", "one")
	put("Docs/b.txt", "two")
	put(".vault/thumbs/x.jpg", "cache")
	put(".nas_movies/Film/film.mp4", strings.Repeat("f", 1<<20))
	_ = os.WriteFile(filepath.Join(state, "users.json"), []byte(`{}`), 0o600)
	dest := filepath.Join(drive, BackupDir)
	var seen []float64
	put(".nas_users/asha/notes.txt", "asha's")
	put(".nas_users/ben/notes.txt", "ben's")
	put("Docs/big.bin", strings.Repeat("d", 1<<20))
	_ = os.WriteFile(filepath.Join(state, "users.json"), []byte(`{"members":[{"id":"asha","login":"a@x","name":"Asha"},{"id":"ben","login":"b@x","name":"Ben","noBackup":true}]}`), 0o600)
	leave := BackupLeaveOut(root, state)
	copied, skipped, err := backupCopy(root, state, dest, filepath.Join(dest, "Replaced or deleted", "night1"), leave, func(d float64) { seen = append(seen, d) })
	if err != nil || skipped != 0 || copied < 1<<20 {
		t.Fatalf("first copy: %d %d %v", copied, skipped, err)
	}
	for p, want := range map[string]string{"Files/Photos/a.jpg": "one", "Files/Docs/b.txt": "two", "Files/.nas_users/asha/notes.txt": "asha's"} {
		if b, _ := os.ReadFile(filepath.Join(dest, p)); string(b) != want {
			t.Errorf("%s: %q", p, b)
		}
	}
	for _, p := range []string{"Files/.vault/thumbs/x.jpg", "Files/.nas_movies/Film/film.mp4", "Files/.nas_users/ben/notes.txt"} {
		if _, err := os.Stat(filepath.Join(dest, p)); err == nil {
			t.Errorf("%s is in the backup: films, previews, and those left out aren't", p)
		}
	}
	if _, err := os.Stat(filepath.Join(dest, "V-alt settings/users.json")); err != nil {
		t.Error("V-alt's settings aren't backed up")
	}
	// The next night: one file changed, one deleted.
	put("Docs/b.txt", "two, edited")
	_ = os.Remove(filepath.Join(root, "Photos/a.jpg"))
	copied, _, err = backupCopy(root, state, dest, filepath.Join(dest, "Replaced or deleted", "night2"), leave, func(float64) {})
	if err != nil || copied > 1000 {
		t.Fatalf("second copy only takes what changed: %d %v", copied, err)
	}
	if _, err := os.Stat(filepath.Join(dest, "Files/Photos/a.jpg")); err == nil {
		t.Error("a deleted file stays in the copy")
	}
	if b, _ := os.ReadFile(filepath.Join(dest, "Replaced or deleted/night2/Photos/a.jpg")); string(b) != "one" {
		t.Error("the deleted file isn't kept aside")
	}
	if b, _ := os.ReadFile(filepath.Join(dest, "Replaced or deleted/night2/Docs/b.txt")); string(b) != "two" {
		t.Error("the file as it was before isn't kept aside")
	}
	// A month on, what was set aside goes.
	old := filepath.Join(dest, "Replaced or deleted", time.Now().Add(-40*24*time.Hour).Format("2006-01-02 1504"))
	recent := filepath.Join(dest, "Replaced or deleted", time.Now().Add(-2*24*time.Hour).Format("2006-01-02 1504"))
	_ = os.MkdirAll(old, 0o755)
	_ = os.MkdirAll(recent, 0o755)
	pruneAside(filepath.Join(dest, "Replaced or deleted"))
	if _, err := os.Stat(old); err == nil {
		t.Error("kept aside past a month")
	}
	if _, err := os.Stat(recent); err != nil {
		t.Error("removed too soon")
	}
}

func TestBackupAlerts(t *testing.T) {
	now := time.Now()
	if ti, _ := backupAlert([]byte(`{"state":"not-set-up"}`), now); ti != "" {
		t.Error("no backup isn't a new warning each check")
	}
	if ti, d := backupAlert([]byte(`{"state":"failed","error":"The backup drive is full."}`), now); ti == "" || d != "The backup drive is full." {
		t.Errorf("failed: %q %q", ti, d)
	}
	if ti, _ := backupAlert([]byte(fmt.Sprintf(`{"state":"ok","last":%d}`, now.Add(-4*24*time.Hour).Unix())), now); ti == "" {
		t.Error("days without a copy aren't noticed")
	}
	if ti, _ := backupAlert([]byte(fmt.Sprintf(`{"state":"ok","last":%d}`, now.Add(-20*time.Hour).Unix())), now); ti != "" {
		t.Error("last night's copy is fine")
	}
}

// A router's share: its own small space, with each drive a folder inside; the drive's folder is found.
func TestFindWritable(t *testing.T) {
	dir := t.TempDir()
	if f, err := findWritable(dir); err != nil || f != "" {
		t.Errorf("a share that takes files is used as it is: %q %v", f, err)
	}
	if os.Geteuid() == 0 {
		t.Skip("root can write anywhere")
	}
	ro := t.TempDir()
	_ = os.MkdirAll(filepath.Join(ro, "usb1_1"), 0o755)
	_ = os.MkdirAll(filepath.Join(ro, "usb1_2"), 0o555)
	_ = os.Chmod(ro, 0o555)
	defer os.Chmod(ro, 0o755)
	if f, err := findWritable(ro); err != nil || f != "usb1_1" {
		t.Errorf("the drive's folder: %q %v", f, err)
	}
	_ = os.Chmod(filepath.Join(ro, "usb1_1"), 0o555)
	defer os.Chmod(filepath.Join(ro, "usb1_1"), 0o755)
	if _, err := findWritable(ro); err == nil || !strings.Contains(err.Error(), "only lets files be read") {
		t.Errorf("read-only: %v", err)
	}
}
