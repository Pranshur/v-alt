package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// setup makes an add-on with an empty drive and settings folder, turned on, Vault not answering.
func setup(t *testing.T) (*server, http.Handler, string) {
	t.Helper()
	base := t.TempDir()
	root, state := filepath.Join(base, "storage"), filepath.Join(base, "state")
	for _, d := range []string{root, state} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(state, "addons.json"), []byte(`{"downloads":true}`), 0o644)
	r, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	// A stand-in for Vault, keeping what it's told.
	var told strings.Builder
	vault := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		told.WriteString(r.URL.Path + " " + string(b) + "\n")
	}))
	t.Cleanup(vault.Close)
	s := &server{cfg: config{root: root, state: state, vault: strings.TrimPrefix(vault.URL, "http://")}, root: r}
	heardBy[s] = &told
	return s, s.routes(), root
}

// heardBy is what each test's add-on told Vault: its notifications, mostly.
var heardBy = map[*server]*strings.Builder{}

func heard(s *server) string { return heardBy[s].String() }

func get(h http.Handler, target string, mutate ...func(*http.Request)) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", target, nil)
	for _, m := range mutate {
		m(r)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func post(h http.Handler, target, body string, mutate ...func(*http.Request)) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", target, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	for _, m := range mutate {
		m(r)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}
