package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"vault/lang"
	"vault/workload"

	"vault/helpers"
	"vault/media"
	"vault/nas"
	"vault/playable"
)

// Subtitles inside the films: a film's subtitle files are copied into the video file itself as tracks named
// "<language> V-alt" (say "en V-alt"), so every player has them, VLC on a phone or the TV included, which can't be handed
// subtitles separately. Nothing is re-encoded: the picture and sound are copied as they are, so it's mostly disk work.
// One file at a time, as the lowest of priorities, only while the Pi is cool, calm and well powered, the drive is
// awake, and nobody is playing anything; it steps aside the moment that changes and picks up again later. Each is
// written beside the original, checked, and only then put in its place. The subtitle files stay, for Vault's own player.

const (
	muxFile     = "mux.json"
	muxEvery    = 10 * time.Minute
	muxRetry    = 24 * time.Hour
	muxMaxTries = 3
	muxSuffix   = " V-alt"      // what our tracks are called after their language, and how they're known again
	muxRescan   = 6 * time.Hour // with nothing new on the drive, how often to look again anyway (for retries)
)

// The steps muxNext can end on.
type muxStep int

const (
	muxNothing muxStep = iota // nothing left to do
	muxDid                    // did one, done or failed
	muxYielded                // stepped aside for someone, to be done later
)

var errYield = errors.New("stepped aside")

// What happened to each video: the subtitles it was given (to notice new ones), or why it couldn't be done.
type muxRecord struct {
	Subs  string `json:"subs"`
	At    int64  `json:"at"`
	Error string `json:"error,omitempty"`
	Tries int    `json:"tries,omitempty"`
}

// muxKick wakes the background jobs at once: something was just asked for (a film to play everywhere), so it
// needn't wait for the next round.
var muxKick = make(chan struct{}, 1)

func kickJobs() {
	select {
	case muxKick <- struct{}{}:
	default:
	}
}

func (s *server) muxLoop(ctx context.Context) {
	// Nothing is converting at start: a conversion cut short (Vault restarting) leaves no "converting" behind.
	_ = os.Remove(filepath.Join(s.cfg.state, everywhereNowFile))
	s.removeRewriteLeftovers()
	s.removeRestoreLeftovers()
	t := time.NewTicker(muxEvery)
	defer t.Stop()
	var idleGen uint64
	var idleAt time.Time
	// The first look comes a minute after starting (time to settle), not a whole round later: Vault restarting
	// (an update) mustn't keep putting off what's waiting.
	first := time.After(time.Minute)
	for {
		// Something asked to be converted (by hand, or nightly at night) is looked at every 30 seconds, so it
		// starts as soon as the drive is cool enough and nobody needs the NAS, not at the next 10-minute round.
		var soon <-chan time.Time
		if s.everywhereReady() {
			soon = time.After(30 * time.Second)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-first:
		case <-soon:
		case <-muxKick:
		}
		// Nothing changed since it last found nothing to do: the drive isn't even looked at, so it can sleep.
		gen := s.gen.Load()
		if gen == idleGen && time.Since(idleAt) < muxRescan && !s.everywhereWaiting() {
			continue
		}
		// One at a time while it stays quiet; the next round picks up the rest.
		for ctx.Err() == nil && s.work.Quiet() {
			// What the owner asked to play everywhere goes first, then the nightly conversions.
			s.queueNightly(ctx)
			if s.everywhereNext(ctx) {
				continue
			}
			// Then scrubbing frames for films that don't have them yet.
			if s.trickNext(ctx) {
				continue
			}
			if step := s.muxNext(ctx); step != muxDid {
				// Nothing to put inside: subtitles already inside are pulled out instead, ready to play.
				if step == muxNothing && s.warmInside(ctx) {
					continue
				}
				if step == muxNothing {
					idleGen, idleAt = gen, time.Now()
				}
				break
			}
		}
	}
}

// driveTempIn is the drive's temperature as the health check in a state folder (the owner's, for a person's
// V-alt) last read it, if that was in the last 20 minutes.
func driveTempIn(dir string) (int, bool) {
	h, at, ok := nas.LoadStatus(dir)
	if !ok || time.Since(at) > 20*time.Minute || h.Drive.TempC == nil {
		return 0, false
	}
	return *h.Drive.TempC, true
}

func (s *server) loadMux() map[string]muxRecord {
	out := map[string]muxRecord{}
	helpers.ReadJSONFile(filepath.Join(s.cfg.state, muxFile), &out)
	return out
}

func (s *server) saveMux(m map[string]muxRecord) {
	_ = helpers.WriteJSONFile(filepath.Join(s.cfg.state, muxFile), m, 0o600)
}

