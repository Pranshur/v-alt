package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"vault/macjob"

	"vault/helpers"
	"vault/install"
	"vault/media"
	"vault/playable"
)

// A computer at home converting pictures for older Chromecast devices (the Mac helper). The Pi can repackage a film in
// minutes, but it can't change its picture: HEVC to H.264 is about 12 hours a film on it. A computer with video
// hardware does it in well under one. So the films an older Chromecast can't show are handed, one at a time, to such
// a computer: it fetches the film, converts it, and sends the copy back, which is checked and takes the original's
// place (the original kept in the Trash). It speaks to V-alt on the home network, on a port of its own, with a key
// only it has; it can only fetch the film it was given and send back its copy, nothing else.

const (
	macTokenFile  = "mac-helper-token" // in the state folder; with no key, there's no helper port
	macNowFile    = "mac-now.json"     // what the helper is doing, for the film's page (anyone's V-alt reads it)
	macSkipFile   = "mac-skip.json"    // films it couldn't convert, and why: not handed out again
	macClaimFor   = 45 * time.Minute   // a film handed out and not heard of for this long can go to it again
	macStatusLife = 3 * time.Minute    // the helper's report, shown while it's this fresh
)

var macAddr = install.MacAddr // the helper's port, on the home network

type macHelper struct {
	mu      sync.Mutex
	claimed string
	seen    time.Time
}

// macNow is what the helper is doing with a film: downloading, converting or uploading, how far, and whether it has
// stopped for a while (the Mac in use, or on battery).
type macNow struct {
	macjob.Progress
	At int64 `json:"at"`
}

// macQueue is the library's videos an older Chromecast can't show and repackaging can't fix, films before episodes;
// only those whose format is known (the rest are read in the background as the library is listed).
func (s *server) macQueue() []string {
	skip := s.macSkipped()
	var films, episodes []string
	for _, it := range s.library() {
		kind := media.Kind(it.Path)
		if it.Kind != "video" || kind == "" || skip[it.Path] != "" {
			continue
		}
		if media.IsSample(it.Name, it.Size) {
			continue
		}
		st, err := s.root.Stat(it.Path)
		if err != nil {
			continue
		}
		f, known := s.knownFormat(it.Path, st)
		if !known || f.Video == "" {
			continue
		}
		if ok, fixable, _ := playable.ForCast(f.plays()); ok || fixable {
			continue
		}
		if kind == "movie" {
			films = append(films, it.Path)
		} else {
			episodes = append(episodes, it.Path)
		}
	}
	slices.Sort(films)
	slices.Sort(episodes)
	return append(films, episodes...)
}

func (s *server) macSkipped() map[string]string {
	out := map[string]string{}
	if b, err := os.ReadFile(filepath.Join(s.cfg.state, macSkipFile)); err == nil {
		_ = json.Unmarshal(b, &out)
	}
	return out
}

// serveMacHelper listens for the helper on the home network, while there's a key for it.
func (s *server) serveMacHelper(ctx context.Context) {
	if _, err := os.Stat(filepath.Join(s.cfg.state, macTokenFile)); err != nil {
		return
	}
	srv := &http.Server{Addr: macAddr, Handler: s.macHandler(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 16 << 10}
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()
	log.Printf("Mac helper port on %s", macAddr)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Printf("Mac helper port: %v", err)
	}
}

// macHandler is the helper's requests, each needing the key.
func (s *server) macHandler() http.Handler {
	mux := http.NewServeMux()
	h := &macHelper{}
	var wrong sync.Mutex // wrong keys wait their turn, so guessing stays slow even when guesses come all at once
	handle := func(pattern string, fn func(http.ResponseWriter, *http.Request, *macHelper) error) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if !s.macKeyOK(r) {
				wrong.Lock()
				time.Sleep(time.Second)
				wrong.Unlock()
				http.Error(w, "Not allowed", http.StatusForbidden)
				return
			}
			if err := fn(w, r, h); err != nil {
				var he httpError
				if errors.As(err, &he) {
					http.Error(w, he.Msg, he.Code)
					return
				}
				log.Printf("mac helper %s: %v", pattern, err)
				http.Error(w, "Something went wrong", http.StatusInternalServerError)
			}
		})
	}
	handle("GET /mac/next", s.handleMacNext)
	handle("GET /mac/file", s.handleMacFile)
	handle("POST /mac/progress", s.handleMacProgress)
	handle("PUT /mac/result", s.handleMacResult)
	handle("POST /mac/failed", s.handleMacFailed)
	return mux
}

// The key, read each time (so it can be changed without a restart), compared in constant time.
func (s *server) macKeyOK(r *http.Request) bool {
	want, err := os.ReadFile(filepath.Join(s.cfg.state, macTokenFile))
	key := strings.TrimSpace(string(want))
	got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return err == nil && len(key) >= 32 && ok && subtle.ConstantTimeCompare([]byte(got), []byte(key)) == 1
}

// The film handed out: the one already given, while the helper keeps in touch; else the first waiting.
func (s *server) handleMacNext(w http.ResponseWriter, r *http.Request, h *macHelper) error {
	q := s.macQueue()
	h.mu.Lock()
	defer h.mu.Unlock()
	if !(h.claimed != "" && time.Since(h.seen) < macClaimFor && slices.Contains(q, h.claimed)) {
		h.claimed = ""
		if len(q) > 0 {
			h.claimed = q[0]
		}
	}
	if h.claimed == "" {
		w.WriteHeader(http.StatusNoContent)
		return nil
	}
	h.seen = time.Now()
	st, err := s.root.Stat(h.claimed)
	if err != nil {
		h.claimed = ""
		return httpError{Code: http.StatusConflict, Msg: "That film isn't there any more."}
	}
	helpers.WriteJSON(w, macjob.Job{Path: h.claimed, Size: st.Size(), MTime: st.ModTime().Unix(), Left: len(q), Lang: preferredLang()})
	return nil
}

