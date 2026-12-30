package main

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestTokenAndTell(t *testing.T) {
	state := t.TempDir()
	r := httptest.NewRequest("POST", "/", nil)
	if Verify(r, state) {
		t.Fatal("with no secret yet, nothing passes")
	}
	tok := MakeToken(state)
	if len(tok) < 32 || MakeToken(state) != tok || Token(state) != tok {
		t.Fatal("the secret is made once and kept")
	}
	r.Header.Set(Header, tok[:len(tok)-1]+"x")
	if Verify(r, state) {
		t.Fatal("a wrong secret passed")
	}
	got := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if Verify(r, state) {
			got = r.URL.Path
		}
	}))
	defer srv.Close()
	if err := Tell(srv.Listener.Addr().String(), state, "/internal/changed", nil); err != nil || got != "/internal/changed" {
		t.Fatalf("tell: %v %q", err, got)
	}
}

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
	if w.Code != 200 || !strings.Contains(link.URL, ":"+LinksPort+"/s/") || !strings.HasSuffix(link.URL, "/raw/Old.TV.2020.mp4") || len(link.Tracks) != 2 {
		t.Fatalf("link: %d %s", w.Code, w.Body)
	}
	if b := get(h, "/api/links?path="+url.QueryEscape(np)).Body.String(); strings.Contains(b, "Old.TV") {
		t.Errorf("a cast's link is listed among the person's links: %s", b)
	}
	pub := Handler(s.cfg.state, root, t.TempDir(), linkSubtitles)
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
	pub := Handler(s.cfg.state, root, t.TempDir(), linkSubtitles)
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

// Downloads is an add-on: off until the owner turns it on (a search service set up by hand doesn't count), refused
// while off, and switched by the owner only. The app learns which from /api/me.
func TestDownloadsAddon(t *testing.T) {
	s, h, root := setup(t)
	for _, p := range []string{"/api/torrents", "/api/sites", "/api/torrent-search?q=x"} {
		if w := get(h, p); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "add-on is off") {
			t.Errorf("%s while off: %d %s", p, w.Code, w.Body.String())
		}
	}
	if b := get(h, "/api/me").Body.String(); !strings.Contains(b, `"downloads":false`) {
		t.Errorf("me while off: %s", b)
	}
	if w := post(h, "/api/addons", `{"downloads":true}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"downloads":true`) {
		t.Fatalf("turning it on: %d %s", w.Code, w.Body.String())
	}
	if get(h, "/api/sites").Code != http.StatusServiceUnavailable || !strings.Contains(get(h, "/api/me").Body.String(), `"downloads":true`) {
		t.Error("on, with the add-on not running: V-alt says so, and the app is told it's on")
	}
	// Get on every title is its own choice, off until the owner turns it on, and the app is told.
	if !strings.Contains(get(h, "/api/me").Body.String(), `"getEverywhere":false`) {
		t.Error("Get on every title should start off")
	}
	if w := post(h, "/api/addons", `{"getEverywhere":true}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"downloads":true,"getEverywhere":true`) || !strings.Contains(get(h, "/api/me").Body.String(), `"getEverywhere":true`) {
		t.Errorf("turning on Get on every title: %d %s", w.Code, w.Body.String())
	}
	// Running, the add-on answers its requests, once they've passed Vault's own checks.
	var mu sync.Mutex
	var reached []string
	seen := func() []string { mu.Lock(); defer mu.Unlock(); return slices.Clone(reached) }
	addon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		reached = append(reached, r.Method+" "+r.URL.Path)
		mu.Unlock()
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	t.Cleanup(addon.Close)
	prev := downloadsAddr
	downloadsAddr = strings.TrimPrefix(addon.URL, "http://")
	t.Cleanup(func() { downloadsAddr = prev })
	s.downloads = s.toDownloads()
	if w := get(h, "/api/sites"); w.Code != 200 || w.Body.String() != `{"items":[]}` {
		t.Errorf("through to the add-on: %d %s", w.Code, w.Body.String())
	}
	if w := post(h, "/api/torrents/action", `{"id":1,"action":"pause"}`, func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") }); w.Code != http.StatusForbidden || len(seen()) != 1 {
		t.Errorf("a request from another site never reaches the add-on: %d %v", w.Code, seen())
	}
	// Trashing something from the library tells the add-on, so it forgets the download.
	_ = os.MkdirAll(filepath.Join(root, ".nas_movies/Film 2024"), 0o755)
	if post(h, "/api/trash/batch", `{"paths":[".nas_movies/Film 2024"],"confirm":true}`).Code != 200 {
		t.Fatal("trash")
	}
	for i := 0; i < 50 && len(seen()) < 2; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if got := seen(); len(got) < 2 || got[1] != "POST /internal/forget" {
		t.Errorf("trash tells the add-on: %v", got)
	}
	post(h, "/api/addons", `{"downloads":false}`)
	if get(h, "/api/sites").Code != http.StatusNotFound {
		t.Error("off again")
	}
	// A search service set up by hand isn't a choice: Downloads stays off until the owner turns it on.
	old := t.TempDir()
	_ = os.WriteFile(filepath.Join(old, "search.json"), []byte(`{"url":"http://127.0.0.1:9117","key":"k"}`), 0o600)
	if addonsOf(old).Downloads || addonsOf(t.TempDir()).Downloads {
		t.Error("Downloads is off until the owner turns it on")
	}
}

// An MKV with AC-3 sound becomes an MP4 with AAC, keeping its date and its subtitles; the original goes to the Trash.
// Needs ffmpeg, so it runs where that is (the Pi).
func TestPlayEverywhere(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("no ffmpeg here")
	}
	s, _, root := setup(t)
	dir := filepath.Join(root, ".nas_movies/Film 2020")
	_ = os.MkdirAll(dir, 0o755)
	film := filepath.Join(dir, "Film.2020.mkv")
	srt := filepath.Join(dir, "in.srt")
	_ = os.WriteFile(srt, []byte("1\n00:00:00,500 --> 00:00:02,000\nHello\n"), 0o644)
	if out, err := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "testsrc=duration=3:size=160x120:rate=10", "-f", "lavfi", "-i", "sine=duration=3",
		"-i", srt, "-map", "0", "-map", "1", "-map", "2", "-c:v", "libx264", "-c:a", "ac3", "-c:s", "srt", "-shortest", film).CombinedOutput(); err != nil {
		t.Fatalf("sample: %v %s", err, out)
	}
	_ = os.Remove(srt)
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	_ = os.Chtimes(film, old, old)
	ctx := context.Background()
	if f := readFormat(ctx, film); !Repackageable(f.plays()) {
		t.Fatalf("an MKV with AC-3 should need it: %+v", f)
	}
	s.changeQueue(func(m map[string]asked) {
		clear(m)
		maps.Copy(m, map[string]asked{".nas_movies/Film 2020/Film.2020.mkv": "waiting"})
	})
	if !s.everywhereWaiting() || !s.everywhereNext(ctx) {
		t.Fatal("the film should be written again")
	}
	if got := s.queued(); got[".nas_movies/Film 2020/Film.2020.mp4"] != "done" {
		t.Fatalf("state: %v", got)
	}
	mp4 := filepath.Join(dir, "Film.2020.mp4")
	f := readFormat(ctx, mp4)
	if f.Video != "h264" || f.Audio != "aac" || Repackageable(f.plays()) {
		t.Fatalf("new file: %+v", f)
	}
	p, _ := probe(ctx, mp4)
	subs := 0
	for _, st := range p.Streams {
		if st.CodecType == "subtitle" {
			subs++
		}
	}
	if subs != 1 {
		t.Fatalf("subtitles: %d", subs)
	}
	if st, _ := os.Stat(mp4); !st.ModTime().Equal(old) {
		t.Fatalf("date: %v", st.ModTime())
	}
	if _, err := os.Stat(film); err == nil {
		t.Fatal("the original should have left")
	}
	if items, _ := s.trashItems(); len(items) != 1 {
		t.Fatalf("trash: %d", len(items))
	}
	if s.everywhereWaiting() {
		t.Fatal("nothing should be waiting")
	}
}

// With nightly conversions on, what won't play everywhere is queued by itself and converted, the original kept 3 days.
func TestPlayEverywhereNightly(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("no ffmpeg here")
	}
	s, h, root := setup(t)
	s.work.Sensors.Night = func() bool { return true }
	_ = WriteJSONFile(filepath.Join(s.cfg.state, everywhereNightlyFile), everywhereNightly{On: true}, 0o644)
	dir := filepath.Join(root, ".nas_movies/New 2026")
	_ = os.MkdirAll(dir, 0o755)
	if out, err := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "testsrc=duration=3:size=160x120:rate=10", "-f", "lavfi", "-i", "sine=duration=3",
		"-c:v", "libx264", "-c:a", "aac", "-shortest", filepath.Join(dir, "New.2026.mkv")).CombinedOutput(); err != nil {
		t.Fatalf("sample: %v %s", err, out)
	}
	s.changed()
	ctx := context.Background()
	s.queueNightly(ctx)
	if got := s.queued()[".nas_movies/New 2026/New.2026.mkv"]; got != "auto" {
		t.Fatalf("queued as %q", got)
	}
	// Asked for by hand while it waits for the night: moved up, to be done as soon as the NAS is quiet; asked again,
	// said to be on its way (never "already plays everywhere").
	for i, want := range []string{`"queued":1`, `"pending":1`} {
		w := post(h, "/api/everywhere", `{"paths":[".nas_movies/New 2026/New.2026.mkv"]}`)
		if w.Code != 200 || !strings.Contains(w.Body.String(), want) {
			t.Fatalf("ask %d: %d %s", i+1, w.Code, w.Body.String())
		}
	}
	if got := s.queued()[".nas_movies/New 2026/New.2026.mkv"]; got != "waiting" {
		t.Fatalf("asked by hand, it should be done first: %q", got)
	}
	s.changeQueue(func(m map[string]asked) {
		clear(m)
		maps.Copy(m, map[string]asked{".nas_movies/New 2026/New.2026.mkv": "auto"})
	}) // and back to the night, for the rest
	if !s.everywhereNext(ctx) {
		t.Fatal("it should be converted")
	}
	if _, err := os.Stat(filepath.Join(dir, "New.2026.mp4")); err != nil {
		t.Fatal(err)
	}
	items, _ := s.trashItems()
	if len(items) != 1 || items[0].Keep != autoKeepDays {
		t.Fatalf("trash: %+v", items)
	}
}

// A job stepping aside is frozen, not killed, and let go again (here, when the job is called off).
func TestPauseFreezesTheJob(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("reads /proc")
	}
	s, _, _ := setup(t)
	c := exec.Command("sleep", "30")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	defer c.Process.Kill()
	state := func() string {
		b, _ := os.ReadFile(fmt.Sprintf("/proc/%d/stat", c.Process.Pid))
		f := strings.Fields(string(b))
		if len(f) < 3 {
			return ""
		}
		return f[2]
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan bool)
	go func() { done <- s.pauseUntilQuiet(ctx, c.Process.Pid, "busy") }()
	time.Sleep(500 * time.Millisecond)
	if st := state(); st != "T" {
		t.Fatalf("paused, it should be stopped: %q", st)
	}
	cancel()
	<-done
	time.Sleep(200 * time.Millisecond)
	if st := state(); st == "T" {
		t.Fatal("let go, it should run again")
	}
}

// Conversions as they stand: the queue in order (by hand first), and what's being converted with how far it's got,
// read the same by a person's Vault from the owner's state.
func TestEverywhereStatus(t *testing.T) {
	s, h, _ := setup(t)
	s.changeQueue(func(m map[string]asked) {
		clear(m)
		maps.Copy(m, map[string]asked{".nas_movies/B/B.mkv": "auto", ".nas_movies/A/A.mkv": "auto", ".nas_movies/C/C.mkv": "waiting", ".nas_movies/D/D.mp4": "done"})
	})
	end := s.convStart(".nas_movies/A/A.mkv")
	s.convDone(0.42)
	s.convWrite(true)
	w := get(h, "/api/everywhere/status")
	var st struct {
		Now *struct {
			Path string
			Done float64
		}
		Queue []struct{ Path, How string }
		Wait  string
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &st) != nil {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if st.Now == nil || st.Now.Path != ".nas_movies/A/A.mkv" || st.Now.Done < 0.41 {
		t.Fatalf("now: %+v", st.Now)
	}
	if len(st.Queue) != 2 || st.Queue[0].Path != ".nas_movies/C/C.mkv" || st.Queue[1].Path != ".nas_movies/B/B.mkv" {
		t.Fatalf("queue, by hand first and without the one converting: %+v", st.Queue)
	}
	end()
	other := s.convStart(".nas_movies/C/C.mkv")
	end() // an older job ending doesn't clear a newer one
	if convCur == nil || convCur.Path != ".nas_movies/C/C.mkv" {
		t.Fatal("a newer conversion should stay shown")
	}
	other()
	if _, err := os.Stat(filepath.Join(s.cfg.state, everywhereNowFile)); !os.IsNotExist(err) {
		t.Fatal("nothing converting: no file")
	}
}

// How far a conversion has read through the original, from /proc: what its progress is shown by.
func TestReadPos(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("reads /proc")
	}
	p := filepath.Join(t.TempDir(), "film.mkv")
	_ = os.WriteFile(p, make([]byte, 100000), 0o644)
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	_, _ = f.Seek(40000, 0)
	if got := readPos(os.Getpid(), p); got != 40000 {
		t.Fatalf("read position: %d", got)
	}
}

// A job paused for something passing (thumbnails being made) carries on once it's over, the drive warm but under
// the pause point; only a job paused for heat waits for the drive to be back at the starting point.
func TestPauseResumesForItsReason(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("reads /proc")
	}
	was := pauseEvery
	pauseEvery = 50 * time.Millisecond
	t.Cleanup(func() { pauseEvery = was })
	s, _, _ := setup(t)
	calmPi(s)
	temp := func(c int) {
		_ = WriteJSONFile(filepath.Join(s.cfg.state, "health.json"), map[string]any{"drive": map[string]any{"tempC": c}}, 0o644)
	}
	stopped := func(pid int) bool {
		b, _ := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		f := strings.Fields(string(b))
		return len(f) > 2 && f[2] == "T"
	}
	run := func(why string) (*exec.Cmd, chan bool) {
		c := exec.Command("sleep", "30")
		_ = c.Start()
		done := make(chan bool, 1)
		go func() { done <- s.pauseUntilQuiet(context.Background(), c.Process.Pid, why) }()
		time.Sleep(200 * time.Millisecond)
		return c, done
	}
	temp(50)
	s.thumbs.Foreground.Add(1)
	c, done := run("previews")
	if !stopped(c.Process.Pid) {
		t.Fatal("paused while previews are made")
	}
	s.thumbs.Foreground.Add(-1)
	select {
	case ok := <-done:
		if !ok || stopped(c.Process.Pid) {
			t.Fatal("it should carry on once the previews are made, at 50°C")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("still paused after the previews, at 50°C")
	}
	_ = c.Process.Kill()
	// Paused for heat: 50°C isn't cool enough; 48°C is.
	c, done = run("hot")
	time.Sleep(300 * time.Millisecond)
	if !stopped(c.Process.Pid) {
		t.Fatal("paused for heat, it should wait at 50°C")
	}
	temp(48)
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("at 48°C it should carry on")
	}
	_ = c.Process.Kill()
}

// calmPi has the machine running the tests count as idle, so a test sees only the drive's rules.
func calmPi(s *server) {
	s.work.Sensors.CPUTempC = func() (float64, bool) { return 0, false }
	s.work.Sensors.Load1 = func() (float64, bool) { return 0, false }
	s.work.Sensors.PowerShort = func() bool { return false }
}

// The Mac helper: only with the key; it's handed the film an older Chromecast can't show, can fetch only that one,
// and a copy that isn't right is refused (the film kept); a good copy takes the film's place, the original in the
// Trash; one it gives up on isn't handed out again. Needs ffmpeg, so it runs where that is (the Pi).
func TestMacHelper(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("no ffmpeg here")
	}
	s, _, root := setup(t)
	key := strings.Repeat("k", 40)
	_ = os.WriteFile(filepath.Join(s.cfg.state, macTokenFile), []byte(key+"\n"), 0o600)
	dir := filepath.Join(root, ".nas_movies/Film 2020")
	_ = os.MkdirAll(dir, 0o755)
	film := filepath.Join(dir, "Film.2020.mkv")
	sample := func(out, codec string) {
		t.Helper()
		if b, err := exec.Command("ffmpeg", "-v", "error", "-y", "-f", "lavfi", "-i", "testsrc=duration=3:size=320x240:rate=10", "-f", "lavfi", "-i", "sine=duration=3",
			"-c:v", codec, "-pix_fmt", "yuv420p", "-c:a", "aac", "-shortest", out).CombinedOutput(); err != nil {
			t.Fatalf("sample: %v %s", err, b)
		}
	}
	sample(film, "mpeg4") // a picture an older Chromecast can't show
	s.changed()
	ctx := context.Background()
	st, _ := os.Stat(film)
	s.formatFor(ctx, ".nas_movies/Film 2020/Film.2020.mkv", st)
	h := s.macHandler()
	call := func(method, target, k string, body io.Reader) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, target, body)
		if k != "" {
			r.Header.Set("Authorization", "Bearer "+k)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if w := call("GET", "/mac/next", "wrong", nil); w.Code != http.StatusForbidden {
		t.Fatalf("without the key: %d", w.Code)
	}
	w := call("GET", "/mac/next", key, nil)
	var next struct{ Path string }
	_ = json.Unmarshal(w.Body.Bytes(), &next)
	if next.Path != ".nas_movies/Film 2020/Film.2020.mkv" {
		t.Fatalf("handed out: %d %s", w.Code, w.Body)
	}
	if w := call("GET", "/mac/file?path="+url.QueryEscape(".nas_movies/other.mkv"), key, nil); w.Code != http.StatusForbidden {
		t.Errorf("only the film handed out can be fetched: %d", w.Code)
	}
	if w := call("GET", "/mac/file?path="+url.QueryEscape(next.Path), key, nil); w.Code != http.StatusOK || int64(w.Body.Len()) != st.Size() {
		t.Errorf("fetching the film: %d, %d bytes", w.Code, w.Body.Len())
	}
	if w := call("POST", "/mac/progress", key, strings.NewReader(`{"path":"`+next.Path+`","stage":"converting","done":0.5}`)); w.Code != http.StatusOK {
		t.Errorf("progress: %d %s", w.Code, w.Body)
	}
	if hs, _ := s.everywhereStatus()["helpers"].([]macNow); len(hs) != 1 || hs[0].Done != 0.5 || hs[0].Device != "Mac" {
		t.Errorf("the film's page shows the Mac at it: %v", s.everywhereStatus()["helpers"])
	}
	// A copy that's still not something an older Chromecast shows: refused, the film kept.
	bad := filepath.Join(t.TempDir(), "bad.mp4")
	sample(bad, "mpeg4")
	f, _ := os.Open(bad)
	if w := call("PUT", "/mac/result?path="+url.QueryEscape(next.Path), key, f); w.Code != http.StatusUnprocessableEntity {
		t.Errorf("a wrong copy is refused: %d %s", w.Code, w.Body)
	}
	f.Close()
	if _, err := os.Stat(film); err != nil {
		t.Fatal("the film is kept when the copy is wrong")
	}
	good := filepath.Join(t.TempDir(), "good.mp4")
	sample(good, "libx264")
	f, _ = os.Open(good)
	w = call("PUT", "/mac/result?path="+url.QueryEscape(next.Path), key, f)
	f.Close()
	if w.Code != http.StatusOK {
		t.Fatalf("a good copy: %d %s", w.Code, w.Body)
	}
	if _, err := os.Stat(filepath.Join(dir, "Film.2020.mp4")); err != nil {
		t.Error("the copy takes the film's place, as an MP4")
	}
	if _, err := os.Stat(film); err == nil {
		t.Error("the original goes to the Trash")
	}
	// One it gives up on: not handed out again.
	other := filepath.Join(dir, "Other.2021.mkv")
	sample(other, "mpeg4")
	s.changed()
	st, _ = os.Stat(other)
	s.formatFor(ctx, ".nas_movies/Film 2020/Other.2021.mkv", st)
	w = call("GET", "/mac/next", key, nil)
	_ = json.Unmarshal(w.Body.Bytes(), &next)
	if w := call("POST", "/mac/failed", key, strings.NewReader(`{"path":"`+next.Path+`","why":"ffmpeg failed"}`)); w.Code != http.StatusOK {
		t.Fatalf("failed: %d", w.Code)
	}
	if w := call("GET", "/mac/next", key, nil); w.Code != http.StatusNoContent {
		t.Errorf("nothing left to hand out: %d %s", w.Code, w.Body)
	}
}

// A device joining again (joins that crossed, a lost key, the app put on afresh) keeps its one record, with a new key;
// devices of the same name are told apart by their install ids; records lent twice before that are merged at start.
func TestLentTwiceCollapses(t *testing.T) {
	s, h, _ := setup(t)
	join := func(device string) string {
		t.Helper()
		w := post(h, "/api/helpers/join", `{"device":"`+device+`"}`)
		var got struct{ Key string }
		_ = json.Unmarshal(w.Body.Bytes(), &got)
		if w.Code != http.StatusOK || len(got.Key) < 32 {
			t.Fatalf("join: %d %s", w.Code, w.Body)
		}
		return got.Key
	}
	join("Phone")
	kept := join("Phone")
	join("Phone")
	join("Tablet")
	count := func() int {
		var d struct{ All []map[string]any }
		_ = json.Unmarshal(get(h, "/api/helpers").Body.Bytes(), &d)
		return len(d.All)
	}
	if n := count(); n != 2 {
		t.Fatalf("a device that joins three times is one record: %d listed", n)
	}
	last := join("Phone")
	next := func(key string) int {
		r := httptest.NewRequest("GET", "/api/helper/next", nil)
		r.Host = host
		r.Header.Set("Tailscale-User-Login", owner)
		r.Header.Set("Origin", "https://"+host)
		r.Header.Set("X-Vault", "1")
		r.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	if next(last) == http.StatusForbidden || next(kept) != http.StatusForbidden {
		t.Errorf("joining again gives the device a new key, and the old one stops working")
	}
	// Two phones of one person with the same name are told apart by their install ids.
	for _, id := range []string{"aaa", "bbb", "aaa"} {
		if w := post(h, "/api/helpers/join", `{"device":"Twin","install":"`+id+`"}`); w.Code != http.StatusOK {
			t.Fatalf("join: %d", w.Code)
		}
	}
	if n := count(); n != 4 {
		t.Errorf("two twins and the others: %d listed", n)
	}
	// Records lent twice before joining knew them again are merged once, at start.
	_ = lentDoc(s.cfg.state).Update(func(l *[]lent) error {
		*l = append(*l, lent{ID: "old1", Key: "x", Who: ownerID, Device: "Old", Added: 1, Done: 2}, lent{ID: "old2", Key: "y", Who: ownerID, Device: "Old", Added: 2, Done: 3})
		return nil
	})
	s.collapseLent()
	for _, l := range s.lentDevices() {
		if l.Device == "Old" && (l.ID != "old2" || l.Done != 5) {
			t.Errorf("merged into the newest, films counted together: %+v", l)
		}
	}
	if n := count(); n != 5 {
		t.Errorf("after merging: %d listed", n)
	}
}

// Phones lent to the NAS: one joins over the tailnet and gets its key; far from home it's handed the smallest film,
// a second phone the other one; its picture comes in pieces (a piece out of place is told where to carry on); the
// NAS adds the film's sound, and the film plays on an older Chromecast, the phone credited. A key works only as the
// person who lent it, and only the owner takes a phone back.
func TestPhoneHelpers(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("no ffmpeg here")
	}
	s, h, root := setup(t)
	calmPi(s)
	sample := func(out, codec string, secs int, extra ...string) {
		t.Helper()
		_ = os.MkdirAll(filepath.Dir(out), 0o755)
		args := append([]string{"-v", "error", "-y", "-f", "lavfi", "-i", fmt.Sprintf("testsrc=duration=%d:size=320x240:rate=10", secs), "-f", "lavfi", "-i", fmt.Sprintf("sine=duration=%d", secs)}, extra...)
		args = append(args, "-c:v", codec, "-pix_fmt", "yuv420p", "-shortest", out)
		if b, err := exec.Command("ffmpeg", args...).CombinedOutput(); err != nil {
			t.Fatalf("sample: %v %s", err, b)
		}
	}
	small, big := ".nas_movies/Small 2020/Small.2020.mkv", ".nas_movies/Big 2021/Big.2021.mkv"
	sample(filepath.Join(root, small), "mpeg4", 3, "-c:a", "ac3", "-b:v", "100k")
	sample(filepath.Join(root, big), "mpeg4", 8, "-c:a", "ac3", "-b:v", "4M")
	s.changed()
	for _, p := range []string{small, big} {
		st, _ := os.Stat(filepath.Join(root, p))
		s.formatFor(context.Background(), p, st)
	}
	join := func(device string) string {
		t.Helper()
		w := post(h, "/api/helpers/join", `{"device":"`+device+`"}`)
		var got struct{ Key, ID string }
		_ = json.Unmarshal(w.Body.Bytes(), &got)
		if w.Code != http.StatusOK || len(got.Key) < 32 {
			t.Fatalf("join: %d %s", w.Code, w.Body)
		}
		return got.Key
	}
	k1, k2 := join("Pixel"), join("Galaxy")
	call := func(method, target, key string, body io.Reader) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, target, body)
		r.Host = host
		r.Header.Set("Tailscale-User-Login", owner)
		r.Header.Set("Origin", "https://"+host)
		r.Header.Set("X-Vault", "1")
		r.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if w := call("GET", "/api/helper/next", strings.Repeat("x", 64), nil); w.Code != http.StatusForbidden {
		t.Fatalf("a key nobody lent: %d", w.Code)
	}
	var job HelperJob
	w := call("GET", "/api/helper/next", k1, nil)
	_ = json.Unmarshal(w.Body.Bytes(), &job)
	if job.Path != small || job.Rate <= 0 || job.Seconds < 2 {
		t.Fatalf("far from home, the smallest first: %d %s", w.Code, w.Body)
	}
	if w := call("GET", "/api/helper/next?room=10", k2, nil); w.Code != http.StatusNoContent {
		t.Errorf("a device without room for any film gets none: %d %s", w.Code, w.Body)
	}
	// On battery with half an hour: a device too slow for any film in that time gets none.
	if w := call("GET", "/api/helper/next?down=1000&up=1000&conv=1&budget=1800", k2, nil); w.Code != http.StatusNoContent {
		t.Errorf("a device that can't finish in its budget gets no film: %d %s", w.Code, w.Body)
	}
	// A device whose chip can't decode 10-bit isn't handed a 10-bit film.
	{
		st, _ := os.Stat(filepath.Join(root, big))
		key := fmt.Sprintf("%s|%d|%d", big, st.Size(), st.ModTime().UnixNano())
		s.formatsMu.Lock()
		f := s.formats[key]
		s.formats[key] = videoFormat{Container: f.Container, Video: "hevc", Profile: "Main 10", Audio: f.Audio, Height: f.Height, V: f.V}
		s.formatsMu.Unlock()
		if w := call("GET", "/api/helper/next?ten=0", k2, nil); w.Code != http.StatusNoContent {
			t.Errorf("no 10-bit film for a device that can't decode it: %d %s", w.Code, w.Body)
		}
		s.formatsMu.Lock()
		s.formats[key] = f
		s.formatsMu.Unlock()
	}
	var job2 HelperJob
	_ = json.Unmarshal(call("GET", "/api/helper/next", k2, nil).Body.Bytes(), &job2)
	if job2.Path != big {
		t.Errorf("a second phone gets the other film: %q", job2.Path)
	}
	if w := call("GET", "/api/helper/file?path="+url.QueryEscape(big), k1, nil); w.Code != http.StatusForbidden {
		t.Errorf("only its own film: %d", w.Code)
	}
	// The phone's picture: H.264, no sound.
	pic := filepath.Join(t.TempDir(), "pic.mp4")
	sample(pic, "libx264", 3, "-an")
	b, _ := os.ReadFile(pic)
	size := len(b)
	put := func(at, end int) *httptest.ResponseRecorder {
		return call("PUT", fmt.Sprintf("/api/helper/picture?path=%s&at=%d&size=%d", url.QueryEscape(small), at, size), k1, bytes.NewReader(b[at:end]))
	}
	half := size / 2
	if w := put(0, half); w.Code != http.StatusOK {
		t.Fatalf("first piece: %d %s", w.Code, w.Body)
	}
	// V-alt restarts halfway through the picture (an update): the hand-outs are kept, so the phone carries on.
	deskMu.Lock()
	delete(desks, s)
	deskMu.Unlock()
	if w := call("GET", "/api/helper/next", k2, nil); !strings.Contains(w.Body.String(), job2.Path) {
		t.Errorf("after a restart, the second phone still has its film: %d %s", w.Code, w.Body)
	}
	if w := put(half+10, size); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), fmt.Sprintf(`"have":%d`, half)) {
		t.Errorf("a piece out of place is told where to carry on: %d %s", w.Code, w.Body)
	}
	if w := put(half, size); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"done":true`) {
		t.Fatalf("last piece: %d %s", w.Code, w.Body)
	}
	done := filepath.Join(root, ".nas_movies/Small 2020/Small.2020.mp4")
	for i := 0; i < 200; i++ {
		if _, err := os.Stat(done); err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	f := readFormat(context.Background(), done)
	if ok, _, why := ForCast(f.plays()); !ok {
		t.Fatalf("the finished film plays on an older Chromecast: %s (%+v)", why, f)
	}
	if f.Audio != "aac" {
		t.Errorf("the NAS added the film's sound as AAC: %q", f.Audio)
	}
	for i := 0; i < 100 && s.lentDevices()[0].Done == 0; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if l := s.lentDevices(); l[0].Done != 1 || l[1].Done != 0 {
		t.Errorf("the phone is credited: %+v", l)
	}
	// Taking a phone back is the owner's; a phone taken back can't ask any more.
	if w := post(h, "/api/helpers/leave", `{"id":"`+s.lentDevices()[1].ID+`"}`); w.Code != http.StatusOK || len(s.lentDevices()) != 1 {
		t.Errorf("the owner takes a phone back: %d %d", w.Code, len(s.lentDevices()))
	}
	if w := call("GET", "/api/helper/next", k2, nil); w.Code != http.StatusForbidden {
		t.Errorf("a phone taken back can't ask: %d", w.Code)
	}
}

// exifJPEG builds a tiny JPEG header with the given EXIF: taken time, camera, and optional GPS.
func exifJPEG(taken, mk string, lat, lon [3]uint32, latRef, lonRef string) []byte {
	le := binary.LittleEndian
	var t []byte
	t = append(t, 'I', 'I', 42, 0, 8, 0, 0, 0)
	type ent struct {
		tag, typ uint16
		n        uint32
		val      []byte
	}
	var data []byte
	ifd := func(base int, ents []ent) []byte {
		n := len(ents)
		out := make([]byte, 2+n*12+4)
		le.PutUint16(out, uint16(n))
		extra := base + len(out)
		var tail []byte
		for i, e := range ents {
			o := 2 + i*12
			le.PutUint16(out[o:], e.tag)
			le.PutUint16(out[o+2:], e.typ)
			le.PutUint32(out[o+4:], e.n)
			if len(e.val) <= 4 {
				copy(out[o+8:], e.val)
			} else {
				le.PutUint32(out[o+8:], uint32(extra+len(tail)))
				tail = append(tail, e.val...)
			}
		}
		return append(out, tail...)
	}
	u32 := func(v uint32) []byte { b := make([]byte, 4); le.PutUint32(b, v); return b }
	asc := func(s string) []byte { return append([]byte(s), 0) }
	rat := func(v [3]uint32) []byte {
		var b []byte
		for _, x := range v {
			b = append(b, u32(x)...)
			b = append(b, u32(1)...)
		}
		return b
	}
	// IFD0 at 8 with Make, Exif pointer, GPS pointer. Offsets are patched after sizes are known.
	ifd0 := ifd(8, []ent{{0x010F, 2, uint32(len(mk) + 1), asc(mk)}, {0x8769, 4, 1, u32(0)}, {0x8825, 4, 1, u32(0)}})
	exifOff := 8 + len(ifd0)
	exif := ifd(exifOff, []ent{{0x9003, 2, 20, asc(taken)}})
	gpsOff := exifOff + len(exif)
	gps := ifd(gpsOff, []ent{{1, 2, 2, asc(latRef)}, {2, 5, 3, rat(lat)}, {3, 2, 2, asc(lonRef)}, {4, 5, 3, rat(lon)}})
	le.PutUint32(ifd0[2+12+8:], uint32(exifOff))
	le.PutUint32(ifd0[2+24+8:], uint32(gpsOff))
	data = append(append(append(t, ifd0...), exif...), gps...)
	body := append([]byte("Exif\x00\x00"), data...)
	seg := []byte{0xFF, 0xE1, 0, 0}
	binary.BigEndian.PutUint16(seg[2:], uint16(len(body)+2))
	out := append([]byte{0xFF, 0xD8}, seg...)
	out = append(out, body...)
	return append(out, 0xFF, 0xD9)
}

func TestTimelineUsesDateTaken(t *testing.T) {
	_, h, root := setup(t)
	_ = os.WriteFile(filepath.Join(root, "Pictures/old.jpg"), exifJPEG("2012:01:02 03:04:05", "x", [3]uint32{}, [3]uint32{}, "N", "E"), 0o644)
	_ = os.WriteFile(filepath.Join(root, "Pictures/IMG_20190101_120000.jpg"), []byte("not really a jpeg"), 0o644)
	var res struct{ Entries []entry }
	_ = json.Unmarshal(get(h, "/api/photos").Body.Bytes(), &res)
	if len(res.Entries) != 2 || res.Entries[0].Name != "IMG_20190101_120000.jpg" || res.Entries[1].Taken != time.Date(2012, 1, 2, 3, 4, 5, 0, time.UTC).Unix() {
		t.Fatalf("%+v", res.Entries)
	}
}

func TestStarsFollowRenameAndMove(t *testing.T) {
	_, h, _ := setup(t)
	post(h, "/api/mkdir", `{"path":"","name":"Box"}`)
	if w := post(h, "/api/star", `{"paths":["Pictures","page.html","../x"],"on":true}`); !strings.Contains(w.Body.String(), `"changed":2`) {
		t.Fatalf("star: %s", w.Body.String())
	}
	post(h, "/api/rename", `{"path":"Pictures","name":"Photos"}`)
	post(h, "/api/move", `{"paths":["page.html"],"dest":"Box"}`)
	b := get(h, "/api/stars").Body.String()
	if !strings.Contains(b, `"path":"Photos"`) || !strings.Contains(b, `"path":"Box/page.html"`) || strings.Contains(b, `"path":"Pictures"`) {
		t.Fatalf("stars: %s", b)
	}
	if !strings.Contains(get(h, "/api/list?path=Box").Body.String(), `"star":true`) {
		t.Error("list doesn't show the star")
	}
	post(h, "/api/trash", `{"path":"Box/page.html"}`)
	if strings.Contains(get(h, "/api/stars").Body.String(), "page.html") {
		t.Error("trashed item still starred")
	}
}

func TestCopy(t *testing.T) {
	_, h, root := setup(t)
	_ = os.MkdirAll(filepath.Join(root, "Pictures/Sub"), 0o755)
	_ = os.WriteFile(filepath.Join(root, "Pictures/Sub/b.txt"), []byte("deep"), 0o644)
	_ = os.WriteFile(filepath.Join(root, "Pictures/.hidden"), []byte("no"), 0o644)
	post(h, "/api/mkdir", `{"path":"","name":"Dest"}`)
	if w := post(h, "/api/copy", `{"paths":["Pictures","page.html"],"dest":"Dest"}`); !strings.Contains(w.Body.String(), `"copied":2`) {
		t.Fatalf("copy: %s", w.Body.String())
	}
	if b, _ := os.ReadFile(filepath.Join(root, "Dest/Pictures/Sub/b.txt")); string(b) != "deep" {
		t.Error("nested file not copied")
	}
	if _, err := os.Stat(filepath.Join(root, "Dest/Pictures/.hidden")); err == nil {
		t.Error("hidden file copied")
	}
	if _, err := os.Stat(filepath.Join(root, "Pictures/a.txt")); err != nil {
		t.Error("original removed")
	}
	// Copying again keeps both, and a folder can't be copied into itself.
	post(h, "/api/copy", `{"paths":["page.html"],"dest":"Dest"}`)
	if _, err := os.Stat(filepath.Join(root, "Dest/page (1).html")); err != nil {
		t.Error("second copy missing")
	}
	if w := post(h, "/api/copy", `{"paths":["Pictures"],"dest":"Pictures/Sub"}`); !strings.Contains(w.Body.String(), `"copied":0`) {
		t.Errorf("copied into itself: %s", w.Body.String())
	}
}

func TestResumableUpload(t *testing.T) {
	_, h, root := setup(t)
	content := strings.Repeat("abcdefgh", 1000)
	start := func() (string, int64) {
		w := post(h, "/api/upload/start", `{"path":"Pictures","rel":"Trip/Day 1/clip.bin","size":8000,"key":"k1"}`)
		var r struct {
			ID       string
			Received int64
		}
		_ = json.Unmarshal(w.Body.Bytes(), &r)
		if r.ID == "" {
			t.Fatalf("start: %s", w.Body.String())
		}
		return r.ID, r.Received
	}
	put := func(id string, off int64, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("PUT", fmt.Sprintf("/api/upload/chunk?id=%s&offset=%d", id, off), strings.NewReader(body))
		r.Host = host
		r.Header.Set("Tailscale-User-Login", owner)
		r.Header.Set("Origin", "https://"+host)
		r.Header.Set("X-Vault", "1")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	id, got := start()
	if got != 0 {
		t.Fatal("new upload not at zero")
	}
	put(id, 0, content[:3000])
	// The connection drops, and the page asks again: it continues from 3000.
	id2, got2 := start()
	if id2 != id || got2 != 3000 {
		t.Fatalf("resume: %s %d", id2, got2)
	}
	if w := put(id, 1000, "x"); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"received":3000`) {
		t.Fatalf("wrong offset accepted: %d %s", w.Code, w.Body.String())
	}
	if w := put(id, 3000, content[3000:]+"overflow"); w.Code != http.StatusBadRequest {
		t.Fatalf("too much data accepted: %d", w.Code)
	}
	if w := post(h, "/api/upload/finish", `{"id":"`+id+`"}`); w.Code != http.StatusConflict {
		t.Fatalf("finished early: %d", w.Code)
	}
	put(id, 3000, content[3000:])
	if w := post(h, "/api/upload/finish", `{"id":"`+id+`"}`); w.Code != 200 {
		t.Fatalf("finish: %d %s", w.Code, w.Body.String())
	}
	if b, _ := os.ReadFile(filepath.Join(root, "Pictures/Trip/Day 1/clip.bin")); string(b) != content {
		t.Fatal("file content wrong")
	}
	for _, rel := range []string{"../evil.bin", "a/../../evil.bin", ".hidden/x", "a//b"} {
		body, _ := json.Marshal(map[string]any{"path": "", "rel": rel, "size": 1})
		if w := post(h, "/api/upload/start", string(body)); w.Code == 200 {
			t.Errorf("rel %q accepted", rel)
		}
	}
}

