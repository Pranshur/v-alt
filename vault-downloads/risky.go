package main

import (
	"errors"
	"io/fs"
	"net/http"
	"path"
	"strings"

	"vault/media"
)

// Fake film torrents often carry a program ("Codec.exe", "Play Movie.lnk") or a locked archive instead of, or
// next to, the film. Films never need either, so programs inside a download that has video are skipped before
// they download, and anything already on the drive is flagged and can be removed.

var programExt = map[string]bool{
	".exe": true, ".msi": true, ".bat": true, ".cmd": true, ".com": true, ".scr": true, ".pif": true, ".lnk": true,
	".vbs": true, ".vbe": true, ".js": true, ".jse": true, ".wsf": true, ".wsh": true, ".ps1": true, ".hta": true,
	".jar": true, ".apk": true, ".dmg": true, ".pkg": true, ".app": true, ".sh": true, ".reg": true, ".cpl": true,
	".dll": true, ".url": true,
}

var archiveExt = map[string]bool{".zip": true, ".rar": true, ".7z": true, ".tar": true, ".gz": true}

func isProgram(name string) bool { return programExt[strings.ToLower(path.Ext(name))] }
func isArchive(name string) bool { return archiveExt[strings.ToLower(path.Ext(name))] }

type torrentFile struct {
	Name   string `json:"name"`
	Length int64  `json:"length"`
}

type fileStat struct {
	Wanted bool `json:"wanted"`
}

// riskyIn lists a download's programs and archives by their file names, and the programs' indices.
func riskyIn(files []torrentFile) (programs, archives []string, idx []int) {
	for i, f := range files {
		switch {
		case isProgram(f.Name):
			programs = append(programs, path.Base(f.Name))
			idx = append(idx, i)
		case isArchive(f.Name):
			archives = append(archives, path.Base(f.Name))
		}
	}
	return programs, archives, idx
}

func hasVideo(files []torrentFile) bool {
	for _, f := range files {
		if media.IsVideo(f.Name) {
			return true
		}
	}
	return false
}

// skipPrograms tells the torrent app not to fetch the programs in a film or series download. A download with no
// video at all is left alone: it isn't a film, and skipping everything would leave nothing.
func skipPrograms(c *torrentClient, id int, files []torrentFile, stats []fileStat) (skipped []string) {
	if !hasVideo(files) {
		return nil
	}
	var idx []int
	for i, f := range files {
		if isProgram(f.Name) && (i >= len(stats) || stats[i].Wanted) {
			idx = append(idx, i)
			skipped = append(skipped, path.Base(f.Name))
		}
	}
	if len(idx) == 0 {
		return nil
	}
	if c.call("torrent-set", map[string]any{"ids": []int{id}, "files-unwanted": idx}, nil) != nil {
		return nil
	}
	return skipped
}

// removePrograms deletes a download's programs from the drive, and only those: each must belong to the download,
// sit inside Movies or TV Shows, and have a program's extension.
func (s *server) removePrograms(c *torrentClient, id int) (int, error) {
	var res struct {
		Torrents []struct {
			ID          int           `json:"id"`
			DownloadDir string        `json:"downloadDir"`
			Files       []torrentFile `json:"files"`
		} `json:"torrents"`
	}
	if err := c.call("torrent-get", map[string]any{"ids": []int{id}, "fields": []string{"id", "downloadDir", "files"}}, &res); err != nil {
		return 0, err
	}
	found := -1
	for i, t := range res.Torrents {
		if t.ID == id {
			found = i
		}
	}
	if found < 0 {
		return 0, httpError{Code: http.StatusNotFound, Msg: "That download doesn't exist."}
	}
	t := res.Torrents[found]
	folder := path.Base(t.DownloadDir)
	if media.Dirs[folder] == "" {
		return 0, httpError{Code: http.StatusBadRequest, Msg: "That download isn't in the media library."}
	}
	removed := 0
	for _, f := range t.Files {
		if !isProgram(f.Name) {
			continue
		}
		p, err := safePath(folder + "/" + f.Name)
		if err != nil {
			continue
		}
		if err := s.root.Remove(p); err == nil {
			removed++
		} else if !errors.Is(err, fs.ErrNotExist) {
			return removed, err
		}
	}
	// Don't fetch them again if the download is resumed.
	_, _, idx := riskyIn(t.Files)
	if len(idx) > 0 {
		_ = c.call("torrent-set", map[string]any{"ids": []int{id}, "files-unwanted": idx}, nil)
	}
	s.changed()
	return removed, nil
}
