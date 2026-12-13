package main

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"hash/fnv"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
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

// Subtitles inside a video, as text: the player draws them itself, so their size and colour are the viewer's
// choice on every device (a browser left to draw a file's own subtitles uses its own look, or can't read them at
// all). Each track is pulled out once, kept in the state folder, and served like a subtitle file. Pictures of
// subtitles (Blu-ray's PGS) aren't text, and stay in the file for players that read them.

type insideTrack struct {
	Index int
	Lang  string // as a two-letter code where known ("en"), "und" otherwise
	Label string
	HI    bool
}

// insideText lists a video's text subtitles, one per language and kind (the first of each), Vault's own tracks
// included: they're what was put in from files that may since have gone.
func insideText(ctx context.Context, file string) ([]insideTrack, error) {
	pr, err := probe(ctx, file)
	if err != nil {
		return nil, err
	}
	var out []insideTrack
	seen := map[string]bool{}
	for _, st := range pr.Streams {
		if st.CodecType != "subtitle" || !playable.TextSubtitle(st.CodecName) {
			continue
		}
		code, label := "und", "Subtitles"
		if c, name, ok := lang.Of(st.Tags["language"]); ok {
			code, label = c, name
		}
		title := strings.TrimSuffix(st.Title(), muxSuffix)
		hi := reHI.MatchString(title)
		if hi {
			label += " (SDH)"
		}
		key := code + strconv.FormatBool(hi)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, insideTrack{Index: st.Index, Lang: code, Label: label, HI: hi})
	}
	return out, nil
}

// insideTracks remembers each video's list for as long as the video is unchanged: reading it takes a moment.
func (s *server) insideTracks(ctx context.Context, p string, st fs.FileInfo) []insideTrack {
	key := fmt.Sprintf("%s|%d|%d", p, st.Size(), st.ModTime().Unix())
	if v, ok := s.inside.Load(key); ok {
		return v.([]insideTrack)
	}
	list, err := insideText(ctx, filepath.Join(s.cfg.root, p))
	if err != nil {
		return nil
	}
	s.inside.Store(key, list)
	return list
}

func (s *server) insideCache(p string, st fs.FileInfo, index int) string {
	return insideCacheFile(s.cfg.state, p, st, index)
}

// insideCacheFile is where a track pulled out of a video is kept; the share-link server reads it there too.
func insideCacheFile(state, p string, st fs.FileInfo, index int) string {
	h := sha1.Sum([]byte(fmt.Sprintf("%s|%d|%d|%d", p, st.Size(), st.ModTime().Unix(), index)))
	return filepath.Join(state, "subcache", hex.EncodeToString(h[:10])+".vtt")
}

// insidePulls keeps two asking for the same track from reading the whole file twice at once: one lock per track,
// from a fixed set, so it doesn't grow with every film ever played (two tracks may share one, and wait their turn).
var insidePulls [64]sync.Mutex

func insidePull(cache string) *sync.Mutex {
	h := fnv.New32a()
	_, _ = h.Write([]byte(cache))
	return &insidePulls[h.Sum32()%uint32(len(insidePulls))]
}

// insideVTT is one subtitle track out of a video, as WebVTT, from the cache or pulled out now. slow reads the file
// no faster than a few times playing speed, for the background, so the drive isn't flat out for long.
func (s *server) insideVTT(ctx context.Context, p string, index int, slow bool) ([]byte, error) {
	st, err := s.root.Stat(p)
	if err != nil {
		return nil, err
	}
	cache := s.insideCache(p, st, index)
	if b, err := os.ReadFile(cache); err == nil {
		return b, nil
	}
	m := insidePull(cache)
	m.Lock()
	defer m.Unlock()
	if b, err := os.ReadFile(cache); err == nil {
		return b, nil
	}
	args := []string{"ffmpeg", "-nostdin", "-v", "error"}
	if slow {
		args = append(args, "-readrate", "6")
	}
	args = append(args, "-i", filepath.Join(s.cfg.root, p), "-map", fmt.Sprintf("0:%d", index), "-f", "webvtt", "-")
	cmd := workload.Command(workload.Idle, args...)
	b, err := exec.CommandContext(ctx, cmd[0], cmd[1:]...).Output()
	if err != nil {
		return nil, fmt.Errorf("couldn't read the subtitles inside the video: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(cache), 0o755); err == nil {
		_ = helpers.WriteFileAtomic(cache, b, 0o644)
	}
	return b, nil
}

// warmInside pulls out, in the background, the first text subtitle track (English first) of one video that has
// one and hasn't had it pulled out yet, so playing it needn't wait. It says whether it did one.
func (s *server) warmInside(ctx context.Context) bool {
	now := time.Now()
	for _, it := range s.library() {
		if it.Kind != "video" || media.Kind(it.Path) == "" || now.Sub(time.Unix(it.MTime, 0)) < 10*time.Minute {
			continue
		}
		st, err := s.root.Stat(it.Path)
		if err != nil {
			continue
		}
		tracks := s.insideTracks(ctx, it.Path, st)
		if len(tracks) == 0 {
			continue
		}
		t := tracks[0]
		for _, x := range tracks {
			if x.Lang == preferredLang() && !x.HI {
				t = x
				break
			}
		}
		if _, err := os.Stat(s.insideCache(it.Path, st, t.Index)); err == nil {
			continue
		}
		release, ok := s.work.Take(ctx)
		if !ok {
			return false
		}
		_, err = s.insideVTT(ctx, it.Path, t.Index, true)
		release()
		return err == nil
	}
	return false
}
