package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	_ "embed"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"io/fs"
	"log"
	"math"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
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
)

// The phone and the TV as one system: "Play on TV" leaves a request the TV picks up, and both report how far into a
// film or episode they got, so either can carry on where the other stopped.

const (
	castFile     = "cast.json"
	tvSeenFile   = "tv-seen"
	progressFile = "progress.json"
	castFor      = 2 * time.Minute // a request the TV hasn't taken by then is dropped, so a TV switched on later doesn't start a film by itself
	maxProgress  = 500
)

var mediaMu sync.Mutex

type castRequest struct {
	ID   string `json:"id"`
	Path string `json:"path"`
	At   int64  `json:"at"`
	// Where to start and which subtitles, as the sender had them; without them, where it was left and the English.
	Resume   *float64 `json:"resume,omitempty"`
	Subtitle *string  `json:"subtitle,omitempty"` // a subtitle file's path, or "" for none
}

type progress struct {
	Path     string  `json:"path"`
	Position float64 `json:"position"`
	Duration float64 `json:"duration"`
	At       int64   `json:"at"`
	Watched  bool    `json:"watched"`
	Device   string  `json:"device,omitempty"`   // "phone" or "tv"
	ResumeAt float64 `json:"resumeAt,omitempty"` // in answers only: see resumeAt
}

// Where it was left, as every player picks it up: a film or episode carries on from where it was left once it's
// a minute in, unless it was watched or there's under a minute to go; otherwise it starts from the beginning. Started
// this way, it's in Continue watching.
const resumeAfter = 60 // seconds

func (p progress) resumeAt() float64 {
	if p.Watched || p.Position < resumeAfter || (p.Duration > 0 && p.Position > p.Duration-resumeAfter) {
		return 0
	}
	return p.Position
}

// libraryFile checks that a path is a video in the film or series library.
func (s *server) libraryFile(p string) (string, error) {
	p, err := safePath(p)
	if err != nil {
		return "", err
	}
	if Kind(p) == "" || !IsVideo(p) {
		return "", httpError{Code: http.StatusBadRequest, Msg: "Only films and series from the library can be played this way."}
	}
	if st, err := s.root.Stat(p); err != nil || !st.Mode().IsRegular() {
		return "", httpError{Code: http.StatusNotFound, Msg: "That file isn't there any more."}
	}
	return p, nil
}

// videoFormat is what a video holds, so the app can tell whether this browser plays it with its sound, or VLC should:
// the container, the picture's codec, tag and profile, and the first sound track's codec (the one a browser plays).
type videoFormat struct {
	Container string `json:"container"`
	Video     string `json:"video"`
	Tag       string `json:"tag,omitempty"`
	Profile   string `json:"profile,omitempty"`
	Audio     string `json:"audio"`
	// The languages of the subtitle tracks already inside the file, as it gives them ("eng", "fre", or "und").
	Subs   []string `json:"subs,omitempty"`
	Height int      `json:"height,omitempty"` // the picture's height, for its quality when the name doesn't say
	V      int      `json:"v"`                // what was read: 2 includes the subtitle tracks, 3 the picture's size
}

// formatVersion is what a kept format must be to be used as it is; older ones are read again.
const formatVersion = 3

// hasInside says whether a video already carries subtitles in a language (by its code), by its format.
func hasInside(f videoFormat, code string) bool {
	return slices.ContainsFunc(f.Subs, func(l string) bool { return Is(l, code) })
}

// readFormat reads a video's format from the start of the file.
func readFormat(ctx context.Context, file string) videoFormat {
	f := videoFormat{V: formatVersion, Container: strings.TrimPrefix(strings.ToLower(path.Ext(file)), ".")}
	res, _ := probe(ctx, file)
	for _, x := range res.Streams {
		switch {
		case x.CodecType == "video" && f.Video == "" && x.CodecName != "mjpeg" && x.CodecName != "png":
			f.Video, f.Tag, f.Profile, f.Height = x.CodecName, x.CodecTag, x.Profile, x.Height
		case x.CodecType == "audio" && f.Audio == "":
			f.Audio = x.CodecName
		case x.CodecType == "subtitle":
			lang := strings.ToLower(x.Tags["language"])
			if lang == "" {
				lang = "und"
			}
			if !slices.Contains(f.Subs, lang) {
				f.Subs = append(f.Subs, lang)
			}
		}
	}
	return f
}

// formatsFile keeps what's been read of each video's format, so it's read once per file, not once per start.
const formatsFile = "formats.json"

// formatsSaveAfter is how long new formats wait to be written, so many read together are written once.
var formatsSaveAfter = 20 * time.Second

// loadFormats reads the kept formats the first time they're needed. formatsMu is held.
func (s *server) loadFormats() {
	if s.formats != nil {
		return
	}
	s.formats = map[string]videoFormat{}
	ReadJSONFile(filepath.Join(s.cfg.state, formatsFile), &s.formats)
}

// knownFormat is a video's format if it has been read already; nothing is read now.
func (s *server) knownFormat(p string, st fs.FileInfo) (videoFormat, bool) {
	key := fmt.Sprintf("%s|%d|%d", p, st.Size(), st.ModTime().UnixNano())
	s.formatsMu.Lock()
	defer s.formatsMu.Unlock()
	s.loadFormats()
	f, ok := s.formats[key]
	return f, ok && f.V >= formatVersion && f.Video != ""
}

var formatsReading atomic.Bool

// plays is what the video is made of, for package playable's rules.
func (f videoFormat) plays() Format {
	return Format{Container: f.Container, Video: f.Video, Tag: f.Tag, Profile: f.Profile, Audio: f.Audio, Height: f.Height}
}

// formatFor is a video's format, kept or read: only the start of the file, once per version of it.
func (s *server) formatFor(ctx context.Context, p string, st fs.FileInfo) videoFormat {
	key := fmt.Sprintf("%s|%d|%d", p, st.Size(), st.ModTime().UnixNano())
	s.formatsMu.Lock()
	s.loadFormats()
	f, ok := s.formats[key]
	s.formatsMu.Unlock()
	if ok && f.V >= formatVersion {
		return f
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	// One that can't be read comes back empty, and isn't kept: a drive still waking up is asked again next time.
	f = readFormat(ctx, filepath.Join(s.cfg.root, p))
	if f.Video != "" {
		s.formatsMu.Lock()
		Cap(s.formats, 5000)
		s.formats[key] = f
		// Written a little later, once for however many were read meanwhile (a whole library's, at first): not the
		// whole file again for each one. One read just before a restart is read again after it.
		if s.formatsSave == nil {
			s.formatsSave = time.AfterFunc(formatsSaveAfter, func() {
				s.formatsMu.Lock()
				defer s.formatsMu.Unlock()
				s.formatsSave = nil
				_ = WriteJSONFile(filepath.Join(s.cfg.state, formatsFile), s.formats, 0o600)
			})
		}
		s.formatsMu.Unlock()
	}
	return f
}

// handleFormat reads a video's format: only the start of the file, once per version of it.
func (s *server) handleFormat(w http.ResponseWriter, r *http.Request) error {
	p, err := s.libraryFile(r.URL.Query().Get("path"))
	if err != nil {
		return err
	}
	st, err := s.root.Stat(p)
	if err != nil {
		return err
	}
	f := s.formatFor(r.Context(), p, st)
	// Whether it plays everywhere is the NAS's to say, so the app never keeps its own copy of the rule.
	WriteJSON(w, struct {
		videoFormat
		Everywhere bool `json:"everywhere"`
	}{f, Everywhere(f.plays())})
	return nil
}

func (s *server) handleCast(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Path     string
		Resume   *float64
		Subtitle *string
	}
	if err := ReadJSON(r, &req); err != nil {
		return err
	}
	p, err := s.libraryFile(req.Path)
	if err != nil {
		return err
	}
	if req.Subtitle != nil && *req.Subtitle != "" {
		sp, err := safePath(*req.Subtitle)
		if err != nil || !subtitleExts[strings.ToLower(path.Ext(sp))] {
			return httpError{Code: http.StatusBadRequest, Msg: "That isn't a subtitle file."}
		}
		req.Subtitle = &sp
	}
	if req.Resume != nil && (*req.Resume < 0 || *req.Resume > 1e6) {
		req.Resume = nil
	}
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	c := castRequest{ID: hex.EncodeToString(b), Path: p, At: time.Now().Unix(), Resume: req.Resume, Subtitle: req.Subtitle}
	data, _ := json.Marshal(c)
	mediaMu.Lock()
	defer mediaMu.Unlock()
	if err := WriteFileAtomic(filepath.Join(s.cfg.state, castFile), data, 0o600); err != nil {
		return err
	}
	WriteJSON(w, map[string]string{"id": c.ID})
	return nil
}

// handleCastPending is what the TV asks every few seconds: anything to play? Its asking says it's on, at Home.
func (s *server) handleCastPending(w http.ResponseWriter, r *http.Request) error {
	now := time.Now().Unix()
	// Noted on the drive now and then too, so a TV is known after Vault restarts.
	if now-s.tvSeen.Swap(now) > 60 {
		_ = WriteFileAtomic(filepath.Join(s.cfg.state, tvSeenFile), []byte(strconv.FormatInt(now, 10)), 0o644)
	}
	mediaMu.Lock()
	defer mediaMu.Unlock()
	var c castRequest
	b, err := os.ReadFile(filepath.Join(s.cfg.state, castFile))
	if err != nil || json.Unmarshal(b, &c) != nil || time.Since(time.Unix(c.At, 0)) > castFor {
		WriteJSON(w, map[string]any{"cast": nil})
		return nil
	}
	pr := s.loadProgress()[c.Path]
	out := map[string]any{"id": c.ID, "path": c.Path, "at": c.At, "resume": pr.resumeAt()}
	if c.Resume != nil {
		out["resume"] = *c.Resume
	}
	if c.Subtitle != nil {
		out["subtitle"] = *c.Subtitle
	} else if subs := subtitlesFor(s.root, c.Path); len(subs) > 0 && subs[0].Lang == preferredLang() {
		out["subtitle"] = subs[0].Path
	}
	WriteJSON(w, map[string]any{"cast": out})
	return nil
}

// handleCastStatus tells the sender whether its film has been taken by the TV, and when the TV was last at Home
// (seconds ago; -1: never, since Vault started): it's offered only where there's a TV, and waits for it otherwise.
func (s *server) handleCastStatus(w http.ResponseWriter, r *http.Request) error {
	id := r.URL.Query().Get("id")
	mediaMu.Lock()
	var c castRequest
	b, err := os.ReadFile(filepath.Join(s.cfg.state, castFile))
	pending := err == nil && json.Unmarshal(b, &c) == nil && c.ID == id && time.Since(time.Unix(c.At, 0)) <= castFor
	mediaMu.Unlock()
	seen := int64(-1)
	t := s.tvSeen.Load()
	if t == 0 {
		if b, err := os.ReadFile(filepath.Join(s.cfg.state, tvSeenFile)); err == nil {
			t, _ = strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
		}
	}
	if t > 0 {
		seen = time.Now().Unix() - t
	}
	WriteJSON(w, map[string]any{"taken": id != "" && !pending && s.castTaken.Load() == id, "pending": pending, "tvSeen": seen})
	return nil
}

func (s *server) handleCastTaken(w http.ResponseWriter, r *http.Request) error {
	var req struct{ ID string }
	if err := ReadJSON(r, &req); err != nil {
		return err
	}
	mediaMu.Lock()
	defer mediaMu.Unlock()
	var c castRequest
	p := filepath.Join(s.cfg.state, castFile)
	if ReadJSONFile(p, &c) && c.ID == req.ID {
		_ = os.Remove(p)
		s.castTaken.Store(req.ID)
	}
	WriteJSON(w, map[string]bool{"ok": true})
	return nil
}

func (s *server) loadProgress() map[string]progress {
	m := map[string]progress{}
	if b, err := os.ReadFile(filepath.Join(s.cfg.state, progressFile)); err == nil {
		var list []progress
		if json.Unmarshal(b, &list) == nil {
			for _, p := range list {
				m[p.Path] = p
			}
		}
	}
	return m
}

func (s *server) handleProgressSave(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Path               string
		Position, Duration float64
		Device             string
	}
	if err := ReadJSON(r, &req); err != nil {
		return err
	}
	s.catchUpMoves()
	p, err := s.libraryFile(req.Path)
	if err != nil {
		// Sent for a film under a name it no longer has (a phone offline while it was converted): its new name.
		np := s.movedTo(req.Path)
		if np == "" || np == req.Path {
			return err
		}
		if p, err = s.libraryFile(np); err != nil {
			return err
		}
		log.Printf("[progress] a place for %s, which is now %s", req.Path, np)
	}
	if req.Position < 0 || req.Duration < 0 || req.Duration > 24*3600 || req.Position > req.Duration+5 {
		return httpError{Code: http.StatusBadRequest, Msg: "That position doesn't look right."}
	}
	if req.Device != "tv" && req.Device != "vlc" {
		req.Device = "phone"
	}
	// Within the last few minutes, or the last 5%, counts as watched: the credits don't need finishing.
	watched := req.Duration > 0 && (req.Duration-req.Position < 180 || req.Position/req.Duration > 0.95)
	mediaMu.Lock()
	defer mediaMu.Unlock()
	all := s.loadProgress()
	// Opened in VLC, which keeps its own place and tells nobody: noted as started, keeping any place known from before.
	if req.Device == "vlc" {
		if had, ok := all[p]; ok {
			req.Position, req.Duration = had.Position, had.Duration
		}
		watched = false
	}
	all[p] = progress{Path: p, Position: req.Position, Duration: req.Duration, At: time.Now().Unix(), Watched: watched, Device: req.Device}
	list := newestFirst(all)
	if len(list) > maxProgress {
		list = list[:maxProgress]
	}
	if err := WriteJSONFile(filepath.Join(s.cfg.state, progressFile), list, 0o600); err != nil {
		return err
	}
	WriteJSON(w, map[string]bool{"watched": watched})
	return nil
}

// newestFirst lists the places in films and episodes, the latest watched first.
func newestFirst(all map[string]progress) []progress {
	list := make([]progress, 0, len(all))
	for _, v := range all {
		list = append(list, v)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].At > list[j].At })
	return list
}

func (s *server) handleProgress(w http.ResponseWriter, r *http.Request) error {
	s.catchUpMoves()
	mediaMu.Lock()
	all := s.loadProgress()
	mediaMu.Unlock()
	list := newestFirst(all)
	for i := range list {
		list[i].ResumeAt = list[i].resumeAt()
	}
	WriteJSON(w, map[string]any{"items": list})
	return nil
}

// The film and series library: videos in two hidden folders at the top of the drive, with titles worked out from
// their file names so posters can be found for them. Media shows them; Files and the Gallery never do.

type libItem struct {
	Path    string `json:"path"`
	Title   string `json:"title"`
	Year    string `json:"year,omitempty"`
	Kind    string `json:"kind"`
	Season  int    `json:"season,omitempty"`
	Episode int    `json:"episode,omitempty"`
	Size    int64  `json:"size"`
	MTime   int64  `json:"mtime"`
	// The subtitles to show by default, in the preferred language, for VLC and the TV.
	Subtitle string `json:"subtitle,omitempty"`
	// Whether its subtitle files have been put inside the video itself: "inside", "adding" or "failed".
	SubsInside string `json:"subsInside,omitempty"`
	// Whether it plays on every device as it is (phones, iPads, browsers, Chromecast devices); left out until the NAS knows.
	Everywhere *bool `json:"everywhere,omitempty"`
	// OldCast: an older Chromecast (gen 1–3) can show its picture; HEVC isn't, however it's packaged.
	OldCast *bool `json:"oldCast,omitempty"`
	// Its quality from the picture itself ("4K", "1080p", "720p"), for files whose names don't say.
	Res string `json:"res,omitempty"`
}

// formatRank: lower plays more reliably on a TV.
func formatRank(name string) int {
	switch strings.ToLower(path.Ext(name)) {
	case ".mp4", ".m4v":
		return 0
	case ".mkv":
		return 1
	case ".mov", ".webm":
		return 2
	}
	return 3
}

// resOf names a picture's quality by its height (a widescreen 1080p film can be 800 lines tall).
func resOf(h int) string {
	switch {
	case h >= 1500:
		return "4K"
	case h >= 780:
		return "1080p"
	case h >= 520:
		return "720p"
	case h > 0:
		return "SD"
	}
	return ""
}

func (s *server) handleLibrary(w http.ResponseWriter, r *http.Request) error {
	out := []libItem{}
	picked := map[string]int{}
	for _, it := range s.library() {
		if it.Kind != "video" {
			continue
		}
		parts := strings.Split(it.Path, "/")
		kind := Kind(it.Path)
		if kind == "" || len(parts) < 2 {
			continue
		}
		// Torrents often carry a short sample clip beside the film.
		if IsSample(it.Name, it.Size) {
			continue
		}
		title, year, season, episode := ParseTitle(it.Name)
		item := libItem{Path: it.Path, Title: title, Year: year, Kind: kind, Season: season, Episode: episode, Size: it.Size, MTime: it.MTime}
		// .nas_tvshows/Briefcase/Season 1/x.mkv: the show's folder is its best name, without a season in it
		// ("Lantern Coast - Season 1"), so the film database finds the show.
		if kind == "tv" && len(parts) >= 3 {
			show, showYear, _, _ := ParseTitle(ReSeasonTail.ReplaceAllString(parts[1], ""))
			if show != "" {
				item.Title = show
				if showYear != "" {
					item.Year = showYear
				}
			}
		}
		if item.Title == "" {
			item.Title = Tidy(strings.TrimSuffix(it.Name, path.Ext(it.Name)))
		}
		// The same film in two formats (a torrent with an .avi and an .mp4): one card, the file the TV plays best.
		key := path.Dir(it.Path) + "|" + strings.ToLower(item.Title) + "|" + strconv.Itoa(item.Season) + "|" + strconv.Itoa(item.Episode)
		// A series' extras all carry the series' name and no episode: each is its own, told apart by its file name.
		if kind == "tv" && item.Season == 0 && item.Episode == 0 {
			key += "|" + strings.ToLower(strings.TrimSuffix(it.Name, path.Ext(it.Name)))
		}
		if at, seen := picked[key]; seen {
			if formatRank(it.Name) < formatRank(out[at].Path) {
				out[at] = item
			}
			continue
		}
		picked[key] = len(out)
		out = append(out, item)
	}
	// What each plays on, from the formats already read; the rest are read in the background, for next time.
	var unknown []string
	for i := range out {
		st, err := s.root.Stat(out[i].Path)
		if err != nil {
			continue
		}
		if f, ok := s.knownFormat(out[i].Path, st); ok {
			e := Everywhere(f.plays())
			out[i].Everywhere = &e
			c := needsOf(f.plays()) != needReencoding // as it is, or repackaged on the spot
			out[i].OldCast = &c
			out[i].Res = resOf(f.Height)
		} else {
			unknown = append(unknown, out[i].Path)
		}
	}
	// Films whose format isn't known yet are read in the background, one reader at a time.
	if len(unknown) > 0 && formatsReading.CompareAndSwap(false, true) {
		go func() {
			defer formatsReading.Store(false)
			start := time.Now()
			for _, p := range unknown {
				if st, err := s.root.Stat(p); err == nil {
					s.formatFor(s.life, p, st)
				}
			}
			log.Printf("[library] read the format of %d films in %v", len(unknown), time.Since(start).Round(time.Millisecond))
		}()
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind == "movie"
		}
		if out[i].Title != out[j].Title {
			return out[i].MTime > out[j].MTime
		}
		if out[i].Season != out[j].Season {
			return out[i].Season < out[j].Season
		}
		return out[i].Episode < out[j].Episode
	})
	// The subtitles each plays with by default (the best match in the preferred language, if any), and, on the
	// owner's Vault, which keeps that record, whether they're inside the video yet.
	var records map[string]muxRecord
	if !s.cfg.member {
		records = s.loadMux()
	}
	for i := range out {
		subs := subtitlesFor(s.root, out[i].Path)
		if len(subs) > 0 && subs[0].Lang == preferredLang() {
			out[i].Subtitle = subs[0].Path
		}
		if text := muxable(subs); records != nil && len(text) > 0 {
			rec, seen := records[out[i].Path]
			switch {
			case seen && rec.Error == "" && rec.Subs == s.subsKey(text):
				out[i].SubsInside = "inside"
			case seen && rec.Error != "" && rec.Tries >= muxMaxTries:
				out[i].SubsInside = "failed"
			default:
				out[i].SubsInside = "adding"
			}
		}
	}
	return writeTagged(w, r, map[string]any{"entries": out})
}

