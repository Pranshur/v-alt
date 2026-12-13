package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestDescribeSubtitle(t *testing.T) {
	for _, c := range []struct {
		name, lang, label string
		hi                bool
	}{
		{"eng.srt", "en", "English", false},
		{"English.srt", "en", "English", false},
		{"2_English.srt", "en", "English", false},
		{"SDH.eng.HI.srt", "en", "English (SDH)", true},
		{".en.srt", "en", "English", false},
		{"hin.srt", "hi", "Hindi", false},
		{"Latin American.spa.srt", "es", "Spanish (Latin American)", false},
		{"Mandarin, Traditional.chi.srt", "zh", "Chinese (Mandarin, Traditional)", false},
		{"random.srt", "und", "Subtitles", false},
	} {
		lang, label, hi := describeSubtitle(c.name)
		if lang != c.lang || label != c.label || hi != c.hi {
			t.Errorf("%s: %s %q %v", c.name, lang, label, hi)
		}
	}
}

// A film's subtitles are found next to it and in Subs, English first and the hard-of-hearing ones after; a series
// pack's are found per episode; and the library hands the TV the best one.
func TestSubtitlesFor(t *testing.T) {
	s, h, root := setup(t)
	srt := []byte("1\r\n00:00:01,000 --> 00:00:02,500\r\nHello\r\n")
	film := filepath.Join(root, ".nas_movies/Verity (2026) [1080p]")
	_ = os.MkdirAll(filepath.Join(film, "Subs"), 0o755)
	_ = os.WriteFile(filepath.Join(film, "Verity.2026.1080p.mp4"), []byte("v"), 0o644)
	for _, f := range []string{"Verity.2026.1080p.srt", "Subs/ita.srt", "Subs/SDH.eng.HI.srt", "Subs/English.srt"} {
		_ = os.WriteFile(filepath.Join(film, f), srt, 0o644)
	}
	var got []string
	for _, x := range subtitlesFor(s.root, ".nas_movies/Verity (2026) [1080p]/Verity.2026.1080p.mp4") {
		got = append(got, x.Label+"="+path.Base(x.Path))
	}
	if strings.Join(got, ",") != "English=English.srt,English=Verity.2026.1080p.srt,English (SDH)=SDH.eng.HI.srt,Italian=ita.srt" {
		t.Errorf("film: %v", got)
	}
	// A season pack: each episode has its own folder in Subs.
	show := filepath.Join(root, ".nas_tvshows/Hollow/Season 1")
	_ = os.MkdirAll(filepath.Join(show, "Subs/Hollow.S01E01"), 0o755)
	_ = os.MkdirAll(filepath.Join(show, "Subs/Hollow.S01E02"), 0o755)
	for _, f := range []string{"Hollow.S01E01.mkv", "Hollow.S01E02.mkv", "Subs/Hollow.S01E01/2_English.srt", "Subs/Hollow.S01E02/2_English.srt", "Subs/Hollow.S01E02/3_German.srt"} {
		_ = os.WriteFile(filepath.Join(show, f), srt, 0o644)
	}
	if x := subtitlesFor(s.root, ".nas_tvshows/Hollow/Season 1/Hollow.S01E01.mkv"); len(x) != 1 || x[0].Path != ".nas_tvshows/Hollow/Season 1/Subs/Hollow.S01E01/2_English.srt" {
		t.Errorf("episode 1: %+v", x)
	}
	if x := subtitlesFor(s.root, ".nas_tvshows/Hollow/Season 1/Hollow.S01E02.mkv"); len(x) != 2 || x[1].Lang != "de" {
		t.Errorf("episode 2: %+v", x)
	}
	if b := get(h, "/api/library").Body.String(); !strings.Contains(b, `"subtitle":".nas_movies/Verity (2026) [1080p]/Subs/English.srt"`) {
		t.Errorf("library: %s", b)
	}
	w := get(h, "/api/subtitle.vtt?path="+url.QueryEscape(".nas_movies/Verity (2026) [1080p]/Subs/English.srt"))
	if w.Code != 200 || w.Body.String() != "WEBVTT\n\n1\n00:00:01.000 --> 00:00:02.500\nHello\n" || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/vtt") {
		t.Errorf("vtt: %d %q", w.Code, w.Body.String())
	}
	if get(h, "/api/subtitle.vtt?path=Movies/Verity%20(2026)%20%5B1080p%5D/Verity.2026.1080p.mp4").Code == 200 {
		t.Error("only subtitle files are served this way")
	}
}

