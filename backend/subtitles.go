package main

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"vault/lang"

	"vault/helpers"
	"vault/media"
)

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
		if c, name, ok := lang.Of(w); ok {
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
		f, err := helpers.OpenRead(root, d)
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
		if e.IsDir() || !media.IsVideo(e.Name()) {
			continue
		}
		if info, err := e.Info(); err == nil && !media.IsSample(e.Name(), info.Size()) {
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
				if _, name, ok := lang.Of(code); ok {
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
	if !media.IsVideo(p) {
		return httpError{Code: http.StatusBadRequest, Msg: "Subtitles go with videos."}
	}
	helpers.WriteJSON(w, map[string]any{"subs": s.subsList(r.Context(), p)})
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
		if err != nil || index < 0 || !media.IsVideo(p) {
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
	f, err := helpers.OpenRead(s.root, p)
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
	helpers.ReadJSONFile(filepath.Join(s.cfg.state, subsResultsFile), &results)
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
	helpers.WriteJSON(w, map[string]any{"states": out})
	return nil
}

func (s *server) handleSubtitlesFetch(w http.ResponseWriter, r *http.Request) error {
	if r.Method == http.MethodGet {
		p, err := s.libraryFile(r.URL.Query().Get("path"))
		if err != nil {
			return err
		}
		var results map[string]subsOutcome
		helpers.ReadJSONFile(filepath.Join(s.cfg.state, subsResultsFile), &results)
		subs := subtitlesFor(s.root, p)
		if subs == nil {
			subs = []subtitle{}
		}
		out := map[string]any{"subs": subs}
		if res, ok := results[p]; ok {
			out["result"] = res
		}
		helpers.WriteJSON(w, out)
		return nil
	}
	var req struct{ Path string }
	if err := helpers.ReadJSON(r, &req); err != nil {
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
	if err := helpers.WriteJSONFile(filepath.Join(dir, hex.EncodeToString(sum[:8])+".json"), map[string]string{"path": p}, 0o644); err != nil {
		return err
	}
	helpers.WriteJSON(w, map[string]int64{"requested": time.Now().Unix()})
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
		if !media.IsVideo(name) {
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
		_ = helpers.WriteJSONFile(filepath.Join(queue, hex.EncodeToString(sum[:8])+".json"), subsAuto{Path: p, Due: time.Now().Add(2 * time.Minute).Unix()}, 0o644)
	}
}
