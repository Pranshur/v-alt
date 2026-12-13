package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"vault/addon"
	"vault/nas"
)

// Finished downloads and alerts become notifications; only downloads go to the push outbox (alerts push themselves).
func TestNotifications(t *testing.T) {
	s, h, _ := setup(t)
	now := time.Unix(1_800_000_000, 0)
	// The Downloads add-on hands over what finished, over the private channel: on this machine, with the secret.
	tell := func(body, token string, mutate ...func(*http.Request)) int {
		r := httptest.NewRequest("POST", "/internal/notices", strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:5000"
		r.Header.Set("X-Vault-Addon", token)
		for _, m := range mutate {
			m(r)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	n := `{"items":[{"id":"2","time":1800000060,"kind":"download","level":"good","title":"Download finished","body":"Hollow is ready in TV Shows.","link":"#/library/tv"},` +
		`{"id":"1","time":1800000060,"kind":"download","level":"good","title":"Download finished","body":"Orbit Part Two (2024) is ready in Movies.","link":"#/library/movies"}],` +
		`"push":[{"title":"Download finished","body":"Hollow is ready in TV Shows.","tag":"download-ddd","link":"#/library/tv"},{"title":"Download finished","body":"Orbit Part Two (2024) is ready in Movies.","tag":"download-bbb","link":"#/library/movies"}]}`
	if tell(n, "wrong") != http.StatusForbidden || tell(n, addon.MakeToken(s.cfg.state), func(r *http.Request) { r.RemoteAddr = "100.64.0.2:5000" }) != http.StatusForbidden ||
		tell(n, addon.MakeToken(s.cfg.state), func(r *http.Request) { r.Header.Set("Tailscale-User-Login", owner) }) != http.StatusForbidden {
		t.Error("only an add-on on this machine, with the secret, may tell V-alt anything")
	}
	if code := tell(n, addon.MakeToken(s.cfg.state)); code != http.StatusNoContent {
		t.Fatalf("notices from the add-on: %d", code)
	}
	b := get(h, "/api/notifications").Body.String()
	if strings.Count(b, `"kind":"download"`) != 2 || !strings.Contains(b, `Orbit Part Two (2024) is ready in Movies.`) || !strings.Contains(b, `Hollow is ready in TV Shows.`) {
		t.Errorf("download notice: %s", b)
	}
	out, err := os.ReadFile(filepath.Join(s.cfg.state, outboxFile))
	if err != nil || !strings.Contains(string(out), `"link":"#/library/`) {
		t.Errorf("outbox: %s %v", out, err)
	}

	health := func(alerts string) {
		_ = os.WriteFile(filepath.Join(s.cfg.state, "health.json"), []byte(`{"alerts":`+alerts+`}`), 0o644)
	}
	// A warning that passes just leaves the list; it isn't announced again if it's back soon after.
	health(`[{"key":"drive-warm","level":"warning","title":"Drive is running warm","detail":"It's at 53°C."}]`)
	s.checkNotices(now.Add(3 * time.Minute))
	health(`[]`)
	s.checkNotices(now.Add(4 * time.Minute))
	health(`[{"key":"drive-warm","level":"warning","title":"Drive is running warm","detail":"It's at 53°C."}]`)
	s.checkNotices(now.Add(5 * time.Minute))
	b = get(h, "/api/notifications").Body.String()
	if strings.Count(b, `"title":"Drive is running warm"`) != 1 || strings.Contains(b, "has cleared") || strings.Contains(b, `"kind":"resolved"`) {
		t.Errorf("a warning that comes and goes: %s", b)
	}
	// A serious one's going away is said, in plain words.
	health(`[{"key":"drive-missing","level":"critical","title":"Drive not connected","detail":"Plug it in."}]`)
	s.checkNotices(now.Add(6 * time.Minute))
	health(`[]`)
	s.checkNotices(now.Add(7 * time.Minute))
	b = get(h, "/api/notifications").Body.String()
	if !strings.Contains(b, `"title":"Drive connected again"`) || !strings.Contains(b, `"unread":5`) {
		t.Errorf("alert trail: %s", b)
	}
	if i, j := strings.Index(b, "Drive connected again"), strings.Index(b, "Download finished"); i < 0 || j < i {
		t.Error("newest should come first")
	}
	if post(h, "/api/notifications/read", `{}`).Code != 200 || !strings.Contains(get(h, "/api/notifications").Body.String(), `"unread":0`) {
		t.Error("marking read")
	}
	if strings.Count(string(out), "title") != 2 { // the two downloads; alerts are the health check's to push
		t.Errorf("alerts shouldn't be pushed twice: %s", out)
	}
	sendOutbox(s.cfg.state, "mailto:test@example.com")
	if _, err := os.Stat(filepath.Join(s.cfg.state, outboxFile)); !errors.Is(err, fs.ErrNotExist) {
		t.Error("the outbox should be emptied once sent")
	}
	if post(h, "/api/notifications/clear", `{}`).Code != 200 || !strings.Contains(get(h, "/api/notifications").Body.String(), `"items":[]`) {
		t.Error("clearing")
	}
}

// A warning dismissed on the NAS page stays dismissed as it reads, and the page is told whether downloads work.
func TestAlertSeenAndDownloads(t *testing.T) {
	_, h, _ := setup(t)
	w := get(h, "/api/health")
	var d struct {
		Downloads string
		Seen      map[string]string
	}
	_ = json.Unmarshal(w.Body.Bytes(), &d)
	if d.Downloads != "off" || len(d.Seen) != 0 {
		t.Fatalf("before: %s", w.Body)
	}
	if w := post(h, "/api/health/seen", `{"key":"drive-io","detail":"3 errors since the Pi started."}`); w.Code != 200 {
		t.Fatalf("dismiss: %d %s", w.Code, w.Body)
	}
	_ = json.Unmarshal(get(h, "/api/health").Body.Bytes(), &d)
	if d.Seen["drive-io"] != "3 errors since the Pi started." {
		t.Errorf("seen: %v", d.Seen)
	}
	if w := post(h, "/api/health/seen", `{"key":""}`); w.Code == 200 {
		t.Error("an empty key is taken")
	}
}

// Network drives: Vault only passes requests on, checked, and shows what the root side wrote back.
func TestNetDriveRequests(t *testing.T) {
	s, h, root := setup(t)
	req := filepath.Join(s.cfg.state, nas.NetRequestFile)
	for _, bad := range []string{
		`{"action":"look","host":"192.168.1.1;rm -rf /"}`,
		`{"action":"look","host":"192.168.1.1","user":"a,b"}`,
		`{"action":"add","host":"192.168.1.1","share":"usb1","name":"../x"}`,
		`{"action":"add","host":"192.168.1.1","share":"usb1","name":".nas_movies"}`,
		`{"action":"add","host":"192.168.1.1","share":"a/b","name":"Router"}`,
		`{"action":"remove","drive":"nope"}`,
		`{"action":"format"}`,
	} {
		if w := post(h, "/api/netdrives", bad); w.Code == 200 {
			t.Errorf("taken: %s", bad)
		}
	}
	if _, err := os.Stat(req); err == nil {
		t.Fatal("a refused request reached the root side")
	}
	_ = os.MkdirAll(filepath.Join(root, "Photos"), 0o755)
	_ = os.WriteFile(filepath.Join(root, "Photos/a.jpg"), []byte("x"), 0o644)
	if w := post(h, "/api/netdrives", `{"action":"add","host":"192.168.1.1","share":"usb1","name":"Photos"}`); w.Code == 200 {
		t.Error("a drive was to be put over a folder with files in it")
	}
	w := post(h, "/api/netdrives", `{"action":"look","host":"\\\\192.168.1.1","user":"vault","password":"s3cret"}`)
	var got struct{ Request string }
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if w.Code != 200 || got.Request == "" {
		t.Fatalf("look: %d %s", w.Code, w.Body)
	}
	st, err := os.Stat(req)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("the request, password and all, must be private: %v %v", err, st)
	}
	if b, _ := os.ReadFile(req); !strings.Contains(string(b), `"host":"192.168.1.1"`) {
		t.Errorf("the address as typed in Windows style: %s", b)
	}
	if w := post(h, "/api/netdrives", `{"action":"look","host":"192.168.1.1"}`); w.Code != http.StatusConflict {
		t.Errorf("a second request while one waits: %d", w.Code)
	}
	if b := get(h, "/api/netdrives?request="+got.Request).Body.String(); !strings.Contains(b, `"pending":true`) {
		t.Errorf("waiting: %s", b)
	}
	// The root side answers.
	_ = os.Remove(req)
	_ = os.WriteFile(filepath.Join(s.cfg.state, nas.NetResultFile), []byte(`{"id":"`+got.Request+`","ok":true,"shares":["usb1"]}`), 0o644)
	now := time.Now().Unix()
	_ = os.WriteFile(filepath.Join(s.cfg.state, nas.NetDrivesFile), []byte(fmt.Sprintf(`[{"id":"d1","name":"Router","host":"192.168.1.1","share":"usb1","state":"connected","size":100,"free":40,"checked":%d},{"id":"d2","name":"Old","host":"10.0.0.2","share":"x","state":"offline","checked":%d}]`, now, now)), 0o644)
	b := get(h, "/api/netdrives?request="+got.Request).Body.String()
	if !strings.Contains(b, `"shares":["usb1"]`) || !strings.Contains(b, `"name":"Router"`) || strings.Contains(b, "s3cret") {
		t.Errorf("answer: %s", b)
	}
	if w := post(h, "/api/netdrives", `{"action":"add","host":"192.168.1.1","share":"usb1","name":"Again"}`); w.Code == 200 {
		t.Error("the same drive was connected twice")
	}
	// Network drives are passed by: the Gallery and Search would wait on the router for every file.
	_ = os.MkdirAll(filepath.Join(root, "Router"), 0o755)
	_ = os.WriteFile(filepath.Join(root, "Router/film.mp4"), []byte("x"), 0o644)
	_ = os.MkdirAll(filepath.Join(root, "Old"), 0o755)
	_ = os.WriteFile(filepath.Join(root, "Old/gone.mp4"), []byte("x"), 0o644)
	s.changed()
	var names []string
	for _, it := range s.library() {
		names = append(names, it.Path)
	}
	if slices.Contains(names, "Router/film.mp4") || slices.Contains(names, "Old/gone.mp4") || !slices.Contains(names, "Photos/a.jpg") {
		t.Errorf("library: %v", names)
	}
}

func TestBackupDriveRequests(t *testing.T) {
	s, h, root := setup(t)
	_ = os.MkdirAll(filepath.Join(root, "Backup"), 0o755)
	_ = os.WriteFile(filepath.Join(root, "Backup/x"), []byte("x"), 0o644)
	// A backup drive isn't a folder in Files, so a folder of the same name doesn't matter.
	if w := post(h, "/api/netdrives", `{"action":"add","host":"192.168.1.1","share":"usb1","name":"Backup","backup":true}`); w.Code != 200 {
		t.Fatalf("add as backup: %d %s", w.Code, w.Body)
	}
	if b, _ := os.ReadFile(filepath.Join(s.cfg.state, nas.NetRequestFile)); !strings.Contains(string(b), `"backup":true`) {
		t.Errorf("request: %s", b)
	}
	_ = os.Remove(filepath.Join(s.cfg.state, nas.NetRequestFile))
	_ = os.WriteFile(filepath.Join(s.cfg.state, nas.NetDrivesFile), []byte(`[{"id":"b1","name":"Backup","host":"192.168.1.1","share":"usb1","backup":true,"state":"connected"}]`), 0o644)
	if w := post(h, "/api/netdrives", `{"action":"add","host":"10.0.0.5","share":"disk","name":"Second","backup":true}`); w.Code == 200 {
		t.Error("two backup drives")
	}
	_ = os.WriteFile(filepath.Join(s.cfg.state, nas.NetDrivesFile), []byte(`[{"id":"b1","name":"Backup","host":"192.168.1.1","share":"usb1","backup":true,"state":"connected"},{"id":"s1","name":"Extra","host":"10.0.0.5","share":"d","state":"connected"}]`), 0o644)
	if w := post(h, "/api/netdrives", `{"action":"use","drive":"s1","backup":true}`); w.Code == 200 {
		t.Error("a second backup drive, by switching")
	}
	if w := post(h, "/api/netdrives", `{"action":"use","drive":"b1","backup":true}`); w.Code == 200 {
		t.Error("switched to what it is already")
	}
	if w := post(h, "/api/netdrives", `{"action":"use","drive":"b1","backup":false}`); w.Code == 200 {
		t.Error("into Files over a folder of the same name with files in it")
	}
	if w := post(h, "/api/netdrives", `{"action":"erase","drive":"nope"}`); w.Code == 200 {
		t.Error("erasing a drive that isn't there")
	}
	if w := post(h, "/api/netdrives", `{"action":"erase","drive":"b1"}`); w.Code != 200 {
		t.Errorf("erase: %d %s", w.Code, w.Body)
	}
	_ = os.Remove(filepath.Join(s.cfg.state, nas.NetRequestFile))
	if w := post(h, "/api/netdrives", `{"action":"backup-now","drive":"b1"}`); w.Code != 200 {
		t.Errorf("back up now: %d %s", w.Code, w.Body)
	}
	_ = os.WriteFile(filepath.Join(s.cfg.state, nas.BackupFile), []byte(`{"state":"running","done":0.42,"drive":"Backup"}`), 0o644)
	if b := get(h, "/api/netdrives").Body.String(); !strings.Contains(b, `"done":0.42`) {
		t.Errorf("the backup as it goes: %s", b)
	}
	if s.netDriveFolder("Backup") {
		t.Error("a folder that shares the backup drive's name is passed by")
	}
}

func TestBackupCoverage(t *testing.T) {
	s, h, root := setup(t)
	put := func(p string, n int, age time.Duration) {
		full := filepath.Join(root, p)
		_ = os.MkdirAll(filepath.Dir(full), 0o755)
		_ = os.WriteFile(full, make([]byte, n), 0o644)
		_ = os.Chtimes(full, time.Now().Add(-age), time.Now().Add(-age))
	}
	put("Docs/old.txt", 100, 48*time.Hour)
	put("Docs/new.txt", 50, time.Minute)
	put(".nas_movies/Film/film.mp4", 1000, time.Minute)
	put(".nas_users/asha/a.txt", 10, 48*time.Hour)
	put(".nas_users/ben/b.txt", 10, time.Minute)
	put("loose.pdf", 5, 48*time.Hour)
	_ = os.WriteFile(filepath.Join(s.cfg.state, "users.json"), []byte(`{"members":[{"id":"asha","login":"a@x","name":"Asha"},{"id":"ben","login":"b@x","name":"Ben","noBackup":true}]}`), 0o600)
	_ = os.WriteFile(filepath.Join(s.cfg.state, nas.BackupFile), []byte(fmt.Sprintf(`{"state":"ok","last":%d}`, time.Now().Add(-time.Hour).Unix())), 0o644)
	var got struct {
		Areas        []nas.BackupArea
		Waiting      []nas.BackupWaiting
		WaitingCount int
	}
	_ = json.Unmarshal(get(h, "/api/backup/status").Body.Bytes(), &got)
	by := map[string]nas.BackupArea{}
	for _, a := range got.Areas {
		by[a.Name] = a
	}
	if a := by["Docs"]; !a.In || a.Size != 150 || a.Waiting != 1 {
		t.Errorf("Docs: %+v", a)
	}
	if a := by["Films"]; a.In || a.Why == "" {
		t.Errorf("films are left out, saying why: %+v", a)
	}
	if a := by["Asha"]; !a.In || a.Kind != "person" {
		t.Errorf("Asha: %+v", a)
	}
	if a := by["Ben"]; a.In || a.Why != "Switched off in People" {
		t.Errorf("Ben: %+v", a)
	}
	if a := by["Files at the top of the NAS"]; !a.In || a.Size < 5 {
		t.Errorf("loose files: %+v", a)
	}
	var waiting []string
	for _, w := range got.Waiting {
		waiting = append(waiting, w.Path)
	}
	if !slices.Contains(waiting, "Docs/new.txt") || slices.Contains(waiting, "Docs/old.txt") || slices.Contains(waiting, ".nas_users/ben/b.txt") || slices.Contains(waiting, ".nas_movies/Film/film.mp4") || got.WaitingCount != len(waiting) {
		t.Errorf("waiting for the next copy: only what's backed up and changed since: %v", waiting)
	}
}

// Getting things back from the backup: a file's versions, a restore beside what's there now, and deleted things.
func TestRestoreFromBackup(t *testing.T) {
	s, h, root := setup(t)
	drive := t.TempDir()
	oldMount, oldMounted := nas.BackupMount, nas.BackupMounted
	defer func() { nas.BackupMount, nas.BackupMounted = oldMount, oldMounted }()
	nas.BackupMount, nas.BackupMounted = drive, func() bool { return true }
	b := filepath.Join(drive, nas.BackupDir)
	put := func(p, body string) {
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		_ = os.WriteFile(p, []byte(body), 0o644)
	}
	night := time.Now().Add(-48 * time.Hour).Format("2006-01-02 1504")
	put(filepath.Join(b, "Files/Docs/plan.txt"), "latest backed up")
	put(filepath.Join(b, asideDir, night, "Docs/plan.txt"), "two days ago")
	put(filepath.Join(b, asideDir, night, "Trip/day1.jpg"), "a photo")
	put(filepath.Join(b, asideDir, night, "Trip/day2.jpg"), "another")
	put(filepath.Join(root, "Docs/plan.txt"), "now, edited")
	_ = os.WriteFile(filepath.Join(s.cfg.state, nas.BackupFile), []byte(fmt.Sprintf(`{"state":"ok","last":%d}`, time.Now().Add(-time.Hour).Unix())), 0o644)

	var v struct {
		Available, OnNAS bool
		Versions         []backupVersion
	}
	_ = json.Unmarshal(get(h, "/api/backup/versions?path=Docs/plan.txt").Body.Bytes(), &v)
	if !v.Available || !v.OnNAS || len(v.Versions) != 2 || v.Versions[0].ID != "" || v.Versions[1].ID != night {
		t.Fatalf("versions: %+v", v)
	}
	if b := get(h, "/api/backup/versions?path=.nas_movies/x.mkv").Body.String(); !strings.Contains(b, "aren't backed up") {
		t.Errorf("films say why they're not backed up: %s", b)
	}
	waitRestore := func(body string) (dest string) {
		w := post(h, "/api/backup/restore", body)
		var r struct{ ID, Dest string }
		_ = json.Unmarshal(w.Body.Bytes(), &r)
		if w.Code != 200 {
			t.Fatalf("restore %s: %d %s", body, w.Code, w.Body)
		}
		for i := 0; i < 100; i++ {
			var st struct{ State, Error string }
			_ = json.Unmarshal(get(h, "/api/backup/restore?id="+r.ID).Body.Bytes(), &st)
			if st.State == "done" {
				return r.Dest
			}
			if st.State == "failed" {
				t.Fatalf("restore failed: %s", st.Error)
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatal("restore never finished")
		return ""
	}
	// The older version comes back beside the file, which is left as it is.
	dest := waitRestore(`{"path":"Docs/plan.txt","version":"` + night + `"}`)
	if !strings.HasPrefix(dest, "Docs/plan (restored ") || !strings.HasSuffix(dest, ").txt") {
		t.Errorf("beside it, named for its date: %s", dest)
	}
	if b, _ := os.ReadFile(filepath.Join(root, dest)); string(b) != "two days ago" {
		t.Errorf("restored: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "Docs/plan.txt")); string(b) != "now, edited" {
		t.Error("a restore overwrote the file on the NAS")
	}
	// What was deleted is listed, a folder as one thing, and comes back where it was.
	var del struct {
		Items []struct{ Path, Version string }
	}
	_ = json.Unmarshal(get(h, "/api/backup/deleted").Body.Bytes(), &del)
	if len(del.Items) != 1 || del.Items[0].Path != "Trip" {
		t.Fatalf("deleted: %+v", del.Items)
	}
	if dest := waitRestore(`{"path":"Trip","version":"` + night + `"}`); dest != "Trip" {
		t.Errorf("a deleted folder comes back in its place: %s", dest)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "Trip/day2.jpg")); string(b) != "another" {
		t.Error("the folder's files")
	}
	entries, _ := os.ReadDir(root)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".vault-restoring-") {
			t.Error("left a half-made restore behind")
		}
	}
	// One cut short by a power cut is noted, and removed when V-alt starts again.
	_ = os.MkdirAll(filepath.Join(root, "Trip/.vault-restoring-abc/sub"), 0o755)
	_ = os.WriteFile(filepath.Join(s.cfg.state, restoringFile), []byte("Trip/.vault-restoring-abc"), 0o600)
	s.removeRestoreLeftovers()
	if _, err := os.Stat(filepath.Join(root, "Trip/.vault-restoring-abc")); err == nil {
		t.Error("a restore cut short is left behind")
	}
	if b := get(h, "/api/backup/versions?path=Docs/never-backed-up.txt").Body.String(); !strings.Contains(b, `"versions":[]`) {
		t.Errorf("no copy yet is an empty list, not nothing: %s", b)
	}
	if w := post(h, "/api/backup/restore", `{"path":"Nope/x.txt"}`); w.Code != 404 {
		t.Errorf("not on the backup: %d", w.Code)
	}
	if w := post(h, "/api/backup/restore", `{"path":"Docs/plan.txt","version":"../../etc"}`); w.Code == 200 {
		t.Error("a version that climbs out")
	}
}

func TestCareRequests(t *testing.T) {
	s, h, _ := setup(t)
	for _, bad := range []string{`{"action":"care","job":"rm -rf"}`, `{"action":"care","job":"sd-backup"}`, `{"action":"care","job":"verify"}`} {
		if w := post(h, "/api/netdrives", bad); w.Code == 200 {
			t.Errorf("taken: %s", bad)
		}
	}
	if w := post(h, "/api/netdrives", `{"action":"care","job":"drive-short"}`); w.Code != 200 {
		t.Errorf("a quick drive test: %d %s", w.Code, w.Body)
	}
	if b, _ := os.ReadFile(filepath.Join(s.cfg.state, nas.NetRequestFile)); !strings.Contains(string(b), `"job":"drive-short"`) {
		t.Errorf("request: %s", b)
	}
}

func TestAutoUpdatesSetting(t *testing.T) {
	s, h, _ := setup(t)
	if !nas.AutoUpdates(s.cfg.state) || !strings.Contains(get(h, "/api/care").Body.String(), `"autoUpdates":true`) {
		t.Error("updates install by themselves unless switched off")
	}
	if w := post(h, "/api/care/settings", `{"autoUpdates":false}`); w.Code != 200 || nas.AutoUpdates(s.cfg.state) {
		t.Errorf("switched off: %d", w.Code)
	}
	if w := post(h, "/api/care/settings", `{}`); w.Code == 200 {
		t.Error("an empty setting")
	}
	// When: daily at 3:15, and the switch stays as it was.
	if w := post(h, "/api/care/settings", `{"every":"daily","at":3,"min":15}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"every":"daily"`) {
		t.Errorf("schedule: %d %s", w.Code, w.Body)
	}
	if st := nas.LoadUpdateSettings(s.cfg.state); st.Every != "daily" || st.At != 3 || st.Min != 15 || st.Auto {
		t.Errorf("saved: %+v", st)
	}
	if !strings.Contains(get(h, "/api/care").Body.String(), `"updateSchedule":{"at":3,"every":"daily","min":15,"next":`) {
		t.Error("the NAS page doesn't get the schedule")
	}
	for _, bad := range []string{`{"every":"hourly"}`, `{"at":24}`, `{"min":60}`, `{"at":-1}`} {
		if w := post(h, "/api/care/settings", bad); w.Code != 400 {
			t.Errorf("%s: %d", bad, w.Code)
		}
	}
	if w := post(h, "/api/netdrives", `{"action":"care","job":"updates-check"}`); w.Code != 200 {
		t.Errorf("check for updates: %d %s", w.Code, w.Body)
	}
}

func TestBackupScheduleSetting(t *testing.T) {
	s, h, _ := setup(t)
	if w := post(h, "/api/backup/schedule", `{"files":"weekly","filesAt":22,"system":"monthly","zone":"Asia/Kolkata"}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"next"`) {
		t.Fatalf("set: %d %s", w.Code, w.Body)
	}
	sc := nas.LoadSchedule(s.cfg.state)
	if sc.Files != "weekly" || sc.FilesAt != 22 || sc.System != "monthly" || sc.Check != "monthly" || sc.SystemAt != 4 {
		t.Errorf("kept: %+v", sc)
	}
	// An iPhone's old name for the zone, and the check at its own hour.
	if w := post(h, "/api/backup/schedule", `{"check":"weekly","checkAt":5,"zone":"Asia/Calcutta"}`); w.Code != 200 {
		t.Fatalf("from an iPhone: %d %s", w.Code, w.Body)
	}
	if sc := nas.LoadSchedule(s.cfg.state); sc.Check != "weekly" || *sc.CheckAt != 5 || sc.Zone != "Asia/Calcutta" {
		t.Errorf("kept: %+v", sc)
	}
	if w := post(h, "/api/backup/schedule", `{"files":"daily","zone":"Mars/Base"}`); w.Code != 200 || nas.LoadSchedule(s.cfg.state).Zone != "Asia/Calcutta" {
		t.Errorf("an unknown zone mustn't block the change: %d", w.Code)
	}
	if w := post(h, "/api/backup/schedule", `{"filesMin":45}`); w.Code != 200 || nas.LoadSchedule(s.cfg.state).FilesMin != 45 {
		t.Errorf("minutes: %d", w.Code)
	}
	for _, bad := range []string{`{"files":"hourly"}`, `{"filesAt":24}`, `{"checkAt":-1}`, `{"filesMin":7}`, `{"systemMin":60}`} {
		if w := post(h, "/api/backup/schedule", bad); w.Code == 200 {
			t.Errorf("taken: %s", bad)
		}
	}
}

func TestTurnOffAndEject(t *testing.T) {
	s, h, _ := setup(t)
	for _, job := range []string{"eject", "poweroff"} {
		w := post(h, "/api/netdrives", `{"action":"care","job":"`+job+`"}`)
		if w.Code != 200 {
			t.Errorf("%s: %d %s", job, w.Code, w.Body)
		}
		_ = os.Remove(filepath.Join(s.cfg.state, nas.NetRequestFile)) // as the root side does once it has read it
	}
	// An nas.Ejected drive is expected to be missing: noted, not an alarm.
	st := &nas.Status{Drive: nas.DriveStatus{State: "missing"}, Care: json.RawMessage(`{"power":{"state":"ejected"}}`)}
	alerts := nas.BuildAlerts(st, time.Now())
	if len(alerts) == 0 || alerts[0].Key != "drive-ejected" || alerts[0].Level != "info" {
		t.Errorf("ejected: %+v", alerts)
	}
	st.Care = nil
	if a := nas.BuildAlerts(st, time.Now()); len(a) == 0 || a[0].Level != "critical" {
		t.Errorf("a drive that went missing without being ejected: %+v", a)
	}
}

// With the main drive ejected, a request (Mount again) is still read and answered, never left to be retried
// until systemd gives up on the service.
func TestRequestsWithDriveOut(t *testing.T) {
	state, root := t.TempDir(), t.TempDir() // root isn't a mount: the drive is out
	req := filepath.Join(state, nas.NetRequestFile)
	_ = os.WriteFile(req, []byte(fmt.Sprintf(`{"id":"r1","action":"care","job":"mount","at":%d}`, time.Now().Unix())), 0o600)
	nas.RunNetDrives([]string{"-state", state, "-root", root, "-units", t.TempDir()})
	if _, err := os.Stat(req); err == nil {
		t.Fatal("the request was left unread")
	}
	if b, err := os.ReadFile(filepath.Join(state, nas.NetResultFile)); err != nil || !strings.Contains(string(b), `"id":"r1"`) {
		t.Errorf("no answer: %s %v", b, err)
	}
	// Anything else waits for the drive, and says so.
	_ = os.WriteFile(req, []byte(fmt.Sprintf(`{"id":"r2","action":"speed","drive":"x","at":%d}`, time.Now().Unix())), 0o600)
	nas.RunNetDrives([]string{"-state", state, "-root", root, "-units", t.TempDir()})
	if b, _ := os.ReadFile(filepath.Join(state, nas.NetResultFile)); !strings.Contains(string(b), "Plug the NAS") {
		t.Errorf("speed with the drive out: %s", b)
	}
}

func TestStaleDriveReadingIsCheckedAgain(t *testing.T) {
	s, h, _ := setup(t)
	_ = os.WriteFile(filepath.Join(s.cfg.state, "health.json"), []byte(`{"collectedAt":1,"drive":{"state":"missing"}}`), 0o644)
	_ = os.Remove(filepath.Join(s.cfg.state, "refresh"))
	nas.LastCheckAsked.Store(0)
	get(h, "/api/health")
	if _, err := os.Stat(filepath.Join(s.cfg.state, "refresh")); err != nil {
		t.Error("the drive is here but the last check said missing: a new check wasn't asked for")
	}
	_ = os.Remove(filepath.Join(s.cfg.state, "refresh"))
	_ = os.WriteFile(filepath.Join(s.cfg.state, "health.json"), []byte(`{"collectedAt":1,"drive":{"state":"ok"}}`), 0o644)
	nas.LastCheckAsked.Store(0)
	get(h, "/api/health")
	if _, err := os.Stat(filepath.Join(s.cfg.state, "refresh")); err == nil {
		t.Error("a check was asked for when the reading agrees")
	}
}

// Vault passes /api/home through to the home service, and says so plainly when it isn't running.
func TestHomeThroughVault(t *testing.T) {
	old := homeAddr
	homeAddr = "127.0.0.1:1" // before Vault sets up its routes, which read it
	defer func() { homeAddr = old }()
	_, h, _ := setup(t)
	w := get(h, "/api/home")
	if w.Code == 200 || !strings.Contains(w.Body.String(), "Home controls aren't running") {
		t.Errorf("home not running: %d %s", w.Code, w.Body)
	}
}
