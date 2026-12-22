package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Downloads: the add-on drives the Transmission torrent daemon on this Pi over its local control port. A download
// is a magnet link or .torrent file the owner adds, or a search result they pick; each goes to the film or series
// library, whichever it is, without anyone having to say.

// The library's folders on the drive, and what each holds.
const (
	moviesDir = ".nas_movies"
	showsDir  = ".nas_tvshows"
)

var libraryKind = map[string]string{moviesDir: "movie", showsDir: "tv"}

// Fake film torrents often carry a program ("Codec.exe", "Play Movie.lnk") or a locked archive instead of, or next
// to, the film. Films never need either, so programs in a download that has video are skipped before they download,
// and anything already on the drive is flagged and can be removed.
var programExt = map[string]bool{
	".exe": true, ".msi": true, ".bat": true, ".cmd": true, ".com": true, ".scr": true, ".pif": true, ".lnk": true,
	".vbs": true, ".vbe": true, ".js": true, ".jse": true, ".wsf": true, ".wsh": true, ".ps1": true, ".hta": true,
	".jar": true, ".apk": true, ".dmg": true, ".pkg": true, ".app": true, ".sh": true, ".reg": true, ".cpl": true,
	".dll": true, ".url": true,
}

var archiveExt = map[string]bool{".zip": true, ".rar": true, ".7z": true, ".tar": true, ".gz": true}

type torrentFile struct {
	Name   string `json:"name"`
	Length int64  `json:"length"`
}

type fileStat struct {
	Wanted bool `json:"wanted"`
}

// torrentClient talks to Transmission, as torrents.json says (written by hand when it's installed, README.md).
type torrentClient struct {
	url, user, pass string
	mu              sync.Mutex
	session         string
	http            *http.Client
}

// client is the download client, read from torrents.json the first time it's needed.
func (s *server) client() (*torrentClient, error) {
	if s.torrentClient == nil {
		var c struct{ URL, User, Pass string }
		if s.readState("torrents.json", &c) && c.URL != "" {
			s.torrentClient = &torrentClient{url: c.URL, user: c.User, pass: c.Pass, http: &http.Client{Timeout: 15 * time.Second}}
		}
	}
	if s.torrentClient == nil {
		return nil, httpError{Code: http.StatusServiceUnavailable, Msg: "Downloads aren't set up on this NAS."}
	}
	return s.torrentClient, nil
}

