package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"vault/helpers"
	"vault/playable"
	"vault/thumbs"
)

func TestLibraryOnlyUsesMediaFolders(t *testing.T) {
	s, h, root := setup(t)
	_ = os.MkdirAll(filepath.Join(root, ".nas_movies"), 0o755)
	_ = os.MkdirAll(filepath.Join(root, ".nas_tvshows/Hollow/Season 1"), 0o755)
	_ = os.WriteFile(filepath.Join(root, ".nas_movies/Dreamfall.2010.1080p.mkv"), []byte("x"), 0o644)
	_ = os.WriteFile(filepath.Join(root, ".nas_tvshows/Hollow/Season 1/Hollow.S01E01.mkv"), []byte("x"), 0o644)
	_ = os.WriteFile(filepath.Join(root, "Pictures/holiday.mp4"), []byte("x"), 0o644)
	_ = os.WriteFile(filepath.Join(root, ".nas_movies/Dreamfall.2010.720p.avi"), []byte("x"), 0o644)
	b := get(h, "/api/library").Body.String()
	if !strings.Contains(b, `"title":"Dreamfall","year":"2010","kind":"movie"`) || !strings.Contains(b, `"title":"Hollow"`) || !strings.Contains(b, `"season":1,"episode":1`) {
		t.Errorf("library: %s", b)
	}
	if strings.Count(b, `"title":"Dreamfall"`) != 1 || strings.Contains(b, ".avi") {
		t.Errorf("two formats should make one card, the mkv: %s", b)
	}
	if strings.Contains(b, "holiday") {
		t.Error("a personal clip is in the TV library")
	}
	// Extras, each with the series' name and no episode number, stay separate.
	_ = os.MkdirAll(filepath.Join(root, ".nas_tvshows/Hollow/Featurettes"), 0o755)
	_ = os.WriteFile(filepath.Join(root, ".nas_tvshows/Hollow/Featurettes/Gag Reel.mkv"), []byte("x"), 0o644)
	_ = os.WriteFile(filepath.Join(root, ".nas_tvshows/Hollow/Featurettes/Deleted Scenes.mkv"), []byte("x"), 0o644)
	s.changed()
	b = get(h, "/api/library").Body.String()
	if !strings.Contains(b, "Gag Reel.mkv") || !strings.Contains(b, "Deleted Scenes.mkv") {
		t.Errorf("each extra is its own: %s", b)
	}
}

