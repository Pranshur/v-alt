package main

import (
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"strings"

	"vault/helpers"
)

/* Copy */

func (s *server) treeSize(p string) int64 {
	var total int64
	_ = fs.WalkDir(s.root.FS(), p, func(cur string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if cur != p && !helpers.VisibleName(d.Name()) {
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
	in, err := helpers.OpenRead(s.root, src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := helpers.OpenFile(s.root, dst, os.O_WRONLY|os.O_TRUNC, 0o644)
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
	f, err := helpers.OpenRead(s.root, src)
	if err != nil {
		return err
	}
	items, err := f.ReadDir(-1)
	f.Close()
	if err != nil {
		return err
	}
	for _, it := range items {
		if !helpers.VisibleName(it.Name()) {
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
	dest, err := safePath(req.Dest)
	if err != nil {
		return err
	}
	if err := s.requireDir(dest); err != nil {
		return err
	}
	var clean []string
	var need int64
	for _, raw := range req.Paths {
		p, err := safePath(raw)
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
	helpers.WriteJSON(w, map[string]int{"copied": copied, "failed": failed})
	return nil
}