func TestInsightsAndDuplicates(t *testing.T) {
	_, h, root := setup(t)
	big := strings.Repeat("z", 9000)
	_ = os.WriteFile(filepath.Join(root, "Pictures/one.bin"), []byte(big), 0o644)
	_ = os.WriteFile(filepath.Join(root, "two.bin"), []byte(big), 0o644)
	_ = os.WriteFile(filepath.Join(root, "other.bin"), []byte(strings.Repeat("y", 9000)), 0o644)
	var ins struct {
		Kinds []struct {
			Kind  string
			Bytes int64
		}
		Largest []entry
	}
	_ = json.Unmarshal(get(h, "/api/insights").Body.Bytes(), &ins)
	if len(ins.Kinds) != 5 || len(ins.Largest) == 0 || ins.Largest[0].Size != 9000 {
		t.Fatalf("insights: %+v", ins)
	}
	var d struct {
		Groups []struct{ Files []entry }
		Wasted int64
	}
	_ = json.Unmarshal(get(h, "/api/duplicates").Body.Bytes(), &d)
	if len(d.Groups) != 1 || len(d.Groups[0].Files) != 2 || d.Wasted != 9000 {
		t.Fatalf("duplicates: %+v", d)
	}
}

func TestInfo(t *testing.T) {
	_, h, root := setup(t)
	_ = os.WriteFile(filepath.Join(root, "Pictures/cam.jpg"), exifJPEG("2018:03:04 05:06:07", "Canon", [3]uint32{28, 36, 0}, [3]uint32{77, 12, 0}, "N", "E"), 0o644)
	b := get(h, "/api/info?path=Pictures%2Fcam.jpg").Body.String()
	if !strings.Contains(b, `"make":"Canon"`) || !strings.Contains(b, `"gps":true`) {
		t.Errorf("file info: %s", b)
	}
	if b := get(h, "/api/info?path=Pictures").Body.String(); !strings.Contains(b, `"files":2`) {
		t.Errorf("folder info: %s", b)
	}
	if w := get(h, "/api/info?path=..%2Fsecret.txt"); w.Code == 200 {
		t.Error("escape allowed")
	}
}

// On the Pi (32-bit), files over 2 GB used to fail to open inside the root. A sparse file costs no space.
func TestLargeFileOpens(t *testing.T) {
	dir := t.TempDir()
	f, err := os.Create(filepath.Join(dir, "big.mkv"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(3 << 30); err != nil {
		t.Skip("no sparse files here:", err)
	}
	f.Close()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	g, err := OpenRead(root, "big.mkv")
	if err != nil {
		t.Fatalf("a 3 GB file doesn't open: %v", err)
	}
	defer g.Close()
	if _, err := g.Seek(3<<30-1, 0); err != nil {
		t.Fatalf("seeking past 2 GB: %v", err)
	}
	if _, err := root.Open("big.mkv"); err != nil {
		t.Logf("without the fix this platform fails: %v", err)
	}
}

// A file that can't be previewed is tried once, not again on every pass, until it changes; a film's half-written copy
// left by a freeze is cleared away when Vault starts.
func TestFailedPreviewsAndLeftovers(t *testing.T) {
	s, _, root := setup(t)
	_ = os.WriteFile(filepath.Join(root, "broken.jpg"), []byte("not a picture"), 0o644)
	st, _ := s.root.Stat("broken.jpg")
	ctx := context.Background()
	if _, err := s.thumbs.Get(ctx, "broken.jpg", st, SizeSmall); err == nil {
		t.Fatal("a broken picture has no preview")
	}
	if s.thumbs.Failures() != 1 {
		t.Errorf("the failure is remembered: %v", s.thumbs.Failures())
	}
	_ = os.WriteFile(filepath.Join(root, "broken.jpg"), []byte("still not a picture"), 0o644)
	st, _ = s.root.Stat("broken.jpg")
	_, _ = s.thumbs.Get(ctx, "broken.jpg", st, SizeSmall)
	if s.thumbs.Failures() != 2 {
		t.Errorf("a changed file is tried again: %v", s.thumbs.Failures())
	}

	dir := filepath.Join(root, ".nas_movies/Film 2020")
	_ = os.MkdirAll(dir, 0o755)
	for _, temp := range rewriteTemps {
		_ = os.WriteFile(filepath.Join(dir, ".Film.2020.mp4"+temp), []byte("half"), 0o644)
	}
	_ = os.WriteFile(filepath.Join(dir, "Film.2020.mp4"), []byte("film"), 0o644)
	s.removeRewriteLeftovers()
	for _, temp := range rewriteTemps {
		if _, err := os.Stat(filepath.Join(dir, ".Film.2020.mp4"+temp)); err == nil {
			t.Errorf("the half-written %s copy should be gone", temp)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "Film.2020.mp4")); err != nil {
		t.Error("the film itself stays")
	}
}

// An original set aside after converting is kept only its few days; everything else, the usual 30.
func TestTrashShortKeep(t *testing.T) {
	s, _, root := setup(t)
	_ = os.WriteFile(filepath.Join(root, "a.txt"), []byte("a"), 0o644)
	_ = os.WriteFile(filepath.Join(root, "b.txt"), []byte("b"), 0o644)
	s.mu.Lock()
	short, _ := s.trashKeepLocked("a.txt", 3)
	usual, _ := s.trashLocked("b.txt")
	s.mu.Unlock()
	// Both deleted five days ago.
	for _, id := range []string{short, usual} {
		var m trashMeta
		b, _ := s.root.ReadFile(trashDir + "/" + id + "/meta.json")
		_ = json.Unmarshal(b, &m)
		m.Deleted = time.Now().AddDate(0, 0, -5).Unix()
		b, _ = json.Marshal(m)
		_ = s.root.WriteFile(trashDir+"/"+id+"/meta.json", b, 0o644)
	}
	s.purgeOld()
	items, _ := s.trashItems()
	if len(items) != 1 || items[0].ID != usual {
		t.Fatalf("after purging: %+v", items)
	}
}

// Names from elsewhere (Google Drive allows slashes, leading dots and spaces) are tidied, not turned away.
func TestCleanName(t *testing.T) {
	long := strings.Repeat("é", 200) + ".pdf"
	for in, want := range map[string]string{
		"Invoice 11/2026.pdf": "Invoice 11-2026.pdf",
		" .hidden notes.txt ": "hidden notes.txt",
		"tab\there.docx":      "tabhere.docx",
		"bad\x00name\x7f.pdf": "badname.pdf",
		"...":                 "Untitled",
		"":                    "Untitled",
		"Report (final).pdf":  "Report (final).pdf",
	} {
		if got := cleanName(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
		if validName(cleanName(in)) != nil {
			t.Errorf("%q: cleaned name still refused", in)
		}
	}
	if got := cleanName(long); len(got) > 255 || !strings.HasSuffix(got, ".pdf") || validName(got) != nil {
		t.Errorf("long name: %d bytes %q", len(got), got[len(got)-8:])
	}
	if got := cleanRel("Trip/Day 1/ .photo.jpg "); got != "Trip/Day 1/photo.jpg" {
		t.Errorf("folder upload: %q", got)
	}
}

// A document from Google Drive often comes named by its title alone ("Aadhaar Card"): what's inside gives it its
// extension, so it opens, previews and downloads as what it is.
func TestUploadAddsMissingExtension(t *testing.T) {
	_, h, root := setup(t)
	pdf := "%PDF-1.5\n" + strings.Repeat("x", 200)
	w := post(h, "/api/upload/start", fmt.Sprintf(`{"path":"","name":"Aadhaar Card","size":%d,"key":"a1"}`, len(pdf)))
	var st struct{ ID string }
	_ = json.Unmarshal(w.Body.Bytes(), &st)
	if st.ID == "" {
		t.Fatalf("start: %s", w.Body.String())
	}
	r := httptest.NewRequest("PUT", "/api/upload/chunk?id="+st.ID+"&offset=0", strings.NewReader(pdf))
	r.Host = host
	r.Header.Set("Tailscale-User-Login", owner)
	r.Header.Set("Origin", "https://"+host)
	r.Header.Set("X-Vault", "1")
	h.ServeHTTP(httptest.NewRecorder(), r)
	if w := post(h, "/api/upload/finish", `{"id":"`+st.ID+`"}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"name":"Aadhaar Card.pdf"`) {
		t.Fatalf("finish: %d %s", w.Code, w.Body.String())
	}
	if _, err := os.Stat(filepath.Join(root, "Aadhaar Card.pdf")); err != nil {
		t.Fatal(err)
	}
	for in, want := range map[string]string{"\x89PNG\r\n\x1a\n" + strings.Repeat("\x00", 20): ".png", "\xff\xd8\xff\xe0" + strings.Repeat("\x00", 20): ".jpg", "just some words": ".txt", "\x00\x01\x02\x03": ""} {
		if got := extFromContent(strings.NewReader(in)); got != want {
			t.Errorf("%q: %q, want %q", in[:4], got, want)
		}
	}
}

// Private: hidden everywhere else, opened only by the PIN, and wrong PINs soon have to wait.
func TestPrivate(t *testing.T) {
	_, h, root := setup(t)
	if w := post(h, "/api/private/add", `{"paths":["Pictures/a.txt"]}`); w.Code != http.StatusConflict {
		t.Fatalf("added before a PIN was set: %d", w.Code)
	}
	if w := post(h, "/api/private/pin", `{"pin":"12"}`); w.Code != 400 {
		t.Fatalf("short PIN accepted: %d", w.Code)
	}
	if w := post(h, "/api/private/pin", `{"pin":"2468"}`); w.Code != 200 {
		t.Fatalf("set PIN: %d %s", w.Code, w.Body.String())
	}
	if w := post(h, "/api/private/pin", `{"pin":"1111","old":"0000"}`); w.Code == 200 {
		t.Fatal("PIN changed without the current one")
	}
	if w := post(h, "/api/private/add", `{"paths":["Pictures/a.txt","",".vault/trash"]}`); !strings.Contains(w.Body.String(), `"failed":2,"moved":1`) {
		t.Fatalf("add: %s", w.Body.String())
	}
	if _, err := os.Stat(filepath.Join(root, "Pictures/a.txt")); err == nil {
		t.Fatal("still in Files")
	}
	for _, u := range []string{"/api/list?path=Pictures", "/api/search?q=a.txt", "/api/list?path=.vault/private"} {
		if strings.Contains(get(h, u).Body.String(), "a.txt") {
			t.Errorf("%s shows it", u)
		}
	}
	if get(h, "/api/file?path=.vault/private/a.txt").Code == 200 {
		t.Error("served through Files")
	}
	if w := get(h, "/api/private"); strings.Contains(w.Body.String(), "a.txt") || !strings.Contains(w.Body.String(), `"open":false`) {
		t.Errorf("listed while locked: %s", w.Body.String())
	}
	if get(h, "/api/private/file?path=a.txt").Code == 200 {
		t.Error("served while locked")
	}
	if w := post(h, "/api/private/unlock", `{"pin":"1357"}`); w.Code != 403 {
		t.Fatalf("wrong PIN: %d", w.Code)
	}
	w := post(h, "/api/private/unlock", `{"pin":"2468"}`)
	var res struct{ Key string }
	_ = json.Unmarshal(w.Body.Bytes(), &res)
	if res.Key == "" {
		t.Fatalf("unlock: %s", w.Body.String())
	}
	withKey := func(r *http.Request) { r.Header.Set("X-Private", res.Key) }
	if w := get(h, "/api/private", withKey); !strings.Contains(w.Body.String(), `"path":"a.txt"`) {
		t.Fatalf("list: %s", w.Body.String())
	}
	if w := get(h, "/api/private/file?path=a.txt&k="+res.Key); w.Body.String() != "hello" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("file: %d %q", w.Code, w.Body.String())
	}
	if get(h, "/api/private/file?path=../../page.html&k="+res.Key).Code == 200 {
		t.Error("escaped Private")
	}
	if w := post(h, "/api/private/out", `{"paths":["a.txt"],"dest":"Pictures"}`, withKey); !strings.Contains(w.Body.String(), `"done":1`) {
		t.Fatalf("out: %s", w.Body.String())
	}
	if b, _ := os.ReadFile(filepath.Join(root, "Pictures/a.txt")); string(b) != "hello" {
		t.Fatal("not back in Files")
	}
	post(h, "/api/private/add", `{"paths":["Pictures/a.txt"]}`)
	if w := post(h, "/api/private/out", `{"paths":["a.txt"],"delete":true}`, withKey); !strings.Contains(w.Body.String(), `"done":1`) {
		t.Fatalf("delete: %s", w.Body.String())
	}
	if _, err := os.Stat(filepath.Join(root, ".vault/private/a.txt")); err == nil {
		t.Fatal("not deleted")
	}
	post(h, "/api/private/lock", "", withKey)
	if strings.Contains(get(h, "/api/private", withKey).Body.String(), `"open":true`) {
		t.Fatal("still open after locking")
	}
	for i := 0; i < 5; i++ {
		post(h, "/api/private/unlock", `{"pin":"0000"}`)
	}
	if w := post(h, "/api/private/unlock", `{"pin":"2468"}`); w.Code != http.StatusTooManyRequests {
		t.Fatalf("no wait after five wrong PINs: %d", w.Code)
	}
}

// Guesses sent all at once still meet the wait after five wrong ones.
func TestPrivatePinGuessesAtOnce(t *testing.T) {
	_, h, _ := setup(t)
	if post(h, "/api/private/pin", `{"pin":"2468"}`).Code != 200 {
		t.Fatal("set PIN")
	}
	var wg sync.WaitGroup
	var wrong atomic.Int32
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if post(h, "/api/private/unlock", fmt.Sprintf(`{"pin":"%04d"}`, 1000+i)).Code == 403 {
				wrong.Add(1)
			}
		}()
	}
	wg.Wait()
	if n := wrong.Load(); n > 5 {
		t.Errorf("%d guesses were checked; the wait should stop all but 5", n)
	}
	if w := post(h, "/api/private/unlock", `{"pin":"2468"}`); w.Code != http.StatusTooManyRequests {
		t.Errorf("the right PIN during the wait: %d", w.Code)
	}
}

// Every record that names a file by its path follows it: stars, where it was left, shares and links. Something put
// in Private is gone from all of them, so no old link can serve what's later saved in its place.
func TestRecordsFollowMoves(t *testing.T) {
	s, h, root := setup(t)
	write := func(p string) {
		_ = os.MkdirAll(filepath.Join(root, filepath.Dir(p)), 0o755)
		_ = os.WriteFile(filepath.Join(root, p), []byte("x"), 0o644)
	}
	for _, p := range []string{".nas_movies/a.mkv", "Docs/b.txt", "Docs/c.txt", "Pics/d.jpg"} {
		write(p)
	}
	_ = os.MkdirAll(filepath.Join(root, "Moved"), 0o755)
	post(h, "/api/star", `{"paths":[".nas_movies/a.mkv"],"on":true}`)
	post(h, "/api/progress", `{"path":".nas_movies/a.mkv","position":600,"duration":6000}`)
	for _, p := range []string{".nas_movies/a.mkv", "Docs/b.txt", "Pics/d.jpg"} {
		if w := post(h, "/api/links", `{"path":"`+p+`","hours":24}`); w.Code != 200 {
			t.Fatalf("link %s: %d %s", p, w.Code, w.Body.String())
		}
	}
	linkPaths := func() []string {
		var out []string
		for _, l := range Load(s.cfg.state) {
			out = append(out, l.Path)
		}
		slices.Sort(out)
		return out
	}

	if w := post(h, "/api/rename", `{"path":".nas_movies/a.mkv","name":"z.mkv"}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"moves":[{"from":".nas_movies/a.mkv","to":".nas_movies/z.mkv"}]`) {
		t.Fatalf("rename: %d %s", w.Code, w.Body.String())
	}
	if b := get(h, "/api/progress").Body.String(); !strings.Contains(b, `"path":".nas_movies/z.mkv","position":600`) {
		t.Error("where it was left didn't follow the rename")
	}
	if !slices.Contains(s.stars.all(), ".nas_movies/z.mkv") {
		t.Error("the star didn't follow the rename")
	}
	// Moving onto a name that's taken: the real new name is what everything follows.
	write("Moved/b.txt")
	if w := post(h, "/api/move", `{"paths":["Docs/b.txt"],"dest":"Moved"}`); w.Code != 200 {
		t.Fatalf("move: %d %s", w.Code, w.Body.String())
	}
	if got := linkPaths(); !slices.Contains(got, "Moved/b (1).txt") && !slices.Contains(got, "Moved/b 2.txt") {
		t.Errorf("the link didn't follow to where it really went: %v", got)
	}
	if w := post(h, "/api/private/pin", `{"pin":"2468"}`); w.Code != 200 {
		t.Fatal("pin")
	}
	if w := post(h, "/api/private/add", `{"paths":["Pics/d.jpg"]}`); w.Code != 200 {
		t.Fatalf("private: %d %s", w.Code, w.Body.String())
	}
	if got := linkPaths(); slices.Contains(got, "Pics/d.jpg") {
		t.Errorf("a link outlived its file going into Private: %v", got)
	}
	// A new file in its old place isn't served through the old link.
	write("Pics/d.jpg")
	for _, l := range Load(s.cfg.state) {
		if l.Path == "Pics/d.jpg" {
			t.Error("the old link would serve the new file")
		}
	}
}

// A deferred change to an unnamed result is lost; this pins the fix for the drive waking every 5 minutes.
func TestDeferredSleepIsKept(t *testing.T) {
	f := func() (d DriveStatus) {
		d = DriveStatus{State: "ok"}
		defer func() { d.Asleep, d.SleptAt = true, 42 }()
		return d
	}
	if got := f(); !got.Asleep || got.SleptAt != 42 {
		t.Fatalf("%+v", got)
	}
}

func TestDocUpdateLosesNothing(t *testing.T) {
	d := Doc[[]int]{Path: filepath.Join(t.TempDir(), "list.json"), Perm: 0o600}
	var wg sync.WaitGroup
	for i := range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = d.Update(func(l *[]int) error { *l = append(*l, i); return nil })
		}()
	}
	wg.Wait()
	if l, _ := d.Load(); len(l) != 50 {
		t.Fatalf("%d of 50 kept", len(l))
	}
	got, ok, err := d.Take()
	if !ok || err != nil || len(got) != 50 {
		t.Fatalf("take: %d %v %v", len(got), ok, err)
	}
	if _, ok, _ := d.Take(); ok {
		t.Fatal("taken twice")
	}
}

func waitFor(t *testing.T, j *Job, key, state string) map[string]any {
	t.Helper()
	for range 200 {
		if st := j.Status(key); st["state"] == state {
			return st
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("never %s: %v", state, j.Status(key))
	return nil
}

// A Job runs one at a time, is known only to whoever holds its key, and ends done, failed, or stopped with V-alt.
func TestJob(t *testing.T) {
	var j Job
	if st := j.Status("a"); st["state"] != "" {
		t.Fatalf("before any: %v", st)
	}
	release := make(chan struct{})
	started, _ := j.Start(context.Background(), "a", map[string]any{"dest": "x"}, func(ctx context.Context, p JobProgress) (map[string]any, error) {
		p(5, 10)
		<-release
		return map[string]any{"new": "y"}, nil
	})
	if !started {
		t.Fatal("didn't start")
	}
	st := waitFor(t, &j, "a", "working")
	if st["dest"] != "x" {
		t.Errorf("result known from the start: %v", st)
	}
	if ok, same := j.Start(context.Background(), "a", nil, nil); ok || !same {
		t.Error("the same job asked again should go on waiting for it")
	}
	if ok, same := j.Start(context.Background(), "b", nil, nil); ok || same {
		t.Error("another job while one runs")
	}
	if st := j.Status("b"); st["state"] != "" {
		t.Errorf("another key knows nothing: %v", st)
	}
	close(release)
	st = waitFor(t, &j, "a", "done")
	if st["new"] != "y" || st["dest"] != "x" || st["done"] != float64(10) {
		t.Errorf("done: %v", st)
	}

	j.Start(context.Background(), "c", nil, func(context.Context, JobProgress) (map[string]any, error) {
		return nil, errors.New("The drive went away.")
	})
	if st := waitFor(t, &j, "c", "failed"); st["error"] != "The drive went away." {
		t.Errorf("failed: %v", st)
	}

	ctx, stop := context.WithCancel(context.Background())
	j.Start(ctx, "d", nil, func(ctx context.Context, _ JobProgress) (map[string]any, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	stop()
	waitFor(t, &j, "d", "failed")
}

func TestSafePath(t *testing.T) {
	for p, want := range map[string]string{
		"": ".", "/": ".", "Photos/a.jpg": "Photos/a.jpg", "/Photos/": "Photos", ".nas_movies/Film.mkv": ".nas_movies/Film.mkv",
		"../etc": "", "a/../b": "", ".vault/x": "", ".nas_users/ana": "", "Photos/.hidden": "", "lost+found/x": "",
		"Photos/.nas_movies": "", "a//b": "", "\xff": "",
	} {
		got, ok := SafePath(p)
		if (want == "") == ok || got != want {
			t.Errorf("SafePath(%q) = %q, %v; want %q", p, got, ok, want)
		}
	}
}

func TestServeFile(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"a.pdf", "b.avif", "c.html", "d.mkv"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	os.Mkdir(filepath.Join(dir, "folder"), 0o755)
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	get := func(p, q string, a Access) (int, map[string]string) {
		w := httptest.NewRecorder()
		if err := ServeFile(w, httptest.NewRequest("GET", "/?"+q, nil), root, p, a); err != nil {
			return -1, nil
		}
		h := map[string]string{}
		for _, k := range []string{"Content-Type", "Content-Disposition", "Content-Security-Policy", "Cache-Control", "Referrer-Policy", "Access-Control-Allow-Origin"} {
			h[k] = w.Header().Get(k)
		}
		return w.Code, h
	}
	cases := []struct {
		p, q          string
		a             Access
		ct, disp, csp string
	}{
		{"a.pdf", "", ForApp, "application/pdf", "inline", "sandbox"},
		{"a.pdf", "", ForLink, "application/pdf", "inline", "frame-ancestors 'self'"},
		{"b.avif", "", ForLink, "image/avif", "inline", "default-src 'none'"},
		{"a.pdf", "dl=1", ForLink, "application/octet-stream", "attachment", "default-src"},
		{"c.html", "", ForApp, "application/octet-stream", "attachment", "sandbox"},
		{"c.html", "", ForLink, "application/octet-stream", "attachment", "default-src"},
		{"c.html", "", ForPrivate, "application/octet-stream", "attachment", "sandbox"},
		{"d.mkv", "", ServeCast, "video/mp4", "", ""},
		{"a.pdf", "", ForCopy, "application/octet-stream", "", ""},
	}
	for _, c := range cases {
		code, h := get(c.p, c.q, c.a)
		if code != 200 || h["Content-Type"] != c.ct || !strings.HasPrefix(h["Content-Disposition"], c.disp) || !strings.Contains(h["Content-Security-Policy"], c.csp) {
			t.Errorf("%s ?%s as %d: %d %v", c.p, c.q, c.a, code, h)
		}
	}
	if _, h := get("a.pdf", "", ForPrivate); h["Cache-Control"] != "no-store" || h["Referrer-Policy"] != "no-referrer" {
		t.Errorf("private: %v", h)
	}
	if _, h := get("a.pdf", "", ForApp); h["Cache-Control"] != "private, no-cache" {
		t.Errorf("app: %v", h)
	}
	if _, h := get("d.mkv", "", ServeCast); h["Access-Control-Allow-Origin"] != "*" {
		t.Errorf("cast: %v", h)
	}
	if err := ServeFile(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil), root, "folder", ForApp); err != ErrNotFile {
		t.Errorf("folder: %v", err)
	}
	if err := ServeFile(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil), root, "../x", ForApp); err == nil {
		t.Error("escaped the root")
	}
}

func TestMountedIn(t *testing.T) {
	info := "22 1 179:2 / / rw,noatime shared:1 - ext4 /dev/root rw\n" +
		"40 22 8:17 / /mnt/nas rw,noatime shared:20 - ext4 /dev/sdb1 rw\n" +
		"41 22 0:50 / /mnt/my\\040drive rw - cifs //pc/share rw\n"
	for p, want := range map[string]bool{"/mnt/nas": true, "/mnt/my drive": true, "/mnt": false, "/mnt/nas/x": false} {
		if mountedIn(info, p) != want {
			t.Errorf("%s: want %v", p, want)
		}
	}
}

// Against a real AC's learned codes (VAULT_AC_JSON, a copy of home.json): its layout is found, checked, and makes
// the swing code that was learned, from a code without swing.
func TestRealACLayout(t *testing.T) {
	p := os.Getenv("VAULT_AC_JSON")
	if p == "" {
		t.Skip("needs a copy of a real home.json")
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var d homeData
	if err := json.Unmarshal(b, &d); err != nil || len(d.ACs) == 0 {
		t.Fatal(err)
	}
	a := d.ACs[0]
	L, ok := layoutOf(a)
	if !ok {
		t.Fatal("layout not found")
	}
	t.Logf("temperature at byte %d (+%d), fan at byte %d %v, clock bytes %v, swing %v, checked %d", L.tempAt+1, L.tempBase, L.fanAt+1, L.fanVals, L.free, L.swing, L.checked)
	// Every learned setting, made from another, matches outside the clock bytes.
	for k, c := range a.Codes {
		if k == "off" || strings.Contains(k, "@") {
			continue
		}
		want, ok := readFrame(c)
		if !ok || len(want.bytes) != L.size || ones(want.bytes[:L.size-1]) != want.bytes[L.size-1] {
			continue // the one recorded badly
		}
		var s acState
		parts := strings.Split(k, "/")
		s.Power, s.Mode, s.Fan = true, parts[0], parts[1]
		for _, ch := range parts[2] {
			s.Temp = s.Temp*10 + int(ch-'0')
		}
		gotCode, ok := a.generate(s)
		if !ok {
			t.Fatalf("%s: not made", k)
		}
		got, _ := readFrame(gotCode)
		for i := range got.bytes {
			if !containsInt(L.free, i) && i != L.size-1 && got.bytes[i] != want.bytes[i] {
				t.Errorf("%s byte %d: %02x, learned %02x", k, i+1, got.bytes[i], want.bytes[i])
			}
		}
	}
}

func containsInt(xs []int, v int) bool {
	for _, x := range xs {
		if x == v {
			return true
		}
	}
	return false
}

// The setting that was recorded badly is made right, and a swing setting never learned is made from its one press.
func TestRealACMakesWhatWasntLearned(t *testing.T) {
	p := os.Getenv("VAULT_AC_JSON")
	if p == "" {
		t.Skip("needs a copy of a real home.json")
	}
	b, _ := os.ReadFile(p)
	var d homeData
	_ = json.Unmarshal(b, &d)
	a := d.ACs[0]
	for _, s := range []acState{{Power: true, Mode: "cool", Fan: "medium", Temp: 25}, {Power: true, Mode: "cool", Fan: "high", Temp: 22, Swing: "vertical"}} {
		code, ok := a.generate(s)
		if !ok {
			t.Fatalf("%+v not made", s)
		}
		f, _ := readFrame(code)
		if len(f.bytes) != 10 || f.bytes[3] != byte(s.Temp) || ones(f.bytes[:9]) != f.bytes[9] {
			t.Errorf("%+v: % x", s, f.bytes)
		}
		if (s.Swing == "vertical") != (f.bytes[2]&0x02 != 0) {
			t.Errorf("%+v: swing flag % x", s, f.bytes)
		}
		t.Logf("%+v -> % x", s, f.bytes)
	}
}

// RunHome on the Pi only, against the real devices: VAULT_LIVE=1. Nothing it does is visible: the light is sent the
// colour it already has, and the remote is asked to learn and then only asked what it heard.
func TestLiveDevices(t *testing.T) {
	if os.Getenv("VAULT_LIVE") == "" {
		t.Skip("live devices only")
	}
	found := discover()
	t.Logf("found: %+v", found)
	for _, d := range found {
		switch d.Kind {
		case "remote":
			mac, _ := hex.DecodeString(d.MAC)
			raw := []byte{mac[5], mac[4], mac[3], mac[2], mac[1], mac[0]}
			b := newBroadlink(d.IP, raw, d.DevType)
			if err := b.auth(); err != nil {
				t.Fatalf("remote auth: %v", err)
			}
			t.Logf("remote signed in, id %d", b.id)
			if err := b.learn(); err != nil {
				t.Fatalf("learn: %v", err)
			}
			if _, err := b.heard(); !errors.Is(err, errNoCode) {
				t.Errorf("nothing pressed, so nothing heard: %v", err)
			}
		case "light":
			m := &magicHome{ip: d.IP}
			st, err := m.state()
			if err != nil {
				t.Fatalf("light state: %v", err)
			}
			t.Logf("light: %+v", st)
			if err := m.colour(st.R, st.G, st.B); err != nil {
				t.Fatalf("same colour again: %v", err)
			}
			after, err := m.state()
			if err != nil || after.RGB != st.RGB || after.On != st.On {
				t.Errorf("after: %+v %v", after, err)
			}
		}
	}
}

// fakeLight answers like a Magic Home addressable controller and records the colours it's sent.
func fakeLight(t *testing.T) (ip string, got func() [][]byte) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	old := mhPort
	mhPort = port
	t.Cleanup(func() { mhPort = old })
	var mu sync.Mutex
	var msgs [][]byte
	r, g, b, on, mode, px := byte(0), byte(111), byte(222), byte(0x23), byte(0x61), 30
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				buf := make([]byte, 256)
				for {
					_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
					n, err := c.Read(buf)
					if err != nil {
						return
					}
					m := append([]byte(nil), buf[:n]...)
					mu.Lock()
					msgs = append(msgs, m)
					// What a newer controller is asked, by the message in its frame.
					cmd := byte(0)
					if m[0] == 0xb0 && len(m) > 10 {
						cmd = m[10]
					}
					switch cmd {
					case 0x41:
						r, g, b, mode = m[12], m[13], m[14], 0x61
					case 0x59:
						mode = 0x24
					case 0x42:
						mode = 0x25
					case 0x62:
						px = int(m[11])<<8 | int(m[12])
					}
					if cmd == 0x63 {
						st := []byte{0x00, 0x63, byte(px >> 8), byte(px), 0x00, 0x01, 0x01, 0x03, byte(px), 0x01}
						mu.Unlock()
						_, _ = c.Write(append(st, mhSum(st)))
						continue
					}
					if i := bytes.Index(m, []byte{0x71}); i >= 0 && len(m) > i+1 && m[0] == 0xb0 {
						on = m[i+1]
					}
					st := []byte{0x81, 0xa3, on, mode, 0x01, 0x01, r, g, b, 0, 3, 0, 0x1e}
					mu.Unlock()
					if m[0] == 0x81 {
						_, _ = c.Write(append(st, mhSum(st)))
					}
				}
			}(c)
		}
	}()
	return "127.0.0.1", func() [][]byte { mu.Lock(); defer mu.Unlock(); return msgs }
}

