package main

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"vault/helpers"
	"vault/media"
	"vault/nas"
)

// Getting files back from the backup: a file's or folder's copies on the backup drive (the latest, and the ones a
// nightly copy replaced or deleted, kept for a month), and putting one back. A restore never overwrites what's on
// the NAS: if something is there now, the copy comes back beside it, named for its date.

const asideDir = "Replaced or deleted"

type backupVersion struct {
	ID    string `json:"id"` // "" for the latest copy, or the night it was set aside
	At    int64  `json:"at"` // when it was copied or set aside
	Size  int64  `json:"size"`
	MTime int64  `json:"mtime"`
	Dir   bool   `json:"dir"`
}

// openBackup is the backup's folder on the backup drive, read-only, or an error if there's no backup drive.
func openBackup() (*os.Root, error) {
	if !nas.BackupMounted() {
		return nil, errors.New("The backup drive isn't connected.")
	}
	return os.OpenRoot(filepath.Join(nas.BackupMount, nas.BackupDir))
}

// asideTimes lists the nights things were set aside, newest first.
func asideTimes(b *os.Root) []string {
	f, err := b.Open(asideDir)
	if err != nil {
		return nil
	}
	items, _ := f.ReadDir(-1)
	f.Close()
	var out []string
	for _, it := range items {
		if _, err := time.ParseInLocation("2006-01-02 1504", it.Name(), time.Local); it.IsDir() && err == nil {
			out = append(out, it.Name())
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(out)))
	return out
}

func asideAt(id string) int64 {
	t, _ := time.ParseInLocation("2006-01-02 1504", id, time.Local)
	return t.Unix()
}

func (s *server) handleBackupVersions(w http.ResponseWriter, r *http.Request) error {
	p, err := safePath(r.URL.Query().Get("path"))
	if err != nil || p == "." {
		return errBadPath
	}
	b, err := openBackup()
	if err != nil {
		helpers.WriteJSON(w, map[string]any{"available": false, "error": err.Error()})
		return nil
	}
	defer b.Close()
	last := nas.LoadBackupState(s.cfg.state).Last
	versions := []backupVersion{}
	if st, err := b.Lstat("Files/" + p); err == nil {
		versions = append(versions, backupVersion{At: last, Size: st.Size(), MTime: st.ModTime().Unix(), Dir: st.IsDir()})
	}
	for _, id := range asideTimes(b) {
		if st, err := b.Lstat(asideDir + "/" + id + "/" + p); err == nil {
			versions = append(versions, backupVersion{ID: id, At: asideAt(id), Size: st.Size(), MTime: st.ModTime().Unix(), Dir: st.IsDir()})
		}
	}
	_, here := s.root.Lstat(p)
	helpers.WriteJSON(w, map[string]any{"available": true, "versions": versions, "onNAS": here == nil, "leftOut": backupLeftOut(s, p)})
	return nil
}

// backupLeftOut says why a path isn't backed up, or "" if it is.
func backupLeftOut(s *server, p string) string {
	top, _, _ := strings.Cut(p, "/")
	switch {
	case top == media.MoviesDir || top == media.ShowsDir:
		return "Films and series aren't backed up: they can be downloaded again."
	case s.netDriveFolder(top):
		return "This is on a network drive, which isn't part of the backup."
	}
	for _, m := range loadMembers(s.cfg.state) {
		if m.NoBackup && (p == helpers.SpaceOf(m.ID) || strings.HasPrefix(p, helpers.SpaceOf(m.ID)+"/")) {
			return m.Name + "'s files are left out of the backup, as set in People."
		}
	}
	return ""
}

