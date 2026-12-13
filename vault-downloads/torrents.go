package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"vault/statefile"

	"vault/helpers"
	"vault/media"
)

// Downloads: Vault drives the Transmission torrent daemon on this Pi over its local control port. You add magnet links
// or .torrent files yourself. Each goes to the film or series library, whichever it is; nobody has to say.

type torrentClient struct {
	url, user, pass string
	mu              sync.Mutex
	session         string
	http            *http.Client
}

func loadTorrentClient(state string) *torrentClient {
	c, _ := statefile.TorrentsFile(state).Load()
	if c.URL == "" {
		return nil
	}
	return &torrentClient{url: c.URL, user: c.User, pass: c.Pass, http: &http.Client{Timeout: 15 * time.Second}}
}

// call speaks Transmission's RPC: the first request is refused with a session id to send back, which guards it
// against cross-site requests.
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
			return fmt.Errorf("transmission answered %d", res.StatusCode)
		}
		var reply struct {
			Result    string          `json:"result"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(data, &reply); err != nil {
			return err
		}
		if reply.Result != "success" {
			return httpError{Code: http.StatusBadRequest, Msg: "The torrent app said: " + reply.Result}
		}
		if out != nil {
			return json.Unmarshal(reply.Arguments, out)
		}
		return nil
	}
	return errors.New("transmission session refused")
}

type torrentInfo struct {
	ID          int           `json:"id"`
	Name        string        `json:"name"`
	Status      int           `json:"status"`
	PercentDone float64       `json:"percentDone"`
	RateDown    int64         `json:"rateDownload"`
	RateUp      int64         `json:"rateUpload"`
	ETA         int64         `json:"eta"`
	SizeWanted  int64         `json:"sizeWhenDone"`
	DownloadDir string        `json:"downloadDir"`
	Error       int           `json:"error"`
	ErrorString string        `json:"errorString"`
	Peers       int           `json:"peersConnected"`
	Ratio       float64       `json:"uploadRatio"`
	Added       int64         `json:"addedDate"`
	Done        int64         `json:"doneDate"`
	MetaDone    float64       `json:"metadataPercentComplete"`
	Files       []torrentFile `json:"files"`
	FileStats   []fileStat    `json:"fileStats"`
}

func (s *server) torrents() (*torrentClient, error) {
	if s.torrentClient == nil {
		s.torrentClient = loadTorrentClient(s.cfg.state)
	}
	if s.torrentClient == nil {
		return nil, httpError{Code: http.StatusServiceUnavailable, Msg: "Downloads aren't set up on this NAS."}
	}
	return s.torrentClient, nil
}

// tuneTorrents caps how many peers downloads talk to at once: past a few dozen, the Pi's one slow core spends more on
// bookkeeping than it gains in speed. Transmission keeps the setting, so this only needs to land once per start.
func (s *server) tuneTorrents(ctx context.Context) {
	for try := 0; try < 20 && ctx.Err() == nil; try++ {
		if c, err := s.torrents(); err == nil && c.call("session-set", map[string]any{"peer-limit-global": 60, "peer-limit-per-torrent": 30}, nil) == nil {
			return
		}
		select {
		case <-ctx.Done():
		case <-time.After(30 * time.Second):
		}
	}
}

func (s *server) handleTorrents(w http.ResponseWriter, r *http.Request) error {
	c, err := s.torrents()
	if err != nil {
		return err
	}
	var res struct {
		Torrents []torrentInfo `json:"torrents"`
	}
	fields := []string{"id", "name", "status", "percentDone", "rateDownload", "rateUpload", "eta", "downloadDir",
		"sizeWhenDone", "error", "errorString", "peersConnected", "uploadRatio", "addedDate", "doneDate", "metadataPercentComplete", "files", "fileStats"}
	if err := c.call("torrent-get", map[string]any{"fields": fields}, &res); err != nil {
		var he httpError
		if errors.As(err, &he) {
			return err
		}
		return httpError{Code: http.StatusServiceUnavailable, Msg: "The torrent app isn't running."}
	}
	out := make([]map[string]any, 0, len(res.Torrents))
	done := 0
	for _, t := range res.Torrents {
		folder := strings.TrimPrefix(strings.TrimPrefix(t.DownloadDir, s.cfg.root), "/")
		if t.PercentDone >= 1 {
			done++
		}
		// Programs still to be fetched or already on the drive, and ones skipped; archives are only pointed out.
		var programs, skipped []string
		for i, f := range t.Files {
			if !isProgram(f.Name) {
				continue
			}
			if i < len(t.FileStats) && !t.FileStats[i].Wanted {
				skipped = append(skipped, path.Base(f.Name))
			} else {
				programs = append(programs, path.Base(f.Name))
			}
		}
		_, archives, _ := riskyIn(t.Files)
		out = append(out, map[string]any{"programs": programs, "skipped": skipped, "archives": archives, "id": t.ID, "name": t.Name, "status": t.Status, "progress": t.PercentDone,
			"down": t.RateDown, "up": t.RateUp, "eta": t.ETA, "size": t.SizeWanted, "kind": media.Dirs[folder], "error": t.ErrorString,
			"peers": t.Peers, "ratio": t.Ratio, "added": t.Added, "metadata": t.MetaDone})
	}
	// A download that finished since last time: the file lists and the TV's Library should notice at once.
	if done != s.torrentsDone {
		s.torrentsDone = done
		s.changed()
	}
	helpers.WriteJSON(w, map[string]any{"torrents": out})
	return nil
}

func (s *server) handleTorrentAdd(w http.ResponseWriter, r *http.Request) error {
	c, err := s.torrents()
	if err != nil {
		return err
	}
	var req struct {
		Magnet, File, Kind string
	}
	if err := helpers.ReadJSONUpTo(r, &req, 4<<20); err != nil { // a .torrent file, inside
		return err
	}
	args := map[string]any{}
	switch {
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
	name, dup, err := s.addTorrent(c, args, req.Kind)
	if err != nil {
		return err
	}
	helpers.WriteJSON(w, map[string]any{"name": name, "duplicate": dup})
	return nil
}

// addTorrent hands a download to Transmission, into the film or series library: the kind given, where the film
// database knew, or else what its name suggests. A series taken for a film is moved when it finishes and its
// episodes can be seen.
func (s *server) addTorrent(c *torrentClient, args map[string]any, kind string) (string, bool, error) {
	name, dup, _, err := s.addTorrentID(c, args, kind)
	return name, dup, err
}

// addTorrentID adds a download, saying which one it is (an existing one when it's already there).
func (s *server) addTorrentID(c *torrentClient, args map[string]any, kind string) (string, bool, int, error) {
	known := kind == "movie" || kind == "tv"
	if !known {
		kind = "movie"
		if fn, _ := args["filename"].(string); fn != "" {
			if u, err := url.Parse(fn); err == nil {
				kind = media.GuessKind(u.Query().Get("dn"))
			}
		}
	}
	if err := s.root.MkdirAll(media.Dir(kind), 0o755); err != nil {
		return "", false, 0, err
	}
	args["download-dir"] = filepath.Join(s.cfg.root, media.Dir(kind))
	var res struct {
		Added *struct {
			ID   int
			Name string
		} `json:"torrent-added"`
		Duplicate *struct {
			ID   int
			Name string
		} `json:"torrent-duplicate"`
	}
	if err := c.call("torrent-add", args, &res); err != nil {
		var he httpError
		if errors.As(err, &he) {
			return "", false, 0, err
		}
		return "", false, 0, httpError{Code: http.StatusServiceUnavailable, Msg: "The torrent app isn't running."}
	}
	if res.Duplicate != nil {
		return res.Duplicate.Name, true, res.Duplicate.ID, nil
	}
	if res.Added == nil {
		return "", false, 0, nil
	}
	ids := []int{res.Added.ID}
	// No seeding once it's complete: it keeps the drive busy and warm for hours. Set on each download
	// as well as in the torrent app's settings, so a reset of those can't bring seeding back.
	_ = c.call("torrent-set", map[string]any{"ids": ids, "seedRatioMode": 1, "seedRatioLimit": 0}, nil)
	if g := media.GuessKind(res.Added.Name); !known && g != kind {
		_ = c.call("torrent-set-location", map[string]any{"ids": ids, "location": filepath.Join(s.cfg.root, media.Dir(g)), "move": true}, nil)
	}
	s.changed()
	return res.Added.Name, false, res.Added.ID, nil
}

func (s *server) handleTorrentAction(w http.ResponseWriter, r *http.Request) error {
	c, err := s.torrents()
	if err != nil {
		return err
	}
	var req struct {
		ID     int
		Action string
		Kind   string
	}
	if err := readJSON(r, &req); err != nil {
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
		s.changed()
	case "remove-programs":
		n, err := s.removePrograms(c, req.ID)
		if err != nil {
			return err
		}
		helpers.WriteJSON(w, map[string]int{"removed": n})
		return nil
	case "move": // between films and series, if it was sorted wrongly; Transmission moves the files itself
		if req.Kind != "movie" && req.Kind != "tv" {
			return httpError{Code: http.StatusBadRequest, Msg: "Downloads go to films or series."}
		}
		if err := s.root.MkdirAll(media.Dir(req.Kind), 0o755); err != nil {
			return err
		}
		err = c.call("torrent-set-location", map[string]any{"ids": []int{req.ID}, "location": filepath.Join(s.cfg.root, media.Dir(req.Kind)), "move": true}, nil)
		s.changed()
	default:
		return httpError{Code: http.StatusBadRequest, Msg: "Unknown action."}
	}
	if err != nil {
		var he httpError
		if errors.As(err, &he) {
			return err
		}
		return httpError{Code: http.StatusServiceUnavailable, Msg: "The torrent app isn't running."}
	}
	helpers.WriteJSON(w, map[string]bool{"ok": true})
	return nil
}

// forgetDownloads takes downloads off the list once what they brought is in the Trash, rather than leave them saying
// their files are missing. The files stay in the Trash, to restore.
func (s *server) forgetDownloads(gone []string) {
	c, err := s.torrents()
	if err != nil {
		return
	}
	var res struct {
		Torrents []struct {
			ID          int    `json:"id"`
			Name        string `json:"name"`
			DownloadDir string `json:"downloadDir"`
		} `json:"torrents"`
	}
	if c.call("torrent-get", map[string]any{"fields": []string{"id", "name", "downloadDir"}}, &res) != nil {
		return
	}
	var ids []int
	for _, t := range res.Torrents {
		p := strings.TrimPrefix(strings.TrimPrefix(t.DownloadDir, s.cfg.root), "/") + "/" + t.Name
		if slices.ContainsFunc(gone, func(g string) bool { return under(p, g) || under(g, p) }) {
			ids = append(ids, t.ID)
		}
	}
	if len(ids) > 0 {
		_ = c.call("torrent-remove", map[string]any{"ids": ids, "delete-local-data": false}, nil)
		s.changed()
	}
}