func TestHomeLightsAndSchedules(t *testing.T) {
	ip, msgs := fakeLight(t)
	h := &homeServer{state: t.TempDir(), remotes: map[string]*broadlink{}, lights: map[string]*magicHome{}}
	h.data.Lights = []homeLight{{ID: "l1", Name: "Light 1", IP: ip, MAC: "aa", Model: "AK001"}}
	h.data.Remotes = []homeRemote{{ID: "r1", Name: "Remote", IP: "127.0.0.1", MAC: "0a1b2c3d4e5f", DevType: 0x2737}}
	srv := httptest.NewServer(h.routes())
	defer srv.Close()
	call := func(method, path, body string) (int, map[string]any) {
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(res.Body).Decode(&out)
		return res.StatusCode, out
	}

	code, all := call("GET", "/api/home", "")
	if code != 200 || len(all["states"].([]any)) != 1 || all["states"].([]any)[0].(map[string]any)["rgb"] != "#006fde" {
		t.Fatalf("home: %d %v", code, all)
	}
	// A colour at half brightness: the colour at full strength, scaled.
	if code, st := call("POST", "/api/home/light", `{"light":"l1","rgb":"#ff8000","brightness":50}`); code != 200 || st["rgb"] != "#7f4000" {
		t.Errorf("colour: %d %v", code, st)
	}
	wrapped := 0
	for _, m := range msgs() {
		if len(m) > 0 && m[0] == 0xb0 {
			wrapped++
			if mhSum(m[:len(m)-1]) != m[len(m)-1] {
				t.Errorf("frame checksum: % x", m)
			}
		}
	}
	if wrapped < 2 {
		t.Errorf("colour and power, each in the newer controllers' frame: %d", wrapped)
	}
	if code, _ := call("POST", "/api/home/light", `{"light":"l1","rgb":"red"}`); code == 200 {
		t.Error("a colour that isn't one")
	}
	// Nothing heard, nothing kept.
	if !strings.Contains(fmtJSON(all), `"buttons":[]`) || !strings.Contains(fmtJSON(all), `"schedules":[]`) {
		t.Errorf("nothing learned yet is an empty list: %v", all)
	}
	if code, _ := call("POST", "/api/home/buttons", `{"remote":"r1","group":"TV","label":"Power"}`); code == 200 {
		t.Error("a button kept with nothing heard")
	}
	h.learning.Remote, h.learning.State, h.learning.Code = "r1", "heard", []byte{0x26, 0x00, 0x10, 0x00, 0x01}
	code, btn := call("POST", "/api/home/buttons", `{"remote":"r1","group":"TV","label":"Power"}`)
	if code != 200 || btn["code"] != nil || btn["label"] != "Power" {
		t.Fatalf("button: %d %v", code, btn)
	}
	if _, all := call("GET", "/api/home", ""); strings.Contains(fmtJSON(all), "JgAQ") {
		t.Error("learned codes are kept on the NAS, not sent to the page")
	}
	// Schedules: a name, a time, and something to do.
	if code, _ := call("POST", "/api/home/schedule", `{"name":"","at":"19:00","action":{"light":"l1"}}`); code == 200 {
		t.Error("a schedule with no name")
	}
	code, s := call("POST", "/api/home/schedule", `{"name":"Evening","at":"7:5","zone":"Asia/Calcutta","enabled":true,"days":[1,2],"action":{"light":"l1","power":true}}`)
	if code != 200 || s["at"] != "07:05" || s["id"] == "" {
		t.Fatalf("schedule: %d %v", code, s)
	}
	loc, _ := time.LoadLocation("Asia/Calcutta")
	mon := time.Date(2026, 11, 23, 7, 5, 30, 0, loc) // a Monday
	sc := homeSchedule{At: "07:05", Zone: "Asia/Calcutta", Days: []int{1, 2}}
	if !scheduleDue(sc, mon) || scheduleDue(sc, mon.Add(time.Minute)) || scheduleDue(sc, mon.AddDate(0, 0, 2)) {
		t.Error("due at its minute, on its days only")
	}
	sc.Last = mon.Unix()
	if scheduleDue(sc, mon.Add(20*time.Second)) {
		t.Error("runs once in its minute")
	}
	// Buttons: renamed, moved to another group, put in order.
	h.data.Buttons = append(h.data.Buttons, homeButton{ID: "b2", Remote: "r1", Group: "TV", Label: "Mute", Code: "AQ=="}, homeButton{ID: "b3", Remote: "r1", Group: "Fan", Label: "Speed", Code: "AQ=="}, homeButton{ID: "b4", Remote: "r1", Group: "TV", Label: "Vol +", Code: "AQ=="})
	first := h.data.Buttons[0].ID
	if code, _ := call("POST", "/api/home/order", `{"ids":["b4","b2","`+first+`"]}`); code != 200 {
		t.Fatal("order")
	}
	var order []string
	for _, b := range h.data.Buttons {
		order = append(order, b.Label)
	}
	if strings.Join(order, ",") != "Vol +,Mute,Speed,Power" {
		t.Errorf("TV's buttons reordered, the fan's left in place: %v", order)
	}
	if code, _ := call("POST", "/api/home/rename", `{"id":"b2","name":"Mute TV","group":"Living room TV"}`); code != 200 || h.data.Buttons[1].Label != "Mute TV" || h.data.Buttons[1].Group != "Living room TV" {
		t.Errorf("rename a button: %+v", h.data.Buttons[1])
	}
	if code, _ := call("POST", "/api/home/rename", `{"id":"l1","name":"Desk strip"}`); code != 200 || h.data.Lights[0].Name != "Desk strip" {
		t.Error("rename")
	}
}

func fmtJSON(v any) string { b, _ := json.Marshal(v); return string(b) }

func TestHomeAC(t *testing.T) {
	h := &homeServer{state: t.TempDir(), remotes: map[string]*broadlink{}, lights: map[string]*magicHome{}}
	h.data.Remotes = []homeRemote{{ID: "r1", Name: "Remote", IP: "127.0.0.1", MAC: "0a1b2c3d4e5f", DevType: 0x2737}}
	srv := httptest.NewServer(h.routes())
	defer srv.Close()
	call := func(path, body string) (int, map[string]any) {
		res, err := http.Post(srv.URL+path, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(res.Body).Decode(&out)
		return res.StatusCode, out
	}
	for _, bad := range []string{`{"name":"","remote":"r1","modes":["cool"],"fans":["auto"],"min":18,"max":26}`,
		`{"name":"AC","remote":"r1","modes":["cool"],"fans":["auto"],"min":10,"max":26}`,
		`{"name":"AC","remote":"r1","modes":["blast"],"fans":["auto"],"min":18,"max":26}`,
		`{"name":"AC","remote":"nope","modes":["cool"],"fans":["auto"],"min":18,"max":26}`} {
		if code, _ := call("/api/home/ac", bad); code == 200 {
			t.Errorf("taken: %s", bad)
		}
	}
	code, ac := call("/api/home/ac", `{"name":"Bedroom AC","remote":"r1","modes":["cool","dry"],"fans":["auto","medium"],"min":18,"max":26}`)
	if code != 200 || ac["id"] == "" {
		t.Fatalf("make: %d %v", code, ac)
	}
	id := ac["id"].(string)
	// What the Broadlink heard is kept for one setting, and only for a setting it's set up for.
	h.learning.Remote, h.learning.State, h.learning.Code = "r1", "heard", []byte{1, 2, 3}
	if code, _ := call("/api/home/ac/keep", `{"ac":"`+id+`","key":"heat/auto/30"}`); code == 200 {
		t.Error("a setting it isn't set up for")
	}
	code, ac = call("/api/home/ac/keep", `{"ac":"`+id+`","key":"cool/auto/24"}`)
	if code != 200 || fmtJSON(ac["learned"]) != `["cool/auto/24"]` || ac["codes"] != nil {
		t.Fatalf("keep: %d %v", code, ac)
	}
	if code, _ := call("/api/home/ac/keep", `{"ac":"`+id+`","key":"off"}`); code == 200 {
		t.Error("kept twice from one press")
	}
	// A setting not learned yet says so, plainly.
	code, out := call("/api/home/ac/set", `{"ac":"`+id+`","power":true,"mode":"cool","fan":"auto","temp":25}`)
	if code == 200 || !strings.Contains(fmt.Sprint(out["error"]), "Cool at 25° with the fan on auto isn't set up yet") {
		t.Errorf("not learned: %d %v", code, out)
	}
	code, out = call("/api/home/ac/set", `{"ac":"`+id+`","power":false}`)
	if code == 200 || !strings.Contains(fmt.Sprint(out["error"]), "Off press") {
		t.Errorf("off not learned: %d %v", code, out)
	}
	if !validACKey(h.data.ACs[0], "dry/medium/18") || validACKey(h.data.ACs[0], "cool/high/20") || validACKey(h.data.ACs[0], "cool/auto/27") {
		t.Error("settings it's set up for")
	}
	// Fan only has speeds and no temperatures; turbo is one press.
	fanAC := homeAC{Modes: []string{"cool", "fan", "turbo"}, Fans: []string{"low", "high"}, Min: 18, Max: 26}
	if !validACKey(fanAC, "fan/low") || validACKey(fanAC, "fan/low/24") || !validACKey(fanAC, "turbo") || validACKey(h.data.ACs[0], "turbo") {
		t.Error("fan speeds and turbo")
	}
	swingAC := homeAC{Modes: []string{"cool", "fan"}, Fans: []string{"auto"}, Swings: []string{"vertical"}, Min: 18, Max: 26}
	if !validACKey(swingAC, "cool/auto/24@vertical") || validACKey(swingAC, "cool/auto/24@horizontal") || !validACKey(swingAC, "fan/auto@vertical") || validACKey(fanAC, "cool/low/24@vertical") {
		t.Error("the same settings again with swing on, for the swings it has")
	}
	if acSettingKey(acState{Power: true, Mode: "cool", Fan: "auto", Temp: 22, Swing: "vertical"}) != "cool/auto/22@vertical" {
		t.Error("swing's codes")
	}
	if acSettingKey(acState{Power: true, Mode: "fan", Fan: "high", Temp: 24}) != "fan/high" || acSettingKey(acState{Power: true, Mode: "turbo"}) != "turbo" {
		t.Error("the code a fan or turbo setting uses")
	}
	// The last press heard while listening again is kept on asking.
	h.learning.State, h.learning.Code, h.learning.Last = "waiting", nil, []byte{9, 9}
	if code, ac := call("/api/home/ac/keep", `{"ac":"`+id+`","key":"off","last":true}`); code != 200 || !strings.Contains(fmtJSON(ac["learned"]), "off") {
		t.Errorf("keep the last press: %d %v", code, ac)
	}
}

// A strip shows a look: colours split or blended along all its LEDs, moving or still, or one of its own effects;
// dimming dims the look, a colour ends it, and looks can be kept.
func TestHomeLooks(t *testing.T) {
	ip, msgs := fakeLight(t)
	h := &homeServer{state: t.TempDir(), remotes: map[string]*broadlink{}, lights: map[string]*magicHome{}}
	h.data.Lights = []homeLight{{ID: "l1", Name: "Strip", IP: ip, MAC: "aa", Model: "AK001"}}
	srv := httptest.NewServer(h.routes())
	defer srv.Close()
	call := func(path, body string) (int, map[string]any) {
		res, err := http.Post(srv.URL+path, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(res.Body).Decode(&out)
		return res.StatusCode, out
	}
	last := func(cmd byte) []byte {
		all := msgs()
		for i := len(all) - 1; i >= 0; i-- {
			if m := all[i]; len(m) > 10 && m[0] == 0xb0 && m[10] == cmd {
				return m[10 : len(m)-1]
			}
		}
		return nil
	}

	// Its length, as tide seekers: the controller is told, and its last LED lit to check against.
	if code, _ := call("/api/home/light", `{"light":"l1","pixels":40}`); code != 200 {
		t.Fatal("strip length")
	}
	if c := last(0x62); c == nil || int(c[1])<<8|int(c[2]) != 40 || c[4] != 1 || c[5] != 0x01 || c[6] != 0x03 {
		t.Errorf("length kept with its chip and colour order: % x", c)
	}
	if row := last(0x59); row == nil || len(row) != 3+40*3+5+1 || row[3+39*3] != 255 || row[3] != 40 {
		t.Errorf("its last LED lit red, the rest dim: % x", row)
	}
	if h.data.Lights[0].Pixels != 40 {
		t.Error("the length is remembered")
	}

	// Half red, half blue, still.
	code, st := call("/api/home/light", `{"light":"l1","look":{"colours":["#ff0000","#0000ff"]},"brightness":100}`)
	row := last(0x59)
	if code != 200 || row == nil || row[3] != 255 || row[3+19*3] != 255 || row[3+20*3+2] != 255 || row[3+39*3+2] != 255 || row[3+40*3+2] != 1 {
		t.Fatalf("a 50-50 split along 40 LEDs, still: %d %v % x", code, st, row)
	}
	if look, _ := st["look"].(map[string]any); look == nil || look["level"] != float64(100) {
		t.Errorf("the light says it shows the look: %v", st)
	}
	// Dimmed: the same look at a quarter.
	call("/api/home/light", `{"light":"l1","brightness":25}`)
	if row := last(0x59); row == nil || row[3] != 64 || row[3+39*3+2] != 64 {
		t.Errorf("dimming dims the look: % x", row)
	}
	// Blended and flowing: from red to blue and round to red again, moving at its speed.
	call("/api/home/light", `{"light":"l1","look":{"colours":["#ff0000","#0000ff"],"blend":true,"motion":"flow","speed":70}}`)
	row = last(0x59)
	if row == nil || row[3] != 255 || row[3+20*3+2] != 255 || row[3+10*3] < 100 || row[3+10*3+2] < 100 || row[3+40*3+2] != 2 || row[3+40*3+3] != 70 {
		t.Errorf("a flowing blend: % x", row)
	}
	// The light's own effect.
	call("/api/home/light", `{"light":"l1","look":{"effect":37,"speed":40},"brightness":80}`)
	if fx := last(0x42); fx == nil || fx[1] != 37 || fx[2] != 40 || fx[3] != 80 {
		t.Errorf("effect 37: % x", fx)
	}
	for _, bad := range []string{`{"colours":[]}`, `{"colours":["red"]}`, `{"colours":["#ff0000"],"motion":"spin"}`, `{"effect":101}`} {
		if code, _ := call("/api/home/light", `{"light":"l1","look":`+bad+`}`); code == 200 {
			t.Errorf("accepted the look %s", bad)
		}
	}
	// One colour ends the look.
	_, st = call("/api/home/light", `{"light":"l1","rgb":"#00ff00"}`)
	if st["look"] != nil || h.data.Lights[0].Look != nil {
		t.Errorf("a colour ends the look: %v", st)
	}

	// Keeping a look, renaming it, removing it.
	code, saved := call("/api/home/saved", `{"name":"Evening","colours":["#ff2a00","#ff9a00"],"blend":true,"motion":"flow","speed":20}`)
	if code != 200 || saved["id"] == "" || saved["name"] != "Evening" || len(h.data.Saved) != 1 || !h.data.Saved[0].Blend {
		t.Fatalf("saved: %d %v", code, saved)
	}
	if code, _ := call("/api/home/saved", `{"name":"","colours":["#ff0000"]}`); code == 200 {
		t.Error("a look needs a name")
	}
	call("/api/home/rename", `{"id":"`+saved["id"].(string)+`","name":"Dusk"}`)
	res, _ := http.Get(srv.URL + "/api/home")
	var all map[string]any
	_ = json.NewDecoder(res.Body).Decode(&all)
	res.Body.Close()
	if s, _ := all["saved"].([]any); len(s) != 1 || s[0].(map[string]any)["name"] != "Dusk" || s[0].(map[string]any)["colours"] == nil {
		t.Errorf("saved looks, in the house: %v", all["saved"])
	}
	call("/api/home/remove", `{"id":"`+saved["id"].(string)+`"}`)
	if len(h.data.Saved) != 0 {
		t.Error("removing a saved look")
	}
}

// Every value is set, and the unit files take paths and ports from the profile rather than writing them out.
func TestProfile(t *testing.T) {
	for k, v := range map[string]string{"STATE": State, "HOME_STATE": HomeState, "LINKS_STATE": LinksState, "ROOT": Root, "APP_ADDR": AppAddr,
		"LINKS_ADDR": LinksAddr, "LINKS_PORT": LinksPort, "HOME_ADDR": HomeAddr, "DOWNLOADS_ADDR": DownloadsAddr, "MAC_ADDR": MacAddr,
		"UNITS": Units, "NET_CREDS": NetCreds, "TAILSCALE_CERTS": TailscaleCerts} {
		if v == "" {
			t.Errorf("%s isn't in profile.env", k)
		}
	}
	known := Values()
	for _, k := range []string{"OWNER", "HOST", "USER"} { // from deploy.env or the installer
		known[k] = "x"
	}
	units, _ := filepath.Glob("systemd/*")
	more, _ := filepath.Glob("../vault-downloads/systemd/*.service")
	written := regexp.MustCompile(`/var/lib/vault|/mnt/nas|127\.0\.0\.1:\d+`)
	for _, u := range append(units, more...) {
		b, _ := os.ReadFile(u)
		for _, line := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(line, "#") {
				continue
			}
			if m := written.FindString(line); m != "" {
				t.Errorf("%s: %q is written out; use its @KEY@ from profile.env", filepath.Base(u), m)
			}
			for _, m := range regexp.MustCompile(`@([A-Z_]+)@`).FindAllStringSubmatch(line, -1) {
				if known[m[1]] == "" {
					t.Errorf("%s: @%s@ isn't in profile.env", filepath.Base(u), m[1])
				}
			}
		}
	}
}

func TestLang(t *testing.T) {
	for _, tok := range []string{"en", "eng", "English", " ENG "} {
		if !Is(tok, "en") {
			t.Errorf("%q is English", tok)
		}
	}
	if Is("hin", "en") || !Is("hin", "hi") {
		t.Error("Hindi")
	}
	if Code3("fr") != "fre" || Code3("hi") != "hin" || Code3("en") != "eng" {
		t.Errorf("Code3: %s %s %s", Code3("fr"), Code3("hi"), Code3("en"))
	}
	if got := Words("hi"); !slices.Equal(got, []string{"hi", "hin", "hindi"}) {
		t.Errorf("Words: %v", got)
	}
}

// A link opens just what it names, read-only, until it runs out or is stopped; nothing else on the drive is reachable.
func TestShareLinks(t *testing.T) {
	s, h, root := setup(t)
	_ = os.MkdirAll(filepath.Join(root, "Trip/Day 1"), 0o755)
	_ = os.WriteFile(filepath.Join(root, "Trip/Day 1/beach.jpg"), []byte("jpeg"), 0o644)
	_ = os.WriteFile(filepath.Join(root, "Trip/.secret"), []byte("no"), 0o644)
	_ = os.WriteFile(filepath.Join(root, "notes.txt"), []byte("private notes"), 0o644)
	for _, bad := range []string{`{"path":"Trip","hours":5}`, `{"path":"../x","hours":24}`, `{"path":"","hours":24}`, `{"path":"Nope","hours":24}`} {
		if post(h, "/api/links", bad).Code == 200 {
			t.Errorf("accepted %s", bad)
		}
	}
	var made struct{ URL, Token string }
	w := post(h, "/api/links", `{"path":"Trip","hours":24}`)
	_ = json.Unmarshal(w.Body.Bytes(), &made)
	if w.Code != 200 || !strings.HasPrefix(made.URL, "https://"+host+":"+LinksPort+"/s/") || len(made.Token) != 22 {
		t.Fatalf("make: %d %s", w.Code, w.Body.String())
	}
	if b := get(h, "/api/links?path=Trip").Body.String(); !strings.Contains(b, made.Token) {
		t.Errorf("listed: %s", b)
	}
	pub := Handler(s.cfg.state, root, t.TempDir(), linkSubtitles)
	open := func(p string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		pub.ServeHTTP(w, httptest.NewRequest("GET", p, nil))
		return w
	}
	if b := open("/s/" + made.Token).Body.String(); !strings.Contains(b, "Day 1") || strings.Contains(b, "secret") {
		t.Errorf("folder page: %s", b)
	}
	if b := open("/s/" + made.Token + "/d/Day%201").Body.String(); !strings.Contains(b, "beach.jpg") || !strings.Contains(b, "Download all") {
		t.Errorf("subfolder page: %s", b)
	}
	if b := open("/s/" + made.Token + "/f/Day%201/beach.jpg").Body.String(); !strings.Contains(b, `<div class="stage"><img`) || !strings.Contains(b, "Download") {
		t.Errorf("preview page: %s", b)
	}
	zw := open("/s/" + made.Token + "/zip")
	zr, err := zip.NewReader(bytes.NewReader(zw.Body.Bytes()), int64(zw.Body.Len()))
	if err != nil || len(zr.File) != 1 || zr.File[0].Name != "Trip/Day 1/beach.jpg" {
		t.Errorf("zip: %v %d", err, zw.Code)
	}
	if w := open("/s/" + made.Token + "/raw/Day%201/beach.jpg?dl=1"); w.Code != 200 || w.Body.String() != "jpeg" || !strings.Contains(w.Header().Get("Content-Disposition"), "attachment") {
		t.Errorf("download: %d %q %v", w.Code, w.Body.String(), w.Header())
	}
	for _, p := range []string{"/s/" + made.Token + "/raw/../notes.txt", "/s/" + made.Token + "/raw/.secret", "/s/" + made.Token + "/raw/%2e%2e/notes.txt", "/s/" + made.Token + "/zip/..", "/s/AAAAAAAAAAAAAAAAAAAAAA", "/api/list"} {
		if w := open(p); w.Code == 200 || strings.Contains(w.Body.String(), "private notes") || strings.Contains(w.Body.String(), `"no"`) {
			t.Errorf("%s reached: %d", p, w.Code)
		}
	}
	// A file link plays images in the page; anything else is only a download.
	var one struct{ Token string }
	_ = json.Unmarshal(post(h, "/api/links", `{"path":"Trip/Day 1/beach.jpg","hours":1}`).Body.Bytes(), &one)
	if b := open("/s/" + one.Token).Body.String(); !strings.Contains(b, `<div class="stage"><img`) || !strings.Contains(b, "Download") {
		t.Errorf("file page: %s", b)
	}
	// Expired, and stopped.
	list := Load(s.cfg.state)
	list[1].Expires = time.Now().Add(-time.Minute).Unix()
	seedLinks(s.cfg.state, list)
	if open("/s/"+one.Token).Code != http.StatusGone {
		t.Error("an expired link should say so")
	}
	post(h, "/api/links/remove", `{"token":"`+made.Token+`"}`)
	if open("/s/"+made.Token).Code != http.StatusNotFound {
		t.Error("a stopped link should stop at once")
	}
	// Someone let in links only their own things.
	post(h, "/api/people/add", `{"login":"a@x.com","name":"Asha"}`)
	_ = os.MkdirAll(filepath.Join(root, ".nas_users/asha/Docs"), 0o755)
	m := loadMembers(s.cfg.state)[0]
	mk := func(body string) int {
		r := withMember(httptest.NewRequest("POST", "/api/links", strings.NewReader(body)), m)
		err := s.handleLinkMake(httptest.NewRecorder(), r)
		var he httpError
		if errors.As(err, &he) {
			return he.Code
		}
		if err != nil {
			return 500
		}
		return 200
	}
	if mk(`{"path":"Docs","hours":24}`) != 200 || Load(s.cfg.state)[len(Load(s.cfg.state))-1].Path != ".nas_users/asha/Docs" {
		t.Error("Asha links his own folder")
	}
	if mk(`{"path":"Shared/Family","hours":24}`) == 200 || mk(`{"path":".nas_movies","hours":24}`) == 200 {
		t.Error("only his own things")
	}
}

// A link can be limited to a number of people, each counted once however much they look around, and changed later.
func TestLinkLimits(t *testing.T) {
	s, h, root := setup(t)
	_ = os.WriteFile(filepath.Join(root, "notes.txt"), []byte("hello"), 0o644)
	var made struct{ Token string }
	_ = json.Unmarshal(post(h, "/api/links", `{"path":"notes.txt","hours":24,"opens":1}`).Body.Bytes(), &made)
	opens := t.TempDir()
	pub := Handler(s.cfg.state, root, opens, linkSubtitles)
	visit := func(p string, cookies []*http.Cookie) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", p, nil)
		for _, c := range cookies {
			r.AddCookie(c)
		}
		w := httptest.NewRecorder()
		pub.ServeHTTP(w, r)
		return w
	}
	first := visit("/s/"+made.Token, nil)
	if first.Code != 200 || !strings.Contains(first.Body.String(), "hello") {
		t.Fatalf("first visitor: %d", first.Code)
	}
	jar := first.Result().Cookies()
	if visit("/s/"+made.Token+"/raw?dl=1", jar).Code != 200 || visit("/s/"+made.Token, jar).Code != 200 {
		t.Error("the same visitor looking around isn't counted again")
	}
	if w := visit("/s/"+made.Token, nil); w.Code != http.StatusGone || !strings.Contains(w.Body.String(), "used up") {
		t.Errorf("a second person: %d", w.Code)
	}
	forged := []*http.Cookie{{Name: jar[0].Name, Value: strings.Repeat("0", 64)}}
	if visit("/s/"+made.Token, forged).Code != http.StatusGone {
		t.Error("a made-up cookie doesn't get in")
	}
	// Changed afterwards: more opens, longer.
	if w := post(h, "/api/links/change", `{"token":"`+made.Token+`","opens":5,"hours":720}`); w.Code != 200 {
		t.Fatalf("change: %d %s", w.Code, w.Body.String())
	}
	if l := Load(s.cfg.state)[0]; l.MaxOpens != 5 || l.Expires < time.Now().Add(700*time.Hour).Unix() {
		t.Errorf("changed: %+v", l)
	}
	if visit("/s/"+made.Token, nil).Code != 200 {
		t.Error("with more opens allowed, someone new gets in")
	}
	if post(h, "/api/links/change", `{"token":"`+made.Token+`","hours":3}`).Code == 200 {
		t.Error("only the offered lifetimes")
	}
}

// Links say how they're doing (opened, used up, ended) and stay listed until deleted; Files learns what's shared.
func TestLinkStatusAndBadges(t *testing.T) {
	s, h, root := setup(t)
	_ = os.MkdirAll(filepath.Join(root, "Trip"), 0o755)
	_ = os.WriteFile(filepath.Join(root, "Trip/a.jpg"), []byte("12345"), 0o644)
	post(h, "/api/people/add", `{"login":"a@x.com","name":"Asha"}`)
	post(h, "/api/shares/save", `{"name":"Trip","path":"Trip","people":[{"id":"asha"}]}`)
	var made struct{ Token string }
	_ = json.Unmarshal(post(h, "/api/links", `{"path":"Trip/a.jpg","hours":1,"opens":1}`).Body.Bytes(), &made)
	if b := get(h, "/api/shared-paths").Body.String(); !strings.Contains(b, `"people":["Trip"]`) || !strings.Contains(b, `"links":["Trip/a.jpg"]`) {
		t.Errorf("shared paths: %s", b)
	}
	pub := Handler(s.cfg.state, root, s.cfg.opens, linkSubtitles)
	w := httptest.NewRecorder()
	pub.ServeHTTP(w, httptest.NewRequest("GET", "/s/"+made.Token, nil))
	if b := get(h, "/api/links").Body.String(); !strings.Contains(b, `"usedUp":true`) || !strings.Contains(b, `"opens":1`) {
		t.Errorf("used up: %s", b)
	}
	list := Load(s.cfg.state)
	list[0].Expires = time.Now().Add(-time.Hour).Unix()
	seedLinks(s.cfg.state, list)
	if b := get(h, "/api/links").Body.String(); !strings.Contains(b, `"expired":true`) {
		t.Errorf("an ended link stays listed, marked: %s", b)
	}
	if b := get(h, "/api/shared-paths").Body.String(); strings.Contains(b, "a.jpg") {
		t.Errorf("but isn't badged as live: %s", b)
	}
	post(h, "/api/links/change", `{"token":"`+made.Token+`","hours":24,"opens":0}`)
	if b := get(h, "/api/links").Body.String(); !strings.Contains(b, `"expired":false`) || !strings.Contains(b, `"usedUp":false`) {
		t.Errorf("changing it brings it back: %s", b)
	}
	list = Load(s.cfg.state)
	list[0].Expires = time.Now().Add(-31 * 24 * time.Hour).Unix()
	seedLinks(s.cfg.state, list)
	if get(h, "/api/links"); len(Load(s.cfg.state)) != 0 {
		t.Error("a month after ending, it's tidied away")
	}
	// The recipient's folder page: its size, and a download on each tile.
	var folder struct{ Token string }
	_ = json.Unmarshal(post(h, "/api/links", `{"path":"Trip","hours":1}`).Body.Bytes(), &folder)
	w = httptest.NewRecorder()
	pub.ServeHTTP(w, httptest.NewRequest("GET", "/s/"+folder.Token, nil))
	if b := w.Body.String(); !strings.Contains(b, "Download all (.zip, 5 B)") || !strings.Contains(b, `class="get" href="/s/`+folder.Token+`/raw/a.jpg?dl=1"`) {
		t.Errorf("folder page: %s", b)
	}
}

// Someone let in can cast from the library: the TV link is kept in their own folder, and the link server, reading
// the owner's, finds it there too; only TV links into the library, nothing else of theirs.
func TestMemberCastLinksReachLinkServer(t *testing.T) {
	state := t.TempDir()
	member := filepath.Join(state, "users", "dad")
	_ = os.MkdirAll(member, 0o700)
	seedLinks(member, []shareLink{
		{Token: "cast-token-0000000000a", Path: ".nas_movies/Film/Film.mp4", Cast: true, Expires: time.Now().Add(time.Hour).Unix()},
		{Token: "share-token-000000000b", Path: "Documents/tax.pdf", Expires: time.Now().Add(time.Hour).Unix()},
	})
	got := MembersCast(state)
	if len(got) != 1 || got[0].Token != "cast-token-0000000000a" {
		t.Fatalf("found %+v", got)
	}
}

// seedLinks puts list in state's links file as it is, for a test to start from.
func seedLinks(state string, list []shareLink) {
	_ = LinkDoc(state).Update(func(l *[]shareLink) error { *l = list; return nil })
}

// Links made at once are all kept, and what's over is tidied away whenever the links change.
func TestLinkStoreKeepsEveryChange(t *testing.T) {
	state := t.TempDir()
	now := time.Now()
	seedLinks(state, []shareLink{
		{Token: "old", Path: "a", Expires: now.Add(-keepEnded - time.Hour).Unix()},
		{Token: "tv", Path: "b", Cast: true, Expires: now.Add(-time.Minute).Unix()},
		{Token: "ended", Path: "c", Expires: now.Add(-time.Hour).Unix()},
	})
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := makeLink(state, shareLink{Path: fmt.Sprint("f", i), Expires: now.Add(time.Hour).Unix()}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	list := Load(state)
	if len(list) != 21 {
		t.Fatalf("kept %d links, want the 20 made and the one only just ended", len(list))
	}
	if slices.ContainsFunc(list, func(l shareLink) bool { return l.Token == "old" || l.Token == "tv" }) {
		t.Error("a link long over, or a TV link that ended, is still kept")
	}
}

func TestParseTitle(t *testing.T) {
	cases := []struct {
		in, title, year string
		s, e            int
	}{
		{"Dreamfall.2010.1080p.BluRay.x264.mkv", "Dreamfall", "2010", 0, 0},
		{"Neon Hunter 2049 (2017).mp4", "Neon Hunter 2049", "2017", 0, 0},
		{"The_Night_Warden_[2008]_720p.mkv", "The Night Warden", "2008", 0, 0},
		{"Burning.Lane.S01E02.720p.HDTV.mkv", "Burning Lane", "", 1, 2},
		{"roommates 3x07.avi", "roommates", "", 3, 7},
		{"3 Idiots Hindi 1080p WEB-DL.mkv", "3 Idiots", "", 0, 0},
		{"1917.2019.mkv", "1917", "2019", 0, 0},
		{"Home video.mp4", "Home video", "", 0, 0},
		{"big_buck_bunny_720p_surround.avi", "big buck bunny", "", 0, 0},
		{"The_Lattice_1999_1080p.mkv", "The Lattice", "1999", 0, 0},
		{"www.example.site - Night Train The Return (2026) Hindi HQ PreDVD - 1080p - x264 - 2.6GB.mkv", "Night Train The Return", "2026", 0, 0},
		{"www.example.org    -    Night Train 2 (2022) 1080p WEB-DL.mkv", "Night Train 2", "2022", 0, 0},
		{"[GRP.MX] Orbit (2021) 1080p.mp4", "Orbit", "2021", 0, 0},
		{"[GRP] www.site.com - The.Bureau.S02E03.720p.mkv", "The Bureau", "", 2, 3},
	}
	for _, c := range cases {
		title, year, s, e := ParseTitle(c.in)
		if title != c.title || year != c.year || s != c.s || e != c.e {
			t.Errorf("%s: got %q %q %d %d", c.in, title, year, s, e)
		}
	}
}

func TestQueryVariants(t *testing.T) {
	cases := map[string][]string{
		"sunfox":    {"sunfox", "sun-fox", "sun fox"},
		"Sun-Fox":   {"sun-fox", "sun fox", "sunfox"},
		"sun fox":   {"sun fox", "sun-fox", "sunfox"},
		"moonman 2": {"moonman 2", "moon-man 2", "moon man 2"},
	}
	for in, want := range cases {
		got := QueryVariants(in)
		if strings.Join(got, "|") != strings.Join(want, "|") {
			t.Errorf("%q: got %q want %q", in, got, want)
		}
	}
	if !Relevant("Sun-Fox.No.Way.Back.2021.1080p", "sunfox") || !Relevant("SunFox 2", "sun fox") {
		t.Error("a real match was dropped")
	}
	if Relevant("Star Flix And Chill", "starflix") == false {
		t.Error("squashed match should count")
	}
	if Relevant("Fishing net, flix collection", "dreamfall") {
		t.Error("noise from a split counted")
	}
}

// Films and series are told apart by their names, so nobody is asked where a download goes.
func TestGuessKind(t *testing.T) {
	for name, want := range map[string]string{
		"Orbit.Part.Two.2024.1080p.WEBRip.x265": "movie", "Sun-Fox.Bright.New.Day.2026.1080p.WEBRip.10Bit.DDP5.1.x265-NOGRP": "movie",
		"Burnt 2015 1080p BluRay x264 DTS-JYK": "movie", "2001 A Space Odyssey 1968": "movie",
		"Hollow.S01E01.1080p": "tv", "The Badger S02 COMPLETE 720p": "tv", "Roommates Season 1-10": "tv", "Show.Complete.Series.1080p": "tv", "Show 1x02": "tv",
	} {
		if got := GuessKind(name); got != want {
			t.Errorf("%s: %s, want %s", name, got, want)
		}
	}
}

// Anime numbered straight through is read as episodes of a series, not films.
func TestAnimeNames(t *testing.T) {
	for _, c := range []struct {
		file, title string
		ep          int
	}{
		{"[FanSubs] Tide Seekers - 1158 (1080p) [ABCD1234].mkv", "Tide Seekers", 1158},
		{"[ToonsHub] Tide Seekers EP1159 1080p CR WEB-DL.mkv", "Tide Seekers", 1159},
		{"Tide.Seekers.S01E1158.1080p.CR.WEB-DL.mkv", "Tide Seekers", 1158},
		{"[RawCrew] Tide Seekers - 1100v2 [1080p].mkv", "Tide Seekers", 1100},
	} {
		title, _, season, ep := ParseTitle(c.file)
		if title != c.title || ep != c.ep || season != 1 || GuessKind(c.file) != "tv" {
			t.Errorf("%s: %q s%d e%d %s", c.file, title, season, ep, GuessKind(c.file))
		}
	}
	if GuessKind("Sun-Fox - Across the Sun-Sea (2023) 1080p.mkv") != "movie" {
		t.Error("a film with a dash in its name is still a film")
	}
}

// Names with accents are searched plainly too, and match releases written either way.
func TestAccentsFold(t *testing.T) {
	if v := QueryVariants("Pokémon Ultimate Journeys"); len(v) < 2 || v[1] != "pokemon ultimate journeys" {
		t.Errorf("variants %q", v)
	}
	if !Relevant("Pokemon Ultimate Journeys S02E28 1080p", "pokémon ultimate journeys") || !Relevant("Kazeboy Shippuden 400", "kazeboy shippūden") {
		t.Error("an accented search doesn't match plain release names")
	}
}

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
		Meta  TrickMeta
	}
	for i := 0; i < 120 && !got.Ready; i++ {
		_ = json.Unmarshal(get(h, q).Body.Bytes(), &got)
		if !got.Ready {
			time.Sleep(250 * time.Millisecond)
		}
	}
	if !got.Ready || got.Meta.Count != 4 || got.Meta.Sheets != 1 || got.Meta.Interval != TrickEvery {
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
	_ = WriteJSONFile(filepath.Join(s.cfg.state, "tmdb.json"), map[string]string{"Key": "abc123"}, 0o600)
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
	if !preferredSound(Stream{Tags: map[string]string{"language": "hin"}}) || preferredSound(Stream{Tags: map[string]string{"language": "eng"}}) {
		t.Error("Hindi sound first")
	}
	t.Cleanup(func() { _ = saveLanguages(s.cfg.state, nil) })
}

