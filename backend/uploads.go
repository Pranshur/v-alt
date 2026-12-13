package main

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
	"syscall"
	"time"

	"vault/helpers"
)

/* Resumable uploads */

// Each upload is a folder under .vault/uploads holding what has arrived so far, so a dropped connection, a closed
// tab or a power cut only loses the chunk in flight. Sessions nobody finishes are cleared after three days.
const (
	uploadsDir  = internalDir + "/uploads"
	maxChunk    = 16 << 20
	uploadKeep  = 72 * time.Hour
	maxRelDepth = 24
)

type uploadMeta struct {
	Key     string `json:"key"`
	Dir     string `json:"dir"`
	Rel     string `json:"rel"`
	Size    int64  `json:"size"`
	Created int64  `json:"created"`
}

func validRel(rel string) error {
	parts := strings.Split(rel, "/")
	if len(parts) > maxRelDepth {
		return httpError{Code: http.StatusBadRequest, Msg: "That folder is nested too deeply."}
	}
	for _, part := range parts {
		if err := validName(part); err != nil {
			return err
		}
	}
	return nil
}

func (s *server) uploadState(id string) (uploadMeta, int64, error) {
	var m uploadMeta
	if !validID(id) {
		return m, 0, errBadPath
	}
	b, err := s.root.ReadFile(uploadsDir + "/" + id + "/meta.json")
	if err != nil {
		return m, 0, httpError{Code: http.StatusNotFound, Msg: "That upload has expired. Please start it again."}
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return m, 0, err
	}
	st, err := s.root.Stat(uploadsDir + "/" + id + "/data")
	if err != nil {
		return m, 0, err
	}
	return m, st.Size(), nil
}

func (s *server) handleUploadStart(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Path, Name, Rel, Key string
		Size                 int64
	}
	if err := helpers.ReadJSON(r, &req); err != nil {
		return err
	}
	dir, err := safePath(req.Path)
	if err != nil {
		return err
	}
	if err := s.requireDir(dir); err != nil {
		return err
	}
	rel := req.Rel
	if rel == "" {
		rel = strings.ReplaceAll(req.Name, "/", "-")
	}
	rel = cleanRel(rel)
	if err := validRel(rel); err != nil {
		return err
	}
	if req.Size < 0 || len(req.Key) > 1024 {
		return httpError{Code: http.StatusBadRequest, Msg: "That request wasn't understood."}
	}
	if err := s.roomFor(req.Size); err != nil {
		return err
	}
	// The same file to the same place picks up where it stopped.
	if f, err := helpers.OpenRead(s.root, uploadsDir); err == nil {
		names, _ := f.Readdirnames(-1)
		f.Close()
		for _, id := range names {
			m, got, err := s.uploadState(id)
			if err == nil && req.Key != "" && m.Key == req.Key && m.Dir == dir && m.Rel == rel && m.Size == req.Size && got <= m.Size {
				helpers.WriteJSON(w, map[string]any{"id": id, "received": got})
				return nil
			}
		}
	}
	_, free, err := diskSpace(s.cfg.root)
	if err != nil {
		return err
	}
	if uint64(req.Size)+freeMargin > free {
		return httpError{Code: http.StatusInsufficientStorage, Msg: "There isn't enough free space for that file."}
	}
	id := helpers.RandomID()
	base := uploadsDir + "/" + id
	if err := s.root.MkdirAll(base, 0o755); err != nil {
		return err
	}
	data, _ := json.Marshal(uploadMeta{req.Key, dir, rel, req.Size, time.Now().Unix()})
	if err := s.root.WriteFile(base+"/data", nil, 0o644); err != nil {
		return err
	}
	if err := s.root.WriteFile(base+"/meta.json", data, 0o644); err != nil {
		return err
	}
	helpers.WriteJSON(w, map[string]any{"id": id, "received": 0})
	return nil
}

func (s *server) handleUploadChunk(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	id := q.Get("id")
	m, got, err := s.uploadState(id)
	if err != nil {
		return err
	}
	offset, err := strconv.ParseInt(q.Get("offset"), 10, 64)
	if err != nil || offset != got {
		helpers.WriteJSONStatus(w, http.StatusConflict, map[string]any{"error": "Out of step.", "received": got})
		return nil
	}
	if r.ContentLength < 0 || r.ContentLength > maxChunk || got+r.ContentLength > m.Size {
		return httpError{Code: http.StatusBadRequest, Msg: "That piece doesn't fit the file."}
	}
	f, err := helpers.OpenFile(s.root, uploadsDir+"/"+id+"/data", os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, http.MaxBytesReader(w, r.Body, maxChunk))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	_, now, _ := s.uploadState(id)
	if err != nil {
		if errors.Is(err, syscall.ENOSPC) {
			return httpError{Code: http.StatusInsufficientStorage, Msg: "The drive is full."}
		}
		// Whatever arrived is kept, and the page continues from there.
		helpers.WriteJSONStatus(w, http.StatusConflict, map[string]any{"error": "The piece was cut short.", "received": now})
		return nil
	}
	helpers.WriteJSON(w, map[string]int64{"received": now})
	return nil
}

func (s *server) handleUploadFinish(w http.ResponseWriter, r *http.Request) error {
	var req struct{ ID string }
	if err := helpers.ReadJSON(r, &req); err != nil {
		return err
	}
	m, got, err := s.uploadState(req.ID)
	if err != nil {
		return err
	}
	if got != m.Size {
		helpers.WriteJSONStatus(w, http.StatusConflict, map[string]any{"error": "The file isn't complete yet.", "received": got})
		return nil
	}
	dir := m.Dir
	parts := strings.Split(m.Rel, "/")
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, part := range parts[:len(parts)-1] {
		dir = join(dir, part)
		if err := s.root.Mkdir(dir, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
		if err := s.requireDir(dir); err != nil {
			return err
		}
	}
	// A name with no extension (Google Drive gives a document's title, "Aadhaar Card", not its file name): what's
	// inside says what it is, so it opens, previews and downloads as that.
	base := parts[len(parts)-1]
	if path.Ext(base) == "" {
		if f, err := helpers.OpenRead(s.root, uploadsDir+"/"+req.ID+"/data"); err == nil {
			base += extFromContent(f)
			f.Close()
		}
	}
	name, err := s.uniqueName(dir, base)
	if err != nil {
		return err
	}
	if err := s.rename(uploadsDir+"/"+req.ID+"/data", join(dir, name)); err != nil {
		return err
	}
	_ = s.root.RemoveAll(uploadsDir + "/" + req.ID)
	s.changed()
	helpers.WriteJSON(w, map[string]string{"name": name, "path": join(dir, name)})
	return nil
}

func (s *server) handleUploadCancel(w http.ResponseWriter, r *http.Request) error {
	var req struct{ ID string }
	if err := helpers.ReadJSON(r, &req); err != nil {
		return err
	}
	if !validID(req.ID) {
		return errBadPath
	}
	_ = s.root.RemoveAll(uploadsDir + "/" + req.ID)
	helpers.WriteJSON(w, map[string]bool{"ok": true})
	return nil
}

func (s *server) purgeUploads() {
	f, err := helpers.OpenRead(s.root, uploadsDir)
	if err != nil {
		return
	}
	names, _ := f.Readdirnames(-1)
	f.Close()
	for _, id := range names {
		if st, err := s.root.Stat(uploadsDir + "/" + id); err == nil && time.Since(st.ModTime()) > uploadKeep {
			_ = s.root.RemoveAll(uploadsDir + "/" + id)
		}
	}
}
