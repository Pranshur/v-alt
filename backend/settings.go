package main

import (
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"vault/lang"
	"vault/statefile"

	"vault/helpers"
	"vault/nas"
)

// Services: the owner's panel for what Vault connects to. Keys and passwords are written here and never read back
// out; the panel only learns whether each is set, and the last few characters to tell them apart.

const (
	subsStatusFile = "subs-status.json" // written by the health check, readable by Vault
	subsNowFile    = "subs-now"         // asks the health check to fetch subtitles now
)

var reSecret = regexp.MustCompile(`^[A-Za-z0-9._~+/=-]{16,512}$`)

func hint(secret string) string {
	if len(secret) < 8 {
		return ""
	}
	return "…" + secret[len(secret)-4:]
}

type subsStatus struct {
	At        int64    `json:"at"`
	LoginOK   *bool    `json:"loginOK,omitempty"`
	Saved     []string `json:"saved,omitempty"`
	Error     string   `json:"error,omitempty"`
	Remaining *int     `json:"remaining,omitempty"`
}

func (s *server) readJSONFile(name string, v any) bool {
	return helpers.ReadJSONFile(filepath.Join(s.cfg.state, name), v)
}

func (s *server) handleSettings(w http.ResponseWriter, r *http.Request) error {
	var tmdb struct{ Key string }
	s.readJSONFile("tmdb.json", &tmdb)
	var subs subsConfig
	subsSet := s.readJSONFile(subsConfigFile, &subs) && subs.APIKey != ""
	var status subsStatus
	s.readJSONFile(subsStatusFile, &status)
	health, _, _ := nas.LoadStatus(s.cfg.state)
	search, _ := statefile.SearchFile(s.cfg.state).Load()
	searchSet := search.Key != ""
	torrents, _ := statefile.TorrentsFile(s.cfg.state).Load()
	torrentsSet := torrents.URL != ""
	langs := subs.Languages
	if len(langs) == 0 {
		langs = lang.Default
	}
	_, pending := os.Stat(filepath.Join(s.cfg.state, subsNowFile))
	helpers.WriteJSON(w, map[string]any{
		"tmdb": map[string]any{"set": tmdb.Key != "", "hint": hint(tmdb.Key)},
		"opensubtitles": map[string]any{
			"set": subsSet, "hint": hint(subs.APIKey), "username": subs.Username, "passwordSet": subs.Password != "",
			"languages": langs, "status": status, "checking": pending == nil,
		},
		"tailscale": map[string]any{"online": health.TailOnline, "keyExpiry": health.KeyExpiry, "certExpiry": health.CertExpiry, "host": s.cfg.host},
		"search":    map[string]any{"set": searchSet},
		"torrents":  map[string]any{"set": torrentsSet},
	})
	return nil
}

// handleTMDBKey gives the pages the film database key the owner set, for posters, details and Discover: to everyone
// who can open Media, people the owner let in included (whose own V-alt keeps its settings in a folder of its own, so
// the key is read from the owner's).
func (s *server) handleTMDBKey(w http.ResponseWriter, r *http.Request) error {
	dir := s.cfg.state
	if s.cfg.member {
		dir = filepath.Dir(filepath.Dir(dir)) // /var/lib/vault/users/<person> → /var/lib/vault
	}
	var k struct{ Key string }
	helpers.ReadJSONFile(filepath.Join(dir, "tmdb.json"), &k)
	helpers.WriteJSON(w, map[string]string{"key": k.Key})
	return nil
}

func (s *server) handleSettingsTMDB(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Key    string
		Remove bool
	}
	if err := helpers.ReadJSON(r, &req); err != nil {
		return err
	}
	p := filepath.Join(s.cfg.state, "tmdb.json")
	if req.Remove {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return err
		}
		_ = saveLanguages(s.cfg.state, nil)
		helpers.WriteJSON(w, map[string]bool{"ok": true})
		return nil
	}
	req.Key = strings.TrimSpace(req.Key)
	if !reSecret.MatchString(req.Key) {
		return httpError{Code: http.StatusBadRequest, Msg: "That doesn't look like a TMDB API key."}
	}
	if err := helpers.WriteJSONFile(p, map[string]string{"key": req.Key}, 0o600); err != nil {
		return err
	}
	helpers.WriteJSON(w, map[string]bool{"ok": true})
	return nil
}

var reLang = regexp.MustCompile(`^[a-z]{2,3}(-[a-z]{2})?$`)

func (s *server) handleSettingsSubs(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		APIKey, Username, Password string
		Languages                  []string
		Remove                     bool
	}
	if err := helpers.ReadJSON(r, &req); err != nil {
		return err
	}
	p := filepath.Join(s.cfg.state, subsConfigFile)
	if req.Remove {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return err
		}
		helpers.WriteJSON(w, map[string]bool{"ok": true})
		return nil
	}
	var cfg subsConfig
	s.readJSONFile(subsConfigFile, &cfg)
	// A blank field keeps what's there, so a password never has to be typed again to change something else.
	if k := strings.TrimSpace(req.APIKey); k != "" {
		if !reSecret.MatchString(k) {
			return httpError{Code: http.StatusBadRequest, Msg: "That doesn't look like an OpenSubtitles API key."}
		}
		cfg.APIKey = k
	}
	if u := strings.TrimSpace(req.Username); u != "" {
		if len(u) > 100 || strings.ContainsAny(u, "\"\\\n") {
			return httpError{Code: http.StatusBadRequest, Msg: "That username doesn't look right."}
		}
		cfg.Username = u
	}
	if req.Password != "" {
		if len(req.Password) > 200 {
			return httpError{Code: http.StatusBadRequest, Msg: "That password is too long."}
		}
		cfg.Password = req.Password
	}
	if req.Languages != nil {
		var langs []string
		for _, l := range req.Languages {
			if l = strings.ToLower(strings.TrimSpace(l)); reLang.MatchString(l) && len(langs) < 5 {
				langs = append(langs, l)
			}
		}
		if len(langs) == 0 {
			return httpError{Code: http.StatusBadRequest, Msg: "Choose at least one language."}
		}
		cfg.Languages = langs
	}
	if cfg.APIKey == "" {
		return httpError{Code: http.StatusBadRequest, Msg: "Add the API key from your OpenSubtitles account."}
	}
	if err := helpers.WriteJSONFile(p, cfg, 0o600); err != nil {
		return err
	}
	if err := saveLanguages(s.cfg.state, cfg.Languages); err != nil {
		return err
	}
	// Check the new settings straight away.
	_ = helpers.WriteFileAtomic(filepath.Join(s.cfg.state, subsNowFile), []byte("1"), 0o644)
	helpers.WriteJSON(w, map[string]bool{"ok": true})
	return nil
}

func (s *server) handleSettingsSubsCheck(w http.ResponseWriter, r *http.Request) error {
	if err := helpers.WriteFileAtomic(filepath.Join(s.cfg.state, subsNowFile), []byte(time.Now().Format(time.RFC3339)), 0o644); err != nil {
		return err
	}
	helpers.WriteJSON(w, map[string]bool{"ok": true})
	return nil
}