// muxable are the subtitle files that can go inside a video: text ones.
func muxable(subs []subtitle) []subtitle {
	return slices.DeleteFunc(slices.Clone(subs), func(x subtitle) bool { return !subtitleExts[strings.ToLower(path.Ext(x.Path))] })
}

// subsKey sums up a video's subtitle files, so new or changed ones are noticed.
func (s *server) subsKey(subs []subtitle) string {
	var parts []string
	for _, x := range subs {
		if st, err := s.root.Stat(x.Path); err == nil {
			parts = append(parts, fmt.Sprintf("%s:%d", x.Path, st.Size()))
		}
	}
	sort.Strings(parts)
	return strings.Join(parts, "|")
}

// muxNext puts subtitles into the next film or episode that needs them.
func (s *server) muxNext(ctx context.Context) muxStep {
	records := s.loadMux()
	now := time.Now()
	for _, it := range s.library() {
		if it.Kind != "video" || media.Kind(it.Path) == "" || now.Sub(time.Unix(it.MTime, 0)) < 10*time.Minute {
			continue
		}
		subs := muxable(subtitlesFor(s.root, it.Path))
		if len(subs) == 0 {
			continue
		}
		// A file that already carries subtitles in the first language (from the release, or put there before) needs no rewriting:
		// that's gigabytes of drive work for nothing.
		if st, err := s.root.Stat(it.Path); err == nil && hasInside(s.formatFor(ctx, it.Path, st), preferredLang()) {
			if rec, seen := records[it.Path]; !seen || rec.Error != "" {
				continue
			}
		}
		key := s.subsKey(subs)
		rec, seen := records[it.Path]
		if seen && rec.Subs == key && rec.Error == "" {
			continue // done, with these subtitles
		}
		if seen && rec.Subs == key && (rec.Tries >= muxMaxTries || now.Sub(time.Unix(rec.At, 0)) < muxRetry) {
			continue // failed lately, or too often
		}
		release, ok := s.work.Take(ctx)
		if !ok {
			return muxYielded
		}
		err := s.mux(ctx, it.Path, subs)
		release()
		if ctx.Err() != nil || errors.Is(err, errYield) {
			return muxYielded
		}
		r := muxRecord{Subs: key, At: now.Unix()}
		if err != nil {
			log.Printf("subtitles into %s: %v", it.Path, err)
			r.Error = err.Error()
			if rec.Subs == key {
				r.Tries = rec.Tries + 1
			} else {
				r.Tries = 1
			}
		}
		records[it.Path] = r
		s.saveMux(records)
		if err == nil {
			s.changed()
		}
		return muxDid
	}
	return muxNothing
}

// watchMux keeps an eye on a running mux and stops it, saying so, when the Pi stops being quiet: it got hot, busy or
// short on power, someone started playing something here, or something else (the TV, another person's Vault) is
// reading the drive: whatever the drive reads beyond what ffmpeg itself does.
func (s *server) watchMux(ctx context.Context, pid int, src string, stop func()) bool {
	part := workload.PartitionOf(src)
	others := 0
	lastDisk, lastOwn := diskReadBytes(part), procReadBytes(pid)
	for {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(5 * time.Second):
		}
		disk, own := diskReadBytes(part), procReadBytes(pid)
		if disk-lastDisk > own-lastOwn+15<<20 { // more than 3 MB/s besides ffmpeg's own
			others++
		} else {
			others = 0
		}
		lastDisk, lastOwn = disk, own
		if why := s.work.PauseReason(others >= 2); why != "" {
			log.Printf("%s: pausing (%s)", filepath.Base(src), why)
			// Paused, not lost: the job is frozen where it is and carries on once what paused it has passed, unless
			// that takes longer than maxPause, when it gives up (and starts again another night).
			if !s.pauseUntilQuiet(ctx, pid, why) {
				stop()
				return true
			}
			log.Printf("%s: carrying on", filepath.Base(src))
			others = 0
			lastDisk, lastOwn = diskReadBytes(part), procReadBytes(pid)
		}
	}
}

// maxPause is how long a paused job waits for quiet before giving up; pauseEvery, how often it looks.
const maxPause = 3 * time.Hour

var pauseEvery = 30 * time.Second