// given says whether p is the film handed out, keeping the helper's claim alive.
func (h *macHelper) given(p string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if p == "" || p != h.claimed {
		return false
	}
	h.seen = time.Now()
	return true
}

func (s *server) handleMacFile(w http.ResponseWriter, r *http.Request, h *macHelper) error {
	p := r.URL.Query().Get("path")
	if !h.given(p) {
		return httpError{Code: http.StatusForbidden, Msg: "That isn't the film handed out."}
	}
	if err := serveFile(w, r, s.root, p, helpers.ForCopy); err != nil {
		return httpError{Code: http.StatusNotFound, Msg: "That film isn't there any more."}
	}
	return nil
}

func (s *server) handleMacProgress(w http.ResponseWriter, r *http.Request, h *macHelper) error {
	var req macNow
	if err := helpers.ReadJSONUpTo(r, &req, 4<<10); err != nil {
		return err
	}
	if !h.given(req.Path) {
		return httpError{Code: http.StatusForbidden, Msg: "That isn't the film handed out."}
	}
	if !slices.Contains([]string{"downloading", "converting", "uploading"}, req.Stage) {
		return httpError{Code: http.StatusBadRequest, Msg: "Bad stage."}
	}
	req.Done = min(max(req.Done, 0), 1)
	if len(req.Why) > 40 {
		req.Why = req.Why[:40]
	}
	req.At = time.Now().Unix()
	_ = helpers.WriteJSONFile(filepath.Join(s.cfg.state, macNowFile), req, 0o644)
	helpers.WriteJSON(w, map[string]any{"ok": true})
	return nil
}

// The converted copy: written beside the film, checked (one picture an older Chromecast shows, at most 1080p, as
// long as the film, with its sound), and put in the film's place.
func (s *server) handleMacResult(w http.ResponseWriter, r *http.Request, h *macHelper) error {
	p := r.URL.Query().Get("path")
	if !h.given(p) {
		return httpError{Code: http.StatusForbidden, Msg: "That isn't the film handed out."}
	}
	// Room for the copy as said, or, when it isn't said, for one as big as the film.
	rw, err := s.startRewrite(r.Context(), p, macPart, r.ContentLength)
	if err != nil {
		return err
	}
	defer rw.Close()
	if err := rw.receive(r.Body, r.ContentLength); err != nil {
		return err
	}
	if why := rw.check(r.Context(), func(before, after playable.Probe) string { return macCheck(r.Context(), rw.tmp, before, after) }); why != "" {
		log.Printf("mac helper: copy of %s refused: %s", p, why)
		return httpError{Code: http.StatusUnprocessableEntity, Msg: why}
	}
	np, err := rw.replaceAsMP4(0)
	if err != nil {
		return err
	}
	h.mu.Lock()
	h.claimed = ""
	h.mu.Unlock()
	_ = os.Remove(filepath.Join(s.cfg.state, macNowFile))
	log.Printf("plays on older Chromecast devices now (converted on the Mac): %s", np)
	helpers.WriteJSON(w, map[string]any{"ok": true, "path": np})
	return nil
}

// macCheck says what's wrong with a converted copy, or "": it must be the same film, no bigger than 1080p, and one an
// older Chromecast plays.
func macCheck(ctx context.Context, tmp string, before, after playable.Probe) string {
	if why := playable.SameFilm(before, after, -1); why != "" {
		return why
	}
	f := readFormat(ctx, tmp)
	if ok, _, why := playable.ForCast(f.plays()); !ok {
		return "An older Chromecast couldn't play the copy: " + why
	}
	return ""
}

// The helper couldn't convert a film: it isn't handed out again (it's in mac-skip.json with why).
func (s *server) handleMacFailed(w http.ResponseWriter, r *http.Request, h *macHelper) error {
	var req macjob.Failed
	if err := helpers.ReadJSONUpTo(r, &req, 4<<10); err != nil {
		return err
	}
	if !h.given(req.Path) {
		return httpError{Code: http.StatusForbidden, Msg: "That isn't the film handed out."}
	}
	if len(req.Why) > 200 {
		req.Why = req.Why[:200]
	}
	skip := s.macSkipped()
	skip[req.Path] = req.Why + " (" + time.Now().Format("2 Jan") + ")"
	if err := helpers.WriteJSONFile(filepath.Join(s.cfg.state, macSkipFile), skip, 0o644); err != nil {
		return err
	}
	h.mu.Lock()
	h.claimed = ""
	h.mu.Unlock()
	_ = os.Remove(filepath.Join(s.cfg.state, macNowFile))
	log.Printf("mac helper couldn't convert %s: %s", req.Path, req.Why)
	helpers.WriteJSON(w, map[string]any{"ok": true})
	return nil
}

// macStatus is the helper's last report, while it's fresh (dir: the owner's state folder).
func macStatus(dir string) *macNow {
	var m macNow
	b, err := os.ReadFile(filepath.Join(dir, macNowFile))
	if err != nil || json.Unmarshal(b, &m) != nil || time.Since(time.Unix(m.At, 0)) > macStatusLife {
		return nil
	}
	return &m
}
