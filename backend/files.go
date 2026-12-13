package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"vault/helpers"
	"vault/media"
	"vault/thumbs"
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
	helpers.WriteJSON(w, map[string]uint64{"total": total, "free": free})
	return nil
}

func (s *server) entryFor(dir string, info fs.FileInfo) (entry, bool) {
	name := info.Name()
	if !helpers.VisibleName(name) || (!info.IsDir() && !info.Mode().IsRegular()) {
		return entry{}, false
	}
	p := name
	if dir != "." {
		p = dir + "/" + name
	}
	e := entry{Name: name, Path: p, Dir: info.IsDir(), Size: info.Size(), MTime: info.ModTime().Unix(), Kind: helpers.KindOf(name)}
	if info.IsDir() {
		e.Kind, e.Size = "dir", 0
	}
	return e, true
}

func (s *server) readDir(dir string) ([]entry, error) {
	f, err := helpers.OpenRead(s.root, dir)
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
		if e.Kind == "image" && thumbs.Thumbable(e.Name) {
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
	helpers.Cap(s.covers, 5000)
	s.covers[e.Path] = coverEntry{e.MTime, covers, count}
	s.coverMu.Unlock()
	return covers, count
}

func (s *server) stillThere(p string) bool {
	_, err := s.root.Lstat(p)
	return err == nil
}

func (s *server) handleList(w http.ResponseWriter, r *http.Request) error {
	asked, err := safePath(r.URL.Query().Get("path"))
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
	return writeTagged(w, r, map[string]any{"path": strings.TrimPrefix(asked, "."), "entries": items})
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
		if !helpers.VisibleName(d.Name()) && media.Dirs[p] == "" {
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
		if (it.Kind == "image" || it.Kind == "video") && media.Kind(it.Path) == "" {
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

// searchQuery splits a search into the kind of file it asks for, if any, and the rest of it, a part of a name.
func searchQuery(q string) (kind, name string) {
	var rest []string
	for _, w := range strings.Fields(q) {
		if k, ok := searchKinds[w]; ok && kind == "" {
			kind = k
			continue
		}
		rest = append(rest, w)
	}
	return kind, strings.Join(rest, " ")
}

func (s *server) handleSearch(w http.ResponseWriter, r *http.Request) error {
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	kind, name := searchQuery(q)
	out := []entry{}
	if q != "" {
		for _, it := range s.library() {
			// By name, as always; or, asked for a kind of file, those of that kind (and name, if one was given too).
			byKind := kind != "" && it.Kind == kind && strings.Contains(it.lower, name)
			if (strings.Contains(it.lower, q) || byKind) && media.Kind(it.Path) == "" {
				out = append(out, it.entry)
				if len(out) >= maxResults {
					break
				}
			}
		}
	}
	helpers.WriteJSON(w, map[string]any{"entries": out})
	return nil
}

func (s *server) handleFile(w http.ResponseWriter, r *http.Request) error {
	p, err := safePath(r.URL.Query().Get("path"))
	if err != nil {
		return err
	}
	defer s.work.Streaming()()
	return serveFile(w, r, s.root, p, helpers.ForApp)
}

func (s *server) handleThumb(w http.ResponseWriter, r *http.Request) error {
	p, err := safePath(r.URL.Query().Get("path"))
	if err != nil {
		return err
	}
	if !s.thumbs.Can(p) {
		return httpError{Code: http.StatusNotFound, Msg: "No preview."}
	}
	size := thumbs.SizeSmall
	if r.URL.Query().Get("s") == "l" {
		size = thumbs.SizeLarge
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
	f, err := helpers.OpenRead(s.root, cache)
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
	p, err := safePath(r.URL.Query().Get("path"))
	if err != nil {
		return err
	}
	at, err := strconv.Atoi(r.URL.Query().Get("t"))
	if err != nil || at < 0 || !media.IsVideo(p) {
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
	f, err := helpers.OpenRead(s.root, cache)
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
	if err := helpers.ReadJSON(r, &req); err != nil {
		return err
	}
	dir, err := safePath(req.Path)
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
	helpers.WriteJSON(w, map[string]string{"name": req.Name})
	return nil
}

func (s *server) handleRename(w http.ResponseWriter, r *http.Request) error {
	var req struct{ Path, Name string }
	if err := helpers.ReadJSON(r, &req); err != nil {
		return err
	}
	p, err := safePath(req.Path)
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
	if err := helpers.ReadJSON(r, &req); err != nil {
		return err
	}
	p, err := safePath(req.Path)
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
	id := helpers.RandomID()
	base := trashDir + "/" + id
	if err := s.root.Mkdir(base, 0o755); err != nil {
		return "", err
	}
	meta := trashMeta{ID: id, Name: path.Base(p), Path: p, Dir: st.IsDir(), Size: st.Size(), Deleted: time.Now().Unix(), Kind: helpers.KindOf(p), Keep: days}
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
	f, err := helpers.OpenRead(s.root, trashDir)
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
	helpers.WriteJSON(w, map[string]any{"entries": items, "days": trashDays})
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
	if err := helpers.ReadJSON(r, &req); err != nil {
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
	helpers.WriteJSON(w, map[string]string{"path": dest})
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
	orig, err := safePath(m.Path)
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
	if err := helpers.ReadJSON(r, &req); err != nil {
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
	helpers.WriteJSON(w, map[string]bool{"ok": true})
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
				log.Printf("trash cleanup: %v", err)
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
		f, err := helpers.OpenRead(s.root, from)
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
		in, err := helpers.OpenRead(s.root, from)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := helpers.OpenFile(s.root, to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, info.Mode().Perm())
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
