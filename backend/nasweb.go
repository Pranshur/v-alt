package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"vault/helpers"
	"vault/media"
	"vault/nas"
)

// The NAS page's requests: backups, network drives and health, answered from what the nas package keeps.

func (s *server) handleBackupStatus(w http.ResponseWriter, r *http.Request) error {
	st := nas.LoadBackupState(s.cfg.state)
	// While a copy runs, what it's copying is what changed since the one before.
	since := st.Last
	if st.State == "running" || st.State == "failed" {
		since = st.Previous
	}
	leaveOut := map[string]string{media.MoviesDir: "Can be downloaded again", media.ShowsDir: "Can be downloaded again"}
	for _, p := range nas.BackupLeaveOut(s.cfg.root, s.cfg.state) {
		if _, ok := leaveOut[p]; !ok && !strings.HasPrefix(p, ".vault") && p != "lost+found" && !strings.HasPrefix(p, usersDir+"/") {
			leaveOut[p] = "Downloads, which can be fetched again"
		}
	}
	names := map[string]member{}
	for _, m := range loadMembers(s.cfg.state) {
		names[m.ID] = m
	}
	var areas []nas.BackupArea
	var waiting []nas.BackupWaiting
	waitingTotal, waitingBytes := 0, int64(0)
	// walk sizes one area, and notes what's changed since the last copy in an area that's backed up.
	walk := func(a *nas.BackupArea) {
		_ = fs.WalkDir(s.root.FS(), a.Path, func(p string, d fs.DirEntry, err error) error {
			if err != nil || r.Context().Err() != nil {
				return fs.SkipDir
			}
			if d.IsDir() && p != a.Path && strings.HasPrefix(d.Name(), ".vault") {
				return fs.SkipDir
			}
			if !d.Type().IsRegular() {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return nil
			}
			a.Size += info.Size()
			if a.In && info.ModTime().Unix() > since {
				a.Waiting++
				waitingTotal++
				waitingBytes += info.Size()
				// A person's files are theirs: counted and sized here, never named.
				if a.Kind != "person" {
					waiting = append(waiting, nas.BackupWaiting{Path: p, Name: d.Name(), Size: info.Size(), MTime: info.ModTime().Unix()})
				}
			}
			return nil
		})
	}
	f, err := helpers.OpenRead(s.root, ".")
	if err != nil {
		return err
	}
	items, _ := f.ReadDir(-1)
	f.Close()
	loose := nas.BackupArea{Path: ".", Name: "Files at the top of the NAS", Kind: "files", In: true}
	for _, it := range items {
		n := it.Name()
		switch {
		case !it.IsDir():
			if helpers.VisibleName(n) {
				if info, err := it.Info(); err == nil {
					loose.Size += info.Size()
					if info.ModTime().Unix() > since {
						loose.Waiting++
						waitingTotal++
						waitingBytes += info.Size()
						waiting = append(waiting, nas.BackupWaiting{Path: n, Name: n, Size: info.Size(), MTime: info.ModTime().Unix()})
					}
				}
			}
		case n == usersDir:
			sub, err := helpers.OpenRead(s.root, n)
			if err != nil {
				continue
			}
			people, _ := sub.ReadDir(-1)
			sub.Close()
			for _, p := range people {
				m, ok := names[p.Name()]
				if !p.IsDir() || !ok {
					continue
				}
				a := nas.BackupArea{Path: helpers.SpaceOf(m.ID), Name: m.Name, Kind: "person", In: !m.NoBackup}
				if m.NoBackup {
					a.Why = "Switched off in People"
				}
				walk(&a)
				areas = append(areas, a)
			}
		case s.netDriveFolder(n):
			areas = append(areas, nas.BackupArea{Path: n, Name: n, Kind: "drive", Why: "A network drive, not part of this NAS's own drive"})
		case leaveOut[n] != "":
			a := nas.BackupArea{Path: n, Name: map[string]string{media.MoviesDir: "Films", media.ShowsDir: "Series"}[n], Kind: "media", Why: leaveOut[n]}
			if a.Name == "" {
				a.Name = n
			}
			walk(&a)
			areas = append(areas, a)
		case helpers.VisibleName(n):
			a := nas.BackupArea{Path: n, Name: n, Kind: "folder", In: true}
			walk(&a)
			areas = append(areas, a)
		}
	}
	if loose.Size > 0 {
		areas = append(areas, loose)
	}
	sort.SliceStable(areas, func(i, j int) bool {
		if areas[i].In != areas[j].In {
			return areas[i].In
		}
		return areas[i].Size > areas[j].Size
	})
	sort.Slice(waiting, func(i, j int) bool { return waiting[i].MTime > waiting[j].MTime })
	if len(waiting) > 200 {
		waiting = waiting[:200]
	}
	helpers.WriteJSON(w, map[string]any{"backup": st, "since": since, "areas": areas, "waiting": waiting, "waitingCount": waitingTotal, "waitingBytes": waitingBytes})
	return nil
}