// Release names, as both readers must read them: this one (the library, and the Downloads add-on picking an
// episode out of a pack) and the web app's (frontend/web/src/helpers/titles.js, tested on the same file).
func TestReleaseNamesShared(t *testing.T) {
	b, err := os.ReadFile("testdata/release-names.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name, Title, Year string
		Season, Episode   int
	}
	if err := json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		title, year, season, episode := ParseTitle(c.Name)
		if title != c.Title || year != c.Year || season != c.Season || episode != c.Episode {
			t.Errorf("%s: %q %q S%d E%d, want %q %q S%d E%d", c.Name, title, year, season, episode, c.Title, c.Year, c.Season, c.Episode)
		}
	}
}

// A film's queue, Mac and subtitle records follow it when it's renamed or its folder moves, and go when it's gone.
func TestFilmRecordsFollowMoves(t *testing.T) {
	m := map[string]string{
		".nas_movies/Film 2020/Film.2020.mkv":   "waiting",
		".nas_movies/Other 2021/Other.2021.mkv": "done",
		".nas_movies/Gone 2019/Gone.2019.mkv":   "waiting",
	}
	changed := followMoves(m, []move{
		{From: ".nas_movies/Film 2020", To: ".nas_movies/Film (2020)"},
		{From: ".nas_movies/Gone 2019/Gone.2019.mkv", To: ""},
	})
	want := map[string]string{
		".nas_movies/Film (2020)/Film.2020.mkv": "waiting",
		".nas_movies/Other 2021/Other.2021.mkv": "done",
	}
	if !changed || !maps.Equal(m, want) {
		t.Errorf("after the moves: %v", m)
	}
	if followMoves(m, []move{{From: ".nas_movies/Elsewhere", To: ".nas_movies/There"}}) {
		t.Error("a move of something else changes nothing")
	}
}

// The nightly copy: everything but caches, changes only after the first time, and what it replaces kept aside.
func TestBackupCopy(t *testing.T) {
	if out, err := exec.Command("rsync", "--version").Output(); err != nil || !strings.Contains(string(out), "version 3") {
		t.Skip("no rsync 3 here")
	}
	root, state, drive := t.TempDir(), t.TempDir(), t.TempDir()
	put := func(p, s string) {
		_ = os.MkdirAll(filepath.Dir(filepath.Join(root, p)), 0o755)
		_ = os.WriteFile(filepath.Join(root, p), []byte(s), 0o644)
	}
	put("Photos/a.jpg", "one")
	put("Docs/b.txt", "two")
	put(".vault/thumbs/x.jpg", "cache")
	put(".nas_movies/Film/film.mp4", strings.Repeat("f", 1<<20))
	_ = os.WriteFile(filepath.Join(state, "users.json"), []byte(`{}`), 0o600)
	dest := filepath.Join(drive, BackupDir)
	var seen []float64
	put(".nas_users/asha/notes.txt", "asha's")
	put(".nas_users/ben/notes.txt", "ben's")
	put("Docs/big.bin", strings.Repeat("d", 1<<20))
	_ = os.WriteFile(filepath.Join(state, "users.json"), []byte(`{"members":[{"id":"asha","login":"a@x","name":"Asha"},{"id":"ben","login":"b@x","name":"Ben","noBackup":true}]}`), 0o600)
	leave := BackupLeaveOut(root, state)
	copied, skipped, err := backupCopy(root, state, dest, filepath.Join(dest, "Replaced or deleted", "night1"), leave, func(d float64) { seen = append(seen, d) })
	if err != nil || skipped != 0 || copied < 1<<20 {
		t.Fatalf("first copy: %d %d %v", copied, skipped, err)
	}
	for p, want := range map[string]string{"Files/Photos/a.jpg": "one", "Files/Docs/b.txt": "two", "Files/.nas_users/asha/notes.txt": "asha's"} {
		if b, _ := os.ReadFile(filepath.Join(dest, p)); string(b) != want {
			t.Errorf("%s: %q", p, b)
		}
	}
	for _, p := range []string{"Files/.vault/thumbs/x.jpg", "Files/.nas_movies/Film/film.mp4", "Files/.nas_users/ben/notes.txt"} {
		if _, err := os.Stat(filepath.Join(dest, p)); err == nil {
			t.Errorf("%s is in the backup: films, previews, and those left out aren't", p)
		}
	}
	if _, err := os.Stat(filepath.Join(dest, "V-alt settings/users.json")); err != nil {
		t.Error("V-alt's settings aren't backed up")
	}
	// The next night: one file changed, one deleted.
	put("Docs/b.txt", "two, edited")
	_ = os.Remove(filepath.Join(root, "Photos/a.jpg"))
	copied, _, err = backupCopy(root, state, dest, filepath.Join(dest, "Replaced or deleted", "night2"), leave, func(float64) {})
	if err != nil || copied > 1000 {
		t.Fatalf("second copy only takes what changed: %d %v", copied, err)
	}
	if _, err := os.Stat(filepath.Join(dest, "Files/Photos/a.jpg")); err == nil {
		t.Error("a deleted file stays in the copy")
	}
	if b, _ := os.ReadFile(filepath.Join(dest, "Replaced or deleted/night2/Photos/a.jpg")); string(b) != "one" {
		t.Error("the deleted file isn't kept aside")
	}
	if b, _ := os.ReadFile(filepath.Join(dest, "Replaced or deleted/night2/Docs/b.txt")); string(b) != "two" {
		t.Error("the file as it was before isn't kept aside")
	}
	// A month on, what was set aside goes.
	old := filepath.Join(dest, "Replaced or deleted", time.Now().Add(-40*24*time.Hour).Format("2006-01-02 1504"))
	recent := filepath.Join(dest, "Replaced or deleted", time.Now().Add(-2*24*time.Hour).Format("2006-01-02 1504"))
	_ = os.MkdirAll(old, 0o755)
	_ = os.MkdirAll(recent, 0o755)
	pruneAside(filepath.Join(dest, "Replaced or deleted"))
	if _, err := os.Stat(old); err == nil {
		t.Error("kept aside past a month")
	}
	if _, err := os.Stat(recent); err != nil {
		t.Error("removed too soon")
	}
}

func TestBackupAlerts(t *testing.T) {
	now := time.Now()
	if ti, _ := backupAlert([]byte(`{"state":"not-set-up"}`), now); ti != "" {
		t.Error("no backup isn't a new warning each check")
	}
	if ti, d := backupAlert([]byte(`{"state":"failed","error":"The backup drive is full."}`), now); ti == "" || d != "The backup drive is full." {
		t.Errorf("failed: %q %q", ti, d)
	}
	if ti, _ := backupAlert([]byte(fmt.Sprintf(`{"state":"ok","last":%d}`, now.Add(-4*24*time.Hour).Unix())), now); ti == "" {
		t.Error("days without a copy aren't noticed")
	}
	if ti, _ := backupAlert([]byte(fmt.Sprintf(`{"state":"ok","last":%d}`, now.Add(-20*time.Hour).Unix())), now); ti != "" {
		t.Error("last night's copy is fine")
	}
}

// A router's share: its own small space, with each drive a folder inside; the drive's folder is found.
func TestFindWritable(t *testing.T) {
	dir := t.TempDir()
	if f, err := findWritable(dir); err != nil || f != "" {
		t.Errorf("a share that takes files is used as it is: %q %v", f, err)
	}
	if os.Geteuid() == 0 {
		t.Skip("root can write anywhere")
	}
	ro := t.TempDir()
	_ = os.MkdirAll(filepath.Join(ro, "usb1_1"), 0o755)
	_ = os.MkdirAll(filepath.Join(ro, "usb1_2"), 0o555)
	_ = os.Chmod(ro, 0o555)
	defer os.Chmod(ro, 0o755)
	if f, err := findWritable(ro); err != nil || f != "usb1_1" {
		t.Errorf("the drive's folder: %q %v", f, err)
	}
	_ = os.Chmod(filepath.Join(ro, "usb1_1"), 0o555)
	defer os.Chmod(filepath.Join(ro, "usb1_1"), 0o755)
	if _, err := findWritable(ro); err == nil || !strings.Contains(err.Error(), "only lets files be read") {
		t.Errorf("read-only: %v", err)
	}
}

func TestCareTestsAndAlerts(t *testing.T) {
	passed, failed := true, false
	var sm smartJSON
	sm.PowerOn = &struct {
		Hours int64 `json:"hours"`
	}{Hours: 500}
	sm.Log.Standard.Table = append(sm.Log.Standard.Table, struct {
		Type struct {
			String string `json:"string"`
		} `json:"type"`
		Status struct {
			String string `json:"string"`
			Passed *bool  `json:"passed"`
		} `json:"status"`
		Hours int64 `json:"lifetime_hours"`
	}{}, struct {
		Type struct {
			String string `json:"string"`
		} `json:"type"`
		Status struct {
			String string `json:"string"`
			Passed *bool  `json:"passed"`
		} `json:"status"`
		Hours int64 `json:"lifetime_hours"`
	}{})
	sm.Log.Standard.Table[0].Type.String, sm.Log.Standard.Table[0].Status.String, sm.Log.Standard.Table[0].Status.Passed, sm.Log.Standard.Table[0].Hours = "Short offline", "Completed: read failure", &failed, 498
	sm.Log.Standard.Table[1].Type.String, sm.Log.Standard.Table[1].Status.String, sm.Log.Standard.Table[1].Status.Passed, sm.Log.Standard.Table[1].Hours = "Extended offline", "Completed without error", &passed, 400
	now := time.Now()
	tests := testsFrom(sm, now)
	if len(tests) != 2 || tests[0].Kind != "Short" || tests[0].Passed || now.Unix()-tests[0].At != 2*3600 || tests[1].Kind != "Extended" {
		t.Fatalf("tests: %+v", tests)
	}
	state := t.TempDir()
	updateCare(state, func(c *careState) { c.Drive.Tests = tests; c.Updates.Reboot = true })
	b, _ := os.ReadFile(filepath.Join(state, careFile))
	keys := map[string]string{}
	for _, a := range careAlerts(b) {
		keys[a.Key] = a.Level
	}
	if keys["drive-test"] != "critical" || keys["updates-restart"] != "warning" {
		t.Errorf("alerts: %v", keys)
	}
	if driveTesting(state) {
		t.Error("no test running")
	}
	updateCare(state, func(c *careState) { c.Drive.Running, c.Drive.Until = "long", time.Now().Add(time.Hour).Unix() })
	if !driveTesting(state) {
		t.Error("a test running keeps the drive awake")
	}
}

// The health check's own messages: a warning hovering around its line is said once; a serious problem's end is said.
func TestAlertMessagesStayQuiet(t *testing.T) {
	st := map[string]*alertState{}
	warm := []Alert{{Key: "drive-warm", Level: "warning", Title: "Drive is running warm"}}
	gone := []Alert{{Key: "drive-missing", Level: "critical", Title: "Drive not connected"}}
	n := int64(1_000_000)
	said := 0
	for i := 0; i < 6; i++ { // on, off, on, off… every few minutes
		if i%2 == 0 {
			said += len(reconcileAlerts(st, warm, n))
		} else {
			said += len(reconcileAlerts(st, nil, n))
		}
		n += 300
	}
	if said != 1 {
		t.Errorf("a warning flapping for half an hour: %d messages, want 1", said)
	}
	reconcileAlerts(st, gone, n)
	out := reconcileAlerts(st, nil, n+60)
	if len(out) != 1 || out[0].Title != "Drive connected again" {
		t.Errorf("a serious problem's end: %+v", out)
	}
}

func TestCPUSince(t *testing.T) {
	saved := filepath.Join(t.TempDir(), "cpu.json")
	now := cpuTimes{Busy: 100, Idle: 800, IOWait: 100}
	read := func() (cpuTimes, bool) { return now, true }
	if b, w := cpuSince(saved, read); b != nil || w != nil {
		t.Error("the first check has nothing to compare with")
	}
	now = cpuTimes{Busy: 200, Idle: 1500, IOWait: 300} // +100 busy, +700 idle, +200 waiting
	b, w := cpuSince(saved, read)
	if b == nil || w == nil || *b != 10 || *w != 20 {
		t.Errorf("got %v %v, want 10%% busy and 20%% waiting", b, w)
	}
	now = cpuTimes{Busy: 5, Idle: 50, IOWait: 1} // the Pi restarted: counters went back
	if b, _ := cpuSince(saved, read); b != nil {
		t.Error("a restart should give no figure rather than a wrong one")
	}
}

