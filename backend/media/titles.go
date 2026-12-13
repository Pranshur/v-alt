// Package media knows the film and series library: where it lives on the drive, what a release's file name says
// (its title, year, season and episode), which files are videos, and how a title may be written when searched for.
package media

import (
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	MoviesDir = ".nas_movies"
	ShowsDir  = ".nas_tvshows"
)

var Dirs = map[string]string{MoviesDir: "movie", ShowsDir: "tv"}

// Kind says whether a path is in the library: "movie", "tv", or "" for anything else.
func Kind(p string) string {
	top, _, _ := strings.Cut(p, "/")
	return Dirs[top]
}

func Dir(kind string) string {
	if kind == "tv" {
		return ShowsDir
	}
	return MoviesDir
}

var reSeries = regexp.MustCompile(`(?i)\bs\d{1,2}(?:[ -]?e\d{1,4})?\b|\bseasons?[ -]?\d|\bcomplete series\b|\b\d{1,2}x\d{2,3}\b`)

// Anime is numbered straight through: "Tide Seekers - 1158 (1080p)", "Tide Seekers EP1158".
// The number must end the name, or come before a bracket or a resolution, so "- 2.6GB" isn't an episode.
var reAnimeEp = regexp.MustCompile(`(?i)(?:\s-\s|\bep\s?|\be)(\d{1,4})(?:v\d)?(?:\s*$|\s*[\[(]|\s+\d{3,4}p\b)`)

// More ways an episode is numbered straight through: in words ("Episode 7", "Episodio 051"), a season and a number
// ("S01 - 05"), or, in a name with a group's tag in front, a bare number before a bracket ("[Raws] Show 546 (TV)").
var (
	reEpisodeWord   = regexp.MustCompile(`(?i)\b(?:episodes?|episodios?|cap[ií]tulos?|caps?|eps)\s+(\d{1,4})\b(?:\s*$|\s*[\[(]|\s+\d{3,4}p\b)`)
	reSeasonNumber  = regexp.MustCompile(`(?i)\bs(\d{1,2})\s+(?:-\s+)?(\d{1,3})(?:\s*$|\s*[\[(]|\s+\d{3,4}p\b)`)
	reGroupedNumber = regexp.MustCompile(`\s(\d{2,4})(?:v\d)?\s*[\[(]`)
)

// GuessKind tells a series from a film by its release name: "Show.S01E02", "Show S01 Complete", "Show Season 2".
func GuessKind(name string) string {
	spaced := strings.NewReplacer("_", " ", ".", " ").Replace(name)
	if reSeries.MatchString(spaced) || reAnimeEp.MatchString(spaced+" ") {
		return "tv"
	}
	return "movie"
}

var (
	ReEpisode = regexp.MustCompile(`(?i)\bs(\d{1,2})[ ._-]?e(\d{1,4})\b|\b(\d{1,2})x(\d{2,3})\b`)
	reYear    = regexp.MustCompile(`[\[(]?\b((?:19|20)\d{2})\b[\])]?`)
	reGroup   = regexp.MustCompile(`^\s*\[[^\]]+\]`)
	reJunk    = regexp.MustCompile(`(?i)\b(2160p|1080p|720p|480p|4k|uhd|hdr|x264|x265|h ?264|h ?265|hevc|avc|bluray|blu ray|brrip|bdrip|web ?dl|webrip|web|hdrip|dvdrip|dvd|hdtv|remux|proper|repack|extended|unrated|imax|aac|ac3|dts|atmos|10bit|esub|hindi|english|dual audio|surround|stereo|5 1|7 1)\b`)
	reSpaces  = regexp.MustCompile(`\s+`)
	// A season in a folder's name, and whatever follows it: "Show - Season 1", "Show S02 1080p".
	ReSeasonTail = regexp.MustCompile(`(?i)[\s._\-–]*\b(?:season[\s._-]*\d{1,2}|s\d{1,2})\b.*$`)
)

