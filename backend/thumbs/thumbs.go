// Package thumbs makes and keeps previews of photos and videos, and reads what photos say about themselves (when
// and how they were taken), for the Gallery and Files.
package thumbs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"vault/workload"

	"vault/helpers"
	"vault/media"
)

const (
	SizeSmall = 420  // grid tiles
	SizeLarge = 1500 // the full-screen viewer
	maxPixels = 120_000_000
)

type Thumbnailer struct {
	root       *os.Root
	sem        chan struct{} // one at a time: this board has little CPU to spare
	Foreground atomic.Int64
	mu         sync.Mutex
	active     map[string]chan struct{}
	failed     map[string]bool // previews that couldn't be made, by file version: not tried again until the file changes
	hasTools   bool
	hasFFmpeg  bool
	hasPDF     bool // pdftoppm (poppler), for a PDF's first page
}

func New(root *os.Root) *Thumbnailer {
	_, err1 := exec.LookPath("djpeg")
	_, err2 := exec.LookPath("cjpeg")
	_, err3 := exec.LookPath("jpegtran")
	t := &Thumbnailer{root: root, sem: make(chan struct{}, 1), active: map[string]chan struct{}{}, failed: map[string]bool{},
		hasTools: err1 == nil && err2 == nil && err3 == nil}
	if _, err := exec.LookPath("ffmpeg"); err == nil {
		t.hasFFmpeg = true
	}
	if _, err := exec.LookPath("pdftoppm"); err == nil {
		t.hasPDF = true
	}
	return t
}

// can says whether a preview can be made: photos always, video when ffmpeg is installed, a PDF's first page when
// pdftoppm is.
func (t *Thumbnailer) Can(name string) bool {
	return Thumbable(name) || (t.hasFFmpeg && media.IsVideo(name)) || (t.hasPDF && isPDF(name))
}

