package main

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"vault/media"
	"vault/workload"

	"vault/helpers"
	"vault/playable"
)

// Writing a video again beside itself and swapping it in, as V-alt does to make a film play everywhere, to get it
// ready for a TV, to put subtitles inside, and with a copy the Mac helper made. What plays where, and the ffmpeg
// recipe, are package playable's; this is the part that runs on the NAS: room on the drive, ffmpeg run gently (and
// overnight stepping aside whenever the Pi or the drive is wanted), and the checked copy put in the original's place.

// probe reads a video with ffprobe, gently.
func probe(ctx context.Context, file string) (playable.Probe, error) {
	return playable.Read(ctx, workload.Command(workload.Idle, "ffprobe"), file)
}

// roomFor says whether the drive holding dir has room for a copy of size bytes, keeping freeMargin free.
func roomFor(dir string, size int64) bool {
	var st syscall.Statfs_t
	if syscall.Statfs(dir, &st) != nil {
		return true // can't tell: the copy itself will fail if it doesn't fit
	}
	return int64(st.Bavail)*int64(st.Bsize) >= size+freeMargin
}

// rewriteTemp is where a copy of src is written before it's checked: beside it, hidden, ending in suffix.
func rewriteTemp(src, suffix string) string {
	return filepath.Join(filepath.Dir(src), "."+filepath.Base(src)+suffix)
}

// ffmpegRun is how ffmpeg is run for a rewrite.
type ffmpegRun struct {
	src      string          // the video it reads, to watch and to say how far it's got
	yield    bool            // overnight: as gently as can be, stepping aside (errYield) whenever the Pi is wanted
	started  func(pid int)   // told ffmpeg's process, so a pause can be shown as one
	line     func(string)    // each line ffmpeg writes to stdout (its -progress pipe:1 reports)
	readFrac func(f float64) // every 2 seconds, how far through src ffmpeg is reading, 0 to 1
}

// runFFmpeg runs ffmpeg with these arguments. Overnight it takes only what nothing else wants; with someone waiting,
// a fair share. It returns errYield if it stepped aside, or ffmpeg's error with the end of what it said.
func (s *server) runFFmpeg(ctx context.Context, args []string, r ffmpegRun) error {
	cmd := workload.Command(workload.Background, append([]string{"ffmpeg"}, args...)...)
	if r.yield {
		cmd = workload.Command(workload.Idle, append([]string{"ffmpeg"}, args...)...)
	}
	job, stop := context.WithCancel(ctx)
	defer stop()
	c := exec.CommandContext(job, cmd[0], cmd[1:]...)
	var errOut bytes.Buffer
	c.Stderr = &errOut
	out, err := c.StdoutPipe()
	if err != nil {
		return fmt.Errorf("ffmpeg didn't start: %w", err)
	}
	if err := c.Start(); err != nil {
		return fmt.Errorf("ffmpeg didn't start: %w", err)
	}
	if r.started != nil {
		r.started(c.Process.Pid)
	}
	yielded := make(chan bool, 1)
	if r.yield {
		go func() { yielded <- s.watchMux(job, c.Process.Pid, r.src, stop) }()
	} else {
		yielded <- false
	}
	if r.readFrac != nil {
		if info, err := os.Stat(r.src); err == nil && info.Size() > 0 {
			go func() {
				for job.Err() == nil {
					if pos := readPos(c.Process.Pid, r.src); pos > 0 {
						r.readFrac(float64(pos) / float64(info.Size()))
					}
					select {
					case <-job.Done():
					case <-time.After(2 * time.Second):
					}
				}
			}()
		}
	}
	sc := bufio.NewScanner(out)
	for sc.Scan() {
		if r.line != nil {
			r.line(sc.Text())
		}
	}
	err = c.Wait()
	stop()
	if <-yielded {
		return errYield
	}
	if err != nil {
		return fmt.Errorf("ffmpeg: %v %s", err, helpers.Tail(strings.TrimSpace(errOut.String()), 300))
	}
	return nil
}

// A rewrite is one video being written again beside itself: the copy (from ffmpeg, or uploaded by the Mac helper) is
// written to a hidden file next to the film, checked against the film as it was, and only then swapped in, if the
// film hasn't changed meanwhile. Nothing is left behind: the copy goes when the rewrite is closed, and copies a power
// cut left are swept at start. Every way V-alt rewrites a film (making it play everywhere, putting subtitles in,
// taking the Mac's copy) goes through it.
type rewrite struct {
	s      *server
	p      string         // the film, from the drive's top
	src    string         // the film on disk
	info   os.FileInfo    // the film as it was when the rewrite began
	before playable.Probe // what it held then
	tmp    string         // the copy, beside it
}

// Copies being written beside their films, by kind; any found at start were cut short.
const (
	convertTemp = ".vault-convert"
	muxTemp     = ".vault-subs"
	macPart     = ".mac-part.mp4" // read as an MP4
)

var rewriteTemps = []string{convertTemp, muxTemp, macPart, phonePart, phoneDone}

