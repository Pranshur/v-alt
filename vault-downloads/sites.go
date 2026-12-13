package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"sort"
	"strings"
	"sync"
	"time"

	"vault/helpers"
)

// Choosing sites from Vault: the search service on the Pi keeps a catalogue of sites and their settings, and Vault
// manages them through its local admin interface. The owner picks every site; Vault adds none on its own.

var (
	adminMu     sync.Mutex
	adminClient *http.Client
)

func (b searchBackend) admin(method, path string, body any, out any) error {
	adminMu.Lock()
	if adminClient == nil {
		jar, _ := cookiejar.New(nil)
		adminClient = &http.Client{Timeout: 60 * time.Second, Jar: jar}
	}
	c := adminClient
	adminMu.Unlock()
	base := strings.TrimRight(b.URL, "/")
	for try := 0; try < 2; try++ {
		var rd io.Reader
		if body != nil {
			data, _ := json.Marshal(body)
			rd = bytes.NewReader(data)
		}
		req, err := http.NewRequest(method, base+path, rd)
		if err != nil {
			return err
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		res, err := c.Do(req)
		if err != nil {
			return httpError{Code: http.StatusServiceUnavailable, Msg: "The search service on the NAS isn't running."}
		}
		data, _ := io.ReadAll(io.LimitReader(res.Body, 16<<20))
		res.Body.Close()
		// Not signed in yet: opening its dashboard once signs this client in (it has no password, and only listens here).
		if res.Request.URL.Path == "/UI/Login" || strings.Contains(res.Header.Get("Content-Type"), "text/html") {
			if try == 0 {
				if r, err := c.Get(base + "/UI/Dashboard"); err == nil {
					_, _ = io.Copy(io.Discard, r.Body)
					r.Body.Close()
				}
				continue
			}
			return httpError{Code: http.StatusServiceUnavailable, Msg: "The search service on the NAS refused the change."}
		}
		if res.StatusCode >= 400 {
			var e struct {
				Error string `json:"error"`
			}
			_ = json.Unmarshal(data, &e)
			msg := strings.TrimSpace(e.Error)
			if msg == "" {
				msg = "That site couldn't be added. It may be down, or blocked from the NAS."
			} else if len(msg) > 220 {
				msg = msg[:220] + "…"
			}
			return httpError{Code: http.StatusBadGateway, Msg: msg}
		}
		if out != nil && len(data) > 0 {
			return json.Unmarshal(data, out)
		}
		return nil
	}
	return httpError{Code: http.StatusServiceUnavailable, Msg: "The search service on the NAS didn't answer."}
}

type catalogEntry struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Type        string `json:"type"`
	Configured  bool   `json:"configured"`
	Language    string `json:"language"`
}

func (s *server) handleSiteCatalog(w http.ResponseWriter, r *http.Request) error {
	b, err := s.backend()
	if err != nil {
		return err
	}
	var list []catalogEntry
	if err := b.admin("GET", "/api/v2.0/indexers?configured=false", nil, &list); err != nil {
		return err
	}
	sort.Slice(list, func(i, j int) bool { return strings.ToLower(list[i].Name) < strings.ToLower(list[j].Name) })
	helpers.WriteJSON(w, map[string]any{"sites": list})
	return nil
}

func validSiteID(id string) bool {
	if id == "" || len(id) > 80 {
		return false
	}
	for _, c := range id {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return true
}

func (s *server) handleSiteConfig(w http.ResponseWriter, r *http.Request) error {
	b, err := s.backend()
	if err != nil {
		return err
	}
	id := r.URL.Query().Get("id")
	if !validSiteID(id) {
		return errBadPath
	}
	var raw []map[string]any
	if err := b.admin("GET", "/api/v2.0/indexers/"+id+"/config", nil, &raw); err != nil {
		return err
	}
	// Passwords already saved are never sent back to the phone.
	for _, f := range raw {
		if f["type"] == "password" {
			f["value"] = ""
		}
	}
	helpers.WriteJSON(w, map[string]any{"fields": raw})
	return nil
}

func (s *server) handleSiteAdd(w http.ResponseWriter, r *http.Request) error {
	b, err := s.backend()
	if err != nil {
		return err
	}
	var req struct {
		ID     string
		Values map[string]any
	}
	if err := readJSON(r, &req); err != nil {
		return err
	}
	if !validSiteID(req.ID) {
		return errBadPath
	}
	var fields []map[string]any
	if err := b.admin("GET", "/api/v2.0/indexers/"+req.ID+"/config", nil, &fields); err != nil {
		return err
	}
	for _, f := range fields {
		id, _ := f["id"].(string)
		if v, ok := req.Values[id]; ok {
			if f["type"] == "password" && v == "" {
				continue // left blank: keep what's saved
			}
			f["value"] = v
		}
	}
	if err := b.admin("POST", "/api/v2.0/indexers/"+req.ID+"/config", fields, nil); err != nil {
		return err
	}
	helpers.WriteJSON(w, map[string]bool{"ok": true})
	return nil
}

func (s *server) handleSiteRemove(w http.ResponseWriter, r *http.Request) error {
	b, err := s.backend()
	if err != nil {
		return err
	}
	var req struct{ ID string }
	if err := readJSON(r, &req); err != nil {
		return err
	}
	if !validSiteID(req.ID) {
		return errBadPath
	}
	if err := b.admin("DELETE", "/api/v2.0/indexers/"+req.ID, nil, nil); err != nil {
		return err
	}
	helpers.WriteJSON(w, map[string]bool{"ok": true})
	return nil
}
