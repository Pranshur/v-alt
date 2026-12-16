// Package playable knows what plays where, and how a video is written again so it does. It's shared by V-alt
// (overnight conversions, making a film ready for a TV, putting subtitles inside) and the Mac helper, so they all
// mean the same thing by "plays everywhere".
//
// Plays everywhere: an MP4 (or M4V) whose picture is H.264, or HEVC tagged the way Apple reads it, and whose sound
// is AAC or MP3 (or none). That plays as it is in browsers, on iPhones and in V-alt's app. Older Chromecast devices also
// need the picture in 8-bit H.264 (ForCast). A video whose picture already qualifies only needs repackaging
// (Repackageable), which the Pi does in minutes: its picture is copied as it is, its sound becomes AAC where it
// isn't AAC or MP3. A picture in anything else needs a computer that can re-encode it, such as the Mac helper.
package playable

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"slices"
	"strconv"
	"strings"
)

// Format is what a video is made of, as far as playing it goes. Container is the file's extension ("mp4", "mkv"),
// the rest as ffprobe names them.
type Format struct {
	Container string
	Video     string // picture codec: "h264", "hevc", …
	Tag       string // the picture's codec tag: "hvc1" is HEVC as Apple reads it
	Profile   string // the picture's profile: "High 10" and other 10-bit ones don't play on older Chromecast devices
	Audio     string // the first sound track's codec, "" for none
	Height    int    // the picture's height in pixels, 0 when not known
}

// castHeight is the tallest picture an older Chromecast shows: 1080p, with the few rows of padding encoders add.
const castHeight = 1088

// EasySound says whether sound in this codec plays everywhere as it is.
func EasySound(codec string) bool { return codec == "" || codec == "aac" || codec == "mp3" }

// TextSubtitle says whether subtitles in this codec are text (kept when a video is written again as MP4), not
// pictures.
func TextSubtitle(codec string) bool {
	switch codec {
	case "subrip", "ass", "ssa", "mov_text", "webvtt", "text":
		return true
	}
	return false
}

func mp4(container string) bool { return container == "mp4" || container == "m4v" }

// phonePicture says whether phones and browsers decode this picture as it is.
func phonePicture(f Format) bool { return f.Video == "h264" || (f.Video == "hevc" && f.Tag == "hvc1") }

// Everywhere says whether a video plays as it is in browsers, on iPhones and in V-alt's app.
func Everywhere(f Format) bool { return mp4(f.Container) && phonePicture(f) && EasySound(f.Audio) }

// Repackageable says whether a video doesn't play everywhere but would once repackaged: its picture is one phones
// decode, so only its packaging, the way its HEVC is tagged, or its sound is in the way. A repackaged video always
// plays everywhere, so it's never asked for twice.
func Repackageable(f Format) bool {
	return (f.Video == "h264" || f.Video == "hevc") && !Everywhere(f)
}

// ForCast says whether an older Chromecast plays a video as it is; if not, whether repackaging would make it so,
// and why not, in a few words for the phone.
func ForCast(f Format) (ok, fixable bool, why string) {
	tenBit := strings.Contains(f.Profile, "10")
	switch {
	case f.Video == "":
		return false, false, "The NAS couldn't read this video."
	case f.Video != "h264" || tenBit:
		return false, false, "Its picture is " + strings.ToUpper(f.Video) + map[bool]string{true: " 10-bit", false: ""}[tenBit] + ", which older Chromecast devices can't play. VLC can cast it instead."
	case f.Height > castHeight:
		return false, false, "Its picture is bigger than 1080p, which older Chromecast devices can't show. VLC can cast it instead."
	case strings.Contains(f.Profile, "4:"): // 4:2:2 and 4:4:4: colour stored in a way older Chromecast devices can't show
		return false, false, "Its picture is stored in a way older Chromecast devices can't show (" + f.Profile + "). VLC can cast it instead."
	case mp4(f.Container) && EasySound(f.Audio):
		return true, false, ""
	default:
		return false, true, "It needs repackaging to play on a Chromecast."
	}
}