// moveToMediaFolders brings the older layout up to date: top-level Movies and TV Shows folders move into the hidden
// media folders, and watch progress, downloads and shares follow them. Something already in the hidden folder under
// the same name is left where it was. Run by the owner's Vault as it starts; once moved, there's nothing to do.
func (s *server) moveToMediaFolders() {
	old := map[string]string{"Movies": MoviesDir, "TV Shows": ShowsDir}
	moved := false
	for from, to := range old {
		if err := s.root.MkdirAll(to, 0o755); err != nil {
			log.Printf("[moveToMediaFolders] media folders: %v", err)
			continue
		}
		items, err := fs.ReadDir(s.root.FS(), from)
		if err != nil {
			continue
		}
		for _, it := range items {
			if _, err := s.root.Lstat(to + "/" + it.Name()); err == nil {
				log.Printf("[moveToMediaFolders] media folders: %s/%s is already in %s; left where it is", from, it.Name(), to)
				continue
			}
			if err := s.root.Rename(from+"/"+it.Name(), to+"/"+it.Name()); err != nil {
				log.Printf("[moveToMediaFolders] media folders: %v", err)
				continue
			}
			moved = true
		}
		_ = s.root.Remove(from) // only once it's empty
	}
	if moved {
		s.changed()
		// Where films were left goes with them.
		var ms []move
		for from, to := range old {
			ms = append(ms, move{from, to})
		}
		s.moveProgress(ms)
	}
	// Sharing Movies or TV Shows as a folder becomes media access.
	s.mu.Lock()
	doc := loadUsers(s.cfg.state)
	kept, media := doc.Shares[:0], map[string]bool{}
	for _, sh := range doc.Shares {
		if old[sh.Path] != "" {
			for _, id := range sh.Members {
				media[id] = true
			}
			continue
		}
		kept = append(kept, sh)
	}
	if len(media) > 0 {
		users := UsersFile(s.cfg.state).Path
		if b, err := os.ReadFile(users); err == nil {
			_ = os.WriteFile(users+".before-media", b, 0o600)
		}
		doc.Shares = kept
		for i := range doc.Members {
			doc.Members[i].Media = doc.Members[i].Media || media[doc.Members[i].ID]
		}
		if err := saveUsers(s.cfg.state, doc); err != nil {
			log.Printf("[moveToMediaFolders] media folders: %v", err)
		}
	}
	s.mu.Unlock()
}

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

func (s *server) handleMyList(w http.ResponseWriter, r *http.Request) error {
	myListMu.Lock()
	items := s.loadMyList()[who(r)]
	myListMu.Unlock()
	if items == nil {
		items = []myListItem{}
	}
	WriteJSON(w, map[string]any{"items": items})
	return nil
}

// handleMyListSet adds a title to the list (on) or takes it off.
func (s *server) handleMyListSet(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		myListItem
		On bool
	}
	if err := ReadJSON(r, &req); err != nil {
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
	who := who(r)
	list := slices.DeleteFunc(all[who], func(x myListItem) bool { return x.ID == it.ID })
	if req.On {
		it.Added = time.Now().Unix()
		list = append([]myListItem{it}, list...)
		if len(list) > 500 {
			list = list[:500]
		}
	}
	all[who] = list
	if err := WriteJSONFile(filepath.Join(s.cfg.state, myListFile), all, 0o644); err != nil {
		return err
	}
	WriteJSON(w, map[string]any{"items": list})
	return nil
}

// The languages wanted, first first: the owner's subtitle languages (NAS → Services → Subtitles), or Default.
// The first is the one played and turned on by itself: its sound track first when a film is repackaged, its
// subtitles on when a film starts (on the phone, the TV and the Mac helper's copies alike), and an unlabelled
// subtitle file is taken to be in it. Every V-alt (a person's too) reads the owner's choice.
var languages struct {
	mu   sync.Mutex
	file string    // the owner's languages.json
	read time.Time // when they were last read; read again a minute later, or at once after a change
	list []string
}

// languagesFile is the languages on their own, readable by everyone's V-alt: the subtitle settings beside them hold
// a password, so only the owner's may read those.
const languagesFile = "languages.json"

// useLanguagesOf sets the owner's state folder, where languagesFile is.
func useLanguagesOf(ownerState string) {
	languages.mu.Lock()
	defer languages.mu.Unlock()
	languages.file, languages.read = filepath.Join(ownerState, languagesFile), time.Time{}
}

// saveLanguages writes the owner's choice (nil for none: Default) where everyone's V-alt reads it.
func saveLanguages(state string, list []string) error {
	languages.mu.Lock()
	languages.read = time.Time{}
	languages.mu.Unlock()
	if list == nil {
		list = []string{}
	}
	return WriteJSONFile(filepath.Join(state, languagesFile), list, 0o644)
}

func preferredLangs() []string {
	languages.mu.Lock()
	defer languages.mu.Unlock()
	if time.Since(languages.read) > time.Minute {
		languages.list = nil
		if languages.file != "" {
			ReadJSONFile(languages.file, &languages.list)
		}
		languages.read = time.Now()
	}
	if len(languages.list) == 0 {
		return Default
	}
	return languages.list
}

func preferredLang() string { return preferredLangs()[0] }

// ownerState is the owner's state folder: this V-alt's own, or for a person's V-alt, the owner's above it.
func (s *server) ownerState() string {
	if s.cfg.member {
		return filepath.Dir(filepath.Dir(s.cfg.state))
	}
	return s.cfg.state
}

// This part (media) knows the film and series library: where it lives on the drive, what a release's file name says
// (its title, year, season and episode), which files are videos, and how a title may be written when searched for.
const (
	MoviesDir = ".nas_movies"
	ShowsDir  = ".nas_tvshows"
)

var Dirs = map[string]string{MoviesDir: "movie", ShowsDir: "tv"}

// Kind says whether a path is in the library: "movie", "tv", or "" for anything else.
func Kind(p string) string {
	top, _, _ := strings.Cut(p, "/")
	return Dirs[top]
}

func Dir(kind string) string {
	if kind == "tv" {
		return ShowsDir
	}
	return MoviesDir
}

var reSeries = regexp.MustCompile(`(?i)\bs\d{1,2}(?:[ -]?e\d{1,4})?\b|\bseasons?[ -]?\d|\bcomplete series\b|\b\d{1,2}x\d{2,3}\b`)

// Anime is numbered straight through: "Tide Seekers - 1158 (1080p)", "Tide Seekers EP1158".
// The number must end the name, or come before a bracket or a resolution, so "- 2.6GB" isn't an episode.
var reAnimeEp = regexp.MustCompile(`(?i)(?:\s-\s|\bep\s?|\be)(\d{1,4})(?:v\d)?(?:\s*$|\s*[\[(]|\s+\d{3,4}p\b)`)

// More ways an episode is numbered straight through: in words ("Episode 7", "Episodio 051"), a season and a number
// ("S01 - 05"), or, in a name with a group's tag in front, a bare number before a bracket ("[Raws] Show 546 (TV)").
var (
	reEpisodeWord   = regexp.MustCompile(`(?i)\b(?:episodes?|episodios?|cap[ií]tulos?|caps?|eps)\s+(\d{1,4})\b(?:\s*$|\s*[\[(]|\s+\d{3,4}p\b)`)
	reSeasonNumber  = regexp.MustCompile(`(?i)\bs(\d{1,2})\s+(?:-\s+)?(\d{1,3})(?:\s*$|\s*[\[(]|\s+\d{3,4}p\b)`)
	reGroupedNumber = regexp.MustCompile(`\s(\d{2,4})(?:v\d)?\s*[\[(]`)
)

// GuessKind tells a series from a film by its release name: "Show.S01E02", "Show S01 Complete", "Show Season 2".
func GuessKind(name string) string {
	spaced := strings.NewReplacer("_", " ", ".", " ", "+", " ").Replace(name)
	if reSeries.MatchString(spaced) || reAnimeEp.MatchString(spaced+" ") {
		return "tv"
	}
	return "movie"
}

var (
	ReEpisode = regexp.MustCompile(`(?i)\bs(\d{1,2})[ ._-]?e(\d{1,4})\b|\b(\d{1,2})x(\d{2,3})\b`)
	reYear    = regexp.MustCompile(`[\[(]?\b((?:19|20)\d{2})\b[\])]?`)
	reGroup   = regexp.MustCompile(`^\s*\[[^\]]+\]`)
	reJunk    = regexp.MustCompile(`(?i)\b(2160p|1080p|720p|480p|4k|uhd|hdr|x264|x265|h ?264|h ?265|hevc|avc|bluray|blu ray|brrip|bdrip|web ?dl|webrip|web|hdrip|dvdrip|dvd|hdtv|remux|proper|repack|extended|unrated|imax|aac|ac3|dts|atmos|10bit|esub|hindi|english|dual audio|surround|stereo|5 1|7 1)\b`)
	reSpaces  = regexp.MustCompile(`\s+`)
	// A season in a folder's name, and whatever follows it: "Show - Season 1", "Show S02 1080p".
	ReSeasonTail = regexp.MustCompile(`(?i)[\s._\-–]*\b(?:season[\s._-]*\d{1,2}|s\d{1,2})\b.*$`)
)

func Tidy(s string) string {
	s = strings.NewReplacer(".", " ", "_", " ", "+", " ", "[", " ", "]", " ", "(", " ", ")", " ").Replace(s)
	s = strings.Trim(reSpaces.ReplaceAllString(s, " "), " -")
	return s
}

// Uploaders put adverts in front of the title: "www.site.org - Film (2026)" or "[GRP] Film". Only taken off
// when a name is left behind.
var reSitePrefix = regexp.MustCompile(`^\s*(?:\[[^\]]*\]\s*|www\.[^\s_]+\s*(?:[-–:|]\s*)?)+`)

// ParseTitle turns "Lanternfall.2010.1080p.BluRay.x264.mkv" into ("Lanternfall", "2010"), and "Show.S01E02" or
// "Show - 1158" into the show's title with its season and episode (an episode numbered straight through is filed as
// season 1). The web app reads release names the same way (frontend/web/src/helpers/titles.js); both are tested on
// testdata/release-names.json.
func ParseTitle(file string) (title, year string, season, episode int) {
	grouped := reGroup.MatchString(file)
	if rest := reSitePrefix.ReplaceAllString(file, ""); strings.TrimSpace(strings.TrimSuffix(rest, path.Ext(rest))) != "" {
		file = rest
	}
	// Underscores, dots and pluses stand for spaces in release names, and the patterns below look for whole words.
	name := strings.NewReplacer("_", " ", ".", " ", "+", " ").Replace(strings.TrimSuffix(file, path.Ext(file)))
	cut := len(name)
	at := func(i int) {
		if i > 0 && i < cut {
			cut = i
		}
	}
	number := func(m []int, g int) int {
		n, _ := strconv.Atoi(name[m[2*g]:m[2*g+1]])
		return n
	}
	if m := ReEpisode.FindStringSubmatchIndex(name); m != nil {
		if m[2] >= 0 {
			season, episode = number(m, 1), number(m, 2)
		} else {
			season, episode = number(m, 3), number(m, 4)
		}
		at(m[0])
	} else if m := reSeasonNumber.FindStringSubmatchIndex(name); m != nil {
		season, episode = number(m, 1), number(m, 2)
		at(m[0])
	} else if m := reEpisodeWord.FindStringSubmatchIndex(name); m != nil && !isYear(number(m, 1)) {
		season, episode = 1, number(m, 1)
		at(m[0])
	} else if m := reAnimeEp.FindStringSubmatchIndex(name + " "); m != nil && m[0] > 0 {
		// Numbered straight through: filed as season 1, its arcs worked out from the film database.
		season, episode = 1, number(m, 1)
		at(m[0])
	} else if m := reGroupedNumber.FindStringSubmatchIndex(name); grouped && m != nil && !isYear(number(m, 1)) {
		season, episode = 1, number(m, 1)
		at(m[0])
	}
	// The release year: one that has happened (or nearly), and the last such, as a year in a title comes first
	// ("Glass Harbour 2049 2017", "Glass Harbour 2099 S01E01 2026").
	release := -1
	for _, l := range reYear.FindAllStringSubmatchIndex(name, -1) {
		if y, _ := strconv.Atoi(name[l[2]:l[3]]); l[0] > 0 && y <= time.Now().Year()+1 {
			year, release = name[l[2]:l[3]], l[0]
		}
	}
	if release >= 0 && !(season > 0 && release > cut) { // a year after the episode doesn't end the title
		at(release)
	}
	name = name[:cut]
	if j := reJunk.FindStringIndex(name); j != nil && j[0] > 0 {
		name = name[:j[0]]
	}
	return Tidy(name), year, season, episode
}

func isYear(n int) bool { return n >= 1900 && n <= 2099 }

// IsSample says whether a video is a release's short sample clip, kept beside the film: "sample" in its name and
// under 300 MB. size < 0 when not known: then the name alone says.
func IsSample(name string, size int64) bool {
	return strings.Contains(strings.ToLower(name), "sample") && size < 300<<20
}

// IsVideo says whether a file is a video, by its extension.
func IsVideo(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".mp4", ".m4v", ".mov", ".webm", ".mkv", ".avi", ".3gp":
		return true
	}
	return false
}

// Vague searches: sites match words literally, so "sunfox" misses "Sun-Fox". Each search also tries the
// spellings people write the same name in: joined-up words split ("sun fox", "sun-fox") and split words joined.
// The word list is a plain English dictionary, so a name made of real words splits and anything else is left alone.

//go:embed words.txt.gz
var wordsGz []byte

var (
	wordsOnce sync.Once
	words     map[string]bool
)

func isWord(w string) bool {
	wordsOnce.Do(func() {
		words = map[string]bool{}
		zr, err := gzip.NewReader(bytes.NewReader(wordsGz))
		if err != nil {
			return
		}
		sc := bufio.NewScanner(zr)
		for sc.Scan() {
			words[sc.Text()] = true
		}
	})
	return words[w] || (len(w) > 4 && strings.HasSuffix(w, "s") && words[w[:len(w)-1]])
}

// split breaks a joined-up word into the fewest real words of 3+ letters, at most three; nil when it can't.
func split(token string) []string {
	n := len(token)
	if n < 6 || n > 30 {
		return nil
	}
	best := make([][]string, n+1)
	best[0] = []string{}
	for end := 3; end <= n; end++ {
		for start := 0; start <= end-3; start++ {
			// The whole token as one piece isn't a split, even when it's a word itself ("moonman").
			if best[start] == nil || (start == 0 && end == n) || !isWord(token[start:end]) {
				continue
			}
			cand := append(append([]string{}, best[start]...), token[start:end])
			if best[end] == nil || len(cand) < len(best[end]) {
				best[end] = cand
			}
		}
	}
	if len(best[n]) < 2 || len(best[n]) > 3 {
		return nil
	}
	return best[n]
}