// The fetcher matches by file hash, downloads with a login, saves next to the video, and leaves the drive alone
// while it's asleep.
func TestFetchSubtitles(t *testing.T) {
	mount, state := t.TempDir(), t.TempDir()
	_ = os.MkdirAll(filepath.Join(mount, ".nas_movies/Pilgrims (1999)"), 0o755)
	video := filepath.Join(mount, ".nas_movies/Pilgrims (1999)/Pilgrims.1999.1080p.mp4")
	f, _ := os.Create(video)
	const size = 1 << 20
	_ = f.Truncate(size)
	f.Close()
	vf, _ := os.Open(video)
	hash, _ := openSubtitlesHash(vf, size)
	vf.Close()
	var base string
	var downloads int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		// The file link itself needs no key, as with the real service.
		if r.Header.Get("Api-Key") != "k" && !strings.HasPrefix(r.URL.Path, "/file/") {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.URL.Path == "/login":
			_, _ = w.Write([]byte(`{"token":"tok"}`))
		case r.URL.Path == "/subtitles" && r.URL.Query().Get("moviehash") == hash:
			_, _ = w.Write([]byte(`{"data":[{"attributes":{"hearing_impaired":true,"moviehash_match":true,"files":[{"file_id":1}]}},{"attributes":{"hearing_impaired":false,"moviehash_match":true,"files":[{"file_id":2}]}}]}`))
		case r.URL.Path == "/download":
			if r.Header.Get("Authorization") != "Bearer tok" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			downloads++
			_, _ = w.Write([]byte(`{"link":"` + base + `/file/2","remaining":19}`))
		case r.URL.Path == "/file/2":
			_, _ = w.Write([]byte("1\n00:00:01,000 --> 00:00:02,000\nNo hearing-impaired version wanted\n"))
		default:
			_, _ = w.Write([]byte(`{"data":[]}`))
		}
	}))
	t.Cleanup(srv.Close)
	base = srv.URL
	cfg, _ := json.Marshal(subsConfig{APIKey: "k", Username: "u", Password: "p", APIURL: srv.URL})
	_ = os.WriteFile(filepath.Join(state, subsConfigFile), cfg, 0o600)
	now := time.Unix(1_800_000_000, 0)

	fetchSubtitles(state, mount, now)
	if downloads != 0 {
		t.Fatal("nothing is fetched until someone asks")
	}
	ask := func(p string) {
		_ = os.MkdirAll(filepath.Join(state, subsWantDir), 0o755)
		b, _ := json.Marshal(map[string]string{"path": p})
		_ = os.WriteFile(filepath.Join(state, subsWantDir, fmt.Sprint(len(p))+".json"), b, 0o644)
	}
	ask(".nas_movies/Pilgrims (1999)/Pilgrims.1999.1080p.mp4")
	fetchSubtitles(state, mount, now)
	got, err := os.ReadFile(filepath.Join(mount, ".nas_movies/Pilgrims (1999)/Pilgrims.1999.1080p.en.srt"))
	if err != nil || !strings.Contains(string(got), "No hearing-impaired") || downloads != 1 {
		t.Fatalf("saved: %q %v (%d downloads)", got, err, downloads)
	}
	if left, _ := os.ReadDir(filepath.Join(state, subsWantDir)); len(left) != 0 {
		t.Error("the ask should be used up")
	}
	ask(".nas_movies/Pilgrims (1999)/Pilgrims.1999.1080p.mp4")
	ask("Pictures/not-a-film.mp4")
	fetchSubtitles(state, mount, now.Add(time.Hour))
	if downloads != 1 {
		t.Error("a video that has subtitles isn't fetched for again, and only the library is fetched for")
	}
	var results map[string]subsOutcome
	b, _ := os.ReadFile(filepath.Join(state, subsResultsFile))
	_ = json.Unmarshal(b, &results)
	if r, ok := results[".nas_movies/Pilgrims (1999)/Pilgrims.1999.1080p.mp4"]; !ok || r.Error != "" || len(results) != 1 {
		t.Errorf("results: %s", b)
	}
}

