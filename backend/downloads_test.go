package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// Downloads is an add-on: off until the owner turns it on (a search service set up by hand doesn't count), refused
// while off, and switched by the owner only. The app learns which from /api/me.
func TestDownloadsAddon(t *testing.T) {
	s, h, root := setup(t)
	for _, p := range []string{"/api/torrents", "/api/sites", "/api/torrent-search?q=x"} {
		if w := get(h, p); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "add-on is off") {
			t.Errorf("%s while off: %d %s", p, w.Code, w.Body.String())
		}
	}
	if b := get(h, "/api/me").Body.String(); !strings.Contains(b, `"downloads":false`) {
		t.Errorf("me while off: %s", b)
	}
	if w := post(h, "/api/addons", `{"downloads":true}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"downloads":true`) {
		t.Fatalf("turning it on: %d %s", w.Code, w.Body.String())
	}
	if get(h, "/api/sites").Code != http.StatusServiceUnavailable || !strings.Contains(get(h, "/api/me").Body.String(), `"downloads":true`) {
		t.Error("on, with the add-on not running: V-alt says so, and the app is told it's on")
	}
	// Running, the add-on answers its requests, once they've passed Vault's own checks.
	var mu sync.Mutex
	var reached []string
	seen := func() []string { mu.Lock(); defer mu.Unlock(); return slices.Clone(reached) }
	addon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		reached = append(reached, r.Method+" "+r.URL.Path)
		mu.Unlock()
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	t.Cleanup(addon.Close)
	prev := downloadsAddr
	downloadsAddr = strings.TrimPrefix(addon.URL, "http://")
	t.Cleanup(func() { downloadsAddr = prev })
	s.downloads = s.toDownloads()
	if w := get(h, "/api/sites"); w.Code != 200 || w.Body.String() != `{"items":[]}` {
		t.Errorf("through to the add-on: %d %s", w.Code, w.Body.String())
	}
	if w := post(h, "/api/torrents/action", `{"id":1,"action":"pause"}`, func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") }); w.Code != http.StatusForbidden || len(seen()) != 1 {
		t.Errorf("a request from another site never reaches the add-on: %d %v", w.Code, seen())
	}
	// Trashing something from the library tells the add-on, so it forgets the download.
	_ = os.MkdirAll(filepath.Join(root, ".nas_movies/Film 2024"), 0o755)
	if post(h, "/api/trash/batch", `{"paths":[".nas_movies/Film 2024"],"confirm":true}`).Code != 200 {
		t.Fatal("trash")
	}
	for i := 0; i < 50 && len(seen()) < 2; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if got := seen(); len(got) < 2 || got[1] != "POST /internal/forget" {
		t.Errorf("trash tells the add-on: %v", got)
	}
	post(h, "/api/addons", `{"downloads":false}`)
	if get(h, "/api/sites").Code != http.StatusNotFound {
		t.Error("off again")
	}
	// A search service set up by hand isn't a choice: Downloads stays off until the owner turns it on.
	old := t.TempDir()
	_ = os.WriteFile(filepath.Join(old, "search.json"), []byte(`{"url":"http://127.0.0.1:9117","key":"k"}`), 0o600)
	if addonsOf(old).Downloads || addonsOf(t.TempDir()).Downloads {
		t.Error("Downloads is off until the owner turns it on")
	}
}
