package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"vault/lang"
	"vault/workload"

	"vault/helpers"
	"vault/media"
	"vault/playable"
)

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

// pending says whether it's still to be done (whether or not now).
func (a asked) pending() bool { return a == askedByHand || a == askedNightly }

// runs says whether it's to be done now: by hand any time, nightly ones only at night with them on.
func (a asked) runs(nightly bool) bool { return a == askedByHand || (a == askedNightly && nightly) }

func everywhereDoc(state string) helpers.Doc[map[string]asked] {
	return helpers.Doc[map[string]asked]{Path: filepath.Join(state, everywhereFile), Perm: 0o644}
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
func preferredSound(st playable.Stream) bool { return lang.Is(st.Tags["language"], preferredLang()) }

// convert repackages a video as an MP4 that plays everywhere (playable.Repackageable says which can be), beside it:
// the picture copied as it is (HEVC tagged the way Apple reads it), the sound and subtitles as
// playable.SoundAndSubtitles brings them. Once it checks out it takes the original's place, the original going to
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
	if slices.ContainsFunc(rw.before.Streams, func(st playable.Stream) bool { return st.CodecType == "video" && st.CodecName == "hevc" }) {
		args = append(args, "-tag:v", "hvc1") // how Apple reads HEVC
	}
	tracks, sounds := playable.SoundAndSubtitles(rw.before.Streams, preferredSound, true)
	args = append(append(args, tracks...), playable.MP4Out(rw.tmp)...)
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
		log.Printf("convert %s: %v", p, err)
		return "", httpError{Code: http.StatusConflict, Msg: "Repackaging didn't work for this film."}
	}
	// Checked before it takes the original's place: as long, with its picture and all the sound it was meant to keep.
	if why := rw.check(ctx, func(before, after playable.Probe) string { return playable.SameFilm(before, after, sounds) }); why != "" {
		log.Printf("convert %s: %s", p, why)
		return "", httpError{Code: http.StatusConflict, Msg: "The repackaged copy didn't check out, so the original was kept."}
	}
	np, err := rw.replaceAsMP4(o.keep)
	if err != nil {
		return "", err
	}
	log.Printf("plays everywhere now: %s", np)
	return np, nil
}

// everywhereNext writes again the next video asked for, if any; it says whether it did something.
// The film the nightly job is converting now, so one wanted on a TV this minute can take it over.
var (
	nightlyMu   sync.Mutex
	nightlyPath string
	nightlyStop context.CancelFunc
)

// stopNightlyFor stops the nightly job if it's converting this film: it's about to be made ready on the spot.
func stopNightlyFor(p string) {
	nightlyMu.Lock()
	defer nightlyMu.Unlock()
	if nightlyPath == p && nightlyStop != nil {
		nightlyStop()
	}
}

