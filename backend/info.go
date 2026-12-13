package main

import (
	"io/fs"
	"net/http"
	"path"

	"vault/helpers"
)

/* Info */

func (s *server) handleInfo(w http.ResponseWriter, r *http.Request) error {
	p, err := safePath(r.URL.Query().Get("path"))
	if err != nil || p == "." {
		return errBadPath
	}
	info, err := s.root.Lstat(p)
	if err != nil {
		return err
	}
	e, ok := s.entryFor(path.Dir(p), info)
	if !ok {
		return errBadPath
	}
	e.Star = s.stars.has(p)
	out := map[string]any{"entry": e}
	if e.Dir {
		out["access"] = s.accessFor(p)
		files, dirs, size := 0, 0, int64(0)
		_ = fs.WalkDir(s.root.FS(), p, func(cur string, d fs.DirEntry, err error) error {
			if err != nil || r.Context().Err() != nil {
				return fs.SkipDir
			}
			if cur == p {
				return nil
			}
			if !helpers.VisibleName(d.Name()) {
				if d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				dirs++
			} else if d.Type().IsRegular() {
				files++
				if fi, err := d.Info(); err == nil {
					size += fi.Size()
				}
			}
			return nil
		})
		out["files"], out["folders"], out["bytes"] = files, dirs, size
	} else {
		m := s.meta.Get(p, e.Size, e.MTime)
		out["meta"] = map[string]any{"taken": m.Taken, "w": m.W, "h": m.H, "make": m.Make, "model": m.Model, "gps": m.GPS, "lat": m.Lat, "lon": m.Lon}
	}
	helpers.WriteJSON(w, out)
	return nil
}