// netDriveFolder says whether a top-level folder is a network drive. Walks over the whole NAS (the index behind the
// Gallery and Search) pass these by: they're read at the router's pace, often a few MB/s, and a drive with tens of
// thousands of files would keep the Gallery waiting for minutes. They're opened in Files like any folder.
func (s *server) netDriveFolder(p string) bool {
	if strings.Contains(p, "/") {
		return false
	}
	s.netMu.Lock()
	defer s.netMu.Unlock()
	if time.Since(s.netAt) > 30*time.Second {
		s.netDown = map[string]bool{}
		for _, d := range nas.LoadNetDrives(s.cfg.state) {
			if !d.Backup {
				s.netDown[d.Name] = true
			}
		}
		s.netAt = time.Now()
	}
	return s.netDown[p]
}

func (s *server) handleNetDrives(w http.ResponseWriter, r *http.Request) error {
	out := map[string]any{"drives": nas.LoadNetDrives(s.cfg.state), "suggest": nas.Gateway(), "backup": nas.LoadBackupState(s.cfg.state)}
	if id := r.URL.Query().Get("request"); id != "" {
		var res nas.NetResult
		if helpers.ReadJSONFile(filepath.Join(s.cfg.state, nas.NetResultFile), &res) && res.ID == id {
			out["result"] = res
		} else if b, err := os.ReadFile(filepath.Join(s.cfg.state, nas.NetRequestFile)); err == nil && bytes.Contains(b, []byte(`"`+id+`"`)) {
			out["pending"] = true
		}
	}
	helpers.WriteJSON(w, out)
	return nil
}

// handleNetDriveAsk passes one request to the root side, checked first so nothing odd reaches a mount.
func (s *server) handleNetDriveAsk(w http.ResponseWriter, r *http.Request) error {
	var req nas.NetRequest
	if err := helpers.ReadJSON(r, &req); err != nil {
		return err
	}
	bad := func(msg string) error { return httpError{Code: http.StatusBadRequest, Msg: msg} }
	drives := nas.LoadNetDrives(s.cfg.state)
	switch req.Action {
	case "look", "add":
		if req.Action == "add" && req.Backup {
			if slices.ContainsFunc(drives, func(d nas.NetDrive) bool { return d.Backup }) {
				return bad("There's a backup drive already. Disconnect it first to use another.")
			}
		}
		req.Host = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(req.Host, `\\`), "//"))
		if !nas.ReHost.MatchString(req.Host) {
			return bad("That address isn't right. It's usually the router's, like 192.168.1.1.")
		}
		if strings.ContainsAny(req.User+req.Password, "\n\r\x00") || len(req.User) > 64 || len(req.Password) > 128 || strings.ContainsAny(req.User, ",=") {
			return bad("That username or password can't be used.")
		}
		if req.Action == "look" {
			break
		}
		if req.Share == "" || strings.ContainsAny(req.Share, "/\\\n\r\x00,") || len(req.Share) > 80 {
			return bad("Pick one of the drives found.")
		}
		req.Name = strings.TrimSpace(req.Name)
		if err := validName(req.Name); err != nil || !helpers.VisibleName(req.Name) || strings.ContainsAny(req.Name, `\,`) || len(req.Name) > 60 {
			return bad("That name can't be used for a folder.")
		}
		if media.Dirs[req.Name] != "" || req.Name == "Shared" || req.Name == usersDir {
			return bad("That name is taken.")
		}
		if s.root == nil && !req.Backup {
			return bad("Plug the NAS's own drive back in first: the network drive goes in its folders.")
		}
		if s.root == nil {
			// A backup drive isn't in the NAS's folders.
		} else if st, err := s.root.Lstat(req.Name); err == nil && !req.Backup && (!st.IsDir() || !nas.EmptyDir(s.root, req.Name)) {
			return bad("There's already a folder called " + req.Name + ". Pick another name.")
		}
		for _, d := range drives {
			if strings.EqualFold(d.Name, req.Name) {
				return bad("There's already a network drive called " + req.Name + ".")
			}
			if strings.EqualFold(d.Host, req.Host) && strings.EqualFold(d.Share, req.Share) {
				return bad("That drive is connected already, as " + d.Name + ".")
			}
		}
	case "care":
		if !slices.Contains(nas.CareJobs, req.Job) {
			return bad("That request wasn't understood.")
		}
		if (req.Job == "sd-backup" || req.Job == "verify") && !slices.ContainsFunc(drives, func(d nas.NetDrive) bool { return d.Backup }) {
			return bad("Connect a backup drive first: this is copied onto it.")
		}
		req = nas.NetRequest{Action: "care", Job: req.Job}
	case "remove", "speed", "backup-now", "erase", "use":
		i := slices.IndexFunc(drives, func(d nas.NetDrive) bool { return d.ID == req.Drive && (req.Action != "backup-now" || d.Backup) })
		if i < 0 {
			return bad("That drive isn't connected.")
		}
		if req.Action == "use" {
			d := drives[i]
			if d.Backup == req.Backup {
				return bad("It's used that way already.")
			}
			if req.Backup && slices.ContainsFunc(drives, func(x nas.NetDrive) bool { return x.Backup }) {
				return bad("There's a backup drive already. Switch it back to Files first.")
			}
			if !req.Backup && s.root == nil {
				return bad("Plug the NAS's own drive back in first: it shows in its folders.")
			}
			if !req.Backup {
				if st, err := s.root.Lstat(d.Name); err == nil && (!st.IsDir() || !nas.EmptyDir(s.root, d.Name)) {
					return bad("There's already a folder called " + d.Name + " in Files. Rename it first.")
				}
			}
		}
		req = nas.NetRequest{Action: req.Action, Drive: req.Drive, Backup: req.Backup}
	default:
		return bad("That request wasn't understood.")
	}
	// One request at a time: checked and written under the request's lock, so two asked at once can't both go in.
	req.ID, req.At = helpers.RandomID(), time.Now().Unix()
	if err := nas.NetRequestDoc(s.cfg.state).Update(func(old *nas.NetRequest) error {
		if old.ID != "" && time.Since(time.Unix(old.At, 0)) < nas.NetRequestLimit {
			return httpError{Code: http.StatusConflict, Msg: "The NAS is still busy with the last network drive request. Try again in a moment."}
		}
		*old = req
		return nil
	}); err != nil {
		return err
	}
	helpers.WriteJSON(w, map[string]string{"request": req.ID})
	return nil
}

