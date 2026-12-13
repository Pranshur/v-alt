package main

import (
	"io/fs"
	"log"
	"net/http"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"vault/statefile"

	"vault/media"
	"vault/playable"
)

// The film and series library: videos in two hidden folders at the top of the drive, with titles worked out from
// their file names so posters can be found for them. Media shows them; Files and the Gallery never do.

type libItem struct {
	Path    string `json:"path"`
	Title   string `json:"title"`
	Year    string `json:"year,omitempty"`
	Kind    string `json:"kind"`
	Season  int    `json:"season,omitempty"`
	Episode int    `json:"episode,omitempty"`
	Size    int64  `json:"size"`
	MTime   int64  `json:"mtime"`
	// The subtitles to show by default, in the preferred language, for VLC and the TV.
	Subtitle string `json:"subtitle,omitempty"`
	// Whether its subtitle files have been put inside the video itself: "inside", "adding" or "failed".
	SubsInside string `json:"subsInside,omitempty"`
	// Whether it plays on every device as it is (phones, iPads, browsers, Chromecast devices); left out until the NAS knows.
	Everywhere *bool `json:"everywhere,omitempty"`
	// OldCast: an older Chromecast (gen 1–3) can show its picture; HEVC isn't, however it's packaged.
	OldCast *bool `json:"oldCast,omitempty"`
	// Its quality from the picture itself ("4K", "1080p", "720p"), for files whose names don't say.
	Res string `json:"res,omitempty"`
}

// formatRank: lower plays more reliably on a TV.
func formatRank(name string) int {
	switch strings.ToLower(path.Ext(name)) {
	case ".mp4", ".m4v":
		return 0
	case ".mkv":
		return 1
	case ".mov", ".webm":
		return 2
	}
	return 3
}

// resOf names a picture's quality by its height (a widescreen 1080p film can be 800 lines tall).
func resOf(h int) string {
	switch {
	case h >= 1500:
		return "4K"
	case h >= 780:
		return "1080p"
	case h >= 520:
		return "720p"
	case h > 0:
		return "SD"
	}
	return ""
}

func (s *server) handleLibrary(w http.ResponseWriter, r *http.Request) error {
	out := []libItem{}
	picked := map[string]int{}
	for _, it := range s.library() {
		if it.Kind != "video" {
			continue
		}
		parts := strings.Split(it.Path, "/")
		kind := media.Kind(it.Path)
		if kind == "" || len(parts) < 2 {
			continue
		}
		// Torrents often carry a short sample clip beside the film.
		if media.IsSample(it.Name, it.Size) {
			continue
		}
		title, year, season, episode := media.ParseTitle(it.Name)
		item := libItem{Path: it.Path, Title: title, Year: year, Kind: kind, Season: season, Episode: episode, Size: it.Size, MTime: it.MTime}
		// .nas_tvshows/Briefcase/Season 1/x.mkv: the show's folder is its best name, without a season in it
		// ("Lantern Coast - Season 1"), so the film database finds the show.
		if kind == "tv" && len(parts) >= 3 {
			show, showYear, _, _ := media.ParseTitle(media.ReSeasonTail.ReplaceAllString(parts[1], ""))
			if show != "" {
				item.Title = show
				if showYear != "" {
					item.Year = showYear
				}
			}
		}
		if item.Title == "" {
			item.Title = media.Tidy(strings.TrimSuffix(it.Name, path.Ext(it.Name)))
		}
		// The same film in two formats (a torrent with an .avi and an .mp4): one card, the file the TV plays best.
		key := path.Dir(it.Path) + "|" + strings.ToLower(item.Title) + "|" + strconv.Itoa(item.Season) + "|" + strconv.Itoa(item.Episode)
		// A series' extras all carry the series' name and no episode: each is its own, told apart by its file name.
		if kind == "tv" && item.Season == 0 && item.Episode == 0 {
			key += "|" + strings.ToLower(strings.TrimSuffix(it.Name, path.Ext(it.Name)))
		}
		if at, seen := picked[key]; seen {
			if formatRank(it.Name) < formatRank(out[at].Path) {
				out[at] = item
			}
			continue
		}
		picked[key] = len(out)
		out = append(out, item)
	}
	// What each plays on, from the formats already read; the rest are read in the background, for next time.
	var unknown []string
	for i := range out {
		st, err := s.root.Stat(out[i].Path)
		if err != nil {
			continue
		}
		if f, ok := s.knownFormat(out[i].Path, st); ok {
			e := playable.Everywhere(f.plays())
			out[i].Everywhere = &e
			c := f.Video == "h264" && !strings.Contains(f.Profile, "10")
			out[i].OldCast = &c
			out[i].Res = resOf(f.Height)
		} else {
			unknown = append(unknown, out[i].Path)
		}
	}
	if len(unknown) > 0 {
		s.readFormatsLater(unknown)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind == "movie"
		}
		if out[i].Title != out[j].Title {
			return out[i].MTime > out[j].MTime
		}
		if out[i].Season != out[j].Season {
			return out[i].Season < out[j].Season
		}
		return out[i].Episode < out[j].Episode
	})
	// The subtitles each plays with by default (the best match in the preferred language, if any), and, on the
	// owner's Vault, which keeps that record, whether they're inside the video yet.
	var records map[string]muxRecord
	if !s.cfg.member {
		records = s.loadMux()
	}
	for i := range out {
		subs := subtitlesFor(s.root, out[i].Path)
		if len(subs) > 0 && subs[0].Lang == preferredLang() {
			out[i].Subtitle = subs[0].Path
		}
		if text := muxable(subs); records != nil && len(text) > 0 {
			rec, seen := records[out[i].Path]
			switch {
			case seen && rec.Error == "" && rec.Subs == s.subsKey(text):
				out[i].SubsInside = "inside"
			case seen && rec.Error != "" && rec.Tries >= muxMaxTries:
				out[i].SubsInside = "failed"
			default:
				out[i].SubsInside = "adding"
			}
		}
	}
	return writeTagged(w, r, map[string]any{"entries": out})
}

