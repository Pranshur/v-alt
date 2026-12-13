package main

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"vault/helpers"
)

// Private: a folder behind a PIN. Its files live in the internal folder, which Files, Search, Photos, Media, previews
// and share links can't reach, so they show nowhere else. Only these routes open it, and only with a key that a
// correct PIN gives: the key lives in the page's memory (never stored), and lapses after a few idle minutes.
// Each person has their own (a member's Vault has its own root and state), so nobody sees another's.
// The files aren't encrypted: someone with the NAS itself (its drive, or root on it) can read them.

const (
	privateDir     = internalDir + "/private"
	privatePinFile = "private-pin.json"
	privateIdle    = 10 * time.Minute
	privateIter    = 100_000
)

var pinShape = regexp.MustCompile(`^[0-9]{4,8}$`)

type privateState struct {
	mu        sync.Mutex
	keys      map[string]time.Time // key -> when it lapses
	fails     int
	waitUntil time.Time
}

type privatePin struct {
	Salt string `json:"salt"`
	Hash string `json:"hash"`
	Iter int    `json:"iter"`
}

func hashPin(pin string, salt []byte, iter int) []byte {
	k, _ := pbkdf2.Key(sha256.New, pin, salt, iter, 32)
	return k
}

func (s *server) privatePin() (privatePin, bool) {
	var p privatePin
	return p, s.readJSONFile(privatePinFile, &p) && p.Hash != ""
}

func (s *server) savePin(pin string) error {
	salt := make([]byte, 16)
	_, _ = rand.Read(salt)
	data, _ := json.Marshal(privatePin{hex.EncodeToString(salt), hex.EncodeToString(hashPin(pin, salt, privateIter)), privateIter})
	tmp := filepath.Join(s.cfg.state, privatePinFile+".tmp")
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(s.cfg.state, privatePinFile))
}

// checkPin compares a PIN, and after five wrong ones makes each further try wait longer (30 s, doubling, up to an hour).
// Each try counts as wrong before it's checked, so guesses sent all at once can't slip past the wait.
func (s *server) checkPin(pin string) error {
	p, ok := s.privatePin()
	if !ok {
		return httpError{Code: http.StatusConflict, Msg: "Set a PIN first."}
	}
	ps := &s.priv
	ps.mu.Lock()
	if wait := time.Until(ps.waitUntil); wait > 0 {
		ps.mu.Unlock()
		return httpError{Code: http.StatusTooManyRequests, Msg: "Too many wrong PINs. Try again in " + roundWait(wait) + "."}
	}
	ps.fails++
	if ps.fails >= 5 {
		ps.waitUntil = time.Now().Add(min(time.Hour, 30*time.Second<<min(ps.fails-5, 7)))
	}
	ps.mu.Unlock()
	salt, _ := hex.DecodeString(p.Salt)
	want, _ := hex.DecodeString(p.Hash)
	if subtle.ConstantTimeCompare(hashPin(pin, salt, p.Iter), want) != 1 {
		return httpError{Code: http.StatusForbidden, Msg: "Wrong PIN."}
	}
	ps.mu.Lock()
	ps.fails, ps.waitUntil = 0, time.Time{}
	ps.mu.Unlock()
	return nil
}

func roundWait(d time.Duration) string {
	if d < time.Minute {
		return "a few seconds"
	}
	return (d.Round(time.Minute)).String()
}

func (s *server) newPrivateKey() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	k := hex.EncodeToString(b)
	ps := &s.priv
	ps.mu.Lock()
	defer ps.mu.Unlock()
	if ps.keys == nil {
		ps.keys = map[string]time.Time{}
	}
	now := time.Now()
	for old, until := range ps.keys {
		if now.After(until) {
			delete(ps.keys, old)
		}
	}
	ps.keys[k] = now.Add(privateIdle)
	return k
}

// privateOpen says whether the request carries a live key (in X-Private, or ?k= for a picture or film), and keeps it
// alive.
func (s *server) privateOpen(r *http.Request) bool {
	k := r.Header.Get("X-Private")
	if k == "" {
		k = r.URL.Query().Get("k")
	}
	if k == "" {
		return false
	}
	ps := &s.priv
	ps.mu.Lock()
	defer ps.mu.Unlock()
	until, ok := ps.keys[k]
	if !ok || time.Now().After(until) {
		delete(ps.keys, k)
		return false
	}
	ps.keys[k] = time.Now().Add(privateIdle)
	return true
}

var errLocked = httpError{Code: http.StatusUnauthorized, Msg: "Private is locked."}

// privatePath is a path inside Private, as the page names it ("" for the top).
func privatePath(p string) (string, error) {
	p = strings.Trim(p, "/")
	if p == "" {
		return privateDir, nil
	}
	if !fs.ValidPath(p) {
		return "", errBadPath
	}
	return privateDir + "/" + p, nil
}

func (s *server) handlePrivate(w http.ResponseWriter, r *http.Request) error {
	_, set := s.privatePin()
	out := map[string]any{"pin": set, "open": false}
	if set && s.privateOpen(r) {
		dir, err := privatePath(r.URL.Query().Get("path"))
		if err != nil {
			return err
		}
		_ = s.root.MkdirAll(privateDir, 0o700)
		items, err := s.readDir(dir)
		if err != nil {
			return err
		}
		for i := range items {
			items[i].Path = strings.TrimPrefix(items[i].Path, privateDir+"/")
		}
		out["open"], out["entries"] = true, items
	}
	helpers.WriteJSON(w, out)
	return nil
}