// pauseUntilQuiet freezes a job (SIGSTOP) and wakes it (SIGCONT) once what paused it has passed: for heat, the drive
// back at workload.StartDriveMax or cooler; for anything else, that thing over (workload.MayResume). It
// says whether it woke it, or gave up waiting.
func (s *server) pauseUntilQuiet(ctx context.Context, pid int, why string) bool {
	if syscall.Kill(pid, syscall.SIGSTOP) != nil {
		return false
	}
	s.convPaused(pid, why)
	defer s.convPaused(pid, "")
	since := time.Now()
	for {
		select {
		case <-ctx.Done():
			_ = syscall.Kill(pid, syscall.SIGCONT)
			return false
		case <-time.After(pauseEvery):
		}
		if time.Since(since) > maxPause {
			_ = syscall.Kill(pid, syscall.SIGCONT)
			return false
		}
		if s.work.MayResume(why) {
			return syscall.Kill(pid, syscall.SIGCONT) == nil
		}
	}
}

func diskReadBytes(part string) int64 {
	r, _, _ := workload.DiskStats(part)
	return r
}

func procReadBytes(pid int) int64 {
	b, _ := os.ReadFile(fmt.Sprintf("/proc/%d/io", pid))
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "read_bytes: "); ok {
			n, _ := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
			return n
		}
	}
	return 0
}

// mux writes the video again with its subtitles inside, beside it, and swaps it in once it checks out.
func (s *server) mux(ctx context.Context, p string, subs []subtitle) error {
	ext := strings.ToLower(path.Ext(p))
	mp4 := ext == ".mp4" || ext == ".m4v" || ext == ".mov"
	if !mp4 && ext != ".mkv" {
		return fmt.Errorf("only MKV and MP4 files take subtitles inside")
	}
	rw, err := s.startRewrite(ctx, p, muxTemp, 0)
	if err != nil {
		return err
	}
	defer rw.Close()
	src, before := rw.src, rw.before
	// Everything the file has, except subtitles we put in before, which these replace.
	// Read no faster than a few times playing speed, so the drive is never flat out for long.
	args := []string{"-nostdin", "-v", "error", "-readrate", "6", "-i", src}
	for _, x := range subs {
		args = append(args, "-i", filepath.Join(s.cfg.root, x.Path))
	}
	args = append(args, "-map", "0")
	kept := 0
	for _, st := range before.Streams {
		if st.CodecType != "subtitle" {
			continue
		}
		if strings.Contains(st.Title(), muxSuffix) {
			args = append(args, "-map", fmt.Sprintf("-0:%d", st.Index))
		} else {
			kept++
		}
	}
	used := map[string]bool{}
	for i, x := range subs {
		args = append(args, "-map", strconv.Itoa(i+1))
		title := x.Lang + muxSuffix
		if x.HI {
			title += " (SDH)"
		}
		for n := 2; used[title]; n++ {
			title = fmt.Sprintf("%s%s %d", x.Lang, muxSuffix, n)
		}
		used[title] = true
		at := fmt.Sprintf("-metadata:s:s:%d", kept+i)
		args = append(args, at, "title="+title, at, "handler_name="+title)
		if l := lang.Code3(x.Lang); l != "" {
			args = append(args, at, "language="+l)
		}
	}
	// Everything is copied as it is; only the new subtitles are written in the format the file takes.
	args = append(args, "-c", "copy")
	subCodec := "srt"
	if mp4 {
		subCodec = "mov_text"
	}
	for i := range subs {
		args = append(args, fmt.Sprintf("-c:s:%d", kept+i), subCodec)
	}
	if mp4 {
		args = append(args, "-movflags", "+faststart", "-f", "mp4")
	} else {
		args = append(args, "-f", "matroska")
	}
	args = append(args, "-y", rw.tmp)
	if err := rw.ffmpeg(ctx, args, ffmpegRun{yield: true}); err != nil {
		return err
	}
	// Checked before it takes the original's place: as long, about as big, with the subtitles in.
	if why := rw.check(ctx, func(before, after playable.Probe) string {
		out, err := os.Stat(rw.tmp)
		if err != nil {
			return err.Error()
		}
		ours := 0
		for _, st := range after.Streams {
			if st.CodecType == "subtitle" && strings.Contains(st.Title(), muxSuffix) {
				ours++
			}
		}
		why := playable.SameFilm(before, after, before.Count("audio"))
		if why != "" || out.Size() < rw.info.Size()*95/100 || ours != len(subs) {
			return fmt.Sprintf("%s %.0fs vs %.0fs, %d of %d subtitles", why, after.Seconds(), before.Seconds(), ours, len(subs))
		}
		return ""
	}); why != "" {
		return fmt.Errorf("the new file didn't check out (%s)", why)
	}
	if err := rw.replace(); err != nil {
		return err
	}
	log.Printf("subtitles into %s: %d %s", p, len(subs), map[bool]string{true: "track", false: "tracks"}[len(subs) == 1])
	return nil
}
