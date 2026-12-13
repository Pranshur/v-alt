package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path"
	"sort"
	"strings"
	"sync"

	"vault/helpers"
)

/* Stars */

const starsFile = internalDir + "/stars.json"

type starStore struct {
	mu   sync.Mutex
	root *os.Root
	set  map[string]bool
}

func loadStars(root *os.Root) *starStore {
	st := &starStore{root: root, set: map[string]bool{}}
	var list []string
	if b, err := root.ReadFile(starsFile); err == nil && json.Unmarshal(b, &list) == nil {
		for _, p := range list {
			st.set[p] = true
		}
	}
	return st
}

func (st *starStore) saveLocked() {
	list := make([]string, 0, len(st.set))
	for p := range st.set {
		list = append(list, p)
	}
	sort.Strings(list)
	data, _ := json.Marshal(list)
	tmp := tmpDir + "/" + helpers.RandomID()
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
		p, err := safePath(raw)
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
	helpers.WriteJSON(w, map[string]int{"changed": len(ok)})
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