func (s *server) handleBackupRestore(w http.ResponseWriter, r *http.Request) error {
	var req struct{ Path, Version string }
	if err := helpers.ReadJSON(r, &req); err != nil {
		return err
	}
	p, err := safePath(req.Path)
	if err != nil || p == "." || strings.ContainsAny(req.Version, "/\\") {
		return errBadPath
	}
	b, err := openBackup()
	if err != nil {
		return httpError{Code: http.StatusConflict, Msg: err.Error()}
	}
	src := "Files/" + p
	if req.Version != "" {
		src = asideDir + "/" + req.Version + "/" + p
	}
	_, err = b.Lstat(src)
	if err != nil {
		b.Close()
		return httpError{Code: http.StatusNotFound, Msg: "That copy isn't on the backup any more."}
	}
	when := time.Now()
	if req.Version != "" {
		when = time.Unix(asideAt(req.Version), 0)
	} else if last := nas.LoadBackupState(s.cfg.state).Last; last > 0 {
		when = time.Unix(last, 0)
	}
	dest, id := s.restoreDest(p, when), helpers.RandomID()
	if started, _ := s.restoring.Start(s.life, id, map[string]any{"dest": dest}, func(ctx context.Context, progress helpers.JobProgress) (map[string]any, error) {
		defer b.Close()
		defer s.changed()
		return nil, s.restore(ctx, b, src, dest, progress)
	}); !started {
		b.Close()
		return httpError{Code: http.StatusConflict, Msg: "Something is being restored already. Try again when it's done."}
	}
	helpers.WriteJSON(w, map[string]string{"id": id, "dest": dest})
	return nil
}

func (s *server) handleBackupRestoreState(w http.ResponseWriter, r *http.Request) error {
	helpers.WriteJSON(w, s.restoring.Status(r.URL.Query().Get("id")))
	return nil
}

// restoreDest is where a restored copy goes: its own place if that's free, or beside what's there now, as
// "name (restored 21 Nov 2026).ext".
func (s *server) restoreDest(p string, when time.Time) string {
	if _, err := s.root.Lstat(p); errors.Is(err, fs.ErrNotExist) {
		return p
	}
	dir, name := path.Dir(p), path.Base(p)
	ext := path.Ext(name)
	if ext == name {
		ext = ""
	}
	stem := strings.TrimSuffix(name, ext)
	for i := 1; ; i++ {
		n := stem + " (restored " + when.Format("2 Jan 2006") + ")" + ext
		if i > 1 {
			n = stem + " (restored " + when.Format("2 Jan 2006") + " " + strconv.Itoa(i) + ")" + ext
		}
		q := path.Join(dir, n)
		if _, err := s.root.Lstat(q); errors.Is(err, fs.ErrNotExist) {
			return q
		}
	}
}

// restore copies from the backup into a hidden folder beside the destination, then moves it into place, so a
// restore that fails part way leaves nothing half-made.
func (s *server) restore(ctx context.Context, b *os.Root, src, dest string, progress helpers.JobProgress) error {
	var total, done int64
	_ = fs.WalkDir(b.FS(), src, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if info, err := d.Info(); err == nil {
				total += info.Size()
			}
		}
		return nil
	})
	progress(0, float64(total))
	parent := path.Dir(dest)
	if parent != "." {
		if err := s.root.MkdirAll(parent, 0o755); err != nil {
			return errors.New("The folder it was in couldn't be made again.")
		}
	}
	tmp := path.Join(parent, ".vault-restoring-"+helpers.RandomID())
	// Noted, so a power cut mid-restore doesn't leave the half-made copy on the drive for good.
	_ = os.WriteFile(filepath.Join(s.cfg.state, restoringFile), []byte(tmp), 0o600)
	defer os.Remove(filepath.Join(s.cfg.state, restoringFile))
	err := fs.WalkDir(b.FS(), src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err() // V-alt is stopping: nothing half-made is left
		}
		to := tmp + strings.TrimPrefix(p, src)
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			return s.root.MkdirAll(to, 0o755)
		case d.Type().IsRegular():
			in, err := b.Open(p)
			if err != nil {
				return err
			}
			defer in.Close()
			out, err := s.root.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
			if err != nil {
				return err
			}
			n, err := io.Copy(out, &countingReader{in, func(k int) {
				done += int64(k)
				progress(float64(done), float64(total))
			}})
			if cerr := out.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				return err
			}
			if n != info.Size() {
				return errors.New("a file came back short")
			}
			_ = s.root.Chtimes(to, info.ModTime(), info.ModTime())
		}
		return nil
	})
	if err != nil {
		_ = s.root.RemoveAll(tmp)
		return errors.New("The restore didn't finish: the backup drive may have been disconnected. Nothing was changed.")
	}
	if err := s.root.Rename(tmp, dest); err != nil {
		_ = s.root.RemoveAll(tmp)
		return errors.New("The restored copy couldn't be put in place.")
	}
	return nil
}