// The older layout moves itself: Movies and TV Shows into the hidden folders, with progress and shares following.
func TestMoveToMediaFolders(t *testing.T) {
	s, h, root := setup(t)
	_ = os.MkdirAll(filepath.Join(root, ".nas_movies/Orbit 2021"), 0o755)
	_ = os.WriteFile(filepath.Join(root, ".nas_movies/Orbit 2021/Orbit.2021.mkv"), []byte("x"), 0o644)
	_ = os.MkdirAll(filepath.Join(root, ".nas_tvshows/Hollow"), 0o755)
	post(h, "/api/people/add", `{"login":"a@x.com","name":"Asha"}`)
	doc := loadUsers(s.cfg.state)
	doc.Shares = append(doc.Shares, share{Name: "Movies", Path: "Movies", Members: []string{"asha"}}, share{Name: "Trip", Members: []string{"asha"}})
	_ = saveUsers(s.cfg.state, doc)
	_ = os.WriteFile(filepath.Join(s.cfg.state, progressFile), []byte(`[{"path":".nas_movies/Orbit 2021/Orbit.2021.mkv","position":60}]`), 0o600)
	s.moveToMediaFolders()
	if _, err := os.Stat(filepath.Join(root, ".nas_movies/Orbit 2021/Orbit.2021.mkv")); err != nil {
		t.Error("the film should be in the hidden folder")
	}
	if _, err := os.Stat(filepath.Join(root, ".nas_tvshows/Hollow")); err != nil {
		t.Error("the series should be in the hidden folder")
	}
	for _, gone := range []string{"Movies", "TV Shows"} {
		if _, err := os.Stat(filepath.Join(root, gone)); err == nil {
			t.Errorf("%s should be gone once empty", gone)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(s.cfg.state, progressFile)); !strings.Contains(string(b), `".nas_movies/Orbit 2021/Orbit.2021.mkv"`) {
		t.Errorf("progress follows: %s", b)
	}
	doc = loadUsers(s.cfg.state)
	if len(doc.Shares) != 1 || doc.Shares[0].Name != "Trip" || !doc.Members[0].Media {
		t.Errorf("sharing Movies becomes media access: %+v", doc)
	}
	if b := get(h, "/api/photos").Body.String(); strings.Contains(b, "Orbit") {
		t.Errorf("films stay out of the Gallery: %s", b)
	}
	if b := get(h, "/api/search?q=orbit").Body.String(); strings.Contains(b, "Orbit") {
		t.Errorf("and out of Files search: %s", b)
	}
	if b := get(h, "/api/library").Body.String(); !strings.Contains(b, `"title":"Orbit"`) {
		t.Errorf("but in the library: %s", b)
	}
}

// Opening a film in VLC, which keeps its own place, marks it as started without losing a place known from before.
func TestOpenedInVLC(t *testing.T) {
	_, h, root := setup(t)
	_ = os.MkdirAll(filepath.Join(root, ".nas_movies"), 0o755)
	_ = os.WriteFile(filepath.Join(root, ".nas_movies/Orbit.2021.mkv"), []byte("x"), 0o644)
	_ = os.WriteFile(filepath.Join(root, ".nas_movies/Landfall.2016.mkv"), []byte("x"), 0o644)
	post(h, "/api/progress", `{"path":".nas_movies/Orbit.2021.mkv","position":1500,"duration":9000}`)
	post(h, "/api/progress", `{"path":".nas_movies/Orbit.2021.mkv","position":0,"duration":0,"device":"vlc"}`)
	post(h, "/api/progress", `{"path":".nas_movies/Landfall.2016.mkv","position":0,"duration":0,"device":"vlc"}`)
	b := get(h, "/api/progress").Body.String()
	if !strings.Contains(b, `"path":".nas_movies/Orbit.2021.mkv","position":1500,"duration":9000`) || !strings.Contains(b, `"path":".nas_movies/Landfall.2016.mkv","position":0,"duration":0`) || strings.Count(b, `"device":"vlc"`) != 2 {
		t.Errorf("progress: %s", b)
	}
}

// A series in a folder named for its season is still found by the show's name.
func TestSeasonFolderNames(t *testing.T) {
	_, h, root := setup(t)
	for _, f := range []string{".nas_tvshows/Lantern Coast - Away From Home - Season 1/Lantern Coast - Away From Home - S01E01 - The Pilot.mkv", ".nas_tvshows/Hollow.S02.1080p.WEB/Hollow.S02E01.mkv", ".nas_tvshows/Briefcase/Season 1/Briefcase.S01E01.mkv"} {
		_ = os.MkdirAll(filepath.Join(root, filepath.Dir(f)), 0o755)
		_ = os.WriteFile(filepath.Join(root, f), []byte("x"), 0o644)
	}
	b := get(h, "/api/library").Body.String()
	for _, want := range []string{`"title":"Lantern Coast - Away From Home","kind":"tv"`, `"title":"Hollow","kind":"tv"`, `"title":"Briefcase","kind":"tv"`} {
		if !strings.Contains(b, want) {
			t.Errorf("want %s in %s", want, b)
		}
	}
}

// A video's format is read once and kept: after a restart it's answered from what was kept, without reading the file.
func TestFormatIsKept(t *testing.T) {
	s, h, root := setup(t)
	_ = os.MkdirAll(filepath.Join(root, ".nas_movies"), 0o755)
	film := filepath.Join(root, ".nas_movies/Film.2020.mp4")
	_ = os.WriteFile(film, []byte("not really a film"), 0o644)
	st, _ := os.Stat(film)
	key := fmt.Sprintf("%s|%d|%d", ".nas_movies/Film.2020.mp4", st.Size(), st.ModTime().UnixNano())
	b, _ := json.Marshal(map[string]videoFormat{key: {Container: "mp4", Video: "h264", Tag: "avc1", Audio: "aac", V: formatVersion}})
	_ = os.WriteFile(filepath.Join(s.cfg.state, formatsFile), b, 0o600)
	got := get(h, "/api/media/format?path="+url.QueryEscape(".nas_movies/Film.2020.mp4")).Body.String()
	if !strings.Contains(got, `"video":"h264"`) || !strings.Contains(got, `"audio":"aac"`) {
		t.Errorf("the kept format: %s", got)
	}
}

// The Android app is downloaded from the NAS, by the owner and by everyone let in, with its version to compare.
func TestAndroidAppDownload(t *testing.T) {
	s, h, _ := setup(t)
	if get(h, "/api/app").Code != http.StatusNotFound || get(h, "/app/vault.apk").Code != http.StatusNotFound {
		t.Error("no app on the NAS yet: not found")
	}
	_ = os.MkdirAll(filepath.Join(s.cfg.state, "app"), 0o755)
	_ = os.WriteFile(filepath.Join(s.cfg.state, "app", "vault.apk"), []byte("PK apk"), 0o644)
	_ = os.WriteFile(filepath.Join(s.cfg.state, "app", "version.json"), []byte(`{"version":3,"name":"1.2"}`), 0o644)
	if b := get(h, "/api/app").Body.String(); !strings.Contains(b, `"version":3`) || !strings.Contains(b, `"name":"1.2"`) || !strings.Contains(b, `"size":6`) {
		t.Errorf("version: %s", b)
	}
	w := get(h, "/app/vault.apk")
	if w.Code != 200 || w.Header().Get("Content-Type") != "application/vnd.android.package-archive" || !strings.Contains(w.Header().Get("Content-Disposition"), "V-alt.apk") || w.Body.String() != "PK apk" {
		t.Errorf("apk: %d %v", w.Code, w.Header())
	}
	// Someone let in gets the owner's copy, not a missing one from their own Vault.
	if post(h, "/api/people/add", `{"login":"friend@gmail.com","name":"Asha"}`).Code != 200 {
		t.Fatal("add")
	}
	as := func(r *http.Request) { r.Header.Set("Tailscale-User-Login", "friend@gmail.com") }
	if w := get(h, "/app/vault.apk", as); w.Code != 200 || w.Body.String() != "PK apk" {
		t.Errorf("a person's download: %d %q", w.Code, w.Body.String())
	}
	if b := get(h, "/api/app", as).Body.String(); !strings.Contains(b, `"version":3`) {
		t.Errorf("a person's version check: %s", b)
	}
}

// A search can ask for a kind of file: "pdf" finds PDFs, "photos trip" photos named trip; names still match too.
func TestSearchByKind(t *testing.T) {
	_, h, root := setup(t)
	for p, data := range map[string]string{"Docs/invoice.pdf": "%PDF", "Docs/menu.pdf": "%PDF", "Pictures/trip.jpg": "x", "Pictures/home.jpg": "x", "Photos/readme.txt": "x"} {
		_ = os.MkdirAll(filepath.Join(root, filepath.Dir(p)), 0o755)
		_ = os.WriteFile(filepath.Join(root, p), []byte(data), 0o644)
	}
	names := func(q string) string {
		var res struct{ Entries []entry }
		_ = json.Unmarshal(get(h, "/api/search?q="+url.QueryEscape(q)).Body.Bytes(), &res)
		var out []string
		for _, e := range res.Entries {
			out = append(out, e.Name)
		}
		sort.Strings(out)
		return strings.Join(out, ",")
	}
	for q, want := range map[string]string{"pdf": "invoice.pdf,menu.pdf", "pdf invoice": "invoice.pdf", "photos trip": "trip.jpg", "photos": "Photos,home.jpg,trip.jpg", "menu": "menu.pdf"} {
		if got := names(q); got != want {
			t.Errorf("%q: %s, want %s", q, got, want)
		}
	}
}

// My List keeps titles to watch later, newest first, each once; posters only from the film database.
func TestMyList(t *testing.T) {
	_, h, _ := setup(t)
	add := func(body string) *httptest.ResponseRecorder { return post(h, "/api/mylist", body) }
	if w := add(`{"id":"movie:603","title":"Orbit","year":"1999","poster":"https://image.tmdb.org/t/p/w342/a.jpg","on":true}`); w.Code != 200 {
		t.Fatalf("add: %d %s", w.Code, w.Body)
	}
	add(`{"id":"tv:1399","title":"Tide Seekers","poster":"https://evil.example/x.jpg","on":true}`)
	add(`{"id":"movie:603","title":"Orbit","on":true}`)
	var got struct{ Items []myListItem }
	_ = json.Unmarshal(get(h, "/api/mylist").Body.Bytes(), &got)
	if len(got.Items) != 2 || got.Items[0].ID != "movie:603" || got.Items[1].Poster != "" || got.Items[1].Kind != "tv" {
		t.Fatalf("list: %+v", got.Items)
	}
	add(`{"id":"movie:603","title":"Orbit","on":false}`)
	_ = json.Unmarshal(get(h, "/api/mylist").Body.Bytes(), &got)
	if len(got.Items) != 1 || got.Items[0].ID != "tv:1399" {
		t.Fatalf("after removing: %+v", got.Items)
	}
	if w := add(`{"id":"x:1","title":"Bad","on":true}`); w.Code != 400 {
		t.Fatalf("bad id: %d", w.Code)
	}
}

// Scrubbing frames: asked for as a film starts, made then, and served as sheets of small frames. Needs ffmpeg.
func TestTrickplay(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("no ffmpeg here")
	}
	_, h, root := setup(t)
	dir := filepath.Join(root, ".nas_movies/Film 2020")
	_ = os.MkdirAll(dir, 0o755)
	if out, err := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "testsrc=duration=35:size=320x180:rate=10", "-c:v", "libx264", "-g", "20",
		filepath.Join(dir, "Film.2020.mkv")).CombinedOutput(); err != nil {
		t.Fatalf("sample: %v %s", err, out)
	}
	q := "/api/media/trickplay?path=" + url.QueryEscape(".nas_movies/Film 2020/Film.2020.mkv")
	var got struct {
		Ready bool
		Meta  thumbs.TrickMeta
	}
	for i := 0; i < 120 && !got.Ready; i++ {
		_ = json.Unmarshal(get(h, q).Body.Bytes(), &got)
		if !got.Ready {
			time.Sleep(250 * time.Millisecond)
		}
	}
	if !got.Ready || got.Meta.Count != 4 || got.Meta.Sheets != 1 || got.Meta.Interval != thumbs.TrickEvery {
		t.Fatalf("meta: %+v", got)
	}
	w := get(h, "/api/media/trickplay/sheet?n=1&path="+url.QueryEscape(".nas_movies/Film 2020/Film.2020.mkv"))
	if w.Code != 200 || w.Header().Get("Content-Type") != "image/jpeg" || w.Body.Len() < 1000 {
		t.Fatalf("sheet: %d %s %d", w.Code, w.Header().Get("Content-Type"), w.Body.Len())
	}
	if get(h, "/api/media/trickplay/sheet?n=2&path="+url.QueryEscape(".nas_movies/Film 2020/Film.2020.mkv")).Code != 404 {
		t.Fatal("no second sheet for a short film")
	}
}