// moveToMediaFolders brings the older layout up to date: top-level Movies and TV Shows folders move into the hidden
// media folders, and watch progress, downloads and shares follow them. Something already in the hidden folder under
// the same name is left where it was. Run by the owner's Vault as it starts; once moved, there's nothing to do.
func (s *server) moveToMediaFolders() {
	old := map[string]string{"Movies": media.MoviesDir, "TV Shows": media.ShowsDir}
	moved := false
	for from, to := range old {
		if err := s.root.MkdirAll(to, 0o755); err != nil {
			log.Printf("media folders: %v", err)
			continue
		}
		items, err := fs.ReadDir(s.root.FS(), from)
		if err != nil {
			continue
		}
		for _, it := range items {
			if _, err := s.root.Lstat(to + "/" + it.Name()); err == nil {
				log.Printf("media folders: %s/%s is already in %s; left where it is", from, it.Name(), to)
				continue
			}
			if err := s.root.Rename(from+"/"+it.Name(), to+"/"+it.Name()); err != nil {
				log.Printf("media folders: %v", err)
				continue
			}
			moved = true
		}
		_ = s.root.Remove(from) // only once it's empty
	}
	if moved {
		s.changed()
		// Where films were left goes with them.
		var ms []move
		for from, to := range old {
			ms = append(ms, move{from, to})
		}
		s.moveProgress(ms)
	}
	// Sharing Movies or TV Shows as a folder becomes media access.
	s.mu.Lock()
	doc := loadUsers(s.cfg.state)
	kept, media := doc.Shares[:0], map[string]bool{}
	for _, sh := range doc.Shares {
		if old[sh.Path] != "" {
			for _, id := range sh.Members {
				media[id] = true
			}
			continue
		}
		kept = append(kept, sh)
	}
	if len(media) > 0 {
		users := statefile.UsersFile(s.cfg.state).Path
		if b, err := os.ReadFile(users); err == nil {
			_ = os.WriteFile(users+".before-media", b, 0o600)
		}
		doc.Shares = kept
		for i := range doc.Members {
			doc.Members[i].Media = doc.Members[i].Media || media[doc.Members[i].ID]
		}
		if err := saveUsers(s.cfg.state, doc); err != nil {
			log.Printf("media folders: %v", err)
		}
	}
	s.mu.Unlock()
}
