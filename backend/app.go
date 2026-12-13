package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"vault/helpers"
)

// The Android app: Vault's pages with VLC built in. Its newest APK sits in the state folder, fetched from V-alt's
// GitHub release with a note of its version (nas/selfupdate.go), for phones to download and to see when theirs is
// out of date.

type appRelease struct {
	Version int    `json:"version"` // the APK's versionCode
	Name    string `json:"name"`    // its versionName
	Size    int64  `json:"size"`
}

func (s *server) appDir() string { return filepath.Join(s.cfg.state, "app") }

func (s *server) appRelease() (appRelease, bool) {
	var a appRelease
	b, err := os.ReadFile(filepath.Join(s.appDir(), "version.json"))
	if err != nil || json.Unmarshal(b, &a) != nil {
		return a, false
	}
	st, err := os.Stat(filepath.Join(s.appDir(), "vault.apk"))
	if err != nil {
		return a, false
	}
	a.Size = st.Size()
	return a, true
}

func (s *server) handleApp(w http.ResponseWriter, r *http.Request) error {
	a, ok := s.appRelease()
	if !ok {
		return httpError{Code: http.StatusNotFound, Msg: "The app isn't on this NAS yet."}
	}
	helpers.WriteJSON(w, a)
	return nil
}

// handleAPK serves the app: vault.apk for 64-bit phones, vault-armv7.apk for 32-bit devices (many TVs).
func (s *server) handleAPK(w http.ResponseWriter, r *http.Request) error {
	if _, ok := s.appRelease(); !ok {
		return httpError{Code: http.StatusNotFound, Msg: "The app isn't on this NAS yet."}
	}
	name := "vault.apk"
	if strings.HasSuffix(r.URL.Path, "/vault-armv7.apk") {
		name = "vault-armv7.apk"
	}
	if _, err := os.Stat(filepath.Join(s.appDir(), name)); err != nil {
		return httpError{Code: http.StatusNotFound, Msg: "That version of the app isn't on this NAS yet."}
	}
	w.Header().Set("Content-Type", "application/vnd.android.package-archive")
	w.Header().Set("Content-Disposition", `attachment; filename="V-alt.apk"`)
	w.Header().Set("Cache-Control", "no-cache")
	http.ServeFile(w, r, filepath.Join(s.appDir(), name))
	return nil
}