// The HTTPS certificate's end date is read from Tailscale's copy, and two weeks before, a warning says it isn't renewing.
func TestCertExpiry(t *testing.T) {
	dir := t.TempDir()
	if certExpiry(dir) != "" {
		t.Error("no certificate, no date")
	}
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	end := time.Now().Add(10 * 24 * time.Hour).Truncate(time.Second)
	der, _ := x509.CreateCertificate(rand.Reader, &x509.Certificate{SerialNumber: big.NewInt(1), NotAfter: end}, &x509.Certificate{SerialNumber: big.NewInt(1), NotAfter: end}, &key.PublicKey, key)
	_ = os.WriteFile(filepath.Join(dir, "example.ts.net.crt"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644)
	got := certExpiry(dir)
	if got != end.UTC().Format(time.RFC3339) {
		t.Fatalf("expiry: %q", got)
	}
	st := Status{CertExpiry: got, TailOnline: true}
	found := false
	for _, a := range BuildAlerts(&st, time.Now()) {
		found = found || a.Key == "https-cert"
	}
	if !found {
		t.Error("ten days left should warn")
	}
}

// A dip for a few seconds, while a drive spins up, isn't low power now; power still low a moment later is.
func TestPowerDipIsntLowNow(t *testing.T) {
	old, oldWait := readThrottled, powerRecheck
	defer func() { readThrottled, powerRecheck = old, oldWait }()
	powerRecheck = 0
	reads := []uint64{0x50005, 0x50000}
	readThrottled = func() (uint64, bool) {
		v := reads[0]
		if len(reads) > 1 {
			reads = reads[1:]
		}
		return v, true
	}
	if p := collectPower(); p.LowNow || p.SlowedNow || !p.LowSinceBoot {
		t.Errorf("a passing dip: %+v", p)
	}
	reads = []uint64{0x50005, 0x50005}
	if p := collectPower(); !p.LowNow {
		t.Errorf("still low a moment later: %+v", p)
	}
}

func TestAlertsAreRaisedOnceAndCleared(t *testing.T) {
	st := map[string]*alertState{}
	now := int64(1000)
	bad := []Alert{{Key: "drive-missing", Level: "critical", Title: "Drive missing"}}
	if got := reconcileAlerts(st, bad, now); len(got) != 1 {
		t.Fatalf("first: %d", len(got))
	}
	if got := reconcileAlerts(st, bad, now+300); len(got) != 0 {
		t.Fatalf("repeat notified: %d", len(got))
	}
	if got := reconcileAlerts(st, bad, now+90000); len(got) != 1 {
		t.Fatalf("daily reminder: %d", len(got))
	}
	got := reconcileAlerts(st, nil, now+90300)
	if len(got) != 1 || got[0].Title != "Drive connected again" || got[0].Level != "resolved" {
		t.Fatalf("resolved: %+v", got)
	}
	// One low-voltage reading is a spin-up dip, and only a second one in a row is worth a message.
	flicker := []Alert{{Key: "power-low", Level: "warning", Title: "Low voltage", AfterSeen: 2}}
	if got := reconcileAlerts(st, flicker, now); len(got) != 0 {
		t.Fatalf("flicker notified: %d", len(got))
	}
	if got := reconcileAlerts(st, flicker, now+300); len(got) != 1 {
		t.Fatalf("sustained: %d", len(got))
	}
}

func TestRunGivesUp(t *testing.T) {
	start := time.Now()
	_, err := RunCommand(200*time.Millisecond, "sleep", "5")
	if !errors.Is(err, ErrBusy) || time.Since(start) > 3*time.Second {
		t.Fatalf("a stuck step: %v after %v", err, time.Since(start))
	}
	if _, err := RunCommand(5*time.Second, "sh", "-c", "echo oops >&2; exit 3"); err == nil || errors.Is(err, ErrBusy) || !strings.Contains(err.Error(), "oops") {
		t.Fatalf("a failed step should say what it said: %v", err)
	}
	if out, err := RunCommand(5*time.Second, "echo", "hi"); err != nil || out != "hi\n" {
		t.Fatalf("%q %v", out, err)
	}
}

// Every unit V-alt names exists in backend/systemd (or is one of the add-on's, a person's own or another job's), and
// every unit file there is either always running or started by a trigger.
func TestUnitsExist(t *testing.T) {
	files, _ := filepath.Glob("systemd/*")
	have := map[string]bool{}
	for _, f := range files {
		have[filepath.Base(f)] = true
	}
	outside := []string{"vault-torrents.service", "vault-downloads.service"}
	for g, units := range unitGroups {
		for _, u := range units {
			base := u
			if i := strings.Index(u, "@"); i > 0 {
				base = u[:i+1] + "." + u[strings.LastIndex(u, ".")+1:]
			}
			if !have[base] && !slices.Contains(outside, u) {
				t.Errorf("%s: %s isn't in backend/systemd", g, u)
			}
		}
	}
	for f := range have {
		if strings.HasSuffix(f, ".timer") || strings.HasSuffix(f, ".path") {
			if !slices.Contains(Triggers, f) {
				t.Errorf("%s isn't among the triggers, so it would never be turned on", f)
			}
		}
	}
	if _, err := os.Stat("systemd/vault.service"); err != nil {
		t.Fatal(err)
	}
}

func TestNewerKernel(t *testing.T) {
	installed := []string{"6.18.50+rpt-rpi-v7", "6.18.60+rpt-rpi-v7", "6.18.65+rpt-rpi-v7", "6.18.70+rpt-rpi-v8"}
	for _, c := range []struct {
		running string
		want    bool
	}{
		{"6.18.60+rpt-rpi-v7", true},  // 6.18.65 installed, not running yet
		{"6.18.65+rpt-rpi-v7", false}, // the newest is running (a newer one of another kind doesn't count)
		{"6.19.1+rpt-rpi-v7", false},
		{"6.12.25-amd64", false}, // nothing installed of its kind
		{"weird", false},
	} {
		if got := newerKernel(c.running, installed); got != c.want {
			t.Errorf("%s: %v, want %v", c.running, got, c.want)
		}
	}
	if !newerKernel("6.12.25-amd64", []string{"6.12.25-amd64", "6.12.30-amd64"}) {
		t.Error("Debian's own kernels: 6.12.30 is newer")
	}
}

func TestNetDriveOptions(t *testing.T) {
	n := &NetRoot{root: "/mnt/nas", uid: 1000, gid: 1000}
	o := n.options(NetDrive{Host: "192.168.1.1", Share: "usb1"}, "/etc/vault/netdrives/x", "1.0")
	for _, want := range []string{"credentials=/etc/vault/netdrives/x", "vers=1.0", "uid=1000", "soft", "nofail"} {
		if !strings.Contains(o, want) {
			t.Errorf("%s lacks %s", o, want)
		}
	}
	if strings.Contains(o, "password") {
		t.Error("a password in the mount options")
	}
	if string(CredsText("", "p")) != "username=guest\npassword=p\n" {
		t.Error("no username: as a guest")
	}
}

func TestBackupSchedule(t *testing.T) {
	sc := BackupSchedule{Files: "daily", System: "weekly", Check: "monthly", FilesAt: 3, SystemAt: 4, Zone: "Asia/Kolkata"}
	loc := sc.zone()
	at := func(y int, m time.Month, d, h, min int) time.Time { return time.Date(y, m, d, h, min, 0, 0, loc) }
	last := at(2026, 11, 21, 3, 5).Unix()
	cases := []struct {
		every string
		hour  int
		now   time.Time
		want  time.Time
	}{
		{"daily", 3, at(2026, 11, 21, 10, 0), at(2026, 11, 22, 3, 0)},   // the next morning at 3
		{"daily", 22, at(2026, 11, 21, 10, 0), at(2026, 11, 21, 22, 0)}, // moved to 10 pm: tonight
		{"weekly", 4, at(2026, 11, 21, 10, 0), at(2026, 11, 28, 4, 0)},  // a week on, at 4
		{"monthly", 3, at(2026, 11, 21, 10, 0), at(2026, 12, 21, 3, 0)}, // 30 days on
	}
	for _, c := range cases {
		if got := sc.NextRun(last, c.every, c.hour, 0, c.now); !got.Equal(c.want) {
			t.Errorf("%s at %d: %v, want %v", c.every, c.hour, got, c.want)
		}
	}
	// Never run: at the next of its hour, or straight away if that hour passed today.
	if got := sc.NextRun(last, "daily", 21, 45, at(2026, 11, 21, 10, 0)); !got.Equal(at(2026, 11, 21, 21, 45)) {
		t.Errorf("to the minute: %v", got)
	}
	if got := sc.NextRun(0, "weekly", 4, 0, at(2026, 11, 21, 10, 0)); got.After(at(2026, 11, 21, 10, 0)) {
		t.Errorf("never run is due now: %v", got)
	}
	// The Pi was off at 3: the next hourly check after catches up.
	if at(2026, 11, 22, 7, 0).Before(sc.NextRun(last, "daily", 3, 0, at(2026, 11, 22, 7, 0))) {
		t.Error("a missed run isn't caught up")
	}
}

func TestNewerValt(t *testing.T) {
	for _, c := range []struct {
		tag, have string
		want      bool
	}{
		{"v1.2.0", "v1.1.9", true},
		{"v1.10.0", "v1.9.0", true},
		{"v2.0.0", "v1.99.99", true},
		{"v1.2.0", "v1.2.0", false},
		{"v1.1.0", "v1.2.0", false},
		{"v1.2.0", "v1.2.0-3-gabc123", false}, // built past the release: not older
		{"v1.3.0", "v1.2.0-3-gabc123", true},
		{"v1.0.0", "dev", true}, // a build from source: older than any release
		{"v1.0.0", "abc1234", true},
		{"nonsense", "v1.0.0", false},
		{"v1.2", "v1.0.0", false},
	} {
		if got := newerValt(c.tag, c.have); got != c.want {
			t.Errorf("newerValt(%q, %q) = %v, want %v", c.tag, c.have, got, c.want)
		}
	}
}

// The scheduled run comes at its time once its period has gone by, as the backups' do; a NAS that was off then
// catches up when it's back.
func TestUpdatesDue(t *testing.T) {
	state := t.TempDir()
	write := func(st UpdateSettings) {
		if err := WriteJSONFile(filepath.Join(state, UpdateSettingsFile), st, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	at := func(s string) time.Time {
		tm, err := time.ParseInLocation("2006-01-02 15:04", s, time.Local)
		if err != nil {
			t.Fatal(err)
		}
		return tm
	}
	ran := func(s string) { updateCare(state, func(c *careState) { c.Updates.AutoRan = at(s).Unix() }) }
	write(UpdateSettings{Auto: true, Every: "weekly", At: 4, Min: 30})
	ran("2026-12-09 04:30")
	for _, c := range []struct {
		now  string
		want bool
	}{
		{"2026-12-10 04:30", false},
		{"2026-12-16 04:25", false}, // a week on, before its time
		{"2026-12-16 04:30", true},
		{"2026-12-19 12:00", true}, // the NAS was off then: it catches up
	} {
		if got := updatesDue(state, at(c.now)); got != c.want {
			t.Errorf("%s: due %v, want %v", c.now, got, c.want)
		}
	}
	if got := NextUpdate(state, at("2026-12-10 10:00")); !got.Equal(at("2026-12-16 04:30")) {
		t.Errorf("next: %v", got)
	}
	write(UpdateSettings{Auto: true, Every: "daily", At: 2})
	ran("2026-12-16 02:00")
	if !updatesDue(state, at("2026-12-17 02:00")) || updatesDue(state, at("2026-12-17 01:59")) {
		t.Error("daily at 2:00 isn't due at 2:00 the next day")
	}
	// Settings out of range fall back to weekly at 5.
	write(UpdateSettings{Every: "hourly", At: 30, Min: -1})
	if st := LoadUpdateSettings(state); st.Every != "weekly" || st.At != 5 || st.Min != 0 || st.Auto {
		t.Errorf("settings: %+v", st)
	}
}

// fakeReleases serves a release laid out like GitHub's: /latest/download/<name> and /download/<tag>/<name>.
func fakeReleases(t *testing.T, tag string, files map[string]string, badSum string) {
	sums := ""
	for n, body := range files {
		h := sha256.Sum256([]byte(body))
		s := hex.EncodeToString(h[:])
		if n == badSum {
			s = strings.Repeat("0", 64)
		}
		sums += fmt.Sprintf("%s  ./%s\n", s, n)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := filepath.Base(r.URL.Path)
		if r.URL.Path != "/latest/download/"+name && r.URL.Path != "/download/"+tag+"/"+name {
			http.NotFound(w, r)
			return
		}
		if name == "SHA256SUMS" {
			fmt.Fprint(w, sums)
			return
		}
		body, ok := files[name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("VALT_RELEASES", srv.URL)
}

func TestUpdateApp(t *testing.T) {
	rel := `{"version":"v1.4.0","app":{"version":31,"name":"1.30"}}`
	fakeReleases(t, "v1.4.0", map[string]string{"release.json": rel, "valt-android-arm64.apk": "apk64", "valt-android-armv7.apk": "apk32"}, "")
	state := t.TempDir()
	r, err := latestValt()
	if err != nil || r.Version != "v1.4.0" || r.App.Version != 31 {
		t.Fatalf("latest: %+v %v", r, err)
	}
	if err := updateApp(state, r); err != nil {
		t.Fatal(err)
	}
	for n, want := range map[string]string{"vault.apk": "apk64", "vault-armv7.apk": "apk32", "version.json": `{"name":"1.30","version":31}`} {
		if b, _ := os.ReadFile(filepath.Join(state, "app", n)); string(b) != want {
			t.Errorf("%s: %q", n, b)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(state, "app", ".new-*")); len(left) > 0 {
		t.Errorf("left behind: %v", left)
	}
	// Already there: nothing fetched (an APK changed on the server would show).
	_ = os.WriteFile(filepath.Join(state, "app", "vault.apk"), []byte("mine"), 0o644)
	if err := updateApp(state, r); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(state, "app", "vault.apk")); string(b) != "mine" {
		t.Error("fetched an app that wasn't newer")
	}
}

// A file whose checksum doesn't match is never put in place.
func TestUpdateAppChecksSums(t *testing.T) {
	fakeReleases(t, "v1.4.0", map[string]string{"release.json": `{"version":"v1.4.0","app":{"version":31,"name":"1.30"}}`,
		"valt-android-arm64.apk": "tampered", "valt-android-armv7.apk": "apk32"}, "valt-android-arm64.apk")
	state := t.TempDir()
	r, err := latestValt()
	if err != nil {
		t.Fatal(err)
	}
	if err := updateApp(state, r); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(state, "app", "version.json")); err == nil {
		t.Error("version.json written for an app that failed its check")
	}
}

// While a film is being converted, V-alt isn't restarted to update.
func TestUpgradeWaitsForConversion(t *testing.T) {
	state := t.TempDir()
	_ = os.WriteFile(filepath.Join(state, "everywhere-now.json"), []byte(`{"path":"x"}`), 0o644)
	if err := upgradeValt(state, valtRelease{Version: "v9.0.0"}); err != errConverting {
		t.Fatalf("err = %v", err)
	}
}

// Finished downloads and alerts become notifications; only downloads go to the push outbox (alerts push themselves).
func TestNotifications(t *testing.T) {
	s, h, _ := setup(t)
	now := time.Unix(1_800_000_000, 0)
	// The Downloads add-on hands over what finished, over the private channel: on this machine, with the secret.
	tell := func(body, token string, mutate ...func(*http.Request)) int {
		r := httptest.NewRequest("POST", "/internal/notices", strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:5000"
		r.Header.Set("X-Vault-Addon", token)
		for _, m := range mutate {
			m(r)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	n := `{"items":[{"id":"2","time":1800000060,"kind":"download","level":"good","title":"Download finished","body":"Hollow is ready in TV Shows.","link":"#/library/tv"},` +
		`{"id":"1","time":1800000060,"kind":"download","level":"good","title":"Download finished","body":"Orbit Part Two (2024) is ready in Movies.","link":"#/library/movies"}],` +
		`"push":[{"title":"Download finished","body":"Hollow is ready in TV Shows.","tag":"download-ddd","link":"#/library/tv"},{"title":"Download finished","body":"Orbit Part Two (2024) is ready in Movies.","tag":"download-bbb","link":"#/library/movies"}]}`
	if tell(n, "wrong") != http.StatusForbidden || tell(n, MakeToken(s.cfg.state), func(r *http.Request) { r.RemoteAddr = "100.64.0.2:5000" }) != http.StatusForbidden ||
		tell(n, MakeToken(s.cfg.state), func(r *http.Request) { r.Header.Set("Tailscale-User-Login", owner) }) != http.StatusForbidden {
		t.Error("only an add-on on this machine, with the secret, may tell V-alt anything")
	}
	if code := tell(n, MakeToken(s.cfg.state)); code != http.StatusNoContent {
		t.Fatalf("notices from the add-on: %d", code)
	}
	b := get(h, "/api/notifications").Body.String()
	if strings.Count(b, `"kind":"download"`) != 2 || !strings.Contains(b, `Orbit Part Two (2024) is ready in Movies.`) || !strings.Contains(b, `Hollow is ready in TV Shows.`) {
		t.Errorf("download notice: %s", b)
	}
	out, err := os.ReadFile(filepath.Join(s.cfg.state, outboxFile))
	if err != nil || !strings.Contains(string(out), `"link":"#/library/`) {
		t.Errorf("outbox: %s %v", out, err)
	}

	health := func(alerts string) {
		_ = os.WriteFile(filepath.Join(s.cfg.state, "health.json"), []byte(`{"alerts":`+alerts+`}`), 0o644)
	}
	// A warning that passes just leaves the list; it isn't announced again if it's back soon after.
	health(`[{"key":"drive-warm","level":"warning","title":"Drive is running warm","detail":"It's at 53°C."}]`)
	s.checkNotices(now.Add(3 * time.Minute))
	health(`[]`)
	s.checkNotices(now.Add(4 * time.Minute))
	health(`[{"key":"drive-warm","level":"warning","title":"Drive is running warm","detail":"It's at 53°C."}]`)
	s.checkNotices(now.Add(5 * time.Minute))
	b = get(h, "/api/notifications").Body.String()
	if strings.Count(b, `"title":"Drive is running warm"`) != 1 || strings.Contains(b, "has cleared") || strings.Contains(b, `"kind":"resolved"`) {
		t.Errorf("a warning that comes and goes: %s", b)
	}
	// A serious one's going away is said, in plain words.
	health(`[{"key":"drive-missing","level":"critical","title":"Drive not connected","detail":"Plug it in."}]`)
	s.checkNotices(now.Add(6 * time.Minute))
	health(`[]`)
	s.checkNotices(now.Add(7 * time.Minute))
	b = get(h, "/api/notifications").Body.String()
	if !strings.Contains(b, `"title":"Drive connected again"`) || !strings.Contains(b, `"unread":5`) {
		t.Errorf("alert trail: %s", b)
	}
	if i, j := strings.Index(b, "Drive connected again"), strings.Index(b, "Download finished"); i < 0 || j < i {
		t.Error("newest should come first")
	}
	if post(h, "/api/notifications/read", `{}`).Code != 200 || !strings.Contains(get(h, "/api/notifications").Body.String(), `"unread":0`) {
		t.Error("marking read")
	}
	if strings.Count(string(out), "title") != 2 { // the two downloads; alerts are the health check's to push
		t.Errorf("alerts shouldn't be pushed twice: %s", out)
	}
	sendOutbox(s.cfg.state, "mailto:test@example.com")
	if _, err := os.Stat(filepath.Join(s.cfg.state, outboxFile)); !errors.Is(err, fs.ErrNotExist) {
		t.Error("the outbox should be emptied once sent")
	}
	if post(h, "/api/notifications/clear", `{}`).Code != 200 || !strings.Contains(get(h, "/api/notifications").Body.String(), `"items":[]`) {
		t.Error("clearing")
	}
}

// A warning dismissed on the NAS page stays dismissed as it reads, and the page is told whether downloads work.
func TestAlertSeenAndDownloads(t *testing.T) {
	_, h, _ := setup(t)
	w := get(h, "/api/health")
	var d struct {
		Downloads string
		Seen      map[string]string
	}
	_ = json.Unmarshal(w.Body.Bytes(), &d)
	if d.Downloads != "off" || len(d.Seen) != 0 {
		t.Fatalf("before: %s", w.Body)
	}
	if w := post(h, "/api/health/seen", `{"key":"drive-io","detail":"3 errors since the Pi started."}`); w.Code != 200 {
		t.Fatalf("dismiss: %d %s", w.Code, w.Body)
	}
	_ = json.Unmarshal(get(h, "/api/health").Body.Bytes(), &d)
	if d.Seen["drive-io"] != "3 errors since the Pi started." {
		t.Errorf("seen: %v", d.Seen)
	}
	if w := post(h, "/api/health/seen", `{"key":""}`); w.Code == 200 {
		t.Error("an empty key is taken")
	}
}

// Network drives: Vault only passes requests on, checked, and shows what the root side wrote back.
func TestNetDriveRequests(t *testing.T) {
	s, h, root := setup(t)
	req := filepath.Join(s.cfg.state, NetRequestFile)
	for _, bad := range []string{
		`{"action":"look","host":"192.168.1.1;rm -rf /"}`,
		`{"action":"look","host":"192.168.1.1","user":"a,b"}`,
		`{"action":"add","host":"192.168.1.1","share":"usb1","name":"../x"}`,
		`{"action":"add","host":"192.168.1.1","share":"usb1","name":".nas_movies"}`,
		`{"action":"add","host":"192.168.1.1","share":"a/b","name":"Router"}`,
		`{"action":"remove","drive":"nope"}`,
		`{"action":"format"}`,
	} {
		if w := post(h, "/api/netdrives", bad); w.Code == 200 {
			t.Errorf("taken: %s", bad)
		}
	}
	if _, err := os.Stat(req); err == nil {
		t.Fatal("a refused request reached the root side")
	}
	_ = os.MkdirAll(filepath.Join(root, "Photos"), 0o755)
	_ = os.WriteFile(filepath.Join(root, "Photos/a.jpg"), []byte("x"), 0o644)
	if w := post(h, "/api/netdrives", `{"action":"add","host":"192.168.1.1","share":"usb1","name":"Photos"}`); w.Code == 200 {
		t.Error("a drive was to be put over a folder with files in it")
	}
	w := post(h, "/api/netdrives", `{"action":"look","host":"\\\\192.168.1.1","user":"vault","password":"s3cret"}`)
	var got struct{ Request string }
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if w.Code != 200 || got.Request == "" {
		t.Fatalf("look: %d %s", w.Code, w.Body)
	}
	st, err := os.Stat(req)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("the request, password and all, must be private: %v %v", err, st)
	}
	if b, _ := os.ReadFile(req); !strings.Contains(string(b), `"host":"192.168.1.1"`) {
		t.Errorf("the address as typed in Windows style: %s", b)
	}
	if w := post(h, "/api/netdrives", `{"action":"look","host":"192.168.1.1"}`); w.Code != http.StatusConflict {
		t.Errorf("a second request while one waits: %d", w.Code)
	}
	if b := get(h, "/api/netdrives?request="+got.Request).Body.String(); !strings.Contains(b, `"pending":true`) {
		t.Errorf("waiting: %s", b)
	}
	// The root side answers.
	_ = os.Remove(req)
	_ = os.WriteFile(filepath.Join(s.cfg.state, NetResultFile), []byte(`{"id":"`+got.Request+`","ok":true,"shares":["usb1"]}`), 0o644)
	now := time.Now().Unix()
	_ = os.WriteFile(filepath.Join(s.cfg.state, NetDrivesFile), []byte(fmt.Sprintf(`[{"id":"d1","name":"Router","host":"192.168.1.1","share":"usb1","state":"connected","size":100,"free":40,"checked":%d},{"id":"d2","name":"Old","host":"10.0.0.2","share":"x","state":"offline","checked":%d}]`, now, now)), 0o644)
	b := get(h, "/api/netdrives?request="+got.Request).Body.String()
	if !strings.Contains(b, `"shares":["usb1"]`) || !strings.Contains(b, `"name":"Router"`) || strings.Contains(b, "s3cret") {
		t.Errorf("answer: %s", b)
	}
	if w := post(h, "/api/netdrives", `{"action":"add","host":"192.168.1.1","share":"usb1","name":"Again"}`); w.Code == 200 {
		t.Error("the same drive was connected twice")
	}
	// Network drives are passed by: the Gallery and Search would wait on the router for every file.
	_ = os.MkdirAll(filepath.Join(root, "Router"), 0o755)
	_ = os.WriteFile(filepath.Join(root, "Router/film.mp4"), []byte("x"), 0o644)
	_ = os.MkdirAll(filepath.Join(root, "Old"), 0o755)
	_ = os.WriteFile(filepath.Join(root, "Old/gone.mp4"), []byte("x"), 0o644)
	s.changed()
	var names []string
	for _, it := range s.library() {
		names = append(names, it.Path)
	}
	if slices.Contains(names, "Router/film.mp4") || slices.Contains(names, "Old/gone.mp4") || !slices.Contains(names, "Photos/a.jpg") {
		t.Errorf("library: %v", names)
	}
}

func TestBackupDriveRequests(t *testing.T) {
	s, h, root := setup(t)
	_ = os.MkdirAll(filepath.Join(root, "Backup"), 0o755)
	_ = os.WriteFile(filepath.Join(root, "Backup/x"), []byte("x"), 0o644)
	// A backup drive isn't a folder in Files, so a folder of the same name doesn't matter.
	if w := post(h, "/api/netdrives", `{"action":"add","host":"192.168.1.1","share":"usb1","name":"Backup","backup":true}`); w.Code != 200 {
		t.Fatalf("add as backup: %d %s", w.Code, w.Body)
	}
	if b, _ := os.ReadFile(filepath.Join(s.cfg.state, NetRequestFile)); !strings.Contains(string(b), `"backup":true`) {
		t.Errorf("request: %s", b)
	}
	_ = os.Remove(filepath.Join(s.cfg.state, NetRequestFile))
	_ = os.WriteFile(filepath.Join(s.cfg.state, NetDrivesFile), []byte(`[{"id":"b1","name":"Backup","host":"192.168.1.1","share":"usb1","backup":true,"state":"connected"}]`), 0o644)
	if w := post(h, "/api/netdrives", `{"action":"add","host":"10.0.0.5","share":"disk","name":"Second","backup":true}`); w.Code == 200 {
		t.Error("two backup drives")
	}
	_ = os.WriteFile(filepath.Join(s.cfg.state, NetDrivesFile), []byte(`[{"id":"b1","name":"Backup","host":"192.168.1.1","share":"usb1","backup":true,"state":"connected"},{"id":"s1","name":"Extra","host":"10.0.0.5","share":"d","state":"connected"}]`), 0o644)
	if w := post(h, "/api/netdrives", `{"action":"use","drive":"s1","backup":true}`); w.Code == 200 {
		t.Error("a second backup drive, by switching")
	}
	if w := post(h, "/api/netdrives", `{"action":"use","drive":"b1","backup":true}`); w.Code == 200 {
		t.Error("switched to what it is already")
	}
	if w := post(h, "/api/netdrives", `{"action":"use","drive":"b1","backup":false}`); w.Code == 200 {
		t.Error("into Files over a folder of the same name with files in it")
	}
	if w := post(h, "/api/netdrives", `{"action":"erase","drive":"nope"}`); w.Code == 200 {
		t.Error("erasing a drive that isn't there")
	}
	if w := post(h, "/api/netdrives", `{"action":"erase","drive":"b1"}`); w.Code != 200 {
		t.Errorf("erase: %d %s", w.Code, w.Body)
	}
	_ = os.Remove(filepath.Join(s.cfg.state, NetRequestFile))
	if w := post(h, "/api/netdrives", `{"action":"backup-now","drive":"b1"}`); w.Code != 200 {
		t.Errorf("back up now: %d %s", w.Code, w.Body)
	}
	_ = os.WriteFile(filepath.Join(s.cfg.state, BackupFile), []byte(`{"state":"running","done":0.42,"drive":"Backup"}`), 0o644)
	if b := get(h, "/api/netdrives").Body.String(); !strings.Contains(b, `"done":0.42`) {
		t.Errorf("the backup as it goes: %s", b)
	}
	if s.netDriveFolder("Backup") {
		t.Error("a folder that shares the backup drive's name is passed by")
	}
}

func TestBackupCoverage(t *testing.T) {
	s, h, root := setup(t)
	put := func(p string, n int, age time.Duration) {
		full := filepath.Join(root, p)
		_ = os.MkdirAll(filepath.Dir(full), 0o755)
		_ = os.WriteFile(full, make([]byte, n), 0o644)
		_ = os.Chtimes(full, time.Now().Add(-age), time.Now().Add(-age))
	}
	put("Docs/old.txt", 100, 48*time.Hour)
	put("Docs/new.txt", 50, time.Minute)
	put(".nas_movies/Film/film.mp4", 1000, time.Minute)
	put(".nas_users/asha/a.txt", 10, 48*time.Hour)
	put(".nas_users/ben/b.txt", 10, time.Minute)
	put("loose.pdf", 5, 48*time.Hour)
	_ = os.WriteFile(filepath.Join(s.cfg.state, "users.json"), []byte(`{"members":[{"id":"asha","login":"a@x","name":"Asha"},{"id":"ben","login":"b@x","name":"Ben","noBackup":true}]}`), 0o600)
	_ = os.WriteFile(filepath.Join(s.cfg.state, BackupFile), []byte(fmt.Sprintf(`{"state":"ok","last":%d}`, time.Now().Add(-time.Hour).Unix())), 0o644)
	var got struct {
		Areas        []BackupArea
		Waiting      []BackupWaiting
		WaitingCount int
	}
	_ = json.Unmarshal(get(h, "/api/backup/status").Body.Bytes(), &got)
	by := map[string]BackupArea{}
	for _, a := range got.Areas {
		by[a.Name] = a
	}
	if a := by["Docs"]; !a.In || a.Size != 150 || a.Waiting != 1 {
		t.Errorf("Docs: %+v", a)
	}
	if a := by["Films"]; a.In || a.Why == "" {
		t.Errorf("films are left out, saying why: %+v", a)
	}
	if a := by["Asha"]; !a.In || a.Kind != "person" {
		t.Errorf("Asha: %+v", a)
	}
	if a := by["Ben"]; a.In || a.Why != "Switched off in People" {
		t.Errorf("Ben: %+v", a)
	}
	if a := by["Files at the top of the NAS"]; !a.In || a.Size < 5 {
		t.Errorf("loose files: %+v", a)
	}
	var waiting []string
	for _, w := range got.Waiting {
		waiting = append(waiting, w.Path)
	}
	if !slices.Contains(waiting, "Docs/new.txt") || slices.Contains(waiting, "Docs/old.txt") || slices.Contains(waiting, ".nas_users/ben/b.txt") || slices.Contains(waiting, ".nas_movies/Film/film.mp4") || got.WaitingCount != len(waiting) {
		t.Errorf("waiting for the next copy: only what's backed up and changed since: %v", waiting)
	}
}

// Getting things back from the backup: a file's versions, a restore beside what's there now, and deleted things.
func TestRestoreFromBackup(t *testing.T) {
	s, h, root := setup(t)
	drive := t.TempDir()
	oldMount, oldMounted := BackupMount, BackupMounted
	defer func() { BackupMount, BackupMounted = oldMount, oldMounted }()
	BackupMount, BackupMounted = drive, func() bool { return true }
	b := filepath.Join(drive, BackupDir)
	put := func(p, body string) {
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		_ = os.WriteFile(p, []byte(body), 0o644)
	}
	night := time.Now().Add(-48 * time.Hour).Format("2006-01-02 1504")
	put(filepath.Join(b, "Files/Docs/plan.txt"), "latest backed up")
	put(filepath.Join(b, asideDir, night, "Docs/plan.txt"), "two days ago")
	put(filepath.Join(b, asideDir, night, "Trip/day1.jpg"), "a photo")
	put(filepath.Join(b, asideDir, night, "Trip/day2.jpg"), "another")
	put(filepath.Join(root, "Docs/plan.txt"), "now, edited")
	_ = os.WriteFile(filepath.Join(s.cfg.state, BackupFile), []byte(fmt.Sprintf(`{"state":"ok","last":%d}`, time.Now().Add(-time.Hour).Unix())), 0o644)

	var v struct {
		Available, OnNAS bool
		Versions         []backupVersion
	}
	_ = json.Unmarshal(get(h, "/api/backup/versions?path=Docs/plan.txt").Body.Bytes(), &v)
	if !v.Available || !v.OnNAS || len(v.Versions) != 2 || v.Versions[0].ID != "" || v.Versions[1].ID != night {
		t.Fatalf("versions: %+v", v)
	}
	if b := get(h, "/api/backup/versions?path=.nas_movies/x.mkv").Body.String(); !strings.Contains(b, "aren't backed up") {
		t.Errorf("films say why they're not backed up: %s", b)
	}
	waitRestore := func(body string) (dest string) {
		w := post(h, "/api/backup/restore", body)
		var r struct{ ID, Dest string }
		_ = json.Unmarshal(w.Body.Bytes(), &r)
		if w.Code != 200 {
			t.Fatalf("restore %s: %d %s", body, w.Code, w.Body)
		}
		for i := 0; i < 100; i++ {
			var st struct{ State, Error string }
			_ = json.Unmarshal(get(h, "/api/backup/restore?id="+r.ID).Body.Bytes(), &st)
			if st.State == "done" {
				return r.Dest
			}
			if st.State == "failed" {
				t.Fatalf("restore failed: %s", st.Error)
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatal("restore never finished")
		return ""
	}
	// The older version comes back beside the file, which is left as it is.
	dest := waitRestore(`{"path":"Docs/plan.txt","version":"` + night + `"}`)
	if !strings.HasPrefix(dest, "Docs/plan (restored ") || !strings.HasSuffix(dest, ").txt") {
		t.Errorf("beside it, named for its date: %s", dest)
	}
	if b, _ := os.ReadFile(filepath.Join(root, dest)); string(b) != "two days ago" {
		t.Errorf("restored: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "Docs/plan.txt")); string(b) != "now, edited" {
		t.Error("a restore overwrote the file on the NAS")
	}
	// What was deleted is listed, a folder as one thing, and comes back where it was.
	var del struct {
		Items []struct{ Path, Version string }
	}
	_ = json.Unmarshal(get(h, "/api/backup/deleted").Body.Bytes(), &del)
	if len(del.Items) != 1 || del.Items[0].Path != "Trip" {
		t.Fatalf("deleted: %+v", del.Items)
	}
	if dest := waitRestore(`{"path":"Trip","version":"` + night + `"}`); dest != "Trip" {
		t.Errorf("a deleted folder comes back in its place: %s", dest)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "Trip/day2.jpg")); string(b) != "another" {
		t.Error("the folder's files")
	}
	entries, _ := os.ReadDir(root)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".vault-restoring-") {
			t.Error("left a half-made restore behind")
		}
	}
	// One cut short by a power cut is noted, and removed when V-alt starts again.
	_ = os.MkdirAll(filepath.Join(root, "Trip/.vault-restoring-abc/sub"), 0o755)
	_ = os.WriteFile(filepath.Join(s.cfg.state, restoringFile), []byte("Trip/.vault-restoring-abc"), 0o600)
	s.removeRestoreLeftovers()
	if _, err := os.Stat(filepath.Join(root, "Trip/.vault-restoring-abc")); err == nil {
		t.Error("a restore cut short is left behind")
	}
	if b := get(h, "/api/backup/versions?path=Docs/never-backed-up.txt").Body.String(); !strings.Contains(b, `"versions":[]`) {
		t.Errorf("no copy yet is an empty list, not nothing: %s", b)
	}
	if w := post(h, "/api/backup/restore", `{"path":"Nope/x.txt"}`); w.Code != 404 {
		t.Errorf("not on the backup: %d", w.Code)
	}
	if w := post(h, "/api/backup/restore", `{"path":"Docs/plan.txt","version":"../../etc"}`); w.Code == 200 {
		t.Error("a version that climbs out")
	}
}

func TestCareRequests(t *testing.T) {
	s, h, _ := setup(t)
	for _, bad := range []string{`{"action":"care","job":"rm -rf"}`, `{"action":"care","job":"sd-backup"}`, `{"action":"care","job":"verify"}`} {
		if w := post(h, "/api/netdrives", bad); w.Code == 200 {
			t.Errorf("taken: %s", bad)
		}
	}
	if w := post(h, "/api/netdrives", `{"action":"care","job":"drive-short"}`); w.Code != 200 {
		t.Errorf("a quick drive test: %d %s", w.Code, w.Body)
	}
	if b, _ := os.ReadFile(filepath.Join(s.cfg.state, NetRequestFile)); !strings.Contains(string(b), `"job":"drive-short"`) {
		t.Errorf("request: %s", b)
	}
}

func TestAutoUpdatesSetting(t *testing.T) {
	s, h, _ := setup(t)
	if !AutoUpdates(s.cfg.state) || !strings.Contains(get(h, "/api/care").Body.String(), `"autoUpdates":true`) {
		t.Error("updates install by themselves unless switched off")
	}
	if w := post(h, "/api/care/settings", `{"autoUpdates":false}`); w.Code != 200 || AutoUpdates(s.cfg.state) {
		t.Errorf("switched off: %d", w.Code)
	}
	if w := post(h, "/api/care/settings", `{}`); w.Code == 200 {
		t.Error("an empty setting")
	}
	// When: daily at 3:15, and the switch stays as it was.
	if w := post(h, "/api/care/settings", `{"every":"daily","at":3,"min":15}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"every":"daily"`) {
		t.Errorf("schedule: %d %s", w.Code, w.Body)
	}
	if st := LoadUpdateSettings(s.cfg.state); st.Every != "daily" || st.At != 3 || st.Min != 15 || st.Auto {
		t.Errorf("saved: %+v", st)
	}
	if !strings.Contains(get(h, "/api/care").Body.String(), `"updateSchedule":{"at":3,"every":"daily","min":15,"next":`) {
		t.Error("the NAS page doesn't get the schedule")
	}
	for _, bad := range []string{`{"every":"hourly"}`, `{"at":24}`, `{"min":60}`, `{"at":-1}`} {
		if w := post(h, "/api/care/settings", bad); w.Code != 400 {
			t.Errorf("%s: %d", bad, w.Code)
		}
	}
	if w := post(h, "/api/netdrives", `{"action":"care","job":"updates-check"}`); w.Code != 200 {
		t.Errorf("check for updates: %d %s", w.Code, w.Body)
	}
}

func TestBackupScheduleSetting(t *testing.T) {
	s, h, _ := setup(t)
	if w := post(h, "/api/backup/schedule", `{"files":"weekly","filesAt":22,"system":"monthly","zone":"Asia/Kolkata"}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"next"`) {
		t.Fatalf("set: %d %s", w.Code, w.Body)
	}
	sc := LoadSchedule(s.cfg.state)
	if sc.Files != "weekly" || sc.FilesAt != 22 || sc.System != "monthly" || sc.Check != "monthly" || sc.SystemAt != 4 {
		t.Errorf("kept: %+v", sc)
	}
	// An iPhone's old name for the zone, and the check at its own hour.
	if w := post(h, "/api/backup/schedule", `{"check":"weekly","checkAt":5,"zone":"Asia/Calcutta"}`); w.Code != 200 {
		t.Fatalf("from an iPhone: %d %s", w.Code, w.Body)
	}
	if sc := LoadSchedule(s.cfg.state); sc.Check != "weekly" || *sc.CheckAt != 5 || sc.Zone != "Asia/Calcutta" {
		t.Errorf("kept: %+v", sc)
	}
	if w := post(h, "/api/backup/schedule", `{"files":"daily","zone":"Mars/Base"}`); w.Code != 200 || LoadSchedule(s.cfg.state).Zone != "Asia/Calcutta" {
		t.Errorf("an unknown zone mustn't block the change: %d", w.Code)
	}
	if w := post(h, "/api/backup/schedule", `{"filesMin":45}`); w.Code != 200 || LoadSchedule(s.cfg.state).FilesMin != 45 {
		t.Errorf("minutes: %d", w.Code)
	}
	for _, bad := range []string{`{"files":"hourly"}`, `{"filesAt":24}`, `{"checkAt":-1}`, `{"filesMin":7}`, `{"systemMin":60}`} {
		if w := post(h, "/api/backup/schedule", bad); w.Code == 200 {
			t.Errorf("taken: %s", bad)
		}
	}
}

func TestTurnOffAndEject(t *testing.T) {
	s, h, _ := setup(t)
	for _, job := range []string{"eject", "poweroff"} {
		w := post(h, "/api/netdrives", `{"action":"care","job":"`+job+`"}`)
		if w.Code != 200 {
			t.Errorf("%s: %d %s", job, w.Code, w.Body)
		}
		_ = os.Remove(filepath.Join(s.cfg.state, NetRequestFile)) // as the root side does once it has read it
	}
	// An Ejected drive is expected to be missing: noted, not an alarm.
	st := &Status{Drive: DriveStatus{State: "missing"}, Care: json.RawMessage(`{"power":{"state":"ejected"}}`)}
	alerts := BuildAlerts(st, time.Now())
	if len(alerts) == 0 || alerts[0].Key != "drive-ejected" || alerts[0].Level != "info" {
		t.Errorf("ejected: %+v", alerts)
	}
	st.Care = nil
	if a := BuildAlerts(st, time.Now()); len(a) == 0 || a[0].Level != "critical" {
		t.Errorf("a drive that went missing without being ejected: %+v", a)
	}
}

// With the main drive ejected, a request (Mount again) is still read and answered, never left to be retried
// until systemd gives up on the service.
func TestRequestsWithDriveOut(t *testing.T) {
	state, root := t.TempDir(), t.TempDir() // root isn't a mount: the drive is out
	req := filepath.Join(state, NetRequestFile)
	_ = os.WriteFile(req, []byte(fmt.Sprintf(`{"id":"r1","action":"care","job":"mount","at":%d}`, time.Now().Unix())), 0o600)
	RunNetDrives([]string{"-state", state, "-root", root, "-units", t.TempDir()})
	if _, err := os.Stat(req); err == nil {
		t.Fatal("the request was left unread")
	}
	if b, err := os.ReadFile(filepath.Join(state, NetResultFile)); err != nil || !strings.Contains(string(b), `"id":"r1"`) {
		t.Errorf("no answer: %s %v", b, err)
	}
	// Anything else waits for the drive, and says so.
	_ = os.WriteFile(req, []byte(fmt.Sprintf(`{"id":"r2","action":"speed","drive":"x","at":%d}`, time.Now().Unix())), 0o600)
	RunNetDrives([]string{"-state", state, "-root", root, "-units", t.TempDir()})
	if b, _ := os.ReadFile(filepath.Join(state, NetResultFile)); !strings.Contains(string(b), "Plug the NAS") {
		t.Errorf("speed with the drive out: %s", b)
	}
}

func TestStaleDriveReadingIsCheckedAgain(t *testing.T) {
	s, h, _ := setup(t)
	_ = os.WriteFile(filepath.Join(s.cfg.state, "health.json"), []byte(`{"collectedAt":1,"drive":{"state":"missing"}}`), 0o644)
	_ = os.Remove(filepath.Join(s.cfg.state, "refresh"))
	LastCheckAsked.Store(0)
	get(h, "/api/health")
	if _, err := os.Stat(filepath.Join(s.cfg.state, "refresh")); err != nil {
		t.Error("the drive is here but the last check said missing: a new check wasn't asked for")
	}
	_ = os.Remove(filepath.Join(s.cfg.state, "refresh"))
	_ = os.WriteFile(filepath.Join(s.cfg.state, "health.json"), []byte(`{"collectedAt":1,"drive":{"state":"ok"}}`), 0o644)
	LastCheckAsked.Store(0)
	get(h, "/api/health")
	if _, err := os.Stat(filepath.Join(s.cfg.state, "refresh")); err == nil {
		t.Error("a check was asked for when the reading agrees")
	}
}

// Vault passes /api/home through to the home service, and says so plainly when it isn't running.
func TestHomeThroughVault(t *testing.T) {
	old := homeAddr
	homeAddr = "127.0.0.1:1" // before Vault sets up its routes, which read it
	defer func() { homeAddr = old }()
	_, h, _ := setup(t)
	w := get(h, "/api/home")
	if w.Code == 200 || !strings.Contains(w.Body.String(), "Home controls aren't running") {
		t.Errorf("home not running: %d %s", w.Code, w.Body)
	}
}

// The owner adds people; each is handed to their own Vault, sees only their part, and has a storage limit.
func TestPeople(t *testing.T) {
	s, h, root := setup(t)
	as := func(login string) func(*http.Request) {
		return func(r *http.Request) { r.Header.Set("Tailscale-User-Login", login) }
	}
	for _, bad := range []string{`{"login":"nope","name":"A"}`, `{"login":"` + owner + `","name":"Me"}`, `{"login":"a@b.c","name":"Bad\"Name"}`, `{"login":"a@b.c","name":""}`} {
		if post(h, "/api/people/add", bad).Code == 200 {
			t.Errorf("accepted %s", bad)
		}
	}
	if w := post(h, "/api/people/add", `{"login":"Friend@Gmail.com","name":"Asha K","quotaGB":1}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"id":"asha-k"`) {
		t.Fatalf("add: %d %s", w.Code, w.Body.String())
	}
	if post(h, "/api/people/add", `{"login":"friend@gmail.com","name":"Again"}`).Code != http.StatusConflict {
		t.Error("the same login twice")
	}
	for _, p := range []string{".nas_users/asha-k", "Shared"} {
		if st, err := os.Stat(filepath.Join(root, p)); err != nil || !st.IsDir() {
			t.Errorf("%s should exist", p)
		}
	}
	list := loadMembers(s.cfg.state)
	if len(list) != 1 || list[0].Login != "friend@gmail.com" || list[0].Port != firstPort || list[0].Quota != 1e9 {
		t.Fatalf("saved: %+v", list)
	}

	// Their requests go to their own Vault; strangers are still refused.
	theirs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("their vault: " + r.Header.Get("Tailscale-User-Login") + " at " + r.Host + r.URL.Path))
	}))
	t.Cleanup(theirs.Close)
	list[0].Port, _ = strconv.Atoi(theirs.URL[strings.LastIndex(theirs.URL, ":")+1:])
	_ = saveMembers(s.cfg.state, list)
	if b := get(h, "/api/list?path=", as("friend@gmail.com")).Body.String(); b != "their vault: friend@gmail.com at "+host+"/api/list" {
		t.Errorf("handed over: %q", b)
	}
	if get(h, "/api/list?path=", as("stranger@gmail.com")).Code != http.StatusForbidden {
		t.Error("a stranger got in")
	}

	// The owner sees how much each person uses.
	_ = os.WriteFile(filepath.Join(root, ".nas_users/asha-k/notes.txt"), make([]byte, 1000), 0o644)
	if b := get(h, "/api/people?fresh=1").Body.String(); !strings.Contains(b, `"used":1000`) || !strings.Contains(b, `"quota":1000000000`) {
		t.Errorf("people: %s", b)
	}
	if post(h, "/api/people/change", `{"id":"asha-k","quotaGB":2}`).Code != 200 || loadMembers(s.cfg.state)[0].Quota != 2e9 {
		t.Error("changing the limit")
	}
	if post(h, "/api/people/change", `{"id":"asha-k","backup":false}`).Code != 200 || !loadMembers(s.cfg.state)[0].NoBackup || !strings.Contains(get(h, "/api/people").Body.String(), `"backup":false`) {
		t.Error("leaving someone out of the backup")
	}
	if post(h, "/api/people/change", `{"id":"asha-k","remove":true}`).Code != 200 || len(loadMembers(s.cfg.state)) != 0 {
		t.Error("removing")
	}
	if r := loadUsers(s.cfg.state).Removed; len(r) != 1 {
		t.Error("removing someone keeps them in Removed")
	} else if _, err := os.Stat(filepath.Join(root, removedDir, r[0].Folder, "notes.txt")); err != nil {
		t.Error("removing someone must keep their files, for 30 days")
	}

	// A person's own Vault: no owner features, and the limit holds.
	home := t.TempDir()
	_ = os.MkdirAll(filepath.Join(home, "Shared"), 0o755)
	_ = os.WriteFile(filepath.Join(home, "big.bin"), make([]byte, 900), 0o644)
	_ = os.WriteFile(filepath.Join(home, "Shared/everyone.bin"), make([]byte, 5000), 0o644)
	// The owner's films and series, seen in their space to watch: not theirs, so not counted either.
	_ = os.MkdirAll(filepath.Join(home, ".nas_movies/Film 2020"), 0o755)
	_ = os.WriteFile(filepath.Join(home, ".nas_movies/Film 2020/Film.mkv"), make([]byte, 70000), 0o644)
	_ = os.MkdirAll(filepath.Join(home, ".nas_tvshows/Show"), 0o755)
	_ = os.WriteFile(filepath.Join(home, ".nas_tvshows/Show/E1.mkv"), make([]byte, 30000), 0o644)
	m, err := newServer(config{root: home, owner: "friend@gmail.com", host: host, state: t.TempDir(), member: true, name: "Asha K", quota: 1000})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.root.Close() })
	mh := m.routes()
	if b := get(mh, "/api/me", as("friend@gmail.com")).Body.String(); !strings.Contains(b, `"role":"member"`) || !strings.Contains(b, `"used":900`) {
		t.Errorf("me (Shared and the owner's library don't count towards the limit): %s", b)
	}
	if get(mh, "/api/list?path=", as(owner)).Code != http.StatusForbidden {
		t.Error("a person's V-alt answers only to them")
	}
	for _, p := range []string{"/api/torrents", "/api/health", "/api/people", "/api/notifications", "/api/sites"} {
		if get(mh, p, as("friend@gmail.com")).Code != http.StatusNotFound {
			t.Errorf("%s should not exist for a person", p)
		}
	}
	w := post(mh, "/api/upload/start", `{"path":"","name":"more.bin","size":500}`, as("friend@gmail.com"))
	if w.Code != http.StatusInsufficientStorage || !strings.Contains(w.Body.String(), "Your space is full") {
		t.Errorf("over the limit: %d %s", w.Code, w.Body.String())
	}
	if post(mh, "/api/upload/start", `{"path":"","name":"small.bin","size":50}`, as("friend@gmail.com")).Code != 200 {
		t.Error("under the limit should be fine")
	}
}

// Shared folders: the owner picks who's in each; a person's Vault is shown only theirs.
func TestShares(t *testing.T) {
	s, h, root := setup(t)
	post(h, "/api/people/add", `{"login":"a@x.com","name":"Asha"}`)
	post(h, "/api/people/add", `{"login":"b@x.com","name":"Ben"}`)
	for _, bad := range []string{`{"name":"../etc","people":[]}`, `{"name":"a:b","people":[]}`, `{"name":"x\"y","people":[]}`, `{"name":"Trip","people":[{"id":"nobody"}]}`} {
		if post(h, "/api/shares/save", bad).Code == 200 {
			t.Errorf("accepted %s", bad)
		}
	}
	if w := post(h, "/api/shares/save", `{"name":"Trip 2026","people":[{"id":"asha","editor":true}]}`); w.Code != 200 {
		t.Fatalf("save: %d %s", w.Code, w.Body.String())
	}
	post(h, "/api/shares/save", `{"name":"Family","people":[{"id":"asha","editor":true},{"id":"ben","editor":true}]}`)
	if st, err := os.Stat(filepath.Join(root, "Shared/Trip 2026")); err != nil || !st.IsDir() {
		t.Error("the shared folder should exist on the drive")
	}
	doc := loadUsers(s.cfg.state)
	if d := shareDropIn("/mnt/nas", member{ID: "asha"}, doc.Shares); !strings.Contains(d, `BindPaths=-"/mnt/nas/Shared/Trip 2026":"/mnt/nas/.nas_users/asha/Shared/Trip 2026"`) || !strings.Contains(d, `/Shared/Family":`) {
		t.Errorf("asha's settings: %s", d)
	}
	if d := shareDropIn("/mnt/nas", member{ID: "ben"}, doc.Shares); strings.Contains(d, "Trip") || !strings.Contains(d, "Family") {
		t.Errorf("ben sees only Family: %s", d)
	}
	// Someone new is added to a shared folder; someone removed leaves them all.
	post(h, "/api/people/add", `{"login":"c@x.com","name":"Chen"}`)
	post(h, "/api/shares/save", `{"name":"Family","people":[{"id":"asha","editor":true},{"id":"ben","editor":true},{"id":"chen","editor":true}]}`)
	if m := loadUsers(s.cfg.state).Shares[1].Members; strings.Join(m, ",") != "asha,ben,chen" {
		t.Errorf("Family: %v", m)
	}
	post(h, "/api/people/change", `{"id":"asha","remove":true}`)
	for _, sh := range loadUsers(s.cfg.state).Shares {
		for _, id := range sh.Members {
			if id == "asha" {
				t.Errorf("asha is still in %s", sh.Name)
			}
		}
	}
	if sh := loadUsers(s.cfg.state).Shares[0]; sh.Name != "Trip 2026" || len(sh.Members) != 0 {
		t.Errorf("Trip 2026 after asha left: %+v", sh)
	}
	_ = os.WriteFile(filepath.Join(root, "Shared/Trip 2026/photo.jpg"), []byte("x"), 0o644)
	post(h, "/api/shares/remove", `{"name":"Trip 2026"}`)
	if len(loadUsers(s.cfg.state).Shares) != 1 {
		t.Error("remove")
	}
	if _, err := os.Stat(filepath.Join(root, "Shared/Trip 2026/photo.jpg")); err != nil {
		t.Error("removing a shared folder keeps its files")
	}
	// One of the owner's own folders, view only, without a copy.
	_ = os.MkdirAll(filepath.Join(root, "Pictures"), 0o755)
	for _, bad := range []string{`{"name":"Mine","path":".nas_users/ben"}`, `{"name":"Up","path":"../x"}`, `{"name":"Gone","path":"Nowhere"}`, `{"name":"Dots","path":".vault"}`, `{"name":"Films","path":".nas_movies"}`} {
		if post(h, "/api/shares/save", bad).Code == 200 {
			t.Errorf("accepted %s", bad)
		}
	}
	if w := post(h, "/api/shares/save", `{"name":"Pictures","path":"Pictures","people":[{"id":"ben"},{"id":"chen"}]}`); w.Code != 200 {
		t.Fatalf("share Pictures: %d %s", w.Code, w.Body.String())
	}
	if d := shareDropIn("/mnt/nas", member{ID: "ben"}, loadUsers(s.cfg.state).Shares); !strings.Contains(d, `BindReadOnlyPaths=-"/mnt/nas/Pictures":"/mnt/nas/.nas_users/ben/Shared/Pictures"`) {
		t.Errorf("Pictures, view only: %s", d)
	}
	if _, err := os.Stat(filepath.Join(root, "Shared/Pictures")); err == nil {
		t.Error("sharing an existing folder mustn't make a new one")
	}
}

// Media access is one switch: the library appears hidden in their space, view only, and they get the same library,
// their own progress, and no casting to the owner's TV.
func TestMediaAccess(t *testing.T) {
	s, h, root := setup(t)
	_ = os.MkdirAll(filepath.Join(root, ".nas_movies"), 0o755)
	_ = os.WriteFile(filepath.Join(root, ".nas_movies/Orbit.2021.1080p.mkv"), []byte("x"), 0o644)
	post(h, "/api/people/add", `{"login":"a@x.com","name":"Asha","media":true}`)
	post(h, "/api/people/add", `{"login":"b@x.com","name":"Bina"}`)
	list := loadMembers(s.cfg.state)
	if !list[0].Media || list[1].Media {
		t.Fatalf("media access saved: %+v", list)
	}
	if d := shareDropIn("/mnt/nas", list[0], nil); !strings.Contains(d, `BindReadOnlyPaths="/mnt/nas/.nas_movies":"/mnt/nas/.nas_users/asha/.nas_movies"`) || !strings.Contains(d, `/.nas_tvshows":`) {
		t.Errorf("Asha's media: %s", d)
	}
	if d := shareDropIn("/mnt/nas", list[1], nil); strings.Contains(d, "nas_movies") {
		t.Errorf("Bina has none: %s", d)
	}
	if w := post(h, "/api/people/change", `{"id":"bina","media":true}`); w.Code != 200 || !loadMembers(s.cfg.state)[1].Media {
		t.Errorf("turning it on later: %d %s", w.Code, w.Body.String())
	}
	if b := get(h, "/api/people").Body.String(); !strings.Contains(b, `"media":true`) {
		t.Errorf("people list shows it: %s", b)
	}

	// Asha's own Vault, as the setup step leaves it.
	home, state := t.TempDir(), t.TempDir()
	_ = os.MkdirAll(filepath.Join(home, ".nas_movies"), 0o755)
	_ = os.WriteFile(filepath.Join(home, ".nas_movies/Orbit.2021.1080p.mkv"), []byte("x"), 0o644)
	_ = os.WriteFile(filepath.Join(state, "access.json"), []byte(`{"media":true}`), 0o600)
	m, err := newServer(config{root: home, owner: "a@x.com", host: host, state: state, member: true, name: "Asha"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.root.Close() })
	mh := m.routes()
	as := func(r *http.Request) { r.Header.Set("Tailscale-User-Login", "a@x.com") }
	if b := get(mh, "/api/library", as).Body.String(); !strings.Contains(b, `"path":".nas_movies/Orbit.2021.1080p.mkv","title":"Orbit","year":"2021","kind":"movie"`) {
		t.Errorf("Asha's library: %s", b)
	}
	if b := get(mh, "/api/me", as).Body.String(); !strings.Contains(b, `"media":true`) {
		t.Errorf("me: %s", b)
	}
	if b := get(mh, "/api/list?path=", as).Body.String(); strings.Contains(b, "nas_movies") {
		t.Errorf("the library stays out of Files: %s", b)
	}
	if w := post(mh, "/api/progress", `{"path":".nas_movies/Orbit.2021.1080p.mkv","position":600,"duration":9000}`, as); w.Code != 200 {
		t.Errorf("his own progress: %d %s", w.Code, w.Body.String())
	}
	if post(mh, "/api/cast", `{"path":".nas_movies/Orbit.2021.1080p.mkv"}`, as).Code != http.StatusNotFound {
		t.Error("the owner's TV is the owner's")
	}
}

