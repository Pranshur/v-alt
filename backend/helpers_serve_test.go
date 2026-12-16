package main

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestServeFile(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"a.pdf", "b.avif", "c.html", "d.mkv"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	os.Mkdir(filepath.Join(dir, "folder"), 0o755)
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	get := func(p, q string, a Access) (int, map[string]string) {
		w := httptest.NewRecorder()
		if err := ServeFile(w, httptest.NewRequest("GET", "/?"+q, nil), root, p, a); err != nil {
			return -1, nil
		}
		h := map[string]string{}
		for _, k := range []string{"Content-Type", "Content-Disposition", "Content-Security-Policy", "Cache-Control", "Referrer-Policy", "Access-Control-Allow-Origin"} {
			h[k] = w.Header().Get(k)
		}
		return w.Code, h
	}
	cases := []struct {
		p, q          string
		a             Access
		ct, disp, csp string
	}{
		{"a.pdf", "", ForApp, "application/pdf", "inline", "sandbox"},
		{"a.pdf", "", ForLink, "application/pdf", "inline", "frame-ancestors 'self'"},
		{"b.avif", "", ForLink, "image/avif", "inline", "default-src 'none'"},
		{"a.pdf", "dl=1", ForLink, "application/octet-stream", "attachment", "default-src"},
		{"c.html", "", ForApp, "application/octet-stream", "attachment", "sandbox"},
		{"c.html", "", ForLink, "application/octet-stream", "attachment", "default-src"},
		{"c.html", "", ForPrivate, "application/octet-stream", "attachment", "sandbox"},
		{"d.mkv", "", ServeCast, "video/mp4", "", ""},
		{"a.pdf", "", ForCopy, "application/octet-stream", "", ""},
	}
	for _, c := range cases {
		code, h := get(c.p, c.q, c.a)
		if code != 200 || h["Content-Type"] != c.ct || !strings.HasPrefix(h["Content-Disposition"], c.disp) || !strings.Contains(h["Content-Security-Policy"], c.csp) {
			t.Errorf("%s ?%s as %d: %d %v", c.p, c.q, c.a, code, h)
		}
	}
	if _, h := get("a.pdf", "", ForPrivate); h["Cache-Control"] != "no-store" || h["Referrer-Policy"] != "no-referrer" {
		t.Errorf("private: %v", h)
	}
	if _, h := get("a.pdf", "", ForApp); h["Cache-Control"] != "private, no-cache" {
		t.Errorf("app: %v", h)
	}
	if _, h := get("d.mkv", "", ServeCast); h["Access-Control-Allow-Origin"] != "*" {
		t.Errorf("cast: %v", h)
	}
	if err := ServeFile(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil), root, "folder", ForApp); err != ErrNotFile {
		t.Errorf("folder: %v", err)
	}
	if err := ServeFile(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil), root, "../x", ForApp); err == nil {
		t.Error("escaped the root")
	}
}

func TestMountedIn(t *testing.T) {
	info := "22 1 179:2 / / rw,noatime shared:1 - ext4 /dev/root rw\n" +
		"40 22 8:17 / /mnt/nas rw,noatime shared:20 - ext4 /dev/sdb1 rw\n" +
		"41 22 0:50 / /mnt/my\\040drive rw - cifs //pc/share rw\n"
	for p, want := range map[string]bool{"/mnt/nas": true, "/mnt/my drive": true, "/mnt": false, "/mnt/nas/x": false} {
		if mountedIn(info, p) != want {
			t.Errorf("%s: want %v", p, want)
		}
	}
}
