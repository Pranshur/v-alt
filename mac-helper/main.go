// valt-mac converts films' pictures for V-alt on a Mac at home, so older Chromecast devices can play them.
//
// The NAS (a Pi) can repackage a film in minutes but can't change its picture: HEVC to H.264 takes it about 12 hours a
// film. A Mac's video hardware does it in well under one. This asks V-alt (on the home network, with the key only it
// has) for a film an older Chromecast can't show, fetches it, converts the picture to H.264 (at most 1080p, 8-bit),
// keeps its sound and text subtitles, and sends the copy back, where V-alt checks it and puts it in the film's place.
//
// It works only while the Mac is plugged in and nobody has used it for a few minutes; the moment someone does, the
// conversion is paused (and carries on when they're away again). Fetching and sending go on regardless: they're light.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"vault/lang"
	"vault/macjob"

	"vault/playable"
)

var (
	nas     = flag.String("nas", "", "V-alt's helper port on the home network, like http://192.168.1.50:8099 (default: <data>/nas, written by install.sh)")
	keyFile = flag.String("key", "", "file holding the helper key (default: <data>/key)")
	data    = flag.String("data", filepath.Join(os.Getenv("HOME"), "Library/Application Support/valt-mac"), "this helper's folder")
	ffmpeg  = flag.String("ffmpeg", "", "ffmpeg (default: <data>/ffmpeg/ffmpeg, where install.sh puts it)")
	ffprobe = flag.String("ffprobe", "", "ffprobe (default: <data>/ffmpeg/ffprobe)")
	idleFor = flag.Duration("idle", 5*time.Minute, "how long the Mac must be left alone before converting")
	once    = flag.Bool("once", false, "convert one film and stop (for trying it)")
)

type job = macjob.Job

type helper struct {
	key    string
	client *http.Client
	work   string
}

var errNothing = errors.New("nothing to convert")

func main() {
	flag.Parse()
	if *ffmpeg == "" {
		*ffmpeg = filepath.Join(*data, "ffmpeg", "ffmpeg")
	}
	if *ffprobe == "" {
		*ffprobe = filepath.Join(*data, "ffmpeg", "ffprobe")
	}
	if *nas == "" {
		b, _ := os.ReadFile(filepath.Join(*data, "nas"))
		*nas = strings.TrimSpace(string(b))
	}
	if *nas == "" {
		log.Fatalf("which NAS? Run install.sh with its address, or pass -nas http://<pi>:8099")
	}
	if *keyFile == "" {
		*keyFile = filepath.Join(*data, "key")
	}
	b, err := os.ReadFile(*keyFile)
	if err != nil {
		log.Fatalf("no key: %v", err)
	}
	h := &helper{key: strings.TrimSpace(string(b)), client: &http.Client{Timeout: 0}, work: filepath.Join(*data, "work")}
	if err := os.MkdirAll(h.work, 0o700); err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	log.Printf("valt-mac: asking %s for films", *nas)
	for ctx.Err() == nil {
		wait := 30 * time.Minute
		err := h.one(ctx)
		switch {
		case err == nil:
			wait = 10 * time.Second
			if *once {
				return
			}
		case errors.Is(err, errNothing):
		case ctx.Err() != nil:
			return
		default:
			log.Printf("valt-mac: %v", err)
			wait = 5 * time.Minute
		}
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
	}
}

