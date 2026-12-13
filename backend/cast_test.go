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
	"path/filepath"
	"strings"
	"testing"
	"time"
	"vault/install"
	"vault/links"
)

// "Play on TV" leaves a request the TV takes once; progress from either device lets the other carry on.
func TestCastAndProgress(t *testing.T) {
	s, h, root := setup(t)
	_ = os.MkdirAll(filepath.Join(root, ".nas_movies"), 0o755)
	_ = os.WriteFile(filepath.Join(root, ".nas_movies/Orbit.2021.1080p.mkv"), []byte("x"), 0o644)
	for _, bad := range []string{`{"path":"Pictures/a.txt"}`, `{"path":"../x.mkv"}`, `{"path":".nas_movies/missing.mkv"}`} {
		if post(h, "/api/cast", bad).Code == 200 {
			t.Errorf("cast accepted %s", bad)
		}
	}
	if b := get(h, "/api/cast").Body.String(); !strings.Contains(b, `"cast":null`) {
		t.Errorf("nothing to play yet: %s", b)
	}
	if w := post(h, "/api/progress", `{"path":".nas_movies/Orbit.2021.1080p.mkv","position":1200,"duration":9300,"device":"tv"}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"watched":false`) {
		t.Fatalf("progress: %d %s", w.Code, w.Body.String())
	}
	w := post(h, "/api/cast", `{"path":".nas_movies/Orbit.2021.1080p.mkv"}`)
	var c struct{ ID string }
	_ = json.Unmarshal(w.Body.Bytes(), &c)
	b := get(h, "/api/cast").Body.String()
	if c.ID == "" || !strings.Contains(b, `"path":".nas_movies/Orbit.2021.1080p.mkv"`) || !strings.Contains(b, `"resume":1200`) {
		t.Fatalf("the TV should see the request, with where to resume: %s", b)
	}
	post(h, "/api/cast/taken", `{"id":"`+c.ID+`"}`)
	if b := get(h, "/api/cast").Body.String(); !strings.Contains(b, `"cast":null`) {
		t.Errorf("taken once: %s", b)
	}
	// A request nobody takes in time is dropped.
	post(h, "/api/cast", `{"path":".nas_movies/Orbit.2021.1080p.mkv"}`)
	old, _ := json.Marshal(castRequest{ID: "x", Path: ".nas_movies/Orbit.2021.1080p.mkv", At: time.Now().Add(-3 * time.Minute).Unix()})
	_ = os.WriteFile(filepath.Join(s.cfg.state, castFile), old, 0o600)
	if b := get(h, "/api/cast").Body.String(); !strings.Contains(b, `"cast":null`) {
		t.Errorf("stale request: %s", b)
	}
	if w := post(h, "/api/progress", `{"path":".nas_movies/Orbit.2021.1080p.mkv","position":9200,"duration":9300}`); !strings.Contains(w.Body.String(), `"watched":true`) {
		t.Errorf("near the end counts as watched: %s", w.Body.String())
	}
	if post(h, "/api/progress", `{"path":".nas_movies/Orbit.2021.1080p.mkv","position":99999,"duration":9300}`).Code == 200 {
		t.Error("a position past the end")
	}
	if b := get(h, "/api/progress").Body.String(); !strings.Contains(b, `"device":"phone"`) || strings.Count(b, `"path"`) != 1 {
		t.Errorf("progress list: %s", b)
	}
}

// A Chromecast (the TV's cast receiver) may load a film from another origin; anything else still may not.
func TestCastReceiverMayLoadFilms(t *testing.T) {
	_, h, root := setup(t)
	_ = os.MkdirAll(filepath.Join(root, ".nas_movies"), 0o755)
	_ = os.WriteFile(filepath.Join(root, ".nas_movies/Film.2020.mp4"), []byte("film"), 0o644)
	cast := get(h, "/api/file?path=.nas_movies/Film.2020.mp4", func(r *http.Request) { r.Header.Set("User-Agent", "Mozilla/5.0 (Linux; Android 11) CrKey/1.56.500000") })
	if cast.Code != 200 || cast.Header().Get("Cross-Origin-Resource-Policy") != "cross-origin" {
		t.Errorf("cast receiver: %d %q", cast.Code, cast.Header().Get("Cross-Origin-Resource-Policy"))
	}
	page := get(h, "/api/file?path=.nas_movies/Film.2020.mp4")
	if page.Header().Get("Cross-Origin-Resource-Policy") != "same-origin" {
		t.Errorf("anyone else: %q", page.Header().Get("Cross-Origin-Resource-Policy"))
	}
	other := get(h, "/api/library", func(r *http.Request) { r.Header.Set("User-Agent", "CrKey/1.56") })
	if other.Header().Get("Cross-Origin-Resource-Policy") != "same-origin" {
		t.Error("only the film and its subtitles are opened up")
	}
}