// The Services panel stores keys and passwords but never hands them back, keeps a password when it's left blank,
// and is the owner's alone.
func TestSettingsPanel(t *testing.T) {
	s, h, _ := setup(t)
	if post(h, "/api/settings/tmdb", `{"key":"short"}`).Code == 200 {
		t.Error("a key that isn't one")
	}
	if post(h, "/api/settings/tmdb", `{"key":"0123456789abcdef0123456789abcdef"}`).Code != 200 {
		t.Fatal("tmdb")
	}
	if post(h, "/api/settings/opensubtitles", `{"username":"me"}`).Code == 200 {
		t.Error("OpenSubtitles needs its API key")
	}
	if w := post(h, "/api/settings/opensubtitles", `{"apiKey":"OSKEY123456789abcdefXYZ9","username":"me","password":"hunter22secret","languages":["en","hi","bad lang"]}`); w.Code != 200 {
		t.Fatalf("subs: %d %s", w.Code, w.Body.String())
	}
	if _, err := os.Stat(filepath.Join(s.cfg.state, subsNowFile)); err != nil {
		t.Error("saving should ask for a check")
	}
	post(h, "/api/settings/opensubtitles", `{"languages":["en"]}`) // the password left blank
	var cfg subsConfig
	b, _ := os.ReadFile(filepath.Join(s.cfg.state, subsConfigFile))
	_ = json.Unmarshal(b, &cfg)
	if cfg.Password != "hunter22secret" || cfg.APIKey != "OSKEY123456789abcdefXYZ9" || strings.Join(cfg.Languages, ",") != "en" {
		t.Errorf("kept: %+v", cfg)
	}
	panel := get(h, "/api/settings").Body.String()
	for _, secret := range []string{"0123456789abcdef0123456789abcdef", "OSKEY123456789abcdefXYZ9", "hunter22secret"} {
		if strings.Contains(panel, secret) {
			t.Errorf("the panel gave a secret back: %s", panel)
		}
	}
	if !strings.Contains(panel, `"hint":"…cdef"`) || !strings.Contains(panel, `"passwordSet":true`) || !strings.Contains(panel, `"username":"me"`) {
		t.Errorf("panel: %s", panel)
	}
	post(h, "/api/settings/tmdb", `{"remove":true}`)
	if !strings.Contains(get(h, "/api/settings").Body.String(), `"tmdb":{"hint":"","set":false}`) {
		t.Error("removing the TMDB key")
	}

	m, err := newServer(config{root: t.TempDir(), owner: "a@x.com", host: host, state: t.TempDir(), member: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.root.Close() })
	if get(m.routes(), "/api/settings", func(r *http.Request) { r.Header.Set("Tailscale-User-Login", "a@x.com") }).Code != http.StatusNotFound {
		t.Error("the panel is the owner's")
	}
}

// "Check now" logs in afresh and says plainly when the login is wrong.
func TestSubtitlesCheckNow(t *testing.T) {
	mount, state := t.TempDir(), t.TempDir()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(srv.Close)
	cfg, _ := json.Marshal(subsConfig{APIKey: "k", Username: "u", Password: "wrong", APIURL: srv.URL})
	_ = os.WriteFile(filepath.Join(state, subsConfigFile), cfg, 0o600)
	_ = os.WriteFile(filepath.Join(state, subsNowFile), []byte("1"), 0o644)
	fetchSubtitles(state, mount, time.Unix(1_800_000_000, 0))
	var st subsStatus
	b, _ := os.ReadFile(filepath.Join(state, subsStatusFile))
	_ = json.Unmarshal(b, &st)
	if st.LoginOK == nil || *st.LoginOK || !strings.Contains(st.Error, "didn't accept") {
		t.Errorf("status: %s", b)
	}
	if _, err := os.Stat(filepath.Join(state, subsNowFile)); err == nil {
		t.Error("the request should be used up")
	}
}

