package main

import (
	"archive/zip"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"
	"time"

	"vault/helpers"
)

const (
	maxBatch  = 20000
	zipExpiry = 10 * time.Minute
)

type zipJob struct {
	paths   []string
	expires time.Time
}

const maxBatchBody = 8 << 20 // a batch of names, at most

func readBatch(r *http.Request, v any) error { return helpers.ReadJSONUpTo(r, v, maxBatchBody) }

func (s *server) handleTrashBatch(w http.ResponseWriter, r *http.Request) error {
	var req struct{ Paths []string }
	if err := readBatch(r, &req); err != nil {
		return err
	}
	if len(req.Paths) > maxBatch {
		return httpError{Code: http.StatusBadRequest, Msg: "Too many items at once."}
	}
	ids := []string{}
	failed := 0
	var ms []move
	s.mu.Lock()
	for _, raw := range req.Paths {
		p, err := safePath(raw)
		if err != nil || p == "." {
			failed++
			continue
		}
		id, err := s.trashLocked(p)
		if err != nil {
			failed++
			continue
		}
		ids = append(ids, id)
		ms = append(ms, move{From: p})
	}
	s.moved(ms)
	s.mu.Unlock()
	s.changed()
	movesAnswer(w, map[string]any{"ids": ids, "failed": failed}, ms)
	return nil
}

func (s *server) handleRestoreBatch(w http.ResponseWriter, r *http.Request) error {
	var req struct{ IDs []string }
	if err := readBatch(r, &req); err != nil {
		return err
	}
	restored, failed := 0, 0
	s.mu.Lock()
	for _, id := range req.IDs {
		if !validID(id) {
			failed++
			continue
		}
		if _, err := s.restoreLocked(id); err != nil {
			failed++
			continue
		}
		restored++
	}
	s.mu.Unlock()
	s.changed()
	helpers.WriteJSON(w, map[string]int{"restored": restored, "failed": failed})
	return nil
}

func (s *server) handleMove(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Paths []string
		Dest  string
	}
	if err := readBatch(r, &req); err != nil {
		return err
	}
	dest, err := safePath(req.Dest)
	if err != nil {
		return err
	}
	if err := s.requireDir(dest); err != nil {
		return err
	}
	moved, failed := 0, 0
	var ms []move
	s.mu.Lock()
	for _, raw := range req.Paths {
		p, err := safePath(raw)
		// A folder can't go inside itself, and moving to where it already is changes nothing.
		if err != nil || p == "." || dest == p || strings.HasPrefix(dest, p+"/") {
			failed++
			continue
		}
		if path.Dir(p) == dest {
			continue
		}
		name, err := s.uniqueName(dest, path.Base(p))
		if err == nil {
			err = s.rename(p, join(dest, name))
		}
		if err != nil {
			failed++
			continue
		}
		ms = append(ms, move{p, join(dest, name)})
		moved++
	}
	s.moved(ms)
	s.mu.Unlock()
	s.changed()
	movesAnswer(w, map[string]any{"moved": moved, "failed": failed}, ms)
	return nil
}

// A download link can't carry thousands of names, so the page first registers the list and then opens a short-lived link.
func (s *server) handleZipPrepare(w http.ResponseWriter, r *http.Request) error {
	var req struct{ Paths []string }
	if err := readBatch(r, &req); err != nil {
		return err
	}
	if len(req.Paths) == 0 || len(req.Paths) > maxBatch {
		return httpError{Code: http.StatusBadRequest, Msg: "Nothing to download."}
	}
	clean := make([]string, 0, len(req.Paths))
	for _, raw := range req.Paths {
		p, err := safePath(raw)
		if err != nil || p == "." {
			return errBadPath
		}
		clean = append(clean, p)
	}
	id := helpers.RandomID()
	now := time.Now()
	s.zipMu.Lock()
	for k, job := range s.zips {
		if now.After(job.expires) {
			delete(s.zips, k)
		}
	}
	s.zips[id] = zipJob{clean, now.Add(zipExpiry)}
	s.zipMu.Unlock()
	helpers.WriteJSON(w, map[string]string{"id": id})
	return nil
}

// handleZip streams as it reads, without compressing: the Pi has no spare CPU, and photos and video don't shrink anyway.
func (s *server) handleZip(w http.ResponseWriter, r *http.Request) error {
	id := r.URL.Query().Get("id")
	s.zipMu.Lock()
	job, ok := s.zips[id]
	s.zipMu.Unlock()
	if !ok || time.Now().After(job.expires) {
		return httpError{Code: http.StatusNotFound, Msg: "That download has expired."}
	}
	name := fmt.Sprintf("V-alt-%d-items.zip", len(job.paths))
	h := w.Header()
	h.Set("Content-Type", "application/zip")
	h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	h.Set("Content-Security-Policy", helpers.FileCSP)
	h.Set("Cache-Control", "no-store")
	zw := zip.NewWriter(w)
	fsys := s.root.FS()
	used := map[string]bool{}
	addFile := func(p, entry string, info fs.FileInfo) error {
		if used[entry] {
			return nil
		}
		used[entry] = true
		f, err := helpers.OpenRead(s.root, p)
		if err != nil {
			return nil
		}
		defer f.Close()
		hdr := &zip.FileHeader{Name: entry, Method: zip.Store, Modified: info.ModTime()}
		hdr.SetMode(info.Mode().Perm())
		out, err := zw.CreateHeader(hdr)
		if err != nil {
			return err
		}
		_, err = io.Copy(out, f)
		return err
	}
	for _, p := range job.paths {
		base := path.Dir(p)
		err := fs.WalkDir(fsys, p, func(cur string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if !helpers.VisibleName(d.Name()) {
				if d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if !d.Type().IsRegular() {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return nil
			}
			entry := cur
			if base != "." {
				entry = strings.TrimPrefix(cur, base+"/")
			}
			return addFile(cur, entry, info)
		})
		if err != nil {
			// The viewer cancelled or the connection dropped. The headers are already sent, so just stop.
			return nil
		}
	}
	_ = zw.Close()
	return nil
}