// squash lowercases and drops everything but letters and digits: "Sun-Fox: No Way Back" -> "sunfoxnowayback".
func squash(s string) string {
	var b strings.Builder
	for _, r := range fold(strings.ToLower(s)) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r > 127 {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// Relevant: a result found by another spelling only counts if its title holds every word typed, ignoring spaces and
// hyphens, so a split like "net flix" can't bring in noise.
func Relevant(title, query string) bool {
	t := squash(title)
	for _, w := range strings.Fields(strings.NewReplacer("-", "", ".", "", "'", "").Replace(strings.ToLower(query))) {
		if !strings.Contains(t, squash(w)) {
			return false
		}
	}
	return true
}

// fold writes accented letters plainly ("Pokémon" as "Pokemon", "Shippūden" as "Shippuden"): sites spell names
// both ways, and some match only one.
func fold(s string) string {
	if !strings.ContainsFunc(s, func(r rune) bool { return r > 127 }) {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if p, ok := plainLetters[r]; ok {
			b.WriteString(p)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

var plainLetters = func() map[rune]string {
	m := map[rune]string{'ß': "ss", 'æ': "ae", 'Æ': "AE", 'œ': "oe", 'Œ': "OE", 'ø': "o", 'Ø': "O", 'ł': "l", 'Ł': "L", 'đ': "d", 'Đ': "D"}
	for base, accented := range map[string]string{
		"a": "àáâãäåāăą", "A": "ÀÁÂÃÄÅĀĂĄ", "c": "çćč", "C": "ÇĆČ", "e": "èéêëēėęě", "E": "ÈÉÊËĒĖĘĚ", "i": "ìíîïīį", "I": "ÌÍÎÏĪĮ",
		"n": "ñńň", "N": "ÑŃŇ", "o": "òóôõöōő", "O": "ÒÓÔÕÖŌŐ", "s": "śšş", "S": "ŚŠŞ", "u": "ùúûüūůű", "U": "ÙÚÛÜŪŮŰ",
		"y": "ýÿ", "Y": "ÝŸ", "z": "źżž", "Z": "ŹŻŽ", "r": "ř", "R": "Ř", "t": "ť", "T": "Ť", "g": "ğ", "G": "Ğ",
	} {
		for _, r := range accented {
			m[r] = base
		}
	}
	return m
}()

// QueryVariants returns the search as typed plus up to two other spellings of it: written plainly when it has
// accents, apart, joined or hyphenated.
func QueryVariants(q string) []string {
	q = strings.Join(strings.Fields(strings.ToLower(q)), " ")
	out := []string{q}
	if p := fold(q); p != q {
		out = append(out, p)
	}
	add := func(v string) {
		v = strings.TrimSpace(v)
		for _, have := range out {
			if have == v {
				return
			}
		}
		if v != "" && len(out) < 3 {
			out = append(out, v)
		}
	}
	if strings.Contains(q, "-") {
		add(strings.ReplaceAll(q, "-", " "))
		add(strings.ReplaceAll(q, "-", ""))
		return out
	}
	spaced, hyphened, changed := []string{}, []string{}, false
	for _, tok := range strings.Fields(q) {
		if parts := split(tok); parts != nil {
			spaced = append(spaced, strings.Join(parts, " "))
			hyphened = append(hyphened, strings.Join(parts, "-"))
			changed = true
			continue
		}
		spaced = append(spaced, tok)
		hyphened = append(hyphened, tok)
	}
	if changed {
		add(strings.Join(hyphened, " "))
		add(strings.Join(spaced, " "))
	} else if f := strings.Fields(q); len(f) == 2 && len(f[0]) >= 3 && len(f[1]) >= 3 {
		// "sun fox" written apart: also as one word and hyphenated.
		add(f[0] + "-" + f[1])
		add(f[0] + f[1])
	}
	return out
}

// This part (playable) knows what plays where, and how a video is written again so it does. It's shared by V-alt
// (overnight conversions, making a film ready for a TV, putting subtitles inside) and the Mac helper, so they all
// mean the same thing by "plays everywhere".
//
// Plays everywhere: an MP4 (or M4V) whose picture is H.264, or HEVC tagged the way Apple reads it, and whose sound
// is AAC or MP3 (or none). That plays as it is in browsers, on iPhones and in V-alt's app. Older Chromecast devices also
// need the picture in 8-bit H.264 (ForCast). A video whose picture already qualifies only needs repackaging
// (Repackageable), which the Pi does in minutes: its picture is copied as it is, its sound becomes AAC where it
// isn't AAC or MP3. A picture in anything else needs a computer that can re-encode it, such as the Mac helper.
// Format is what a video is made of, as far as playing it goes. Container is the file's extension ("mp4", "mkv"),
// the rest as ffprobe names them.
type Format struct {
	Container string
	Video     string // picture codec: "h264", "hevc", …
	Tag       string // the picture's codec tag: "hvc1" is HEVC as Apple reads it
	Profile   string // the picture's profile: "High 10" and other 10-bit ones don't play on older Chromecast devices
	Audio     string // the first sound track's codec, "" for none
	Height    int    // the picture's height in pixels, 0 when not known
}

// castHeight is the tallest picture an older Chromecast shows: 1080p, with the few rows of padding encoders add.
const castHeight = 1088

// EasySound says whether sound in this codec plays everywhere as it is.
func EasySound(codec string) bool { return codec == "" || codec == "aac" || codec == "mp3" }

// TextSubtitle says whether subtitles in this codec are text (kept when a video is written again as MP4), not
// pictures.
func TextSubtitle(codec string) bool {
	switch codec {
	case "subrip", "ass", "ssa", "mov_text", "webvtt", "text":
		return true
	}
	return false
}

func mp4(container string) bool { return container == "mp4" || container == "m4v" }

// Everywhere says whether a video plays as it is in browsers, on iPhones and in V-alt's app.
func Everywhere(f Format) bool {
	return mp4(f.Container) && (f.Video == "h264" || (f.Video == "hevc" && f.Tag == "hvc1")) && EasySound(f.Audio)
}

// Repackageable says whether a video doesn't play everywhere but would once repackaged: its picture is one phones
// decode, so only its packaging, the way its HEVC is tagged, or its sound is in the way. A repackaged video always
// plays everywhere, so it's never asked for twice.
func Repackageable(f Format) bool {
	return (f.Video == "h264" || f.Video == "hevc") && !Everywhere(f)
}

// ForCast says whether an older Chromecast plays a video as it is; if not, whether repackaging would make it so,
// and why not, in a few words for the phone.
func ForCast(f Format) (ok, fixable bool, why string) {
	tenBit := strings.Contains(f.Profile, "10")
	switch {
	case f.Video == "":
		return false, false, "The NAS couldn't read this video."
	case f.Video != "h264" || tenBit:
		return false, false, "Its picture is " + strings.ToUpper(f.Video) + map[bool]string{true: " 10-bit", false: ""}[tenBit] + ", which older Chromecast devices can't play. VLC can cast it instead."
	case f.Height > castHeight:
		return false, false, "Its picture is bigger than 1080p, which older Chromecast devices can't show. VLC can cast it instead."
	case strings.Contains(f.Profile, "4:"): // 4:2:2 and 4:4:4: colour stored in a way older Chromecast devices can't show
		return false, false, "Its picture is stored in a way older Chromecast devices can't show (" + f.Profile + "). VLC can cast it instead."
	case mp4(f.Container) && EasySound(f.Audio):
		return true, false, ""
	default:
		return false, true, "It needs repackaging to play on a Chromecast."
	}
}

// What a video still needs, decided once here from its format (read for that very file: its path, size and time),
// so the Pi's queue, the helpers' queue and the library's badges can't disagree:
//   - needNothing: it plays everywhere, and on an older Chromecast;
//   - needRepackaging: the Pi can fix it in minutes (packaging, sound, how its HEVC is tagged);
//   - needReencoding: its picture is one an older Chromecast can't show, so a helper makes it again as H.264 (the
//     copy plays everywhere too). It may be repackaged first, for phones now; never by both at once.
type need string

const (
	needUnknown     need = ""            // its format isn't read yet
	needNothing     need = "nothing"     // plays everywhere and on an older Chromecast
	needRepackaging need = "repackaging" // the Pi
	needReencoding  need = "re-encoding" // a helper
)

func needsOf(f Format) need {
	if f.Video == "" {
		return needUnknown
	}
	if ok, fixable, _ := ForCast(f); !ok && !fixable {
		return needReencoding
	}
	if Repackageable(f) || !Everywhere(f) {
		return needRepackaging
	}
	return needNothing
}

// Stream is one track of a video, as ffprobe gives it.
type Stream struct {
	Index     int               `json:"index"`
	CodecType string            `json:"codec_type"` // "video", "audio", "subtitle"
	CodecName string            `json:"codec_name"`
	CodecTag  string            `json:"codec_tag_string"`
	Profile   string            `json:"profile"`
	Height    int               `json:"height"`
	Tags      map[string]string `json:"tags"`
}

// Title is a track's name: MKV keeps it as its title, MP4 only as its handler name.
func (st Stream) Title() string {
	if t := st.Tags["title"]; t != "" {
		return t
	}
	return st.Tags["handler_name"]
}

// Probe is what ffprobe reads of a video: its tracks, and how long and how dense it is.
type Probe struct {
	Streams []Stream `json:"streams"`
	Format  struct {
		Duration string `json:"duration"`
		BitRate  string `json:"bit_rate"`
	} `json:"format"`
}

// Seconds is how long the video is, 0 if ffprobe couldn't say.
func (p Probe) Seconds() float64 {
	d, _ := strconv.ParseFloat(p.Format.Duration, 64)
	return d
}

// Count is how many tracks of a kind ("video", "audio", "subtitle") the video has.
func (p Probe) Count(kind string) int {
	n := 0
	for _, st := range p.Streams {
		if st.CodecType == kind {
			n++
		}
	}
	return n
}

// Read runs ffprobe on a file. ffprobe is the command to run it with: just the program, or the program behind a
// wrapper that runs it gently (nice, ionice).
func Read(ctx context.Context, ffprobe []string, file string) (Probe, error) {
	var out Probe
	args := append(slices.Clone(ffprobe), "-v", "error", "-show_entries",
		"stream=index,codec_type,codec_name,codec_tag_string,profile,height:stream_tags=title,handler_name,language:format=duration,bit_rate",
		"-of", "json", file)
	b, err := exec.CommandContext(ctx, args[0], args[1:]...).Output()
	if err != nil {
		return out, fmt.Errorf("couldn't read the video: %w", err)
	}
	return out, json.Unmarshal(b, &out)
}

// SoundAndSubtitles is the part of an ffmpeg command that brings a video's sound and subtitles into an MP4 that plays
// everywhere, after its picture (-map 0:v:0, done by the caller):
//   - Sound in the preferred language first, and that track the default: a Chromecast, and most TVs, only ever play
//     the first, which in many releases is another language's dub. preferred says whether a track is in it.
//   - Where a video carries AAC or MP3 sound beside, say, its Dolby track, only the easy ones are kept, so nothing
//     is encoded again and a copy takes minutes, not an hour. Otherwise each sound track becomes AAC stereo. fast
//     uses ffmpeg's fast AAC coder (on the Pi more than twice the speed of the default, sounding no different on a
//     phone or a TV).
//   - Text subtitles come along as MP4's own; picture subtitles can't, and are left out (Changes says so).
//
// It says how many sound tracks the copy will have, for checking it.
func SoundAndSubtitles(streams []Stream, preferred func(Stream) bool, fast bool) (args []string, sounds int) {
	return SoundAndSubtitlesOf(0, streams, preferred, fast)
}

// SoundAndSubtitlesOf is SoundAndSubtitles for the video that is ffmpeg's input number in: a picture converted
// elsewhere comes first, and the original's sound and subtitles from the second.
func SoundAndSubtitlesOf(in int, streams []Stream, preferred func(Stream) bool, fast bool) (args []string, sounds int) {
	order := slices.Clone(streams)
	rank := func(st Stream) int {
		if st.CodecType == "audio" && preferred != nil && preferred(st) {
			return 0
		}
		return 1
	}
	slices.SortStableFunc(order, func(a, b Stream) int {
		if a.CodecType != "audio" || b.CodecType != "audio" {
			return 0
		}
		return rank(a) - rank(b)
	})
	hasEasy := slices.ContainsFunc(order, func(st Stream) bool { return st.CodecType == "audio" && EasySound(st.CodecName) })
	subs := 0
	for _, st := range order {
		switch {
		case st.CodecType == "audio":
			if hasEasy && !EasySound(st.CodecName) {
				continue
			}
			args = append(args, "-map", fmt.Sprintf("%d:%d", in, st.Index))
			if EasySound(st.CodecName) {
				args = append(args, fmt.Sprintf("-c:a:%d", sounds), "copy")
			} else {
				args = append(args, fmt.Sprintf("-c:a:%d", sounds), "aac")
				if fast {
					args = append(args, "-aac_coder", "fast")
				}
				args = append(args, fmt.Sprintf("-b:a:%d", sounds), "192k", fmt.Sprintf("-ac:a:%d", sounds), "2")
			}
			args = append(args, fmt.Sprintf("-disposition:a:%d", sounds), map[bool]string{true: "default", false: "0"}[sounds == 0])
			sounds++
		case st.CodecType == "subtitle" && TextSubtitle(st.CodecName):
			args = append(args, "-map", fmt.Sprintf("%d:%d", in, st.Index), fmt.Sprintf("-c:s:%d", subs), "mov_text")
			subs++
		}
	}
	return args, sounds
}

// PictureRate is the bitrate (bits a second) for a video's picture made again as H.264 for an older Chromecast: H.264
// takes about 1.7 times HEVC's bitrate for the same look, kept within what such a Chromecast streams comfortably.
func PictureRate(p Probe) int {
	height := 0
	for _, st := range p.Streams {
		if st.CodecType == "video" && height == 0 {
			height = st.Height
		}
	}
	src, _ := strconv.ParseFloat(p.Format.BitRate, 64)
	lo, hi := 3.5e6, 8e6
	if height > 0 && height <= 720 {
		lo, hi = 2e6, 5e6
	}
	return int(min(hi, max(lo, (src-256e3)*1.7)))
}

// Changes says, for someone about to have a video repackaged, what changes besides its container: the video itself
// is replaced, so anything left behind is gone.
func Changes(p Probe) []string {
	var out []string
	hasEasy := slices.ContainsFunc(p.Streams, func(st Stream) bool { return st.CodecType == "audio" && EasySound(st.CodecName) })
	sound, pictureSubs := false, 0
	for _, st := range p.Streams {
		switch {
		case st.CodecType == "audio" && !EasySound(st.CodecName):
			sound = true
		case st.CodecType == "subtitle" && !TextSubtitle(st.CodecName):
			pictureSubs++
		}
	}
	if sound {
		if hasEasy {
			out = append(out, "Only its AAC or MP3 sound is kept.")
		} else {
			out = append(out, "Its sound becomes AAC stereo.")
		}
	}
	if pictureSubs > 0 {
		out = append(out, "Its picture subtitles are left out (text ones are kept).")
	}
	return out
}

// CloseTo says whether a length ffprobe gave is within 3 seconds of the one wanted: a copy's length differs a
// little from its original's, as the tracks are cut to fit.
func CloseTo(d string, want float64) bool {
	got, err := strconv.ParseFloat(d, 64)
	return err == nil && want > 0 && got > want-3 && got < want+3
}

// SameFilm says what's wrong with a copy of a video (after) compared to its original (before), or "": it must be as
// long, have one picture, and have sound if the original had. sounds, if not -1, is how many sound tracks it must
// have.
func SameFilm(before, after Probe, sounds int) string {
	switch {
	case !CloseTo(after.Format.Duration, before.Seconds()):
		return "The copy isn't as long as the film."
	case after.Count("video") != 1:
		return "The copy is missing its picture."
	case sounds >= 0 && after.Count("audio") != sounds, sounds < 0 && before.Count("audio") > 0 && after.Count("audio") == 0:
		return "The copy is missing some of its sound."
	}
	return ""
}

// Playing everywhere: a film or episode that only VLC plays (an MKV, HEVC tagged the way Apple won't read, sound
// other than AAC) written again as an MP4 that browsers and iPhones play. The picture is copied as it is (a Pi can't
// re-encode video), the sound becomes AAC where it isn't already, and text subtitles come along. Asked for by the
// owner, a title at a time or all at once; done like subtitles going inside, one at a time, only while the Pi is
// quiet; checked, and only then put in the original's place, the original going to the Trash for 30 days.

// The queue is everywhere.json: each video asked for, by path, and how it stands.
const everywhereFile = "everywhere.json"

// asked is how a video stands in the queue.
type asked string

const (
	askedByHand  asked = "waiting" // done as soon as the NAS is quiet, the original kept the usual 30 days
	askedNightly asked = "auto"    // done at night while nightly conversions are on, the original kept a few days
	askedDone    asked = "done"    // converted, under its new name
	// Anything else is why it couldn't be done: it isn't tried again by itself.
)

// runs says whether it's to be done now: by hand any time, nightly ones only at night with them on.
func (a asked) runs(nightly bool) bool { return a == askedByHand || (a == askedNightly && nightly) }

func everywhereDoc(state string) Doc[map[string]asked] {
	return Doc[map[string]asked]{Path: filepath.Join(state, everywhereFile), Perm: 0o644}
}

// queued reads the queue.
func (s *server) queued() map[string]asked {
	m, _ := everywhereDoc(s.cfg.state).Load()
	if m == nil {
		m = map[string]asked{}
	}
	return m
}

// changeQueue changes the queue under its lock.
func (s *server) changeQueue(change func(map[string]asked)) {
	_ = everywhereDoc(s.cfg.state).Update(func(m *map[string]asked) error {
		if *m == nil {
			*m = map[string]asked{}
		}
		change(*m)
		return nil
	})
}

// How a film is written again: overnight, stepping aside whenever the Pi or the drive is wanted (yield); or now,
// for someone waiting on it, saying how far it's got (progress, 0 to 1).
type convertOpts struct {
	yield    bool
	progress func(float64)
	keep     int       // days the original stays in the Trash (the usual 30 when 0)
	started  func(int) // told ffmpeg's process, so a pause can be shown as one
}

// preferredSound says whether a sound track is in the language wanted first.
func preferredSound(st Stream) bool { return Is(st.Tags["language"], preferredLang()) }

// convert repackages a video as an MP4 that plays everywhere (Repackageable says which can be), beside it:
// the picture copied as it is (HEVC tagged the way Apple reads it), the sound and subtitles as
// SoundAndSubtitles brings them. Once it checks out it takes the original's place, the original going to
// the Trash for 30 days. It says where the new file is. Both "play on every device" and getting a film ready for a
// Chromecast use it.
func (s *server) convert(ctx context.Context, p string, o convertOpts) (string, error) {
	rw, err := s.startRewrite(ctx, p, convertTemp, 0)
	if err != nil {
		return "", err
	}
	defer rw.Close()
	args := []string{"-nostdin", "-v", "error", "-progress", "pipe:1"}
	if o.yield {
		args = append(args, "-readrate", "6") // never flat out for long, overnight
	}
	args = append(args, "-i", rw.src, "-map", "0:v:0", "-c:v", "copy")
	if slices.ContainsFunc(rw.before.Streams, func(st Stream) bool { return st.CodecType == "video" && st.CodecName == "hevc" }) {
		args = append(args, "-tag:v", "hvc1") // how Apple reads HEVC
	}
	tracks, sounds := SoundAndSubtitles(rw.before.Streams, preferredSound, true)
	args = append(append(args, tracks...), []string{"-map_metadata", "0", "-movflags", "+faststart", "-f", "mp4", "-y", rw.tmp}...)
	// How far it's got: ffmpeg's own time, or how far it has read through the original, whichever is further. Its
	// time stands still between subtitle lines (a film's subtitles can be minutes apart) while the work goes on;
	// the place it's reading at never does.
	total := rw.before.Seconds()
	var mu sync.Mutex
	best := 0.0
	report := func(f float64) {
		mu.Lock()
		defer mu.Unlock()
		if f > best && o.progress != nil {
			best = math.Min(0.99, f)
			o.progress(best)
		}
	}
	err = rw.ffmpeg(ctx, args, ffmpegRun{yield: o.yield, started: o.started, readFrac: report, line: func(l string) {
		if v, ok := strings.CutPrefix(l, "out_time_us="); ok && total > 0 {
			if us, err := strconv.ParseFloat(v, 64); err == nil {
				report(us / 1e6 / total)
			}
		}
	}})
	if errors.Is(err, errYield) {
		return "", errYield
	}
	if err != nil {
		log.Printf("[everywhere] convert %s: %v", p, err)
		return "", httpError{Code: http.StatusConflict, Msg: "Repackaging didn't work for this film."}
	}
	// Checked before it takes the original's place: as long, with its picture and all the sound it was meant to keep.
	if why := rw.check(ctx, func(before, after Probe) string { return SameFilm(before, after, sounds) }); why != "" {
		log.Printf("[everywhere] convert %s: %s", p, why)
		return "", httpError{Code: http.StatusConflict, Msg: "The repackaged copy didn't check out, so the original was kept."}
	}
	np, err := rw.replaceAsMP4(o.keep)
	if err != nil {
		return "", err
	}
	log.Printf("[everywhere] plays everywhere now: %s", np)
	return np, nil
}

// everywhereNext writes again the next video asked for, if any; it says whether it did something.
// The film the nightly job is converting now, so one wanted on a TV this minute can take it over.
var (
	nightlyMu   sync.Mutex
	nightlyPath string
	nightlyStop context.CancelFunc
)

func (s *server) everywhereNext(ctx context.Context) bool {
	q := s.queued()
	plan, _ := convPlanDoc(s.cfg.state).Load()
	nightly := s.nightlyOn() && s.work.Night()
	for _, p := range queueOrder(q, plan) {
		if !q[p].runs(nightly) || plan.held(p) {
			continue
		}
		keep := 0
		if q[p] == askedNightly {
			keep = autoKeepDays
		}
		// A helper has it (making its picture again): left until it's back, never both at once.
		if helper, _ := s.desk().on(p); helper != "" {
			continue
		}
		// Gone meanwhile (deleted, or made ready on the spot for a TV): nothing to do.
		if _, err := s.root.Stat(p); errors.Is(err, fs.ErrNotExist) {
			s.changeQueue(func(m map[string]asked) { delete(m, p) })
			continue
		}
		job, cancel := context.WithCancel(ctx)
		nightlyMu.Lock()
		nightlyPath, nightlyStop = p, cancel
		nightlyMu.Unlock()
		end := s.convStart(p)
		np, err := s.convert(job, p, convertOpts{yield: true, keep: keep, progress: s.convDone, started: s.convPid})
		end()
		urgent := job.Err() != nil && ctx.Err() == nil
		nightlyMu.Lock()
		nightlyPath, nightlyStop = "", nil
		nightlyMu.Unlock()
		cancel()
		if errors.Is(err, errYield) || urgent {
			return false // the Pi got busy, or this one was wanted on a TV now: picked up again later
		}
		if err != nil {
			log.Printf("[everywhereNext] play everywhere: %s: %v", p, err)
		}
		s.changeQueue(func(m map[string]asked) {
			if err != nil {
				m[p] = asked(err.Error())
				return
			}
			delete(m, p)
			m[np] = askedDone
		})
		return true
	}
	return false
}

// readPos is where a process is reading a file, from /proc: the offset of its open file (0 if it isn't open).
func readPos(pid int, file string) int64 {
	fds, _ := os.ReadDir(fmt.Sprintf("/proc/%d/fd", pid))
	for _, fd := range fds {
		if to, err := os.Readlink(fmt.Sprintf("/proc/%d/fd/%s", pid, fd.Name())); err == nil && to == file {
			b, err := os.ReadFile(fmt.Sprintf("/proc/%d/fdinfo/%s", pid, fd.Name()))
			if err != nil {
				return 0
			}
			for _, l := range strings.Split(string(b), "\n") {
				if v, ok := strings.CutPrefix(l, "pos:"); ok {
					n, _ := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
					return n
				}
			}
		}
	}
	return 0
}

// queueOrder is the order videos are converted in: those asked for by hand first, then the nightly ones, each by name.
func queueOrder(q map[string]asked, plan convPlan) []string {
	var hand, night []string
	for p, a := range q {
		switch a {
		case askedByHand:
			hand = append(hand, p)
		case askedNightly:
			night = append(night, p)
		}
	}
	sort.Strings(hand)
	sort.Strings(night)
	return plan.arranged(append(hand, night...))
}

// The conversion queue as people arranged it on the Queue screen (everyone with media may): everywhere.json says
// what's asked for, the library what phones may take; this says in which order, and which are held.
const convPlanFile = "convert-order.json"

type convPlan struct {
	Order  []string `json:"order"`
	Paused []string `json:"paused"`
}

func convPlanDoc(state string) Doc[convPlan] {
	return Doc[convPlan]{Path: filepath.Join(state, convPlanFile), Perm: 0o644}
}

// arranged puts the paths people placed first, in their order; the rest follow as they were.
func (plan convPlan) arranged(paths []string) []string {
	at := map[string]int{}
	for i, p := range plan.Order {
		at[p] = i
	}
	out := slices.Clone(paths)
	slices.SortStableFunc(out, func(a, b string) int {
		ia, oka := at[a]
		ib, okb := at[b]
		switch {
		case oka && okb:
			return ia - ib
		case oka:
			return -1
		case okb:
			return 1
		}
		return 0
	})
	return out
}

func (plan convPlan) held(p string) bool { return slices.Contains(plan.Paused, p) }

// convQueue is the whole conversion queue as the Queue screen shows it, in order: the NAS's (asked for, by hand or
// nightly) and the phones' (films whose picture needs making again), each saying which, and whether it's held.
func (s *server) convQueue() (items []map[string]any, plan convPlan) {
	dir := s.ownerState()
	plan, _ = convPlanDoc(dir).Load()
	q, _ := everywhereDoc(dir).Load()
	where := map[string]string{}
	var all []string
	for _, p := range queueOrder(q, convPlan{}) {
		where[p] = "nas"
		all = append(all, p)
	}
	if !s.cfg.member && len(s.lentDevices()) > 0 {
		for _, p := range s.macQueue(true) {
			if where[p] == "" {
				where[p] = "phone"
				all = append(all, p)
			}
		}
	}
	for _, p := range plan.arranged(all) {
		items = append(items, map[string]any{"path": p, "where": where[p], "how": string(q[p]), "paused": plan.held(p)})
	}
	return items, plan
}

// handleConvQueue is the conversion queue, and what's being converted now (on the NAS and on phones).
func (s *server) handleConvQueue(w http.ResponseWriter, r *http.Request) error {
	items, _ := s.convQueue()
	if items == nil {
		items = []map[string]any{}
	}
	st := s.everywhereStatus()
	WriteJSON(w, map[string]any{"items": items, "now": st["now"], "helpers": st["helpers"], "wait": st["wait"]})
	return nil
}

// handleConvQueueChange moves one in the conversion queue (top, up, down, or to a place), holds it or lets it go
// on, or takes it off the queue (the film stays; a phone won't be given it again). One being converted on the NAS
// that's held or taken off stops; it's picked up again from where the queue says.
func (s *server) handleConvQueueChange(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Path   string
		Action string
		To     int
	}
	if err := ReadJSON(r, &req); err != nil {
		return err
	}
	items, _ := s.convQueue()
	i := slices.IndexFunc(items, func(it map[string]any) bool { return it["path"] == req.Path })
	if i < 0 {
		return httpError{Code: http.StatusNotFound, Msg: "That isn't in the queue any more."}
	}
	order := make([]string, len(items))
	for k, it := range items {
		order[k] = it["path"].(string)
	}
	to := -1
	switch req.Action {
	case "top":
		to = 0
	case "up":
		to = max(i-1, 0)
	case "down":
		to = min(i+1, len(order)-1)
	case "bottom":
		to = len(order) - 1
	case "place":
		to = min(max(req.To, 0), len(order)-1)
	case "pause", "resume", "remove":
	default:
		return httpError{Code: http.StatusBadRequest, Msg: "That can't be done in the queue."}
	}
	stop := false
	err := convPlanDoc(s.cfg.state).Update(func(plan *convPlan) error {
		if to >= 0 {
			order = slices.Delete(order, i, i+1)
			order = slices.Insert(order, to, req.Path)
			plan.Order = order
		}
		switch req.Action {
		case "pause":
			if !plan.held(req.Path) {
				plan.Paused = append(plan.Paused, req.Path)
			}
			stop = true
		case "resume":
			plan.Paused = slices.DeleteFunc(plan.Paused, func(p string) bool { return p == req.Path })
		case "remove":
			plan.Paused = slices.DeleteFunc(plan.Paused, func(p string) bool { return p == req.Path })
			plan.Order = slices.DeleteFunc(plan.Order, func(p string) bool { return p == req.Path })
			stop = true
		}
		return nil
	})
	if err != nil {
		return err
	}
	if req.Action == "remove" {
		if items[i]["where"] == "nas" {
			s.changeQueue(func(m map[string]asked) { delete(m, req.Path) })
		} else {
			s.skipFilm(req.Path, "Taken off the queue")
		}
	}
	if stop {
		nightlyMu.Lock()
		if nightlyPath == req.Path && nightlyStop != nil {
			nightlyStop()
		}
		nightlyMu.Unlock()
	}
	log.Printf("[queue] conversion %s: %s %d", req.Path, req.Action, to)
	WriteJSON(w, map[string]any{"ok": true})
	return nil
}

// What's being converted this minute, for anyone looking (the owner's Vault and each person's), kept in a small file
// so a person's own Vault, which can't ask the owner's, reads it too.
const everywhereNowFile = "everywhere-now.json"

type convNow struct {
	Path    string  `json:"path"`
	Done    float64 `json:"done"`
	Started int64   `json:"started"`
	Paused  bool    `json:"paused,omitempty"`
	Why     string  `json:"why,omitempty"` // why it's paused: hot, watching, previews, disk or busy
	pid     int
	wrote   time.Time
}

var (
	convMu  sync.Mutex
	convCur *convNow
)

func (s *server) convWrite(force bool) {
	// convMu held
	if convCur == nil {
		_ = os.Remove(filepath.Join(s.cfg.state, everywhereNowFile))
		return
	}
	if !force && time.Since(convCur.wrote) < 3*time.Second {
		return
	}
	convCur.wrote = time.Now()
	_ = WriteJSONFile(filepath.Join(s.cfg.state, everywhereNowFile), convCur, 0o644)
}

// convStart says a conversion has begun; it gives back what ends it, which clears only that one.
func (s *server) convStart(p string) func() {
	convMu.Lock()
	defer convMu.Unlock()
	mine := &convNow{Path: p, Started: time.Now().Unix()}
	convCur = mine
	s.convWrite(true)
	return func() {
		convMu.Lock()
		defer convMu.Unlock()
		if convCur == mine {
			convCur = nil
			s.convWrite(true)
		}
	}
}

func (s *server) convDone(f float64) {
	convMu.Lock()
	defer convMu.Unlock()
	if convCur != nil {
		convCur.Done = f
		s.convWrite(false)
	}
}

func (s *server) convPid(pid int) {
	convMu.Lock()
	defer convMu.Unlock()
	if convCur != nil {
		convCur.pid = pid
	}
}

// convPaused marks the conversion paused (why: what paused it) or carrying on (""), if it's that process.
func (s *server) convPaused(pid int, why string) {
	convMu.Lock()
	defer convMu.Unlock()
	if convCur != nil && convCur.pid == pid {
		convCur.Paused, convCur.Why = why != "", why
		s.convWrite(true)
	}
}

// everywhereStatus is what's converting, what's queued in order, and why nothing is moving if nothing is: "hot" (the
// drive is cooling), "night" (only nightly ones, outside the night), "busy" (someone is watching) or "soon". A person's
// Vault reads the owner's state.
func (s *server) everywhereStatus() map[string]any {
	dir := s.ownerState()
	q, _ := everywhereDoc(dir).Load()
	var now *convNow
	if st, err := os.Stat(filepath.Join(dir, everywhereNowFile)); err == nil && time.Since(st.ModTime()) < 30*time.Minute {
		var n convNow
		if ReadJSONFile(filepath.Join(dir, everywhereNowFile), &n) && n.Path != "" {
			now = &n
		}
	}
	plan, _ := convPlanDoc(dir).Load()
	queue := []map[string]string{}
	for _, p := range queueOrder(q, plan) {
		if now != nil && p == now.Path {
			continue
		}
		queue = append(queue, map[string]string{"path": p, "how": string(q[p])})
	}
	temp, hasTemp := driveTempIn(dir)
	wait := "soon"
	switch {
	case now != nil && now.Paused && hasTemp && temp >= StopDriveTemp, now == nil && hasTemp && temp > StartDriveMax:
		wait = "hot"
	case now != nil && now.Paused:
		wait = "busy"
	case now == nil && len(queue) > 0 && queue[0]["how"] == string(askedNightly) && !s.work.Night():
		wait = "night"
	case now == nil && !s.cfg.member && s.work.Watching():
		wait = "busy"
	}
	out := map[string]any{"now": now, "queue": queue, "wait": wait, "night": s.work.Night(), "startAt": StartDriveMax, "pauseAt": StopDriveTemp}
	if hasTemp {
		out["temp"] = temp
	}
	// Helpers (the Mac, phones) converting films' pictures, if any are at it.
	at, _ := Doc[map[string]macNow]{Path: filepath.Join(dir, helpersNowFile)}.Load()
	helpers := []macNow{}
	for _, v := range at {
		if time.Since(time.Unix(v.At, 0)) <= macStatusLife {
			helpers = append(helpers, v)
		}
	}
	slices.SortFunc(helpers, func(a, b macNow) int { return strings.Compare(a.Path, b.Path) })
	out["helpers"] = helpers
	// What waits for a helper, so its badge says Queued: only while there's a helper to do it.
	if !s.cfg.member && len(s.lentDevices()) > 0 {
		out["helperQueue"] = s.macQueue(false)
	}
	return out
}

// handleEverywhereStatus is the conversions as they stand, for anyone with a Vault here.
func (s *server) handleEverywhereStatus(w http.ResponseWriter, r *http.Request) error {
	WriteJSON(w, s.everywhereStatus())
	return nil
}

// everywhereWaiting says whether anything is waiting to be written again.
func (s *server) everywhereWaiting() bool {
	nightly := s.nightlyOn()
	for _, a := range s.queued() {
		if a.runs(nightly) {
			return true
		}
	}
	return false
}

func (s *server) handleEverywhere(w http.ResponseWriter, r *http.Request) error {
	items := s.queued()
	waiting := 0
	for _, a := range items {
		if a == askedByHand || a == askedNightly {
			waiting++
		}
	}
	out := s.everywhereStatus()
	out["items"], out["waiting"], out["nightly"] = items, waiting, s.nightlyOn()
	WriteJSON(w, out)
	return nil
}

// handleEverywhereAsk queues videos (a film, a series' episodes), or every one in the library that needs it, to be
// made to play everywhere.
func (s *server) handleEverywhereAsk(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Paths []string
		All   bool
	}
	if err := ReadJSON(r, &req); err != nil {
		return err
	}
	var paths []string
	if req.All {
		for _, it := range s.library() {
			if !it.Dir && Kind(it.Path) != "" && IsVideo(it.Name) && !IsSample(it.Name, it.Size) {
				paths = append(paths, it.Path)
			}
		}
	} else {
		for _, raw := range req.Paths {
			p, err := safePath(raw)
			if err != nil || Kind(p) == "" {
				return errBadPath
			}
			paths = append(paths, p)
		}
	}
	// The formats are read first, outside the lock: reading them can take a while.
	sizes := map[string]int64{}
	for _, p := range paths {
		st, err := s.root.Stat(p)
		if err == nil && Repackageable(s.formatFor(r.Context(), p, st).plays()) {
			sizes[p] = st.Size()
		}
	}
	// The whole library: originals kept a short while, as for new arrivals. One asked for by hand (even one waiting
	// for the night): done as soon as the NAS is quiet, the original kept the usual 30 days.
	how := askedByHand
	if req.All {
		how = askedNightly
	}
	queued, pending, bytes := 0, 0, int64(0)
	s.changeQueue(func(m map[string]asked) {
		for p, size := range sizes {
			if m[p] == askedByHand || m[p] == how {
				pending++ // on its way already
				continue
			}
			m[p] = how
			queued++
			bytes += size
		}
	})
	if queued > 0 {
		select {
		case muxKick <- struct{}{}:
		default:
		}
	}
	WriteJSON(w, map[string]any{"queued": queued, "pending": pending, "bytes": bytes})
	return nil
}

// Nightly conversions, a Media setting the owner switches on: every night while the NAS is quiet, whatever in the
// library won't play everywhere as it is (what's there and whatever arrives) is converted, a few at a time, until all
// of it plays on every device, for everyone. Each original stays in the Trash a few days rather than 30.

const (
	everywhereNightlyFile = "everywhere-nightly.json"
	autoKeepDays          = 3
)

type everywhereNightly struct {
	On bool `json:"on"`
}

func (s *server) nightlyOn() bool {
	var n everywhereNightly
	s.readJSONFile(everywhereNightlyFile, &n)
	return n.On
}

// queueNightly adds what in the library needs it to the queue, when nightly conversions are on. One that couldn't be
// done (its reason kept in the queue) isn't tried again by itself.
func (s *server) queueNightly(ctx context.Context) {
	if !s.nightlyOn() {
		return
	}
	q := s.queued()
	var add []string
	for _, it := range s.library() {
		// A video already in the queue stays as it stands; one marked done that needs repackaging again is another
		// file put in its place (a better copy), so it's queued again.
		if it.Dir || Kind(it.Path) == "" || !IsVideo(it.Name) || IsSample(it.Name, it.Size) || (q[it.Path] != "" && q[it.Path] != askedDone) {
			continue
		}
		st, err := s.root.Stat(it.Path)
		if err == nil && Repackageable(s.formatFor(ctx, it.Path, st).plays()) {
			add = append(add, it.Path)
		}
	}
	if len(add) == 0 {
		return
	}
	s.changeQueue(func(m map[string]asked) {
		for _, p := range add {
			if m[p] == "" || m[p] == askedDone {
				m[p] = askedNightly
			}
		}
	})
}

// handleNightlySet switches nightly conversions on or off; off, what's waiting is left for when it's on again.
func (s *server) handleNightlySet(w http.ResponseWriter, r *http.Request) error {
	var req struct{ On bool }
	if err := ReadJSON(r, &req); err != nil {
		return err
	}
	if err := WriteJSONFile(filepath.Join(s.cfg.state, everywhereNightlyFile), everywhereNightly{On: req.On}, 0o644); err != nil {
		return err
	}
	if req.On {
		go s.queueNightly(s.life)
	}
	WriteJSON(w, map[string]bool{"on": req.On})
	return nil
}

// Writing a video again beside itself and swapping it in, as V-alt does to make a film play everywhere, to get it
// ready for a TV, to put subtitles inside, and with a copy the Mac helper made. What plays where, and the ffmpeg
// recipe, are package playable's; this is the part that runs on the NAS: room on the drive, ffmpeg run gently (and
// overnight stepping aside whenever the Pi or the drive is wanted), and the checked copy put in the original's place.

// probe reads a video with ffprobe, gently.
func probe(ctx context.Context, file string) (Probe, error) {
	return Read(ctx, Command(Idle, "ffprobe"), file)
}

// roomFor says whether the drive holding dir has room for a copy of size bytes, keeping freeMargin free.
func roomFor(dir string, size int64) bool {
	var st syscall.Statfs_t
	if syscall.Statfs(dir, &st) != nil {
		return true // can't tell: the copy itself will fail if it doesn't fit
	}
	return int64(st.Bavail)*int64(st.Bsize) >= size+freeMargin
}

// rewriteTemp is where a copy of src is written before it's checked: beside it, hidden, ending in suffix.
func rewriteTemp(src, suffix string) string {
	return filepath.Join(filepath.Dir(src), "."+filepath.Base(src)+suffix)
}

// ffmpegRun is how ffmpeg is run for a rewrite.
type ffmpegRun struct {
	src      string          // the video it reads, to watch and to say how far it's got
	yield    bool            // overnight: as gently as can be, stepping aside (errYield) whenever the Pi is wanted
	started  func(pid int)   // told ffmpeg's process, so a pause can be shown as one
	line     func(string)    // each line ffmpeg writes to stdout (its -progress pipe:1 reports)
	readFrac func(f float64) // every 2 seconds, how far through src ffmpeg is reading, 0 to 1
}

// runFFmpeg runs ffmpeg with these arguments. Overnight it takes only what nothing else wants; with someone waiting,
// a fair share. It returns errYield if it stepped aside, or ffmpeg's error with the end of what it said.
func (s *server) runFFmpeg(ctx context.Context, args []string, r ffmpegRun) error {
	cmd := Command(Background, append([]string{"ffmpeg"}, args...)...)
	if r.yield {
		cmd = Command(Idle, append([]string{"ffmpeg"}, args...)...)
	}
	job, stop := context.WithCancel(ctx)
	defer stop()
	c := exec.CommandContext(job, cmd[0], cmd[1:]...)
	var errOut bytes.Buffer
	c.Stderr = &errOut
	out, err := c.StdoutPipe()
	if err != nil {
		return fmt.Errorf("ffmpeg didn't start: %w", err)
	}
	if err := c.Start(); err != nil {
		return fmt.Errorf("ffmpeg didn't start: %w", err)
	}
	if r.started != nil {
		r.started(c.Process.Pid)
	}
	yielded := make(chan bool, 1)
	if r.yield {
		go func() { yielded <- s.watchMux(job, c.Process.Pid, r.src, stop) }()
	} else {
		yielded <- false
	}
	if r.readFrac != nil {
		if info, err := os.Stat(r.src); err == nil && info.Size() > 0 {
			go func() {
				for job.Err() == nil {
					if pos := readPos(c.Process.Pid, r.src); pos > 0 {
						r.readFrac(float64(pos) / float64(info.Size()))
					}
					select {
					case <-job.Done():
					case <-time.After(2 * time.Second):
					}
				}
			}()
		}
	}
	sc := bufio.NewScanner(out)
	for sc.Scan() {
		if r.line != nil {
			r.line(sc.Text())
		}
	}
	err = c.Wait()
	stop()
	if <-yielded {
		return errYield
	}
	if err != nil {
		return fmt.Errorf("ffmpeg: %v %s", err, Tail(strings.TrimSpace(errOut.String()), 300))
	}
	return nil
}

// A rewrite is one video being written again beside itself: the copy (from ffmpeg, or uploaded by the Mac helper) is
// written to a hidden file next to the film, checked against the film as it was, and only then swapped in, if the
// film hasn't changed meanwhile. Nothing is left behind: the copy goes when the rewrite is closed, and copies a power
// cut left are swept at start. Every way V-alt rewrites a film (making it play everywhere, putting subtitles in,
// taking the Mac's copy) goes through it.
type rewrite struct {
	s      *server
	p      string      // the film, from the drive's top
	src    string      // the film on disk
	info   os.FileInfo // the film as it was when the rewrite began
	before Probe       // what it held then
	tmp    string      // the copy, beside it
}

// Copies being written beside their films, by kind; any found at start were cut short.
const (
	convertTemp = ".vault-convert"
	muxTemp     = ".vault-subs"
	macPart     = ".mac-part.mp4" // read as an MP4
)

var rewriteTemps = []string{convertTemp, muxTemp, macPart, phonePart, phoneDone}

var (
	errRewriteGone       = httpError{Code: http.StatusConflict, Msg: "The film isn't there any more."}
	errRewriteUnreadable = httpError{Code: http.StatusConflict, Msg: "The NAS couldn't read the film."}
	errRewriteChanged    = httpError{Code: http.StatusConflict, Msg: "The film changed while it was being rewritten, so it was left as it is."}
)

// startRewrite begins rewriting p into a copy named with temp (one of rewriteTemps). need is how big the copy may
// be (0: as big as the film); without room for it and the drive's margin, it refuses with errNoRoom. Close it when
// done.
func (s *server) startRewrite(ctx context.Context, p, temp string, need int64) (*rewrite, error) {
	src := filepath.Join(s.cfg.root, p)
	info, err := os.Stat(src)
	if err != nil {
		return nil, errRewriteGone
	}
	if need <= 0 {
		need = info.Size()
	}
	if !roomFor(filepath.Dir(src), need) {
		return nil, errNoRoom
	}
	before, err := probe(ctx, src)
	if err != nil {
		return nil, errRewriteUnreadable
	}
	return &rewrite{s: s, p: p, src: src, info: info, before: before, tmp: rewriteTemp(src, temp)}, nil
}

// Close removes the copy, if it wasn't swapped in.
func (rw *rewrite) Close() { _ = os.Remove(rw.tmp) }

// ffmpeg writes the copy with ffmpeg, its output being rw.tmp.
func (rw *rewrite) ffmpeg(ctx context.Context, args []string, run ffmpegRun) error {
	run.src = rw.src
	return rw.s.runFFmpeg(ctx, args, run)
}

// check reads the copy and asks ok whether it's right, given the film as it was and the copy; ok says what's
// wrong, or "".
func (rw *rewrite) check(ctx context.Context, ok func(before, after Probe) string) string {
	after, err := probe(ctx, rw.tmp)
	if err != nil {
		return "The copy couldn't be read."
	}
	return ok(rw.before, after)
}

// replace puts the checked copy where the film is, under the same name.
func (rw *rewrite) replace() error {
	if !unchanged(rw.src, rw.info) {
		return errRewriteChanged
	}
	return settle(rw.tmp, rw.src, rw.info)
}

// replaceAsMP4 makes the checked copy the film, as an MP4: the original goes to the Trash (back for keep days), and
// stars, progress, shares and links follow the new name. It says the film's new path.
func (rw *rewrite) replaceAsMP4(keep int) (string, error) {
	s, p := rw.s, rw.p
	if !unchanged(rw.src, rw.info) {
		return "", errRewriteChanged
	}
	np := strings.TrimSuffix(p, path.Ext(p)) + ".mp4"
	if np != p {
		if _, err := s.root.Stat(np); err == nil {
			return "", httpError{Code: http.StatusConflict, Msg: "A file with its new name is there already."}
		}
	}
	s.mu.Lock()
	_, err := s.trashKeepLocked(p, keep)
	s.mu.Unlock()
	if err != nil {
		return "", err
	}
	if err := settle(rw.tmp, filepath.Join(s.cfg.root, np), rw.info); err != nil {
		return "", httpError{Code: http.StatusConflict, Msg: "The copy couldn't be put in place."}
	}
	// The film is the same, under its new name: stars, how far people got, shares and links go with it.
	s.mu.Lock()
	s.moved([]move{{p, np}})
	s.mu.Unlock()
	s.changed()
	return np, nil
}

// removeRewriteLeftovers deletes copies a power cut or freeze left half-written beside films.
func (s *server) removeRewriteLeftovers() {
	for dir := range Dirs {
		_ = fs.WalkDir(s.root.FS(), dir, func(p string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() && strings.HasPrefix(d.Name(), ".") && slices.ContainsFunc(rewriteTemps, func(t string) bool { return strings.HasSuffix(d.Name(), t) }) {
				log.Printf("[cleanup] removing a half-written copy: %s", p)
				_ = s.root.Remove(p)
			}
			return nil
		})
	}
}

// unchanged says whether the video at src is still the one a copy was made from (same size and time).
func unchanged(src string, info os.FileInfo) bool {
	cur, err := os.Stat(src)
	return err == nil && cur.Size() == info.Size() && cur.ModTime().Equal(info.ModTime())
}

// settle puts a checked copy at dst, with the original's permissions and time, so it keeps its place among the
// newest titles.
func settle(tmp, dst string, info os.FileInfo) error {
	_ = os.Chmod(tmp, info.Mode().Perm())
	if err := os.Rename(tmp, dst); err != nil {
		return err
	}
	_ = os.Chtimes(dst, info.ModTime(), info.ModTime())
	return nil
}

// errNoRoom is said when a copy wouldn't fit on the drive.
var errNoRoom = httpError{Code: http.StatusConflict, Msg: "There isn't enough free space on the drive for the copy."}

// Casting to a TV that can't reach the NAS itself (an old Chromecast, not on Tailscale): the film goes to it by a
// private share link, made for the cast, on the same public port as share links and nothing more; the phone is then
// only a remote. Such a TV plays an MP4 with H.264 picture and AAC or MP3 sound; a film that isn't one but has
// H.264 picture can be made one here, by copying its picture and sound into an MP4 (and its sound into AAC where
// needed), which takes minutes, not the hours re-encoding the picture would on the Pi.

const castLinkFor = 8 * time.Hour

// handleCastLink makes the link a TV plays a film from, with its subtitles, in the order the player lists them.
func (s *server) handleCastLink(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Path  string
		Track *int // a subtitle track inside the video to have ready for the TV
	}
	if err := ReadJSON(r, &req); err != nil {
		return err
	}
	p, err := s.libraryFile(req.Path)
	if err != nil {
		return err
	}
	st, err := s.root.Stat(p)
	if err != nil {
		return err
	}
	ok, fixable, why := ForCast(s.formatFor(r.Context(), p, st).plays())
	if s.cfg.member && fixable {
		fixable, why = false, why+" Ask the owner to make it play on every device."
	}
	if !ok {
		out := map[string]any{"error": why, "prepare": fixable}
		if fixable {
			if pr, err := probe(r.Context(), filepath.Join(s.cfg.root, p)); err == nil {
				out["changes"] = Changes(pr)
			}
		}
		WriteJSONStatus(w, http.StatusConflict, out)
		return nil
	}
	// A track inside the video the viewer has on: pulled out now if it hasn't been yet, so the TV can have it.
	if req.Track != nil {
		_, _ = s.insideVTT(r.Context(), p, *req.Track, false)
	}
	by := who(r)
	// The subtitles the phone is shown, with the files beside the film recorded on the link in this order, so the
	// TV is given exactly the one picked.
	subs := s.subsList(r.Context(), p)
	var files []string
	for _, x := range subs {
		if x.Stream == nil && x.Path != "" {
			files = append(files, x.Path)
		}
	}
	now := time.Now()
	l, err := makeLink(s.cfg.state, shareLink{Path: p, Name: path.Base(p), By: by, Created: now.Unix(),
		Expires: now.Add(castLinkFor).Unix(), Cast: true, Subs: files})
	// Kept with this V-alt's own links; the link server reads the TV links of the people let in too (theirs are the
	// owner's library, the same files).
	if err != nil {
		return err
	}
	base := s.linkURL(l.Token)
	// Each subtitle by where the link finds it: a file beside the film by its place on the link, a track inside by its
	// number. path and stream are the player's names for it.
	tracks := []map[string]any{}
	for _, x := range subs {
		t := map[string]any{"lang": x.Lang, "name": x.Label, "path": x.Path, "stream": x.Stream}
		if x.Stream != nil {
			t["url"] = fmt.Sprintf("%s/vtt/s/%d", base, *x.Stream)
		} else if i := slices.Index(files, x.Path); i >= 0 {
			t["url"] = fmt.Sprintf("%s/vtt/f/%d", base, i)
		} else {
			continue
		}
		tracks = append(tracks, t)
	}
	WriteJSON(w, map[string]any{"url": base + "/raw/" + EscapePath(path.Base(p)), "tracks": tracks, "expires": l.Expires})
	return nil
}

// handleCastReport keeps, in the log, how a cast went as the phone saw it: the TV taking the film, or the reason it
// gave for not playing it. The TV itself tells V-alt nothing, so this is how a failed cast can be looked into.
func (s *server) handleCastReport(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Path, Stage, TV, Detail string
		Code                    int
	}
	if err := ReadJSON(r, &req); err != nil {
		return err
	}
	who := who(r)
	clip := func(x string, n int) string {
		if len(x) > n {
			return x[:n]
		}
		return x
	}
	log.Printf("[castReport] cast %s: %s on %q, code %d: %s (%s)", clip(req.Stage, 20), who, clip(req.TV, 60), req.Code, clip(req.Detail, 200), clip(path.Base(req.Path), 120))
	WriteJSON(w, map[string]any{"ok": true})
	return nil
}

func (s *server) handleCastPrepare(w http.ResponseWriter, r *http.Request) error {
	var req struct{ Path string }
	if err := ReadJSON(r, &req); err != nil {
		return err
	}
	p, err := s.libraryFile(req.Path)
	if err != nil {
		return err
	}
	st, err := s.root.Stat(p)
	if err != nil {
		return err
	}
	if ok, fixable, why := ForCast(s.formatFor(r.Context(), p, st).plays()); ok || !fixable {
		return httpError{Code: http.StatusBadRequest, Msg: map[bool]string{true: "It plays on a Chromecast already.", false: why}[ok]}
	}
	// One at a time: asking again for the film under way just goes on waiting for it.
	if started, same := s.prep.Start(s.life, p, nil, func(ctx context.Context, progress JobProgress) (map[string]any, error) {
		return s.prepareForCast(ctx, p, progress)
	}); !started && !same {
		return httpError{Code: http.StatusConflict, Msg: "Another film is being prepared. Try again in a few minutes."}
	}
	WriteJSON(w, map[string]any{"ok": true})
	return nil
}

func (s *server) handleCastPrepareState(w http.ResponseWriter, r *http.Request) error {
	p, err := safePath(r.URL.Query().Get("path"))
	if err != nil {
		return err
	}
	WriteJSON(w, s.prep.Status(p))
	return nil
}

// prepareForCast gets a film ready for an older Chromecast, now, for whoever asked: the same repackaging as "play on
// every device", watched as it goes. Its result is the film's new path ("new").
func (s *server) prepareForCast(ctx context.Context, p string, progress JobProgress) (map[string]any, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Hour)
	defer cancel()
	fail := func(err error) (map[string]any, error) {
		log.Printf("[everywhere] preparing %s for casting: %v", p, err)
		return nil, err
	}
	release, ok := s.work.Take(ctx)
	if !ok {
		return fail(errors.New("The NAS was busy."))
	}
	defer release()
	// Wanted now: if the nightly job has this film in hand, it lets go (and tries the rest another night).
	nightlyMu.Lock()
	if nightlyPath == p && nightlyStop != nil {
		log.Printf("[everywhere] %s wanted now: the nightly job lets go of it", p)
		nightlyStop()
	}
	nightlyMu.Unlock()
	time.Sleep(2 * time.Second) // its ffmpeg ends and its half-written copy is cleared
	end := s.convStart(p)
	np, err := s.convert(ctx, p, convertOpts{progress: func(f float64) {
		progress(f, 0)
		s.convDone(f)
	}})
	end()
	if err != nil {
		return fail(err)
	}
	return map[string]any{"new": np}, nil
}

