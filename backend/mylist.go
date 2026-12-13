package main

import (
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"vault/helpers"
)

// My List: films and series someone means to watch, whether they're on the NAS yet or not. Nothing is
// downloaded for them; it's a list, each person's own, shown at the top of Discover.

const myListFile = "mylist.json"

type myListItem struct {
	ID     string `json:"id"`   // the film database's, "movie:603" or "tv:1399"
	Kind   string `json:"kind"` // movie or tv
	Title  string `json:"title"`
	Year   string `json:"year,omitempty"`
	Poster string `json:"poster,omitempty"`
	Added  int64  `json:"added"`
}

var myListMu sync.Mutex

func (s *server) loadMyList() map[string][]myListItem {
	m := map[string][]myListItem{}
	s.readJSONFile(myListFile, &m)
	return m
}

// whose says whose list a request is about: a person a folder is shared with, or the owner.
func whose(r *http.Request) string {
	if me, ok := sharer(r); ok {
		return me.ID
	}
	return ownerID
}

func (s *server) handleMyList(w http.ResponseWriter, r *http.Request) error {
	myListMu.Lock()
	items := s.loadMyList()[whose(r)]
	myListMu.Unlock()
	if items == nil {
		items = []myListItem{}
	}
	helpers.WriteJSON(w, map[string]any{"items": items})
	return nil
}

// handleMyListSet adds a title to the list (on) or takes it off.
func (s *server) handleMyListSet(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		myListItem
		On bool
	}
	if err := helpers.ReadJSON(r, &req); err != nil {
		return err
	}
	it := req.myListItem
	kind, num, ok := strings.Cut(it.ID, ":")
	if !ok || (kind != "movie" && kind != "tv") || num == "" || len(it.ID) > 40 || strings.TrimSpace(it.Title) == "" || len(it.Title) > 200 || len(it.Year) > 4 {
		return httpError{Code: http.StatusBadRequest, Msg: "That title doesn't look right."}
	}
	it.Kind = kind
	// Posters only from the film database, so the list can't be made to load anything else.
	if !strings.HasPrefix(it.Poster, "https://image.tmdb.org/") || len(it.Poster) > 300 {
		it.Poster = ""
	}
	myListMu.Lock()
	defer myListMu.Unlock()
	all := s.loadMyList()
	who := whose(r)
	list := slices.DeleteFunc(all[who], func(x myListItem) bool { return x.ID == it.ID })
	if req.On {
		it.Added = time.Now().Unix()
		list = append([]myListItem{it}, list...)
		if len(list) > 500 {
			list = list[:500]
		}
	}
	all[who] = list
	if err := helpers.WriteJSONFile(filepath.Join(s.cfg.state, myListFile), all, 0o644); err != nil {
		return err
	}
	helpers.WriteJSON(w, map[string]any{"items": list})
	return nil
}