// The subtitles pill asks for one video's subtitles, and only a library video's.
func TestSubtitlesOnDemand(t *testing.T) {
	s, h, root := setup(t)
	_ = os.MkdirAll(filepath.Join(root, ".nas_movies"), 0o755)
	_ = os.WriteFile(filepath.Join(root, ".nas_movies/Orbit.2021.mkv"), []byte("x"), 0o644)
	if w := post(h, "/api/subtitles/fetch", `{"path":".nas_movies/Orbit.2021.mkv"}`); w.Code == 200 || !strings.Contains(w.Body.String(), "Services") {
		t.Errorf("not set up: %d %s", w.Code, w.Body.String())
	}
	_ = os.WriteFile(filepath.Join(s.cfg.state, subsConfigFile), []byte(`{"apiKey":"k"}`), 0o600)
	if w := post(h, "/api/subtitles/fetch", `{"path":"Pictures/x.mkv"}`); w.Code == 200 {
		t.Error("only library videos")
	}
	if w := post(h, "/api/subtitles/fetch", `{"path":".nas_movies/Orbit.2021.mkv"}`); w.Code != 200 {
		t.Fatalf("ask: %d %s", w.Code, w.Body.String())
	}
	if left, _ := os.ReadDir(filepath.Join(s.cfg.state, subsWantDir)); len(left) != 1 {
		t.Error("the ask should be left for the health check")
	}
	_ = os.WriteFile(filepath.Join(root, ".nas_movies/Orbit.2021.en.srt"), []byte("1\n00:00:01,000 --> 00:00:02,000\nHi\n"), 0o644)
	if b := get(h, "/api/subtitles/fetch?path=.nas_movies%2FOrbit.2021.mkv").Body.String(); !strings.Contains(b, `"lang":"en"`) {
		t.Errorf("they've come: %s", b)
	}
}

// Subtitle files go inside the film as tracks named "<language> V-alt", replacing ours from before when they change,
// and keeping the film's date, in MKV and MP4 alike. Needs ffmpeg, so it runs where that is (the Pi).
func TestMuxSubtitles(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("no ffmpeg here")
	}
	for _, ext := range []string{".mkv", ".mp4"} {
		t.Run(ext, func(t *testing.T) { testMux(t, ext) })
	}
}

func testMux(t *testing.T, ext string) {
	s, _, root := setup(t)
	dir := filepath.Join(root, ".nas_movies/Film 2020")
	_ = os.MkdirAll(dir, 0o755)
	film := filepath.Join(dir, "Film.2020"+ext)
	if out, err := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "testsrc=duration=3:size=160x120:rate=10", "-f", "lavfi", "-i", "sine=duration=3",
		"-c:v", "mpeg4", "-c:a", "aac", "-shortest", film).CombinedOutput(); err != nil {
		t.Fatalf("sample: %v %s", err, out)
	}
	srt := "1\n00:00:00,500 --> 00:00:02,000\nHello\n"
	_ = os.WriteFile(filepath.Join(dir, "Film.2020.en.srt"), []byte(srt), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "Film.2020.eng.HI.srt"), []byte(srt), 0o644)
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	_ = os.Chtimes(film, old, old)
	s.changed()
	ctx := context.Background()
	titles := func() []string {
		p, err := probe(ctx, film)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, st := range p.Streams {
			if st.CodecType == "subtitle" {
				out = append(out, st.Title())
			}
		}
		sort.Strings(out)
		return out
	}
	if s.muxNext(ctx) != muxDid {
		t.Fatal("the film should get its subtitles")
	}
	if got := strings.Join(titles(), ","); got != "en V-alt,en V-alt (SDH)" {
		t.Errorf("tracks: %q (%v)", got, s.loadMux())
	}
	if st, _ := os.Stat(film); !st.ModTime().Equal(old) {
		t.Errorf("the film keeps its date: %v", st.ModTime())
	}
	s.changed()
	if s.muxNext(ctx) != muxNothing {
		t.Error("nothing more to do")
	}
	_ = os.WriteFile(filepath.Join(dir, "Film.2020.fr.srt"), []byte(srt), 0o644)
	s.changed()
	if s.muxNext(ctx) != muxDid {
		t.Fatal("a new subtitle file goes in too")
	}
	if got := strings.Join(titles(), ","); got != "en V-alt,en V-alt (SDH),fr V-alt" {
		t.Errorf("ours replaced, not added to: %q", got)
	}
}