// Play on TV from the player: where it was and which subtitles go with it; the sender learns when the TV takes it,
// and whether there's a TV at all.
func TestPlayOnTVFromPlayer(t *testing.T) {
	_, h, root := setup(t)
	_ = os.MkdirAll(filepath.Join(root, ".nas_movies"), 0o755)
	_ = os.WriteFile(filepath.Join(root, ".nas_movies/Orbit.2021.1080p.mkv"), []byte("x"), 0o644)
	_ = os.WriteFile(filepath.Join(root, ".nas_movies/Orbit.2021.1080p.en.srt"), []byte("1\n"), 0o644)
	status := func(id string) (st struct {
		Taken, Pending bool
		TvSeen         int64
	}) {
		_ = json.Unmarshal(get(h, "/api/cast/status?id="+id).Body.Bytes(), &st)
		return
	}
	if st := status(""); st.TvSeen != -1 {
		t.Errorf("no TV yet: %+v", st)
	}
	if post(h, "/api/cast", `{"path":".nas_movies/Orbit.2021.1080p.mkv","subtitle":"../etc/passwd"}`).Code == 200 {
		t.Error("a path outside the NAS was taken as subtitles")
	}
	w := post(h, "/api/cast", `{"path":".nas_movies/Orbit.2021.1080p.mkv","resume":754.5,"subtitle":""}`)
	var c struct{ ID string }
	_ = json.Unmarshal(w.Body.Bytes(), &c)
	if st := status(c.ID); !st.Pending || st.Taken {
		t.Errorf("waiting for the TV: %+v", st)
	}
	b := get(h, "/api/cast").Body.String() // the TV asks
	if !strings.Contains(b, `"resume":754.5`) || !strings.Contains(b, `"subtitle":""`) {
		t.Errorf("the TV gets where it was, with subtitles off: %s", b)
	}
	if st := status(c.ID); st.TvSeen < 0 || st.TvSeen > 2 {
		t.Errorf("the TV was just seen: %+v", st)
	}
	post(h, "/api/cast/taken", `{"id":"`+c.ID+`"}`)
	if st := status(c.ID); !st.Taken || st.Pending {
		t.Errorf("taken: %+v", st)
	}
}

// A film for a TV off the tailnet: refused as it is, made ready, then cast by a link the TV can reach, subtitles too.
func TestCastToOldChromecast(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("no ffmpeg here")
	}
	s, h, root := setup(t)
	dir := filepath.Join(root, ".nas_movies/Old TV 2020")
	_ = os.MkdirAll(dir, 0o755)
	srt := filepath.Join(t.TempDir(), "in.srt")
	_ = os.WriteFile(srt, []byte("1\n00:00:00,500 --> 00:00:02,000\nHello from inside\n"), 0o644)
	film := filepath.Join(dir, "Old.TV.2020.mkv")
	if out, err := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "testsrc=duration=4:size=160x120:rate=10", "-f", "lavfi", "-i", "sine=duration=4",
		"-i", srt, "-map", "0", "-map", "1", "-map", "2", "-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "ac3", "-c:s", "srt", "-metadata:s:s:0", "language=eng", film).CombinedOutput(); err != nil {
		t.Fatalf("sample: %v %s", err, out)
	}
	_ = os.WriteFile(filepath.Join(dir, "Old.TV.2020.fr.srt"), []byte("1\n00:00:00,500 --> 00:00:02,000\nBonjour\n"), 0o644)
	p := ".nas_movies/Old TV 2020/Old.TV.2020.mkv"
	post(h, "/api/progress", `{"path":"`+p+`","position":2,"duration":4}`)

	w := post(h, "/api/cast/link", `{"path":"`+p+`"}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"prepare":true`) || !strings.Contains(w.Body.String(), "AAC") {
		t.Fatalf("an MKV with AC-3 sound: %d %s", w.Code, w.Body)
	}
	if w := post(h, "/api/cast/prepare", `{"path":"`+p+`"}`); w.Code != 200 {
		t.Fatalf("prepare: %d %s", w.Code, w.Body)
	}
	var st struct{ State, New, Error string }
	for i := 0; i < 100 && st.State != "done" && st.State != "failed"; i++ {
		time.Sleep(200 * time.Millisecond)
		_ = json.Unmarshal(get(h, "/api/cast/prepare?path="+url.QueryEscape(p)).Body.Bytes(), &st)
	}
	np := ".nas_movies/Old TV 2020/Old.TV.2020.mp4"
	if st.State != "done" || st.New != np {
		t.Fatalf("prepared: %+v", st)
	}
	if _, err := os.Stat(film); err == nil {
		t.Error("the MKV is still there beside its MP4")
	}
	if f := readFormat(context.Background(), filepath.Join(root, np)); f.Video != "h264" || f.Audio != "aac" || len(f.Subs) != 1 {
		t.Errorf("the MP4: %+v", f)
	}
	if !strings.Contains(get(h, "/api/progress").Body.String(), np) {
		t.Error("where it was left didn't follow it")
	}

	w = post(h, "/api/cast/link", `{"path":"`+np+`","track":2}`)
	var link struct {
		URL    string
		Tracks []struct {
			URL, Lang string
			Stream    *int
		}
	}
	_ = json.Unmarshal(w.Body.Bytes(), &link)
	if w.Code != 200 || !strings.Contains(link.URL, ":"+install.LinksPort+"/s/") || !strings.HasSuffix(link.URL, "/raw/Old.TV.2020.mp4") || len(link.Tracks) != 2 {
		t.Fatalf("link: %d %s", w.Code, w.Body)
	}
	if b := get(h, "/api/links?path="+url.QueryEscape(np)).Body.String(); strings.Contains(b, "Old.TV") {
		t.Errorf("a cast's link is listed among the person's links: %s", b)
	}
	pub := links.Handler(s.cfg.state, root, t.TempDir(), linkSubtitles)
	open := func(u string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", u[strings.Index(u, "/s/"):], nil)
		r.Header.Set("Range", "bytes=0-99")
		pub.ServeHTTP(w, r)
		return w
	}
	if w := open(link.URL); w.Code != http.StatusPartialContent || w.Header().Get("Content-Type") != "video/mp4" || w.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Errorf("the film for the TV: %d %v", w.Code, w.Header())
	}
	for _, tr := range link.Tracks {
		want := map[bool]string{true: "Hello from inside", false: "Bonjour"}[tr.Stream != nil]
		if w := open(tr.URL); !strings.HasPrefix(w.Body.String(), "WEBVTT") || !strings.Contains(w.Body.String(), want) {
			t.Errorf("subtitles %s: %d %q", tr.URL, w.Code, w.Body)
		}
	}
	if w := open(link.URL[:strings.Index(link.URL, "/raw/")] + "/vtt/f/9"); w.Code != 404 {
		t.Errorf("a subtitle that isn't there: %d", w.Code)
	}
}