func Tidy(s string) string {
	s = strings.NewReplacer(".", " ", "_", " ", "[", " ", "]", " ", "(", " ", ")", " ").Replace(s)
	s = strings.Trim(reSpaces.ReplaceAllString(s, " "), " -")
	return s
}

// Uploaders put adverts in front of the title: "www.site.org - Film (2026)" or "[GRP] Film". Only taken off
// when a name is left behind.
var reSitePrefix = regexp.MustCompile(`^\s*(?:\[[^\]]*\]\s*|www\.[^\s_]+\s*(?:[-–:|]\s*)?)+`)

// ParseTitle turns "Lanternfall.2010.1080p.BluRay.x264.mkv" into ("Lanternfall", "2010"), and "Show.S01E02" or
// "Show - 1158" into the show's title with its season and episode (an episode numbered straight through is filed as
// season 1). The web app reads release names the same way (frontend/web/src/helpers/titles.js); both are tested on
// testdata/release-names.json.
func ParseTitle(file string) (title, year string, season, episode int) {
	grouped := reGroup.MatchString(file)
	if rest := reSitePrefix.ReplaceAllString(file, ""); strings.TrimSpace(strings.TrimSuffix(rest, path.Ext(rest))) != "" {
		file = rest
	}
	// Underscores and dots stand for spaces in most release names, and the patterns below look for whole words.
	name := strings.NewReplacer("_", " ", ".", " ").Replace(strings.TrimSuffix(file, path.Ext(file)))
	cut := len(name)
	at := func(i int) {
		if i > 0 && i < cut {
			cut = i
		}
	}
	number := func(m []int, g int) int {
		n, _ := strconv.Atoi(name[m[2*g]:m[2*g+1]])
		return n
	}
	if m := ReEpisode.FindStringSubmatchIndex(name); m != nil {
		if m[2] >= 0 {
			season, episode = number(m, 1), number(m, 2)
		} else {
			season, episode = number(m, 3), number(m, 4)
		}
		at(m[0])
	} else if m := reSeasonNumber.FindStringSubmatchIndex(name); m != nil {
		season, episode = number(m, 1), number(m, 2)
		at(m[0])
	} else if m := reEpisodeWord.FindStringSubmatchIndex(name); m != nil && !isYear(number(m, 1)) {
		season, episode = 1, number(m, 1)
		at(m[0])
	} else if m := reAnimeEp.FindStringSubmatchIndex(name + " "); m != nil && m[0] > 0 {
		// Numbered straight through: filed as season 1, its arcs worked out from the film database.
		season, episode = 1, number(m, 1)
		at(m[0])
	} else if m := reGroupedNumber.FindStringSubmatchIndex(name); grouped && m != nil && !isYear(number(m, 1)) {
		season, episode = 1, number(m, 1)
		at(m[0])
	}
	// The release year: one that has happened (or nearly), and the last such, as a year in a title comes first
	// ("Glass Harbour 2049 2017", "Glass Harbour 2099 S01E01 2026").
	release := -1
	for _, l := range reYear.FindAllStringSubmatchIndex(name, -1) {
		if y, _ := strconv.Atoi(name[l[2]:l[3]]); l[0] > 0 && y <= time.Now().Year()+1 {
			year, release = name[l[2]:l[3]], l[0]
		}
	}
	if release >= 0 && !(season > 0 && release > cut) { // a year after the episode doesn't end the title
		at(release)
	}
	name = name[:cut]
	if j := reJunk.FindStringIndex(name); j != nil && j[0] > 0 {
		name = name[:j[0]]
	}
	return Tidy(name), year, season, episode
}

func isYear(n int) bool { return n >= 1900 && n <= 2099 }

// IsSample says whether a video is a release's short sample clip, kept beside the film: "sample" in its name and
// under 300 MB. size < 0 when not known: then the name alone says.
func IsSample(name string, size int64) bool {
	return strings.Contains(strings.ToLower(name), "sample") && size < 300<<20
}

// IsVideo says whether a file is a video, by its extension.
func IsVideo(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".mp4", ".m4v", ".mov", ".webm", ".mkv", ".avi", ".3gp":
		return true
	}
	return false
}