// The library says whether a video's subtitles are inside it yet: being added, then inside once the record says so.
func TestLibrarySaysSubtitlesInside(t *testing.T) {
	s, h, root := setup(t)
	dir := filepath.Join(root, ".nas_movies/Film 2020")
	_ = os.MkdirAll(dir, 0o755)
	_ = os.WriteFile(filepath.Join(dir, "Film.2020.mkv"), []byte("film"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "Film.2020.en.srt"), []byte("1\n00:00:01,000 --> 00:00:02,000\nHi\n"), 0o644)
	if b := get(h, "/api/library").Body.String(); !strings.Contains(b, `"subsInside":"adding"`) {
		t.Errorf("before: %s", b)
	}
	p := ".nas_movies/Film 2020/Film.2020.mkv"
	s.saveMux(map[string]muxRecord{p: {Subs: s.subsKey(muxable(subtitlesFor(s.root, p))), At: 1}})
	s.changed()
	if b := get(h, "/api/library").Body.String(); !strings.Contains(b, `"subsInside":"inside"`) {
		t.Errorf("after: %s", b)
	}
}

// Each video's subtitles have a stage the app can show: asked for, then fetched, then inside.
func TestSubtitleStages(t *testing.T) {
	s, h, root := setup(t)
	dir := filepath.Join(root, ".nas_movies/Film 2020")
	_ = os.MkdirAll(dir, 0o755)
	_ = os.WriteFile(filepath.Join(dir, "Film.2020.mkv"), []byte("film"), 0o644)
	_ = os.WriteFile(filepath.Join(s.cfg.state, subsConfigFile), []byte(`{"apiKey":"k"}`), 0o600)
	p := ".nas_movies/Film 2020/Film.2020.mkv"
	stage := func() string {
		var d struct{ States map[string]map[string]string }
		_ = json.Unmarshal(get(h, "/api/subtitles/state?path="+url.QueryEscape(p)).Body.Bytes(), &d)
		return d.States[p]["stage"]
	}
	if got := stage(); got != "none" {
		t.Fatalf("at first: %s", got)
	}
	post(h, "/api/subtitles/fetch", `{"path":"`+p+`"}`)
	if got := stage(); got != "asked" {
		t.Errorf("once asked: %s", got)
	}
	_ = os.RemoveAll(filepath.Join(s.cfg.state, subsWantDir))
	_ = os.WriteFile(filepath.Join(dir, "Film.2020.en.srt"), []byte("1\n00:00:01,000 --> 00:00:02,000\nHi\n"), 0o644)
	if got := stage(); got != "fetched" {
		t.Errorf("once fetched: %s", got)
	}
	s.saveMux(map[string]muxRecord{p: {Subs: s.subsKey(muxable(subtitlesFor(s.root, p))), At: 1}})
	if got := stage(); got != "inside" {
		t.Errorf("once inside: %s", got)
	}
}

// Subtitles inside a video are offered as text Vault draws itself, pulled out once and kept; and pulled out ahead of
// time when the NAS is quiet.
func TestInsideSubtitles(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("no ffmpeg here")
	}
	s, h, root := setup(t)
	dir := filepath.Join(root, ".nas_movies/Inside 2020")
	_ = os.MkdirAll(dir, 0o755)
	srt := filepath.Join(t.TempDir(), "in.srt")
	_ = os.WriteFile(srt, []byte("1\n00:00:00,500 --> 00:00:02,000\nHello from inside\n"), 0o644)
	film := filepath.Join(dir, "Inside.2020.mkv")
	if out, err := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "testsrc=duration=3:size=160x120:rate=10", "-i", srt,
		"-map", "0", "-map", "1", "-c:v", "mpeg4", "-c:s", "srt", "-metadata:s:s:0", "language=eng", film).CombinedOutput(); err != nil {
		t.Fatalf("sample: %v %s", err, out)
	}
	p := ".nas_movies/Inside 2020/Inside.2020.mkv"
	w := get(h, "/api/subtitles?path="+url.QueryEscape(p))
	var list struct{ Subs []subtitle }
	_ = json.Unmarshal(w.Body.Bytes(), &list)
	if len(list.Subs) != 1 || list.Subs[0].Stream == nil || list.Subs[0].Lang != "en" || list.Subs[0].Path != p {
		t.Fatalf("subtitles inside: %s", w.Body)
	}
	w = get(h, "/api/subtitle.vtt?path="+url.QueryEscape(p)+"&stream="+strconv.Itoa(*list.Subs[0].Stream))
	if w.Code != 200 || !strings.HasPrefix(w.Body.String(), "WEBVTT") || !strings.Contains(w.Body.String(), "Hello from inside") {
		t.Fatalf("the track as text: %d %q", w.Code, w.Body)
	}
	st, _ := os.Stat(film)
	info, _ := s.root.Stat(p)
	if _, err := os.Stat(s.insideCache(p, info, *list.Subs[0].Stream)); err != nil || st == nil {
		t.Error("the track isn't kept")
	}
	if get(h, "/api/subtitle.vtt?path="+url.QueryEscape(p)+"&stream=x").Code == 200 {
		t.Error("a bad track number is served")
	}
	// Ahead of time: a fresh copy with nothing kept yet is done in the background.
	_ = os.RemoveAll(filepath.Join(s.cfg.state, "subcache"))
	old := time.Now().Add(-time.Hour)
	_ = os.Chtimes(film, old, old)
	s.changed()
	if !s.warmInside(context.Background()) {
		t.Fatal("nothing pulled out ahead of time")
	}
	if s.warmInside(context.Background()) {
		t.Error("pulled out again")
	}
}

