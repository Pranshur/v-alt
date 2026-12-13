package main

import (
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"vault/addon"
	"vault/helpers"
	"vault/install"
)

// Add-ons: parts of Vault that are off until the owner turns them on.
//
// Downloads: finding films and series and downloading them. Vault ships no sources and hosts nothing; it's a client
// for services the owner runs and sets up themselves (a Torznab search service and a download client), like any
// other front end for them. Off, every one of its requests is refused and the app shows none of it.

const addonsFile = "addons.json"

type addons struct {
	Downloads bool `json:"downloads"`
}

// addonsOf reads which add-ons are on. Each is off until the owner turns it on in Services: a search service set up
// by hand doesn't count as a choice.
func addonsOf(state string) addons {
	var a addons
	helpers.ReadJSONFile(filepath.Join(state, addonsFile), &a)
	return a
}

func (s *server) handleAddons(w http.ResponseWriter, r *http.Request) error {
	helpers.WriteJSON(w, addonsOf(s.cfg.state))
	return nil
}

func (s *server) handleAddonsSet(w http.ResponseWriter, r *http.Request) error {
	var req struct{ Downloads *bool }
	if err := helpers.ReadJSON(r, &req); err != nil {
		return err
	}
	a := addonsOf(s.cfg.state)
	if req.Downloads != nil {
		a.Downloads = *req.Downloads
	}
	if err := helpers.WriteJSONFile(filepath.Join(s.cfg.state, addonsFile), a, 0o644); err != nil {
		return err
	}
	helpers.WriteJSON(w, a)
	return nil
}

// ---- The add-on, running beside Vault ----

// downloadsAddr is where the Downloads add-on listens, on this machine.
var downloadsAddr = install.DownloadsAddr

// toDownloads passes a request to the Downloads add-on.
func (s *server) toDownloads() http.Handler {
	p := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: downloadsAddr})
	p.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		helpers.WriteJSONStatus(w, http.StatusServiceUnavailable, map[string]string{"error": "The Downloads add-on isn't running."})
	}
	return p
}

// tellAddon asks the Downloads add-on to do something, with the secret they share.
func (s *server) tellAddon(path string, body any) {
	if err := addon.Tell(downloadsAddr, s.cfg.state, path, body); err != nil {
		log.Printf("telling the Downloads add-on %s: %v", path, err)
	}
}

// internal answers what add-ons tell Vault, on this machine, with the shared secret: the library changed, new
// notifications, subtitles to fetch for a download. It says whether the request was one of these.
func (s *server) internal(w http.ResponseWriter, r *http.Request) bool {
	if !strings.HasPrefix(r.URL.Path, "/internal/") {
		return false
	}
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	if r.Method != http.MethodPost || s.cfg.member || !net.ParseIP(host).IsLoopback() || r.Header.Get("Tailscale-User-Login") != "" ||
		!addon.Verify(r, s.cfg.state) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return true
	}
	switch r.URL.Path {
	case "/internal/changed":
		s.changed()
	case "/internal/notices":
		var req struct {
			Items []notice
			Push  []map[string]string
		}
		if helpers.ReadJSON(r, &req) == nil {
			s.addNotices(req.Items, req.Push)
		}
	case "/internal/subtitles":
		var req struct {
			Dir   string
			Files []string
		}
		if helpers.ReadJSON(r, &req) == nil {
			s.queueSubtitles(req.Dir, req.Files)
		}
	default:
		http.NotFound(w, r)
		return true
	}
	w.WriteHeader(http.StatusNoContent)
	return true
}

// downloadsState is "ok", "off" (turned off, or not set up) or "broken" (set up, but not answering).
func (s *server) downloadsState() string {
	if !addonsOf(s.cfg.state).Downloads {
		return "off"
	}
	res, err := (&http.Client{Timeout: 5 * time.Second}).Get("http://" + downloadsAddr + "/api/torrents")
	if err != nil {
		return "broken"
	}
	res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
		return "ok"
	case http.StatusServiceUnavailable:
		return "off"
	}
	return "broken"
}
