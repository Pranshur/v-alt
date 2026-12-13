package main

import (
	"io/fs"
	"net/http"
	"path"
	"sort"

	"vault/helpers"
)

/* Storage insights */

func kindGroup(k string) string {
	switch k {
	case "image":
		return "photos"
	case "video":
		return "videos"
	case "audio":
		return "audio"
	case "pdf", "text":
		return "documents"
	}
	return "other"
}

func (s *server) internalSize(dir string) int64 {
	var total int64
	_ = fs.WalkDir(s.root.FS(), dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if fi, err := d.Info(); err == nil {
				total += fi.Size()
			}
		}
		return nil
	})
	return total
}

func (s *server) handleInsights(w http.ResponseWriter, r *http.Request) error {
	lib := s.library()
	type group struct {
		Kind  string `json:"kind"`
		Bytes int64  `json:"bytes"`
		Count int    `json:"count"`
	}
	groups := map[string]*group{}
	for _, k := range []string{"photos", "videos", "audio", "documents", "other"} {
		groups[k] = &group{Kind: k}
	}
	folders := map[string]int64{}
	var files []entry
	for _, it := range lib {
		if it.Dir {
			continue
		}
		g := groups[kindGroup(it.Kind)]
		g.Bytes += it.Size
		g.Count++
		files = append(files, it.entry)
		for d := path.Dir(it.Path); d != "."; d = path.Dir(d) {
			folders[d] += it.Size
		}
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Size > files[j].Size })
	if len(files) > 15 {
		files = files[:15]
	}
	s.markStars(files)
	type folder struct {
		Path  string `json:"path"`
		Bytes int64  `json:"bytes"`
	}
	var top []folder
	for p, b := range folders {
		top = append(top, folder{p, b})
	}
	sort.Slice(top, func(i, j int) bool { return top[i].Bytes > top[j].Bytes })
	if len(top) > 10 {
		top = top[:10]
	}
	var kinds []*group
	for _, k := range []string{"photos", "videos", "audio", "documents", "other"} {
		kinds = append(kinds, groups[k])
	}
	total, free, _ := diskSpace(s.cfg.root)
	helpers.WriteJSON(w, map[string]any{
		"total": total, "free": free, "kinds": kinds, "largest": files, "folders": top,
		"trash": s.internalSize(trashDir), "cache": s.internalSize(thumbDir),
	})
	return nil
}

// handleDuplicates compares content, not names: files are grouped by size first, so only possible matches are read.
func (s *server) handleDuplicates(w http.ResponseWriter, r *http.Request) error {
	bySize := map[int64][]entry{}
	for _, it := range s.library() {
		if !it.Dir && it.Size >= 4096 {
			bySize[it.Size] = append(bySize[it.Size], it.entry)
		}
	}
	type dupGroup struct {
		Size  int64   `json:"size"`
		Files []entry `json:"files"`
	}
	var out []dupGroup
	var wasted int64
	for size, list := range bySize {
		if len(list) < 2 {
			continue
		}
		byHash := map[string][]entry{}
		for _, e := range list {
			if err := r.Context().Err(); err != nil {
				return err
			}
			h, err := s.meta.Hash(e.Path, e.Size, e.MTime)
			if err != nil {
				continue
			}
			byHash[h] = append(byHash[h], e)
		}
		for _, same := range byHash {
			if len(same) > 1 {
				sort.Slice(same, func(i, j int) bool { return same[i].Path < same[j].Path })
				s.markStars(same)
				out = append(out, dupGroup{size, same})
				wasted += size * int64(len(same)-1)
			}
		}
	}
	s.meta.Save()
	sort.Slice(out, func(i, j int) bool {
		return out[i].Size*int64(len(out[i].Files)-1) > out[j].Size*int64(len(out[j].Files)-1)
	})
	helpers.WriteJSON(w, map[string]any{"groups": out, "wasted": wasted})
	return nil
}
