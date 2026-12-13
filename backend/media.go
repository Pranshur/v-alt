package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"vault/lang"

	"vault/helpers"
	"vault/media"
	"vault/playable"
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
	if media.Kind(p) == "" || !media.IsVideo(p) {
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
	return slices.ContainsFunc(f.Subs, func(l string) bool { return lang.Is(l, code) })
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
	helpers.ReadJSONFile(filepath.Join(s.cfg.state, formatsFile), &s.formats)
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

// readFormatsLater reads the formats of these videos one after another, in the background (one batch at a time).
func (s *server) readFormatsLater(paths []string) {
	if !formatsReading.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer formatsReading.Store(false)
		for _, p := range paths {
			if st, err := s.root.Stat(p); err == nil {
				s.formatFor(s.life, p, st)
			}
		}
	}()
}

// plays is what the video is made of, for package playable's rules.
func (f videoFormat) plays() playable.Format {
	return playable.Format{Container: f.Container, Video: f.Video, Tag: f.Tag, Profile: f.Profile, Audio: f.Audio, Height: f.Height}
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
		helpers.Cap(s.formats, 5000)
		s.formats[key] = f
		// Written a little later, once for however many were read meanwhile (a whole library's, at first): not the
		// whole file again for each one. One read just before a restart is read again after it.
		if s.formatsSave == nil {
			s.formatsSave = time.AfterFunc(formatsSaveAfter, func() {
				s.formatsMu.Lock()
				defer s.formatsMu.Unlock()
				s.formatsSave = nil
				_ = helpers.WriteJSONFile(filepath.Join(s.cfg.state, formatsFile), s.formats, 0o600)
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
	helpers.WriteJSON(w, struct {
		videoFormat
		Everywhere bool `json:"everywhere"`
	}{f, playable.Everywhere(f.plays())})
	return nil
}

func (s *server) handleCast(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Path     string
		Resume   *float64
		Subtitle *string
	}
	if err := helpers.ReadJSON(r, &req); err != nil {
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
	if err := helpers.WriteFileAtomic(filepath.Join(s.cfg.state, castFile), data, 0o600); err != nil {
		return err
	}
	helpers.WriteJSON(w, map[string]string{"id": c.ID})
	return nil
}

// handleCastPending is what the TV asks every few seconds: anything to play? Its asking says it's on, at Home.
func (s *server) handleCastPending(w http.ResponseWriter, r *http.Request) error {
	now := time.Now().Unix()
	// Noted on the drive now and then too, so a TV is known after Vault restarts.
	if now-s.tvSeen.Swap(now) > 60 {
		_ = helpers.WriteFileAtomic(filepath.Join(s.cfg.state, tvSeenFile), []byte(strconv.FormatInt(now, 10)), 0o644)
	}
	mediaMu.Lock()
	defer mediaMu.Unlock()
	var c castRequest
	b, err := os.ReadFile(filepath.Join(s.cfg.state, castFile))
	if err != nil || json.Unmarshal(b, &c) != nil || time.Since(time.Unix(c.At, 0)) > castFor {
		helpers.WriteJSON(w, map[string]any{"cast": nil})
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
	helpers.WriteJSON(w, map[string]any{"cast": out})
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
	helpers.WriteJSON(w, map[string]any{"taken": id != "" && !pending && s.castTaken.Load() == id, "pending": pending, "tvSeen": seen})
	return nil
}

func (s *server) handleCastTaken(w http.ResponseWriter, r *http.Request) error {
	var req struct{ ID string }
	if err := helpers.ReadJSON(r, &req); err != nil {
		return err
	}
	mediaMu.Lock()
	defer mediaMu.Unlock()
	var c castRequest
	p := filepath.Join(s.cfg.state, castFile)
	if helpers.ReadJSONFile(p, &c) && c.ID == req.ID {
		_ = os.Remove(p)
		s.castTaken.Store(req.ID)
	}
	helpers.WriteJSON(w, map[string]bool{"ok": true})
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
	if err := helpers.ReadJSON(r, &req); err != nil {
		return err
	}
	p, err := s.libraryFile(req.Path)
	if err != nil {
		return err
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
	if err := helpers.WriteJSONFile(filepath.Join(s.cfg.state, progressFile), list, 0o600); err != nil {
		return err
	}
	helpers.WriteJSON(w, map[string]bool{"watched": watched})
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
	mediaMu.Lock()
	all := s.loadProgress()
	mediaMu.Unlock()
	list := newestFirst(all)
	for i := range list {
		list[i].ResumeAt = list[i].resumeAt()
	}
	helpers.WriteJSON(w, map[string]any{"items": list})
	return nil
}
