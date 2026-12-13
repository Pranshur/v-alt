package thumbs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"math"
	"os/exec"
	"path/filepath"
	"strings"
	"vault/workload"

	"vault/helpers"
	"vault/playable"
)

// Trickplay: a film's frames every few seconds, small, tiled into a few sheets made once
// and kept. A player fetches them as it starts and shows the frame under the finger at once while scrubbing, from
// memory, rather than asking the NAS for each.

const (
	TrickEvery = 10  // seconds between frames
	TrickCols  = 10  // frames across a sheet
	TrickRows  = 10  // and down
	TrickW     = 240 // a frame's size on its sheet
	TrickH     = 135
)

// TrickMeta describes a film's sheets: frame n (from 0, at n×Interval seconds) is on sheet n/(Cols×Rows), at column
// n%Cols and row (n/Cols)%Rows.
type TrickMeta struct {
	Interval int `json:"interval"`
	Cols     int `json:"cols"`
	Rows     int `json:"rows"`
	W        int `json:"w"`
	H        int `json:"h"`
	Count    int `json:"count"`
	Sheets   int `json:"sheets"`
}

// trickDir is where a film's sheets are kept, by the film's name, size and date: a changed file gets new ones.
func trickDir(p string, st fs.FileInfo) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "trick|%d|%s|%d|%d", TrickW, p, st.Size(), st.ModTime().UnixNano()))
	key := hex.EncodeToString(sum[:])
	return helpers.ThumbDir + "/tp/" + key[:2] + "/" + key
}

// Trick says whether a film's sheets are made, and how they're laid out.
func (t *Thumbnailer) Trick(p string, st fs.FileInfo) (TrickMeta, bool) {
	var m TrickMeta
	b, err := t.root.ReadFile(trickDir(p, st) + "/meta.json")
	if err != nil || json.Unmarshal(b, &m) != nil || m.Sheets == 0 {
		return m, false
	}
	return m, true
}

// TrickSheet is the path, inside the root, of sheet n (from 1).
func (t *Thumbnailer) TrickSheet(p string, st fs.FileInfo, n int) string {
	return fmt.Sprintf("%s/s%d.jpg", trickDir(p, st), n)
}

// CanTrick says whether sheets can be made here at all.
func (t *Thumbnailer) CanTrick() bool { return t.hasFFmpeg }

// MakeTrick makes a film's sheets. Only key frames are decoded (a Pi can't decode every frame of a film in any useful
// time), read no faster than a few times playing speed so a film being watched from the same drive never stalls.
// gentle: overnight, at the lowest priority, the yield function watching the job and stopping it when the NAS is
// wanted (it returns true then); otherwise (someone has just started watching), a fair share.
func (t *Thumbnailer) MakeTrick(ctx context.Context, p string, st fs.FileInfo, gentle bool, watch func(pid int, stop func()) bool) (bool, error) {
	if !t.hasFFmpeg {
		return false, ErrNoPreview
	}
	if _, ok := t.Trick(p, st); ok {
		return false, nil
	}
	dir := trickDir(p, st)
	tmp := helpers.TmpDir + "/tp-" + helpers.RandomID()
	if err := t.root.MkdirAll(tmp, 0o755); err != nil {
		return false, err
	}
	defer t.root.RemoveAll(tmp)
	src := filepath.Join(t.root.Name(), p)
	dur := duration(ctx, src)
	if dur <= 0 {
		return false, ErrNoPreview
	}
	rate := "10"
	if gentle {
		rate = "6"
	}
	vf := fmt.Sprintf("fps=1/%d,scale=%d:%d:force_original_aspect_ratio=decrease,pad=%d:%d:(ow-iw)/2:(oh-ih)/2:black,tile=%dx%d",
		TrickEvery, TrickW, TrickH, TrickW, TrickH, TrickCols, TrickRows)
	args := []string{"ffmpeg", "-nostdin", "-v", "error", "-threads", "1", "-skip_frame", "nokey", "-readrate", rate, "-i", src,
		"-an", "-sn", "-dn", "-vf", vf, "-q:v", "5", "-f", "image2", filepath.Join(t.root.Name(), tmp, "s%d.jpg")}
	cmd := workload.Command(workload.Background, args...)
	if gentle {
		cmd = workload.Command(workload.Idle, args...)
	}
	job, stop := context.WithCancel(ctx)
	defer stop()
	c := exec.CommandContext(job, cmd[0], cmd[1:]...)
	if err := c.Start(); err != nil {
		return false, err
	}
	yielded := make(chan bool, 1)
	if watch != nil {
		go func() { yielded <- watch(c.Process.Pid, stop) }()
	} else {
		yielded <- false
	}
	err := c.Wait()
	stop()
	if <-yielded {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("trickplay: %w", err)
	}
	entries, _ := fs.ReadDir(t.root.FS(), tmp)
	sheets := 0
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "s") && strings.HasSuffix(e.Name(), ".jpg") {
			sheets++
		}
	}
	if sheets == 0 {
		return false, ErrNoPreview
	}
	per := TrickCols * TrickRows
	count := min(int(math.Ceil(dur/TrickEvery)), sheets*per)
	m := TrickMeta{Interval: TrickEvery, Cols: TrickCols, Rows: TrickRows, W: TrickW, H: TrickH, Count: count, Sheets: sheets}
	b, _ := json.Marshal(m)
	if err := t.root.WriteFile(tmp+"/meta.json", b, 0o644); err != nil {
		return false, err
	}
	if err := t.root.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return false, err
	}
	_ = t.root.RemoveAll(dir)
	return false, t.root.Rename(tmp, dir)
}

func duration(ctx context.Context, file string) float64 {
	p, _ := playable.Read(ctx, workload.Command(workload.Idle, "ffprobe"), file)
	return p.Seconds()
}