// Subtitles: each film or episode is paired with the subtitle files that came with it, next to it or in a Subs
// folder, or that the NAS fetched for it. English comes first. The phone's player gets them as WebVTT; VLC, on the
// phone and on the TV, is handed the best one.

type subtitle struct {
	Path  string `json:"path"`
	Lang  string `json:"lang"`
	Label string `json:"label"`
	HI    bool   `json:"hi,omitempty"` // for the hard of hearing (SDH)
	// Stream: a track inside the video (Path is then the video's), served as text by /api/subtitle.vtt.
	Stream *int `json:"stream,omitempty"`
}

var subtitleExts = map[string]bool{".srt": true, ".vtt": true}

var (
	reWords   = regexp.MustCompile(`[A-Za-z]+`)
	reHI      = regexp.MustCompile(`(?i)\b(sdh|hi|cc)\b`)
	reVariant = regexp.MustCompile(`(?i)^(latin american|european|brazilian|canadian|simplified|traditional|mandarin, traditional|mandarin, simplified|cantonese)\b`)
)

// describeSubtitle reads a subtitle's language from its name: "eng.srt", "2_English.srt", "SDH.eng.HI.srt", "Film.en.srt".
func describeSubtitle(name string) (code, label string, hi bool) {
	base := strings.TrimSuffix(name, path.Ext(name))
	words := reWords.FindAllString(base, -1)
	// The language is usually last ("Film.en"), so read from the end.
	for i := len(words) - 1; i >= 0; i-- {
		w := strings.ToLower(words[i])
		if w == "hi" && i == len(words)-1 && len(words) > 1 {
			continue // "eng.HI": the HI means hard of hearing
		}
		if c, name, ok := Of(w); ok {
			code, label = c, name
			break
		}
	}
	hi = reHI.MatchString(strings.NewReplacer(".", " ", "_", " ", "-", " ").Replace(base)) && !(len(words) == 1 && strings.EqualFold(words[0], "hi"))
	if code == "" {
		code, label = "und", "Subtitles"
	}
	if v := reVariant.FindString(base); v != "" {
		label += " (" + v + ")"
	}
	if hi {
		label += " (SDH)"
	}
	return code, label, hi
}