// Stream is one track of a video, as ffprobe gives it.
type Stream struct {
	Index     int               `json:"index"`
	CodecType string            `json:"codec_type"` // "video", "audio", "subtitle"
	CodecName string            `json:"codec_name"`
	CodecTag  string            `json:"codec_tag_string"`
	Profile   string            `json:"profile"`
	Height    int               `json:"height"`
	Tags      map[string]string `json:"tags"`
}

// Title is a track's name: MKV keeps it as its title, MP4 only as its handler name.
func (st Stream) Title() string {
	if t := st.Tags["title"]; t != "" {
		return t
	}
	return st.Tags["handler_name"]
}

// Probe is what ffprobe reads of a video: its tracks, and how long and how dense it is.
type Probe struct {
	Streams []Stream `json:"streams"`
	Format  struct {
		Duration string `json:"duration"`
		BitRate  string `json:"bit_rate"`
	} `json:"format"`
}

// Seconds is how long the video is, 0 if ffprobe couldn't say.
func (p Probe) Seconds() float64 {
	d, _ := strconv.ParseFloat(p.Format.Duration, 64)
	return d
}

// Count is how many tracks of a kind ("video", "audio", "subtitle") the video has.
func (p Probe) Count(kind string) int {
	n := 0
	for _, st := range p.Streams {
		if st.CodecType == kind {
			n++
		}
	}
	return n
}

// Read runs ffprobe on a file. ffprobe is the command to run it with: just the program, or the program behind a
// wrapper that runs it gently (nice, ionice).
func Read(ctx context.Context, ffprobe []string, file string) (Probe, error) {
	var out Probe
	args := append(slices.Clone(ffprobe), "-v", "error", "-show_entries",
		"stream=index,codec_type,codec_name,codec_tag_string,profile,height:stream_tags=title,handler_name,language:format=duration,bit_rate",
		"-of", "json", file)
	b, err := exec.CommandContext(ctx, args[0], args[1:]...).Output()
	if err != nil {
		return out, fmt.Errorf("couldn't read the video: %w", err)
	}
	return out, json.Unmarshal(b, &out)
}

// SoundAndSubtitles is the part of an ffmpeg command that brings a video's sound and subtitles into an MP4 that plays
// everywhere, after its picture (-map 0:v:0, done by the caller):
//   - Sound in the preferred language first, and that track the default: a Chromecast, and most TVs, only ever play
//     the first, which in many releases is another language's dub. preferred says whether a track is in it.
//   - Where a video carries AAC or MP3 sound beside, say, its Dolby track, only the easy ones are kept, so nothing
//     is encoded again and a copy takes minutes, not an hour. Otherwise each sound track becomes AAC stereo. fast
//     uses ffmpeg's fast AAC coder (on the Pi more than twice the speed of the default, sounding no different on a
//     phone or a TV).
//   - Text subtitles come along as MP4's own; picture subtitles can't, and are left out (Changes says so).
//
// It says how many sound tracks the copy will have, for checking it.
func SoundAndSubtitles(streams []Stream, preferred func(Stream) bool, fast bool) (args []string, sounds int) {
	return SoundAndSubtitlesOf(0, streams, preferred, fast)
}

