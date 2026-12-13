package media

import (
	"strings"
	"testing"
)

func TestParseTitle(t *testing.T) {
	cases := []struct {
		in, title, year string
		s, e            int
	}{
		{"Dreamfall.2010.1080p.BluRay.x264.mkv", "Dreamfall", "2010", 0, 0},
		{"Neon Hunter 2049 (2017).mp4", "Neon Hunter 2049", "2017", 0, 0},
		{"The_Night_Warden_[2008]_720p.mkv", "The Night Warden", "2008", 0, 0},
		{"Burning.Lane.S01E02.720p.HDTV.mkv", "Burning Lane", "", 1, 2},
		{"roommates 3x07.avi", "roommates", "", 3, 7},
		{"3 Idiots Hindi 1080p WEB-DL.mkv", "3 Idiots", "", 0, 0},
		{"1917.2019.mkv", "1917", "2019", 0, 0},
		{"Home video.mp4", "Home video", "", 0, 0},
		{"big_buck_bunny_720p_surround.avi", "big buck bunny", "", 0, 0},
		{"The_Lattice_1999_1080p.mkv", "The Lattice", "1999", 0, 0},
		{"www.example.site - Night Train The Return (2026) Hindi HQ PreDVD - 1080p - x264 - 2.6GB.mkv", "Night Train The Return", "2026", 0, 0},
		{"www.example.org    -    Night Train 2 (2022) 1080p WEB-DL.mkv", "Night Train 2", "2022", 0, 0},
		{"[GRP.MX] Orbit (2021) 1080p.mp4", "Orbit", "2021", 0, 0},
		{"[GRP] www.site.com - The.Bureau.S02E03.720p.mkv", "The Bureau", "", 2, 3},
	}
	for _, c := range cases {
		title, year, s, e := ParseTitle(c.in)
		if title != c.title || year != c.year || s != c.s || e != c.e {
			t.Errorf("%s: got %q %q %d %d", c.in, title, year, s, e)
		}
	}
}

func TestQueryVariants(t *testing.T) {
	cases := map[string][]string{
		"sunfox":    {"sunfox", "sun-fox", "sun fox"},
		"Sun-Fox":   {"sun-fox", "sun fox", "sunfox"},
		"sun fox":   {"sun fox", "sun-fox", "sunfox"},
		"moonman 2": {"moonman 2", "moon-man 2", "moon man 2"},
	}
	for in, want := range cases {
		got := QueryVariants(in)
		if strings.Join(got, "|") != strings.Join(want, "|") {
			t.Errorf("%q: got %q want %q", in, got, want)
		}
	}
	if !Relevant("Sun-Fox.No.Way.Back.2021.1080p", "sunfox") || !Relevant("SunFox 2", "sun fox") {
		t.Error("a real match was dropped")
	}
	if Relevant("Star Flix And Chill", "starflix") == false {
		t.Error("squashed match should count")
	}
	if Relevant("Fishing net, flix collection", "dreamfall") {
		t.Error("noise from a split counted")
	}
}

// Films and series are told apart by their names, so nobody is asked where a download goes.
func TestGuessKind(t *testing.T) {
	for name, want := range map[string]string{
		"Orbit.Part.Two.2024.1080p.WEBRip.x265": "movie", "Sun-Fox.Bright.New.Day.2026.1080p.WEBRip.10Bit.DDP5.1.x265-NOGRP": "movie",
		"Burnt 2015 1080p BluRay x264 DTS-JYK": "movie", "2001 A Space Odyssey 1968": "movie",
		"Hollow.S01E01.1080p": "tv", "The Badger S02 COMPLETE 720p": "tv", "Roommates Season 1-10": "tv", "Show.Complete.Series.1080p": "tv", "Show 1x02": "tv",
	} {
		if got := GuessKind(name); got != want {
			t.Errorf("%s: %s, want %s", name, got, want)
		}
	}
}

// Anime numbered straight through is read as episodes of a series, not films.
func TestAnimeNames(t *testing.T) {
	for _, c := range []struct {
		file, title string
		ep          int
	}{
		{"[FanSubs] Tide Seekers - 1158 (1080p) [ABCD1234].mkv", "Tide Seekers", 1158},
		{"[ToonsHub] Tide Seekers EP1159 1080p CR WEB-DL.mkv", "Tide Seekers", 1159},
		{"Tide.Seekers.S01E1158.1080p.CR.WEB-DL.mkv", "Tide Seekers", 1158},
		{"[RawCrew] Tide Seekers - 1100v2 [1080p].mkv", "Tide Seekers", 1100},
	} {
		title, _, season, ep := ParseTitle(c.file)
		if title != c.title || ep != c.ep || season != 1 || GuessKind(c.file) != "tv" {
			t.Errorf("%s: %q s%d e%d %s", c.file, title, season, ep, GuessKind(c.file))
		}
	}
	if GuessKind("Sun-Fox - Across the Sun-Sea (2023) 1080p.mkv") != "movie" {
		t.Error("a film with a dash in its name is still a film")
	}
}

// Names with accents are searched plainly too, and match releases written either way.
func TestAccentsFold(t *testing.T) {
	if v := QueryVariants("Pokémon Ultimate Journeys"); len(v) < 2 || v[1] != "pokemon ultimate journeys" {
		t.Errorf("variants %q", v)
	}
	if !Relevant("Pokemon Ultimate Journeys S02E28 1080p", "pokémon ultimate journeys") || !Relevant("Kazeboy Shippuden 400", "kazeboy shippūden") {
		t.Error("an accented search doesn't match plain release names")
	}
}