// subtitlesFor lists the subtitles that go with a video, best first.
func subtitlesFor(root *os.Root, video string) []subtitle {
	dir := path.Dir(video)
	base := strings.TrimSuffix(path.Base(video), path.Ext(video))
	entries := func(d string) []os.DirEntry {
		f, err := OpenRead(root, d)
		if err != nil {
			return nil
		}
		defer f.Close()
		list, _ := f.ReadDir(-1)
		return list
	}
	here := entries(dir)
	videos := 0
	for _, e := range here {
		if e.IsDir() || !IsVideo(e.Name()) {
			continue
		}
		if info, err := e.Info(); err == nil && !IsSample(e.Name(), info.Size()) {
			videos++
		}
	}
	// A folder holding just this film: its subtitles are its own, whatever they're called.
	alone := videos <= 1
	var out []subtitle
	add := func(p, name string) {
		code, label, hi := describeSubtitle(name)
		out = append(out, subtitle{Path: p, Lang: code, Label: label, HI: hi})
	}
	for _, e := range here {
		n := e.Name()
		if e.IsDir() {
			if l := strings.ToLower(n); l == "subs" || l == "subtitles" || l == "sub" {
				for _, s := range entries(dir + "/" + n) {
					switch {
					case !s.IsDir() && subtitleExts[strings.ToLower(path.Ext(s.Name()))] && alone:
						add(dir+"/"+n+"/"+s.Name(), s.Name())
					case s.IsDir() && s.Name() == base: // series packs: Subs/<episode>/2_English.srt
						for _, t := range entries(dir + "/" + n + "/" + s.Name()) {
							if !t.IsDir() && subtitleExts[strings.ToLower(path.Ext(t.Name()))] {
								add(dir+"/"+n+"/"+s.Name()+"/"+t.Name(), t.Name())
							}
						}
					}
				}
			}
			continue
		}
		if !subtitleExts[strings.ToLower(path.Ext(n))] {
			continue
		}
		stem := strings.TrimSuffix(n, path.Ext(n))
		switch {
		case stem == base:
			code, label, hi := describeSubtitle(n)
			if code == "und" { // "Film.srt", named after the film: almost always in the language wanted first
				code = preferredLang()
				if _, name, ok := Of(code); ok {
					label = name
				}
			}
			out = append(out, subtitle{Path: dir + "/" + n, Lang: code, Label: label, HI: hi})
		case strings.HasPrefix(stem, base+".") || alone:
			add(dir+"/"+n, strings.TrimPrefix(n, base))
		}
	}
	rank := func(s subtitle) int {
		for i, l := range preferredLangs() {
			if s.Lang == l {
				return i
			}
		}
		return len(preferredLangs())
	}
	sort.SliceStable(out, func(i, j int) bool {
		if rank(out[i]) != rank(out[j]) {
			return rank(out[i]) < rank(out[j])
		}
		if out[i].HI != out[j].HI {
			return !out[i].HI
		}
		if out[i].Label != out[j].Label {
			return out[i].Label < out[j].Label
		}
		return out[i].Path < out[j].Path // the same on every disk: folders list in a different order on Linux and macOS
	})
	return out
}

func (s *server) handleSubtitles(w http.ResponseWriter, r *http.Request) error {
	p, err := safePath(r.URL.Query().Get("path"))
	if err != nil {
		return err
	}
	if !IsVideo(p) {
		return httpError{Code: http.StatusBadRequest, Msg: "Subtitles go with videos."}
	}
	WriteJSON(w, map[string]any{"subs": s.subsList(r.Context(), p)})
	return nil
}

// subsList is every subtitle a video has: the files beside it, then those inside it in languages no file has.
func (s *server) subsList(ctx context.Context, p string) []subtitle {
	subs := subtitlesFor(s.root, p)
	if subs == nil {
		subs = []subtitle{}
	}
	if st, err := s.root.Stat(p); err == nil {
		have := map[string]bool{}
		for _, x := range subs {
			have[x.Lang+strconv.FormatBool(x.HI)] = true
		}
		for _, t := range s.insideTracks(ctx, p, st) {
			if have[t.Lang+strconv.FormatBool(t.HI)] {
				continue
			}
			i := t.Index
			subs = append(subs, subtitle{Path: p, Lang: t.Lang, Label: t.Label, HI: t.HI, Stream: &i})
		}
	}
	return subs
}

var reSRTTime = regexp.MustCompile(`(\d\d:\d\d:\d\d),(\d\d\d)`)

// srtToVTT turns SubRip into WebVTT, which browsers play: a header, and dots for commas in the times.
func srtToVTT(b []byte) []byte {
	b = bytes.TrimPrefix(b, []byte("\xef\xbb\xbf"))
	b = bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n"))
	if bytes.HasPrefix(b, []byte("WEBVTT")) {
		return b
	}
	return append([]byte("WEBVTT\n\n"), reSRTTime.ReplaceAll(b, []byte("$1.$2"))...)
}

func (s *server) handleSubtitleVTT(w http.ResponseWriter, r *http.Request) error {
	p, err := safePath(r.URL.Query().Get("path"))
	if err != nil {
		return err
	}
	// A track inside a video: pulled out (once) and served the same way.
	if v := r.URL.Query().Get("stream"); v != "" {
		index, err := strconv.Atoi(v)
		if err != nil || index < 0 || !IsVideo(p) {
			return httpError{Code: http.StatusBadRequest, Msg: "That isn't a subtitle track."}
		}
		b, err := s.insideVTT(r.Context(), p, index, false)
		if err != nil {
			return httpError{Code: http.StatusBadGateway, Msg: err.Error()}
		}
		w.Header().Set("Content-Type", "text/vtt; charset=utf-8")
		w.Header().Set("Cache-Control", "private, max-age=3600")
		_, _ = w.Write(srtToVTT(b))
		return nil
	}
	if !subtitleExts[strings.ToLower(path.Ext(p))] {
		return httpError{Code: http.StatusBadRequest, Msg: "That isn't a subtitle file."}
	}
	f, err := OpenRead(s.root, p)
	if err != nil {
		return err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 8<<20))
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "text/vtt; charset=utf-8")
	w.Header().Set("Cache-Control", "private, max-age=3600")
	_, _ = w.Write(srtToVTT(b))
	return nil
}

// handleSubtitlesFetch asks for one film's or episode's subtitles: the health check, which may go online, fetches
// them within seconds and saves them beside the video. GET says whether they've come, or why not.
// subsStage is where a video's subtitles are, as one word and, for a problem, why:
//   - none: none, and none asked for
//   - asked: being fetched (asked for, by someone or by a finished download, and not yet answered)
//   - missing: asked for, but none to be had (or a problem fetching), with the reason
//   - fetched: a subtitle file is here, waiting to go inside the video
//   - inside: inside the video, put there by Vault (or, with "release" as the why, carried by the release itself)
//   - alongside: they couldn't go inside this file; players load the file next to it
func (s *server) subsStage(p string, records map[string]muxRecord, results map[string]subsOutcome) (string, string) {
	st, err := s.root.Stat(p)
	if err != nil {
		return "none", ""
	}
	if hasInside(s.formatFor(context.Background(), p, st), preferredLang()) {
		if text := muxable(subtitlesFor(s.root, p)); len(text) > 0 {
			if rec, ok := records[p]; ok && rec.Error == "" && rec.Subs != s.subsKey(text) {
				return "fetched", "" // new subtitle files since, still to go in
			}
			if rec, ok := records[p]; ok && rec.Error == "" {
				return "inside", "" // Vault put them there
			}
		}
		return "inside", "release"
	}
	if text := muxable(subtitlesFor(s.root, p)); len(text) > 0 {
		rec, seen := records[p]
		switch {
		case seen && rec.Error == "" && rec.Subs == s.subsKey(text):
			return "inside", ""
		case seen && rec.Error != "" && rec.Tries >= muxMaxTries:
			return "alongside", ""
		default:
			return "fetched", ""
		}
	}
	sum := sha1.Sum([]byte(p))
	name := hex.EncodeToString(sum[:8]) + ".json"
	for _, dir := range []string{subsWantDir, subsAutoDir} {
		if _, err := os.Stat(filepath.Join(s.cfg.state, dir, name)); err == nil {
			return "asked", ""
		}
	}
	if res, ok := results[p]; ok && res.Error != "" && time.Now().Unix()-res.At < 86400 {
		return "missing", res.Error
	}
	return "none", ""
}

// handleSubtitlesState answers, for each video asked about, where its subtitles are.
func (s *server) handleSubtitlesState(w http.ResponseWriter, r *http.Request) error {
	records := map[string]muxRecord{}
	if !s.cfg.member {
		records = s.loadMux()
	}
	results := map[string]subsOutcome{}
	ReadJSONFile(filepath.Join(s.cfg.state, subsResultsFile), &results)
	out := map[string]map[string]string{}
	for i, q := range r.URL.Query()["path"] {
		if i >= 60 {
			break
		}
		p, err := s.libraryFile(q)
		if err != nil {
			continue
		}
		stage, why := s.subsStage(p, records, results)
		out[p] = map[string]string{"stage": stage, "why": why}
	}
	WriteJSON(w, map[string]any{"states": out})
	return nil
}

func (s *server) handleSubtitlesFetch(w http.ResponseWriter, r *http.Request) error {
	if r.Method == http.MethodGet {
		p, err := s.libraryFile(r.URL.Query().Get("path"))
		if err != nil {
			return err
		}
		var results map[string]subsOutcome
		ReadJSONFile(filepath.Join(s.cfg.state, subsResultsFile), &results)
		subs := subtitlesFor(s.root, p)
		if subs == nil {
			subs = []subtitle{}
		}
		out := map[string]any{"subs": subs}
		if res, ok := results[p]; ok {
			out["result"] = res
		}
		WriteJSON(w, out)
		return nil
	}
	var req struct{ Path string }
	if err := ReadJSON(r, &req); err != nil {
		return err
	}
	p, err := s.libraryFile(req.Path)
	if err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(s.cfg.state, subsConfigFile)); err != nil {
		return httpError{Code: http.StatusBadRequest, Msg: "Subtitles aren't set up: the NAS owner can add OpenSubtitles in Services."}
	}
	dir := filepath.Join(s.cfg.state, subsWantDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	sum := sha1.Sum([]byte(p))
	if err := WriteJSONFile(filepath.Join(dir, hex.EncodeToString(sum[:8])+".json"), map[string]string{"path": p}, 0o644); err != nil {
		return err
	}
	WriteJSON(w, map[string]int64{"requested": time.Now().Unix()})
	return nil
}

// queueSubtitles asks for subtitles for a finished download's videos, unasked, if subtitles are set up: each joins
// the queue the health check works through, a couple of minutes on, once the files have settled.
func (s *server) queueSubtitles(dir string, files []string) {
	if _, err := os.Stat(filepath.Join(s.cfg.state, subsConfigFile)); err != nil {
		return
	}
	rel, err := filepath.Rel(s.cfg.root, dir)
	if err != nil || strings.HasPrefix(rel, "..") {
		return
	}
	queue := filepath.Join(s.cfg.state, subsAutoDir)
	if err := os.MkdirAll(queue, 0o755); err != nil {
		return
	}
	for _, f := range files {
		name := filepath.ToSlash(f)
		if !IsVideo(name) {
			continue
		}
		p := path.Join(filepath.ToSlash(rel), name)
		// Releases that already carry English subtitles inside need none fetched.
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		f := readFormat(ctx, filepath.Join(s.cfg.root, p))
		cancel()
		if hasInside(f, preferredLang()) {
			continue
		}
		sum := sha1.Sum([]byte(p))
		_ = WriteJSONFile(filepath.Join(queue, hex.EncodeToString(sum[:8])+".json"), subsAuto{Path: p, Due: time.Now().Add(2 * time.Minute).Unix()}, 0o644)
	}
}

// Fetching subtitles a film or episode lacks, from OpenSubtitles, in the root health check (the one part of the NAS
// allowed online). It runs when asked: Vault leaves a note per video (Get subtitles on its page), or one for a check of
// everything (Check now under Services), and the next health check picks it up. Each finished download is asked for
// too, on its own: those notes wait in a queue, and stay there past a day whose free downloads are used up.
// Each video is matched by OpenSubtitles' file hash, so the subtitles fit that exact release, or failing that by its
// title and year. Saved as "<video name>.<lang>.srt" next to it, where Vault, VLC and the TV find it.

const (
	subsConfigFile  = "opensubtitles.json"
	subsStateFile   = "subs-fetch.json"
	subsWantDir     = "subs-want"         // one file per video someone asked subtitles for, written by Vault
	subsResultsFile = "subs-results.json" // what came of each ask, for Vault to show
	subsAutoDir     = "subs-auto"         // one file per video of a finished download, fetched for unasked
)

// subsAuto is a finished download's video waiting for its subtitles: when to try next, and how often it has.
type subsAuto struct {
	Path  string `json:"path"`
	Due   int64  `json:"due"`
	Tries int    `json:"tries"`
}

type subsConfig struct {
	APIKey    string   `json:"apiKey"`
	Username  string   `json:"username"`
	Password  string   `json:"password"`
	Languages []string `json:"languages"` // e.g. ["en"]
	APIURL    string   `json:"apiURL,omitempty"`
}

type subsState struct {
	Token   string `json:"token,omitempty"`
	BaseURL string `json:"baseURL,omitempty"`
	TokenAt int64  `json:"tokenAt,omitempty"`
}

// openSubtitlesHash is the file's size plus the 64-bit little-endian words of its first and last 64 KB, summed.
func openSubtitlesHash(f io.ReaderAt, size int64) (string, error) {
	const chunk = 64 << 10
	if size < chunk {
		return "", errors.New("too small to hash")
	}
	sum := uint64(size)
	buf := make([]byte, chunk)
	for _, off := range []int64{0, size - chunk} {
		if _, err := f.ReadAt(buf, off); err != nil && !errors.Is(err, io.EOF) {
			return "", err
		}
		for i := 0; i < chunk; i += 8 {
			sum += binary.LittleEndian.Uint64(buf[i:])
		}
	}
	return fmt.Sprintf("%016x", sum), nil
}

type subsClient struct {
	cfg   subsConfig
	state *subsState
	http  *http.Client
}

func (c *subsClient) call(method, p string, body any, out any, auth bool) error {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	// The address the owner set, else the one the service gave at sign-in, else its usual one.
	base := "https://api.opensubtitles.com/api/v1"
	if c.cfg.APIURL != "" {
		base = strings.TrimSuffix(c.cfg.APIURL, "/")
	} else if c.state.BaseURL != "" {
		base = "https://" + c.state.BaseURL + "/api/v1"
	}
	req, err := http.NewRequest(method, base+p, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Api-Key", c.cfg.APIKey)
	req.Header.Set("User-Agent", "V-alt v1")
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if auth && c.state.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.state.Token)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 || !strings.Contains(res.Header.Get("Content-Type"), "json") {
		b, _ := io.ReadAll(io.LimitReader(res.Body, 300))
		return fmt.Errorf("opensubtitles %s %s: %d %s", method, p, res.StatusCode, strings.TrimSpace(string(b)))
	}
	return json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(out)
}