// one converts the next film, start to end.
func (h *helper) one(ctx context.Context) error {
	var j job
	if err := h.call(ctx, "GET", "/mac/next", nil, &j); err != nil {
		return err
	}
	log.Printf("valt-mac: %s (%d waiting)", j.Path, j.Left)
	// Kept awake while it works (the screen may sleep; the Mac doesn't, while it's plugged in).
	awake := exec.Command("caffeinate", "-i", "-s", "-w", strconv.Itoa(os.Getpid()))
	if awake.Start() == nil {
		defer func() { _ = awake.Process.Kill(); _ = awake.Wait() }()
	}
	in := filepath.Join(h.work, fmt.Sprintf("in-%d-%d%s", j.Size, j.MTime, strings.ToLower(filepath.Ext(j.Path))))
	if err := h.fetch(ctx, j, in); err != nil {
		return fmt.Errorf("fetching: %w", err)
	}
	out := filepath.Join(h.work, fmt.Sprintf("out-%d-%d.mp4", j.Size, j.MTime))
	if _, err := os.Stat(out + ".done"); err != nil { // converted already on an earlier try: only sent again
		if err := h.convert(ctx, j, in, out); err != nil {
			if ctx.Err() == nil {
				h.failed(ctx, j, err.Error())
				_ = os.Remove(in)
			}
			return fmt.Errorf("converting: %w", err)
		}
		_ = os.WriteFile(out+".done", nil, 0o600)
	}
	if err := h.send(ctx, j, out); err != nil {
		return fmt.Errorf("sending: %w", err)
	}
	for _, f := range []string{in, out, out + ".done"} {
		_ = os.Remove(f)
	}
	log.Printf("valt-mac: done: %s", j.Path)
	return nil
}

func (h *helper) request(ctx context.Context, method, path string, body io.Reader) (*http.Request, error) {
	r, err := http.NewRequestWithContext(ctx, method, *nas+path, body)
	if err != nil {
		return nil, err
	}
	r.Header.Set("Authorization", "Bearer "+h.key)
	return r, nil
}

// call sends a small request and reads its JSON answer; 204 is errNothing.
func (h *helper) call(ctx context.Context, method, path string, body any, out any) error {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	r, err := h.request(ctx, method, path, rd)
	if err != nil {
		return err
	}
	c, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	res, err := h.client.Do(r.WithContext(c))
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNoContent {
		return errNothing
	}
	if res.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(res.Body, 500))
		return fmt.Errorf("%s %s: %d %s", method, path, res.StatusCode, strings.TrimSpace(string(msg)))
	}
	if out != nil {
		return json.NewDecoder(res.Body).Decode(out)
	}
	return nil
}

// report tells V-alt how far it is, for the film's page; it's only a report, so failures are ignored.
func (h *helper) report(ctx context.Context, j job, stage string, done float64, why string) {
	_ = h.call(ctx, "POST", "/mac/progress", macjob.Progress{Path: j.Path, Stage: stage, Done: done, Paused: why != "", Why: why}, nil)
}

func (h *helper) failed(ctx context.Context, j job, why string) {
	log.Printf("valt-mac: giving up on %s: %s", j.Path, why)
	_ = h.call(ctx, "POST", "/mac/failed", macjob.Failed{Path: j.Path, Why: why}, nil)
}