// handlePrivatePin sets the PIN the first time, or changes it given the current one.
func (s *server) handlePrivatePin(w http.ResponseWriter, r *http.Request) error {
	var req struct{ Pin, Old string }
	if err := readBatch(r, &req); err != nil {
		return err
	}
	if !pinShape.MatchString(req.Pin) {
		return httpError{Code: http.StatusBadRequest, Msg: "A PIN is 4 to 8 digits."}
	}
	if _, set := s.privatePin(); set {
		if err := s.checkPin(req.Old); err != nil {
			return err
		}
	}
	if err := s.savePin(req.Pin); err != nil {
		return err
	}
	s.priv.mu.Lock()
	s.priv.keys = nil // every open copy locks
	s.priv.mu.Unlock()
	helpers.WriteJSON(w, map[string]string{"key": s.newPrivateKey()})
	return nil
}

func (s *server) handlePrivateUnlock(w http.ResponseWriter, r *http.Request) error {
	var req struct{ Pin string }
	if err := readBatch(r, &req); err != nil {
		return err
	}
	if err := s.checkPin(req.Pin); err != nil {
		return err
	}
	helpers.WriteJSON(w, map[string]string{"key": s.newPrivateKey()})
	return nil
}

func (s *server) handlePrivateLock(w http.ResponseWriter, r *http.Request) error {
	if k := r.Header.Get("X-Private"); k != "" {
		s.priv.mu.Lock()
		delete(s.priv.keys, k)
		s.priv.mu.Unlock()
	}
	helpers.WriteJSON(w, map[string]bool{"ok": true})
	return nil
}

// handlePrivateAdd moves files and folders from Files into Private. It needs only a PIN to exist, not Private open:
// putting something away gives nothing away.
func (s *server) handlePrivateAdd(w http.ResponseWriter, r *http.Request) error {
	var req struct{ Paths []string }
	if err := readBatch(r, &req); err != nil {
		return err
	}
	if _, set := s.privatePin(); !set {
		return httpError{Code: http.StatusConflict, Msg: "Set a PIN first."}
	}
	if err := s.root.MkdirAll(privateDir, 0o700); err != nil {
		return err
	}
	moved, failed := 0, 0
	var ms []move
	s.mu.Lock()
	for _, raw := range req.Paths {
		p, err := safePath(raw)
		// Not the top, nor shared folders or people's spaces, which aren't only yours.
		if err != nil || p == "." || p == "Shared" || strings.HasPrefix(p, "Shared/") || p == usersDir || strings.HasPrefix(p, usersDir+"/") {
			failed++
			continue
		}
		if real, aliased := s.shareAlias(p); aliased || real != p {
			failed++
			continue
		}
		name, err := s.uniqueName(privateDir, path.Base(p))
		if err == nil {
			err = s.rename(p, privateDir+"/"+name)
		}
		if err != nil {
			failed++
			continue
		}
		ms = append(ms, move{From: p}) // gone from Files, and from every share and link
		moved++
	}
	s.moved(ms)
	s.mu.Unlock()
	s.changed()
	movesAnswer(w, map[string]any{"moved": moved, "failed": failed}, ms)
	return nil
}

// handlePrivateOut moves things from Private back into Files (dest, a folder there), or deletes them for good:
// Trash would show them.
func (s *server) handlePrivateOut(w http.ResponseWriter, r *http.Request) error {
	if !s.privateOpen(r) {
		return errLocked
	}
	var req struct {
		Paths  []string
		Dest   string
		Delete bool
	}
	if err := readBatch(r, &req); err != nil {
		return err
	}
	dest := "."
	if !req.Delete {
		var err error
		if dest, err = safePath(req.Dest); err != nil {
			return err
		}
		if err := s.requireDir(dest); err != nil {
			return err
		}
	}
	done, failed := 0, 0
	s.mu.Lock()
	for _, raw := range req.Paths {
		p, err := privatePath(raw)
		if err != nil || p == privateDir {
			failed++
			continue
		}
		if req.Delete {
			err = s.root.RemoveAll(p)
		} else {
			var name string
			if name, err = s.uniqueName(dest, path.Base(p)); err == nil {
				err = s.rename(p, join(dest, name))
			}
		}
		if err != nil {
			failed++
			continue
		}
		done++
	}
	s.mu.Unlock()
	s.changed()
	helpers.WriteJSON(w, map[string]int{"done": done, "failed": failed})
	return nil
}

// handlePrivateFile serves a file from Private, to view, play or save. Never cached, and never previewed.
func (s *server) handlePrivateFile(w http.ResponseWriter, r *http.Request) error {
	if !s.privateOpen(r) {
		return errLocked
	}
	p, err := privatePath(r.URL.Query().Get("path"))
	if err != nil || p == privateDir {
		return errBadPath
	}
	return serveFile(w, r, s.root, p, helpers.ForPrivate)
}