// Someone with media access can find and download films and series; others get none of it.
func TestMemberTorrents(t *testing.T) {
	s, h, _ := setup(t)
	post(h, "/api/people/add", `{"login":"a@x.com","name":"Asha","media":true}`)
	post(h, "/api/people/add", `{"login":"b@x.com","name":"Bina"}`)
	theirs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("their vault")) }))
	t.Cleanup(theirs.Close)
	list := loadMembers(s.cfg.state)
	for i := range list {
		list[i].Port, _ = strconv.Atoi(theirs.URL[strings.LastIndex(theirs.URL, ":")+1:])
	}
	_ = saveMembers(s.cfg.state, list)
	as := func(login string) func(*http.Request) {
		return func(r *http.Request) { r.Header.Set("Tailscale-User-Login", login) }
	}
	// Search isn't set up in this test, so the owner's Vault answering shows as "not set up", not their Vault's reply.
	if b := get(h, "/api/sites", as("a@x.com")).Body.String(); strings.Contains(b, "their vault") {
		t.Error("Asha's search should be answered by the owner's V-alt")
	}
	if b := post(h, "/api/torrent-search/get", `{"link":"magnet:?xt=urn:btih:abc"}`, as("a@x.com")).Body.String(); strings.Contains(b, "their vault") {
		t.Errorf("Asha downloads through the owner's V-alt: %s", b)
	}
	if b := get(h, "/api/sites", as("b@x.com")).Body.String(); b != "their vault" {
		t.Errorf("Bina has no media access, so her own V-alt answers (and refuses): %q", b)
	}
	if b := post(h, "/api/torrents/add", `{"magnet":"magnet:?xt=urn:btih:abc"}`, as("a@x.com")).Body.String(); b != "their vault" {
		t.Errorf("adding magnet links stays the owner's: %q", b)
	}
}

// Anyone can share one of their folders, each person as a reader or an editor, and the Shared tab says who shared
// what with whom.
func TestPeopleShare(t *testing.T) {
	s, h, root := setup(t)
	post(h, "/api/people/add", `{"login":"a@x.com","name":"Asha"}`)
	post(h, "/api/people/add", `{"login":"b@x.com","name":"Bina"}`)
	_ = os.MkdirAll(filepath.Join(root, ".nas_users/asha/Trip"), 0o755)
	m := loadMembers(s.cfg.state)[0]
	as := func(r *http.Request) *http.Request { return withMember(r, m) }
	req := func(method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		w := httptest.NewRecorder()
		var err error
		if method == "GET" {
			err = s.handleShares(w, as(r))
		} else if path == "/api/shares/save" {
			err = s.handleShareSave(w, as(r))
		} else {
			err = s.handleShareRemove(w, as(r))
		}
		if err != nil {
			var he httpError
			if errors.As(err, &he) {
				w.Code = he.Code
			}
		}
		return w
	}
	if w := req("POST", "/api/shares/save", `{"name":"Trip","path":"Trip","people":[{"id":"owner","editor":false},{"id":"bina","editor":true}]}`); w.Code != 200 {
		t.Fatalf("Asha shares Trip: %d %s", w.Code, w.Body.String())
	}
	for _, bad := range []string{`{"name":"Up","path":"../bina"}`, `{"name":"Others","path":"Shared/x"}`, `{"name":"Self","path":"Trip","people":[{"id":"asha"}]}`} {
		if req("POST", "/api/shares/save", bad).Code == 200 {
			t.Errorf("accepted %s", bad)
		}
	}
	sh := loadUsers(s.cfg.state).Shares[0]
	if sh.Owner != "asha" || sh.Path != ".nas_users/asha/Trip" || !sh.Editor("bina") || sh.Editor("owner") {
		t.Fatalf("saved: %+v", sh)
	}
	if d := shareDropIn("/mnt/nas", member{ID: "bina"}, loadUsers(s.cfg.state).Shares); !strings.Contains(d, `BindPaths=-"/mnt/nas/.nas_users/asha/Trip":"/mnt/nas/.nas_users/bina/Shared/Trip"`) {
		t.Errorf("Bina edits it: %s", d)
	}
	if b := get(h, "/api/shares").Body.String(); !strings.Contains(b, `"withMe":[{"by":"Asha","mine":false,"name":"Trip","newFolder":false,"path":".nas_users/asha/Trip"`) || !strings.Contains(b, `"role":"reader"`) {
		t.Errorf("the owner's Shared tab: %s", b)
	}
	if b := req("GET", "/api/shares", "").Body.String(); !strings.Contains(b, `"byMe":[{"by":"Asha","mine":true,"name":"Trip","newFolder":false,"path":"Trip"`) || !strings.Contains(b, `{"id":"bina","name":"Bina","role":"editor"}`) {
		t.Errorf("Asha's Shared tab: %s", b)
	}
	if ms := memberShares("bina", loadUsers(s.cfg.state)); len(ms) != 1 || ms[0].ReadOnly || !ms[0].People[0].Shared || ms[0].People[0].Name != "Asha" {
		t.Errorf("Bina's summary: %+v", ms)
	}
	// Only whoever shared it changes it; the owner can stop any share.
	post(h, "/api/shares/save", `{"name":"Family","people":[{"id":"bina"}]}`)
	if req("POST", "/api/shares/save", `{"name":"Family","path":"Trip"}`).Code != http.StatusConflict {
		t.Error("Asha took over the owner's share")
	}
	if req("POST", "/api/shares/remove", `{"name":"Family"}`).Code != http.StatusForbidden {
		t.Error("Asha stopped the owner's share")
	}
	if b := get(h, "/api/list?path=").Body.String(); strings.Contains(b, `"name":"Shared"`) || strings.Contains(b, `"name":"Users"`) {
		t.Errorf("Shared has its own tab and people's spaces are under People, not folders at the top: %s", b)
	}
	// What a person keeps is theirs: the owner sees how much, never what.
	for _, u := range []string{"/api/list?path=.nas_users/asha", "/api/file?path=.nas_users/asha/Trip/a.txt", "/api/thumb?path=.nas_users/asha/Trip/a.jpg",
		"/api/zip?paths=.nas_users/asha"} {
		if w := get(h, u); w.Code == 200 || strings.Contains(w.Body.String(), "Trip") {
			t.Errorf("the owner reached a person's files: %s → %d %s", u, w.Code, w.Body.String())
		}
	}
	for _, body := range []string{`{"paths":[".nas_users/asha"]}`, `{"paths":[".nas_users/asha/Trip"]}`} {
		if w := post(h, "/api/zip", body); w.Code == 200 {
			t.Errorf("the owner zipped a person's files: %s → %d", body, w.Code)
		}
	}
	// Someone removed: what they shared stops being shared.
	post(h, "/api/people/change", `{"id":"asha","remove":true}`)
	if d := loadUsers(s.cfg.state); len(d.Shares) != 1 || d.Shares[0].Name != "Family" {
		t.Errorf("Asha's shares should go with him: %+v", d.Shares)
	}
}

// Shares and links follow what they share when it's renamed or moved, and end, after asking, when it's trashed.
func TestSharesFollowFiles(t *testing.T) {
	s, h, root := setup(t)
	post(h, "/api/people/add", `{"login":"a@x.com","name":"Asha"}`)
	_ = os.MkdirAll(filepath.Join(root, "Trip/Day 1"), 0o755)
	_ = os.MkdirAll(filepath.Join(root, "Archive"), 0o755)
	_ = os.WriteFile(filepath.Join(root, "Trip/Day 1/beach.jpg"), []byte("x"), 0o644)
	post(h, "/api/shares/save", `{"name":"Trip","path":"Trip","people":[{"id":"asha"}]}`)
	post(h, "/api/links", `{"path":"Trip/Day 1/beach.jpg","hours":24}`)
	if w := post(h, "/api/rename", `{"path":"Trip","name":"Kullu"}`); w.Code != 200 {
		t.Fatalf("rename: %d %s", w.Code, w.Body.String())
	}
	if sh := loadUsers(s.cfg.state).Shares[0]; sh.Path != "Kullu" {
		t.Errorf("the share follows a rename: %+v", sh)
	}
	if l := Load(s.cfg.state)[0]; l.Path != "Kullu/Day 1/beach.jpg" {
		t.Errorf("so does a link to something inside: %+v", l)
	}
	if w := post(h, "/api/move", `{"paths":["Kullu"],"dest":"Archive"}`); w.Code != 200 {
		t.Fatalf("move: %d %s", w.Code, w.Body.String())
	}
	if sh, l := loadUsers(s.cfg.state).Shares[0], Load(s.cfg.state)[0]; sh.Path != "Archive/Kullu" || l.Path != "Archive/Kullu/Day 1/beach.jpg" {
		t.Errorf("and a move: %+v %+v", sh, l)
	}
	w := post(h, "/api/trash", `{"path":"Archive/Kullu"}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "shared with Asha") || !strings.Contains(w.Body.String(), "1 link") {
		t.Fatalf("trashing something shared asks first: %d %s", w.Code, w.Body.String())
	}
	if _, err := os.Stat(filepath.Join(root, "Archive/Kullu")); err != nil {
		t.Error("nothing is trashed before the answer")
	}
	if w := post(h, "/api/trash", `{"path":"Archive/Kullu","confirm":true}`); w.Code != 200 {
		t.Fatalf("confirmed: %d %s", w.Code, w.Body.String())
	}
	if len(loadUsers(s.cfg.state).Shares) != 0 || len(Load(s.cfg.state)) != 0 {
		t.Error("trashed, its share and link end")
	}
	// A shared folder that has gone missing is skipped by the person's Vault rather than stopping it.
	if d := shareDropIn("/mnt/nas", member{ID: "asha"}, []share{{Name: "Gone", Path: "Gone", Members: []string{"asha"}}}); !strings.Contains(d, `BindReadOnlyPaths=-"/mnt/nas/Gone"`) {
		t.Errorf("drop-in: %s", d)
	}
	// Someone removed: their links stop with them.
	_ = os.MkdirAll(filepath.Join(root, ".nas_users/asha/Docs"), 0o755)
	m := loadMembers(s.cfg.state)[0]
	_ = s.handleLinkMake(httptest.NewRecorder(), withMember(httptest.NewRequest("POST", "/api/links", strings.NewReader(`{"path":"Docs","hours":24}`)), m))
	if len(Load(s.cfg.state)) != 1 {
		t.Fatal("Asha's link")
	}
	post(h, "/api/people/change", `{"id":"asha","remove":true}`)
	if len(Load(s.cfg.state)) != 0 {
		t.Error("removing Asha stops her links")
	}
}

// Someone's rename in their own space, or inside a folder shared with them, keeps shares and links in step too.
func TestMemberRenamesFollowed(t *testing.T) {
	s, h, root := setup(t)
	post(h, "/api/people/add", `{"login":"a@x.com","name":"Asha"}`)
	_ = os.MkdirAll(filepath.Join(root, "Shared/Family/Old"), 0o755)
	post(h, "/api/shares/save", `{"name":"Family","people":[{"id":"asha","editor":true}]}`)
	post(h, "/api/links", `{"path":"Shared/Family/Old","hours":24}`)
	m := loadMembers(s.cfg.state)[0]
	drive := s.driveOf(m)
	if drive("Shared/Family/Old") != "Shared/Family/Old" || drive("Docs/x") != ".nas_users/asha/Docs/x" {
		t.Errorf("drive: %q %q", drive("Shared/Family/Old"), drive("Docs/x"))
	}
	// Her Vault would do the rename; here it's done on the drive as her Vault would.
	r := httptest.NewRequest("POST", "/api/rename", strings.NewReader(`{"path":"Shared/Family/Old","name":"New"}`))
	s.followAnswer(httptest.NewRecorder(), r, drive, func(w http.ResponseWriter, r *http.Request) {
		_ = os.Rename(filepath.Join(root, "Shared/Family/Old"), filepath.Join(root, "Shared/Family/New"))
		movesAnswer(w, map[string]any{"path": "Shared/Family/New"}, []move{{"Shared/Family/Old", "Shared/Family/New"}})
	})
	if l := Load(s.cfg.state)[0]; l.Path != "Shared/Family/New" {
		t.Errorf("the owner's link follows Asha's rename: %+v", l)
	}
}

// Removing someone keeps their space for 30 days, to restore or delete, with a warning 3 days before it goes.
func TestRemovedPeople(t *testing.T) {
	s, h, root := setup(t)
	post(h, "/api/people/add", `{"login":"a@x.com","name":"Asha","media":true}`)
	_ = os.MkdirAll(filepath.Join(root, ".nas_users/asha/Docs"), 0o755)
	_ = os.WriteFile(filepath.Join(root, ".nas_users/asha/Docs/cv.pdf"), []byte("cv"), 0o644)
	post(h, "/api/people/change", `{"id":"asha","remove":true}`)
	doc := loadUsers(s.cfg.state)
	if len(doc.Members) != 0 || len(doc.Removed) != 1 || !doc.Removed[0].Media {
		t.Fatalf("removed: %+v", doc)
	}
	folder := doc.Removed[0].Folder
	if _, err := os.Stat(filepath.Join(root, removedDir, folder, "Docs/cv.pdf")); err != nil {
		t.Errorf("her files wait in %s: %v", folder, err)
	}
	if b := get(h, "/api/people").Body.String(); !strings.Contains(b, `"folder":"`+folder+`"`) {
		t.Errorf("People lists her as removed: %s", b)
	}
	// Restored, as she was.
	if w := post(h, "/api/people/restore", `{"folder":"`+folder+`"}`); w.Code != 200 {
		t.Fatalf("restore: %d %s", w.Code, w.Body.String())
	}
	if m := loadMembers(s.cfg.state); len(m) != 1 || m[0].ID != "asha" || !m[0].Media {
		t.Errorf("back: %+v", m)
	}
	if _, err := os.Stat(filepath.Join(root, ".nas_users/asha/Docs/cv.pdf")); err != nil {
		t.Error("with her files where they were")
	}
	// Removed again, then deleted at once.
	post(h, "/api/people/change", `{"id":"asha","remove":true}`)
	folder = loadUsers(s.cfg.state).Removed[0].Folder
	if w := post(h, "/api/people/forget", `{"folder":"`+folder+`"}`); w.Code != 200 {
		t.Fatalf("forget: %d", w.Code)
	}
	if _, err := os.Stat(filepath.Join(root, removedDir, folder)); err == nil || len(loadUsers(s.cfg.state).Removed) != 0 {
		t.Error("deleting now deletes them")
	}
	// Left to run out: a warning 3 days before, then gone.
	post(h, "/api/people/add", `{"login":"b@x.com","name":"Bina"}`)
	post(h, "/api/people/change", `{"id":"bina","remove":true}`)
	folder = loadUsers(s.cfg.state).Removed[0].Folder
	start := time.Unix(loadUsers(s.cfg.state).Removed[0].RemovedAt, 0)
	s.purgeRemoved(start.Add(20 * 24 * time.Hour))
	if strings.Contains(get(h, "/api/notifications").Body.String(), "Bina") {
		t.Error("no warning yet at 20 days")
	}
	s.purgeRemoved(start.Add(28 * 24 * time.Hour))
	s.purgeRemoved(start.Add(28*24*time.Hour + time.Hour))
	if b := get(h, "/api/notifications").Body.String(); strings.Count(b, "Bina's files go soon") != 1 {
		t.Errorf("one warning at 28 days: %s", b)
	}
	if _, err := os.Stat(filepath.Join(root, removedDir, folder)); err != nil {
		t.Error("not deleted before 30 days")
	}
	s.purgeRemoved(start.Add(31 * 24 * time.Hour))
	if _, err := os.Stat(filepath.Join(root, removedDir, folder)); err == nil || len(loadUsers(s.cfg.state).Removed) != 0 {
		t.Error("deleted after 30 days")
	}
}

// The older layout moves itself: Users becomes the hidden .nas_users, with shares and links following.
func TestMoveUsersFolder(t *testing.T) {
	s, h, root := setup(t)
	post(h, "/api/people/add", `{"login":"a@x.com","name":"Asha"}`)
	_ = os.RemoveAll(filepath.Join(root, usersDir))
	_ = os.MkdirAll(filepath.Join(root, "Users/asha/Trip"), 0o755)
	doc := loadUsers(s.cfg.state)
	doc.Shares = []share{{Name: "Trip", Owner: "asha", Path: "Users/asha/Trip", Members: []string{ownerID}}}
	_ = saveUsers(s.cfg.state, doc)
	seedLinks(s.cfg.state, []shareLink{{Token: strings.Repeat("a", 22), Path: "Users/asha/Trip", Name: "Trip", Dir: true, By: "asha", Expires: time.Now().Add(time.Hour).Unix()}})
	s.moveUsersFolder()
	if _, err := os.Stat(filepath.Join(root, ".nas_users/asha/Trip")); err != nil {
		t.Error("moved")
	}
	if sh, l := loadUsers(s.cfg.state).Shares[0], Load(s.cfg.state)[0]; sh.Path != ".nas_users/asha/Trip" || l.Path != ".nas_users/asha/Trip" {
		t.Errorf("followed: %+v %+v", sh, l)
	}
	if b := get(h, "/api/list?path=").Body.String(); strings.Contains(b, "nas_users") || strings.Contains(b, `"Users"`) {
		t.Errorf("hidden from Files: %s", b)
	}
	if w := get(h, "/api/list?path=.nas_users/asha"); w.Code == 200 {
		t.Errorf("nor can the owner open a person's space: %d", w.Code)
	}
}

// The house can be given to someone, as media can: they use the lights, the AC and the buttons through the
// owner's Vault, but can't set anything up. Without it, their requests go to their own Vault, which has no house.
func TestHomeSharing(t *testing.T) {
	house := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("house: " + r.Method + " " + r.URL.Path))
	}))
	t.Cleanup(house.Close)
	old := homeAddr
	homeAddr = strings.TrimPrefix(house.URL, "http://") // before Vault sets up its routes, which read it
	defer func() { homeAddr = old }()
	s, h, _ := setup(t)
	as := func(r *http.Request) { r.Header.Set("Tailscale-User-Login", "friend@gmail.com") }
	if post(h, "/api/people/add", `{"login":"friend@gmail.com","name":"Asha"}`).Code != 200 {
		t.Fatal("add")
	}
	theirs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("their vault: " + r.URL.Path))
	}))
	t.Cleanup(theirs.Close)
	list := loadMembers(s.cfg.state)
	list[0].Port, _ = strconv.Atoi(theirs.URL[strings.LastIndex(theirs.URL, ":")+1:])
	_ = saveMembers(s.cfg.state, list)

	if b := get(h, "/api/home", as).Body.String(); b != "their vault: /api/home" {
		t.Errorf("without the house, their V-alt answers: %q", b)
	}
	if post(h, "/api/people/change", `{"id":"asha","home":true}`).Code != 200 || !loadMembers(s.cfg.state)[0].Home || !strings.Contains(get(h, "/api/people").Body.String(), `"home":true`) {
		t.Fatal("giving the house")
	}
	if b := get(h, "/api/shares").Body.String(); !strings.Contains(b, `"home":[{"id":"asha","name":"Asha"}]`) {
		t.Errorf("Shared lists who has the house: %s", b)
	}
	for _, p := range []string{"/api/home/light", "/api/home/press", "/api/home/ac/set", "/api/home/saved"} {
		if b := post(h, p, `{}`, as).Body.String(); b != "house: POST "+p {
			t.Errorf("%s with the house: %q", p, b)
		}
	}
	if b := get(h, "/api/home", as).Body.String(); b != "house: GET /api/home" {
		t.Errorf("the house, read: %q", b)
	}
	// Setting up stays the owner's.
	for _, p := range []string{"/api/home/learn", "/api/home/buttons", "/api/home/remove", "/api/home/schedule", "/api/home/discover", "/api/home/ac", "/api/home/rename"} {
		if b := post(h, p, `{}`, as).Body.String(); strings.HasPrefix(b, "house:") {
			t.Errorf("%s reached the house for someone given it", p)
		}
	}
	// Their own Vault says they have it, so the Home tab shows.
	st := t.TempDir()
	_ = os.WriteFile(filepath.Join(st, "access.json"), []byte(`{"media":false,"home":true}`), 0o600)
	m, err := newServer(config{root: t.TempDir(), owner: "friend@gmail.com", host: host, state: st, member: true, name: "Asha"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.root.Close() })
	if b := get(m.routes(), "/api/me", as).Body.String(); !strings.Contains(b, `"home":true`) {
		t.Errorf("me: %s", b)
	}
}

// People's V-alts get ports from 8090 up, never one V-alt's own parts use (the house on 8095, the add-on on 8097).
func TestPeoplePortsSkipReserved(t *testing.T) {
	var list []member
	for range 8 {
		list = append(list, member{Port: freePort(list)})
	}
	for _, m := range list {
		if reservedPort(m.Port) {
			t.Errorf("a person was given %d, which V-alt uses itself", m.Port)
		}
	}
	if !reservedPort(8095) || !reservedPort(8097) || reservedPort(8090) {
		t.Error("the reserved ports come from the install profile")
	}
	// A gap left by someone removed is used again.
	list = slices.Delete(list, 1, 2)
	if p := freePort(list); p != 8091 {
		t.Errorf("the freed port: %d", p)
	}
}

// What plays everywhere, what only needs repackaging, and what never could without re-encoding the picture.
func TestEverywhereAndRepackageable(t *testing.T) {
	for _, c := range []struct {
		f                     Format
		everywhere, repackage bool
	}{
		{Format{Container: "mp4", Video: "h264", Audio: "aac"}, true, false},
		{Format{Container: "m4v", Video: "h264", Audio: "mp3"}, true, false},
		{Format{Container: "mp4", Video: "h264"}, true, false},
		{Format{Container: "mp4", Video: "hevc", Tag: "hvc1", Audio: "aac"}, true, false},
		{Format{Container: "mkv", Video: "h264", Audio: "aac"}, false, true},
		{Format{Container: "mov", Video: "h264", Audio: "aac"}, false, true}, // a quick repackage, not "done"
		{Format{Container: "mp4", Video: "h264", Audio: "ac3"}, false, true},
		{Format{Container: "mp4", Video: "hevc", Tag: "hev1", Audio: "aac"}, false, true},
		{Format{Container: "mkv", Video: "mpeg4", Audio: "mp3"}, false, false},
		{Format{Container: "mkv", Video: "av1", Audio: "opus"}, false, false},
	} {
		if got := Everywhere(c.f); got != c.everywhere {
			t.Errorf("Everywhere(%+v) = %v", c.f, got)
		}
		if got := Repackageable(c.f); got != c.repackage {
			t.Errorf("Repackageable(%+v) = %v", c.f, got)
		}
	}
}

// What a repackaged video comes out as always plays everywhere, so "Convert all" never asks for it again: picture
// copied (HEVC tagged hvc1), sound AAC unless it was AAC or MP3, as an MP4.
func TestRepackagedPlaysEverywhere(t *testing.T) {
	for _, video := range []string{"h264", "hevc"} {
		for _, container := range []string{"mkv", "mov", "avi", "mp4", "m4v", "ts"} {
			for _, audio := range []string{"", "aac", "mp3", "ac3", "eac3", "dts", "opus", "flac", "truehd"} {
				in := Format{Container: container, Video: video, Audio: audio}
				if !Repackageable(in) {
					continue
				}
				out := Format{Container: "mp4", Video: video, Audio: audio}
				if video == "hevc" {
					out.Tag = "hvc1"
				}
				if !EasySound(audio) {
					out.Audio = "aac"
				}
				if !Everywhere(out) || Repackageable(out) {
					t.Errorf("%+v repackaged as %+v isn't done", in, out)
				}
			}
		}
	}
}

func TestForCast(t *testing.T) {
	for _, c := range []struct {
		f           Format
		ok, fixable bool
	}{
		{Format{Container: "mp4", Video: "h264", Profile: "High", Audio: "aac"}, true, false},
		{Format{Container: "m4v", Video: "h264", Audio: "mp3"}, true, false},
		{Format{Container: "mkv", Video: "h264", Profile: "High", Audio: "aac"}, false, true},
		{Format{Container: "mov", Video: "h264", Audio: "aac"}, false, true},
		{Format{Container: "mp4", Video: "h264", Audio: "eac3"}, false, true},
		{Format{Container: "mkv", Video: "hevc", Profile: "Main 10", Audio: "aac"}, false, false},
		{Format{Container: "mp4", Video: "hevc", Tag: "hvc1", Audio: "aac"}, false, false},
		{Format{Container: "mp4", Video: "h264", Profile: "High 10", Audio: "aac"}, false, false},
		{Format{Container: "mp4", Video: "h264", Profile: "High", Audio: "aac", Height: 1080}, true, false},
		{Format{Container: "mp4", Video: "h264", Profile: "High", Audio: "aac", Height: 2160}, false, false},
		{Format{Container: "mkv", Video: "h264", Profile: "High", Audio: "ac3", Height: 2160}, false, false},
		{Format{Container: "mp4", Video: "h264", Profile: "High 4:2:2", Audio: "aac"}, false, false},
		{Format{Container: "mp4", Video: "h264", Profile: "High 4:4:4 Predictive", Audio: "aac"}, false, false},
	} {
		if ok, fixable, why := ForCast(c.f); ok != c.ok || fixable != c.fixable || (!ok && why == "") {
			t.Errorf("%+v: %v %v %q", c.f, ok, fixable, why)
		}
	}
}

// The recipe: the preferred language's sound first and default, only easy sound kept when there is some, text
// subtitles as MP4's own, picture subtitles left out.
func TestSoundAndSubtitles(t *testing.T) {
	streams := []Stream{
		{Index: 0, CodecType: "video", CodecName: "h264"},
		{Index: 1, CodecType: "audio", CodecName: "aac", Tags: map[string]string{"language": "ita"}},
		{Index: 2, CodecType: "audio", CodecName: "eac3", Tags: map[string]string{"language": "eng"}},
		{Index: 3, CodecType: "audio", CodecName: "aac", Tags: map[string]string{"language": "eng"}},
		{Index: 4, CodecType: "subtitle", CodecName: "subrip"},
		{Index: 5, CodecType: "subtitle", CodecName: "hdmv_pgs_subtitle"},
	}
	eng := func(st Stream) bool { return st.Tags["language"] == "eng" }
	args, sounds := SoundAndSubtitles(streams, eng, true)
	got := strings.Join(args, " ")
	want := "-map 0:3 -c:a:0 copy -disposition:a:0 default -map 0:1 -c:a:1 copy -disposition:a:1 0 -map 0:4 -c:s:0 mov_text"
	if got != want || sounds != 2 {
		t.Errorf("got %q (%d sounds)\nwant %q", got, sounds, want)
	}
	// Nothing easy: every track becomes AAC, the fast coder only when asked.
	hard := []Stream{{Index: 0, CodecType: "video"}, {Index: 1, CodecType: "audio", CodecName: "dts"}}
	if args, n := SoundAndSubtitles(hard, nil, false); n != 1 || slices.Contains(args, "fast") || !slices.Contains(args, "aac") {
		t.Errorf("hard sound: %v %d", args, n)
	}
}

func TestChangesAndSameFilm(t *testing.T) {
	var p Probe
	p.Streams = []Stream{{CodecType: "video"}, {CodecType: "audio", CodecName: "dts"}, {CodecType: "subtitle", CodecName: "dvd_subtitle"}}
	if c := Changes(p); len(c) != 2 || !strings.Contains(c[0], "AAC stereo") {
		t.Errorf("changes: %v", c)
	}
	p.Streams = append(p.Streams, Stream{CodecType: "audio", CodecName: "aac"})
	if c := Changes(p); len(c) != 2 || !strings.Contains(c[0], "Only its AAC or MP3") {
		t.Errorf("changes with easy sound: %v", c)
	}
	var before, after Probe
	before.Format.Duration, after.Format.Duration = "5400.0", "5401.5"
	before.Streams = []Stream{{CodecType: "video"}, {CodecType: "audio"}}
	after.Streams = []Stream{{CodecType: "video"}, {CodecType: "audio"}}
	if why := SameFilm(before, after, 1); why != "" {
		t.Errorf("same film: %s", why)
	}
	if why := SameFilm(before, after, 2); why == "" {
		t.Error("a missing sound track wasn't noticed")
	}
	after.Format.Duration = "5300"
	if why := SameFilm(before, after, -1); why == "" {
		t.Error("a short copy wasn't noticed")
	}
}

// Who may call what, read as a table: a change to the policy shows up here.
func TestRoutePolicy(t *testing.T) {
	media, home, plain := member{Media: true}, member{Home: true}, member{}
	for _, c := range []struct {
		m     member
		route string
		here  bool
	}{
		{media, "GET /api/torrent-search", true},
		{plain, "GET /api/torrent-search", false},
		{home, "POST /api/home/light", true},
		{media, "POST /api/home/light", false},
		{home, "POST /api/home/learn", false}, // setting the house up stays the owner's
		{plain, "GET /api/shares", true},
		{plain, "GET /app/vault.apk", true},
		{plain, "GET /api/list", false},         // their own files: their own V-alt
		{media, "POST /api/helpers/join", true}, // the film and series library comes with lending a phone to it
		{media, "PUT /api/helper/picture", true},
		{plain, "POST /api/helpers/join", false},
		{media, "POST /api/helpers/leave", false}, // taking a phone back is the owner's
	} {
		if memberAnswered(c.m, c.route) != c.here {
			t.Errorf("%+v %s: answered by the owner's V-alt = %v", c.m, c.route, !c.here)
		}
	}
	for p, want := range map[string]bool{"/api/torrents": true, "/api/health": true, "/api/cast/link": false, "/api/everywhere/status": false, "/api/list": false, "/api/helper/next": true, "/api/helpers": true} {
		if isOwnerOnly(p) != want {
			t.Errorf("owner only %s: want %v", p, want)
		}
	}
	if !isDownloadRoute("/api/torrent-search/get") || isDownloadRoute("/api/list") {
		t.Error("download routes")
	}
}

// The files as they are on NASes today read into their types: users.json (indented, as V-alt writes it),
// access.json (as `vault users` wrote it before, with its keys in another order) and the hand-written ones.
func TestFilesAsWritten(t *testing.T) {
	dir := t.TempDir()
	write := func(name, s string) { _ = os.WriteFile(filepath.Join(dir, name), []byte(s), 0o600) }
	write("users.json", `{
  "members": [{"id": "ana", "login": "ana@example.com", "name": "Ana", "port": 8090, "quota": 0, "added": 1, "media": true, "noBackup": true}],
  "shares": [{"name": "Trips", "members": ["ana"], "editors": ["ana"]}, {"name": "x", "owner": "ana", "members": ["owner"], "path": ".nas_users/ana/Films"}],
  "removed": [{"id": "bo", "login": "bo@example.com", "name": "Bo", "port": 8091, "quota": 0, "added": 1, "folder": "Removed/bo", "removedAt": 5}]
}`)
	write("access.json", `{"downloads":true,"home":false,"media":true}`)
	write("search.json", `{"url":"http://127.0.0.1:9117","key":"k"}`)
	write("torrents.json", `{"url":"http://127.0.0.1:9091/transmission/rpc","user":"u","pass":"p"}`)

	u, ok := UsersFile(dir).Load()
	if !ok || len(u.Members) != 1 || !u.Members[0].Media || !u.Members[0].NoBackup || u.Removed[0].ID != "bo" || u.Removed[0].Folder != "Removed/bo" {
		t.Fatalf("users: %+v", u)
	}
	if sh := u.Shares[0]; sh.Source() != "Shared/Trips" || sh.By() != Owner || !sh.Editor("ana") {
		t.Errorf("owner's share: %s %s", sh.Source(), sh.By())
	}
	if sh := u.Shares[1]; sh.Source() != ".nas_users/ana/Films" || sh.By() != "ana" || sh.Editor("owner") {
		t.Errorf("person's share: %s %s", sh.Source(), sh.By())
	}
	if a, _ := AccessFile(dir).Load(); a != (MemberAccess{Media: true, Downloads: true}) {
		t.Errorf("access: %+v", a)
	}
	if s, _ := SearchFile(dir).Load(); s.URL != "http://127.0.0.1:9117" || s.Key != "k" {
		t.Errorf("search: %+v", s)
	}
	if tr, _ := TorrentsFile(dir).Load(); tr.User != "u" || tr.Pass != "p" {
		t.Errorf("torrents: %+v", tr)
	}
}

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

func TestDateFromName(t *testing.T) {
	cases := map[string]string{
		"IMG_20170604_061945.jpg":            "2017-06-04 06:19:45",
		"20150524_085012.jpg":                "2015-05-24 08:50:12",
		"IMG-20190101-WA0003.jpg":            "2019-01-01 00:00:00",
		"4 Dec 2016_231328.jpg":              "2016-12-04 12:00:00",
		"Screenshot_2023-11-30-21-04-05.png": "2023-11-30 21:04:05",
		"holiday.jpg":                        "",
		"IMG_20171345_000000.jpg":            "",
	}
	for name, want := range cases {
		got := ""
		if v := DateFromName(name); v != 0 {
			got = time.Unix(v, 0).UTC().Format("2006-01-02 15:04:05")
		}
		if got != want {
			t.Errorf("%s: got %q want %q", name, got, want)
		}
	}
}

func TestExifDetails(t *testing.T) {
	b := exifJPEG("2017:06:04 06:19:45", "samsung", [3]uint32{32, 15, 0}, [3]uint32{77, 9, 36}, "N", "E")
	x := ParseExif(FindExifTIFF(b))
	want := time.Date(2017, 6, 4, 6, 19, 45, 0, time.UTC).Unix()
	if x.taken != want || x.make != "samsung" || !x.gps || x.lat < 32.24 || x.lat > 32.26 || x.lon < 77.15 || x.lon > 77.17 {
		t.Fatalf("%+v", x)
	}
	// Truncated or corrupted headers must never crash.
	for n := range len(b) {
		_ = ParseExif(FindExifTIFF(b[:n]))
	}
	for i := 4; i < len(b); i++ {
		c := append([]byte(nil), b...)
		c[i] ^= 0xFF
		_ = ParseExif(FindExifTIFF(c))
	}
}

func TestExifOrientationNeverPanics(t *testing.T) {
	good := append([]byte{0xFF, 0xD8, 0xFF, 0xE1, 0, 34}, []byte("Exif\x00\x00")...)
	good = append(good, []byte("II\x2a\x00\x08\x00\x00\x00\x01\x00\x12\x01\x03\x00\x01\x00\x00\x00\x06\x00\x00\x00\x00\x00\x00\x00")...)
	if got := ExifOrientation(good); got != 6 {
		t.Errorf("orientation %d", got)
	}
	for n := range len(good) {
		_ = ExifOrientation(good[:n])
	}
	for i := range good {
		b := bytes.Clone(good)
		b[i] = 0xFF
		_ = ExifOrientation(b)
	}
}

// A PDF's preview is its first page, where pdftoppm is installed (the Pi).
func TestPDFPreview(t *testing.T) {
	if _, err := exec.LookPath("pdftoppm"); err != nil {
		t.Skip("no pdftoppm here")
	}
	dir := t.TempDir()
	// The smallest PDF there is: one blank A4 page.
	pdf := "%PDF-1.4\n1 0 obj<</Type/Catalog/Pages 2 0 R>>endobj 2 0 obj<</Type/Pages/Kids[3 0 R]/Count 1>>endobj 3 0 obj<</Type/Page/Parent 2 0 R/MediaBox[0 0 595 842]>>endobj\ntrailer<</Root 1 0 R>>\n%%EOF\n"
	_ = os.WriteFile(filepath.Join(dir, "doc.pdf"), []byte(pdf), 0o644)
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	_ = root.MkdirAll(TmpDir, 0o755)
	th := NewThumbs(root)
	if !th.Can("doc.pdf") {
		t.Fatal("a PDF should be previewable")
	}
	st, _ := os.Stat(filepath.Join(dir, "doc.pdf"))
	p, err := th.Get(context.Background(), "doc.pdf", st, SizeSmall)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := root.ReadFile(p)
	if len(b) < 100 || b[0] != 0xff || b[1] != 0xd8 {
		t.Fatalf("not a JPEG: %d bytes", len(b))
	}
}

const (
	owner = "owner@example.com"
	host  = "nas.example.ts.net"
)

func setup(t *testing.T) (*server, http.Handler, string) {
	t.Helper()
	base := t.TempDir()
	root := filepath.Join(base, "storage")
	if err := os.MkdirAll(filepath.Join(root, "Pictures"), 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(p, data string) {
		if err := os.WriteFile(filepath.Join(root, p), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("Pictures/a.txt", "hello")
	write("page.html", "<script>alert(1)</script>")
	write("drawing.svg", "<svg onload=alert(1)/>")
	if err := os.WriteFile(filepath.Join(base, "secret.txt"), []byte("outside"), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := newServer(config{root: root, owner: owner, host: host, state: filepath.Join(base, "state"), opens: filepath.Join(base, "vault-links")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.root.Close() })
	return s, s.routes(), root
}

func get(h http.Handler, target string, mutate ...func(*http.Request)) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", target, nil)
	r.Host = host
	r.Header.Set("Tailscale-User-Login", owner)
	for _, m := range mutate {
		m(r)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func post(h http.Handler, target, body string, mutate ...func(*http.Request)) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", target, strings.NewReader(body))
	r.Host = host
	r.Header.Set("Tailscale-User-Login", owner)
	r.Header.Set("Origin", "https://"+host)
	r.Header.Set("X-Vault", "1")
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	for _, m := range mutate {
		m(r)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestIdentityIsRequired(t *testing.T) {
	_, h, _ := setup(t)
	cases := map[string]func(*http.Request){
		"no identity":    func(r *http.Request) { r.Header.Del("Tailscale-User-Login") },
		"someone else":   func(r *http.Request) { r.Header.Set("Tailscale-User-Login", "other@example.com") },
		"empty identity": func(r *http.Request) { r.Header.Set("Tailscale-User-Login", "") },
		"wrong host":     func(r *http.Request) { r.Host = "evil.example" },
		"direct address": func(r *http.Request) { r.Host = "127.0.0.1:8081" },
	}
	for name, m := range cases {
		for _, target := range []string{"/", "/api/list", "/api/file?path=page.html"} {
			if w := get(h, target, m); w.Code != http.StatusForbidden {
				t.Errorf("%s %s: got %d", name, target, w.Code)
			}
		}
	}
	if w := get(h, "/api/list"); w.Code != 200 {
		t.Errorf("owner refused: %d", w.Code)
	}
}

func TestChangesNeedVaultsOwnPage(t *testing.T) {
	s, h, root := setup(t)
	_ = s
	cases := map[string]func(*http.Request){
		"other origin":  func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") },
		"no origin":     func(r *http.Request) { r.Header.Del("Origin") },
		"no header":     func(r *http.Request) { r.Header.Del("X-Vault") },
		"cross site":    func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") },
		"no identity":   func(r *http.Request) { r.Header.Del("Tailscale-User-Login") },
		"http origin":   func(r *http.Request) { r.Header.Set("Origin", "http://"+host) },
		"other subhost": func(r *http.Request) { r.Header.Set("Origin", "https://x."+host) },
	}
	for name, m := range cases {
		if w := post(h, "/api/trash", `{"path":"page.html"}`, m); w.Code != http.StatusForbidden {
			t.Errorf("%s: got %d", name, w.Code)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "page.html")); err != nil {
		t.Fatal("a refused request changed a file")
	}
}

func TestPathsCannotEscape(t *testing.T) {
	_, h, root := setup(t)
	if err := os.Symlink(filepath.Join(filepath.Dir(root), "secret.txt"), filepath.Join(root, "link.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(root), filepath.Join(root, "linkdir")); err != nil {
		t.Fatal(err)
	}
	bad := []string{
		"../secret.txt", "Pictures/../../secret.txt", "..", "/../secret.txt", "./page.html", "Pictures//a.txt",
		".vault/tmp", ".vault", "lost+found", "Pictures/.hidden", "a\x00b", "link.txt", "linkdir/secret.txt",
		"%2e%2e/secret.txt",
	}
	for _, p := range bad {
		for _, ep := range []string{"/api/file", "/api/list", "/api/thumb"} {
			w := get(h, ep+"?path="+url.QueryEscape(p))
			if w.Code == 200 {
				t.Errorf("%s %q was allowed", ep, p)
			}
			if strings.Contains(w.Body.String(), "outside") {
				t.Errorf("%s %q leaked the file", ep, p)
			}
		}
	}
}

func TestSymlinksAreNotListed(t *testing.T) {
	s, h, root := setup(t)
	_ = os.Symlink(filepath.Join(filepath.Dir(root), "secret.txt"), filepath.Join(root, "link.txt"))
	s.changed()
	if strings.Contains(get(h, "/api/list").Body.String(), "link.txt") {
		t.Error("symlink listed")
	}
	if strings.Contains(get(h, "/api/search?q=link").Body.String(), "link.txt") {
		t.Error("symlink found by search")
	}
}

func TestStoredFilesCannotRunAsPages(t *testing.T) {
	_, h, _ := setup(t)
	for _, p := range []string{"page.html", "drawing.svg"} {
		w := get(h, "/api/file?path="+p)
		if w.Code != 200 {
			t.Fatalf("%s: %d", p, w.Code)
		}
		if !strings.HasPrefix(w.Header().Get("Content-Disposition"), "attachment") {
			t.Errorf("%s isn't a download", p)
		}
		if w.Header().Get("Content-Type") != "application/octet-stream" {
			t.Errorf("%s type %s", p, w.Header().Get("Content-Type"))
		}
		if !strings.Contains(w.Header().Get("Content-Security-Policy"), "sandbox") {
			t.Errorf("%s isn't sandboxed", p)
		}
		if w.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s can be sniffed", p)
		}
	}
}

// upload sends a file the way the apps do: started, sent in one chunk, finished. The answer is the first that
// isn't OK, or the finish's.
func upload(h http.Handler, dir, name, body string) *httptest.ResponseRecorder {
	req, _ := json.Marshal(map[string]any{"path": dir, "name": name, "size": len(body)})
	w := post(h, "/api/upload/start", string(req))
	var st struct{ ID string }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &st) != nil {
		return w
	}
	r := httptest.NewRequest("PUT", "/api/upload/chunk?id="+st.ID+"&offset=0", strings.NewReader(body))
	r.Host = host
	for k, v := range map[string]string{"Tailscale-User-Login": owner, "Origin": "https://" + host, "X-Vault": "1", "Sec-Fetch-Site": "same-origin"} {
		r.Header.Set(k, v)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 200 {
		return w
	}
	return post(h, "/api/upload/finish", `{"id":"`+st.ID+`"}`)
}

func TestUploadRulesAndNoOverwrite(t *testing.T) {
	_, h, root := setup(t)
	// Names are cleaned rather than refused: slashes become dashes, control characters and leading dots go, and
	// lost+found becomes Untitled. Nothing hidden, odd or outside the folder ever lands on the drive.
	for _, name := range []string{".hidden", "", "lost+found", "ok\nname", "../evil.txt", "a/b.txt", " spaced "} {
		upload(h, "", name, "x")
	}
	entries, _ := os.ReadDir(root)
	for _, e := range entries {
		if n := e.Name(); n != InternalDir && !VisibleName(n) || strings.ContainsAny(n, "\n/") || n != strings.TrimSpace(n) {
			t.Errorf("an upload landed as %q", n)
		}
	}
	if w := upload(h, "../..", "x.txt", "x"); w.Code == 200 {
		t.Error("escaping folder accepted")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(root), "evil.txt")); err == nil {
		t.Error("wrote outside the storage folder")
	}
	w := upload(h, "Pictures", "a.txt", "new content")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "a (1).txt") {
		t.Fatalf("got %d %s", w.Code, w.Body.String())
	}
	if b, _ := os.ReadFile(filepath.Join(root, "Pictures/a.txt")); string(b) != "hello" {
		t.Error("existing file was overwritten")
	}
	left, _ := os.ReadDir(filepath.Join(root, tmpDir))
	if len(left) != 0 {
		t.Errorf("%d temp files left", len(left))
	}
}

func TestTrashAndRestore(t *testing.T) {
	_, h, root := setup(t)
	w := post(h, "/api/trash", `{"path":"Pictures/a.txt"}`)
	if w.Code != 200 {
		t.Fatalf("trash: %d %s", w.Code, w.Body.String())
	}
	var res struct{ ID string }
	_ = json.Unmarshal(w.Body.Bytes(), &res)
	if _, err := os.Stat(filepath.Join(root, "Pictures/a.txt")); err == nil {
		t.Fatal("still in place")
	}
	if get(h, "/api/file?path=Pictures/a.txt").Code == 200 {
		t.Fatal("trashed file still served")
	}
	if !strings.Contains(get(h, "/api/trash").Body.String(), "a.txt") {
		t.Fatal("not listed in trash")
	}
	if w := post(h, "/api/restore", `{"id":"../../page.html"}`); w.Code == 200 {
		t.Error("bad trash ID accepted")
	}
	if w := post(h, "/api/restore", `{"id":"`+res.ID+`"}`); w.Code != 200 {
		t.Fatalf("restore: %d %s", w.Code, w.Body.String())
	}
	if b, _ := os.ReadFile(filepath.Join(root, "Pictures/a.txt")); string(b) != "hello" {
		t.Fatal("not restored")
	}
	if w := post(h, "/api/trash", `{"path":""}`); w.Code == 200 {
		t.Error("trashing the whole storage folder was allowed")
	}
}

func TestRenameCannotMoveOrOverwrite(t *testing.T) {
	_, h, root := setup(t)
	for _, name := range []string{"../../evil", "x/y", ".vault", ""} {
		body, _ := json.Marshal(map[string]string{"path": "page.html", "name": name})
		if w := post(h, "/api/rename", string(body)); w.Code == 200 {
			t.Errorf("rename to %q allowed", name)
		}
	}
	body, _ := json.Marshal(map[string]string{"path": "page.html", "name": "Pictures"})
	if w := post(h, "/api/rename", string(body)); w.Code != http.StatusConflict {
		t.Errorf("overwrite got %d", w.Code)
	}
	if _, err := os.Stat(filepath.Join(root, "page.html")); err != nil {
		t.Error("source lost")
	}
}

func TestWithoutDriveNothingIsStored(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "empty-mountpoint")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	s, err := newServer(config{root: root, owner: owner, host: host, state: filepath.Join(base, "state"), requireMount: true})
	if err != nil {
		t.Fatal(err)
	}
	h := s.routes()
	if w := upload(h, "", "x.txt", "x"); w.Code != http.StatusServiceUnavailable {
		t.Errorf("upload got %d", w.Code)
	}
	if w := get(h, "/api/list"); w.Code != http.StatusServiceUnavailable {
		t.Errorf("list got %d", w.Code)
	}
	if w := get(h, "/api/health"); w.Code != 200 {
		t.Errorf("health should still work, got %d", w.Code)
	}
	if left, _ := os.ReadDir(root); len(left) != 0 {
		t.Errorf("wrote to the bare folder: %v", left)
	}
}

func TestListAnswersUnchangedCheaply(t *testing.T) {
	_, h, _ := setup(t)
	first := get(h, "/api/list")
	tag := first.Header().Get("ETag")
	if tag == "" {
		t.Fatal("no tag")
	}
	w := get(h, "/api/list", func(r *http.Request) { r.Header.Set("If-None-Match", tag) })
	if w.Code != http.StatusNotModified || w.Body.Len() != 0 {
		t.Errorf("got %d with %d bytes", w.Code, w.Body.Len())
	}
}

func TestPushEndpointsAreRestricted(t *testing.T) {
	_, h, _ := setup(t)
	k := get(h, "/api/push/key")
	if k.Code != 200 || !strings.Contains(k.Body.String(), "key") {
		t.Fatalf("key: %d %s", k.Code, k.Body.String())
	}
	if strings.Contains(k.Body.String(), "private") {
		t.Fatal("private key exposed")
	}
	good := base64.RawURLEncoding.EncodeToString
	key, _ := ecdh.P256().GenerateKey(rand.Reader)
	for _, ep := range []string{"http://fcm.googleapis.com/x", "https://evil.example/x", "https://127.0.0.1/x", "file:///etc/passwd", "https://fcm.googleapis.com.evil.example/x"} {
		body, _ := json.Marshal(map[string]string{"endpoint": ep, "p256dh": good(key.PublicKey().Bytes()), "auth": good(make([]byte, 16))})
		if w := post(h, "/api/push/subscribe", string(body)); w.Code == 200 {
			t.Errorf("endpoint %s accepted", ep)
		}
	}
	body, _ := json.Marshal(map[string]string{"endpoint": "https://fcm.googleapis.com/fcm/send/abc", "p256dh": "bad", "auth": good(make([]byte, 16))})
	if w := post(h, "/api/push/subscribe", string(body)); w.Code == 200 {
		t.Error("bad key accepted")
	}
	body, _ = json.Marshal(map[string]string{"endpoint": "https://fcm.googleapis.com/fcm/send/abc", "p256dh": good(key.PublicKey().Bytes()), "auth": good(make([]byte, 16))})
	if w := post(h, "/api/push/subscribe", string(body)); w.Code != 200 {
		t.Errorf("good subscription refused: %d %s", w.Code, w.Body.String())
	}
}

// A browser decrypts per RFC 8291, so this does the same and must recover the message.
func TestPushEncryptionRoundTrip(t *testing.T) {
	ua, _ := ecdh.P256().GenerateKey(rand.Reader)
	auth := make([]byte, 16)
	_, _ = rand.Read(auth)
	msg := []byte(`{"title":"Drive missing"}`)
	body, err := encryptPush(msg, ua.PublicKey().Bytes(), auth)
	if err != nil {
		t.Fatal(err)
	}
	salt, idlen := body[:16], int(body[20])
	asPub := body[21 : 21+idlen]
	peer, err := ecdh.P256().NewPublicKey(asPub)
	if err != nil {
		t.Fatal(err)
	}
	shared, _ := ua.ECDH(peer)
	ikm, _ := hkdf.Key(sha256.New, shared, auth, "WebPush: info\x00"+string(ua.PublicKey().Bytes())+string(asPub), 32)
	cek, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	nonce, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	block, _ := aes.NewCipher(cek)
	gcm, _ := cipher.NewGCM(block)
	plain, err := gcm.Open(nil, nonce, body[21+idlen:], nil)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(plain, append(bytes.Clone(msg), 2)) {
		t.Fatalf("got %q", plain)
	}
}

func TestBatchTrashAndRestore(t *testing.T) {
	_, h, root := setup(t)
	w := post(h, "/api/trash/batch", `{"paths":["page.html","drawing.svg","../secret.txt",""]}`)
	if w.Code != 200 {
		t.Fatalf("batch: %d %s", w.Code, w.Body.String())
	}
	var res struct {
		IDs    []string `json:"ids"`
		Failed int      `json:"failed"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &res)
	if len(res.IDs) != 2 || res.Failed != 2 {
		t.Fatalf("got %+v", res)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(root), "secret.txt")); err != nil {
		t.Fatal("a file outside storage was touched")
	}
	body, _ := json.Marshal(map[string]any{"ids": res.IDs})
	if w := post(h, "/api/restore/batch", string(body)); w.Code != 200 {
		t.Fatalf("restore: %d %s", w.Code, w.Body.String())
	}
	for _, f := range []string{"page.html", "drawing.svg"} {
		if _, err := os.Stat(filepath.Join(root, f)); err != nil {
			t.Errorf("%s not restored", f)
		}
	}
}