func (s *server) handleHealth(w http.ResponseWriter, r *http.Request) error {
	var health json.RawMessage = []byte("null")
	if b, err := os.ReadFile(filepath.Join(s.cfg.state, nas.HealthFile)); err == nil && json.Valid(b) {
		health = b
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	// The last check saw the drive one way and Vault sees it the other (it was just nas.Ejected or mounted again): that
	// reading is out of date, so a new check starts now, and the page has it in a few seconds.
	var reading nas.Status
	if json.Unmarshal(health, &reading) == nil && reading.Drive.State != "" && (reading.Drive.State == "ok") != (s.root != nil) {
		s.requestCheck()
	}
	// Whether downloads work, asked of the downloader itself: running isn't enough (another program on its port, or
	// a changed password, and Vault can't use it). And the warnings the owner has dismissed, each until it changes.
	seen := map[string]string{}
	s.readJSONFile(nas.AlertsSeenFile, &seen)
	// With the drive out, downloads are stopped on purpose, not broken.
	downloads := ""
	if s.root != nil {
		downloads = s.downloadsState()
	}
	helpers.WriteJSON(w, map[string]any{"now": time.Now().Unix(), "storage": s.root != nil, "health": health, "downloads": downloads, "seen": seen})
	return nil
}

// requestCheck asks for a health check now, at most every few seconds, written in place so the path unit sees it.
func (s *server) requestCheck() {
	now := time.Now().Unix()
	if last := nas.LastCheckAsked.Load(); now-last < 8 || !nas.LastCheckAsked.CompareAndSwap(last, now) {
		return
	}
	_ = os.WriteFile(filepath.Join(s.cfg.state, "refresh"), []byte("1"), 0o644)
}

// handleAlertSeen dismisses a warning as it reads now; it comes back if it changes (more errors, say).
func (s *server) handleAlertSeen(w http.ResponseWriter, r *http.Request) error {
	var req struct{ Key, Detail string }
	if err := helpers.ReadJSON(r, &req); err != nil {
		return err
	}
	if req.Key == "" || len(req.Key) > 64 || len(req.Detail) > 500 {
		return errBadPath
	}
	seen := map[string]string{}
	s.readJSONFile(nas.AlertsSeenFile, &seen)
	seen[req.Key] = req.Detail
	if err := helpers.WriteJSONFile(filepath.Join(s.cfg.state, nas.AlertsSeenFile), seen, 0o644); err != nil {
		return err
	}
	helpers.WriteJSON(w, map[string]any{"ok": true})
	return nil
}

func (s *server) handleRefresh(w http.ResponseWriter, r *http.Request) error {
	// Written in place, not replaced: the path unit watching it reacts to a write, not to a new file put over it.
	if err := os.WriteFile(filepath.Join(s.cfg.state, "refresh"), []byte("1"), 0o644); err != nil {
		return err
	}
	helpers.WriteJSONStatus(w, http.StatusAccepted, map[string]bool{"ok": true})
	return nil
}

// netState is what the server keeps of which network drives are down, read again every half minute.
type netState struct {
	netMu   sync.Mutex
	netAt   time.Time
	netDown map[string]bool
}
