package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/gif" // GIF and PNG previews: image.Decode reads only the formats imported
	"image/jpeg"
	_ "image/png"
	"io"
	"io/fs"
	"log"
	"math"
	"mime"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"
)

// Files: browsing, the file index behind the Gallery and Search, uploads, renaming, moving, copying and the trash.

type coverEntry struct {
	mtime  int64
	covers []string
	count  int
}

type entry struct {
	Name  string `json:"name"`
	Path  string `json:"path"`
	Dir   bool   `json:"dir"`
	Size  int64  `json:"size"`
	MTime int64  `json:"mtime"`
	Kind  string `json:"kind"`
	Cover string `json:"cover,omitempty"`
	// Folders only: up to four photos for the card, and how many items are directly inside.
	Covers []string `json:"covers,omitempty"`
	Count  int      `json:"count,omitempty"`
	Star   bool     `json:"star,omitempty"`
	Taken  int64    `json:"taken,omitempty"`
}

type indexItem struct {
	entry
	lower string
}

func diskSpace(p string) (total, free uint64, err error) {
	var st syscall.Statfs_t
	if err = syscall.Statfs(p, &st); err != nil {
		return 0, 0, err
	}
	return st.Blocks * uint64(st.Bsize), st.Bavail * uint64(st.Bsize), nil
}

func (s *server) handleStats(w http.ResponseWriter, r *http.Request) error {
	total, free, err := diskSpace(s.cfg.root)
	if err != nil {
		return err
	}
	WriteJSON(w, map[string]uint64{"total": total, "free": free})
	return nil
}

func (s *server) entryFor(dir string, info fs.FileInfo) (entry, bool) {
	name := info.Name()
	if !VisibleName(name) || (!info.IsDir() && !info.Mode().IsRegular()) {
		return entry{}, false
	}
	p := name
	if dir != "." {
		p = dir + "/" + name
	}
	e := entry{Name: name, Path: p, Dir: info.IsDir(), Size: info.Size(), MTime: info.ModTime().Unix(), Kind: KindOf(name)}
	if info.IsDir() {
		e.Kind, e.Size = "dir", 0
	}
	return e, true
}

func (s *server) readDir(dir string) ([]entry, error) {
	f, err := OpenRead(s.root, dir)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	items, err := f.ReadDir(-1)
	if err != nil {
		return nil, httpError{Code: http.StatusBadRequest, Msg: "That isn't a folder."}
	}
	out := make([]entry, 0, len(items))
	for _, it := range items {
		// DirEntry.Info is an lstat, so symlinks are seen as symlinks and left out.
		info, err := it.Info()
		if err != nil {
			continue
		}
		if e, ok := s.entryFor(dir, info); ok {
			out = append(out, e)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Dir != out[j].Dir {
			return out[i].Dir
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out, nil
}

// findCovers picks up to four photos for a folder's card, spread through the folder and looking one level down
// for folders of folders. It also reports how many items are directly inside.
func (s *server) findCovers(dir string, depth int) ([]string, int) {
	items, err := s.readDir(dir)
	if err != nil {
		return nil, 0
	}
	var photos []string
	for _, e := range items {
		if e.Kind == "image" && Thumbable(e.Name) {
			photos = append(photos, e.Path)
		}
	}
	out := photos
	if len(photos) > 4 {
		out = nil
		for i := range 4 {
			out = append(out, photos[i*len(photos)/4])
		}
	}
	if depth > 0 && len(out) < 4 {
		for i, e := range items {
			if i >= 12 || !e.Dir || len(out) >= 4 {
				break
			}
			sub, _ := s.findCovers(e.Path, depth-1)
			for _, c := range sub {
				if len(out) < 4 {
					out = append(out, c)
				}
			}
		}
	}
	return out, len(items)
}

// coverFor keeps folder covers in memory, because looking inside every subfolder on each visit is slow on this disk.
func (s *server) coverFor(e entry) ([]string, int) {
	s.coverMu.Lock()
	c, ok := s.covers[e.Path]
	s.coverMu.Unlock()
	if ok && c.mtime == e.MTime && (len(c.covers) == 0 || s.stillThere(c.covers[0])) {
		return c.covers, c.count
	}
	covers, count := s.findCovers(e.Path, 1)
	s.coverMu.Lock()
	Cap(s.covers, 5000)
	s.covers[e.Path] = coverEntry{e.MTime, covers, count}
	s.coverMu.Unlock()
	return covers, count
}

func (s *server) stillThere(p string) bool {
	_, err := s.root.Lstat(p)
	return err == nil
}

func (s *server) handleList(w http.ResponseWriter, r *http.Request) error {
	asked, err := s.safePath(r.URL.Query().Get("path"))
	if err != nil {
		return err
	}
	// A shared folder seen from inside someone's space lists the folder it shows; its entries keep their real paths.
	dir, _ := s.shareAlias(asked)
	items, err := s.readDir(dir)
	if err != nil {
		return err
	}
	// Shared folders have their own tab, so the top of Files is only your own things.
	if dir == "." {
		items = slices.DeleteFunc(items, func(e entry) bool { return e.Name == "Shared" })
	}
	for i := range items {
		if items[i].Dir {
			real := items[i]
			real.Path, _ = s.shareAlias(real.Path)
			items[i].Covers, items[i].Count = s.coverFor(real)
			if len(items[i].Covers) > 0 {
				items[i].Cover = items[i].Covers[0]
			}
		}
	}
	s.markStars(items)
	out := map[string]any{"path": strings.TrimPrefix(asked, "."), "entries": items}
	// Inside a folder someone shared with the owner: which, so the page names it and never shows the hidden way there.
	if sh, ok := s.sharedWithOwner(asked); ok {
		out["share"] = map[string]any{"name": sh.Name, "root": sh.Path, "editor": sh.Editor(ownerID)}
	}
	return writeTagged(w, r, out)
}

// library is a cached list of every visible file and the media library's, shared by the Gallery, Search and Media.
func (s *server) library() []indexItem {
	s.indexMu.Lock()
	defer s.indexMu.Unlock()
	gen := s.gen.Load()
	// The timer picks up changes made outside Vault, such as from Samba or phone backup.
	if s.indexGen == gen && time.Since(s.indexAt) < 5*time.Minute {
		return s.index
	}
	var out []indexItem
	_ = fs.WalkDir(s.root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if p == "." {
			return nil
		}
		if !VisibleName(d.Name()) && Dirs[p] == "" {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() && s.netDriveFolder(p) {
			return fs.SkipDir
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		if e, ok := s.entryFor(path.Dir(p), info); ok {
			out = append(out, indexItem{e, strings.ToLower(e.Name)})
		}
		return nil
	})
	s.index, s.indexGen, s.indexAt = out, gen, time.Now()
	return out
}

func (s *server) handlePhotos(w http.ResponseWriter, r *http.Request) error {
	// Newest first, by the date each photo was taken where it's known.
	var out []entry
	for _, it := range s.library() {
		// Films and series are Media's, not the Gallery's.
		if (it.Kind == "image" || it.Kind == "video") && Kind(it.Path) == "" {
			e := it.entry
			e.Taken = s.meta.Get(e.Path, e.Size, e.MTime).Taken
			if e.Taken == 0 {
				e.Taken = e.MTime
			}
			out = append(out, e)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Taken != out[j].Taken {
			return out[i].Taken > out[j].Taken
		}
		return out[i].Path < out[j].Path
	})
	s.markStars(out)
	return writeTagged(w, r, map[string]any{"entries": out})
}

// Words that ask for a kind of file rather than a name: "pdf", "photos", "videos"… alone, or with a name ("pdf
// invoice").
var searchKinds = map[string]string{
	"pdf": "pdf", "pdfs": "pdf", "photo": "image", "photos": "image", "picture": "image", "pictures": "image", "image": "image",
	"images": "image", "video": "video", "videos": "video", "music": "audio", "song": "audio", "songs": "audio", "audio": "audio",
	"document": "text", "documents": "text", "doc": "text", "docs": "text", "notes": "text",
}

func (s *server) handleSearch(w http.ResponseWriter, r *http.Request) error {
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	// A kind of file in the words ("photos beach") picks that kind; the other words are the name.
	var kind string
	var rest []string
	for _, w := range strings.Fields(q) {
		if k, ok := searchKinds[w]; ok && kind == "" {
			kind = k
			continue
		}
		rest = append(rest, w)
	}
	name := strings.Join(rest, " ")
	out := []entry{}
	if q != "" {
		for _, it := range s.library() {
			// By name, as always; or, asked for a kind of file, those of that kind (and name, if one was given too).
			byKind := kind != "" && it.Kind == kind && strings.Contains(it.lower, name)
			if (strings.Contains(it.lower, q) || byKind) && Kind(it.Path) == "" {
				out = append(out, it.entry)
				if len(out) >= maxResults {
					break
				}
			}
		}
	}
	WriteJSON(w, map[string]any{"entries": out})
	return nil
}

func (s *server) handleFile(w http.ResponseWriter, r *http.Request) error {
	p, err := s.safePath(r.URL.Query().Get("path"))
	if err != nil {
		return err
	}
	defer s.work.Streaming()()
	return serveFile(w, r, s.root, p, ForApp)
}

func (s *server) handleThumb(w http.ResponseWriter, r *http.Request) error {
	p, err := s.safePath(r.URL.Query().Get("path"))
	if err != nil {
		return err
	}
	if !s.thumbs.Can(p) {
		return httpError{Code: http.StatusNotFound, Msg: "No preview."}
	}
	size := SizeSmall
	if r.URL.Query().Get("s") == "l" {
		size = SizeLarge
	}
	st, err := s.root.Stat(p)
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return httpError{Code: http.StatusBadRequest, Msg: "That isn't a file."}
	}
	s.thumbs.Foreground.Add(1)
	defer s.thumbs.Foreground.Add(-1)
	cache, err := s.thumbs.Get(r.Context(), p, st, size)
	if err != nil {
		return err
	}
	f, err := OpenRead(s.root, cache)
	if err != nil {
		return err
	}
	defer f.Close()
	cst, err := f.Stat()
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
	http.ServeContent(w, r, "", cst.ModTime(), f)
	return nil
}

// handleFrame serves a picture from a video at a given second, for the player's scene timeline.
func (s *server) handleFrame(w http.ResponseWriter, r *http.Request) error {
	p, err := s.safePath(r.URL.Query().Get("path"))
	if err != nil {
		return err
	}
	at, err := strconv.Atoi(r.URL.Query().Get("t"))
	if err != nil || at < 0 || !IsVideo(p) {
		return httpError{Code: http.StatusBadRequest, Msg: "That isn't a place in a video."}
	}
	st, err := s.root.Stat(p)
	if err != nil {
		return err
	}
	s.thumbs.Foreground.Add(1)
	defer s.thumbs.Foreground.Add(-1)
	cache, err := s.thumbs.Frame(r.Context(), p, st, at)
	if err != nil {
		return err
	}
	f, err := OpenRead(s.root, cache)
	if err != nil {
		return err
	}
	defer f.Close()
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
	http.ServeContent(w, r, "", time.Time{}, f)
	return nil
}

func (s *server) requireDir(p string) error {
	st, err := s.root.Stat(p)
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return httpError{Code: http.StatusBadRequest, Msg: "That isn't a folder."}
	}
	return nil
}

func join(dir, name string) string {
	if dir == "." {
		return name
	}
	return dir + "/" + name
}

// uniqueName never overwrites: "photo.jpg" becomes "photo (1).jpg". Call with s.mu held.
func (s *server) uniqueName(dir, name string) (string, error) {
	ext := path.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	candidate := name
	for i := 1; i < 10000; i++ {
		_, err := s.root.Lstat(join(dir, candidate))
		if errors.Is(err, fs.ErrNotExist) {
			return candidate, nil
		}
		if err != nil {
			return "", err
		}
		candidate = fmt.Sprintf("%s (%d)%s", stem, i, ext)
	}
	return "", httpError{Code: http.StatusConflict, Msg: "Too many items with that name."}
}

func (s *server) handleMkdir(w http.ResponseWriter, r *http.Request) error {
	var req struct{ Path, Name string }
	if err := ReadJSON(r, &req); err != nil {
		return err
	}
	dir, err := s.safePath(req.Path)
	if err != nil {
		return err
	}
	if err := validName(req.Name); err != nil {
		return err
	}
	if err := s.requireDir(dir); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.root.Mkdir(join(dir, req.Name), 0o755); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return httpError{Code: http.StatusConflict, Msg: "Something with that name already exists."}
		}
		return err
	}
	s.changed()
	WriteJSON(w, map[string]string{"name": req.Name})
	return nil
}