// login keeps a token for a day; downloads need one.
func (c *subsClient) login(now time.Time) error {
	if c.state.Token != "" && now.Unix()-c.state.TokenAt < 20*3600 {
		return nil
	}
	if c.cfg.Username == "" {
		return nil
	}
	var res struct {
		Token   string `json:"token"`
		BaseURL string `json:"base_url"`
	}
	if err := c.call("POST", "/login", map[string]string{"username": c.cfg.Username, "password": c.cfg.Password}, &res, false); err != nil {
		return err
	}
	c.state.Token, c.state.BaseURL, c.state.TokenAt = res.Token, res.BaseURL, now.Unix()
	return nil
}

type subsResult struct {
	Attributes struct {
		HearingImpaired bool `json:"hearing_impaired"`
		HashMatch       bool `json:"moviehash_match"`
		Files           []struct {
			FileID int `json:"file_id"`
		} `json:"files"`
	} `json:"attributes"`
}

// find picks the subtitles for a video: a file-hash match first, then a title match; not for the hard of hearing
// when there's a choice.
func (c *subsClient) find(hash, title, year, lang string, tv bool, season, episode int) (int, error) {
	pick := func(list []subsResult, needHash bool) int {
		for _, wantHI := range []bool{false, true} {
			for _, r := range list {
				if (needHash && !r.Attributes.HashMatch) || r.Attributes.HearingImpaired != wantHI || len(r.Attributes.Files) == 0 {
					continue
				}
				return r.Attributes.Files[0].FileID
			}
		}
		return 0
	}
	var res struct {
		Data []subsResult `json:"data"`
	}
	// The API wants lowercase values; anything else gets a redirect page rather than results.
	q := url.Values{"moviehash": {strings.ToLower(hash)}, "languages": {lang}}
	if err := c.call("GET", "/subtitles?"+q.Encode(), nil, &res, false); err != nil {
		return 0, err
	}
	if id := pick(res.Data, true); id != 0 {
		return id, nil
	}
	q = url.Values{"query": {strings.ToLower(title)}, "languages": {lang}, "order_by": {"download_count"}}
	if tv && season > 0 {
		q.Set("type", "episode")
		q.Set("season_number", fmt.Sprint(season))
		q.Set("episode_number", fmt.Sprint(episode))
	} else {
		q.Set("type", "movie")
		if year != "" {
			q.Set("year", year)
		}
	}
	res.Data = nil
	if err := c.call("GET", "/subtitles?"+q.Encode(), nil, &res, false); err != nil {
		return 0, err
	}
	return pick(res.Data, false), nil
}

// download fetches a subtitle file's text, and says how many downloads are left today.
func (c *subsClient) download(fileID int) ([]byte, int, error) {
	var res struct {
		Link      string `json:"link"`
		Remaining int    `json:"remaining"`
	}
	if err := c.call("POST", "/download", map[string]int{"file_id": fileID}, &res, true); err != nil {
		return nil, 0, err
	}
	u, err := url.Parse(res.Link)
	if err != nil || (u.Scheme != "https" && c.cfg.APIURL == "") {
		return nil, 0, errors.New("opensubtitles: an unexpected download link")
	}
	r, err := c.http.Get(res.Link)
	if err != nil {
		return nil, 0, err
	}
	defer r.Body.Close()
	b, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	return b, res.Remaining, err
}

// fetchSubtitles runs from the health check, only when asked: the subtitles pill on a film or episode asks for that
// one video's, and the Services panel's "Check now" checks the account. Subtitles are small and seldom wanted, so
// nothing is fetched ahead of time and the drive is never woken for them. What happened is written for Vault to show.
func fetchSubtitles(state, mount string, now time.Time) {
	// Which subtitles a film has already (a file named just after it counts as the first language) follows the
	// owner's choice, as in V-alt itself.
	useLanguagesOf(state)
	nowFile := filepath.Join(state, subsNowFile)
	_, err := os.Stat(nowFile)
	forced := err == nil
	if forced {
		_ = os.Remove(nowFile)
	}
	wantDir := filepath.Join(state, subsWantDir)
	wants, _ := os.ReadDir(wantDir)
	// Finished downloads whose turn has come.
	autoDir := filepath.Join(state, subsAutoDir)
	autoFiles, _ := os.ReadDir(autoDir)
	autos := map[string]subsAuto{}
	autoFile := map[string]string{}
	for _, e := range autoFiles {
		var a subsAuto
		if b, err := os.ReadFile(filepath.Join(autoDir, e.Name())); err != nil || json.Unmarshal(b, &a) != nil {
			_ = os.Remove(filepath.Join(autoDir, e.Name()))
			continue
		}
		if a.Due <= now.Unix() {
			autos[a.Path], autoFile[a.Path] = a, e.Name()
		}
	}
	if !forced && len(wants) == 0 && len(autos) == 0 {
		return
	}
	// The asks are used up whatever happens, so a bad one can't keep the health check running.
	var paths []string
	for _, e := range wants {
		var req struct{ Path string }
		if ReadJSONFile(filepath.Join(wantDir, e.Name()), &req) {
			if p, err := safePath(req.Path); err == nil && Kind(p) != "" && IsVideo(p) && !slices.Contains(paths, p) {
				paths = append(paths, p)
			}
		}
		_ = os.Remove(filepath.Join(wantDir, e.Name()))
	}
	for p := range autos {
		if q, err := safePath(p); err == nil && Kind(q) != "" && IsVideo(q) && !slices.Contains(paths, q) {
			paths = append(paths, q)
		}
	}
	var status subsStatus
	ReadJSONFile(filepath.Join(state, subsStatusFile), &status)
	status.At, status.Error, status.Saved = now.Unix(), "", nil
	results := map[string]subsOutcome{}
	ReadJSONFile(filepath.Join(state, subsResultsFile), &results)
	for p, r := range results {
		if now.Unix()-r.At > 86400 {
			delete(results, p)
		}
	}
	// What each finished download's turn came to: done, or tried again later (tomorrow, once the day's free downloads
	// are used up; in a few minutes if it was still being moved), up to a point.
	defer func() {
		for p, a := range autos {
			name := filepath.Join(autoDir, autoFile[p])
			res, ran := results[p]
			if !ran || res.At != now.Unix() {
				continue
			}
			a.Tries++
			switch {
			case res.Error == "", strings.Contains(res.Error, "has none"), strings.Contains(res.Error, "aren't set up"):
				_ = os.Remove(name)
				continue
			case strings.Contains(res.Error, "used up"):
				a.Due = now.Add(6 * time.Hour).Unix()
			case strings.Contains(res.Error, "isn't there") && a.Tries < 6:
				a.Due = now.Add(10 * time.Minute).Unix()
			case a.Tries < 4:
				a.Due = now.Add(time.Hour).Unix()
			default:
				_ = os.Remove(name)
				continue
			}
			_ = WriteJSONFile(name, a, 0o644)
		}
	}()
	fail := func(msg string) {
		status.Error = msg
		for _, p := range paths {
			results[p] = subsOutcome{At: now.Unix(), Error: msg}
		}
	}
	defer func() {
		_ = WriteJSONFile(filepath.Join(state, subsStatusFile), status, 0o644)
		_ = WriteJSONFile(filepath.Join(state, subsResultsFile), results, 0o644)
	}()
	b, err := os.ReadFile(filepath.Join(state, subsConfigFile))
	var cfg subsConfig
	if err != nil || json.Unmarshal(b, &cfg) != nil || cfg.APIKey == "" {
		fail("Subtitles aren't set up: the NAS owner can add OpenSubtitles in Services.")
		return
	}
	if len(cfg.Languages) == 0 {
		cfg.Languages = Default
	}
	var st subsState
	ReadJSONFile(filepath.Join(state, subsStateFile), &st)
	defer func() {
		_ = WriteJSONFile(filepath.Join(state, subsStateFile), st, 0o600)
	}()
	c := &subsClient{cfg: cfg, state: &st, http: &http.Client{Timeout: 30 * time.Second}}
	if forced && cfg.Username != "" {
		st.Token = "" // a fresh login, to check it
		ok := c.login(now) == nil
		status.LoginOK = &ok
		if !ok {
			fail("OpenSubtitles didn't accept that username and password.")
			return
		}
	}
	if len(paths) == 0 {
		return
	}
	root, err := os.OpenRoot(mount)
	if err != nil {
		fail("The drive isn't available.")
		return
	}
	defer root.Close()
	lang := cfg.Languages[0]
	for _, p := range paths {
		res := subsOutcome{At: now.Unix()}
		info, err := root.Stat(p)
		switch {
		case err != nil:
			res.Error = "That video isn't there any more."
		case slices.ContainsFunc(subtitlesFor(root, p), func(s subtitle) bool { return s.Lang == lang }):
			// already there
		case hasInside(readFormat(context.Background(), filepath.Join(mount, p)), lang):
			// the release carries them inside the file already: films and episodes alike
		default:
			remaining, err := c.fetchOne(root, p, info.Size(), lang, Kind(p), now)
			if remaining >= 0 {
				status.Remaining = &remaining
			}
			switch {
			case err == nil:
				status.Saved = append(status.Saved, p)
			case strings.Contains(err.Error(), ": 401") || strings.Contains(err.Error(), ": 403"):
				res.Error = "OpenSubtitles refused the API key or login."
			case strings.Contains(err.Error(), ": 406") || remaining == 0:
				res.Error = "Today's OpenSubtitles downloads are used up. Try again tomorrow."
			case err.Error() == "none found":
				res.Error = "OpenSubtitles has none for this one yet."
			default:
				log.Printf("[fetchSubtitles] subtitles for %s: %v", p, err)
				res.Error = "OpenSubtitles didn't answer. Try again in a bit."
			}
		}
		results[p] = res
	}
}

type subsOutcome struct {
	At    int64  `json:"at"`
	Error string `json:"error,omitempty"`
}

func (c *subsClient) fetchOne(root *os.Root, p string, size int64, lang, kind string, now time.Time) (int, error) {
	f, err := OpenRead(root, p)
	if err != nil {
		return -1, err
	}
	hash, err := openSubtitlesHash(f, size)
	f.Close()
	if err != nil {
		return -1, err
	}
	title, year, season, episode := ParseTitle(path.Base(p))
	if kind == "tv" {
		if parts := strings.Split(p, "/"); len(parts) >= 3 {
			if show, _, _, _ := ParseTitle(parts[1]); show != "" {
				title = show
			}
		}
	}
	id, err := c.find(hash, title, year, lang, kind == "tv", season, episode)
	if err != nil {
		return -1, err
	}
	if id == 0 {
		return -1, errors.New("none found")
	}
	if err := c.login(now); err != nil {
		return -1, err
	}
	text, remaining, err := c.download(id)
	if err != nil {
		return -1, err
	}
	if len(text) < 20 {
		return remaining, errors.New("an empty subtitle file")
	}
	dest := strings.TrimSuffix(p, path.Ext(p)) + "." + lang + ".srt"
	out, err := OpenFile(root, dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return remaining, err
	}
	_, err = out.Write(text)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	// The file belongs to whoever owns the video's folder (Vault's user), not to root.
	if dirInfo, e := root.Stat(path.Dir(p)); e == nil {
		if sys, ok := dirInfo.Sys().(*syscall.Stat_t); ok {
			_ = root.Chown(dest, int(sys.Uid), int(sys.Gid))
		}
	}
	log.Printf("[subtitles] saved %s (%d downloads left today)", dest, remaining)
	return remaining, err
}

// Subtitles inside a video, as text: the player draws them itself, so their size and colour are the viewer's
// choice on every device (a browser left to draw a file's own subtitles uses its own look, or can't read them at
// all). Each track is pulled out once, kept in the state folder, and served like a subtitle file. Pictures of
// subtitles (Blu-ray's PGS) aren't text, and stay in the file for players that read them.

type insideTrack struct {
	Index int
	Lang  string // as a two-letter code where known ("en"), "und" otherwise
	Label string
	HI    bool
}

// insideText lists a video's text subtitles, one per language and kind (the first of each), Vault's own tracks
// included: they're what was put in from files that may since have gone.
func insideText(ctx context.Context, file string) ([]insideTrack, error) {
	pr, err := probe(ctx, file)
	if err != nil {
		return nil, err
	}
	var out []insideTrack
	seen := map[string]bool{}
	for _, st := range pr.Streams {
		if st.CodecType != "subtitle" || !TextSubtitle(st.CodecName) {
			continue
		}
		code, label := "und", "Subtitles"
		if c, name, ok := Of(st.Tags["language"]); ok {
			code, label = c, name
		}
		title := strings.TrimSuffix(st.Title(), muxSuffix)
		hi := reHI.MatchString(title)
		if hi {
			label += " (SDH)"
		}
		key := code + strconv.FormatBool(hi)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, insideTrack{Index: st.Index, Lang: code, Label: label, HI: hi})
	}
	return out, nil
}

// insideTracks remembers each video's list for as long as the video is unchanged: reading it takes a moment.
func (s *server) insideTracks(ctx context.Context, p string, st fs.FileInfo) []insideTrack {
	key := fmt.Sprintf("%s|%d|%d", p, st.Size(), st.ModTime().Unix())
	if v, ok := s.inside.Load(key); ok {
		return v.([]insideTrack)
	}
	list, err := insideText(ctx, filepath.Join(s.cfg.root, p))
	if err != nil {
		return nil
	}
	s.inside.Store(key, list)
	return list
}

func (s *server) insideCache(p string, st fs.FileInfo, index int) string {
	return insideCacheFile(s.cfg.state, p, st, index)
}

// insideCacheFile is where a track pulled out of a video is kept; the share-link server reads it there too.
func insideCacheFile(state, p string, st fs.FileInfo, index int) string {
	h := sha1.Sum([]byte(fmt.Sprintf("%s|%d|%d|%d", p, st.Size(), st.ModTime().Unix(), index)))
	return filepath.Join(state, "subcache", hex.EncodeToString(h[:10])+".vtt")
}

// insidePulls keeps two asking for the same track from reading the whole file twice at once: one lock per track,
// from a fixed set, so it doesn't grow with every film ever played (two tracks may share one, and wait their turn).
var insidePulls [64]sync.Mutex

// insideVTT is one subtitle track out of a video, as WebVTT, from the cache or pulled out now. slow reads the file
// no faster than a few times playing speed, for the background, so the drive isn't flat out for long.
func (s *server) insideVTT(ctx context.Context, p string, index int, slow bool) ([]byte, error) {
	st, err := s.root.Stat(p)
	if err != nil {
		return nil, err
	}
	cache := s.insideCache(p, st, index)
	if b, err := os.ReadFile(cache); err == nil {
		return b, nil
	}
	// One pull at a time per cache file (by its name's hash), so two viewers don't both run ffmpeg for it.
	h := fnv.New32a()
	_, _ = h.Write([]byte(cache))
	m := &insidePulls[h.Sum32()%uint32(len(insidePulls))]
	m.Lock()
	defer m.Unlock()
	if b, err := os.ReadFile(cache); err == nil {
		return b, nil
	}
	args := []string{"ffmpeg", "-nostdin", "-v", "error"}
	if slow {
		args = append(args, "-readrate", "6")
	}
	args = append(args, "-i", filepath.Join(s.cfg.root, p), "-map", fmt.Sprintf("0:%d", index), "-f", "webvtt", "-")
	cmd := Command(Idle, args...)
	b, err := exec.CommandContext(ctx, cmd[0], cmd[1:]...).Output()
	if err != nil {
		return nil, fmt.Errorf("couldn't read the subtitles inside the video: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(cache), 0o755); err == nil {
		_ = WriteFileAtomic(cache, b, 0o644)
	}
	return b, nil
}

// warmInside pulls out, in the background, the first text subtitle track (English first) of one video that has
// one and hasn't had it pulled out yet, so playing it needn't wait. It says whether it did one.
func (s *server) warmInside(ctx context.Context) bool {
	now := time.Now()
	for _, it := range s.library() {
		if it.Kind != "video" || Kind(it.Path) == "" || now.Sub(time.Unix(it.MTime, 0)) < 10*time.Minute {
			continue
		}
		st, err := s.root.Stat(it.Path)
		if err != nil {
			continue
		}
		tracks := s.insideTracks(ctx, it.Path, st)
		if len(tracks) == 0 {
			continue
		}
		t := tracks[0]
		for _, x := range tracks {
			if x.Lang == preferredLang() && !x.HI {
				t = x
				break
			}
		}
		if _, err := os.Stat(s.insideCache(it.Path, st, t.Index)); err == nil {
			continue
		}
		release, ok := s.work.Take(ctx)
		if !ok {
			return false
		}
		_, err = s.insideVTT(ctx, it.Path, t.Index, true)
		release()
		return err == nil
	}
	return false
}

// Add-ons: parts of Vault that are off until the owner turns them on.
//
// Downloads: finding films and series and downloading them. Vault ships no sources and hosts nothing; it's a client
// for services the owner runs and sets up themselves (a Torznab search service and a download client), like any
// other front end for them. Off, every one of its requests is refused and the app shows none of it.
//
// GetEverywhere: with Downloads on, Get is on every film and series page, not only on titles someone searched for.
// Off by default, so out of the box nothing suggests downloading what it shows.

const addonsFile = "addons.json"

type addons struct {
	Downloads     bool `json:"downloads"`
	GetEverywhere bool `json:"getEverywhere"`
}

// addonsOf reads which add-ons are on. Each is off until the owner turns it on in Services: a search service set up
// by hand doesn't count as a choice.
func addonsOf(state string) addons {
	var a addons
	ReadJSONFile(filepath.Join(state, addonsFile), &a)
	return a
}

func (s *server) handleAddons(w http.ResponseWriter, r *http.Request) error {
	WriteJSON(w, addonsOf(s.cfg.state))
	return nil
}

func (s *server) handleAddonsSet(w http.ResponseWriter, r *http.Request) error {
	var req struct{ Downloads, GetEverywhere *bool }
	if err := ReadJSON(r, &req); err != nil {
		return err
	}
	a := addonsOf(s.cfg.state)
	if req.Downloads != nil {
		a.Downloads = *req.Downloads
	}
	if req.GetEverywhere != nil {
		a.GetEverywhere = *req.GetEverywhere
	}
	if err := WriteJSONFile(filepath.Join(s.cfg.state, addonsFile), a, 0o644); err != nil {
		return err
	}
	log.Printf("[addons] downloads %v, get everywhere %v", a.Downloads, a.GetEverywhere)
	WriteJSON(w, a)
	return nil
}

// ---- The add-on, running beside Vault ----

// downloadsAddr is where the Downloads add-on listens, on this machine.
var downloadsAddr = DownloadsAddr

// toDownloads passes a request to the Downloads add-on.
func (s *server) toDownloads() http.Handler {
	p := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: downloadsAddr})
	p.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		WriteJSONStatus(w, http.StatusServiceUnavailable, map[string]string{"error": "The Downloads add-on isn't running."})
	}
	return p
}

// internal answers what add-ons tell Vault, on this machine, with the shared secret: the library changed, new
// notifications, subtitles to fetch for a download. It says whether the request was one of these.
func (s *server) internal(w http.ResponseWriter, r *http.Request) bool {
	if !strings.HasPrefix(r.URL.Path, "/internal/") {
		return false
	}
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	if r.Method != http.MethodPost || s.cfg.member || !net.ParseIP(host).IsLoopback() || r.Header.Get("Tailscale-User-Login") != "" ||
		!Verify(r, s.cfg.state) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return true
	}
	switch r.URL.Path {
	case "/internal/changed":
		s.changed()
	case "/internal/notices":
		var req struct {
			Items []notice
			Push  []map[string]string
		}
		if ReadJSON(r, &req) == nil {
			s.addNotices(req.Items, req.Push)
		}
	case "/internal/subtitles":
		var req struct {
			Dir   string
			Files []string
		}
		if ReadJSON(r, &req) == nil {
			s.queueSubtitles(req.Dir, req.Files)
		}
	default:
		http.NotFound(w, r)
		return true
	}
	w.WriteHeader(http.StatusNoContent)
	return true
}

// downloadsState is "ok", "off" (turned off, or not set up) or "broken" (set up, but not answering).
func (s *server) downloadsState() string {
	if !addonsOf(s.cfg.state).Downloads {
		return "off"
	}
	res, err := (&http.Client{Timeout: 5 * time.Second}).Get("http://" + downloadsAddr + "/api/torrents")
	if err != nil {
		return "broken"
	}
	res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
		return "ok"
	case http.StatusServiceUnavailable:
		return "off"
	}
	return "broken"
}

// This part (addon) is what V-alt and its add-ons share to talk to each other on the Pi: the secret that proves a
// request comes from one of them, telling V-alt something, and the notices an add-on can add.
//
// An add-on is a separate program beside V-alt (the Downloads add-on is one). V-alt passes it the requests for its
// routes once they have passed every check; the add-on tells V-alt things by POSTing to V-alt's /internal/ routes
// on this machine.
// Header carries the secret on every request between V-alt and an add-on.
const Header = "X-Vault-Addon"

const tokenFile = "addon-token" // in V-alt's state folder, readable only by V-alt and its add-ons

// Token is the shared secret, or "" if V-alt hasn't made one yet.
func Token(state string) string {
	b, _ := os.ReadFile(filepath.Join(state, tokenFile))
	return strings.TrimSpace(string(b))
}

// MakeToken is the shared secret, made the first time it's asked for. Only V-alt makes it.
func MakeToken(state string) string {
	if t := Token(state); len(t) >= 32 {
		return t
	}
	t := RandomID() + RandomID() + RandomID() + RandomID()
	_ = WriteFileAtomic(filepath.Join(state, tokenFile), []byte(t), 0o600)
	return t
}