// call speaks Transmission's RPC: the first request is refused with a session id to send back, which guards it
// against cross-site requests. A failure the torrent app explains is an httpError; not reaching it is any other error.
func (c *torrentClient) call(method string, args, out any) error {
	body, _ := json.Marshal(map[string]any{"method": method, "arguments": args})
	for try := 0; try < 2; try++ {
		req, err := http.NewRequest("POST", c.url, bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.SetBasicAuth(c.user, c.pass)
		c.mu.Lock()
		req.Header.Set("X-Transmission-Session-Id", c.session)
		c.mu.Unlock()
		res, err := c.http.Do(req)
		if err != nil {
			return err
		}
		data, _ := io.ReadAll(io.LimitReader(res.Body, 8<<20))
		res.Body.Close()
		if res.StatusCode == http.StatusConflict {
			c.mu.Lock()
			c.session = res.Header.Get("X-Transmission-Session-Id")
			c.mu.Unlock()
			continue
		}
		if res.StatusCode != http.StatusOK {
			return fmt.Errorf("transmission answered %d to %s", res.StatusCode, method)
		}
		var reply struct {
			Result    string          `json:"result"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(data, &reply); err != nil {
			return err
		}
		if reply.Result != "success" {
			log.Printf("[torrents] the torrent app refused %s: %s", method, reply.Result)
			return httpError{Code: http.StatusBadRequest, Msg: "The torrent app said: " + reply.Result}
		}
		if out != nil {
			return json.Unmarshal(reply.Arguments, out)
		}
		return nil
	}
	return errors.New("transmission session refused")
}

// notRunning turns a failure to reach the torrent app into words; one it explained stays as it said.
func notRunning(err error) error {
	var he httpError
	if err == nil || errors.As(err, &he) {
		return err
	}
	log.Printf("[torrents] error: the torrent app isn't answering: %v", err)
	return httpError{Code: http.StatusServiceUnavailable, Msg: "The torrent app isn't running."}
}

// torrents is everything done to downloads:
//   - GET  /api/torrents: the list, with any programs they carry;
//   - POST /api/torrents/add: a magnet link or .torrent file the owner gives;
//   - POST /api/torrent-search/get: a picked search result, or just one episode out of a pack;
//   - POST /api/torrents/action: pause, resume, remove (keeping files), delete, remove programs, or move between
//     films and series;
//   - POST /api/torrents/queue: the download queue, for everyone with media: move one (top, up, down, or to a place),
//     pause or resume it, or take one still downloading off (its part-downloaded files go too);
//   - POST /internal/forget: V-alt saying what went to the Trash, so those downloads leave the list.
func (s *server) torrents(w http.ResponseWriter, r *http.Request) error {
	if r.URL.Path == "/internal/forget" && !s.fromVault(r) {
		return httpError{Code: http.StatusForbidden, Msg: "Forbidden"}
	}
	c, err := s.client()
	if err != nil {
		return err
	}
	switch r.URL.Path {
	case "/api/torrents":
		var res struct {
			Torrents []struct {
				ID          int           `json:"id"`
				Name        string        `json:"name"`
				Status      int           `json:"status"`
				PercentDone float64       `json:"percentDone"`
				RateDown    int64         `json:"rateDownload"`
				RateUp      int64         `json:"rateUpload"`
				ETA         int64         `json:"eta"`
				SizeWanted  int64         `json:"sizeWhenDone"`
				DownloadDir string        `json:"downloadDir"`
				ErrorString string        `json:"errorString"`
				Peers       int           `json:"peersConnected"`
				Ratio       float64       `json:"uploadRatio"`
				Added       int64         `json:"addedDate"`
				MetaDone    float64       `json:"metadataPercentComplete"`
				Queue       int           `json:"queuePosition"`
				Stalled     bool          `json:"isStalled"`
				Files       []torrentFile `json:"files"`
				FileStats   []fileStat    `json:"fileStats"`
			} `json:"torrents"`
		}
		fields := []string{"id", "name", "status", "percentDone", "rateDownload", "rateUpload", "eta", "downloadDir",
			"sizeWhenDone", "error", "errorString", "peersConnected", "uploadRatio", "addedDate", "doneDate", "metadataPercentComplete", "queuePosition", "isStalled", "files", "fileStats"}
		if err := c.call("torrent-get", map[string]any{"fields": fields}, &res); err != nil {
			return notRunning(err)
		}
		out := make([]map[string]any, 0, len(res.Torrents))
		done := 0
		for _, t := range res.Torrents {
			if t.PercentDone >= 1 {
				done++
			}
			// Programs still to be fetched or already on the drive, and ones skipped; archives are only pointed out.
			programs, skipped, archives := []string(nil), []string(nil), []string(nil)
			for i, f := range t.Files {
				switch ext := strings.ToLower(path.Ext(f.Name)); {
				case programExt[ext] && i < len(t.FileStats) && !t.FileStats[i].Wanted:
					skipped = append(skipped, path.Base(f.Name))
				case programExt[ext]:
					programs = append(programs, path.Base(f.Name))
				case archiveExt[ext]:
					archives = append(archives, path.Base(f.Name))
				}
			}
			folder := strings.TrimPrefix(strings.TrimPrefix(t.DownloadDir, s.cfg.root), "/")
			out = append(out, map[string]any{"programs": programs, "skipped": skipped, "archives": archives, "id": t.ID, "name": t.Name,
				"status": t.Status, "progress": t.PercentDone, "down": t.RateDown, "up": t.RateUp, "eta": t.ETA, "size": t.SizeWanted,
				"kind": libraryKind[folder], "error": t.ErrorString, "peers": t.Peers, "ratio": t.Ratio, "added": t.Added, "metadata": t.MetaDone,
				"queue": t.Queue, "stalled": t.Stalled})
		}
		// A download that finished since last time: the file lists and the TV's Library should notice at once.
		if done != s.torrentsDone {
			s.torrentsDone = done
			go s.tell("/internal/changed", nil)
		}
		writeJSON(w, http.StatusOK, map[string]any{"torrents": out, "summary": summarize(out)})
		return nil

	case "/internal/forget":
		// What went to the Trash takes its downloads off the list, rather than leave them saying their files are
		// missing. The files stay in the Trash, to restore.
		var gone []string
		if err := readJSON(r, &gone, 1<<20); err != nil {
			return err
		}
		var res struct {
			Torrents []struct {
				ID          int    `json:"id"`
				Name        string `json:"name"`
				DownloadDir string `json:"downloadDir"`
			} `json:"torrents"`
		}
		if err := c.call("torrent-get", map[string]any{"fields": []string{"id", "name", "downloadDir"}}, &res); err != nil {
			return notRunning(err)
		}
		var ids []int
		for _, t := range res.Torrents {
			p := strings.TrimPrefix(strings.TrimPrefix(t.DownloadDir, s.cfg.root), "/") + "/" + t.Name
			if slices.ContainsFunc(gone, func(g string) bool { return p == g || strings.HasPrefix(p, g+"/") || strings.HasPrefix(g, p+"/") }) {
				ids = append(ids, t.ID)
			}
		}
		if len(ids) > 0 {
			if err := c.call("torrent-remove", map[string]any{"ids": ids, "delete-local-data": false}, nil); err != nil {
				return notRunning(err)
			}
			log.Printf("[torrents] %d download(s) left the list, their files in the Trash: %q", len(ids), gone)
			go s.tell("/internal/changed", nil)
		}
		w.WriteHeader(http.StatusNoContent)
		return nil

	case "/api/torrents/queue":
		var req struct {
			ID     int
			Action string
			To     int // for "place": the place in the queue, from 0
		}
		if err := readJSON(r, &req, 64<<10); err != nil {
			return err
		}
		if req.ID <= 0 {
			return httpError{Code: http.StatusBadRequest, Msg: "That download doesn't exist."}
		}
		ids := []int{req.ID}
		switch req.Action {
		case "top", "up", "down", "bottom":
			err = c.call("queue-move-"+req.Action, map[string]any{"ids": ids}, nil)
		case "place":
			if req.To < 0 {
				return httpError{Code: http.StatusBadRequest, Msg: "That isn't a place in the queue."}
			}
			err = c.call("torrent-set", map[string]any{"ids": ids, "queuePosition": req.To}, nil)
		case "pause":
			err = c.call("torrent-stop", map[string]any{"ids": ids}, nil)
		case "resume":
			err = c.call("torrent-start", map[string]any{"ids": ids}, nil)
		case "remove":
			// Only one still on its way: a finished one is in the library, and taken away there.
			var res struct {
				Torrents []struct {
					PercentDone float64 `json:"percentDone"`
				} `json:"torrents"`
			}
			if err := c.call("torrent-get", map[string]any{"ids": ids, "fields": []string{"percentDone"}}, &res); err != nil {
				return notRunning(err)
			}
			if len(res.Torrents) == 0 {
				return httpError{Code: http.StatusNotFound, Msg: "That download isn't there any more."}
			}
			if res.Torrents[0].PercentDone >= 1 {
				return httpError{Code: http.StatusBadRequest, Msg: "That one has finished: it's in the library."}
			}
			err = c.call("torrent-remove", map[string]any{"ids": ids, "delete-local-data": true}, nil)
		default:
			return httpError{Code: http.StatusBadRequest, Msg: "That can't be done to a download."}
		}
		if err != nil {
			return notRunning(err)
		}
		log.Printf("[queue] download %d: %s %d", req.ID, req.Action, req.To)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return nil

	case "/api/torrents/action":
		var req struct {
			ID     int
			Action string
			Kind   string
		}
		if err := readJSON(r, &req, 64<<10); err != nil {
			return err
		}
		if req.ID <= 0 {
			return httpError{Code: http.StatusBadRequest, Msg: "That download doesn't exist."}
		}
		ids := map[string]any{"ids": []int{req.ID}}
		switch req.Action {
		case "pause":
			err = c.call("torrent-stop", ids, nil)
		case "resume":
			err = c.call("torrent-start", ids, nil)
		case "remove": // keeps the downloaded files
			err = c.call("torrent-remove", map[string]any{"ids": []int{req.ID}, "delete-local-data": false}, nil)
		case "delete": // removes the files too
			err = c.call("torrent-remove", map[string]any{"ids": []int{req.ID}, "delete-local-data": true}, nil)
			go s.tell("/internal/changed", nil)
		case "move": // between films and series, if it was sorted wrongly; Transmission moves the files itself
			if req.Kind != "movie" && req.Kind != "tv" {
				return httpError{Code: http.StatusBadRequest, Msg: "Downloads go to films or series."}
			}
			dir := map[string]string{"movie": moviesDir, "tv": showsDir}[req.Kind]
			if err := s.root.MkdirAll(dir, 0o755); err != nil {
				return err
			}
			err = c.call("torrent-set-location", map[string]any{"ids": []int{req.ID}, "location": filepath.Join(s.cfg.root, dir), "move": true}, nil)
			go s.tell("/internal/changed", nil)
		case "remove-programs":
			// Deletes a download's programs from the drive, and only those: each must belong to the download, sit
			// inside Movies or TV Shows, and have a program's extension.
			var res struct {
				Torrents []struct {
					ID          int           `json:"id"`
					DownloadDir string        `json:"downloadDir"`
					Files       []torrentFile `json:"files"`
				} `json:"torrents"`
			}
			if err := c.call("torrent-get", map[string]any{"ids": []int{req.ID}, "fields": []string{"id", "downloadDir", "files"}}, &res); err != nil {
				return notRunning(err)
			}
			found := -1
			for i, t := range res.Torrents {
				if t.ID == req.ID {
					found = i
				}
			}
			if found < 0 {
				return httpError{Code: http.StatusNotFound, Msg: "That download doesn't exist."}
			}
			t := res.Torrents[found]
			folder := path.Base(t.DownloadDir)
			if libraryKind[folder] == "" {
				return httpError{Code: http.StatusBadRequest, Msg: "That download isn't in the media library."}
			}
			removed := 0
			var programs []int
			for i, f := range t.Files {
				if !programExt[strings.ToLower(path.Ext(f.Name))] {
					continue
				}
				programs = append(programs, i)
				p, err := safePath(folder + "/" + f.Name)
				if err != nil {
					continue
				}
				if err := s.root.Remove(p); err == nil {
					removed++
					log.Printf("[torrents] removed the program %s", p)
				} else if !errors.Is(err, fs.ErrNotExist) {
					return err
				}
			}
			if len(programs) > 0 { // not fetched again if the download is resumed
				_ = c.call("torrent-set", map[string]any{"ids": []int{req.ID}, "files-unwanted": programs}, nil)
			}
			go s.tell("/internal/changed", nil)
			writeJSON(w, http.StatusOK, map[string]int{"removed": removed})
			return nil
		default:
			return httpError{Code: http.StatusBadRequest, Msg: "Unknown action."}
		}
		if err != nil {
			return notRunning(err)
		}
		log.Printf("[torrents] %s download %d %s", req.Action, req.ID, req.Kind)
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return nil
	}

	// Adding: a magnet link or .torrent file the owner gives (/api/torrents/add), or a picked search result
	// (/api/torrent-search/get), maybe for just one episode out of a pack.
	var req struct {
		Magnet, File, Link, Kind string
		// Episode: just this episode's file out of a pack, by its number straight through, or its season and
		// number (any of a few ways it may be named).
		Episode *struct {
			Absolute int
			Pairs    []struct{ Season, Episode int }
		}
		// Check: only find the episode's file and say which it is; nothing is downloaded and the pack goes again.
		Check bool
	}
	if err := readJSON(r, &req, 4<<20); err != nil { // a .torrent file comes inside
		return err
	}
	args := map[string]any{}
	switch {
	case r.URL.Path == "/api/torrent-search/get" && strings.HasPrefix(req.Link, "magnet:"):
		args["filename"] = req.Link
	case r.URL.Path == "/api/torrent-search/get":
		// A web link is only fetched from the search service itself, which hands them out, so a result can't make
		// the NAS fetch from anywhere else. The site may answer with a .torrent file or redirect to a magnet link,
		// so redirects are followed here, one at a time.
		b, err := s.backend()
		if err != nil {
			return err
		}
		link, err := url.Parse(req.Link)
		base, _ := url.Parse(b.URL)
		if err != nil || (link.Scheme != "http" && link.Scheme != "https") || link.Host != base.Host {
			log.Printf("[torrents] refused a link that didn't come from the search service: %q", req.Link)
			return httpError{Code: http.StatusBadRequest, Msg: "That link didn't come from your search."}
		}
		client := &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		next := link.String()
		for hop := 0; ; hop++ {
			res, err := client.Get(next)
			if err != nil || hop == 6 {
				log.Printf("[torrents] error: fetching a result's torrent: %v (hop %d)", err, hop)
				return httpError{Code: http.StatusBadGateway, Msg: "The site didn't hand over that torrent."}
			}
			if res.StatusCode >= 300 && res.StatusCode < 400 {
				loc := res.Header.Get("Location")
				res.Body.Close()
				if strings.HasPrefix(loc, "magnet:") {
					args["filename"] = loc
					break
				}
				u, err := res.Request.URL.Parse(loc)
				if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
					return httpError{Code: http.StatusBadGateway, Msg: "The site didn't hand over that torrent."}
				}
				next = u.String()
				continue
			}
			data, _ := io.ReadAll(io.LimitReader(res.Body, 5<<20))
			res.Body.Close()
			if res.StatusCode != http.StatusOK || len(data) == 0 || data[0] != 'd' || !bytes.Contains(data, []byte("4:info")) {
				return httpError{Code: http.StatusBadGateway, Msg: "The site didn't hand over that torrent."}
			}
			args["metainfo"] = base64.StdEncoding.EncodeToString(data)
			break
		}
	case req.Magnet != "":
		u, err := url.Parse(strings.TrimSpace(req.Magnet))
		if err != nil || u.Scheme != "magnet" || !strings.Contains(u.RawQuery, "xt=urn:bt") {
			return httpError{Code: http.StatusBadRequest, Msg: "That isn't a magnet link."}
		}
		args["filename"] = u.String()
	case req.File != "":
		data, err := base64.StdEncoding.DecodeString(req.File)
		// A .torrent file is a bencoded dictionary with an info section.
		if err != nil || len(data) == 0 || data[0] != 'd' || !bytes.Contains(data, []byte("4:info")) {
			return httpError{Code: http.StatusBadRequest, Msg: "That isn't a .torrent file."}
		}
		args["metainfo"] = req.File
	default:
		return httpError{Code: http.StatusBadRequest, Msg: "Paste a magnet link or choose a .torrent file."}
	}

	// Into the film or series library: the kind given (the film database knew), or else what its name suggests. A
	// series taken for a film moves when it finishes and its episodes can be seen.
	kind, known := req.Kind, req.Kind == "movie" || req.Kind == "tv"
	if !known {
		kind = "movie"
		if fn, _ := args["filename"].(string); fn != "" {
			if u, err := url.Parse(fn); err == nil {
				kind = guessKind(u.Query().Get("dn"))
			}
		}
	}
	dir := map[string]string{"movie": moviesDir, "tv": showsDir}[kind]
	if err := s.root.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	args["download-dir"] = filepath.Join(s.cfg.root, dir)
	var added struct {
		Added *struct {
			ID   int
			Name string
		} `json:"torrent-added"`
		Duplicate *struct {
			ID   int
			Name string
		} `json:"torrent-duplicate"`
	}
	if err := c.call("torrent-add", args, &added); err != nil {
		return notRunning(err)
	}
	name, id, dup := "", 0, added.Duplicate != nil
	if dup {
		name, id = added.Duplicate.Name, added.Duplicate.ID
		log.Printf("[torrents] %q was already downloading (%d)", name, id)
	} else if added.Added != nil {
		name, id = added.Added.Name, added.Added.ID
		// No seeding once it's complete: it keeps the drive busy and warm for hours. Set on each download as well as
		// in the torrent app's settings, so a reset of those can't bring seeding back.
		_ = c.call("torrent-set", map[string]any{"ids": []int{id}, "seedRatioMode": 1, "seedRatioLimit": 0}, nil)
		if g := guessKind(name); !known && g != kind {
			kind = g
			_ = c.call("torrent-set-location", map[string]any{"ids": []int{id}, "location": filepath.Join(s.cfg.root, map[string]string{"movie": moviesDir, "tv": showsDir}[g]), "move": true}, nil)
		}
		log.Printf("[torrents] downloading %q (%d) as %s", name, id, kind)
		go s.tell("/internal/changed", nil)
	}
	if req.Episode == nil || id <= 0 {
		writeJSON(w, http.StatusOK, map[string]any{"name": name, "duplicate": dup})
		return nil
	}

	// One episode out of a pack. A magnet's list of files only comes while it runs, so it runs, slowed to a trickle
	// (no more than a few hundred kilobytes of the other files) until the list arrives and every other file is
	// skipped. A pack that turns out not to have it is taken away again, unless it was already here.
	want := *req.Episode
	if !dup {
		_ = c.call("torrent-set", map[string]any{"ids": []int{id}, "downloadLimited": true, "downloadLimit": 64}, nil)
	}
	takeAway := func() {
		if !dup {
			_ = c.call("torrent-remove", map[string]any{"ids": []int{id}, "delete-local-data": true}, nil)
		}
	}
	var files []torrentFile
	for until := time.Now().Add(episodeWait); ; {
		var res struct {
			Torrents []struct {
				Files []torrentFile `json:"files"`
			} `json:"torrents"`
		}
		if err := c.call("torrent-get", map[string]any{"ids": []int{id}, "fields": []string{"files"}}, &res); err == nil && len(res.Torrents) > 0 && len(res.Torrents[0].Files) > 0 {
			files = res.Torrents[0].Files
			break
		}
		if time.Now().After(until) {
			takeAway()
			log.Printf("[torrents] %q: its list of files never arrived", name)
			return httpError{Code: http.StatusGatewayTimeout, Msg: "The pack's list of files didn't arrive. Nobody may be sharing it right now."}
		}
		time.Sleep(500 * time.Millisecond)
	}
	var keep, skip []int
	var file string
	var size int64
	numbered, zipped := false, false
	for i, f := range files {
		ext := strings.ToLower(path.Ext(f.Name))
		zipped = zipped || ext == ".rar" || ext == ".zip" || ext == ".7z" || (len(ext) == 4 && ext[1] == 'r' && ext[2] >= '0' && ext[2] <= '9')
		match := false
		if isVideo(f.Name) {
			_, _, season, episode := parseTitle(path.Base(f.Name))
			numbered = numbered || episode > 0
			match = episode > 0 && (want.Absolute > 0 && episode == want.Absolute && season <= 1 ||
				slices.ContainsFunc(want.Pairs, func(p struct{ Season, Episode int }) bool { return p.Season == season && p.Episode == episode }))
		}
		if match && file == "" {
			keep = append(keep, i)
			file, size = path.Base(f.Name), f.Length
		} else {
			skip = append(skip, i)
		}
	}
	if file == "" {
		takeAway()
		log.Printf("[torrents] %q doesn't have episode %+v (numbered %v, zipped %v)", name, want, numbered, zipped)
		// Its episodes are separate files and this isn't one of them: it isn't in the pack, whatever the pack's
		// name says. Zipped, or not split by episode: it may be in there, but only comes with the rest.
		if numbered && !zipped {
			return httpError{Code: http.StatusNotFound, Msg: "That pack doesn't have this episode after all."}
		}
		return httpError{Code: http.StatusUnprocessableEntity, Msg: "That pack isn't split into episodes, so it only comes whole."}
	}
	if req.Check {
		takeAway()
		log.Printf("[torrents] %q has the episode as %s", name, file)
		writeJSON(w, http.StatusOK, map[string]any{"name": name, "duplicate": false, "file": file, "size": size})
		return nil
	}
	set := map[string]any{"ids": []int{id}, "files-wanted": keep}
	if !dup && len(skip) > 0 {
		set["files-unwanted"] = skip
	}
	if err := c.call("torrent-set", set, nil); err != nil {
		return notRunning(err)
	}
	_ = c.call("torrent-start", map[string]any{"ids": []int{id}}, nil)
	if !dup {
		_ = c.call("torrent-set", map[string]any{"ids": []int{id}, "downloadLimited": false}, nil)
	}
	log.Printf("[torrents] downloading only %s out of %q", file, name)
	writeJSON(w, http.StatusOK, map[string]any{"name": name, "duplicate": false, "file": file, "size": size})
	return nil
}

// How long a pack's list of files may take to arrive; shorter in tests.
var episodeWait = 90 * time.Second

// checkDownloads looks at the download client once (every 15 seconds, from main): finished downloads are
// announced, filed as films or series, given subtitles, and taken off the list once announced; programs inside a
// film download are skipped as soon as its file list is known. What it has seen is kept in downloads-seen.json; the
// first look only learns what finished before, so turning the add-on on doesn't flood V-alt.
func (s *server) checkDownloads() {
	c, err := s.client()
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
	if err := c.call("torrent-get", map[string]any{"fields": []string{"id", "hashString", "name", "percentDone", "downloadDir", "files", "fileStats", "status"}}, &res); err != nil {
		return // the torrent app is off or starting; the list polls say so
	}
	var seen struct {
		Done     map[string]bool `json:"done"`
		Watching bool            `json:"watching"`
	}
	s.readState("downloads-seen.json", &seen)
	if seen.Done == nil {
		seen.Done = map[string]bool{}
	}
	type notice struct {
		ID    string `json:"id"`
		Time  int64  `json:"time"`
		Kind  string `json:"kind"`  // download, skipped
		Level string `json:"level"` // good, warning
		Title string `json:"title"`
		Body  string `json:"body,omitempty"`
		Link  string `json:"link,omitempty"`
	}
	var notices []notice
	var push []map[string]string
	link := map[string]string{"movie": "#/library/movies", "tv": "#/library/tv"}
	add := func(n notice, tag string) {
		n.Time = time.Now().Unix()
		n.ID = fmt.Sprintf("%d-%d", time.Now().UnixNano(), len(notices))
		if n.Link == "" {
			n.Link = link["movie"]
		}
		notices = append(notices, n)
		push = append(push, map[string]string{"title": n.Title, "body": n.Body, "tag": tag, "link": n.Link})
		log.Printf("[downloads] %s: %s", n.Title, n.Body)
	}
	// Finished downloads leave the list once announced: Media shows only what's still coming, and the files stay.
	var finished []int
	for _, t := range res.Torrents {
		if t.PercentDone >= 1 && t.Status == 0 && seen.Done[t.Hash] {
			finished = append(finished, t.ID)
		}
	}
	if len(finished) > 0 {
		_ = c.call("torrent-remove", map[string]any{"ids": finished, "delete-local-data": false}, nil)
		log.Printf("[downloads] %d finished download(s) left the list", len(finished))
	}
	for _, t := range res.Torrents {
		kind := libraryKind[filepath.Base(t.DownloadDir)]
		hasVideo := slices.ContainsFunc(t.Files, func(f torrentFile) bool { return isVideo(f.Name) })
		// Programs in a film download are skipped as soon as its file list is known. A download with no video at all
		// is left alone: it isn't a film, and skipping everything would leave nothing.
		if t.PercentDone < 1 && hasVideo {
			var idx []int
			var skipped []string
			for i, f := range t.Files {
				if programExt[strings.ToLower(path.Ext(f.Name))] && (i >= len(t.FileStats) || t.FileStats[i].Wanted) {
					idx = append(idx, i)
					skipped = append(skipped, path.Base(f.Name))
				}
			}
			if len(idx) > 0 && c.call("torrent-set", map[string]any{"ids": []int{t.ID}, "files-unwanted": idx}, nil) == nil {
				add(notice{Kind: "skipped", Level: "warning", Title: "Skipped a suspicious file",
					Body: fmt.Sprintf("%s came with %s. Films never need a program, so it won't be downloaded.", t.Name, strings.Join(skipped, ", ")),
					Link: link[kind]}, "skipped-"+t.Hash)
			}
		}
		if t.PercentDone < 1 || t.Hash == "" || seen.Done[t.Hash] {
			continue
		}
		seen.Done[t.Hash] = true
		go s.tell("/internal/changed", nil)
		if !seen.Watching {
			continue
		}
		// A series sorted as a film, by a name that didn't say: its episodes show now, so it moves.
		if kind == "movie" && slices.ContainsFunc(t.Files, func(f torrentFile) bool {
			return isVideo(f.Name) && reEpisode.MatchString(strings.NewReplacer("_", " ", ".", " ").Replace(path.Base(f.Name)))
		}) {
			kind = "tv"
			_ = c.call("torrent-set-location", map[string]any{"ids": []int{t.ID}, "location": filepath.Join(s.cfg.root, showsDir), "move": true}, nil)
			log.Printf("[downloads] %q turned out to be a series; moved to TV Shows", t.Name)
		}
		// Its subtitles are fetched by V-alt, and then go inside it. Short sample clips are left out.
		if kind != "" {
			var names []string
			for _, f := range t.Files {
				if !isSample(f.Name, f.Length) {
					names = append(names, f.Name)
				}
			}
			go s.tell("/internal/subtitles", map[string]any{"dir": filepath.Join(s.cfg.root, map[string]string{"movie": moviesDir, "tv": showsDir}[kind]), "files": names})
		}
		folder := map[string]string{"movie": "Movies", "tv": "TV Shows"}[kind]
		if folder == "" {
			folder = "your files"
		}
		name := t.Name
		if title, year, _, _ := parseTitle(t.Name + ".mkv"); title != "" {
			name = title
			if year != "" {
				name += " (" + year + ")"
			}
		}
		add(notice{Kind: "download", Level: "good", Title: "Download finished", Body: fmt.Sprintf("%s is ready in %s.", name, folder), Link: link[kind]}, "download-"+t.Hash)
	}
	seen.Watching = true
	if err := s.writeState("downloads-seen.json", seen, 0o644); err != nil {
		log.Printf("[downloads] error: can't save what was seen: %v", err)
	}
	if len(notices) > 0 {
		s.tell("/internal/notices", map[string]any{"items": notices, "push": push})
	}
}

// ---- Release names ----
//
// The same rules as V-alt's own (backend/media.go), which are tested against the same examples.

var (
	reSeries = regexp.MustCompile(`(?i)\bs\d{1,2}(?:[ -]?e\d{1,4})?\b|\bseasons?[ -]?\d|\bcomplete series\b|\b\d{1,2}x\d{2,3}\b`)
	// Anime is numbered straight through: "Tide Seekers - 1158 (1080p)", "Tide Seekers EP1158". The number must end
	// the name, or come before a bracket or a resolution, so "- 2.6GB" isn't an episode.
	reAnimeEp = regexp.MustCompile(`(?i)(?:\s-\s|\bep\s?|\be)(\d{1,4})(?:v\d)?(?:\s*$|\s*[\[(]|\s+\d{3,4}p\b)`)
	// More ways an episode is numbered: in words ("Episode 7"), a season and a number ("S01 - 05"), or, in a name
	// with a group's tag in front, a bare number before a bracket ("[Raws] Show 546 (TV)").
	reEpisodeWord   = regexp.MustCompile(`(?i)\b(?:episodes?|episodios?|cap[ií]tulos?|caps?|eps)\s+(\d{1,4})\b(?:\s*$|\s*[\[(]|\s+\d{3,4}p\b)`)
	reSeasonNumber  = regexp.MustCompile(`(?i)\bs(\d{1,2})\s+(?:-\s+)?(\d{1,3})(?:\s*$|\s*[\[(]|\s+\d{3,4}p\b)`)
	reGroupedNumber = regexp.MustCompile(`\s(\d{2,4})(?:v\d)?\s*[\[(]`)
	reEpisode       = regexp.MustCompile(`(?i)\bs(\d{1,2})[ ._-]?e(\d{1,4})\b|\b(\d{1,2})x(\d{2,3})\b`)
	reYear          = regexp.MustCompile(`[\[(]?\b((?:19|20)\d{2})\b[\])]?`)
	reGroup         = regexp.MustCompile(`^\s*\[[^\]]+\]`)
	reJunk          = regexp.MustCompile(`(?i)\b(2160p|1080p|720p|480p|4k|uhd|hdr|x264|x265|h ?264|h ?265|hevc|avc|bluray|blu ray|brrip|bdrip|web ?dl|webrip|web|hdrip|dvdrip|dvd|hdtv|remux|proper|repack|extended|unrated|imax|aac|ac3|dts|atmos|10bit|esub|hindi|english|dual audio|surround|stereo|5 1|7 1)\b`)
	reSpaces        = regexp.MustCompile(`\s+`)
	// Uploaders put adverts in front of the title: "www.site.org - Film (2026)" or "[GRP] Film". Only taken off
	// when a name is left behind.
	reSitePrefix = regexp.MustCompile(`^\s*(?:\[[^\]]*\]\s*|www\.[^\s_]+\s*(?:[-–:|]\s*)?)+`)
)

// guessKind tells a series from a film by its release name: "Show.S01E02", "Show S01 Complete", "Show Season 2".
func guessKind(name string) string {
	spaced := strings.NewReplacer("_", " ", ".", " ").Replace(name)
	if reSeries.MatchString(spaced) || reAnimeEp.MatchString(spaced+" ") {
		return "tv"
	}
	return "movie"
}

// parseTitle turns "Lanternfall.2010.1080p.BluRay.x264.mkv" into ("Lanternfall", "2010"), and "Show.S01E02" or
// "Show - 1158" into the show's title with its season and episode (an episode numbered straight through is filed as
// season 1).
func parseTitle(file string) (title, year string, season, episode int) {
	grouped := reGroup.MatchString(file)
	if rest := reSitePrefix.ReplaceAllString(file, ""); strings.TrimSpace(strings.TrimSuffix(rest, path.Ext(rest))) != "" {
		file = rest
	}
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
	isYear := func(n int) bool { return n >= 1900 && n <= 2099 }
	if m := reEpisode.FindStringSubmatchIndex(name); m != nil {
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
		season, episode = 1, number(m, 1)
		at(m[0])
	} else if m := reGroupedNumber.FindStringSubmatchIndex(name); grouped && m != nil && !isYear(number(m, 1)) {
		season, episode = 1, number(m, 1)
		at(m[0])
	}
	// The release year: one that has happened (or nearly), and the last such, as a year in a title comes first.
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
	name = strings.NewReplacer(".", " ", "_", " ", "[", " ", "]", " ", "(", " ", ")", " ").Replace(name)
	return strings.Trim(reSpaces.ReplaceAllString(name, " "), " -"), year, season, episode
}

// isSample says whether a video is a release's short sample clip: "sample" in its name and under 300 MB.
func isSample(name string, size int64) bool {
	return strings.Contains(strings.ToLower(name), "sample") && size < 300<<20
}

func isVideo(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".mp4", ".m4v", ".mov", ".webm", ".mkv", ".avi", ".3gp":
		return true
	}
	return false
}

// Vague searches: sites match words literally, so "sunfox" misses "Sun-Fox". Each search also tries the spellings
// people write the same name in: joined-up words split ("sun fox", "sun-fox") and split words joined. The word list
// is a plain English dictionary, so a name made of real words splits and anything else is left alone.

//go:embed words.txt.gz
var wordsGz []byte

var (
	wordsOnce sync.Once
	words     map[string]bool
)

// plainLetters writes accented letters plainly ("Pokémon" as "Pokemon"): sites spell names both ways.
var plainLetters = func() map[rune]string {
	m := map[rune]string{'ß': "ss", 'æ': "ae", 'Æ': "AE", 'œ': "oe", 'Œ': "OE", 'ø': "o", 'Ø': "O", 'ł': "l", 'Ł': "L", 'đ': "d", 'Đ': "D"}
	for base, accented := range map[string]string{
		"a": "àáâãäåāăą", "A": "ÀÁÂÃÄÅĀĂĄ", "c": "çćč", "C": "ÇĆČ", "e": "èéêëēėęě", "E": "ÈÉÊËĒĖĘĚ", "i": "ìíîïīį", "I": "ÌÍÎÏĪĮ",
		"n": "ñńň", "N": "ÑŃŇ", "o": "òóôõöōő", "O": "ÒÓÔÕÖŌŐ", "s": "śšş", "S": "ŚŠŞ", "u": "ùúûüūůű", "U": "ÙÚÛÜŪŮŰ",
		"y": "ýÿ", "Y": "ÝŸ", "z": "źżž", "Z": "ŹŻŽ", "r": "ř", "R": "Ř", "t": "ť", "T": "Ť", "g": "ğ", "G": "Ğ",
	} {
		for _, r := range accented {
			m[r] = base
		}
	}
	return m
}()

func fold(s string) string {
	var b strings.Builder
	for _, r := range s {
		if p, ok := plainLetters[r]; ok {
			b.WriteString(p)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// squash lowercases and drops everything but letters and digits: "Sun-Fox: No Way Back" -> "sunfoxnowayback".
func squash(s string) string {
	var b strings.Builder
	for _, r := range fold(strings.ToLower(s)) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r > 127 {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// queryVariants returns the search as typed plus up to two other spellings of it: written plainly when it has
// accents, apart, joined or hyphenated.
func queryVariants(q string) []string {
	q = strings.Join(strings.Fields(strings.ToLower(q)), " ")
	out := []string{q}
	if p := fold(q); p != q {
		out = append(out, p)
	}
	add := func(v string) {
		v = strings.TrimSpace(v)
		if v != "" && len(out) < 3 && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	if strings.Contains(q, "-") {
		add(strings.ReplaceAll(q, "-", " "))
		add(strings.ReplaceAll(q, "-", ""))
		return out
	}
	wordsOnce.Do(func() {
		words = map[string]bool{}
		zr, err := gzip.NewReader(bytes.NewReader(wordsGz))
		if err != nil {
			log.Printf("[search] error: the word list is unreadable: %v", err)
			return
		}
		sc := bufio.NewScanner(zr)
		for sc.Scan() {
			words[sc.Text()] = true
		}
	})
	isWord := func(w string) bool {
		return words[w] || (len(w) > 4 && strings.HasSuffix(w, "s") && words[w[:len(w)-1]])
	}
	spaced, hyphened, changed := []string{}, []string{}, false
	for _, tok := range strings.Fields(q) {
		// A joined-up word, broken into the fewest real words of 3+ letters, at most three. The whole token as one
		// piece isn't a split, even when it's a word itself ("moonman").
		n := len(tok)
		var parts []string
		if n >= 6 && n <= 30 {
			best := make([][]string, n+1)
			best[0] = []string{}
			for end := 3; end <= n; end++ {
				for start := 0; start <= end-3; start++ {
					if best[start] == nil || (start == 0 && end == n) || !isWord(tok[start:end]) {
						continue
					}
					cand := append(append([]string{}, best[start]...), tok[start:end])
					if best[end] == nil || len(cand) < len(best[end]) {
						best[end] = cand
					}
				}
			}
			if len(best[n]) >= 2 && len(best[n]) <= 3 {
				parts = best[n]
			}
		}
		if parts != nil {
			spaced = append(spaced, strings.Join(parts, " "))
			hyphened = append(hyphened, strings.Join(parts, "-"))
			changed = true
			continue
		}
		spaced = append(spaced, tok)
		hyphened = append(hyphened, tok)
	}
	if changed {
		add(strings.Join(hyphened, " "))
		add(strings.Join(spaced, " "))
	} else if f := strings.Fields(q); len(f) == 2 && len(f[0]) >= 3 && len(f[1]) >= 3 {
		// "sun fox" written apart: also as one word and hyphenated.
		add(f[0] + "-" + f[1])
		add(f[0] + f[1])
	}
	return out
}

// summary is how the downloads still on their way stand together, by the same rules the phone's and the TV's pages
// use (logic.js downloadState): for the app's notification, which has no page to work it out. Progress is weighted
// by size; eta is the longest left (-1: unknown); paused when every one is.
type summary struct {
	Count    int      `json:"count"`
	Progress float64  `json:"progress"`
	ETA      int64    `json:"eta"`
	Paused   bool     `json:"paused"`
	Names    []string `json:"names"`
}

func summarize(list []map[string]any) summary {
	sum := summary{ETA: -1, Paused: true, Names: []string{}}
	var size, got, plain float64
	for _, t := range list {
		p, _ := t["progress"].(float64)
		if p >= 1 || t["error"] != "" {
			continue
		}
		sum.Count++
		sum.Names = append(sum.Names, fmt.Sprint(t["name"]))
		sz, _ := t["size"].(int64)
		size += float64(sz)
		got += p * float64(sz)
		plain += p
		if eta, _ := t["eta"].(int64); eta > sum.ETA {
			sum.ETA = eta
		}
		if st, _ := t["status"].(int); st != 0 {
			sum.Paused = false
		}
	}
	switch {
	case sum.Count == 0:
		sum.Paused = false
	case size > 0:
		sum.Progress = got / size
	default:
		sum.Progress = plain / float64(sum.Count)
	}
	return sum
}