var (
	errRewriteGone       = httpError{Code: http.StatusConflict, Msg: "The film isn't there any more."}
	errRewriteUnreadable = httpError{Code: http.StatusConflict, Msg: "The NAS couldn't read the film."}
	errRewriteChanged    = httpError{Code: http.StatusConflict, Msg: "The film changed while it was being rewritten, so it was left as it is."}
)

// startRewrite begins rewriting p into a copy named with temp (one of rewriteTemps). need is how big the copy may
// be (0: as big as the film); without room for it and the drive's margin, it refuses with errNoRoom. Close it when
// done.
func (s *server) startRewrite(ctx context.Context, p, temp string, need int64) (*rewrite, error) {
	src := filepath.Join(s.cfg.root, p)
	info, err := os.Stat(src)
	if err != nil {
		return nil, errRewriteGone
	}
	if need <= 0 {
		need = info.Size()
	}
	if !roomFor(filepath.Dir(src), need) {
		return nil, errNoRoom
	}
	before, err := probe(ctx, src)
	if err != nil {
		return nil, errRewriteUnreadable
	}
	return &rewrite{s: s, p: p, src: src, info: info, before: before, tmp: rewriteTemp(src, temp)}, nil
}

// Close removes the copy, if it wasn't swapped in.
func (rw *rewrite) Close() { _ = os.Remove(rw.tmp) }

// ffmpeg writes the copy with ffmpeg, its output being rw.tmp.
func (rw *rewrite) ffmpeg(ctx context.Context, args []string, run ffmpegRun) error {
	run.src = rw.src
	return rw.s.runFFmpeg(ctx, args, run)
}

// receive writes the copy from an upload of length bytes (-1 when not said); a short one is refused.
func (rw *rewrite) receive(body io.Reader, length int64) error {
	out, err := os.OpenFile(rw.tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	n, err := io.Copy(out, body)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil || length > 0 && n != length {
		return httpError{Code: http.StatusBadRequest, Msg: "The copy didn't arrive whole."}
	}
	return nil
}

// check reads the copy and asks ok whether it's right, given the film as it was and the copy; ok says what's
// wrong, or "".
func (rw *rewrite) check(ctx context.Context, ok func(before, after playable.Probe) string) string {
	after, err := probe(ctx, rw.tmp)
	if err != nil {
		return "The copy couldn't be read."
	}
	return ok(rw.before, after)
}

// replace puts the checked copy where the film is, under the same name.
func (rw *rewrite) replace() error {
	if !unchanged(rw.src, rw.info) {
		return errRewriteChanged
	}
	return settle(rw.tmp, rw.src, rw.info)
}

// replaceAsMP4 makes the checked copy the film, as an MP4: the original goes to the Trash (back for keep days), and
// stars, progress, shares and links follow the new name. It says the film's new path.
func (rw *rewrite) replaceAsMP4(keep int) (string, error) {
	s, p := rw.s, rw.p
	if !unchanged(rw.src, rw.info) {
		return "", errRewriteChanged
	}
	np := strings.TrimSuffix(p, path.Ext(p)) + ".mp4"
	if np != p {
		if _, err := s.root.Stat(np); err == nil {
			return "", httpError{Code: http.StatusConflict, Msg: "A file with its new name is there already."}
		}
	}
	s.mu.Lock()
	_, err := s.trashKeepLocked(p, keep)
	s.mu.Unlock()
	if err != nil {
		return "", err
	}
	if err := settle(rw.tmp, filepath.Join(s.cfg.root, np), rw.info); err != nil {
		return "", httpError{Code: http.StatusConflict, Msg: "The copy couldn't be put in place."}
	}
	// The film is the same, under its new name: stars, how far people got, shares and links go with it.
	s.mu.Lock()
	s.moved([]move{{p, np}})
	s.mu.Unlock()
	s.changed()
	return np, nil
}

// removeRewriteLeftovers deletes copies a power cut or freeze left half-written beside films.
func (s *server) removeRewriteLeftovers() {
	for dir := range media.Dirs {
		_ = fs.WalkDir(s.root.FS(), dir, func(p string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() && strings.HasPrefix(d.Name(), ".") && slices.ContainsFunc(rewriteTemps, func(t string) bool { return strings.HasSuffix(d.Name(), t) }) {
				log.Printf("removing a half-written copy: %s", p)
				_ = s.root.Remove(p)
			}
			return nil
		})
	}
}

// unchanged says whether the video at src is still the one a copy was made from (same size and time).
func unchanged(src string, info os.FileInfo) bool {
	cur, err := os.Stat(src)
	return err == nil && cur.Size() == info.Size() && cur.ModTime().Equal(info.ModTime())
}

// settle puts a checked copy at dst, with the original's permissions and time, so it keeps its place among the
// newest titles.
func settle(tmp, dst string, info os.FileInfo) error {
	_ = os.Chmod(tmp, info.Mode().Perm())
	if err := os.Rename(tmp, dst); err != nil {
		return err
	}
	_ = os.Chtimes(dst, info.ModTime(), info.ModTime())
	return nil
}

// errNoRoom is said when a copy wouldn't fit on the drive.
var errNoRoom = httpError{Code: http.StatusConflict, Msg: "There isn't enough free space on the drive for the copy."}