// A cast link's subtitles are the ones the phone was shown, in that order: the link server, which doesn't share
// V-alt's language choice, still hands the TV the one picked.
func TestCastLinkSubtitlesFollowThePhone(t *testing.T) {
	s, h, root := setup(t)
	dir := filepath.Join(root, ".nas_movies/Film 2020")
	_ = os.MkdirAll(dir, 0o755)
	film := filepath.Join(dir, "Film.2020.mp4")
	_ = os.WriteFile(film, []byte("not really a film"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "Film.2020.en.srt"), []byte("1\n00:00:00,500 --> 00:00:02,000\nHello\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "Film.2020.hi.srt"), []byte("1\n00:00:00,500 --> 00:00:02,000\nNamaste\n"), 0o644)
	p := ".nas_movies/Film 2020/Film.2020.mp4"
	st, _ := os.Stat(film)
	key := fmt.Sprintf("%s|%d|%d", p, st.Size(), st.ModTime().UnixNano())
	b, _ := json.Marshal(map[string]videoFormat{key: {Container: "mp4", Video: "h264", Tag: "avc1", Audio: "aac", V: formatVersion}})
	_ = os.WriteFile(filepath.Join(s.cfg.state, formatsFile), b, 0o600)
	// The owner reads Hindi first.
	_ = saveLanguages(s.cfg.state, []string{"hi", "en"})
	useLanguagesOf(s.cfg.state)
	w := post(h, "/api/cast/link", `{"path":"`+p+`"}`)
	var link struct {
		Tracks []struct{ URL, Lang string }
	}
	_ = json.Unmarshal(w.Body.Bytes(), &link)
	if w.Code != 200 || len(link.Tracks) != 2 {
		t.Fatalf("link: %d %s", w.Code, w.Body)
	}
	// The link server runs on its own, with no language choice: English first.
	useLanguagesOf(t.TempDir())
	defer useLanguagesOf(s.cfg.state)
	pub := links.Handler(s.cfg.state, root, t.TempDir(), linkSubtitles)
	for _, tr := range link.Tracks {
		r := httptest.NewRequest("GET", tr.URL[strings.Index(tr.URL, "/s/"):], nil)
		rec := httptest.NewRecorder()
		pub.ServeHTTP(rec, r)
		want := map[string]string{"hi": "Namaste", "en": "Hello"}[tr.Lang]
		if want == "" || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("the %s track gave the TV: %d %q", tr.Lang, rec.Code, rec.Body)
		}
	}
}