func (s *server) everywhereNext(ctx context.Context) bool {
	q := s.queued()
	nightly := s.nightlyOn() && s.work.Night()
	for _, p := range queueOrder(q) {
		if !q[p].runs(nightly) {
			continue
		}
		keep := 0
		if q[p] == askedNightly {
			keep = autoKeepDays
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
			log.Printf("play everywhere: %s: %v", p, err)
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
func queueOrder(q map[string]asked) []string {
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
	return append(hand, night...)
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
	_ = helpers.WriteJSONFile(filepath.Join(s.cfg.state, everywhereNowFile), convCur, 0o644)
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
		if helpers.ReadJSONFile(filepath.Join(dir, everywhereNowFile), &n) && n.Path != "" {
			now = &n
		}
	}
	queue := []map[string]string{}
	for _, p := range queueOrder(q) {
		if now != nil && p == now.Path {
			continue
		}
		queue = append(queue, map[string]string{"path": p, "how": string(q[p])})
	}
	temp, hasTemp := driveTempIn(dir)
	wait := "soon"
	switch {
	case now != nil && now.Paused && hasTemp && temp >= workload.StopDriveTemp, now == nil && hasTemp && temp > workload.StartDriveMax:
		wait = "hot"
	case now != nil && now.Paused:
		wait = "busy"
	case now == nil && len(queue) > 0 && queue[0]["how"] == string(askedNightly) && !s.work.Night():
		wait = "night"
	case now == nil && !s.cfg.member && s.work.Watching():
		wait = "busy"
	}
	out := map[string]any{"now": now, "queue": queue, "wait": wait, "night": s.work.Night(), "startAt": workload.StartDriveMax, "pauseAt": workload.StopDriveTemp}
	if hasTemp {
		out["temp"] = temp
	}
	// The Mac helper converting a film's picture, if it's at it.
	if m := macStatus(dir); m != nil {
		out["mac"] = m
	}
	return out
}

// handleEverywhereStatus is the conversions as they stand, for anyone with a Vault here.
func (s *server) handleEverywhereStatus(w http.ResponseWriter, r *http.Request) error {
	helpers.WriteJSON(w, s.everywhereStatus())
	return nil
}

// everywhereReady says whether something could be converted now, if the NAS were quiet: one asked for by hand, or a
// nightly one during the night.
func (s *server) everywhereReady() bool {
	night := s.nightlyOn() && s.work.Night()
	for _, a := range s.queued() {
		if a.runs(night) {
			return true
		}
	}
	return false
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
		if a.pending() {
			waiting++
		}
	}
	out := s.everywhereStatus()
	out["items"], out["waiting"], out["nightly"] = items, waiting, s.nightlyOn()
	helpers.WriteJSON(w, out)
	return nil
}

// handleEverywhereAsk queues videos (a film, a series' episodes), or every one in the library that needs it, to be
// made to play everywhere.
func (s *server) handleEverywhereAsk(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Paths []string
		All   bool
	}
	if err := helpers.ReadJSON(r, &req); err != nil {
		return err
	}
	var paths []string
	if req.All {
		for _, it := range s.library() {
			if !it.Dir && media.Kind(it.Path) != "" && media.IsVideo(it.Name) && !media.IsSample(it.Name, it.Size) {
				paths = append(paths, it.Path)
			}
		}
	} else {
		for _, raw := range req.Paths {
			p, err := safePath(raw)
			if err != nil || media.Kind(p) == "" {
				return errBadPath
			}
			paths = append(paths, p)
		}
	}
	// The formats are read first, outside the lock: reading them can take a while.
	sizes := map[string]int64{}
	for _, p := range paths {
		st, err := s.root.Stat(p)
		if err == nil && playable.Repackageable(s.formatFor(r.Context(), p, st).plays()) {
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
		kickJobs()
	}
	helpers.WriteJSON(w, map[string]any{"queued": queued, "pending": pending, "bytes": bytes})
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
		if it.Dir || media.Kind(it.Path) == "" || !media.IsVideo(it.Name) || media.IsSample(it.Name, it.Size) || q[it.Path] != "" {
			continue
		}
		st, err := s.root.Stat(it.Path)
		if err == nil && playable.Repackageable(s.formatFor(ctx, it.Path, st).plays()) {
			add = append(add, it.Path)
		}
	}
	if len(add) == 0 {
		return
	}
	s.changeQueue(func(m map[string]asked) {
		for _, p := range add {
			if m[p] == "" {
				m[p] = askedNightly
			}
		}
	})
}

// handleNightlySet switches nightly conversions on or off; off, what's waiting is left for when it's on again.
func (s *server) handleNightlySet(w http.ResponseWriter, r *http.Request) error {
	var req struct{ On bool }
	if err := helpers.ReadJSON(r, &req); err != nil {
		return err
	}
	if err := helpers.WriteJSONFile(filepath.Join(s.cfg.state, everywhereNightlyFile), everywhereNightly{On: req.On}, 0o644); err != nil {
		return err
	}
	if req.On {
		go s.queueNightly(s.life)
	}
	helpers.WriteJSON(w, map[string]bool{"on": req.On})
	return nil
}