type countingReader struct {
	r    io.Reader
	tick func(int)
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.tick(n)
	return n, err
}

// handleBackupDeleted lists what a nightly copy set aside that isn't on the NAS any more: deleted things that can
// still be brought back, newest first.
func (s *server) handleBackupDeleted(w http.ResponseWriter, r *http.Request) error {
	b, err := openBackup()
	if err != nil {
		helpers.WriteJSON(w, map[string]any{"available": false, "items": []any{}})
		return nil
	}
	defer b.Close()
	type item struct {
		Path    string `json:"path"`
		Name    string `json:"name"`
		Version string `json:"version"`
		At      int64  `json:"at"`
		Size    int64  `json:"size"`
		Dir     bool   `json:"dir"`
	}
	items := []item{}
	seen := map[string]bool{}
	for _, id := range asideTimes(b) {
		base := asideDir + "/" + id
		_ = fs.WalkDir(b.FS(), base, func(p string, d fs.DirEntry, err error) error {
			if err != nil || r.Context().Err() != nil || len(items) >= 300 {
				return fs.SkipDir
			}
			if p == base {
				return nil
			}
			rel := strings.TrimPrefix(p, base+"/")
			if seen[rel] {
				if d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if _, err := s.root.Lstat(rel); err == nil {
				return nil // still on the NAS: what was set aside is an older version, found from the file itself
			}
			// Gone from the NAS: offered as one thing, a whole folder rather than each file in it.
			seen[rel] = true
			info, _ := d.Info()
			it := item{Path: rel, Name: d.Name(), Version: id, At: asideAt(id), Dir: d.IsDir()}
			if info != nil && !d.IsDir() {
				it.Size = info.Size()
			}
			items = append(items, it)
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		})
	}
	helpers.WriteJSON(w, map[string]any{"available": true, "items": items})
	return nil
}

func (s *server) handleCare(w http.ResponseWriter, r *http.Request) error {
	helpers.WriteJSON(w, map[string]any{"care": nas.LoadCare(s.cfg.state), "backupDrive": nas.BackupMounted(), "autoUpdates": nas.AutoUpdates(s.cfg.state), "updateSchedule": updateScheduleView(s.cfg.state), "schedule": scheduleView(s.cfg.state, nas.LoadSchedule(s.cfg.state))})
	return nil
}

// handleBackupSchedule sets how often each backup runs.
func (s *server) handleBackupSchedule(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Files, System, Check, Zone    string
		FilesAt, SystemAt, CheckAt    *int
		FilesMin, SystemMin, CheckMin *int
	}
	if err := helpers.ReadJSON(r, &req); err != nil {
		return err
	}
	sc := nas.LoadSchedule(s.cfg.state)
	for _, c := range []struct {
		to *string
		v  string
	}{{&sc.Files, req.Files}, {&sc.System, req.System}, {&sc.Check, req.Check}} {
		if c.v == "" {
			continue
		}
		if nas.SchedulePeriod[c.v] == 0 {
			return httpError{Code: http.StatusBadRequest, Msg: "Pick daily, weekly or monthly."}
		}
		*c.to = c.v
	}
	for _, c := range []struct {
		to *int
		v  *int
	}{{&sc.FilesAt, req.FilesAt}, {&sc.SystemAt, req.SystemAt}, {sc.CheckAt, req.CheckAt}} {
		if c.v == nil {
			continue
		}
		if *c.v < 0 || *c.v > 23 {
			return httpError{Code: http.StatusBadRequest, Msg: "Pick an hour of the day."}
		}
		*c.to = *c.v
	}
	// The device's time zone, if it's one this knows (iPhones still say Asia/Calcutta for Asia/Kolkata, which
	// Go's own list has): an unknown one leaves the last one as it is rather than refuse the change.
	for _, c := range []struct {
		to *int
		v  *int
	}{{&sc.FilesMin, req.FilesMin}, {&sc.SystemMin, req.SystemMin}, {&sc.CheckMin, req.CheckMin}} {
		if c.v == nil {
			continue
		}
		if *c.v < 0 || *c.v > 59 || *c.v%5 != 0 {
			return httpError{Code: http.StatusBadRequest, Msg: "Pick a time in five-minute steps."}
		}
		*c.to = *c.v
	}
	if _, err := time.LoadLocation(req.Zone); req.Zone != "" && err == nil {
		sc.Zone = req.Zone
	}
	if err := helpers.WriteJSONFile(filepath.Join(s.cfg.state, nas.ScheduleFile), sc, 0o644); err != nil {
		return err
	}
	helpers.WriteJSON(w, scheduleView(s.cfg.state, sc))
	return nil
}

