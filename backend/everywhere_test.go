package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"vault/helpers"
	"vault/playable"
)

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
	if f := readFormat(ctx, film); !playable.Repackageable(f.plays()) {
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
	if f.Video != "h264" || f.Audio != "aac" || playable.Repackageable(f.plays()) {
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
	_ = helpers.WriteJSONFile(filepath.Join(s.cfg.state, everywhereNightlyFile), everywhereNightly{On: true}, 0o644)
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
		_ = helpers.WriteJSONFile(filepath.Join(s.cfg.state, "health.json"), map[string]any{"drive": map[string]any{"tempC": c}}, 0o644)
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
	if m, _ := s.everywhereStatus()["mac"].(*macNow); m == nil || m.Done != 0.5 {
		t.Errorf("the film's page shows the Mac at it: %v", s.everywhereStatus()["mac"])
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

// seedQueue sets the play-everywhere queue to q, for a test to start from.
func seedQueue(s *server, q map[string]asked) {
	_ = everywhereDoc(s.cfg.state).Update(func(m *map[string]asked) error { *m = q; return nil })
}