func (s *server) handleRename(w http.ResponseWriter, r *http.Request) error {
	var req struct{ Path, Name string }
	if err := ReadJSON(r, &req); err != nil {
		return err
	}
	p, err := s.safePath(req.Path)
	if err != nil || p == "." {
		return errBadPath
	}
	if err := validName(req.Name); err != nil {
		return err
	}
	dest := join(path.Dir(p), req.Name)
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.root.Lstat(p); err != nil {
		return err
	}
	if _, err := s.root.Lstat(dest); err == nil {
		return httpError{Code: http.StatusConflict, Msg: "Something with that name already exists."}
	}
	if err := s.root.Rename(p, dest); err != nil {
		return err
	}
	ms := []move{{p, dest}}
	s.moved(ms)
	s.changed()
	movesAnswer(w, map[string]any{"path": dest}, ms)
	return nil
}

type trashMeta struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Path    string `json:"path"`
	Dir     bool   `json:"dir"`
	Size    int64  `json:"size"`
	Deleted int64  `json:"deleted"`
	Kind    string `json:"kind"`
	Keep    int    `json:"keep,omitempty"` // days kept, when not the usual: an original set aside after converting
}

func (s *server) handleTrash(w http.ResponseWriter, r *http.Request) error {
	var req struct{ Path string }
	if err := ReadJSON(r, &req); err != nil {
		return err
	}
	p, err := s.safePath(req.Path)
	if err != nil || p == "." {
		return errBadPath
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	id, err := s.trashLocked(p)
	if err != nil {
		return err
	}
	ms := []move{{From: p}}
	s.moved(ms)
	s.changed()
	movesAnswer(w, map[string]any{"id": id}, ms)
	return nil
}

func (s *server) trashLocked(p string) (string, error) { return s.trashKeepLocked(p, 0) }

// trashKeepLocked moves something to the Trash, kept for days (the usual 30 when 0). The caller tells moved.
func (s *server) trashKeepLocked(p string, days int) (string, error) {
	st, err := s.root.Lstat(p)
	if err != nil {
		return "", err
	}
	id := RandomID()
	base := trashDir + "/" + id
	if err := s.root.Mkdir(base, 0o755); err != nil {
		return "", err
	}
	meta := trashMeta{ID: id, Name: path.Base(p), Path: p, Dir: st.IsDir(), Size: st.Size(), Deleted: time.Now().Unix(), Kind: KindOf(p), Keep: days}
	if st.IsDir() {
		meta.Kind, meta.Size = "dir", 0
	}
	data, _ := json.Marshal(meta)
	if err := s.root.WriteFile(base+"/meta.json", data, 0o644); err != nil {
		_ = s.root.RemoveAll(base)
		return "", err
	}
	if err := s.rename(p, base+"/item"); err != nil {
		_ = s.root.RemoveAll(base)
		return "", err
	}
	return id, nil
}

func (s *server) trashItems() ([]trashMeta, error) {
	f, err := OpenRead(s.root, trashDir)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	names, err := f.Readdirnames(-1)
	if err != nil {
		return nil, err
	}
	out := []trashMeta{}
	for _, n := range names {
		data, err := s.root.ReadFile(trashDir + "/" + n + "/meta.json")
		if err != nil {
			continue
		}
		var m trashMeta
		if json.Unmarshal(data, &m) == nil && m.ID == n {
			out = append(out, m)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Deleted > out[j].Deleted })
	return out, nil
}

func (s *server) handleTrashList(w http.ResponseWriter, r *http.Request) error {
	items, err := s.trashItems()
	if err != nil {
		return err
	}
	WriteJSON(w, map[string]any{"entries": items, "days": trashDays})
	return nil
}

func validID(id string) bool {
	if len(id) != 16 {
		return false
	}
	for _, c := range id {
		if !strings.ContainsRune("0123456789abcdef", c) {
			return false
		}
	}
	return true
}

func (s *server) handleRestore(w http.ResponseWriter, r *http.Request) error {
	var req struct{ ID string }
	if err := ReadJSON(r, &req); err != nil {
		return err
	}
	if !validID(req.ID) {
		return errBadPath
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	dest, err := s.restoreLocked(req.ID)
	if err != nil {
		return err
	}
	s.changed()
	WriteJSON(w, map[string]string{"path": dest})
	return nil
}

func (s *server) restoreLocked(id string) (string, error) {
	base := trashDir + "/" + id
	data, err := s.root.ReadFile(base + "/meta.json")
	if err != nil {
		return "", err
	}
	var m trashMeta
	if err := json.Unmarshal(data, &m); err != nil {
		return "", err
	}
	orig, err := s.safePath(m.Path)
	if err != nil || orig == "." {
		return "", errBadPath
	}
	dir := path.Dir(orig)
	if err := s.root.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	name, err := s.uniqueName(dir, path.Base(orig))
	if err != nil {
		return "", err
	}
	if err := s.rename(base+"/item", join(dir, name)); err != nil {
		return "", err
	}
	_ = s.root.RemoveAll(base)
	return join(dir, name), nil
}

// handlePurge deletes for good: one item, or everything when no ID is given.
func (s *server) handlePurge(w http.ResponseWriter, r *http.Request) error {
	var req struct{ ID string }
	if err := ReadJSON(r, &req); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if req.ID != "" {
		if !validID(req.ID) {
			return errBadPath
		}
		if err := s.root.RemoveAll(trashDir + "/" + req.ID); err != nil {
			return err
		}
	} else {
		items, err := s.trashItems()
		if err != nil {
			return err
		}
		for _, it := range items {
			if err := s.root.RemoveAll(trashDir + "/" + it.ID); err != nil {
				return err
			}
		}
	}
	s.changed()
	WriteJSON(w, map[string]bool{"ok": true})
	return nil
}

func (s *server) purgeOld() {
	items, err := s.trashItems()
	if err != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, it := range items {
		days := trashDays
		if it.Keep > 0 {
			days = it.Keep
		}
		if it.Deleted < time.Now().AddDate(0, 0, -days).Unix() {
			if err := s.root.RemoveAll(trashDir + "/" + it.ID); err != nil {
				log.Printf("[cleanup] trash cleanup: %v", err)
			}
		}
	}
}

// rename moves within the drive. A person's Shared folder is a separate mount inside their space, and a rename can't
// cross one, so there it copies everything and removes the original only once the copy is complete.
func (s *server) rename(from, to string) error {
	err := s.root.Rename(from, to)
	if !errors.Is(err, syscall.EXDEV) {
		return err
	}
	if err := s.copyAll(from, to); err != nil {
		_ = s.root.RemoveAll(to)
		return err
	}
	return s.root.RemoveAll(from)
}

// copyAll copies a file or folder exactly, hidden files included.
func (s *server) copyAll(from, to string) error {
	info, err := s.root.Lstat(from)
	if err != nil {
		return err
	}
	switch {
	case info.IsDir():
		if err := s.root.Mkdir(to, info.Mode().Perm()); err != nil {
			return err
		}
		f, err := OpenRead(s.root, from)
		if err != nil {
			return err
		}
		items, err := f.ReadDir(-1)
		f.Close()
		if err != nil {
			return err
		}
		for _, it := range items {
			if err := s.copyAll(from+"/"+it.Name(), to+"/"+it.Name()); err != nil {
				return err
			}
		}
		return nil
	case info.Mode().IsRegular():
		in, err := OpenRead(s.root, from)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := OpenFile(s.root, to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, info.Mode().Perm())
		if err != nil {
			return err
		}
		_, err = io.Copy(out, in)
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		if err == nil {
			_ = s.root.Chtimes(to, info.ModTime(), info.ModTime())
		}
		return err
	}
	return nil // links and devices aren't carried over
}

const (
	maxBatch  = 20000
	zipExpiry = 10 * time.Minute
)

type zipJob struct {
	paths   []string
	expires time.Time
}

const maxBatchBody = 8 << 20 // a batch of names, at most

func readBatch(r *http.Request, v any) error { return ReadJSONUpTo(r, v, maxBatchBody) }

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
		p, err := s.safePath(raw)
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
	WriteJSON(w, map[string]int{"restored": restored, "failed": failed})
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
	dest, err := s.safePath(req.Dest)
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
		p, err := s.safePath(raw)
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
		p, err := s.safePath(raw)
		if err != nil || p == "." {
			return errBadPath
		}
		clean = append(clean, p)
	}
	id := RandomID()
	now := time.Now()
	s.zipMu.Lock()
	for k, job := range s.zips {
		if now.After(job.expires) {
			delete(s.zips, k)
		}
	}
	s.zips[id] = zipJob{clean, now.Add(zipExpiry)}
	s.zipMu.Unlock()
	WriteJSON(w, map[string]string{"id": id})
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
	h.Set("Content-Security-Policy", FileCSP)
	h.Set("Cache-Control", "no-store")
	zw := zip.NewWriter(w)
	fsys := s.root.FS()
	used := map[string]bool{}
	addFile := func(p, entry string, info fs.FileInfo) error {
		if used[entry] {
			return nil
		}
		used[entry] = true
		f, err := OpenRead(s.root, p)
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
			if !VisibleName(d.Name()) {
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

/* Copy */

func (s *server) treeSize(p string) int64 {
	var total int64
	_ = fs.WalkDir(s.root.FS(), p, func(cur string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if cur != p && !VisibleName(d.Name()) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.Type().IsRegular() {
			if fi, err := d.Info(); err == nil {
				total += fi.Size()
			}
		}
		return nil
	})
	return total
}

func (s *server) copyFile(src, dst string, info fs.FileInfo) error {
	in, err := OpenRead(s.root, src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := OpenFile(s.root, dst, os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		_ = s.root.Chtimes(dst, info.ModTime(), info.ModTime())
	}
	return err
}

// copyInto copies the contents of a folder. The destination folder already exists.
func (s *server) copyInto(src, dst string) error {
	f, err := OpenRead(s.root, src)
	if err != nil {
		return err
	}
	items, err := f.ReadDir(-1)
	f.Close()
	if err != nil {
		return err
	}
	for _, it := range items {
		if !VisibleName(it.Name()) {
			continue
		}
		info, err := it.Info()
		if err != nil {
			continue
		}
		from, to := src+"/"+it.Name(), dst+"/"+it.Name()
		switch {
		case info.IsDir():
			if err := s.root.Mkdir(to, 0o755); err != nil {
				return err
			}
			if err := s.copyInto(from, to); err != nil {
				return err
			}
		case info.Mode().IsRegular():
			if err := s.root.WriteFile(to, nil, 0o644); err != nil {
				return err
			}
			if err := s.copyFile(from, to, info); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *server) handleCopy(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Paths []string
		Dest  string
	}
	if err := readBatch(r, &req); err != nil {
		return err
	}
	dest, err := s.safePath(req.Dest)
	if err != nil {
		return err
	}
	if err := s.requireDir(dest); err != nil {
		return err
	}
	var clean []string
	var need int64
	for _, raw := range req.Paths {
		p, err := s.safePath(raw)
		if err != nil || p == "." || dest == p || strings.HasPrefix(dest, p+"/") {
			continue
		}
		clean = append(clean, p)
		need += s.treeSize(p)
	}
	_, free, err := diskSpace(s.cfg.root)
	if err != nil {
		return err
	}
	if uint64(need)+freeMargin > free {
		return httpError{Code: http.StatusInsufficientStorage, Msg: "There isn't enough free space to copy that."}
	}
	copied, failed := 0, len(req.Paths)-len(clean)
	for _, p := range clean {
		info, err := s.root.Lstat(p)
		if err != nil || (!info.IsDir() && !info.Mode().IsRegular()) {
			failed++
			continue
		}
		// The name is claimed under the lock, then the slow copying happens without holding up everything else.
		s.mu.Lock()
		name, err := s.uniqueName(dest, path.Base(p))
		to := join(dest, name)
		if err == nil {
			if info.IsDir() {
				err = s.root.Mkdir(to, 0o755)
			} else {
				err = s.root.WriteFile(to, nil, 0o644)
			}
		}
		s.mu.Unlock()
		if err == nil {
			if info.IsDir() {
				err = s.copyInto(p, to)
			} else {
				err = s.copyFile(p, to, info)
			}
		}
		if err != nil {
			failed++
			continue
		}
		copied++
	}
	s.changed()
	WriteJSON(w, map[string]int{"copied": copied, "failed": failed})
	return nil
}

/* Records that follow a file when it moves */

// Several records name things on the drive by their path: stars, where a film was left, and (the owner's) shares and
// share links. Every file operation that changes where something is says so here, with where each thing really went,
// so all of them stay in step:
//   - this V-alt's own records follow at once (moved);
//   - shares and links live with the owner, so a person's V-alt reports its moves in its answer ("moves"), and the
//     owner's follows them from there (followAnswer).

// A move: what was at From is now at To; To is "" when it's gone (trashed, or put in Private).
type move struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// moved keeps this V-alt's records in step with moves it made. Holds s.mu.
func (s *server) moved(ms []move) {
	if len(ms) == 0 {
		return
	}
	for _, m := range ms {
		if m.To == "" {
			s.stars.drop(m.From)
		} else {
			s.stars.rename(m.From, m.To)
		}
	}
	s.moveProgress(ms)
	if followMoves(s.queued(), ms) {
		s.changeQueue(func(m map[string]asked) { followMoves(m, ms) })
	}
	s.desk().moved(ms)
	if skip := s.macSkipped(); followMoves(skip, ms) {
		_ = WriteJSONFile(filepath.Join(s.cfg.state, macSkipFile), skip, 0o644)
	}
	if records := s.loadMux(); followMoves(records, ms) {
		s.saveMux(records)
	}
	subs := map[string]json.RawMessage{}
	if ReadJSONFile(filepath.Join(s.cfg.state, subsResultsFile), &subs) && followMoves(subs, ms) {
		_ = WriteJSONFile(filepath.Join(s.cfg.state, subsResultsFile), subs, 0o644)
	}
	if !s.cfg.member {
		s.logLibraryMoves(ms)
	}
	if !s.cfg.member {
		s.followShares(ms)
	}
}

// The library is shared: each person with it sees the owner's films and series at the same paths, but keeps their
// own stars and places in them, in their own V-alt. So the owner's V-alt writes each move in the library (a film
// repackaged to .mp4, renamed, trashed) to a log in its state folder, and each person's V-alt catches up from it,
// its records following as the owner's did. A phone sending a place for a film under its old name is followed too.
const (
	libraryMovesFile = "library-moves.json" // in the owner's state folder: the library's moves, oldest first
	movesSeenFile    = "moves-seen"         // in a person's: the last move of the log it has followed
	movesKept        = 2000
)

type loggedMove struct {
	Seq  int64  `json:"seq"`
	At   int64  `json:"at"`
	From string `json:"from"`
	To   string `json:"to"` // "" for gone
}

func libraryMovesDoc(state string) Doc[[]loggedMove] {
	return Doc[[]loggedMove]{Path: filepath.Join(state, libraryMovesFile), Perm: 0o644}
}

// logLibraryMoves adds the owner's moves in the library to the log (the rest are nobody else's business).
func (s *server) logLibraryMoves(ms []move) {
	var lib []move
	for _, m := range ms {
		if Kind(m.From) != "" {
			lib = append(lib, m)
		}
	}
	if len(lib) == 0 {
		return
	}
	_ = libraryMovesDoc(s.cfg.state).Update(func(l *[]loggedMove) error {
		seq := int64(0)
		if n := len(*l); n > 0 {
			seq = (*l)[n-1].Seq
		}
		for _, m := range lib {
			seq++
			*l = append(*l, loggedMove{Seq: seq, At: time.Now().Unix(), From: m.From, To: m.To})
		}
		if len(*l) > movesKept {
			*l = (*l)[len(*l)-movesKept:]
		}
		return nil
	})
}

// catchUpMoves has a person's V-alt follow the library's moves it hasn't yet: their stars and places go with the
// films. The first time, it only notes where the log is (what came before is long settled).
func (s *server) catchUpMoves() {
	if !s.cfg.member {
		return
	}
	log_, _ := libraryMovesDoc(s.ownerState()).Load()
	seenFile := filepath.Join(s.cfg.state, movesSeenFile)
	b, err := os.ReadFile(seenFile)
	seen, _ := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	last := int64(0)
	if n := len(log_); n > 0 {
		last = log_[n-1].Seq
	}
	if err == nil && last > seen {
		var ms []move
		for _, m := range log_ {
			if m.Seq > seen {
				ms = append(ms, move{From: m.From, To: m.To})
			}
		}
		s.mu.Lock()
		s.moved(ms)
		s.mu.Unlock()
		log.Printf("[moves] followed %d of the library's moves", len(ms))
	}
	if err != nil || last != seen {
		_ = os.WriteFile(seenFile, []byte(strconv.FormatInt(last, 10)), 0o600)
	}
}

// movedTo is where a library path is now, by the log (itself if it didn't move, "" if it's gone).
func (s *server) movedTo(p string) string {
	log_, _ := libraryMovesDoc(s.ownerState()).Load()
	for _, m := range log_ {
		if Under(p, m.From) {
			if m.To == "" {
				return ""
			}
			p = m.To + strings.TrimPrefix(p, m.From)
		}
	}
	return p
}

// followMoves renames a record's keys (paths) as the moves say, dropping those whose file is gone; it says whether
// anything changed.
func followMoves[V any](m map[string]V, ms []move) bool {
	changed := false
	for _, mv := range ms {
		var hit []string
		for p := range m {
			if Under(p, mv.From) {
				hit = append(hit, p)
			}
		}
		for _, p := range hit {
			v := m[p]
			delete(m, p)
			if mv.To != "" {
				m[mv.To+strings.TrimPrefix(p, mv.From)] = v
			}
			changed = true
		}
	}
	return changed
}

// moveProgress keeps where films were left when they move. Something gone keeps its place, for if it's restored.
func (s *server) moveProgress(ms []move) {
	mediaMu.Lock()
	defer mediaMu.Unlock()
	pf := filepath.Join(s.cfg.state, progressFile)
	var list []progress
	if b, err := os.ReadFile(pf); err != nil || json.Unmarshal(b, &list) != nil {
		return
	}
	changed := false
	for _, m := range ms {
		for i := range list {
			if m.To != "" && Under(list[i].Path, m.From) {
				list[i].Path = m.To + strings.TrimPrefix(list[i].Path, m.From)
				changed = true
			}
		}
	}
	if changed {
		_ = WriteJSONFile(pf, list, 0o600)
	}
}

// followShares points the owner's shares and links at things' new places, and ends those of things gone; the
// Downloads add-on forgets downloads that are gone. Holds s.mu.
func (s *server) followShares(ms []move) {
	var gone []string
	for _, m := range ms {
		if m.To == "" {
			gone = append(gone, m.From)
		}
	}
	if len(gone) > 0 && addonsOf(s.cfg.state).Downloads {
		go func() {
			if err := Tell(downloadsAddr, s.cfg.state, "/internal/forget", gone); err != nil {
				log.Printf("[followShares] telling the Downloads add-on %d paths are gone: %v", len(gone), err)
			}
		}()
	}
	doc := loadUsers(s.cfg.state)
	sharesChanged := false
	for _, m := range ms {
		if m.To == "" {
			gone := func(p string) bool { return Under(p, m.From) }
			if kept := slices.DeleteFunc(doc.Shares, func(sh share) bool { return gone(sh.Source()) }); len(kept) != len(doc.Shares) {
				doc.Shares, sharesChanged = kept, true
			}
			continue
		}
		for i := range doc.Shares {
			if src := doc.Shares[i].Source(); Under(src, m.From) {
				doc.Shares[i].Path = m.To + strings.TrimPrefix(src, m.From)
				sharesChanged = true
			}
		}
	}
	if sharesChanged {
		_ = saveUsers(s.cfg.state, doc)
	}
	touched := func(l shareLink) bool {
		return slices.ContainsFunc(ms, func(m move) bool { return Under(l.Path, m.From) })
	}
	if slices.ContainsFunc(Load(s.cfg.state), touched) {
		_ = changeLinks(s.cfg.state, func(list []shareLink) ([]shareLink, error) {
			for _, m := range ms {
				if m.To == "" {
					list = slices.DeleteFunc(list, func(l shareLink) bool { return Under(l.Path, m.From) })
					continue
				}
				for i := range list {
					if Under(list[i].Path, m.From) {
						list[i].Path = m.To + strings.TrimPrefix(list[i].Path, m.From)
						list[i].Name = path.Base(list[i].Path)
					}
				}
			}
			return list, nil
		})
	}
}

// movesAnswer writes a file operation's answer with the moves it made, for the owner's V-alt to follow.
func movesAnswer(w http.ResponseWriter, answer map[string]any, ms []move) {
	if ms == nil {
		ms = []move{}
	}
	answer["moves"] = ms
	WriteJSON(w, answer)
}

// answerWriter keeps a copy of a (small) answer as it's sent, to read the moves in it.
type answerWriter struct {
	http.ResponseWriter
	code int
	body []byte
}

func (w *answerWriter) WriteHeader(code int) {
	w.code = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *answerWriter) Write(b []byte) (int, error) {
	if len(w.body) < 1<<20 {
		w.body = append(w.body, b...)
	}
	return w.ResponseWriter.Write(b)
}

func (w *answerWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// followAnswer runs a person's file operation on their own V-alt (run), with drive turning their paths into the
// drive's, and has the owner's shares and links follow the moves it answers with.
func (s *server) followAnswer(w http.ResponseWriter, r *http.Request, drive func(string) string, run func(http.ResponseWriter, *http.Request)) {
	aw := &answerWriter{ResponseWriter: w, code: http.StatusOK}
	run(aw, r)
	if aw.code != http.StatusOK {
		return
	}
	var answer struct{ Moves []move }
	if json.Unmarshal(aw.body, &answer) != nil || len(answer.Moves) == 0 {
		return
	}
	ms := make([]move, 0, len(answer.Moves))
	for _, m := range answer.Moves {
		from, err := s.safePath(m.From)
		if err != nil || from == "." {
			continue
		}
		to := ""
		if m.To != "" {
			if t, err := s.safePath(m.To); err == nil && t != "." {
				to = drive(t)
			} else {
				continue
			}
		}
		ms = append(ms, move{drive(from), to})
	}
	s.mu.Lock()
	s.followShares(ms)
	s.mu.Unlock()
}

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
	if err := ReadJSON(r, &req); err != nil {
		return err
	}
	dir, err := s.safePath(req.Path)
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
	parts := strings.Split(rel, "/")
	if len(parts) > maxRelDepth {
		return httpError{Code: http.StatusBadRequest, Msg: "That folder is nested too deeply."}
	}
	for _, part := range parts {
		if err := validName(part); err != nil {
			return err
		}
	}
	if req.Size < 0 || len(req.Key) > 1024 {
		return httpError{Code: http.StatusBadRequest, Msg: "That request wasn't understood."}
	}
	// A member's upload must fit their space.
	if s.cfg.member && s.cfg.quota > 0 {
		if used := s.usageOf(".", time.Minute, notTheirs); used+req.Size > s.cfg.quota {
			log.Printf("[upload] %s: %s doesn't fit, %s of %s used", rel, HumanBytes(req.Size), HumanBytes(used), HumanBytes(s.cfg.quota))
			return httpError{Code: http.StatusInsufficientStorage, Msg: fmt.Sprintf("Your space is full: %s of %s used. Delete something, or ask for more.", HumanBytes(used), HumanBytes(s.cfg.quota))}
		}
	}
	// The same file to the same place picks up where it stopped.
	if f, err := OpenRead(s.root, uploadsDir); err == nil {
		names, _ := f.Readdirnames(-1)
		f.Close()
		for _, id := range names {
			m, got, err := s.uploadState(id)
			if err == nil && req.Key != "" && m.Key == req.Key && m.Dir == dir && m.Rel == rel && m.Size == req.Size && got <= m.Size {
				WriteJSON(w, map[string]any{"id": id, "received": got})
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
	id := RandomID()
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
	WriteJSON(w, map[string]any{"id": id, "received": 0})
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
		WriteJSONStatus(w, http.StatusConflict, map[string]any{"error": "Out of step.", "received": got})
		return nil
	}
	if r.ContentLength < 0 || r.ContentLength > maxChunk || got+r.ContentLength > m.Size {
		return httpError{Code: http.StatusBadRequest, Msg: "That piece doesn't fit the file."}
	}
	f, err := OpenFile(s.root, uploadsDir+"/"+id+"/data", os.O_WRONLY|os.O_APPEND, 0o644)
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
		WriteJSONStatus(w, http.StatusConflict, map[string]any{"error": "The piece was cut short.", "received": now})
		return nil
	}
	WriteJSON(w, map[string]int64{"received": now})
	return nil
}

func (s *server) handleUploadFinish(w http.ResponseWriter, r *http.Request) error {
	var req struct{ ID string }
	if err := ReadJSON(r, &req); err != nil {
		return err
	}
	m, got, err := s.uploadState(req.ID)
	if err != nil {
		return err
	}
	if got != m.Size {
		WriteJSONStatus(w, http.StatusConflict, map[string]any{"error": "The file isn't complete yet.", "received": got})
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
		if f, err := OpenRead(s.root, uploadsDir+"/"+req.ID+"/data"); err == nil {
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
	WriteJSON(w, map[string]string{"name": name, "path": join(dir, name)})
	return nil
}

func (s *server) handleUploadCancel(w http.ResponseWriter, r *http.Request) error {
	var req struct{ ID string }
	if err := ReadJSON(r, &req); err != nil {
		return err
	}
	if !validID(req.ID) {
		return errBadPath
	}
	_ = s.root.RemoveAll(uploadsDir + "/" + req.ID)
	WriteJSON(w, map[string]bool{"ok": true})
	return nil
}

func (s *server) purgeUploads() {
	f, err := OpenRead(s.root, uploadsDir)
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

/* Stars */

const starsFile = internalDir + "/stars.json"

type starStore struct {
	mu   sync.Mutex
	root *os.Root
	set  map[string]bool
}

func (st *starStore) saveLocked() {
	list := make([]string, 0, len(st.set))
	for p := range st.set {
		list = append(list, p)
	}
	sort.Strings(list)
	data, _ := json.Marshal(list)
	tmp := tmpDir + "/" + RandomID()
	if err := st.root.WriteFile(tmp, data, 0o644); err == nil {
		_ = st.root.Rename(tmp, starsFile)
	}
}

func (st *starStore) has(p string) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.set[p]
}

func (st *starStore) all() []string {
	st.mu.Lock()
	defer st.mu.Unlock()
	out := make([]string, 0, len(st.set))
	for p := range st.set {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

func (st *starStore) setMany(paths []string, on bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	for _, p := range paths {
		if on {
			st.set[p] = true
		} else {
			delete(st.set, p)
		}
	}
	st.saveLocked()
}

// rename keeps stars on things that move, including everything inside a moved folder.
func (st *starStore) rename(from, to string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	changed := false
	for p := range st.set {
		if p == from || strings.HasPrefix(p, from+"/") {
			delete(st.set, p)
			st.set[to+strings.TrimPrefix(p, from)] = true
			changed = true
		}
	}
	if changed {
		st.saveLocked()
	}
}

func (st *starStore) drop(p string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	changed := false
	for k := range st.set {
		if k == p || strings.HasPrefix(k, p+"/") {
			delete(st.set, k)
			changed = true
		}
	}
	if changed {
		st.saveLocked()
	}
}

func (s *server) markStars(list []entry) {
	for i := range list {
		list[i].Star = s.stars.has(list[i].Path)
	}
}

func (s *server) handleStar(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Paths []string
		On    bool
	}
	if err := readBatch(r, &req); err != nil {
		return err
	}
	var ok []string
	for _, raw := range req.Paths {
		p, err := s.safePath(raw)
		if err != nil || p == "." {
			continue
		}
		if req.On {
			if _, err := s.root.Lstat(p); err != nil {
				continue
			}
		}
		ok = append(ok, p)
	}
	s.stars.setMany(ok, req.On)
	s.changed()
	WriteJSON(w, map[string]int{"changed": len(ok)})
	return nil
}

func (s *server) handleStars(w http.ResponseWriter, r *http.Request) error {
	out := []entry{}
	for _, p := range s.stars.all() {
		info, err := s.root.Lstat(p)
		if err != nil {
			s.stars.drop(p)
			continue
		}
		if e, ok := s.entryFor(path.Dir(p), info); ok {
			if e.Dir {
				e.Covers, e.Count = s.coverFor(e)
				if len(e.Covers) > 0 {
					e.Cover = e.Covers[0]
				}
			}
			e.Star = true
			out = append(out, e)
		}
	}
	return writeTagged(w, r, map[string]any{"entries": out})
}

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
		again := "a few seconds"
		if wait >= time.Minute {
			again = wait.Round(time.Minute).String()
		}
		return httpError{Code: http.StatusTooManyRequests, Msg: "Too many wrong PINs. Try again in " + again + "."}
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
	WriteJSON(w, out)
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
	// The PIN is kept only as a salted hash, written whole or not at all.
	salt := make([]byte, 16)
	_, _ = rand.Read(salt)
	data, _ := json.Marshal(privatePin{hex.EncodeToString(salt), hex.EncodeToString(hashPin(req.Pin, salt, privateIter)), privateIter})
	tmp := filepath.Join(s.cfg.state, privatePinFile+".tmp")
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(s.cfg.state, privatePinFile)); err != nil {
		return err
	}
	log.Printf("[private] PIN set")
	s.priv.mu.Lock()
	s.priv.keys = nil // every open copy locks
	s.priv.mu.Unlock()
	WriteJSON(w, map[string]string{"key": s.newPrivateKey()})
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
	WriteJSON(w, map[string]string{"key": s.newPrivateKey()})
	return nil
}

func (s *server) handlePrivateLock(w http.ResponseWriter, r *http.Request) error {
	if k := r.Header.Get("X-Private"); k != "" {
		s.priv.mu.Lock()
		delete(s.priv.keys, k)
		s.priv.mu.Unlock()
	}
	WriteJSON(w, map[string]bool{"ok": true})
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
		p, err := s.safePath(raw)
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
		if dest, err = s.safePath(req.Dest); err != nil {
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
	WriteJSON(w, map[string]int{"done": done, "failed": failed})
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
	return serveFile(w, r, s.root, p, ForPrivate)
}

// This part (thumbs) makes and keeps previews of photos and videos, and reads what photos say about themselves (when
// and how they were taken), for the Gallery and Files.
const (
	SizeSmall = 420  // grid tiles
	SizeLarge = 1500 // the full-screen viewer
	maxPixels = 120_000_000
)

type Thumbnailer struct {
	root       *os.Root
	sem        chan struct{} // one at a time: this board has little CPU to spare
	Foreground atomic.Int64
	mu         sync.Mutex
	active     map[string]chan struct{}
	failed     map[string]bool // previews that couldn't be made, by file version: not tried again until the file changes
	hasTools   bool
	hasFFmpeg  bool
	hasPDF     bool // pdftoppm (poppler), for a PDF's first page
}

func NewThumbs(root *os.Root) *Thumbnailer {
	_, err1 := exec.LookPath("djpeg")
	_, err2 := exec.LookPath("cjpeg")
	_, err3 := exec.LookPath("jpegtran")
	t := &Thumbnailer{root: root, sem: make(chan struct{}, 1), active: map[string]chan struct{}{}, failed: map[string]bool{},
		hasTools: err1 == nil && err2 == nil && err3 == nil}
	if _, err := exec.LookPath("ffmpeg"); err == nil {
		t.hasFFmpeg = true
	}
	if _, err := exec.LookPath("pdftoppm"); err == nil {
		t.hasPDF = true
	}
	return t
}

// can says whether a preview can be made: photos always, video when ffmpeg is installed, a PDF's first page when
// pdftoppm is.
func (t *Thumbnailer) Can(name string) bool {
	return Thumbable(name) || (t.hasFFmpeg && IsVideo(name)) || (t.hasPDF && isPDF(name))
}

// viaFFmpeg takes one frame a couple of seconds into a clip, or minutes into a film, past the black opening and
// studio logos; failing that, the first frame. The file is passed as an
// open handle rather than a path, so ffmpeg reads exactly the file that was checked.
func (t *Thumbnailer) viaFFmpeg(ctx context.Context, src *os.File, out io.Writer, size int) error {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	vf := fmt.Sprintf("scale='if(gt(iw,ih),-2,%d)':'if(gt(iw,ih),%d,-2)'", size, size)
	times := []string{"2", "0"}
	if st, err := src.Stat(); err == nil && st.Size() > 400<<20 {
		times = []string{"600", "120", "2", "0"}
	}
	for _, at := range times {
		var buf bytes.Buffer
		// One core, keyframes only (the frame after a fast seek is one), and last in line for the processor and the
		// drive: a preview is never worth slowing down anything else on a Pi.
		cmd := Command(Idle, "ffmpeg", "-nostdin", "-v", "error", "-threads", "1", "-skip_frame", "nokey", "-ss", at, "-i", "/dev/fd/3",
			"-frames:v", "1", "-an", "-sn", "-dn", "-vf", vf, "-q:v", "5", "-f", "mjpeg", "pipe:1")
		c := exec.CommandContext(ctx, cmd[0], cmd[1:]...)
		c.ExtraFiles = []*os.File{src}
		c.Stdout = &buf
		if err := c.Run(); err == nil && buf.Len() > 0 {
			_, err = out.Write(buf.Bytes())
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return errors.New("no frame")
}

// frame is one small picture from a video at a given second, for the player's scene timeline. Made the first time
// it's asked for, one at a time like every preview, and kept with them.
func (t *Thumbnailer) Frame(ctx context.Context, p string, st fs.FileInfo, at int) (string, error) {
	sum := sha256.Sum256(fmt.Appendf(nil, "frame|%s|%d|%d|%d", p, st.Size(), st.ModTime().UnixNano(), at))
	key := hex.EncodeToString(sum[:])
	dir := ThumbDir + "/" + key[:2]
	cache := dir + "/" + key + ".jpg"
	if _, err := t.root.Stat(cache); err == nil {
		return cache, nil
	}
	if !t.hasFFmpeg {
		return "", ErrNoPreview
	}
	select {
	case t.sem <- struct{}{}:
		defer func() { <-t.sem }()
	case <-ctx.Done():
		return "", ctx.Err()
	}
	if _, err := t.root.Stat(cache); err == nil {
		return cache, nil
	}
	if err := t.root.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	src, err := OpenRead(t.root, p)
	if err != nil {
		return "", err
	}
	defer src.Close()
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	var buf bytes.Buffer
	// Someone is scrubbing and waiting: a fair share of the drive, not the idle one a film playing from it would starve.
	cmd := Command(ForSomeone, "ffmpeg", "-nostdin", "-v", "error", "-threads", "1", "-skip_frame", "nokey", "-ss", fmt.Sprint(at), "-i", "/dev/fd/3",
		"-frames:v", "1", "-an", "-sn", "-dn", "-vf", "scale=256:-2", "-q:v", "6", "-f", "mjpeg", "pipe:1")
	c := exec.CommandContext(ctx, cmd[0], cmd[1:]...)
	c.ExtraFiles = []*os.File{src}
	c.Stdout = &buf
	if err := c.Run(); err != nil || buf.Len() == 0 {
		return "", ErrNoPreview
	}
	tmp := TmpDir + "/" + RandomID()
	if err := t.root.WriteFile(tmp, buf.Bytes(), 0o644); err != nil {
		return "", err
	}
	return cache, t.root.Rename(tmp, cache)
}

func Thumbable(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".jpg", ".jpeg", ".png", ".gif":
		return true
	}
	return false
}

// get returns the cached thumbnail's path inside the root, making it if needed.
func (t *Thumbnailer) Get(ctx context.Context, p string, st fs.FileInfo, size int) (string, error) {
	sum := sha256.Sum256(fmt.Appendf(nil, "%s|%s|%d|%d|%d", ThumbsVersion(p), p, st.Size(), st.ModTime().UnixNano(), size))
	key := hex.EncodeToString(sum[:])
	dir := ThumbDir + "/" + key[:2]
	cache := dir + "/" + key + ".jpg"
	for {
		if _, err := t.root.Stat(cache); err == nil {
			return cache, nil
		}
		t.mu.Lock()
		if t.failed[key] {
			t.mu.Unlock()
			return "", ErrNoPreview
		}
		wait, busy := t.active[key]
		if !busy {
			done := make(chan struct{})
			t.active[key] = done
			t.mu.Unlock()
			err := t.generate(ctx, p, dir, cache, size)
			t.mu.Lock()
			delete(t.active, key)
			if errors.Is(err, ErrNoPreview) && ctx.Err() == nil {
				Cap(t.failed, 5000)
				t.failed[key] = true
			}
			t.mu.Unlock()
			close(done)
			if err != nil {
				return "", err
			}
			return cache, nil
		}
		t.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
}

func (t *Thumbnailer) generate(ctx context.Context, p, dir, cache string, size int) error {
	select {
	case t.sem <- struct{}{}:
		defer func() { <-t.sem }()
	case <-ctx.Done():
		return ctx.Err()
	}
	if err := t.root.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	src, err := OpenRead(t.root, p)
	if err != nil {
		return err
	}
	defer src.Close()
	tmp := TmpDir + "/" + RandomID()
	out, err := OpenFile(t.root, tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer t.root.Remove(tmp)

	if isPDF(p) {
		if !t.hasPDF {
			out.Close()
			return ErrNoPreview
		}
		// The first page as a JPEG, its longer side size pixels, with poppler's pdftoppm.
		pctx, cancel := context.WithTimeout(ctx, 60*time.Second)
		c := exec.CommandContext(pctx, "nice", "-n", "10", "ionice", "-c", "2", "-n", "7", "pdftoppm", "-f", "1", "-l", "1", "-singlefile", "-jpeg", "-jpegopt", "quality=82", "-scale-to", strconv.Itoa(size), filepath.Join(t.root.Name(), p))
		c.Stdout = out
		err = c.Run()
		cancel()
	} else if IsVideo(p) {
		if !t.hasFFmpeg {
			out.Close()
			return ErrNoPreview
		}
		err = t.viaFFmpeg(ctx, src, out, size)
	} else {
		var cfg image.Config
		var format string
		cfg, format, err = image.DecodeConfig(src)
		if err == nil && cfg.Width*cfg.Height > maxPixels {
			err = ErrNoPreview
		}
		if err != nil {
			out.Close()
			return ErrNoPreview
		}
		if _, err = src.Seek(0, io.SeekStart); err == nil {
			if format == "jpeg" && t.hasTools {
				err = t.viaTools(ctx, src, out, cfg, size)
			} else {
				err = viaStdlib(src, out, size)
			}
		}
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrNoPreview
	}
	return t.root.Rename(tmp, cache)
}

func isPDF(name string) bool { return strings.EqualFold(path.Ext(name), ".pdf") }

// viaTools uses libjpeg-turbo, which decodes at 1/8 scale directly and takes a fraction of the time and memory.
func (t *Thumbnailer) viaTools(ctx context.Context, src *os.File, out io.Writer, cfg image.Config, size int) error {
	head := make([]byte, 128<<10)
	n, _ := io.ReadFull(src, head)
	rotate := orientationArgs(ExifOrientation(head[:n]))
	if _, err := src.Seek(0, io.SeekStart); err != nil {
		return err
	}
	short := min(cfg.Width, cfg.Height)
	scale := 1
	for scale < 8 && short/(scale*2) >= size {
		scale *= 2
	}
	stages := [][]string{
		Command(Idle, "djpeg", "-scale", fmt.Sprintf("1/%d", scale), "-dct", "fast"),
		Command(Idle, "cjpeg", "-quality", "78"),
	}
	if rotate != nil {
		stages = append(stages, Command(Idle, append([]string{"jpegtran", "-copy", "none"}, rotate...)...))
	}
	var cmds []*exec.Cmd
	var prev io.Reader = src
	for _, a := range stages {
		c := exec.CommandContext(ctx, a[0], a[1:]...)
		c.Stdin = prev
		if len(cmds) < len(stages)-1 {
			pipe, err := c.StdoutPipe()
			if err != nil {
				return err
			}
			prev = pipe
		} else {
			c.Stdout = out
		}
		cmds = append(cmds, c)
	}
	for _, c := range cmds {
		if err := c.Start(); err != nil {
			for _, started := range cmds {
				if started.Process != nil {
					_ = started.Process.Kill()
					_ = started.Wait()
				}
			}
			return err
		}
	}
	var first error
	for i := len(cmds) - 1; i >= 0; i-- {
		if err := cmds[i].Wait(); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// viaStdlib handles PNG and GIF. Their pixel count was checked before this is called.
func viaStdlib(src io.Reader, out io.Writer, size int) error {
	img, _, err := image.Decode(src)
	if err != nil {
		return err
	}
	b := img.Bounds()
	short := min(b.Dx(), b.Dy())
	step := max(short/size, 1)
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx()/step, b.Dy()/step))
	for y := range dst.Rect.Dy() {
		for x := range dst.Rect.Dx() {
			dst.Set(x, y, img.At(b.Min.X+x*step, b.Min.Y+y*step))
		}
	}
	return jpeg.Encode(out, dst, &jpeg.Options{Quality: 80})
}

func orientationArgs(o int) []string {
	switch o {
	case 2:
		return []string{"-flip", "horizontal"}
	case 3:
		return []string{"-rotate", "180"}
	case 4:
		return []string{"-flip", "vertical"}
	case 5:
		return []string{"-transpose"}
	case 6:
		return []string{"-rotate", "90"}
	case 7:
		return []string{"-transverse"}
	case 8:
		return []string{"-rotate", "270"}
	}
	return nil
}

// ExifOrientation reads the rotation tag from a JPEG's first bytes. Anything malformed counts as "not rotated".
func ExifOrientation(b []byte) int {
	if len(b) < 4 || b[0] != 0xFF || b[1] != 0xD8 {
		return 1
	}
	for i := 2; i+4 <= len(b) && b[i] == 0xFF; {
		marker, length := b[i+1], int(binary.BigEndian.Uint16(b[i+2:]))
		if marker == 0xDA || length < 2 {
			return 1
		}
		end := i + 2 + length
		if end > len(b) {
			end = len(b)
		}
		if marker == 0xE1 && i+10 <= end && bytes.Equal(b[i+4:i+10], []byte("Exif\x00\x00")) {
			return tiffOrientation(b[i+10 : end])
		}
		i += 2 + length
	}
	return 1
}

func tiffOrientation(t []byte) int {
	if len(t) < 8 {
		return 1
	}
	var order binary.ByteOrder
	switch string(t[:2]) {
	case "II":
		order = binary.LittleEndian
	case "MM":
		order = binary.BigEndian
	default:
		return 1
	}
	off := int(order.Uint32(t[4:]))
	if off < 0 || off+2 > len(t) {
		return 1
	}
	count := int(order.Uint16(t[off:]))
	for i := range count {
		e := off + 2 + i*12
		if e+12 > len(t) {
			return 1
		}
		if order.Uint16(t[e:]) == 0x0112 {
			if v := int(order.Uint16(t[e+8:])); v >= 1 && v <= 8 {
				return v
			}
			return 1
		}
	}
	return 1
}

// ThumbsVersion changes when the way previews are made changes, so old ones are redone. Only video
// previews changed (films used to show their black first seconds), so photos keep their cache.
func ThumbsVersion(p string) string {
	if IsVideo(p) {
		return "v2"
	}
	// v2: pictures made before they were turned upright by their camera's orientation are drawn again.
	return "v2p"
}

// ErrNoPreview: this file has no preview, and won't have one.
var ErrNoPreview = errors.New("No preview.")

// Failures is how many previews couldn't be made and won't be tried again until their file changes.
func (t *Thumbnailer) Failures() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.failed)
}

// What's known about a file beyond its name: when a photo was taken, its size and camera, and a content hash for
// finding duplicates. It's worked out once per file version and kept on the drive.

const metaFile = InternalDir + "/meta.json"

type fileMeta struct {
	Size  int64   `json:"s"`
	MTime int64   `json:"m"`
	Taken int64   `json:"t,omitempty"`
	W     int     `json:"w,omitempty"`
	H     int     `json:"h,omitempty"`
	Make  string  `json:"mk,omitempty"`
	Model string  `json:"md,omitempty"`
	Lat   float64 `json:"la,omitempty"`
	Lon   float64 `json:"lo,omitempty"`
	GPS   bool    `json:"g,omitempty"`
	Hash  string  `json:"x,omitempty"`
}

type MetaStore struct {
	mu    sync.Mutex
	root  *os.Root
	m     map[string]*fileMeta
	dirty bool
}

func (ms *MetaStore) cached(p string, size, mtime int64) (fileMeta, bool) {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	if c, ok := ms.m[p]; ok && c.Size == size && c.MTime == mtime {
		return *c, true
	}
	return fileMeta{}, false
}

func (ms *MetaStore) Get(p string, size, mtime int64) fileMeta {
	if m, ok := ms.cached(p, size, mtime); ok {
		return m
	}
	m := readMeta(ms.root, p)
	m.Size, m.MTime = size, mtime
	ms.mu.Lock()
	ms.m[p] = &m
	ms.dirty = true
	ms.mu.Unlock()
	return m
}

// hash reads the whole file the first time, so it's only asked for files that might be duplicates.
func (ms *MetaStore) Hash(p string, size, mtime int64) (string, error) {
	m := ms.Get(p, size, mtime)
	if m.Hash != "" {
		return m.Hash, nil
	}
	f, err := OpenRead(ms.root, p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	sum := hex.EncodeToString(h.Sum(nil))
	ms.mu.Lock()
	if c, ok := ms.m[p]; ok && c.Size == size && c.MTime == mtime {
		c.Hash = sum
		ms.dirty = true
	}
	ms.mu.Unlock()
	return sum, nil
}

func (ms *MetaStore) Save() {
	ms.mu.Lock()
	if !ms.dirty {
		ms.mu.Unlock()
		return
	}
	data, err := json.Marshal(ms.m)
	ms.dirty = false
	ms.mu.Unlock()
	if err != nil {
		return
	}
	tmp := TmpDir + "/" + RandomID()
	if err := ms.root.WriteFile(tmp, data, 0o644); err == nil {
		_ = ms.root.Rename(tmp, metaFile)
	}
}

// forget drops entries for files that are gone, so the store doesn't grow forever.
func (ms *MetaStore) KeepOnly(live map[string]bool) {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	for p := range ms.m {
		if !live[p] {
			delete(ms.m, p)
			ms.dirty = true
		}
	}
}

func readMeta(root *os.Root, p string) fileMeta {
	var m fileMeta
	name := path.Base(p)
	if KindOf(name) == "image" {
		if f, err := OpenRead(root, p); err == nil {
			head := make([]byte, 192<<10)
			n, _ := io.ReadFull(f, head)
			if t := FindExifTIFF(head[:n]); t != nil {
				x := ParseExif(t)
				m.Taken, m.W, m.H, m.Make, m.Model = x.taken, x.w, x.h, x.make, x.model
				if x.gps {
					m.Lat, m.Lon, m.GPS = x.lat, x.lon, true
				}
			}
			if m.W == 0 || m.H == 0 {
				if _, err := f.Seek(0, io.SeekStart); err == nil {
					if cfg, _, err := image.DecodeConfig(f); err == nil {
						m.W, m.H = cfg.Width, cfg.Height
					}
				}
			}
			f.Close()
		}
	}
	if m.Taken == 0 {
		m.Taken = DateFromName(name)
	}
	return m
}

var (
	nameDate  = regexp.MustCompile(`(?:^|[^0-9])(20[0-9]{2}|19[89][0-9])[-_.]?(0[1-9]|1[0-2])[-_.]?(0[1-9]|[12][0-9]|3[01])(?:[-_ T.]?([01][0-9]|2[0-3])[-_.]?([0-5][0-9])[-_.]?([0-5][0-9]))?(?:[^0-9]|$)`)
	nameDate2 = regexp.MustCompile(`(?i)(?:^|[^0-9])([0-3]?[0-9])[ _-](jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)[a-z]*[ _-]((?:19|20)[0-9]{2})`)
	months    = map[string]time.Month{"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6, "jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12}
)

// DateFromName reads dates that phones and apps put in file names, such as IMG_20170604_061945 or "4 Dec 2016".
func DateFromName(name string) int64 {
	num := func(s string) int { v, _ := strconv.Atoi(s); return v }
	valid := func(t time.Time, y, mo, d int) bool { return t.Year() == y && int(t.Month()) == mo && t.Day() == d }
	if m := nameDate.FindStringSubmatch(name); m != nil {
		y, mo, d := num(m[1]), num(m[2]), num(m[3])
		t := time.Date(y, time.Month(mo), d, num(m[4]), num(m[5]), num(m[6]), 0, time.UTC)
		if valid(t, y, mo, d) && t.Before(time.Now().Add(48*time.Hour)) {
			return t.Unix()
		}
	}
	if m := nameDate2.FindStringSubmatch(name); m != nil {
		y, mo, d := num(m[3]), int(months[strings.ToLower(m[2])]), num(m[1])
		t := time.Date(y, time.Month(mo), d, 12, 0, 0, 0, time.UTC)
		if valid(t, y, mo, d) && t.Before(time.Now().Add(48*time.Hour)) {
			return t.Unix()
		}
	}
	return 0
}

// FindExifTIFF returns the TIFF block inside a JPEG's EXIF segment, or nil.
func FindExifTIFF(b []byte) []byte {
	if len(b) < 4 || b[0] != 0xFF || b[1] != 0xD8 {
		return nil
	}
	for i := 2; i+4 <= len(b) && b[i] == 0xFF; {
		marker, length := b[i+1], int(binary.BigEndian.Uint16(b[i+2:]))
		if marker == 0xDA || length < 2 {
			return nil
		}
		end := min(i+2+length, len(b))
		if marker == 0xE1 && i+10 <= end && string(b[i+4:i+10]) == "Exif\x00\x00" {
			return b[i+10 : end]
		}
		i += 2 + length
	}
	return nil
}

type exifInfo struct {
	taken       int64
	w, h        int
	make, model string
	lat, lon    float64
	gps         bool
}

type tiffReader struct {
	b []byte
	o binary.ByteOrder
}

var tiffTypeSize = map[uint16]int{1: 1, 2: 1, 3: 2, 4: 4, 5: 8, 7: 1, 9: 4, 10: 8}

func (r tiffReader) each(off int, fn func(tag, typ uint16, n uint32, vo int)) {
	if off < 8 || off+2 > len(r.b) {
		return
	}
	count := int(r.o.Uint16(r.b[off:]))
	if count > 512 {
		return
	}
	for i := range count {
		e := off + 2 + i*12
		if e+12 > len(r.b) {
			return
		}
		fn(r.o.Uint16(r.b[e:]), r.o.Uint16(r.b[e+2:]), r.o.Uint32(r.b[e+4:]), e+8)
	}
}

func (r tiffReader) data(typ uint16, n uint32, vo int) []byte {
	size := tiffTypeSize[typ]
	if size == 0 || n == 0 || n > 4096 {
		return nil
	}
	total := size * int(n)
	off := vo
	if total > 4 {
		off = int(r.o.Uint32(r.b[vo:]))
	}
	if off < 0 || off+total > len(r.b) {
		return nil
	}
	return r.b[off : off+total]
}

func (r tiffReader) ascii(typ uint16, n uint32, vo int) string {
	if typ != 2 {
		return ""
	}
	s := strings.TrimRight(string(r.data(typ, n, vo)), "\x00 ")
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	if len(s) > 64 {
		s = s[:64]
	}
	return strings.TrimSpace(s)
}

func (r tiffReader) number(typ uint16, vo int) int {
	d := r.data(typ, 1, vo)
	switch {
	case typ == 3 && len(d) == 2:
		return int(r.o.Uint16(d))
	case typ == 4 && len(d) == 4:
		return int(r.o.Uint32(d))
	}
	return 0
}

func (r tiffReader) rationals(typ uint16, n uint32, vo int) []float64 {
	if typ != 5 {
		return nil
	}
	d := r.data(typ, n, vo)
	var out []float64
	for i := 0; i+8 <= len(d); i += 8 {
		num, den := r.o.Uint32(d[i:]), r.o.Uint32(d[i+4:])
		if den == 0 {
			return nil
		}
		out = append(out, float64(num)/float64(den))
	}
	return out
}

// ParseExif never trusts an offset or count: a damaged or hostile photo just yields fewer details.
func ParseExif(t []byte) exifInfo {
	var x exifInfo
	if len(t) < 8 {
		return x
	}
	r := tiffReader{b: t}
	switch string(t[:2]) {
	case "II":
		r.o = binary.LittleEndian
	case "MM":
		r.o = binary.BigEndian
	default:
		return x
	}
	var exifOff, gpsOff int
	var stamp string
	r.each(int(r.o.Uint32(t[4:])), func(tag, typ uint16, n uint32, vo int) {
		switch tag {
		case 0x010F:
			x.make = r.ascii(typ, n, vo)
		case 0x0110:
			x.model = r.ascii(typ, n, vo)
		case 0x0132:
			stamp = r.ascii(typ, n, vo)
		case 0x8769:
			exifOff = r.number(typ, vo)
		case 0x8825:
			gpsOff = r.number(typ, vo)
		}
	})
	r.each(exifOff, func(tag, typ uint16, n uint32, vo int) {
		switch tag {
		case 0x9003:
			if s := r.ascii(typ, n, vo); s != "" {
				stamp = s
			}
		case 0xA002:
			x.w = r.number(typ, vo)
		case 0xA003:
			x.h = r.number(typ, vo)
		}
	})
	if tm, err := time.Parse("2006:01:02 15:04:05", stamp); err == nil && tm.Year() > 1980 && tm.Before(time.Now().Add(48*time.Hour)) {
		x.taken = tm.Unix()
	}
	var latRef, lonRef string
	var lat, lon []float64
	r.each(gpsOff, func(tag, typ uint16, n uint32, vo int) {
		switch tag {
		case 1:
			latRef = r.ascii(typ, n, vo)
		case 2:
			lat = r.rationals(typ, n, vo)
		case 3:
			lonRef = r.ascii(typ, n, vo)
		case 4:
			lon = r.rationals(typ, n, vo)
		}
	})
	if len(lat) == 3 && len(lon) == 3 {
		la, lo := lat[0]+lat[1]/60+lat[2]/3600, lon[0]+lon[1]/60+lon[2]/3600
		if latRef == "S" {
			la = -la
		}
		if lonRef == "W" {
			lo = -lo
		}
		if (la != 0 || lo != 0) && la >= -90 && la <= 90 && lo >= -180 && lo <= 180 {
			x.lat, x.lon, x.gps = la, lo, true
		}
	}
	return x
}

// Trickplay: a film's frames every few seconds, small, tiled into a few sheets made once
// and kept. A player fetches them as it starts and shows the frame under the finger at once while scrubbing, from
// memory, rather than asking the NAS for each.

const (
	TrickEvery = 10  // seconds between frames
	TrickCols  = 10  // frames across a sheet
	TrickRows  = 10  // and down
	TrickW     = 240 // a frame's size on its sheet
	TrickH     = 135
)

// TrickMeta describes a film's sheets: frame n (from 0, at n×Interval seconds) is on sheet n/(Cols×Rows), at column
// n%Cols and row (n/Cols)%Rows.
type TrickMeta struct {
	Interval int `json:"interval"`
	Cols     int `json:"cols"`
	Rows     int `json:"rows"`
	W        int `json:"w"`
	H        int `json:"h"`
	Count    int `json:"count"`
	Sheets   int `json:"sheets"`
}

// trickDir is where a film's sheets are kept, by the film's name, size and date: a changed file gets new ones.
func trickDir(p string, st fs.FileInfo) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "trick|%d|%s|%d|%d", TrickW, p, st.Size(), st.ModTime().UnixNano()))
	key := hex.EncodeToString(sum[:])
	return ThumbDir + "/tp/" + key[:2] + "/" + key
}

// Trick says whether a film's sheets are made, and how they're laid out.
func (t *Thumbnailer) Trick(p string, st fs.FileInfo) (TrickMeta, bool) {
	var m TrickMeta
	b, err := t.root.ReadFile(trickDir(p, st) + "/meta.json")
	if err != nil || json.Unmarshal(b, &m) != nil || m.Sheets == 0 {
		return m, false
	}
	return m, true
}

// CanTrick says whether sheets can be made here at all.
func (t *Thumbnailer) CanTrick() bool { return t.hasFFmpeg }

// MakeTrick makes a film's sheets. Only key frames are decoded (a Pi can't decode every frame of a film in any useful
// time), read no faster than a few times playing speed so a film being watched from the same drive never stalls.
// gentle: overnight, at the lowest priority, the yield function watching the job and stopping it when the NAS is
// wanted (it returns true then); otherwise (someone has just started watching), a fair share.
func (t *Thumbnailer) MakeTrick(ctx context.Context, p string, st fs.FileInfo, gentle bool, watch func(pid int, stop func()) bool) (bool, error) {
	if !t.hasFFmpeg {
		return false, ErrNoPreview
	}
	if _, ok := t.Trick(p, st); ok {
		return false, nil
	}
	dir := trickDir(p, st)
	tmp := TmpDir + "/tp-" + RandomID()
	if err := t.root.MkdirAll(tmp, 0o755); err != nil {
		return false, err
	}
	defer t.root.RemoveAll(tmp)
	src := filepath.Join(t.root.Name(), p)
	probed, _ := Read(ctx, Command(Idle, "ffprobe"), src)
	dur := probed.Seconds()
	if dur <= 0 {
		return false, ErrNoPreview
	}
	rate := "10"
	if gentle {
		rate = "6"
	}
	vf := fmt.Sprintf("fps=1/%d,scale=%d:%d:force_original_aspect_ratio=decrease,pad=%d:%d:(ow-iw)/2:(oh-ih)/2:black,tile=%dx%d",
		TrickEvery, TrickW, TrickH, TrickW, TrickH, TrickCols, TrickRows)
	args := []string{"ffmpeg", "-nostdin", "-v", "error", "-threads", "1", "-skip_frame", "nokey", "-readrate", rate, "-i", src,
		"-an", "-sn", "-dn", "-vf", vf, "-q:v", "5", "-f", "image2", filepath.Join(t.root.Name(), tmp, "s%d.jpg")}
	cmd := Command(Background, args...)
	if gentle {
		cmd = Command(Idle, args...)
	}
	job, stop := context.WithCancel(ctx)
	defer stop()
	c := exec.CommandContext(job, cmd[0], cmd[1:]...)
	if err := c.Start(); err != nil {
		return false, err
	}
	yielded := make(chan bool, 1)
	if watch != nil {
		go func() { yielded <- watch(c.Process.Pid, stop) }()
	} else {
		yielded <- false
	}
	err := c.Wait()
	stop()
	if <-yielded {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("trickplay: %w", err)
	}
	entries, _ := fs.ReadDir(t.root.FS(), tmp)
	sheets := 0
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "s") && strings.HasSuffix(e.Name(), ".jpg") {
			sheets++
		}
	}
	if sheets == 0 {
		return false, ErrNoPreview
	}
	per := TrickCols * TrickRows
	count := min(int(math.Ceil(dur/TrickEvery)), sheets*per)
	m := TrickMeta{Interval: TrickEvery, Cols: TrickCols, Rows: TrickRows, W: TrickW, H: TrickH, Count: count, Sheets: sheets}
	b, _ := json.Marshal(m)
	if err := t.root.WriteFile(tmp+"/meta.json", b, 0o644); err != nil {
		return false, err
	}
	if err := t.root.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return false, err
	}
	_ = t.root.RemoveAll(dir)
	return false, t.root.Rename(tmp, dir)
}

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
		WriteJSON(w, map[string]any{"ready": true, "meta": m})
		return nil
	}
	if !s.thumbs.CanTrick() {
		WriteJSON(w, map[string]any{"ready": false})
		return nil
	}
	trickMu.Lock()
	// A film whose scrubbing pictures couldn't be made isn't tried again for each player that asks: each try reads the
	// whole film on the Pi, which starves everyone watching (two TVs on one film stuttered and jumped).
	if trickFailed[p] {
		trickMu.Unlock()
		WriteJSON(w, map[string]any{"ready": false})
		return nil
	}
	start := !trickBusy[p]
	trickBusy[p] = true
	trickMu.Unlock()
	if start {
		go func() {
			defer func() { trickMu.Lock(); delete(trickBusy, p); trickMu.Unlock() }()
			ctx, cancel := context.WithTimeout(s.life, 2*time.Hour)
			defer cancel()
			if _, err := s.thumbs.MakeTrick(ctx, p, st, false, nil); err != nil {
				log.Printf("[trickplay] trickplay %s: %v (not tried again)", p, err)
				if ctx.Err() == nil {
					trickMu.Lock()
					Cap(trickFailed, 1000)
					trickFailed[p] = true
					trickMu.Unlock()
				}
			}
		}()
	}
	WriteJSON(w, map[string]any{"ready": false, "working": true})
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
	f, err := OpenRead(s.root, fmt.Sprintf("%s/s%d.jpg", trickDir(p, st), n))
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
		if it.Dir || Kind(it.Path) == "" || !IsVideo(it.Name) {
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
			log.Printf("[trickplay] trickplay %s: %v", it.Path, err)
			trickMu.Lock()
			Cap(trickFailed, 1000)
			trickFailed[it.Path] = true // not tried again until V-alt restarts (or a thousand others have failed)
			trickMu.Unlock()
			continue
		}
		return !yielded
	}
	return false
}