// The film database key reaches everyone who opens Media, add-on or not, people let in included, who read it from
// the owner's settings.
func TestTMDBKeyForEveryone(t *testing.T) {
	s, h, _ := setup(t)
	_ = helpers.WriteJSONFile(filepath.Join(s.cfg.state, "tmdb.json"), map[string]string{"Key": "abc123"}, 0o600)
	if w := get(h, "/api/suggest-key"); w.Code != 200 || !strings.Contains(w.Body.String(), `"abc123"`) {
		t.Fatalf("owner: %d %s", w.Code, w.Body)
	}
	member := filepath.Join(s.cfg.state, "users", "dad")
	_ = os.MkdirAll(member, 0o700)
	s.cfg.state, s.cfg.member = member, true
	if w := get(h, "/api/suggest-key"); w.Code != 200 || !strings.Contains(w.Body.String(), `"abc123"`) {
		t.Fatalf("someone let in: %d %s", w.Code, w.Body)
	}
}

// Where it was left: every player carries on from resumeAt, which the NAS decides once.
func TestResumeAt(t *testing.T) {
	for _, c := range []struct {
		p    progress
		want float64
	}{
		{progress{Position: 600, Duration: 6000}, 600},
		{progress{Position: 30, Duration: 6000}, 0},                  // barely started
		{progress{Position: 5990, Duration: 6000}, 0},                // the last minute
		{progress{Position: 3000, Duration: 6000, Watched: true}, 0}, // watched
		{progress{Position: 600}, 600},                               // opened in VLC: no length known
	} {
		if got := c.p.resumeAt(); got != c.want {
			t.Errorf("%+v: %v, want %v", c.p, got, c.want)
		}
	}
	s, h, root := setup(t)
	_ = os.MkdirAll(filepath.Join(root, ".nas_movies"), 0o755)
	_ = os.WriteFile(filepath.Join(root, ".nas_movies/a.mp4"), []byte("x"), 0o644)
	post(h, "/api/progress", `{"path":".nas_movies/a.mp4","position":600,"duration":6000}`)
	if b := get(h, "/api/progress").Body.String(); !strings.Contains(b, `"resumeAt":600`) {
		t.Errorf("answer: %s", b)
	}
	if b, _ := os.ReadFile(filepath.Join(s.cfg.state, progressFile)); strings.Contains(string(b), "resumeAt") {
		t.Error("resumeAt is worked out, not kept")
	}
}

