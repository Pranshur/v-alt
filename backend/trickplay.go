package main

import (
	"context"
	"log"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"sync"
	"time"

	"vault/helpers"
	"vault/media"
)

// Trickplay for players: asked for as a film starts, made then if it isn't yet (that film first), and otherwise made
// for the library a film at a time while the NAS is quiet.

var trickMu sync.Mutex
var trickBusy = map[string]bool{}
var trickFailed = map[string]bool{}

// handleTrick says whether a film's scrubbing frames are ready, and starts making them if not.
func (s *server) handleTrick(w http.ResponseWriter, r *http.Request) error {
	p, err := s.libraryFile(r.URL.Query().Get("path"))
	if err != nil {
		return err
	}
	st, err := s.root.Stat(p)
	if err != nil {
		return err
	}
	if m, ok := s.thumbs.Trick(p, st); ok {
		helpers.WriteJSON(w, map[string]any{"ready": true, "meta": m})
		return nil
	}
	if !s.thumbs.CanTrick() {
		helpers.WriteJSON(w, map[string]any{"ready": false})
		return nil
	}
	trickMu.Lock()
	start := !trickBusy[p]
	trickBusy[p] = true
	trickMu.Unlock()
	if start {
		go func() {
			defer func() { trickMu.Lock(); delete(trickBusy, p); trickMu.Unlock() }()
			ctx, cancel := context.WithTimeout(s.life, 2*time.Hour)
			defer cancel()
			if _, err := s.thumbs.MakeTrick(ctx, p, st, false, nil); err != nil {
				log.Printf("trickplay %s: %v", p, err)
			}
		}()
	}
	helpers.WriteJSON(w, map[string]any{"ready": false, "working": true})
	return nil
}

// handleTrickSheet sends one sheet of a film's scrubbing frames.
func (s *server) handleTrickSheet(w http.ResponseWriter, r *http.Request) error {
	p, err := s.libraryFile(r.URL.Query().Get("path"))
	if err != nil {
		return err
	}
	st, err := s.root.Stat(p)
	if err != nil {
		return err
	}
	n, err := strconv.Atoi(r.URL.Query().Get("n"))
	m, ok := s.thumbs.Trick(p, st)
	if err != nil || !ok || n < 1 || n > m.Sheets {
		return httpError{Code: http.StatusNotFound, Msg: "Those frames aren't made yet."}
	}
	f, err := helpers.OpenRead(s.root, s.thumbs.TrickSheet(p, st, n))
	if err != nil {
		return err
	}
	defer f.Close()
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
	http.ServeContent(w, r, "", time.Time{}, f)
	return nil
}

// trickNext makes the scrubbing frames of the next film or episode without them, newest first, while the NAS is
// quiet; it says whether it did one.
func (s *server) trickNext(ctx context.Context) bool {
	if !s.thumbs.CanTrick() || !s.work.Night() {
		return false
	}
	items := slices.Clone(s.library())
	sort.Slice(items, func(i, j int) bool { return items[i].MTime > items[j].MTime })
	for _, it := range items {
		trickMu.Lock()
		failed := trickFailed[it.Path]
		trickMu.Unlock()
		if failed {
			continue
		}
		if it.Dir || media.Kind(it.Path) == "" || !media.IsVideo(it.Name) {
			continue
		}
		st, err := s.root.Stat(it.Path)
		if err != nil {
			continue
		}
		if _, ok := s.thumbs.Trick(it.Path, st); ok {
			continue
		}
		trickMu.Lock()
		busy := trickBusy[it.Path]
		trickMu.Unlock()
		if busy {
			continue
		}
		src := s.cfg.root + "/" + it.Path
		yielded, err := s.thumbs.MakeTrick(ctx, it.Path, st, true, func(pid int, stop func()) bool { return s.watchMux(ctx, pid, src, stop) })
		if err != nil {
			log.Printf("trickplay %s: %v", it.Path, err)
			trickMu.Lock()
			helpers.Cap(trickFailed, 1000)
			trickFailed[it.Path] = true // not tried again until V-alt restarts (or a thousand others have failed)
			trickMu.Unlock()
			continue
		}
		return !yielded
	}
	return false
}