// Verify says whether a request carries the shared secret. With no secret yet, nothing passes.
func Verify(r *http.Request, state string) bool {
	t := Token(state)
	return t != "" && subtle.ConstantTimeCompare([]byte(r.Header.Get(Header)), []byte(t)) == 1
}

// Notice is a notification for V-alt to keep and show.
type Notice struct {
	ID    string `json:"id"`
	Time  int64  `json:"time"`
	Kind  string `json:"kind"`  // download, alert or resolved
	Level string `json:"level"` // good, warning or critical
	Title string `json:"title"`
	Body  string `json:"body,omitempty"`
	Link  string `json:"link,omitempty"`
}

// Tell POSTs body as JSON to one of the other side's routes at addr (host:port, on this machine), with the secret.
func Tell(addr, state, path string, body any) error {
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequest("POST", "http://"+addr+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set(Header, Token(state))
	req.Header.Set("Content-Type", "application/json")
	res, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	res.Body.Close()
	if res.StatusCode >= 300 {
		return fmt.Errorf("%s: %s", path, res.Status)
	}
	return nil
}

// ---- Watch together ----
// A party is two or more people watching one film from the library at the same moment, each on their own device. The
// owner's V-alt keeps every party, on the drive too, so one outlives a restart (it comes back paused where it was).
// Each device hears of every change the moment it happens: a live stream (/api/party/events), or for older apps a
// question answered at the next change (/api/party?since=). Where the film is is kept as a place and a time: Pos
// seconds at At (ms on the NAS's clock), moving on from there while it plays; At may be a moment ahead, so every
// device starts on the same instant. Everyone in a party is equal: anyone plays, pauses, skips or invites, and the
// one who started it may leave without anything breaking. Every action and event goes in the party's log, with who
// and when. Only films and series from the library can be watched together, never anyone's own files.
//
// Who's there is known from their open streams: someone in a party with none open for partyGone is dropped (the
// others carry on, nobody waits for them) and is back the moment one opens again. The party's own timing (drops,
// invites running out, a lost drive) is decided in partyTick, which runs every few seconds.

type partyPerson struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	In    bool   `json:"in"`    // joined (the host from the start)
	Ready bool   `json:"ready"` // their device is on the party (older apps)
	No    bool   `json:"no"`    // said not now, left, or their invite ran out
	// Their device has the film open and loaded at the start: the countdown waits for everyone who's there.
	Loaded bool `json:"loaded"`
	// How their device is doing, as it says every few seconds: seconds of film loaded ahead, how fast the film arrives
	// (Mbit/s), how it reaches the NAS (home, direct, relay), its app ("1.44", "web"), and when it last said.
	Ahead  float64 `json:"ahead,omitempty"`
	Mbps   float64 `json:"mbps,omitempty"`
	Route  string  `json:"route,omitempty"`
	App    string  `json:"app,omitempty"`
	Slow   bool    `json:"slow,omitempty"` // the film arrives slower than it plays: everyone waits for them now and then
	Health int64   `json:"health,omitempty"`
	// Invites: when they were invited (an invite lasts inviteLasts), whether they've seen it, whether it ran out.
	Invited int64 `json:"invited,omitempty"`
	Saw     bool  `json:"saw,omitempty"`
	Expired bool  `json:"expired,omitempty"`
	Dropped bool  `json:"dropped,omitempty"` // in the party, but nothing of theirs has been open for partyGone
	Left    bool  `json:"left,omitempty"`    // left on purpose (they may rejoin while it's on)
	Failed  bool  `json:"failed,omitempty"`  // their device couldn't open the film
	Late    bool  `json:"late,omitempty"`    // the party started without them: they join in step once loaded
	// Watching behind: the party waited for them partyBehindAfter times in partyBehindIn, so it no longer waits; they
	// play at their own pace, still in it, until they catch up.
	Behind bool    `json:"behind,omitempty"`
	Waits  []int64 `json:"-"`
	Dev    string  `json:"dev,omitempty"` // the device they watch on: joining on another moves them there
}

// partyEvent is one line of a party's log: what was done or happened, by or to whom, when, and where in the film.
type partyEvent struct {
	At   int64   `json:"at"`
	ID   string  `json:"id,omitempty"`
	Who  string  `json:"who,omitempty"`
	Did  string  `json:"did"`
	Pos  float64 `json:"pos"`
	Note string  `json:"note,omitempty"`
}

type party struct {
	ID     string        `json:"id"`
	Path   string        `json:"path"`
	Title  string        `json:"title"`
	Host   string        `json:"host"`
	People []partyPerson `json:"people"`
	State  string        `json:"state"` // lobby, loading (each device opens the film), playing, paused, ended
	Pos    float64       `json:"pos"`
	At     int64         `json:"at"`
	By     string        `json:"by"`  // who last changed it (a name)
	Did    string        `json:"did"` // what (the last line of the log, for older apps)
	ByID   string        `json:"byId"`
	Made   int64         `json:"made"`
	Busy   int64         `json:"busy"` // last anything, for clearing away forgotten parties
	// The film's bitrate (Mbit/s, picture and sound): a device's loaded bytes in seconds, and whether its link keeps up.
	Rate float64 `json:"rate,omitempty"`
	// Who everyone's waiting for (stuck loading): the party plays again once their device has enough loaded ahead.
	WaitFor string `json:"waitFor,omitempty"`
	Waited  int64  `json:"waited,omitempty"` // when the wait began
	LoadAt  int64  `json:"loadAt,omitempty"` // when everyone began loading: "Start without" shows partyStartWithout later
	// Lost is "drive" while the NAS can't reach the film's drive (since LostAt): everyone's paused until it's back.
	Lost   string `json:"lost,omitempty"`
	LostAt int64  `json:"lostAt,omitempty"`
	Alone  int64  `json:"alone,omitempty"` // when everyone in it had dropped: it waits partyKept for one to come back
	Why    string `json:"why,omitempty"`   // why it ended, if not by people leaving
	// The last press of play, pause or skip, and whose: another within partyPressGap is too late.
	CtrlAt int64        `json:"-"`
	CtrlBy string       `json:"-"`
	Log    []partyEvent `json:"log"`
	// The episode after this one, if it's a series: offered to everyone at the end (Next episode together).
	Next *partyNext `json:"next,omitempty"`
}

// partyNext is a film from the library to watch together next.
type partyNext struct {
	Path  string `json:"path"`
	Title string `json:"title"`
}

// nextOf checks the next episode someone offers: from the library, with a short title; anything else is dropped.
func (s *server) nextOf(n *partyNext) *partyNext {
	if n == nil || n.Path == "" {
		return nil
	}
	p, err := s.libraryFile(n.Path)
	if err != nil {
		return nil
	}
	t := strings.TrimSpace(n.Title)
	if t == "" || len(t) > 120 {
		t = strings.TrimSuffix(filepath.Base(p), filepath.Ext(p))
	}
	return &partyNext{Path: p, Title: t}
}

const (
	partyAheadNeed    = 6.0              // a party waits for someone stuck loading until they've this much loaded ahead
	partyWaitMost     = 60 * time.Second // or at most this
	partyWaitBlind    = 5 * time.Second  // or, for an older app that doesn't say how it's doing, this
	partyGone         = 20 * time.Second // nothing of theirs open this long: dropped
	partyKept         = 30 * time.Minute // a party everyone dropped from, or whose drive is lost, waits this long
	partyStartWithout = 20 * time.Second // the start waits this long for a slow device before "Start without" shows
	partyOldStart     = 30 * time.Second // with only older apps (no Start without), the start goes on by itself
	partyBehindAfter  = 3                // waits for someone, within
	partyBehindIn     = 10 * time.Minute //   this long: they watch behind
	partyPressGap     = 1000             // ms: a second press within this of another's is too late
	partyPlayLead     = 600              // ms: play starts this far ahead, so every device starts together
	partyLogMost      = 300
	inviteLasts       = 10 * time.Minute
	partyIdle         = 3 * time.Hour
	partyFile         = "parties.json"
)

var parties = struct {
	sync.Mutex
	list  []*party
	ver   int64
	wake  chan struct{}
	seen  map[string]time.Time // who has V-alt open on a TV now (asking for parties)
	names map[string]string
	tvs   map[string]int64 // who has V-alt on a TV at all: when it was last seen there (kept on the drive)
	// Who's there: their open streams from a player (watch) and from any V-alt screen (app), and when their last
	// one closed.
	watch, app map[string]int
	gone       map[string]int64
	file       string // where parties are kept (the owner's V-alt only)
}{wake: make(chan struct{}), seen: map[string]time.Time{}, names: map[string]string{},
	watch: map[string]int{}, app: map[string]int{}, gone: map[string]int64{}}

const partyTVFile = "party-tvs.json"

// partyTVs is who has V-alt on a TV, read once from the drive; called with parties held.
func (s *server) partyTVs() map[string]int64 {
	if parties.tvs == nil {
		parties.tvs = map[string]int64{}
		ReadJSONFile(filepath.Join(s.ownerState(), partyTVFile), &parties.tvs)
	}
	return parties.tvs
}

// partyChanged wakes everyone waiting and keeps the parties on the drive; called with parties held.
func partyChanged() {
	parties.ver++
	close(parties.wake)
	parties.wake = make(chan struct{})
	if parties.file != "" {
		if err := WriteJSONFile(parties.file, parties.list, 0o600); err != nil {
			log.Printf("[party] keeping the parties: %v", err)
		}
	}
}

// loadParties reads back the parties a restart interrupted: each is paused where it was, and everyone in it has
// partyGone to come back before they count as dropped. The owner's V-alt only.
func (s *server) loadParties() {
	parties.Lock()
	defer parties.Unlock()
	parties.file = filepath.Join(s.cfg.state, partyFile)
	var list []*party
	if !ReadJSONFile(parties.file, &list) {
		return
	}
	now := time.Now().UnixMilli()
	kept := list[:0]
	for _, p := range list {
		if p == nil || p.State == "ended" || now-p.Busy > partyIdle.Milliseconds() {
			continue
		}
		if p.State == "playing" || p.State == "loading" {
			p.Pos, p.At, p.State = partyPosAt(p, now), now, "paused"
		}
		p.WaitFor, p.Lost, p.Alone = "", "", 0
		for _, x := range p.People {
			if x.In {
				parties.gone[x.ID] = now
			}
		}
		partyNote(p, now, nil, "restarted", "")
		kept = append(kept, p)
	}
	parties.list = kept
	log.Printf("[party] %d parties back after the restart", len(kept))
	partyChanged()
}

// partyPosAt is where the film is at now (NAS ms): moving on while it plays, from the moment it was set to start.
func partyPosAt(p *party, now int64) float64 {
	if p.State == "playing" && now > p.At {
		return p.Pos + float64(now-p.At)/1000
	}
	return p.Pos
}

// partyNote adds a line to the party's log (and to V-alt's), and makes it the party's latest for older apps.
func partyNote(p *party, now int64, who *partyPerson, did, note string) {
	e := partyEvent{At: now, Did: did, Pos: partyPosAt(p, now), Note: note}
	if who != nil {
		e.ID, e.Who = who.ID, who.Name
		p.By, p.ByID = who.Name, who.ID
	}
	p.Did, p.Busy = did, now
	p.Log = append(p.Log, e)
	if len(p.Log) > partyLogMost {
		p.Log = p.Log[len(p.Log)-partyLogMost:]
	}
	log.Printf("[party] %s: %s %s %s at %.0f s", p.ID, e.ID, did, note, e.Pos)
}

// partyHealth takes in what a device says of itself, and says whether the party changed: whether they're slow (the
// film arrives slower than it plays) flipped, or everyone was waiting for them and they've now loaded enough to go
// on. The one place the party's waits end; tested on its own (TestPartyHealth).
func partyHealth(p *party, who *partyPerson, ahead, mbps float64, now int64) bool {
	who.Ahead, who.Mbps, who.Health = ahead, mbps, now
	changed := false
	if p.Rate > 0 && mbps > 0 {
		// Slow: under the film's rate by a margin; back to fine only well above it, so it doesn't flicker.
		slow := who.Slow
		if mbps < p.Rate*0.9 {
			slow = true
		} else if mbps > p.Rate*1.2 {
			slow = false
		}
		if slow != who.Slow {
			who.Slow, changed = slow, true
			log.Printf("[party] %s's device is %s (%.1f Mbit/s for a %.1f Mbit/s film, %s)", who.ID, map[bool]string{true: "slow", false: "keeping up"}[slow], mbps, p.Rate, who.Route)
		}
	}
	if p.State == "paused" && p.Did == "waiting" && p.WaitFor == who.ID && ahead >= partyAheadNeed {
		partyResume(p, now)
		changed = true
	}
	return changed
}

// partyResume plays a waiting party again, from where it waited, in step on every device, and logs how long
// everyone waited and for whom.
func partyResume(p *party, now int64) {
	var who *partyPerson
	for i := range p.People {
		if p.People[i].ID == p.WaitFor {
			who = &p.People[i]
		}
	}
	waited := fmt.Sprintf("%d", max(1, (now-p.Waited+500)/1000))
	p.State, p.At, p.WaitFor = "playing", now+1500, ""
	partyNote(p, now, who, "waited", waited)
	p.Did = "resumed"
}

// partyGo starts the countdown: three seconds from now, the same on every device.
func partyGo(p *party, now int64) {
	p.State, p.At, p.Did = "playing", now+3000, "started"
}

// partyLoadedCheck starts a loading party once everyone who's there has loaded (someone dropped isn't waited for;
// someone whose device couldn't open the film is, until someone presses Start without).
func partyLoadedCheck(p *party, now int64) bool {
	if p.State != "loading" {
		return false
	}
	here := 0
	for _, x := range p.People {
		if !x.In || x.Dropped {
			continue
		}
		if !x.Loaded {
			return false
		}
		here++
	}
	if here == 0 {
		return false
	}
	partyGo(p, now)
	partyNote(p, now, nil, "ready", "")
	p.Did = "started"
	return true
}

// partyNewApps says whether anyone in the party has an app that offers Start without (1.44 and on, or a browser).
func partyNewApps(p *party) bool {
	for _, x := range p.People {
		if v, err := strconv.ParseFloat(x.App, 64); x.In && (x.App == "web" || err == nil && v >= 1.44) {
			return true
		}
	}
	return false
}

// partyHere says whether someone is there: a stream of theirs is open (from a player; in the lobby, from any V-alt
// screen), or one closed, or their device said how it's doing, less than partyGone ago. Called with parties held.
func partyHere(x *partyPerson, lobby bool, now int64) bool {
	if parties.watch[x.ID] > 0 || (lobby && parties.app[x.ID] > 0) {
		return true
	}
	return now-max(parties.gone[x.ID], x.Health) < partyGone.Milliseconds()
}

// partyOpen notes a stream of someone's opening (a player's, or another V-alt screen's), and says how to note it
// closing. Called with parties held; the closing takes them.
func partyOpen(me string, watch bool) func() {
	m := parties.app
	if watch {
		m = parties.watch
	}
	m[me]++
	parties.gone[me] = time.Now().UnixMilli()
	return func() {
		parties.Lock()
		defer parties.Unlock()
		m[me]--
		if m[me] <= 0 {
			delete(m, me)
		}
		parties.gone[me] = time.Now().UnixMilli()
	}
}

// partyTick is a party's own timing, every few seconds and whenever someone asks: invites running out, people
// dropping and coming back, a wait for someone who dropped, a party everyone left behind, and the start going on
// by itself where only older apps are in it. It says whether anything changed. Called with parties held.
func partyTick(now int64) bool {
	changed := false
	kept := parties.list[:0]
	for _, p := range parties.list {
		if now-p.Busy > partyIdle.Milliseconds() || (p.State == "ended" && now-p.Busy > time.Minute.Milliseconds()) {
			changed = true
			continue
		}
		kept = append(kept, p)
		if p.State == "ended" {
			continue
		}
		in, here := 0, 0
		for i := range p.People {
			x := &p.People[i]
			if !x.In && !x.No && x.Invited > 0 && now-x.Invited > inviteLasts.Milliseconds() {
				x.No, x.Expired, changed = true, true, true
			}
			if !x.In {
				continue
			}
			in++
			h := partyHere(x, p.State == "lobby", now)
			if h {
				here++
			}
			if h == x.Dropped {
				x.Dropped, changed = !h, true
				partyNote(p, now, x, map[bool]string{true: "dropped", false: "back"}[x.Dropped], "")
				if x.Dropped && p.WaitFor == x.ID && p.State == "paused" {
					partyResume(p, now) // nobody waits for someone who dropped
				}
			}
		}
		if partyLoadedCheck(p, now) {
			changed = true
		}
		if p.State == "loading" && now-p.LoadAt > partyOldStart.Milliseconds() && !partyNewApps(p) {
			partyGo(p, now)
			partyNote(p, now, nil, "ready", "not everyone loaded in 30 s")
			p.Did, changed = "started", true
		}
		switch {
		case here > 0:
			if p.Alone != 0 {
				p.Alone, changed = 0, true
			}
		case in > 0 && p.Alone == 0:
			// Everyone dropped (a power cut at home, say): it's paused where it was, for whoever comes back first.
			p.Alone, changed = now, true
			if p.State == "playing" || p.State == "loading" {
				p.Pos, p.At, p.State = partyPosAt(p, now), now, "paused"
			}
			partyNote(p, now, nil, "everyone dropped", "")
		case in > 0 && now-p.Alone > partyKept.Milliseconds():
			p.State, p.Why, changed = "ended", "everyone dropped", true
			partyNote(p, now, nil, "ended", "nobody came back")
		}
	}
	parties.list = kept
	return changed
}

// partyLoop runs every party's timing, and checks every few seconds that the films being watched are still there:
// a drive that went (a power dip) pauses everyone until it's back, and a film moved or deleted ends its party.
func (s *server) partyLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
		parties.Lock()
		if partyTick(time.Now().UnixMilli()) {
			partyChanged()
		}
		watched := map[string]string{}
		for _, p := range parties.list {
			if p.State != "ended" && p.State != "lobby" {
				watched[p.ID] = p.Path
			}
		}
		parties.Unlock()
		for id, p := range watched {
			lost := ""
			if !statSoon(filepath.Join(s.cfg.root, p)) {
				lost = "film"
				if !statSoon(filepath.Join(s.cfg.root, MoviesDir)) && !statSoon(filepath.Join(s.cfg.root, ShowsDir)) {
					lost = "drive"
				}
			}
			parties.Lock()
			if partyFilm(id, lost, time.Now().UnixMilli()) {
				partyChanged()
			}
			parties.Unlock()
		}
	}
}

// statSoon says whether a file is there, giving up after a few seconds (a drive that dropped can hang a look).
func statSoon(p string) bool {
	got := make(chan bool, 1)
	go func() { _, err := os.Stat(p); got <- err == nil }()
	select {
	case ok := <-got:
		return ok
	case <-time.After(3 * time.Second):
		return false
	}
}

// partyFilm takes in whether a party's film is there ("", or lost: "film" or "drive"), and says whether the party
// changed. Called with parties held.
func partyFilm(id, lost string, now int64) bool {
	for _, p := range parties.list {
		if p.ID != id || p.State == "ended" {
			continue
		}
		switch {
		case lost == "" && p.Lost != "":
			p.Lost = ""
			partyNote(p, now, nil, "drive back", "")
			return true
		case lost == "film" && p.Lost == "":
			p.State, p.Why = "ended", "film gone"
			partyNote(p, now, nil, "ended", "the film was moved or deleted")
			return true
		case lost == "drive" && p.Lost == "":
			p.Pos, p.At, p.State, p.Lost, p.LostAt, p.WaitFor = partyPosAt(p, now), now, "paused", "drive", now, ""
			partyNote(p, now, nil, "drive lost", "")
			return true
		case lost != "" && p.Lost == "drive" && now-p.LostAt > partyKept.Milliseconds():
			p.State, p.Why = "ended", "drive lost"
			partyNote(p, now, nil, "ended", "the drive didn't come back")
			return true
		}
	}
	return false
}

// partyMoved keeps parties on their films when V-alt moves or renames them. Called with s.mu held.
func partyMoved(ms []move) {
	parties.Lock()
	defer parties.Unlock()
	for _, p := range parties.list {
		for _, m := range ms {
			if m.To != "" && p.Path == m.From {
				p.Path = m.To
			}
		}
	}
}

// partyMe is who's asking and their name.
func (s *server) partyMe(r *http.Request) (string, string, error) {
	if m, ok := sharer(r); ok {
		if !m.Media {
			return "", "", httpError{Code: http.StatusForbidden, Msg: "Watching together needs the film and series library."}
		}
		return m.ID, m.Name, nil
	}
	name := strings.TrimSpace(r.Header.Get("Tailscale-User-Name"))
	if f, _, ok := strings.Cut(name, " "); ok {
		name = f
	}
	if name == "" {
		name = "Owner"
	}
	return ownerID, name, nil
}

// partyView is what one person sees: the party they're in, an invite waiting for them, one they left (to rejoin),
// one that just ended for them (to say why), and the time here. Their invite is marked seen when seen says so.
func partyView(me string, seen bool) map[string]any {
	var in, invite, left, over *party
	for _, p := range parties.list {
		for i := range p.People {
			x := &p.People[i]
			if x.ID != me {
				continue
			}
			switch {
			case p.State == "ended":
				if x.In && p.Why != "" {
					over = p
				}
			case x.In:
				in = p
			case x.Left:
				left = p
			case !x.No && invite == nil:
				invite = p
				if seen && !x.Saw {
					x.Saw = true
				}
			}
		}
	}
	// tv: V-alt is open on their TV now (an invite can be taken there).
	tv := time.Since(parties.seen[me]) < 70*time.Second
	v := map[string]any{"ver": parties.ver, "now": time.Now().UnixMilli(), "me": me, "party": in, "invite": invite, "tv": tv}
	if left != nil && in == nil {
		v["left"] = left
	}
	if over != nil && in == nil {
		v["over"] = over
	}
	return v
}