// A finished download's videos get their subtitles without being asked; a day whose free downloads are used up only
// puts them off until later.
func TestSubtitlesForFinishedDownloads(t *testing.T) {
	mount, state := t.TempDir(), t.TempDir()
	_ = os.MkdirAll(filepath.Join(mount, ".nas_movies/Pilgrims (1999)"), 0o755)
	video := filepath.Join(mount, ".nas_movies/Pilgrims (1999)/Pilgrims.1999.1080p.mp4")
	f, _ := os.Create(video)
	_ = f.Truncate(1 << 20)
	f.Close()
	used := true
	var base string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		switch {
		case r.URL.Path == "/login":
			_, _ = w.Write([]byte(`{"token":"tok"}`))
		case r.URL.Path == "/subtitles":
			_, _ = w.Write([]byte(`{"data":[{"attributes":{"moviehash_match":true,"files":[{"file_id":2}]}}]}`))
		case r.URL.Path == "/download" && used:
			w.WriteHeader(406)
			_, _ = w.Write([]byte(`{"message":"used up","remaining":0}`))
		case r.URL.Path == "/download":
			_, _ = w.Write([]byte(`{"link":"` + base + `/file/2","remaining":18}`))
		case r.URL.Path == "/file/2":
			_, _ = w.Write([]byte("1\n00:00:01,000 --> 00:00:02,000\nHello\n"))
		}
	}))
	t.Cleanup(srv.Close)
	base = srv.URL
	cfg, _ := json.Marshal(subsConfig{APIKey: "k", Username: "u", Password: "p", APIURL: srv.URL})
	_ = os.WriteFile(filepath.Join(state, subsConfigFile), cfg, 0o600)

	s := &server{cfg: config{root: mount, state: state}}
	s.queueSubtitles(filepath.Join(mount, ".nas_movies"), []string{"Pilgrims (1999)/Pilgrims.1999.1080p.mp4"})
	queued, _ := os.ReadDir(filepath.Join(state, subsAutoDir))
	if len(queued) != 1 {
		t.Fatalf("the finished film is queued: %d", len(queued))
	}
	now := time.Now()
	fetchSubtitles(state, mount, now)
	if _, err := os.Stat(strings.TrimSuffix(video, ".mp4") + ".en.srt"); err == nil {
		t.Fatal("not before its turn")
	}
	fetchSubtitles(state, mount, now.Add(3*time.Minute))
	if left, _ := os.ReadDir(filepath.Join(state, subsAutoDir)); len(left) != 1 {
		t.Fatal("a used-up day keeps it in the queue")
	}
	used = false
	fetchSubtitles(state, mount, now.Add(7*time.Hour))
	if _, err := os.Stat(strings.TrimSuffix(video, ".mp4") + ".en.srt"); err != nil {
		t.Fatal("fetched once the day's downloads are back")
	}
	if left, _ := os.ReadDir(filepath.Join(state, subsAutoDir)); len(left) != 0 {
		t.Error("and then it leaves the queue")
	}
}