// scheduleView is the schedule with when each job runs next, for the Backup page.
func scheduleView(state string, sc nas.BackupSchedule) map[string]any {
	now := time.Now()
	bk, care := nas.LoadBackupState(state), nas.LoadCare(state)
	return map[string]any{"files": sc.Files, "system": sc.System, "check": sc.Check, "filesAt": sc.FilesAt, "systemAt": sc.SystemAt, "checkAt": *sc.CheckAt, "filesMin": sc.FilesMin, "systemMin": sc.SystemMin, "checkMin": sc.CheckMin, "zone": sc.Zone,
		"next": map[string]int64{
			"files":  sc.NextRun(bk.Last, sc.Files, sc.FilesAt, sc.FilesMin, now).Unix(),
			"system": sc.NextRun(care.SD.Last, sc.System, sc.SystemAt, sc.SystemMin, now).Unix(),
			"check":  sc.NextRun(bk.Verified, sc.Check, *sc.CheckAt, sc.CheckMin, now).Unix(),
		}}
}

// updateScheduleView is when updates run, and next, for the NAS page.
func updateScheduleView(state string) map[string]any {
	st := nas.LoadUpdateSettings(state)
	return map[string]any{"every": st.Every, "at": st.At, "min": st.Min, "next": nas.NextUpdate(state, time.Now()).Unix()}
}

// handleCareSettings changes how updates run: on their own or not, how often and at what time.
func (s *server) handleCareSettings(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		AutoUpdates *bool
		Every       *string
		At, Min     *int
	}
	if err := helpers.ReadJSON(r, &req); err != nil {
		return err
	}
	if req.AutoUpdates == nil && req.Every == nil && req.At == nil && req.Min == nil {
		return httpError{Code: http.StatusBadRequest, Msg: "That setting wasn't understood."}
	}
	st := nas.LoadUpdateSettings(s.cfg.state)
	if req.Every != nil {
		if nas.SchedulePeriod[*req.Every] == 0 {
			return httpError{Code: http.StatusBadRequest, Msg: "That schedule wasn't understood."}
		}
		st.Every = *req.Every
	}
	for _, c := range []struct {
		v      *int
		to     *int
		lo, hi int
	}{{req.At, &st.At, 0, 23}, {req.Min, &st.Min, 0, 59}} {
		if c.v != nil {
			if *c.v < c.lo || *c.v > c.hi {
				return httpError{Code: http.StatusBadRequest, Msg: "That time wasn't understood."}
			}
			*c.to = *c.v
		}
	}
	if req.AutoUpdates != nil {
		st.Auto = *req.AutoUpdates
	}
	if err := helpers.WriteJSONFile(filepath.Join(s.cfg.state, nas.UpdateSettingsFile), st, 0o644); err != nil {
		return err
	}
	helpers.WriteJSON(w, map[string]any{"autoUpdates": st.Auto, "updateSchedule": updateScheduleView(s.cfg.state)})
	return nil
}

// restoringFile names the copy a restore is making, while it makes it.
const restoringFile = "restoring"

// removeRestoreLeftovers deletes a copy a restore was making when V-alt stopped (a power cut, say).
func (s *server) removeRestoreLeftovers() {
	b, err := os.ReadFile(filepath.Join(s.cfg.state, restoringFile))
	if err != nil {
		return
	}
	if p := string(b); strings.HasPrefix(path.Base(p), ".vault-restoring-") {
		log.Printf("removing a restore cut short: %s", p)
		_ = s.root.RemoveAll(p)
	}
	_ = os.Remove(filepath.Join(s.cfg.state, restoringFile))
}
