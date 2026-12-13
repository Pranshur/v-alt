package playable

import (
	"slices"
	"strings"
	"testing"
)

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