// fetch downloads the film, carrying on from where an earlier try stopped.
func (h *helper) fetch(ctx context.Context, j job, to string) error {
	have := int64(0)
	if st, err := os.Stat(to); err == nil {
		have = st.Size()
	}
	if have == j.Size {
		return nil
	}
	if have > j.Size {
		_ = os.Remove(to)
		have = 0
	}
	r, err := h.request(ctx, "GET", "/mac/file?path="+url.QueryEscape(j.Path), nil)
	if err != nil {
		return err
	}
	if have > 0 {
		r.Header.Set("Range", fmt.Sprintf("bytes=%d-", have))
	}
	res, err := h.client.Do(r)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	flags := os.O_CREATE | os.O_WRONLY
	switch {
	case res.StatusCode == http.StatusPartialContent && have > 0:
		flags |= os.O_APPEND
	case res.StatusCode == http.StatusOK:
		flags |= os.O_TRUNC
		have = 0
	default:
		return fmt.Errorf("%d", res.StatusCode)
	}
	f, err := os.OpenFile(to, flags, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	got := have
	last := time.Time{}
	buf := make([]byte, 1<<20)
	for {
		n, rerr := res.Body.Read(buf)
		if n > 0 {
			if _, err := f.Write(buf[:n]); err != nil {
				return err
			}
			got += int64(n)
			if time.Since(last) > 10*time.Second {
				last = time.Now()
				h.report(ctx, j, "downloading", float64(got)/float64(j.Size), "")
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return rerr
		}
	}
	if got != j.Size {
		return fmt.Errorf("got %d of %d bytes", got, j.Size)
	}
	return nil
}

// wantedSound says whether a sound track is in the language wanted first, played first on the TV (as on the NAS).
func wantedSound(code string) func(playable.Stream) bool {
	if code == "" {
		code = lang.Default[0]
	}
	return func(st playable.Stream) bool { return lang.Is(st.Tags["language"], code) }
}

// convert makes the copy: the picture again as H.264 by the Mac's video hardware, the sound and subtitles as
// playable.SoundAndSubtitles brings them, as an MP4 that starts playing at once.
func (h *helper) convert(ctx context.Context, j job, in, out string) error {
	p, err := playable.Read(ctx, []string{*ffprobe}, in)
	if err != nil {
		return fmt.Errorf("couldn't read the film: %v", err)
	}
	total := p.Seconds()
	if total <= 0 {
		return errors.New("couldn't tell how long the film is")
	}
	height := 0
	for _, st := range p.Streams {
		if st.CodecType == "video" && height == 0 {
			height = st.Height
		}
	}
	// As much picture as it needs: H.264 takes about 1.7 times HEVC's bitrate for the same look; within what an older
	// Chromecast streams comfortably.
	src, _ := strconv.ParseFloat(p.Format.BitRate, 64)
	lo, hi := 3.5e6, 8e6
	if height > 0 && height <= 720 {
		lo, hi = 2e6, 5e6
	}
	rate := math.Min(hi, math.Max(lo, (src-256e3)*1.7))
	// At most 1920×1080, 8-bit 4:2:0 H.264 High@4.1: what V-alt takes as ready for an older Chromecast.
	args := []string{"-nostdin", "-v", "error", "-progress", "pipe:1", "-hwaccel", "videotoolbox", "-i", in,
		"-map", "0:v:0", "-vf", "scale=w='min(1920,iw)':h='min(1080,ih)':force_original_aspect_ratio=decrease:force_divisible_by=2:flags=bicubic,format=nv12",
		"-c:v", "h264_videotoolbox", "-profile:v", "high", "-level:v", "4.1",
		"-b:v", strconv.Itoa(int(rate)), "-maxrate", strconv.Itoa(int(rate * 1.5)), "-bufsize", strconv.Itoa(int(rate * 2)), "-g", "120"}
	// Sound and subtitles as V-alt brings them on the NAS, so the copy plays everywhere the same way.
	tracks, _ := playable.SoundAndSubtitles(p.Streams, wantedSound(j.Lang), false)
	args = append(append(args, tracks...), playable.MP4Out(out)...)
	cmd := exec.CommandContext(ctx, *ffmpeg, args...)
	var errOut bytes.Buffer
	cmd.Stderr = &errOut
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	// Not started until the Mac is plugged in and left alone.
	if why := h.waitFree(ctx, j, 0); ctx.Err() != nil {
		return ctx.Err()
	} else if why != "" {
		return errors.New(why)
	}
	start := time.Now()
	if err := cmd.Start(); err != nil {
		return err
	}
	var mu sync.Mutex
	done := 0.0
	stopWatch := make(chan struct{})
	go h.watch(ctx, j, cmd.Process, &mu, &done, stopWatch)
	outTime := regexp.MustCompile(`^out_time_us=(\d+)`)
	sc := bufio.NewScanner(pipe)
	for sc.Scan() {
		if m := outTime.FindStringSubmatch(sc.Text()); m != nil {
			us, _ := strconv.ParseFloat(m[1], 64)
			mu.Lock()
			done = math.Min(0.99, us/1e6/total)
			mu.Unlock()
		}
	}
	err = cmd.Wait()
	close(stopWatch)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		tail := strings.TrimSpace(errOut.String())
		if len(tail) > 300 {
			tail = tail[len(tail)-300:]
		}
		return fmt.Errorf("ffmpeg: %v %s", err, tail)
	}
	log.Printf("valt-mac: converted %s in %s", filepath.Base(j.Path), time.Since(start).Round(time.Second))
	return nil
}

// watch reports progress every half minute, and pauses the conversion while the Mac is in use or on battery.
func (h *helper) watch(ctx context.Context, j job, proc *os.Process, mu *sync.Mutex, done *float64, stop chan struct{}) {
	paused := ""
	for {
		select {
		case <-stop:
			return
		case <-ctx.Done():
			return
		case <-time.After(10 * time.Second):
		}
		why := busyWhy(paused != "")
		if why != paused {
			if why != "" {
				_ = proc.Signal(syscall.SIGSTOP)
				log.Printf("valt-mac: paused (%s)", why)
			} else {
				_ = proc.Signal(syscall.SIGCONT)
				log.Printf("valt-mac: carrying on")
			}
			paused = why
		}
		mu.Lock()
		d := *done
		mu.Unlock()
		h.report(ctx, j, "converting", d, paused)
	}
}

// waitFree waits until the Mac is plugged in and left alone, reporting why it's waiting.
func (h *helper) waitFree(ctx context.Context, j job, done float64) string {
	for {
		why := busyWhy(true)
		if why == "" {
			return ""
		}
		h.report(ctx, j, "converting", done, why)
		select {
		case <-ctx.Done():
			return "stopped"
		case <-time.After(30 * time.Second):
		}
	}
}

// busyWhy says why not to convert now: "on battery", or "Mac in use" (someone used it within the last idleFor once
// it's waiting, or within the last minute while it's working); "" if it's free.
func busyWhy(waiting bool) string {
	if b, err := exec.Command("pmset", "-g", "batt").Output(); err == nil && !strings.Contains(string(b), "AC Power") {
		return "on battery"
	}
	need := time.Minute
	if waiting {
		need = *idleFor
	}
	if idle := idleTime(); idle >= 0 && idle < need {
		return "Mac in use"
	}
	return ""
}

var hidIdle = regexp.MustCompile(`"HIDIdleTime" = (\d+)`)

// idleTime is how long since the keyboard, mouse or trackpad was touched; -1 if it can't be told.
func idleTime() time.Duration {
	b, err := exec.Command("ioreg", "-c", "IOHIDSystem", "-d", "4").Output()
	if err != nil {
		return -1
	}
	m := hidIdle.FindSubmatch(b)
	if m == nil {
		return -1
	}
	ns, _ := strconv.ParseInt(string(m[1]), 10, 64)
	return time.Duration(ns)
}

// send uploads the copy; V-alt checks it and puts it in the film's place. A copy V-alt refuses is reported as given up.
func (h *helper) send(ctx context.Context, j job, out string) error {
	f, err := os.Open(out)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	body := &counting{r: f, total: st.Size(), tick: func(d float64) { h.report(ctx, j, "uploading", d, "") }}
	r, err := h.request(ctx, "PUT", "/mac/result?path="+url.QueryEscape(j.Path), body)
	if err != nil {
		return err
	}
	r.ContentLength = st.Size()
	res, err := h.client.Do(r)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	msg, _ := io.ReadAll(io.LimitReader(res.Body, 500))
	switch res.StatusCode {
	case http.StatusOK:
		return nil
	case http.StatusUnprocessableEntity:
		h.failed(ctx, j, strings.TrimSpace(string(msg)))
		_ = os.Remove(out)
		_ = os.Remove(out + ".done")
		return fmt.Errorf("V-alt refused the copy: %s", strings.TrimSpace(string(msg)))
	default:
		return fmt.Errorf("%d %s", res.StatusCode, strings.TrimSpace(string(msg)))
	}
}

type counting struct {
	r     io.Reader
	n     int64
	total int64
	last  time.Time
	tick  func(float64)
}

func (c *counting) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	if time.Since(c.last) > 10*time.Second && c.total > 0 {
		c.last = time.Now()
		c.tick(float64(c.n) / float64(c.total))
	}
	return n, err
}