// handleParty answers what's happening for the asker, waiting up to 25 seconds for a change after ?since= (older
// apps; newer ones keep /api/party/events open). Asking with since counts as being there.
func (s *server) handleParty(w http.ResponseWriter, r *http.Request) error {
	me, name, err := s.partyMe(r)
	if err != nil {
		return err
	}
	since, _ := strconv.ParseInt(r.URL.Query().Get("since"), 10, 64)
	tv := r.URL.Query().Get("tv") == "1"
	parties.Lock()
	s.partySeen(me, name, tv)
	if since > 0 {
		defer partyOpen(me, !tv)()
	}
	if partyTick(time.Now().UnixMilli()) {
		partyChanged()
	}
	for since > 0 && parties.ver <= since {
		wake := parties.wake
		parties.Unlock()
		select {
		case <-wake:
		case <-time.After(25 * time.Second):
		case <-r.Context().Done():
			return nil
		}
		parties.Lock()
		if since > 0 && parties.ver <= since {
			break
		}
	}
	view := partyView(me, since > 0)
	parties.Unlock()
	WriteJSON(w, view)
	return nil
}

// partySeen notes someone's name, and that they have V-alt open on a TV (kept on the drive at most once an hour per
// person, so the card isn't written for every question). Called with parties held.
func (s *server) partySeen(me, name string, tv bool) {
	parties.names[me] = name
	if !tv {
		return
	}
	parties.seen[me] = time.Now()
	if tvs := s.partyTVs(); time.Now().Unix()-tvs[me] > 3600 {
		tvs[me] = time.Now().Unix()
		if err := WriteJSONFile(filepath.Join(s.ownerState(), partyTVFile), tvs, 0o600); err != nil {
			log.Printf("[party] noting %s's TV: %v", me, err)
		}
	}
}

// handlePartyEvents is a live stream of what's happening for the asker: what they see now, then again at every
// change, and a keep-alive every 20 seconds. While it's open they're there (?watch=1 from a player).
func (s *server) handlePartyEvents(w http.ResponseWriter, r *http.Request) error {
	me, name, err := s.partyMe(r)
	if err != nil {
		return err
	}
	fl, ok := w.(http.Flusher)
	if !ok {
		return httpError{Code: http.StatusInternalServerError, Msg: "Live updates aren't possible here."}
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	parties.Lock()
	s.partySeen(me, name, r.URL.Query().Get("tv") == "1")
	defer partyOpen(me, r.URL.Query().Get("watch") == "1")()
	if partyTick(time.Now().UnixMilli()) {
		partyChanged()
	}
	sent := int64(-1)
	for {
		var msg []byte
		if parties.ver != sent {
			sent = parties.ver
			msg, _ = json.Marshal(partyView(me, true))
		}
		wake := parties.wake
		parties.Unlock()
		if msg != nil {
			if _, err := fmt.Fprintf(w, "data: %s\n\n", msg); err != nil {
				return nil
			}
			fl.Flush()
		}
		select {
		case <-wake:
		case <-time.After(20 * time.Second):
			if _, err := io.WriteString(w, ": still here\n\n"); err != nil {
				return nil
			}
			fl.Flush()
		case <-r.Context().Done():
			return nil
		}
		parties.Lock()
	}
}

// handlePartyTime is the NAS's clock, for each device to set its own against (several asks, the quickest kept).
func (s *server) handlePartyTime(w http.ResponseWriter, r *http.Request) error {
	WriteJSON(w, map[string]int64{"now": time.Now().UnixMilli()})
	return nil
}

// handlePartyPeople lists everyone on the NAS but the asker: who can be invited (they have the film library),
// whether they have V-alt on a TV (open on it now, or seen on one before), whether V-alt is open anywhere of theirs,
// and whether they're in another party. Those who can be invited come first, those on a TV now first of them.
func (s *server) handlePartyPeople(w http.ResponseWriter, r *http.Request) error {
	me, _, err := s.partyMe(r)
	if err != nil {
		return err
	}
	parties.Lock()
	defer parties.Unlock()
	tvs := s.partyTVs()
	busy := map[string]bool{}
	for _, p := range parties.list {
		for _, x := range p.People {
			busy[x.ID] = busy[x.ID] || (x.In && p.State != "ended")
		}
	}
	out := []map[string]any{}
	add := func(id, name string, can bool) {
		if id == me {
			return
		}
		seen, ok := parties.seen[id]
		tv := ""
		if ok && time.Since(seen) < 70*time.Second {
			tv = "now"
		} else if tvs[id] > 0 {
			tv = "has"
		}
		online := parties.app[id] > 0 || parties.watch[id] > 0 || tv == "now"
		out = append(out, map[string]any{"id": id, "name": name, "can": can, "tv": tv, "onTV": tv == "now", "online": online, "busy": busy[id]})
	}
	owner := parties.names[ownerID]
	if owner == "" {
		owner = "Owner"
	}
	add(ownerID, owner, true)
	for _, m := range loadMembers(s.ownerState()) {
		add(m.ID, m.Name, m.Media)
	}
	rank := func(x map[string]any) int {
		n := 0
		if !x["can"].(bool) {
			n += 10
		}
		return n + map[string]int{"now": 0, "has": 1, "": 2}[x["tv"].(string)]
	}
	sort.SliceStable(out, func(i, j int) bool { return rank(out[i]) < rank(out[j]) })
	WriteJSON(w, out)
	return nil
}

// partyInvitable is who may be invited to a party: the owner and everyone given the library, by ID, with their names.
func (s *server) partyInvitable() map[string]string {
	may := map[string]string{ownerID: parties.names[ownerID]}
	if may[ownerID] == "" {
		may[ownerID] = "Owner"
	}
	for _, m := range loadMembers(s.ownerState()) {
		if m.Media {
			may[m.ID] = m.Name
		}
	}
	return may
}

// handlePartyInvite starts a party for a film and invites people to it. Two people inviting each other at once meet
// in the first party: the second joins it rather than making another.
func (s *server) handlePartyInvite(w http.ResponseWriter, r *http.Request) error {
	me, name, err := s.partyMe(r)
	if err != nil {
		return err
	}
	var req struct {
		Path, Title, Dev string
		To               []string
		Next             *partyNext
	}
	if err := ReadJSON(r, &req); err != nil {
		return err
	}
	p, err := s.libraryFile(req.Path)
	if err != nil {
		return err
	}
	next := s.nextOf(req.Next)
	parties.Lock()
	defer parties.Unlock()
	may := s.partyInvitable()
	people := []partyPerson{{ID: me, Name: name, In: true, Dev: req.Dev}}
	now := time.Now().UnixMilli()
	parties.gone[me] = max(parties.gone[me], now)
	for _, id := range req.To {
		n, ok := may[id]
		if !ok || id == me {
			return httpError{Code: http.StatusBadRequest, Msg: "They can't watch films from this NAS."}
		}
		people = append(people, partyPerson{ID: id, Name: n, Invited: now})
	}
	if len(people) < 2 {
		return httpError{Code: http.StatusBadRequest, Msg: "Choose someone to watch with."}
	}
	for _, x := range parties.list {
		if x.State != "lobby" || x.Path != p || !slices.Contains(req.To, x.Host) {
			continue
		}
		for i := range x.People {
			if y := &x.People[i]; y.ID == me && !y.In && !y.No {
				partyLeave(me, now)
				y.In, y.Dev = true, req.Dev
				partyNote(x, now, y, "joined", "")
				partyChanged()
				WriteJSON(w, partyView(me, true))
				return nil
			}
		}
	}
	partyLeave(me, now)
	title := strings.TrimSpace(req.Title)
	if len(title) > 120 || title == "" {
		title = strings.TrimSuffix(filepath.Base(p), filepath.Ext(p))
	}
	pt := &party{ID: RandomID(), Path: p, Title: title, Host: me, People: people, State: "lobby", Made: now, Next: next}
	partyNote(pt, now, &pt.People[0], "invited", fmt.Sprint(len(people)-1))
	parties.list = append(parties.list, pt)
	partyChanged()
	WriteJSON(w, partyView(me, true))
	return nil
}

// partyLeave takes someone out of any party they're in, on purpose; a party with one person left is over (they carry
// on alone). Called with parties held.
func partyLeave(me string, now int64) {
	for _, p := range parties.list {
		if p.State == "ended" {
			continue
		}
		for i := range p.People {
			x := &p.People[i]
			if x.ID != me || !x.In {
				continue
			}
			x.In, x.Ready, x.No, x.Left, x.Dropped = false, false, true, true, false
			partyNote(p, now, x, "left", "")
			if p.WaitFor == me && p.State == "paused" {
				partyResume(p, now)
			}
			left, waiting := 0, false
			for _, y := range p.People {
				if y.In {
					left++
				}
				waiting = waiting || (!y.In && !y.No)
			}
			if left < 2 && !(p.State == "lobby" && left == 1 && waiting) {
				p.State = "ended"
			} else {
				partyLoadedCheck(p, now)
			}
			p.Did = "left"
		}
	}
}

// partyRate finds the film's bitrate, once, in the background: each device's loaded bytes in seconds, and whether
// its link keeps up.
func (s *server) partyRate(p *party) {
	if p.Rate > 0 {
		return
	}
	id, film := p.ID, filepath.Join(s.cfg.root, p.Path)
	go func() {
		st, err := os.Stat(film)
		pr, err2 := probe(context.Background(), film)
		if err != nil || err2 != nil || pr.Seconds() <= 0 {
			return
		}
		rate := float64(st.Size()) * 8 / 1e6 / pr.Seconds()
		parties.Lock()
		for _, x := range parties.list {
			if x.ID == id {
				x.Rate = rate
			}
		}
		parties.Unlock()
		log.Printf("[party] %s is %.1f Mbit/s", filepath.Base(film), rate)
	}()
}

// handlePartyAct is everything done in a party: answering an invite, inviting more, being ready, starting (or
// starting without someone slow), a device that couldn't open the film, pausing, playing, skipping, waiting for a slow
// connection, catching up from watching behind, rejoining, the next film together, and leaving.
func (s *server) handlePartyAct(w http.ResponseWriter, r *http.Request) error {
	me, name, err := s.partyMe(r)
	if err != nil {
		return err
	}
	var req struct {
		ID, Act, Dev string
		Pos          float64
		// health: bytes loaded ahead, how fast the film arrives (Mbit/s), and the app's version
		Buf         int64
		Mbps        float64
		App         string
		To          []string   // invite: who
		Path, Title string     // film: the next one
		Next        *partyNext // film: the one after it
	}
	if err := ReadJSON(r, &req); err != nil {
		return err
	}
	if req.Pos < 0 || req.Pos > 24*3600 {
		return httpError{Code: http.StatusBadRequest, Msg: "That position doesn't look right."}
	}
	if len(req.App) > 12 {
		req.App = req.App[:12]
	}
	// How they reach the NAS, asked of tailscale outside the party's lock (a member through their own V-alt).
	route := ""
	if req.Act == "health" {
		login := r.Header.Get("Tailscale-User-Login")
		if m, ok := sharer(r); ok {
			login = m.Login
		}
		if route = routeOf(login); route == "" && login == "" {
			route = "home"
		}
	}
	next, after := "", (*partyNext)(nil)
	if req.Act == "film" {
		if next, err = s.libraryFile(req.Path); err != nil {
			return err
		}
		after = s.nextOf(req.Next)
	}
	parties.Lock()
	defer parties.Unlock()
	parties.names[me] = name
	var p *party
	at := -1
	for _, x := range parties.list {
		if x.ID != req.ID {
			continue
		}
		for i := range x.People {
			if x.People[i].ID == me {
				p, at = x, i
			}
		}
	}
	if p == nil || p.State == "ended" {
		return httpError{Code: http.StatusGone, Msg: "That party is over."}
	}
	now := time.Now().UnixMilli()
	parties.gone[me] = max(parties.gone[me], now) // anything they do says they're there
	who := &p.People[at]
	if req.Act != "join" && req.Act != "decline" && req.Act != "rejoin" && !who.In {
		return httpError{Code: http.StatusConflict, Msg: "Join the party first."}
	}
	if req.App != "" {
		who.App = req.App
	}
	// A second press of play, pause or skip moments after someone else's is too late: theirs stands, both are logged.
	if (req.Act == "pause" || req.Act == "play" || req.Act == "seek") && now-p.CtrlAt < partyPressGap && p.CtrlBy != me {
		first := ""
		for _, x := range p.People {
			if x.ID == p.CtrlBy {
				first = x.Name
			}
		}
		partyNote(p, now, who, "too late", req.Act)
		partyChanged()
		v := partyView(me, true)
		v["beat"] = first
		WriteJSON(w, v)
		return nil
	}
	switch req.Act {
	case "join", "rejoin":
		// Joining an invite, coming back to a party left on purpose, or (still in it) back after dropping or on
		// another device: either way their device loads and joins in step.
		switch {
		case who.In:
			who.Dropped, who.Loaded = false, false
			if req.Dev != "" && req.Dev != who.Dev {
				who.Dev = req.Dev
				partyNote(p, now, who, "moved", "")
			}
		case req.Act == "join" && !who.No, req.Act == "rejoin" && who.Left:
			partyLeave(me, now) // any other party they're in
			who.In, who.No, who.Left, who.Expired, who.Ready, who.Loaded, who.Dropped = true, false, false, false, false, false, false
			who.Dev = req.Dev
			partyNote(p, now, who, "joined", "")
		default:
			return httpError{Code: http.StatusGone, Msg: "That invite has run out."}
		}
		p.Did = "joined"
	case "decline":
		who.No = true
		partyNote(p, now, who, "declined", "")
		if p.State == "lobby" {
			in, waiting := 0, false
			for _, x := range p.People {
				if x.In {
					in++
				}
				waiting = waiting || (!x.In && !x.No)
			}
			if !waiting && in < 2 {
				p.State, p.Why = "ended", "nobody joined"
			}
		}
	case "invite":
		// Inviting more, or again (an invite that ran out, or was turned down): at any time while it's on.
		may := s.partyInvitable()
		for _, id := range req.To {
			n, ok := may[id]
			if !ok || id == me {
				return httpError{Code: http.StatusBadRequest, Msg: "They can't watch films from this NAS."}
			}
			found := false
			for i := range p.People {
				if x := &p.People[i]; x.ID == id {
					found = true
					if !x.In {
						x.No, x.Expired, x.Left, x.Saw, x.Invited = false, false, false, false, now
					}
				}
			}
			if !found {
				p.People = append(p.People, partyPerson{ID: id, Name: n, Invited: now})
				who = &p.People[at]
			}
		}
		partyNote(p, now, who, "invited", fmt.Sprint(len(req.To)))
	case "ready":
		who.Ready = true
		if req.Dev != "" {
			who.Dev = req.Dev
		}
	case "health":
		// Said every few seconds: only a change anyone sees wakes the other devices.
		who.Route = route
		ahead := 0.0
		if p.Rate > 0 {
			ahead = float64(req.Buf) * 8 / 1e6 / p.Rate
		}
		changed := partyHealth(p, who, ahead, req.Mbps, now)
		if partyTick(now) || changed {
			partyChanged()
		}
		WriteJSON(w, partyView(me, true))
		return nil
	case "start":
		// Each device opens the film and loads it first; the countdown starts once everyone there has. Someone slow
		// gets a Start without them after partyStartWithout.
		if p.State != "lobby" {
			break
		}
		p.State, p.Pos, p.At, p.LoadAt = "loading", req.Pos, 0, now
		for i := range p.People {
			p.People[i].Loaded, p.People[i].Failed, p.People[i].Late = false, false, false
		}
		partyNote(p, now, who, "started", "")
		s.partyRate(p)
	case "film":
		// The next episode (or another film) together: a new loading round for everyone, from the start.
		p.Path, p.Rate, p.State, p.Pos, p.At, p.LoadAt, p.WaitFor, p.Next = next, 0, "loading", 0, 0, now, "", after
		if t := strings.TrimSpace(req.Title); t != "" && len(t) <= 120 {
			p.Title = t
		} else {
			p.Title = strings.TrimSuffix(filepath.Base(next), filepath.Ext(next))
		}
		for i := range p.People {
			p.People[i].Loaded, p.People[i].Failed, p.People[i].Late, p.People[i].Behind, p.People[i].Waits = false, false, false, false, nil
		}
		partyNote(p, now, who, "film", p.Title)
		s.partyRate(p)
	case "loaded":
		who.Loaded, who.Failed, who.Late = true, false, false
		partyLoadedCheck(p, now)
	case "failed":
		// Their device couldn't open the film: everyone else may start without them straight away.
		who.Failed = true
		partyNote(p, now, who, "failed", "")
	case "loading":
		who.Failed = false // trying again
	case "startwithout":
		if p.State != "loading" {
			break
		}
		names := []string{}
		for i := range p.People {
			if x := &p.People[i]; x.In && !x.Loaded && !x.Dropped {
				x.Late = true
				names = append(names, x.Name)
			}
		}
		partyGo(p, now)
		partyNote(p, now, who, "started without", strings.Join(names, ", "))
		p.Did = "started"
	case "pause":
		p.State, p.Pos, p.At, p.WaitFor = "paused", req.Pos, now, ""
		partyNote(p, now, who, "paused", "")
	case "wait":
		// Their device ran out of film. Everyone waits until it has loaded enough (partyHealth) — unless the party has
		// waited for them often lately: then they watch behind, at their own pace, and nobody waits.
		if who.Behind || p.State != "playing" {
			break
		}
		who.Waits = slices.DeleteFunc(who.Waits, func(t int64) bool { return now-t > partyBehindIn.Milliseconds() })
		if len(who.Waits) >= partyBehindAfter-1 {
			who.Behind, who.Waits = true, nil
			partyNote(p, now, who, "behind", "")
			break
		}
		who.Waits = append(who.Waits, now)
		p.State, p.Pos, p.At, p.WaitFor, p.Waited = "paused", req.Pos, now, me, now
		partyNote(p, now, who, "waiting", "")
		id, waited, most := p.ID, now, partyWaitMost
		if who.Health == 0 {
			most = partyWaitBlind
		}
		time.AfterFunc(most, func() {
			parties.Lock()
			defer parties.Unlock()
			for _, x := range parties.list {
				if x.ID == id && x.State == "paused" && x.Did == "waiting" && x.Waited == waited {
					partyResume(x, time.Now().UnixMilli())
					partyChanged()
				}
			}
		})
	case "catchup":
		who.Behind, who.Waits = false, nil
		partyNote(p, now, who, "caught up", "")
	case "play":
		if p.Lost != "" {
			return httpError{Code: http.StatusConflict, Msg: "The NAS can't reach the film's drive."}
		}
		p.State, p.Pos, p.At, p.WaitFor = "playing", req.Pos, now+partyPlayLead, ""
		partyNote(p, now, who, "played", "")
	case "seek":
		if p.State == "lobby" {
			return httpError{Code: http.StatusConflict, Msg: "Start it first."}
		}
		from := partyPosAt(p, now)
		p.Pos, p.At = req.Pos, now
		if p.State == "playing" {
			p.At = now + 1500 // everyone loads the new place first
		}
		partyNote(p, now, who, "skipped", fmt.Sprintf("%.0f", req.Pos-from))
	case "leave":
		partyLeave(me, now)
	default:
		return httpError{Code: http.StatusBadRequest, Msg: "Unknown."}
	}
	if req.Act == "pause" || req.Act == "play" || req.Act == "seek" {
		p.CtrlAt, p.CtrlBy = now, me
	}
	p.Busy = now
	partyChanged()
	WriteJSON(w, partyView(me, true))
	return nil
}

// tailRoutes is how each Tailscale login's devices reach the NAS now, for the ones sending anything: "direct" (to
// the NAS's address, peer to peer), "home" (direct, on the home network) or "relay" (through Tailscale's relay,
// often slow). Asked of tailscale at most every 30 seconds.
var tailRoutes = struct {
	sync.Mutex
	at  time.Time
	got map[string]string
}{}

func routeOf(login string) string {
	tailRoutes.Lock()
	defer tailRoutes.Unlock()
	if time.Since(tailRoutes.at) > 30*time.Second {
		tailRoutes.at = time.Now()
		out, _ := RunCommand(5*time.Second, "tailscale", "status", "--json")
		var ts struct {
			User map[string]struct{ LoginName string }
			Peer map[string]struct {
				UserID  int64
				Active  bool
				CurAddr string
				Relay   string
			}
		}
		got := map[string]string{}
		if json.Unmarshal([]byte(out), &ts) == nil {
			for _, pr := range ts.Peer {
				if !pr.Active {
					continue
				}
				who := ts.User[strconv.FormatInt(pr.UserID, 10)].LoginName
				r := "relay"
				if pr.CurAddr != "" {
					r = "direct"
					if ip := net.ParseIP(strings.Split(pr.CurAddr, ":")[0]); ip != nil && ip.IsPrivate() {
						r = "home"
					}
				}
				if got[who] != "direct" && got[who] != "home" {
					got[who] = r
				}
			}
		}
		tailRoutes.got = got
	}
	if login == "" {
		return ""
	}
	return tailRoutes.got[login]
}