// viaFFmpeg takes one frame a couple of seconds into a clip, or minutes into a film, past the black opening and
// studio logos; failing that, the first frame. The file is passed as an
// open handle rather than a path, so ffmpeg reads exactly the file that was checked.
func (t *Thumbnailer) viaFFmpeg(ctx context.Context, src *os.File, out io.Writer, size int) error {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	vf := fmt.Sprintf("scale='if(gt(iw,ih),-2,%d)':'if(gt(iw,ih),%d,-2)'", size, size)
	times := []string{"2", "0"}
	if st, err := src.Stat(); err == nil && st.Size() > 400<<20 {
		times = []string{"600", "120", "2", "0"}
	}
	for _, at := range times {
		var buf bytes.Buffer
		// One core, keyframes only (the frame after a fast seek is one), and last in line for the processor and the
		// drive: a preview is never worth slowing down anything else on a Pi.
		cmd := workload.Command(workload.Idle, "ffmpeg", "-nostdin", "-v", "error", "-threads", "1", "-skip_frame", "nokey", "-ss", at, "-i", "/dev/fd/3",
			"-frames:v", "1", "-an", "-sn", "-dn", "-vf", vf, "-q:v", "5", "-f", "mjpeg", "pipe:1")
		c := exec.CommandContext(ctx, cmd[0], cmd[1:]...)
		c.ExtraFiles = []*os.File{src}
		c.Stdout = &buf
		if err := c.Run(); err == nil && buf.Len() > 0 {
			_, err = out.Write(buf.Bytes())
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return errors.New("no frame")
}

// frame is one small picture from a video at a given second, for the player's scene timeline. Made the first time
// it's asked for, one at a time like every preview, and kept with them.
func (t *Thumbnailer) Frame(ctx context.Context, p string, st fs.FileInfo, at int) (string, error) {
	sum := sha256.Sum256(fmt.Appendf(nil, "frame|%s|%d|%d|%d", p, st.Size(), st.ModTime().UnixNano(), at))
	key := hex.EncodeToString(sum[:])
	dir := helpers.ThumbDir + "/" + key[:2]
	cache := dir + "/" + key + ".jpg"
	if _, err := t.root.Stat(cache); err == nil {
		return cache, nil
	}
	if !t.hasFFmpeg {
		return "", ErrNoPreview
	}
	select {
	case t.sem <- struct{}{}:
		defer func() { <-t.sem }()
	case <-ctx.Done():
		return "", ctx.Err()
	}
	if _, err := t.root.Stat(cache); err == nil {
		return cache, nil
	}
	if err := t.root.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	src, err := helpers.OpenRead(t.root, p)
	if err != nil {
		return "", err
	}
	defer src.Close()
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	var buf bytes.Buffer
	// Someone is scrubbing and waiting: a fair share of the drive, not the idle one a film playing from it would starve.
	cmd := workload.Command(workload.ForSomeone, "ffmpeg", "-nostdin", "-v", "error", "-threads", "1", "-skip_frame", "nokey", "-ss", fmt.Sprint(at), "-i", "/dev/fd/3",
		"-frames:v", "1", "-an", "-sn", "-dn", "-vf", "scale=256:-2", "-q:v", "6", "-f", "mjpeg", "pipe:1")
	c := exec.CommandContext(ctx, cmd[0], cmd[1:]...)
	c.ExtraFiles = []*os.File{src}
	c.Stdout = &buf
	if err := c.Run(); err != nil || buf.Len() == 0 {
		return "", ErrNoPreview
	}
	tmp := helpers.TmpDir + "/" + helpers.RandomID()
	if err := t.root.WriteFile(tmp, buf.Bytes(), 0o644); err != nil {
		return "", err
	}
	return cache, t.root.Rename(tmp, cache)
}

func Thumbable(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".jpg", ".jpeg", ".png", ".gif":
		return true
	}
	return false
}

// get returns the cached thumbnail's path inside the root, making it if needed.
func (t *Thumbnailer) Get(ctx context.Context, p string, st fs.FileInfo, size int) (string, error) {
	sum := sha256.Sum256(fmt.Appendf(nil, "%s|%s|%d|%d|%d", Version(p), p, st.Size(), st.ModTime().UnixNano(), size))
	key := hex.EncodeToString(sum[:])
	dir := helpers.ThumbDir + "/" + key[:2]
	cache := dir + "/" + key + ".jpg"
	for {
		if _, err := t.root.Stat(cache); err == nil {
			return cache, nil
		}
		t.mu.Lock()
		if t.failed[key] {
			t.mu.Unlock()
			return "", ErrNoPreview
		}
		wait, busy := t.active[key]
		if !busy {
			done := make(chan struct{})
			t.active[key] = done
			t.mu.Unlock()
			err := t.generate(ctx, p, dir, cache, size)
			t.mu.Lock()
			delete(t.active, key)
			if errors.Is(err, ErrNoPreview) && ctx.Err() == nil {
				helpers.Cap(t.failed, 5000)
				t.failed[key] = true
			}
			t.mu.Unlock()
			close(done)
			if err != nil {
				return "", err
			}
			return cache, nil
		}
		t.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
}

func (t *Thumbnailer) generate(ctx context.Context, p, dir, cache string, size int) error {
	select {
	case t.sem <- struct{}{}:
		defer func() { <-t.sem }()
	case <-ctx.Done():
		return ctx.Err()
	}
	if err := t.root.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	src, err := helpers.OpenRead(t.root, p)
	if err != nil {
		return err
	}
	defer src.Close()
	tmp := helpers.TmpDir + "/" + helpers.RandomID()
	out, err := helpers.OpenFile(t.root, tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer t.root.Remove(tmp)

	if isPDF(p) {
		if !t.hasPDF {
			out.Close()
			return ErrNoPreview
		}
		err = t.viaPDF(ctx, filepath.Join(t.root.Name(), p), out, size)
	} else if media.IsVideo(p) {
		if !t.hasFFmpeg {
			out.Close()
			return ErrNoPreview
		}
		err = t.viaFFmpeg(ctx, src, out, size)
	} else {
		var cfg image.Config
		var format string
		cfg, format, err = image.DecodeConfig(src)
		if err == nil && cfg.Width*cfg.Height > maxPixels {
			err = ErrNoPreview
		}
		if err != nil {
			out.Close()
			return ErrNoPreview
		}
		if _, err = src.Seek(0, io.SeekStart); err == nil {
			if format == "jpeg" && t.hasTools {
				err = t.viaTools(ctx, src, out, cfg, size)
			} else {
				err = viaStdlib(src, out, size)
			}
		}
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrNoPreview
	}
	return t.root.Rename(tmp, cache)
}

func isPDF(name string) bool { return strings.EqualFold(path.Ext(name), ".pdf") }

// viaPDF draws a PDF's first page as a JPEG, its longer side size pixels, with poppler's pdftoppm.
func (t *Thumbnailer) viaPDF(ctx context.Context, file string, out io.Writer, size int) error {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, "nice", "-n", "10", "ionice", "-c", "2", "-n", "7", "pdftoppm", "-f", "1", "-l", "1", "-singlefile", "-jpeg", "-jpegopt", "quality=82",
		"-scale-to", strconv.Itoa(size), file)
	c.Stdout = out
	return c.Run()
}

// viaTools uses libjpeg-turbo, which decodes at 1/8 scale directly and takes a fraction of the time and memory.
func (t *Thumbnailer) viaTools(ctx context.Context, src *os.File, out io.Writer, cfg image.Config, size int) error {
	head := make([]byte, 128<<10)
	n, _ := io.ReadFull(src, head)
	rotate := orientationArgs(ExifOrientation(head[:n]))
	if _, err := src.Seek(0, io.SeekStart); err != nil {
		return err
	}
	short := min(cfg.Width, cfg.Height)
	scale := 1
	for scale < 8 && short/(scale*2) >= size {
		scale *= 2
	}
	stages := [][]string{
		workload.Command(workload.Idle, "djpeg", "-scale", fmt.Sprintf("1/%d", scale), "-dct", "fast"),
		workload.Command(workload.Idle, "cjpeg", "-quality", "78"),
	}
	if rotate != nil {
		stages = append(stages, workload.Command(workload.Idle, append([]string{"jpegtran", "-copy", "none"}, rotate...)...))
	}
	var cmds []*exec.Cmd
	var prev io.Reader = src
	for _, a := range stages {
		c := exec.CommandContext(ctx, a[0], a[1:]...)
		c.Stdin = prev
		if len(cmds) < len(stages)-1 {
			pipe, err := c.StdoutPipe()
			if err != nil {
				return err
			}
			prev = pipe
		} else {
			c.Stdout = out
		}
		cmds = append(cmds, c)
	}
	for _, c := range cmds {
		if err := c.Start(); err != nil {
			for _, started := range cmds {
				if started.Process != nil {
					_ = started.Process.Kill()
					_ = started.Wait()
				}
			}
			return err
		}
	}
	var first error
	for i := len(cmds) - 1; i >= 0; i-- {
		if err := cmds[i].Wait(); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// viaStdlib handles PNG and GIF. Their pixel count was checked before this is called.
func viaStdlib(src io.Reader, out io.Writer, size int) error {
	img, _, err := image.Decode(src)
	if err != nil {
		return err
	}
	b := img.Bounds()
	short := min(b.Dx(), b.Dy())
	step := max(short/size, 1)
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx()/step, b.Dy()/step))
	for y := range dst.Rect.Dy() {
		for x := range dst.Rect.Dx() {
			dst.Set(x, y, img.At(b.Min.X+x*step, b.Min.Y+y*step))
		}
	}
	return jpeg.Encode(out, dst, &jpeg.Options{Quality: 80})
}

func orientationArgs(o int) []string {
	switch o {
	case 2:
		return []string{"-flip", "horizontal"}
	case 3:
		return []string{"-rotate", "180"}
	case 4:
		return []string{"-flip", "vertical"}
	case 5:
		return []string{"-transpose"}
	case 6:
		return []string{"-rotate", "90"}
	case 7:
		return []string{"-transverse"}
	case 8:
		return []string{"-rotate", "270"}
	}
	return nil
}

// ExifOrientation reads the rotation tag from a JPEG's first bytes. Anything malformed counts as "not rotated".
func ExifOrientation(b []byte) int {
	if len(b) < 4 || b[0] != 0xFF || b[1] != 0xD8 {
		return 1
	}
	for i := 2; i+4 <= len(b) && b[i] == 0xFF; {
		marker, length := b[i+1], int(binary.BigEndian.Uint16(b[i+2:]))
		if marker == 0xDA || length < 2 {
			return 1
		}
		end := i + 2 + length
		if end > len(b) {
			end = len(b)
		}
		if marker == 0xE1 && i+10 <= end && bytes.Equal(b[i+4:i+10], []byte("Exif\x00\x00")) {
			return tiffOrientation(b[i+10 : end])
		}
		i += 2 + length
	}
	return 1
}

func tiffOrientation(t []byte) int {
	if len(t) < 8 {
		return 1
	}
	var order binary.ByteOrder
	switch string(t[:2]) {
	case "II":
		order = binary.LittleEndian
	case "MM":
		order = binary.BigEndian
	default:
		return 1
	}
	off := int(order.Uint32(t[4:]))
	if off < 0 || off+2 > len(t) {
		return 1
	}
	count := int(order.Uint16(t[off:]))
	for i := range count {
		e := off + 2 + i*12
		if e+12 > len(t) {
			return 1
		}
		if order.Uint16(t[e:]) == 0x0112 {
			if v := int(order.Uint16(t[e+8:])); v >= 1 && v <= 8 {
				return v
			}
			return 1
		}
	}
	return 1
}

// Version changes when the way previews are made changes, so old ones are redone. Only video
// previews changed (films used to show their black first seconds), so photos keep their cache.
func Version(p string) string {
	if media.IsVideo(p) {
		return "v2"
	}
	// v2: pictures made before they were turned upright by their camera's orientation are drawn again.
	return "v2p"
}

// ErrNoPreview: this file has no preview, and won't have one.
var ErrNoPreview = errors.New("No preview.")

// Failures is how many previews couldn't be made and won't be tried again until their file changes.
func (t *Thumbnailer) Failures() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.failed)
}