func TestMoveRules(t *testing.T) {
	_, h, root := setup(t)
	_ = os.MkdirAll(filepath.Join(root, "Pictures/Sub"), 0o755)
	_ = os.WriteFile(filepath.Join(root, "Pictures/Sub/a.txt"), []byte("deep"), 0o644)
	// Into itself, and out of storage, must never work.
	for _, b := range []string{`{"paths":["Pictures"],"dest":"Pictures/Sub"}`, `{"paths":["Pictures"],"dest":"Pictures"}`, `{"paths":["page.html"],"dest":"../.."}`, `{"paths":["page.html"],"dest":".vault"}`, `{"paths":["page.html"],"dest":"Pictures/a.txt"}`} {
		w := post(h, "/api/move", b)
		var res struct {
			Moved int `json:"moved"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &res)
		if w.Code == 200 && res.Moved > 0 {
			t.Errorf("%s moved something", b)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "Pictures/Sub/a.txt")); err != nil {
		t.Fatal("source damaged")
	}
	// A name clash keeps both.
	_ = os.WriteFile(filepath.Join(root, "a.txt"), []byte("top"), 0o644)
	if w := post(h, "/api/move", `{"paths":["a.txt"],"dest":"Pictures"}`); w.Code != 200 {
		t.Fatalf("move: %d %s", w.Code, w.Body.String())
	}
	if b, _ := os.ReadFile(filepath.Join(root, "Pictures/a.txt")); string(b) != "hello" {
		t.Error("move overwrote a file")
	}
	if b, _ := os.ReadFile(filepath.Join(root, "Pictures/a (1).txt")); string(b) != "top" {
		t.Error("moved file missing")
	}
	// Moving to the root uses an empty folder path.
	if w := post(h, "/api/move", `{"paths":["Pictures/Sub/a.txt"],"dest":""}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"moved":1`) {
		t.Errorf("to root: %d %s", w.Code, w.Body.String())
	}
}

func TestZipContainsOnlyWhatWasAsked(t *testing.T) {
	_, h, root := setup(t)
	_ = os.WriteFile(filepath.Join(root, "Pictures/.hidden"), []byte("no"), 0o644)
	_ = os.Symlink(filepath.Join(filepath.Dir(root), "secret.txt"), filepath.Join(root, "Pictures/link.txt"))
	if w := post(h, "/api/zip", `{"paths":["../secret.txt"]}`); w.Code == 200 {
		t.Error("escaping path accepted")
	}
	w := post(h, "/api/zip", `{"paths":["Pictures","page.html"]}`)
	if w.Code != 200 {
		t.Fatalf("prepare: %d %s", w.Code, w.Body.String())
	}
	var res struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &res)
	if g := get(h, "/api/zip?id=wrong"); g.Code == 200 {
		t.Error("made-up download ID accepted")
	}
	g := get(h, "/api/zip?id="+res.ID)
	if g.Code != 200 || !strings.HasPrefix(g.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("zip: %d %v", g.Code, g.Header())
	}
	zr, err := zip.NewReader(bytes.NewReader(g.Body.Bytes()), int64(g.Body.Len()))
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, f := range zr.File {
		names[f.Name] = true
		if strings.Contains(f.Name, "..") {
			t.Errorf("bad entry %s", f.Name)
		}
	}
	if !names["Pictures/a.txt"] || !names["page.html"] {
		t.Errorf("missing files: %v", names)
	}
	if names["Pictures/.hidden"] || names["Pictures/link.txt"] {
		t.Errorf("hidden or symlink included: %v", names)
	}
}

func TestFolderCards(t *testing.T) {
	_, h, root := setup(t)
	_ = os.MkdirAll(filepath.Join(root, "Album"), 0o755)
	for _, n := range []string{"1.jpg", "2.jpg", "3.jpg", "4.jpg", "5.jpg", "6.jpg"} {
		_ = os.WriteFile(filepath.Join(root, "Album", n), []byte("x"), 0o644)
	}
	var res struct{ Entries []entry }
	_ = json.Unmarshal(get(h, "/api/list").Body.Bytes(), &res)
	found := false
	for _, e := range res.Entries {
		if e.Name == "Album" {
			found = true
			if len(e.Covers) != 4 || e.Count != 6 {
				t.Errorf("covers %v count %d", e.Covers, e.Count)
			}
		}
	}
	if !found {
		t.Fatal("album not listed")
	}
}

// pi is a made-up Pi: calm, cool and awake unless a test says otherwise.
type pi struct {
	cpu, load float64
	short     bool
	drive     int
	asleep    bool
	previews  int64
}

func (p *pi) workload() *Workload {
	return NewWorkload(Sensors{
		CPUTempC:    func() (float64, bool) { return p.cpu, true },
		Load1:       func() (float64, bool) { return p.load, true },
		PowerShort:  func() bool { return p.short },
		DriveTempC:  func() (int, bool) { return p.drive, p.drive > 0 },
		DriveAsleep: func() bool { return p.asleep },
		Previews:    func() int64 { return p.previews },
		Night:       func() bool { return true },
	})
}

// Long drive work keeps to the drive's temperature: started at 48 °C or cooler, paused at 54 °C or warmer, and
// after a pause for heat carries on only once back at 48.
func TestDriveTemperature(t *testing.T) {
	p := &pi{cpu: 50, load: 1}
	w := p.workload()
	for _, c := range []struct {
		drive       int
		start       bool
		pauseReason string
	}{
		{40, true, ""}, {48, true, ""}, {49, false, ""}, {53, false, ""}, {54, false, "hot"},
	} {
		p.drive = c.drive
		if w.Quiet() != c.start {
			t.Errorf("at %d °C, starting: %v", c.drive, !c.start)
		}
		if got := w.PauseReason(false); got != c.pauseReason {
			t.Errorf("at %d °C, pausing for %q, want %q", c.drive, got, c.pauseReason)
		}
	}
	p.drive = 50
	if w.MayResume("hot") {
		t.Error("after heat, carries on only at 48 °C or cooler")
	}
	p.drive = 48
	if !w.MayResume("hot") {
		t.Error("cooled down: carries on")
	}
}

// The Pi itself: hot, busy or short on power stops new work; running work only steps aside past a higher load.
func TestPiRules(t *testing.T) {
	p := &pi{cpu: 50, load: 1}
	w := p.workload()
	if !w.Quiet() {
		t.Fatal("calm Pi")
	}
	p.load = 3
	if w.Quiet() || w.PauseReason(false) != "" {
		t.Error("load 3: nothing new starts, running work carries on")
	}
	p.load = 7
	if w.PauseReason(false) != "busy" {
		t.Error("load 7: running work steps aside")
	}
	p.load, p.cpu = 1, 70
	if w.Quiet() || w.PauseReason(false) != "busy" {
		t.Error("a hot processor")
	}
	p.cpu, p.short = 50, true
	if w.Quiet() || w.PauseReason(false) != "busy" {
		t.Error("short on power")
	}
	p.short, p.asleep = false, true
	if w.Quiet() {
		t.Error("the drive asleep isn't woken for long work")
	}
	p.asleep, p.previews = false, 1
	if w.Quiet() || w.PauseReason(false) != "previews" {
		t.Error("someone browsing")
	}
	p.previews = 0
	if w.PauseReason(true) != "disk" {
		t.Error("something else reading the drive")
	}
}

// Someone watching holds long work back, until a while after the film stops.
func TestWatching(t *testing.T) {
	p := &pi{cpu: 50, load: 1}
	w := p.workload()
	done := w.Streaming("")
	if !w.Watching() || w.Quiet() || w.PauseReason(false) != "watching" {
		t.Fatal("playing")
	}
	done()
	if !w.Watching() {
		t.Error("players pause between requests: still watching just after")
	}
	w.lastStream.Store(time.Now().Add(-3 * time.Minute).Unix())
	if w.Watching() {
		t.Error("watching long after it stopped")
	}
}

// One long job at a time; waiting for the lane ends with the caller's context.
func TestHeavyLane(t *testing.T) {
	w := (&pi{}).workload()
	release, ok := w.Take(context.Background())
	if !ok {
		t.Fatal("free lane")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, ok := w.Take(ctx); ok {
		t.Fatal("two at once")
	}
	release()
	if r, ok := w.Take(context.Background()); !ok {
		t.Fatal("given back")
	} else {
		r()
	}
}

func TestCommand(t *testing.T) {
	if got := Command(Idle, "ffprobe"); got[0] != "nice" || got[len(got)-1] != "ffprobe" {
		t.Errorf("%v", got)
	}
}

// The hand-out desk: one film to a helper, never one to two; kept across a restart; a film being finished isn't
// handed out, and makes the NAS busy for updates; moves are followed.
func TestHandoutDesk(t *testing.T) {
	state := t.TempDir()
	d := newDesk(state)
	q := []string{"a.mkv", "b.mkv"}
	any := func(string) bool { return true }
	if p := d.pick("phone1", q, q, any); p != "a.mkv" {
		t.Fatalf("first phone: %q", p)
	}
	if p := d.pick("phone2", q, q, any); p != "b.mkv" {
		t.Fatalf("second phone gets the other film: %q", p)
	}
	if p := d.pick("phone1", q, q, any); p != "a.mkv" {
		t.Errorf("a phone asking again keeps its film: %q", p)
	}
	d = newDesk(state) // V-alt restarts
	if !d.holds("phone1", "a.mkv") || d.holds("phone1", "b.mkv") {
		t.Errorf("after a restart each phone still has its own film, and only it")
	}
	if p := d.pick("phone3", q, q, any); p != "" {
		t.Errorf("both films are out: %q", p)
	}
	if nasConverting(state) {
		t.Errorf("films with phones don't hold back an update")
	}
	d.finishing("phone1", "a.mkv", "Pixel")
	if !nasConverting(state) {
		t.Errorf("a film being finished holds back an update")
	}
	if p := d.pick("phone3", q, q, any); p != "" {
		t.Errorf("a film being finished isn't handed out: %q", p)
	}
	if u := newDesk(state).unfinished(); u["a.mkv"].Device != "Pixel" {
		t.Errorf("what was being finished is known after a restart: %v", u)
	}
	d.moved([]move{{From: "b.mkv", To: "c.mkv"}})
	if !d.holds("phone2", "c.mkv") {
		t.Errorf("a film handed out keeps its hand-out when it moves")
	}
	if h, fin := d.on("a.mkv"); h != "phone1" || !fin {
		t.Errorf("who's on a film: %q %v", h, fin)
	}
	d.finished("a.mkv")
	d.release("phone2")
	if nasConverting(state) || d.pick("phone3", q, q, any) != "a.mkv" {
		t.Errorf("once finished and released, nothing holds")
	}
}

// What a video still needs, decided in one place for the Pi's queue, the helpers' queue and the badges.
func TestNeedsOf(t *testing.T) {
	for _, c := range []struct {
		f    Format
		want need
	}{
		{Format{}, needUnknown},
		{Format{Container: "mp4", Video: "h264", Audio: "aac", Height: 1080}, needNothing},
		{Format{Container: "matroska", Video: "h264", Audio: "ac3", Height: 1080}, needRepackaging},
		{Format{Container: "mp4", Video: "hevc", Tag: "hvc1", Audio: "aac", Height: 1080}, needReencoding},
		{Format{Container: "mp4", Video: "hevc", Profile: "Main 10", Audio: "aac", Height: 1080}, needReencoding},
		{Format{Container: "mp4", Video: "h264", Profile: "High 10", Audio: "aac", Height: 1080}, needReencoding},
		{Format{Container: "mp4", Video: "h264", Audio: "aac", Height: 2160}, needReencoding},
		{Format{Container: "mp4", Video: "h264", Profile: "High 4:2:2", Audio: "aac", Height: 1080}, needReencoding},
		{Format{Container: "avi", Video: "mpeg4", Audio: "mp3", Height: 480}, needReencoding},
	} {
		if got := needsOf(c.f); got != c.want {
			t.Errorf("%+v: %q, want %q", c.f, got, c.want)
		}
	}
}

// V-alt's own releases are looked for every few hours, apart from the system's schedule: shown waiting for the
// owner, or (automatic updates on) left for the night.
func TestValtReleases(t *testing.T) {
	state := t.TempDir()
	was := Version
	Version = "v1.4.0"
	t.Cleanup(func() { Version = was })
	fakeReleases(t, "v1.5.0", map[string]string{"release.json": `{"version":"v1.5.0","app":{"version":40,"name":"1.40"}}`}, "")
	_ = WriteJSONFile(filepath.Join(state, UpdateSettingsFile), UpdateSettings{Auto: false, Every: "weekly", At: 5}, 0o644)
	day := time.Date(2026, 12, 18, 14, 0, 0, 0, time.Local)
	valtReleases(state, day)
	u := LoadCare(state).Updates
	if u.ValtNew != "v1.5.0" || !slices.Contains(u.Available, "V-alt v1.5.0") {
		t.Fatalf("a newer V-alt is shown waiting: %+v", u)
	}
	fakeReleases(t, "v1.6.0", map[string]string{"release.json": `{"version":"v1.6.0","app":{"version":41,"name":"1.41"}}`}, "")
	valtReleases(state, day.Add(time.Hour))
	if u := LoadCare(state).Updates; u.ValtNew != "v1.5.0" {
		t.Errorf("not looked for again within a few hours: %+v", u)
	}
	valtReleases(state, day.Add(7*time.Hour))
	if u := LoadCare(state).Updates; u.ValtNew != "v1.6.0" || len(u.Available) != 1 {
		t.Errorf("looked for again after a few hours, one entry: %+v", u)
	}
	// Automatic updates on, in the day: waits for the night rather than restarting V-alt now.
	_ = WriteJSONFile(filepath.Join(state, UpdateSettingsFile), UpdateSettings{Auto: true, Every: "weekly", At: 5}, 0o644)
	valtReleases(state, day.Add(24*time.Hour))
	if u := LoadCare(state).Updates; u.ValtNew != "v1.6.0" || u.Valt != "v1.4.0" || u.Error != "" {
		t.Errorf("in the day it waits, nothing tried: %+v", u)
	}
	// At night it installs: here the release has no app to fetch, so it fails, says so, and is tried again later.
	valtReleases(state, day.Add(38*time.Hour))
	if u := LoadCare(state).Updates; u.ValtNew != "v1.6.0" || !strings.Contains(u.Error, "few hours") {
		t.Errorf("at night it tries to install: %+v", u)
	}
}

// The owner's V-alt moving a film in the library (repackaged to .mp4, renamed): each person's V-alt follows, so their
// place and stars go with it; a place sent later under the old name lands on the new one.
func TestMembersFollowLibraryMoves(t *testing.T) {
	ownerState := t.TempDir()
	o := &server{cfg: config{state: ownerState}}
	state := filepath.Join(ownerState, "people", "asha")
	home := t.TempDir()
	_ = os.MkdirAll(state, 0o755)
	_ = os.MkdirAll(filepath.Join(home, ".nas_movies"), 0o755)
	_ = os.WriteFile(filepath.Join(home, ".nas_movies/Orbit.2021.mkv"), []byte("x"), 0o644)
	_ = os.WriteFile(filepath.Join(state, "access.json"), []byte(`{"media":true}`), 0o600)
	m, err := newServer(config{root: home, owner: "a@x.com", host: host, state: state, member: true, name: "Asha"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.root.Close() })
	mh := m.routes()
	as := func(r *http.Request) { r.Header.Set("Tailscale-User-Login", "a@x.com") }
	m.catchUpMoves() // first time: notes where the log is
	if w := post(mh, "/api/progress", `{"path":".nas_movies/Orbit.2021.mkv","position":600,"duration":6000}`, as); w.Code != 200 {
		t.Fatalf("place: %d %s", w.Code, w.Body)
	}
	// The owner's V-alt repackages it; Asha's drive shows the new file.
	o.logLibraryMoves([]move{{From: ".nas_movies/Orbit.2021.mkv", To: ".nas_movies/Orbit.2021.mp4"}, {From: "Documents/x", To: "Documents/y"}})
	_ = os.Rename(filepath.Join(home, ".nas_movies/Orbit.2021.mkv"), filepath.Join(home, ".nas_movies/Orbit.2021.mp4"))
	if b := get(mh, "/api/progress", as).Body.String(); !strings.Contains(b, `"path":".nas_movies/Orbit.2021.mp4","position":600`) {
		t.Errorf("her place follows the film: %s", b)
	}
	if l, _ := libraryMovesDoc(ownerState).Load(); len(l) != 1 {
		t.Errorf("only the library's moves are logged: %+v", l)
	}
	// A phone offline through it sends a place under the old name.
	if w := post(mh, "/api/progress", `{"path":".nas_movies/Orbit.2021.mkv","position":900,"duration":6000}`, as); w.Code != 200 {
		t.Errorf("a place under the old name lands on the new: %d %s", w.Code, w.Body)
	}
	if b := get(mh, "/api/progress", as).Body.String(); !strings.Contains(b, `"position":900`) || strings.Contains(b, "Orbit.2021.mkv") {
		t.Errorf("under its new name: %s", b)
	}
}

// The privacy rule, as the routes say it: what the owner's V-alt answers for someone let in never reads their files
// or anyone's (those are answered by the person's own V-alt), and who's asking is the person, never the owner.
func TestMemberRoutesKeepFilesPrivate(t *testing.T) {
	for _, routes := range []map[string]bool{memberTorrentRoutes, memberHelperRoutes, memberHomeRoutes, memberShareRoutes} {
		for route := range routes {
			p := route[strings.Index(route, " ")+1:]
			for _, files := range []string{"/api/files", "/api/file", "/api/download", "/api/media/library", "/api/progress", "/api/photos", "/api/private", "/api/search"} {
				if p == files || strings.HasPrefix(p, files+"/") {
					t.Errorf("%s is answered by the owner's V-alt for others, but it reads files", route)
				}
			}
		}
	}
	r := httptest.NewRequest("GET", "/api/my-list", nil)
	if who(r) != ownerID {
		t.Errorf("the owner asking: %q", who(r))
	}
	if got := who(withMember(r, member{ID: "asha"})); got != "asha" {
		t.Errorf("someone let in asking: %q", got)
	}
}

// The backup's record, written by the copy and the drives side at once: every write lands whole, and a drive being
// set up doesn't turn a running copy into "waiting".
func TestBackupRecordWriters(t *testing.T) {
	dir := t.TempDir()
	n := &NetRoot{state: dir, uid: os.Getuid(), gid: os.Getgid()}
	n.write(BackupFile, backupState{State: "running", Drive: "Spare", Done: 0.1})
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(2)
		go func(i int) {
			defer wg.Done()
			n.write(BackupFile, backupState{State: "running", Drive: "Spare", Done: float64(i) / 20})
		}(i)
		go func() { defer wg.Done(); n.backup(waitingFor("Spare")) }()
	}
	wg.Wait()
	if st := LoadBackupState(dir); st.State != "running" || st.Drive != "Spare" {
		t.Errorf("after writing at once: %+v", st)
	}
	n.write(BackupFile, backupState{State: "ok", Last: 1})
	n.backup(waitingFor("Other"))
	if st := LoadBackupState(dir); st.State != "waiting" || st.Drive != "Other" {
		t.Errorf("a new drive after a copy: %+v", st)
	}
}

// What someone given the house may use is all served by the house's own routes.
func TestMemberHomeRoutesExist(t *testing.T) {
	h := (&homeServer{}).routes().(*http.ServeMux)
	for route := range memberHomeRoutes {
		method, p, _ := strings.Cut(route, " ")
		if _, pattern := h.Handler(httptest.NewRequest(method, p, nil)); pattern != route {
			t.Errorf("%s isn't one of the house's routes (%q)", route, pattern)
		}
	}
}

// The conversion queue as people arrange it: moves keep, a held one isn't converted, one taken off leaves the queue.
func TestConvQueue(t *testing.T) {
	s, h, _ := setup(t)
	s.changeQueue(func(m map[string]asked) {
		m[".nas_movies/Alpha (2020)/a.mkv"] = askedByHand
		m[".nas_movies/Beta (2021)/b.mkv"] = askedByHand
		m[".nas_movies/Gamma (2022)/c.mkv"] = askedNightly
	})
	order := func() []string {
		w := get(h, "/api/everywhere/queue")
		var d struct {
			Items []struct {
				Path   string
				Paused bool
			}
		}
		if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil || w.Code != 200 {
			t.Fatalf("queue: %d %s", w.Code, w.Body.String())
		}
		var out []string
		for _, it := range d.Items {
			out = append(out, path.Base(it.Path)+map[bool]string{true: "*"}[it.Paused])
		}
		return out
	}
	if got := fmt.Sprint(order()); got != "[a.mkv b.mkv c.mkv]" {
		t.Fatalf("at first: %s", got)
	}
	change := func(body string, want int) {
		t.Helper()
		if w := post(h, "/api/everywhere/queue", body); w.Code != want {
			t.Fatalf("%s: %d %s", body, w.Code, w.Body.String())
		}
	}
	change(`{"path":".nas_movies/Gamma (2022)/c.mkv","action":"top"}`, 200)
	change(`{"path":".nas_movies/Alpha (2020)/a.mkv","action":"place","to":2}`, 200)
	if got := fmt.Sprint(order()); got != "[c.mkv b.mkv a.mkv]" {
		t.Errorf("after moving: %s", got)
	}
	change(`{"path":".nas_movies/Beta (2021)/b.mkv","action":"pause"}`, 200)
	plan, _ := convPlanDoc(s.cfg.state).Load()
	if got := fmt.Sprint(order()); got != "[c.mkv b.mkv* a.mkv]" || !plan.held(".nas_movies/Beta (2021)/b.mkv") {
		t.Errorf("after holding: %s", got)
	}
	change(`{"path":".nas_movies/Beta (2021)/b.mkv","action":"remove"}`, 200)
	if got := fmt.Sprint(order()); got != "[c.mkv a.mkv]" {
		t.Errorf("after taking off: %s", got)
	}
	if _, ok := s.queued()[".nas_movies/Beta (2021)/b.mkv"]; ok {
		t.Error("taken off, but still asked for")
	}
	change(`{"path":".nas_movies/Nope/x.mkv","action":"top"}`, 404)
	change(`{"path":".nas_movies/Gamma (2022)/c.mkv","action":"convert"}`, 400)
}

// Watching together: the owner invites someone with the library, they join, and a pause by either is the party's;
// someone waiting for news hears of it at once. Leaving with one person left ends it.
func TestWatchTogether(t *testing.T) {
	s, h, root := setup(t)
	_ = os.MkdirAll(filepath.Join(root, ".nas_movies"), 0o755)
	_ = os.WriteFile(filepath.Join(root, ".nas_movies/Glass.Harbour.2024.mkv"), []byte("x"), 0o644)
	post(h, "/api/people/add", `{"login":"a@x.com","name":"Asha"}`)
	post(h, "/api/people/add", `{"login":"b@x.com","name":"Bina"}`)
	_ = UsersFile(s.cfg.state).Update(func(u *Users) error { u.Members[0].Media = true; return nil })
	asha, bina := loadMembers(s.cfg.state)[0], loadMembers(s.cfg.state)[1]
	call := func(fn func(http.ResponseWriter, *http.Request) error, m *member, method, path, body string) (int, map[string]any) {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if m != nil {
			r = withMember(r, *m)
		} else {
			r.Header.Set("Tailscale-User-Name", "Pranshur Test")
		}
		w := httptest.NewRecorder()
		if err := fn(w, r); err != nil {
			var he httpError
			if errors.As(err, &he) {
				return he.Code, nil
			}
			return 500, nil
		}
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
	// Only people with the library can be invited, and only to films from it.
	if c, _ := call(s.handlePartyInvite, nil, "POST", "/api/party/invite", `{"path":".nas_movies/Glass.Harbour.2024.mkv","to":["`+bina.ID+`"]}`); c == 200 {
		t.Error("invited someone without the library")
	}
	if c, _ := call(s.handlePartyInvite, nil, "POST", "/api/party/invite", `{"path":"Pictures/a.mkv","to":["`+asha.ID+`"]}`); c == 200 {
		t.Error("a party for a file outside the library")
	}
	if c, _ := call(s.handlePartyInvite, &bina, "POST", "/api/party/invite", `{"path":".nas_movies/Glass.Harbour.2024.mkv","to":["owner"]}`); c != http.StatusForbidden {
		t.Errorf("someone without the library started a party: %d", c)
	}
	c, v := call(s.handlePartyInvite, nil, "POST", "/api/party/invite", `{"path":".nas_movies/Glass.Harbour.2024.mkv","title":"Glass Harbour","to":["`+asha.ID+`"]}`)
	if c != 200 || v["party"] == nil {
		t.Fatalf("invite: %d %v", c, v)
	}
	id := v["party"].(map[string]any)["id"].(string)
	// Asha's TV hears of it, and sees who's in it.
	_, v = call(s.handleParty, &asha, "GET", "/api/party?tv=1", "")
	inv, _ := v["invite"].(map[string]any)
	if inv == nil || inv["id"] != id || inv["by"] != "Pranshur" || v["party"] != nil {
		t.Fatalf("Asha's invite: %v", v)
	}
	// The owner's list: Asha on a TV now and invitable, Bina listed but needing the library.
	pr := httptest.NewRequest("GET", "/api/party/people", nil)
	pw := httptest.NewRecorder()
	if err := s.handlePartyPeople(pw, pr); err != nil {
		t.Fatal(err)
	}
	var ppl []map[string]any
	_ = json.Unmarshal(pw.Body.Bytes(), &ppl)
	if len(ppl) != 2 || ppl[0]["name"] != "Asha" || ppl[0]["tv"] != "now" || ppl[0]["can"] != true || ppl[1]["name"] != "Bina" || ppl[1]["can"] != false || ppl[1]["tv"] != "" {
		t.Errorf("who can be invited: %v", ppl)
	}
	// Someone waiting is answered the moment Asha joins.
	ver := int64(v["ver"].(float64))
	got := make(chan map[string]any, 1)
	go func() {
		_, out := call(s.handleParty, nil, "GET", "/api/party?since="+strconv.FormatInt(ver, 10), "")
		got <- out
	}()
	time.Sleep(50 * time.Millisecond)
	if c, _ := call(s.handlePartyAct, &asha, "POST", "/api/party/act", `{"id":"`+id+`","act":"join"}`); c != 200 {
		t.Fatalf("join: %d", c)
	}
	select {
	case out := <-got:
		p := out["party"].(map[string]any)
		if p["did"] != "joined" || p["by"] != "Asha" {
			t.Errorf("the host heard: %v", p)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the waiting host wasn't told")
	}
	// Start: each TV loads first; the countdown begins only when both have.
	_, v = call(s.handlePartyAct, nil, "POST", "/api/party/act", `{"id":"`+id+`","act":"start","pos":0}`)
	if st := v["party"].(map[string]any)["state"]; st != "loading" {
		t.Errorf("Start should load first, got %v", st)
	}
	_, v = call(s.handlePartyAct, nil, "POST", "/api/party/act", `{"id":"`+id+`","act":"loaded","pos":0}`)
	if st := v["party"].(map[string]any)["state"]; st != "loading" {
		t.Errorf("one TV loaded isn't everyone: %v", st)
	}
	_, v = call(s.handlePartyAct, &asha, "POST", "/api/party/act", `{"id":"`+id+`","act":"loaded","pos":0}`)
	if p := v["party"].(map[string]any); p["state"] != "playing" || int64(p["at"].(float64)) <= time.Now().UnixMilli() {
		t.Errorf("both loaded: the countdown should start: %v", p)
	}
	_, v = call(s.handlePartyAct, &asha, "POST", "/api/party/act", `{"id":"`+id+`","act":"pause","pos":612.5}`)
	p := v["party"].(map[string]any)
	if p["state"] != "paused" || p["pos"] != 612.5 || p["did"] != "paused" || p["by"] != "Asha" {
		t.Errorf("Asha's pause: %v", p)
	}
	// Bina isn't in it, so can't change it.
	if c, _ := call(s.handlePartyAct, &bina, "POST", "/api/party/act", `{"id":"`+id+`","act":"play","pos":0}`); c == 200 {
		t.Error("someone outside the party changed it")
	}
	// Asha leaves: the host carries on alone, and the party is over.
	call(s.handlePartyAct, &asha, "POST", "/api/party/act", `{"id":"`+id+`","act":"leave"}`)
	_, v = call(s.handleParty, nil, "GET", "/api/party", "")
	if v["party"] != nil {
		t.Errorf("the party should be over: %v", v["party"])
	}
	// A declined invite with nobody else to come ends the party too.
	_, v = call(s.handlePartyInvite, nil, "POST", "/api/party/invite", `{"path":".nas_movies/Glass.Harbour.2024.mkv","to":["`+asha.ID+`"]}`)
	id = v["party"].(map[string]any)["id"].(string)
	call(s.handlePartyAct, &asha, "POST", "/api/party/act", `{"id":"`+id+`","act":"decline"}`)
	if _, v = call(s.handleParty, nil, "GET", "/api/party", ""); v["party"] != nil {
		t.Errorf("declined, yet still on: %v", v["party"])
	}
}

// A lent device that's given nothing is still noted as asking, with why, and with Android's refusals: so a device
// that never converts shows why instead of "never seen".
func TestHelperAskedForNothing(t *testing.T) {
	s, h, _ := setup(t)
	calmPi(s)
	w := post(h, "/api/helpers/join", `{"device":"Pixel"}`)
	var got struct{ Key, ID string }
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if w.Code != http.StatusOK {
		t.Fatalf("join: %d %s", w.Code, w.Body)
	}
	r := httptest.NewRequest("GET", "/api/helper/next?near=0&blocked=1700000000", nil)
	r.Host = host
	r.Header.Set("Tailscale-User-Login", owner)
	r.Header.Set("Authorization", "Bearer "+got.Key)
	rw := httptest.NewRecorder()
	h.ServeHTTP(rw, r)
	if rw.Code != http.StatusNoContent || rw.Header().Get("X-Why") != "nothing to convert" {
		t.Fatalf("nothing to convert: %d %q", rw.Code, rw.Header().Get("X-Why"))
	}
	all := s.lentDevices()
	if len(all) != 1 || all[0].Seen == 0 || all[0].Why != "nothing to convert" || all[0].Blocked != 1700000000 {
		t.Errorf("the ask wasn't noted: %+v", all)
	}
}

// A film converted in pieces: the NAS cuts its picture, a phone converts and sends back each piece, a stop in the
// middle loses nothing already back (another phone carries on), and once all are back the NAS joins them and adds
// the sound, as for a whole picture.
func TestPiecesEndToEnd(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("no ffmpeg here")
	}
	s, h, root := setup(t)
	calmPi(s)
	pieceLeast, pieceMost = 40, 40
	t.Cleanup(func() { pieceLeast, pieceMost = 60, 300 })
	film := ".nas_movies/Long 2022/Long.2022.mkv"
	_ = os.MkdirAll(filepath.Join(root, filepath.Dir(film)), 0o755)
	if b, err := exec.Command("ffmpeg", "-v", "error", "-y", "-f", "lavfi", "-i", "testsrc=duration=150:size=160x120:rate=10",
		"-f", "lavfi", "-i", "sine=duration=150", "-c:v", "mpeg4", "-g", "10", "-c:a", "ac3", "-shortest", filepath.Join(root, film)).CombinedOutput(); err != nil {
		t.Fatalf("sample: %v %s", err, b)
	}
	s.changed()
	st0, _ := os.Stat(filepath.Join(root, film))
	s.formatFor(context.Background(), film, st0)
	join := func(device string) string {
		w := post(h, "/api/helpers/join", `{"device":"`+device+`"}`)
		var got struct{ Key string }
		_ = json.Unmarshal(w.Body.Bytes(), &got)
		return got.Key
	}
	k1, k2 := join("Pixel"), join("Bedroom TV")
	call := func(method, target, key string, body io.Reader) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, target, body)
		r.Host = host
		r.Header.Set("Tailscale-User-Login", owner)
		r.Header.Set("Origin", "https://"+host)
		r.Header.Set("X-Vault", "1")
		r.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	var job HelperJob
	// Room for a piece is enough now (a TV with little space qualifies).
	w := call("GET", fmt.Sprintf("/api/helper/next?pieces=1&room=%d", 3*maxPieceBytes+1), k1, nil)
	_ = json.Unmarshal(w.Body.Bytes(), &job)
	if job.Path != film || !job.Pieces {
		t.Fatalf("handed out in pieces: %d %s", w.Code, w.Body)
	}
	type pieces struct {
		Pieces []piece
		Have   []int
		Cut    bool
	}
	var ps pieces
	for i := 0; i < 300 && !ps.Cut; i++ {
		_ = json.Unmarshal(call("GET", "/api/helper/pieces?path="+url.QueryEscape(film), k1, nil).Body.Bytes(), &ps)
		time.Sleep(50 * time.Millisecond)
	}
	if !ps.Cut || len(ps.Pieces) < 2 {
		t.Fatalf("cut into pieces: %+v", ps)
	}
	tmp := t.TempDir()
	send := func(key string, pc piece) *httptest.ResponseRecorder {
		t.Helper()
		src := filepath.Join(tmp, fmt.Sprintf("s%d.mkv", pc.I))
		w := call("GET", fmt.Sprintf("/api/helper/piece?path=%s&i=%d", url.QueryEscape(film), pc.I), key, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("piece %d: %d %s", pc.I, w.Code, w.Body)
		}
		_ = os.WriteFile(src, w.Body.Bytes(), 0o644)
		out := filepath.Join(tmp, fmt.Sprintf("o%d.mp4", pc.I))
		if b, err := exec.Command("ffmpeg", "-v", "error", "-y", "-i", src, "-an", "-c:v", "libx264", "-pix_fmt", "yuv420p", out).CombinedOutput(); err != nil {
			t.Fatalf("converting piece %d: %v %s", pc.I, err, b)
		}
		b, _ := os.ReadFile(out)
		return call("PUT", fmt.Sprintf("/api/helper/picture?path=%s&piece=%d&at=0&size=%d", url.QueryEscape(film), pc.I, len(b)), key, bytes.NewReader(b))
	}
	// The first phone sends the first piece, then stops (unplugged) and hands the film back.
	if w := send(k1, ps.Pieces[0]); w.Code != http.StatusOK || strings.Contains(w.Body.String(), `"done":true`) {
		t.Fatalf("first piece: %d %s", w.Code, w.Body)
	}
	call("POST", "/api/helper/release", k1, strings.NewReader(`{"path":"`+film+`"}`))
	// The TV takes the film and is told the first piece is already back.
	var job2 HelperJob
	_ = json.Unmarshal(call("GET", fmt.Sprintf("/api/helper/next?pieces=1&room=%d", 3*maxPieceBytes+1), k2, nil).Body.Bytes(), &job2)
	if job2.Path != film {
		t.Fatalf("the TV carries on with the film: %+v", job2)
	}
	_ = json.Unmarshal(call("GET", "/api/helper/pieces?path="+url.QueryEscape(film), k2, nil).Body.Bytes(), &ps)
	if len(ps.Have) != 1 || ps.Have[0] != ps.Pieces[0].I {
		t.Fatalf("the piece already back is kept: %+v", ps)
	}
	var last *httptest.ResponseRecorder
	for _, pc := range ps.Pieces[1:] {
		last = send(k2, pc)
		if last.Code != http.StatusOK {
			t.Fatalf("piece %d: %d %s", pc.I, last.Code, last.Body)
		}
	}
	if !strings.Contains(last.Body.String(), `"done":true`) {
		t.Fatalf("the last piece finishes the film: %s", last.Body)
	}
	done := filepath.Join(root, ".nas_movies/Long 2022/Long.2022.mp4")
	for i := 0; i < 400; i++ {
		if _, err := os.Stat(done); err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	f := readFormat(context.Background(), done)
	if ok, _, why := ForCast(f.plays()); !ok || f.Audio != "aac" {
		t.Fatalf("the joined film plays on an older Chromecast, with its sound: %s (%+v)", why, f)
	}
	if _, err := os.Stat(piecesDir(filepath.Join(root, film))); err == nil {
		t.Error("the pieces are cleared once the film is finished")
	}
}

// A party waiting for a TV stuck loading plays again once that TV has loaded enough, not before; a TV whose link
// is slower than the film is marked slow, and only marked fine again well above it.
func TestPartyHealth(t *testing.T) {
	for _, c := range []struct {
		name              string
		state, did, wait  string
		ahead, mbps, rate float64
		slowBefore        bool
		wantState         string
		wantSlow, changed bool
	}{
		{"still loading: waits on", "paused", "waiting", "ana", 3, 5, 1.6, false, "paused", false, false},
		{"loaded enough: plays", "paused", "waiting", "ana", 7, 5, 1.6, false, "playing", false, true},
		{"someone else's wait isn't hers to end", "paused", "waiting", "bob", 9, 5, 1.6, false, "paused", false, false},
		{"paused by a person: stays paused", "paused", "paused", "", 9, 5, 1.6, false, "paused", false, false},
		{"slower than the film: slow", "playing", "played", "", 2, 0.2, 1.6, false, "playing", true, true},
		{"just above: still slow (no flicker)", "playing", "played", "", 2, 1.7, 1.6, true, "playing", true, false},
		{"well above: keeping up", "playing", "played", "", 8, 2.5, 1.6, true, "playing", false, true},
		{"rate unknown yet: nothing said", "playing", "played", "", 0, 0.2, 0, false, "playing", false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := &party{State: c.state, Did: c.did, WaitFor: c.wait, Rate: c.rate, People: []partyPerson{{ID: "ana", Name: "Ana", In: true, Slow: c.slowBefore}}}
			changed := partyHealth(p, &p.People[0], c.ahead, c.mbps, 1000)
			if p.State != c.wantState || p.People[0].Slow != c.wantSlow || changed != c.changed {
				t.Errorf("state %s slow %v changed %v; want %s %v %v", p.State, p.People[0].Slow, changed, c.wantState, c.wantSlow, c.changed)
			}
			if c.wantState == "playing" && c.state == "paused" && (p.At != 2500 || p.WaitFor != "") {
				t.Errorf("plays in step 1.5 s on, the wait over: at %d waitFor %q", p.At, p.WaitFor)
			}
		})
	}
}

// Someone watching on any V-alt on the Pi (a person's own, or the owner's) makes every V-alt's heavy work step
// aside, not only that V-alt's.
func TestWatchingOnAnotherVAlt(t *testing.T) {
	owner := t.TempDir()
	dad := filepath.Join(owner, "users", "dad")
	_ = os.MkdirAll(dad, 0o755)
	mk := func(state string, member bool) *Workload {
		w := (&pi{}).workload()
		w.Sensors.Stamp, w.Sensors.OthersWatching = stampOf(state), othersWatching(state, member)
		return w
	}
	ownerWork, dadWork := mk(owner, false), mk(dad, true)
	if ownerWork.Watching() || dadWork.Watching() {
		t.Fatal("nobody's watching yet")
	}
	done := dadWork.Streaming("")
	for i := 0; i < 100 && !ownerWork.Watching(); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if !ownerWork.Watching() || ownerWork.PauseReason(false) != "watching" {
		t.Error("the owner's work steps aside while Dad watches on his own V-alt")
	}
	done()
	old := time.Now().Add(-watchingFor - time.Second)
	time.Sleep(50 * time.Millisecond)
	_ = os.Chtimes(filepath.Join(dad, watchingStamp), old, old)
	if ownerWork.Watching() {
		t.Error("a while after Dad stopped, the owner's work carries on")
	}
	stop := ownerWork.Streaming("")
	defer func() { stop(); time.Sleep(50 * time.Millisecond) }() // its stamp writer stops before the folder goes
	for i := 0; i < 100 && !dadWork.Watching(); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if !dadWork.Watching() {
		t.Error("Dad's work steps aside while the owner watches")
	}
}

// The Pi runs one heavy job at a time across every V-alt on it: a person's V-alt waits for the owner's to finish.
func TestOneHeavyLaneOnThePi(t *testing.T) {
	lane := filepath.Join(t.TempDir(), heavyLane)
	_ = os.WriteFile(lane, nil, 0o644)
	a, b := (&pi{}).workload(), (&pi{}).workload()
	a.Lane, b.Lane = lane, lane
	release, ok := a.Take(context.Background())
	if !ok {
		t.Fatal("the owner's V-alt takes the lane")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if _, ok := b.Take(ctx); ok {
		t.Fatal("a person's V-alt waits while the owner's runs a heavy job")
	}
	release()
	release2, ok := b.Take(context.Background())
	if !ok {
		t.Fatal("then it gets its turn")
	}
	release2()
}

// Watching together, scenario by scenario (the scenario book's numbers): people dropping and coming back, starting
// without someone slow, two pressing at once, watching behind, a restart, a lost drive, everyone dropping, two
// inviting each other at once, leaving and rejoining, and invites running out.
func TestPartyScenarios(t *testing.T) {
	s, h, root := setup(t)
	_ = os.MkdirAll(filepath.Join(root, ".nas_movies"), 0o755)
	for _, f := range []string{"Glass.Harbour.2024.mkv", "Glass.Harbour.Two.2025.mkv"} {
		_ = os.WriteFile(filepath.Join(root, ".nas_movies", f), []byte("x"), 0o644)
	}
	post(h, "/api/people/add", `{"login":"a@x.com","name":"Asha"}`)
	post(h, "/api/people/add", `{"login":"b@x.com","name":"Bina"}`)
	_ = UsersFile(s.cfg.state).Update(func(u *Users) error {
		u.Members[0].Media, u.Members[1].Media = true, true
		return nil
	})
	asha, bina := loadMembers(s.cfg.state)[0], loadMembers(s.cfg.state)[1]
	parties.Lock()
	parties.list, parties.watch, parties.app, parties.gone = nil, map[string]int{}, map[string]int{}, map[string]int64{}
	parties.Unlock()
	call := func(m *member, path, body string) (int, map[string]any) {
		fn := s.handlePartyAct
		if strings.HasSuffix(path, "invite") {
			fn = s.handlePartyInvite
		} else if strings.HasPrefix(path, "/api/party?") || path == "/api/party" {
			fn = s.handleParty
		}
		method := "POST"
		if fn == nil || strings.HasPrefix(path, "/api/party?") || path == "/api/party" {
			method = "GET"
		}
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if m != nil {
			r = withMember(r, *m)
		} else {
			r.Header.Set("Tailscale-User-Name", "Pranshur Test")
		}
		w := httptest.NewRecorder()
		if err := fn(w, r); err != nil {
			var he httpError
			if errors.As(err, &he) {
				return he.Code, nil
			}
			return 500, nil
		}
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
	act := func(m *member, id, a string, extra string) (int, map[string]any) {
		return call(m, "/api/party/act", `{"id":"`+id+`","act":"`+a+`"`+extra+`}`)
	}
	get := func(id string) *party {
		parties.Lock()
		defer parties.Unlock()
		for _, p := range parties.list {
			if p.ID == id {
				cp := *p
				cp.People = slices.Clone(p.People)
				cp.Log = slices.Clone(p.Log)
				return &cp
			}
		}
		return nil
	}
	person := func(p *party, id string) partyPerson {
		for _, x := range p.People {
			if x.ID == id {
				return x
			}
		}
		return partyPerson{}
	}
	logged := func(p *party, did string) bool {
		return slices.ContainsFunc(p.Log, func(e partyEvent) bool { return e.Did == did })
	}
	tick := func(after time.Duration) {
		parties.Lock()
		if partyTick(time.Now().Add(after).UnixMilli()) {
			partyChanged()
		}
		parties.Unlock()
	}
	here := func(id string, n int) {
		parties.Lock()
		parties.watch[id] = n
		parties.Unlock()
	}

	// A2: inviting two at once; A3: starting with one in, the other not answering.
	_, v := call(nil, "/api/party/invite", `{"path":".nas_movies/Glass.Harbour.2024.mkv","to":["`+asha.ID+`","`+bina.ID+`"],"next":{"path":".nas_movies/Glass.Harbour.Two.2025.mkv","title":"Glass Harbour Two"},"dev":"tv1"}`)
	id := v["party"].(map[string]any)["id"].(string)
	if p := get(id); p.Next == nil || p.Next.Title != "Glass Harbour Two" {
		t.Error("the next episode goes with the party")
	}
	if c, _ := act(&asha, id, "join", ""); c != 200 {
		t.Fatalf("join: %d", c)
	}
	here(ownerID, 1)
	act(nil, id, "start", `,"pos":0`)
	if p := get(id); p.State != "loading" || p.LoadAt == 0 {
		t.Fatalf("starting: %+v", p.State)
	}
	// B4/D2: Asha's device goes while everyone loads: she's dropped, not waited for, and it starts.
	act(nil, id, "loaded", `,"pos":0`)
	tick(partyGone + time.Second)
	if p := get(id); !person(p, asha.ID).Dropped || p.State != "playing" || !logged(p, "dropped") {
		t.Fatalf("a drop while loading: %s, asha %+v", p.State, person(p, asha.ID))
	}
	// D3: she opens V-alt again: she's back, nobody paused.
	here(asha.ID, 1)
	tick(partyGone + 2*time.Second)
	if p := get(id); person(p, asha.ID).Dropped || p.State != "playing" || !logged(p, "back") {
		t.Fatalf("back: %+v", person(p, asha.ID))
	}
	// C1/C5: Asha pauses; the owner's pause a moment later is too late, and is told who was first.
	act(&asha, id, "pause", `,"pos":100`)
	if _, v := act(nil, id, "pause", `,"pos":101`); v["beat"] != "Asha" {
		t.Errorf("a second press: %v", v["beat"])
	}
	if p := get(id); p.Pos != 100 || !logged(p, "too late") {
		t.Errorf("the first press stands: %v", p.Pos)
	}
	// C3: play starts a moment ahead, the same instant everywhere.
	parties.Lock()
	for _, p := range parties.list {
		p.CtrlAt = 0
	}
	parties.Unlock()
	act(nil, id, "play", `,"pos":100`)
	if p := get(id); p.State != "playing" || p.At < time.Now().UnixMilli()+partyPlayLead/2 {
		t.Errorf("play ahead: %s at %d", p.State, p.At-time.Now().UnixMilli())
	}
	// E1/E2: the party waits for Asha twice; the third time she watches behind and nobody waits.
	for i := 0; i < 3; i++ {
		act(&asha, id, "wait", `,"pos":110`)
		p := get(id)
		if i < 2 && (p.State != "paused" || p.WaitFor != asha.ID) {
			t.Fatalf("wait %d: %s", i, p.State)
		}
		if i == 2 && (p.State != "playing" || !person(p, asha.ID).Behind) {
			t.Fatalf("third wait: %s, behind %v", p.State, person(p, asha.ID).Behind)
		}
		if i < 2 {
			parties.Lock()
			for _, x := range parties.list {
				if x.ID == id {
					partyResume(x, time.Now().UnixMilli())
				}
			}
			parties.Unlock()
		}
	}
	if p := get(id); !logged(p, "waited") || !logged(p, "behind") {
		t.Error("waits and watching behind are logged")
	}
	act(&asha, id, "catchup", "")
	// A5/D4: one device per person: rejoining on another moves them there, and the log says so.
	act(&asha, id, "ready", `,"dev":"asha-tv"`)
	act(&asha, id, "rejoin", `,"dev":"asha-phone"`)
	if p := get(id); person(p, asha.ID).Dev != "asha-phone" || !logged(p, "moved") {
		t.Errorf("moved device: %q", person(p, asha.ID).Dev)
	}
	if p := get(id); person(p, asha.ID).Behind {
		t.Error("caught up")
	}
	// B2: the next film together; Asha's device is slow, and the owner starts without her.
	act(nil, id, "film", `,"path":".nas_movies/Glass.Harbour.Two.2025.mkv","title":"Glass Harbour Two"`)
	act(nil, id, "loaded", "")
	if p := get(id); p.State != "loading" || p.Title != "Glass Harbour Two" || p.Next != nil {
		t.Fatalf("next film: %s %s", p.State, p.Title)
	}
	act(nil, id, "startwithout", "")
	if p := get(id); p.State != "playing" || !person(p, asha.ID).Late || !logged(p, "started without") {
		t.Fatalf("start without: %s", p.State)
	}
	// G1: a film in a party is in use: a converted copy waits.
	if !filmInUse(s.cfg.state, ".nas_movies/Glass.Harbour.Two.2025.mkv") {
		t.Error("a film being watched together is in use")
	}
	// D8: V-alt restarts mid-film: the party is back, paused where it was.
	parties.Lock()
	parties.file = filepath.Join(s.cfg.state, partyFile)
	partyChanged()
	parties.list = nil
	parties.Unlock()
	s.loadParties()
	if p := get(id); p == nil || p.State != "paused" || !logged(p, "restarted") || p.Pos < 0 {
		t.Fatalf("after a restart: %+v", p)
	}
	parties.Lock()
	parties.file = ""
	parties.Unlock()
	// G2: the drive goes: everyone's paused and play waits; it's back; then the film is deleted and it ends.
	parties.Lock()
	partyFilm(id, "drive", time.Now().UnixMilli())
	parties.Unlock()
	if c, _ := act(nil, id, "play", `,"pos":5`); c != http.StatusConflict {
		t.Errorf("play with the drive lost: %d", c)
	}
	parties.Lock()
	partyFilm(id, "", time.Now().UnixMilli())
	parties.Unlock()
	if p := get(id); p.Lost != "" || !logged(p, "drive back") {
		t.Error("drive back")
	}
	// D9: Bina joins late (D10), Asha leaves on purpose; the party carries on, and she may rejoin.
	act(&bina, id, "join", "")
	here(bina.ID, 1)
	act(&asha, id, "leave", "")
	_, v = call(&asha, "/api/party", "")
	if v["party"] != nil || v["left"] == nil {
		t.Fatalf("after leaving: %v", v)
	}
	if c, _ := act(&asha, id, "rejoin", ""); c != 200 {
		t.Fatalf("rejoin: %d", c)
	}
	if p := get(id); !person(p, asha.ID).In {
		t.Error("rejoined")
	}
	// D7: everyone drops: paused where it was, kept a while, then over.
	here(ownerID, 0)
	here(asha.ID, 0)
	here(bina.ID, 0)
	act(nil, id, "play", `,"pos":5`)
	tick(partyGone + 5*time.Second)
	if p := get(id); p.State != "paused" || p.Alone == 0 || !logged(p, "everyone dropped") {
		t.Fatalf("everyone dropped: %s", p.State)
	}
	tick(partyKept + time.Minute)
	if p := get(id); p != nil && p.State != "ended" {
		t.Fatalf("nobody came back: %s", p.State)
	}
	// G3: a film deleted mid-party ends it, and says why.
	_, v = call(nil, "/api/party/invite", `{"path":".nas_movies/Glass.Harbour.2024.mkv","to":["`+asha.ID+`"]}`)
	id2 := v["party"].(map[string]any)["id"].(string)
	// A10: Asha invites the owner to the same film at the same moment: she joins the owner's party instead.
	_, v = call(&asha, "/api/party/invite", `{"path":".nas_movies/Glass.Harbour.2024.mkv","to":["owner"]}`)
	if got := v["party"].(map[string]any)["id"]; got != id2 {
		t.Fatalf("two invites at once made two parties")
	}
	here(ownerID, 1)
	here(asha.ID, 1)
	act(nil, id2, "start", `,"pos":0`)
	parties.Lock()
	partyFilm(id2, "film", time.Now().UnixMilli())
	parties.Unlock()
	if _, v = call(&asha, "/api/party", ""); v["over"] == nil || v["over"].(map[string]any)["why"] != "film gone" {
		t.Errorf("film gone: %v", v)
	}
	// A3: an invite nobody answers runs out; inviting again works.
	_, v = call(nil, "/api/party/invite", `{"path":".nas_movies/Glass.Harbour.2024.mkv","to":["`+bina.ID+`"]}`)
	id3 := v["party"].(map[string]any)["id"].(string)
	tick(inviteLasts + time.Minute)
	if p := get(id3); !person(p, bina.ID).Expired {
		t.Fatal("an unanswered invite runs out")
	}
	if c, _ := act(&bina, id3, "join", ""); c != http.StatusGone {
		t.Errorf("joining a run-out invite: %d", c)
	}
	act(nil, id3, "invite", `,"to":["`+bina.ID+`"]`)
	if c, _ := act(&bina, id3, "join", ""); c != 200 {
		t.Errorf("joining after inviting again: %d", c)
	}
}

// The live stream: what you see at once, again the moment anything changes, and while it's open you're there.
func TestPartyEvents(t *testing.T) {
	s, _, _ := setup(t)
	parties.Lock()
	parties.list, parties.watch, parties.app, parties.gone = nil, map[string]int{}, map[string]int{}, map[string]int64{}
	parties.Unlock()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("Tailscale-User-Name", "Pranshur Test")
		if err := s.handlePartyEvents(w, r); err != nil {
			t.Error(err)
		}
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/api/party/events?watch=1", nil)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	rd := bufio.NewReader(res.Body)
	next := func() map[string]any {
		for {
			l, err := rd.ReadString('\n')
			if err != nil {
				t.Fatal(err)
			}
			if d, ok := strings.CutPrefix(l, "data: "); ok {
				var v map[string]any
				_ = json.Unmarshal([]byte(d), &v)
				return v
			}
		}
	}
	first := next()
	parties.Lock()
	if parties.watch[ownerID] != 1 {
		t.Error("an open stream from a player counts as being there")
	}
	partyChanged()
	parties.Unlock()
	if second := next(); second["ver"].(float64) <= first["ver"].(float64) {
		t.Error("a change is sent at once")
	}
	cancel()
	res.Body.Close()
	for i := 0; i < 100; i++ {
		parties.Lock()
		n := parties.watch[ownerID]
		parties.Unlock()
		if n == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Error("a closed stream no longer counts")
}
