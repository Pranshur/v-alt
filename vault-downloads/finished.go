package main

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"vault/helpers"
	"vault/media"
)

// What the add-on has seen of the download client: which downloads it announced as finished, and whether it has
// looked once already (the first look only learns what was finished before, so turning it on doesn't flood Vault).
type seen struct {
	Done     map[string]bool `json:"done"`
	Watching bool            `json:"watching"`
}

const seenFile = "downloads-seen.json"

// watchDownloads looks at the download client every 15 seconds while the add-on is on: finished downloads are
// announced, filed as films or series, given subtitles, and taken off the list; programs inside are skipped.
func (s *server) watchDownloads(ctx context.Context) {
	for {
		if on(s.cfg.state) {
			s.checkDownloads()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(15 * time.Second):
		}
	}
}

func (s *server) checkDownloads() {
	c, err := s.torrents()
	if err != nil {
		return
	}
	var res struct {
		Torrents []struct {
			ID          int           `json:"id"`
			Files       []torrentFile `json:"files"`
			FileStats   []fileStat    `json:"fileStats"`
			Hash        string        `json:"hashString"`
			Name        string        `json:"name"`
			PercentDone float64       `json:"percentDone"`
			DownloadDir string        `json:"downloadDir"`
			Status      int           `json:"status"`
		} `json:"torrents"`
	}
	if c.call("torrent-get", map[string]any{"fields": []string{"id", "hashString", "name", "percentDone", "downloadDir", "files", "fileStats", "status"}}, &res) != nil {
		return
	}
	var st seen
	s.readJSONFile(seenFile, &st)
	if st.Done == nil {
		st.Done = map[string]bool{}
	}
	var notices []notice
	var push []map[string]string
	add := func(n notice, tag string) {
		n.Time = time.Now().Unix()
		n.ID = fmt.Sprintf("%d-%d", time.Now().UnixNano(), len(notices))
		notices = append(notices, n)
		push = append(push, map[string]string{"title": n.Title, "body": n.Body, "tag": tag, "link": n.Link})
	}
	// Finished downloads leave the list once announced: Media shows only what's still coming, and the files stay.
	var finished []int
	for _, t := range res.Torrents {
		if t.PercentDone >= 1 && t.Status == 0 && st.Done[t.Hash] {
			finished = append(finished, t.ID)
		}
	}
	if len(finished) > 0 {
		_ = c.call("torrent-remove", map[string]any{"ids": finished, "delete-local-data": false}, nil)
	}
	for _, t := range res.Torrents {
		// Programs in a film download are skipped as soon as its file list is known.
		if t.PercentDone < 1 {
			if skipped := skipPrograms(c, t.ID, t.Files, t.FileStats); len(skipped) > 0 {
				add(notice{Kind: "skipped", Level: "warning", Title: "Skipped a suspicious file",
					Body: fmt.Sprintf("%s came with %s. Films never need a program, so it won't be downloaded.", t.Name, strings.Join(skipped, ", ")),
					Link: mediaLink(media.Dirs[filepath.Base(t.DownloadDir)])}, "skipped-"+t.Hash)
			}
		}
		if t.PercentDone < 1 || t.Hash == "" || st.Done[t.Hash] {
			continue
		}
		st.Done[t.Hash] = true
		s.changed()
		if !st.Watching {
			continue
		}
		// A series sorted as a film, by a name that didn't say: its episodes show now, so it moves.
		kind := media.Dirs[filepath.Base(t.DownloadDir)]
		if kind == "movie" && episodesIn(t.Files) {
			kind = "tv"
			_ = c.call("torrent-set-location", map[string]any{"ids": []int{t.ID}, "location": filepath.Join(s.cfg.root, media.ShowsDir), "move": true}, nil)
			s.changed()
		}
		// Its subtitles are fetched by Vault, and then go inside it. Short sample clips are left out.
		if kind == "movie" || kind == "tv" {
			var names []string
			for _, f := range t.Files {
				if !media.IsSample(f.Name, f.Length) {
					names = append(names, f.Name)
				}
			}
			go s.tell("/internal/subtitles", map[string]any{"dir": filepath.Join(s.cfg.root, media.Dir(kind)), "files": names})
		}
		folder := map[string]string{"movie": "Movies", "tv": "TV Shows"}[kind]
		if folder == "" {
			folder = "your files"
		}
		name := t.Name
		if title, year, _, _ := media.ParseTitle(t.Name + ".mkv"); title != "" {
			name = title
			if year != "" {
				name += " (" + year + ")"
			}
		}
		add(notice{Kind: "download", Level: "good", Title: "Download finished", Body: fmt.Sprintf("%s is ready in %s.", name, folder), Link: mediaLink(kind)}, "download-"+t.Hash)
	}
	st.Watching = true
	_ = helpers.WriteJSONFile(filepath.Join(s.cfg.state, seenFile), st, 0o644)
	if len(notices) > 0 {
		s.addNotices(notices, push)
	}
}