// The language wanted first is the owner's first subtitle language: a Hindi-first household gets Hindi subtitles
// on and listed first, and Hindi sound first when a film is repackaged.
func TestPreferredLanguage(t *testing.T) {
	s, h, root := setup(t)
	if b := get(h, "/api/me").Body.String(); !strings.Contains(b, `"lang":"en"`) {
		t.Fatalf("before any choice: %s", b)
	}
	if w := post(h, "/api/settings/opensubtitles", `{"apiKey":"abcdefghijklmnopqrstuvwxyz012345","languages":["hi","en"]}`); w.Code != 200 {
		t.Fatalf("settings: %d %s", w.Code, w.Body.String())
	}
	if b := get(h, "/api/me").Body.String(); !strings.Contains(b, `"lang":"hi"`) || !strings.Contains(b, `"langWords":["hi","hin","hindi"]`) {
		t.Errorf("after choosing Hindi: %s", b)
	}
	if b, _ := os.ReadFile(filepath.Join(s.cfg.state, languagesFile)); string(b) == "" || !strings.Contains(string(b), "hi") {
		t.Errorf("languages.json, for people's V-alts: %s", b)
	}
	dir := filepath.Join(root, ".nas_movies/Film")
	_ = os.MkdirAll(dir, 0o755)
	for _, n := range []string{"Film.mp4", "Film.en.srt", "Film.hi.srt"} {
		_ = os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o644)
	}
	if subs := subtitlesFor(s.root, ".nas_movies/Film/Film.mp4"); len(subs) != 2 || subs[0].Lang != "hi" {
		t.Errorf("Hindi first: %+v", subs)
	}
	if !preferredSound(playable.Stream{Tags: map[string]string{"language": "hin"}}) || preferredSound(playable.Stream{Tags: map[string]string{"language": "eng"}}) {
		t.Error("Hindi sound first")
	}
	t.Cleanup(func() { _ = saveLanguages(s.cfg.state, nil) })
}