// SoundAndSubtitlesOf is SoundAndSubtitles for the video that is ffmpeg's input number in: a picture converted
// elsewhere comes first, and the original's sound and subtitles from the second.
func SoundAndSubtitlesOf(in int, streams []Stream, preferred func(Stream) bool, fast bool) (args []string, sounds int) {
	order := slices.Clone(streams)
	rank := func(st Stream) int {
		if st.CodecType == "audio" && preferred != nil && preferred(st) {
			return 0
		}
		return 1
	}
	slices.SortStableFunc(order, func(a, b Stream) int {
		if a.CodecType != "audio" || b.CodecType != "audio" {
			return 0
		}
		return rank(a) - rank(b)
	})
	hasEasy := slices.ContainsFunc(order, func(st Stream) bool { return st.CodecType == "audio" && EasySound(st.CodecName) })
	subs := 0
	for _, st := range order {
		switch {
		case st.CodecType == "audio":
			if hasEasy && !EasySound(st.CodecName) {
				continue
			}
			args = append(args, "-map", fmt.Sprintf("%d:%d", in, st.Index))
			if EasySound(st.CodecName) {
				args = append(args, fmt.Sprintf("-c:a:%d", sounds), "copy")
			} else {
				args = append(args, fmt.Sprintf("-c:a:%d", sounds), "aac")
				if fast {
					args = append(args, "-aac_coder", "fast")
				}
				args = append(args, fmt.Sprintf("-b:a:%d", sounds), "192k", fmt.Sprintf("-ac:a:%d", sounds), "2")
			}
			args = append(args, fmt.Sprintf("-disposition:a:%d", sounds), map[bool]string{true: "default", false: "0"}[sounds == 0])
			sounds++
		case st.CodecType == "subtitle" && TextSubtitle(st.CodecName):
			args = append(args, "-map", fmt.Sprintf("%d:%d", in, st.Index), fmt.Sprintf("-c:s:%d", subs), "mov_text")
			subs++
		}
	}
	return args, sounds
}

// PictureRate is the bitrate (bits a second) for a video's picture made again as H.264 for an older Chromecast: H.264
// takes about 1.7 times HEVC's bitrate for the same look, kept within what such a Chromecast streams comfortably.
func PictureRate(p Probe) int {
	height := 0
	for _, st := range p.Streams {
		if st.CodecType == "video" && height == 0 {
			height = st.Height
		}
	}
	src, _ := strconv.ParseFloat(p.Format.BitRate, 64)
	lo, hi := 3.5e6, 8e6
	if height > 0 && height <= 720 {
		lo, hi = 2e6, 5e6
	}
	return int(min(hi, max(lo, (src-256e3)*1.7)))
}

// MP4Out ends an ffmpeg command that writes an MP4 that starts playing at once, keeping the video's details.
func MP4Out(file string) []string {
	return []string{"-map_metadata", "0", "-movflags", "+faststart", "-f", "mp4", "-y", file}
}

// Changes says, for someone about to have a video repackaged, what changes besides its container: the video itself
// is replaced, so anything left behind is gone.
func Changes(p Probe) []string {
	var out []string
	hasEasy := slices.ContainsFunc(p.Streams, func(st Stream) bool { return st.CodecType == "audio" && EasySound(st.CodecName) })
	sound, pictureSubs := false, 0
	for _, st := range p.Streams {
		switch {
		case st.CodecType == "audio" && !EasySound(st.CodecName):
			sound = true
		case st.CodecType == "subtitle" && !TextSubtitle(st.CodecName):
			pictureSubs++
		}
	}
	if sound {
		if hasEasy {
			out = append(out, "Only its AAC or MP3 sound is kept.")
		} else {
			out = append(out, "Its sound becomes AAC stereo.")
		}
	}
	if pictureSubs > 0 {
		out = append(out, "Its picture subtitles are left out (text ones are kept).")
	}
	return out
}

// CloseTo says whether a length ffprobe gave is within 3 seconds of the one wanted: a copy's length differs a
// little from its original's, as the tracks are cut to fit.
func CloseTo(d string, want float64) bool {
	got, err := strconv.ParseFloat(d, 64)
	return err == nil && want > 0 && got > want-3 && got < want+3
}

// SameFilm says what's wrong with a copy of a video (after) compared to its original (before), or "": it must be as
// long, have one picture, and have sound if the original had. sounds, if not -1, is how many sound tracks it must
// have.
func SameFilm(before, after Probe, sounds int) string {
	switch {
	case !CloseTo(after.Format.Duration, before.Seconds()):
		return "The copy isn't as long as the film."
	case after.Count("video") != 1:
		return "The copy is missing its picture."
	case sounds >= 0 && after.Count("audio") != sounds, sounds < 0 && before.Count("audio") > 0 && after.Count("audio") == 0:
		return "The copy is missing some of its sound."
	}
	return ""
}
