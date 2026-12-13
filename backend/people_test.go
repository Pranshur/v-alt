package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"vault/links"
)

// The owner adds people; each is handed to their own Vault, sees only their part, and has a storage limit.
func TestPeople(t *testing.T) {
	s, h, root := setup(t)
	as := func(login string) func(*http.Request) {
		return func(r *http.Request) { r.Header.Set("Tailscale-User-Login", login) }
	}
	for _, bad := range []string{`{"login":"nope","name":"A"}`, `{"login":"` + owner + `","name":"Me"}`, `{"login":"a@b.c","name":"Bad\"Name"}`, `{"login":"a@b.c","name":""}`} {
		if post(h, "/api/people/add", bad).Code == 200 {
			t.Errorf("accepted %s", bad)
		}
	}
	if w := post(h, "/api/people/add", `{"login":"Friend@Gmail.com","name":"Asha K","quotaGB":1}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"id":"asha-k"`) {
		t.Fatalf("add: %d %s", w.Code, w.Body.String())
	}
	if post(h, "/api/people/add", `{"login":"friend@gmail.com","name":"Again"}`).Code != http.StatusConflict {
		t.Error("the same login twice")
	}
	for _, p := range []string{".nas_users/asha-k", "Shared"} {
		if st, err := os.Stat(filepath.Join(root, p)); err != nil || !st.IsDir() {
			t.Errorf("%s should exist", p)
		}
	}
	list := loadMembers(s.cfg.state)
	if len(list) != 1 || list[0].Login != "friend@gmail.com" || list[0].Port != firstPort || list[0].Quota != 1e9 {
		t.Fatalf("saved: %+v", list)
	}

	// Their requests go to their own Vault; strangers are still refused.
	theirs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("their vault: " + r.Header.Get("Tailscale-User-Login") + " at " + r.Host + r.URL.Path))
	}))
	t.Cleanup(theirs.Close)
	list[0].Port, _ = strconv.Atoi(theirs.URL[strings.LastIndex(theirs.URL, ":")+1:])
	_ = saveMembers(s.cfg.state, list)
	if b := get(h, "/api/list?path=", as("friend@gmail.com")).Body.String(); b != "their vault: friend@gmail.com at "+host+"/api/list" {
		t.Errorf("handed over: %q", b)
	}
	if get(h, "/api/list?path=", as("stranger@gmail.com")).Code != http.StatusForbidden {
		t.Error("a stranger got in")
	}

	// The owner sees how much each person uses.
	_ = os.WriteFile(filepath.Join(root, ".nas_users/asha-k/notes.txt"), make([]byte, 1000), 0o644)
	if b := get(h, "/api/people?fresh=1").Body.String(); !strings.Contains(b, `"used":1000`) || !strings.Contains(b, `"quota":1000000000`) {
		t.Errorf("people: %s", b)
	}
	if post(h, "/api/people/change", `{"id":"asha-k","quotaGB":2}`).Code != 200 || loadMembers(s.cfg.state)[0].Quota != 2e9 {
		t.Error("changing the limit")
	}
	if post(h, "/api/people/change", `{"id":"asha-k","backup":false}`).Code != 200 || !loadMembers(s.cfg.state)[0].NoBackup || !strings.Contains(get(h, "/api/people").Body.String(), `"backup":false`) {
		t.Error("leaving someone out of the backup")
	}
	if post(h, "/api/people/change", `{"id":"asha-k","remove":true}`).Code != 200 || len(loadMembers(s.cfg.state)) != 0 {
		t.Error("removing")
	}
	if r := loadUsers(s.cfg.state).Removed; len(r) != 1 {
		t.Error("removing someone keeps them in Removed")
	} else if _, err := os.Stat(filepath.Join(root, removedDir, r[0].Folder, "notes.txt")); err != nil {
		t.Error("removing someone must keep their files, for 30 days")
	}

	// A person's own Vault: no owner features, and the limit holds.
	home := t.TempDir()
	_ = os.MkdirAll(filepath.Join(home, "Shared"), 0o755)
	_ = os.WriteFile(filepath.Join(home, "big.bin"), make([]byte, 900), 0o644)
	_ = os.WriteFile(filepath.Join(home, "Shared/everyone.bin"), make([]byte, 5000), 0o644)
	// The owner's films and series, seen in their space to watch: not theirs, so not counted either.
	_ = os.MkdirAll(filepath.Join(home, ".nas_movies/Film 2020"), 0o755)
	_ = os.WriteFile(filepath.Join(home, ".nas_movies/Film 2020/Film.mkv"), make([]byte, 70000), 0o644)
	_ = os.MkdirAll(filepath.Join(home, ".nas_tvshows/Show"), 0o755)
	_ = os.WriteFile(filepath.Join(home, ".nas_tvshows/Show/E1.mkv"), make([]byte, 30000), 0o644)
	m, err := newServer(config{root: home, owner: "friend@gmail.com", host: host, state: t.TempDir(), member: true, name: "Asha K", quota: 1000})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.root.Close() })
	mh := m.routes()
	if b := get(mh, "/api/me", as("friend@gmail.com")).Body.String(); !strings.Contains(b, `"role":"member"`) || !strings.Contains(b, `"used":900`) {
		t.Errorf("me (Shared and the owner's library don't count towards the limit): %s", b)
	}
	if get(mh, "/api/list?path=", as(owner)).Code != http.StatusForbidden {
		t.Error("a person's V-alt answers only to them")
	}
	for _, p := range []string{"/api/torrents", "/api/health", "/api/people", "/api/notifications", "/api/sites"} {
		if get(mh, p, as("friend@gmail.com")).Code != http.StatusNotFound {
			t.Errorf("%s should not exist for a person", p)
		}
	}
	w := post(mh, "/api/upload/start", `{"path":"","name":"more.bin","size":500}`, as("friend@gmail.com"))
	if w.Code != http.StatusInsufficientStorage || !strings.Contains(w.Body.String(), "Your space is full") {
		t.Errorf("over the limit: %d %s", w.Code, w.Body.String())
	}
	if post(mh, "/api/upload/start", `{"path":"","name":"small.bin","size":50}`, as("friend@gmail.com")).Code != 200 {
		t.Error("under the limit should be fine")
	}
}

// Shared folders: the owner picks who's in each; a person's Vault is shown only theirs.
func TestShares(t *testing.T) {
	s, h, root := setup(t)
	post(h, "/api/people/add", `{"login":"a@x.com","name":"Asha"}`)
	post(h, "/api/people/add", `{"login":"b@x.com","name":"Ben"}`)
	for _, bad := range []string{`{"name":"../etc","people":[]}`, `{"name":"a:b","people":[]}`, `{"name":"x\"y","people":[]}`, `{"name":"Trip","people":[{"id":"nobody"}]}`} {
		if post(h, "/api/shares/save", bad).Code == 200 {
			t.Errorf("accepted %s", bad)
		}
	}
	if w := post(h, "/api/shares/save", `{"name":"Trip 2026","people":[{"id":"asha","editor":true}]}`); w.Code != 200 {
		t.Fatalf("save: %d %s", w.Code, w.Body.String())
	}
	post(h, "/api/shares/save", `{"name":"Family","people":[{"id":"asha","editor":true},{"id":"ben","editor":true}]}`)
	if st, err := os.Stat(filepath.Join(root, "Shared/Trip 2026")); err != nil || !st.IsDir() {
		t.Error("the shared folder should exist on the drive")
	}
	doc := loadUsers(s.cfg.state)
	if d := shareDropIn("/mnt/nas", member{ID: "asha"}, doc.Shares); !strings.Contains(d, `BindPaths=-"/mnt/nas/Shared/Trip 2026":"/mnt/nas/.nas_users/asha/Shared/Trip 2026"`) || !strings.Contains(d, `/Shared/Family":`) {
		t.Errorf("asha's settings: %s", d)
	}
	if d := shareDropIn("/mnt/nas", member{ID: "ben"}, doc.Shares); strings.Contains(d, "Trip") || !strings.Contains(d, "Family") {
		t.Errorf("ben sees only Family: %s", d)
	}
	// Someone new is added to a shared folder; someone removed leaves them all.
	post(h, "/api/people/add", `{"login":"c@x.com","name":"Chen"}`)
	post(h, "/api/shares/save", `{"name":"Family","people":[{"id":"asha","editor":true},{"id":"ben","editor":true},{"id":"chen","editor":true}]}`)
	if m := loadUsers(s.cfg.state).Shares[1].Members; strings.Join(m, ",") != "asha,ben,chen" {
		t.Errorf("Family: %v", m)
	}
	post(h, "/api/people/change", `{"id":"asha","remove":true}`)
	for _, sh := range loadUsers(s.cfg.state).Shares {
		for _, id := range sh.Members {
			if id == "asha" {
				t.Errorf("asha is still in %s", sh.Name)
			}
		}
	}
	if sh := loadUsers(s.cfg.state).Shares[0]; sh.Name != "Trip 2026" || len(sh.Members) != 0 {
		t.Errorf("Trip 2026 after asha left: %+v", sh)
	}
	_ = os.WriteFile(filepath.Join(root, "Shared/Trip 2026/photo.jpg"), []byte("x"), 0o644)
	post(h, "/api/shares/remove", `{"name":"Trip 2026"}`)
	if len(loadUsers(s.cfg.state).Shares) != 1 {
		t.Error("remove")
	}
	if _, err := os.Stat(filepath.Join(root, "Shared/Trip 2026/photo.jpg")); err != nil {
		t.Error("removing a shared folder keeps its files")
	}
	// One of the owner's own folders, view only, without a copy.
	_ = os.MkdirAll(filepath.Join(root, "Pictures"), 0o755)
	for _, bad := range []string{`{"name":"Mine","path":".nas_users/ben"}`, `{"name":"Up","path":"../x"}`, `{"name":"Gone","path":"Nowhere"}`, `{"name":"Dots","path":".vault"}`, `{"name":"Films","path":".nas_movies"}`} {
		if post(h, "/api/shares/save", bad).Code == 200 {
			t.Errorf("accepted %s", bad)
		}
	}
	if w := post(h, "/api/shares/save", `{"name":"Pictures","path":"Pictures","people":[{"id":"ben"},{"id":"chen"}]}`); w.Code != 200 {
		t.Fatalf("share Pictures: %d %s", w.Code, w.Body.String())
	}
	if d := shareDropIn("/mnt/nas", member{ID: "ben"}, loadUsers(s.cfg.state).Shares); !strings.Contains(d, `BindReadOnlyPaths=-"/mnt/nas/Pictures":"/mnt/nas/.nas_users/ben/Shared/Pictures"`) {
		t.Errorf("Pictures, view only: %s", d)
	}
	if _, err := os.Stat(filepath.Join(root, "Shared/Pictures")); err == nil {
		t.Error("sharing an existing folder mustn't make a new one")
	}
}

// Media access is one switch: the library appears hidden in their space, view only, and they get the same library,
// their own progress, and no casting to the owner's TV.
func TestMediaAccess(t *testing.T) {
	s, h, root := setup(t)
	_ = os.MkdirAll(filepath.Join(root, ".nas_movies"), 0o755)
	_ = os.WriteFile(filepath.Join(root, ".nas_movies/Orbit.2021.1080p.mkv"), []byte("x"), 0o644)
	post(h, "/api/people/add", `{"login":"a@x.com","name":"Asha","media":true}`)
	post(h, "/api/people/add", `{"login":"b@x.com","name":"Bina"}`)
	list := loadMembers(s.cfg.state)
	if !list[0].Media || list[1].Media {
		t.Fatalf("media access saved: %+v", list)
	}
	if d := shareDropIn("/mnt/nas", list[0], nil); !strings.Contains(d, `BindReadOnlyPaths="/mnt/nas/.nas_movies":"/mnt/nas/.nas_users/asha/.nas_movies"`) || !strings.Contains(d, `/.nas_tvshows":`) {
		t.Errorf("Asha's media: %s", d)
	}
	if d := shareDropIn("/mnt/nas", list[1], nil); strings.Contains(d, "nas_movies") {
		t.Errorf("Bina has none: %s", d)
	}
	if w := post(h, "/api/people/change", `{"id":"bina","media":true}`); w.Code != 200 || !loadMembers(s.cfg.state)[1].Media {
		t.Errorf("turning it on later: %d %s", w.Code, w.Body.String())
	}
	if b := get(h, "/api/people").Body.String(); !strings.Contains(b, `"media":true`) {
		t.Errorf("people list shows it: %s", b)
	}

	// Asha's own Vault, as the setup step leaves it.
	home, state := t.TempDir(), t.TempDir()
	_ = os.MkdirAll(filepath.Join(home, ".nas_movies"), 0o755)
	_ = os.WriteFile(filepath.Join(home, ".nas_movies/Orbit.2021.1080p.mkv"), []byte("x"), 0o644)
	_ = os.WriteFile(filepath.Join(state, "access.json"), []byte(`{"media":true}`), 0o600)
	m, err := newServer(config{root: home, owner: "a@x.com", host: host, state: state, member: true, name: "Asha"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.root.Close() })
	mh := m.routes()
	as := func(r *http.Request) { r.Header.Set("Tailscale-User-Login", "a@x.com") }
	if b := get(mh, "/api/library", as).Body.String(); !strings.Contains(b, `"path":".nas_movies/Orbit.2021.1080p.mkv","title":"Orbit","year":"2021","kind":"movie"`) {
		t.Errorf("Asha's library: %s", b)
	}
	if b := get(mh, "/api/me", as).Body.String(); !strings.Contains(b, `"media":true`) {
		t.Errorf("me: %s", b)
	}
	if b := get(mh, "/api/list?path=", as).Body.String(); strings.Contains(b, "nas_movies") {
		t.Errorf("the library stays out of Files: %s", b)
	}
	if w := post(mh, "/api/progress", `{"path":".nas_movies/Orbit.2021.1080p.mkv","position":600,"duration":9000}`, as); w.Code != 200 {
		t.Errorf("his own progress: %d %s", w.Code, w.Body.String())
	}
	if post(mh, "/api/cast", `{"path":".nas_movies/Orbit.2021.1080p.mkv"}`, as).Code != http.StatusNotFound {
		t.Error("the owner's TV is the owner's")
	}
}

// Someone with media access can find and download films and series; others get none of it.
func TestMemberTorrents(t *testing.T) {
	s, h, _ := setup(t)
	post(h, "/api/people/add", `{"login":"a@x.com","name":"Asha","media":true}`)
	post(h, "/api/people/add", `{"login":"b@x.com","name":"Bina"}`)
	theirs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("their vault")) }))
	t.Cleanup(theirs.Close)
	list := loadMembers(s.cfg.state)
	for i := range list {
		list[i].Port, _ = strconv.Atoi(theirs.URL[strings.LastIndex(theirs.URL, ":")+1:])
	}
	_ = saveMembers(s.cfg.state, list)
	as := func(login string) func(*http.Request) {
		return func(r *http.Request) { r.Header.Set("Tailscale-User-Login", login) }
	}
	// Search isn't set up in this test, so the owner's Vault answering shows as "not set up", not their Vault's reply.
	if b := get(h, "/api/sites", as("a@x.com")).Body.String(); strings.Contains(b, "their vault") {
		t.Error("Asha's search should be answered by the owner's V-alt")
	}
	if b := post(h, "/api/torrent-search/get", `{"link":"magnet:?xt=urn:btih:abc"}`, as("a@x.com")).Body.String(); strings.Contains(b, "their vault") {
		t.Errorf("Asha downloads through the owner's V-alt: %s", b)
	}
	if b := get(h, "/api/sites", as("b@x.com")).Body.String(); b != "their vault" {
		t.Errorf("Bina has no media access, so her own V-alt answers (and refuses): %q", b)
	}
	if b := post(h, "/api/torrents/add", `{"magnet":"magnet:?xt=urn:btih:abc"}`, as("a@x.com")).Body.String(); b != "their vault" {
		t.Errorf("adding magnet links stays the owner's: %q", b)
	}
}

// Anyone can share one of their folders, each person as a reader or an editor, and the Shared tab says who shared
// what with whom.
func TestPeopleShare(t *testing.T) {
	s, h, root := setup(t)
	post(h, "/api/people/add", `{"login":"a@x.com","name":"Asha"}`)
	post(h, "/api/people/add", `{"login":"b@x.com","name":"Bina"}`)
	_ = os.MkdirAll(filepath.Join(root, ".nas_users/asha/Trip"), 0o755)
	m := loadMembers(s.cfg.state)[0]
	as := func(r *http.Request) *http.Request { return withMember(r, m) }
	req := func(method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		w := httptest.NewRecorder()
		var err error
		if method == "GET" {
			err = s.handleShares(w, as(r))
		} else if path == "/api/shares/save" {
			err = s.handleShareSave(w, as(r))
		} else {
			err = s.handleShareRemove(w, as(r))
		}
		if err != nil {
			var he httpError
			if errors.As(err, &he) {
				w.Code = he.Code
			}
		}
		return w
	}
	if w := req("POST", "/api/shares/save", `{"name":"Trip","path":"Trip","people":[{"id":"owner","editor":false},{"id":"bina","editor":true}]}`); w.Code != 200 {
		t.Fatalf("Asha shares Trip: %d %s", w.Code, w.Body.String())
	}
	for _, bad := range []string{`{"name":"Up","path":"../bina"}`, `{"name":"Others","path":"Shared/x"}`, `{"name":"Self","path":"Trip","people":[{"id":"asha"}]}`} {
		if req("POST", "/api/shares/save", bad).Code == 200 {
			t.Errorf("accepted %s", bad)
		}
	}
	sh := loadUsers(s.cfg.state).Shares[0]
	if sh.Owner != "asha" || sh.Path != ".nas_users/asha/Trip" || !sh.Editor("bina") || sh.Editor("owner") {
		t.Fatalf("saved: %+v", sh)
	}
	if d := shareDropIn("/mnt/nas", member{ID: "bina"}, loadUsers(s.cfg.state).Shares); !strings.Contains(d, `BindPaths=-"/mnt/nas/.nas_users/asha/Trip":"/mnt/nas/.nas_users/bina/Shared/Trip"`) {
		t.Errorf("Bina edits it: %s", d)
	}
	if b := get(h, "/api/shares").Body.String(); !strings.Contains(b, `"withMe":[{"by":"Asha","mine":false,"name":"Trip","newFolder":false,"path":".nas_users/asha/Trip"`) || !strings.Contains(b, `"role":"reader"`) {
		t.Errorf("the owner's Shared tab: %s", b)
	}
	if b := req("GET", "/api/shares", "").Body.String(); !strings.Contains(b, `"byMe":[{"by":"Asha","mine":true,"name":"Trip","newFolder":false,"path":"Trip"`) || !strings.Contains(b, `{"id":"bina","name":"Bina","role":"editor"}`) {
		t.Errorf("Asha's Shared tab: %s", b)
	}
	if ms := memberShares("bina", loadUsers(s.cfg.state)); len(ms) != 1 || ms[0].ReadOnly || !ms[0].People[0].Shared || ms[0].People[0].Name != "Asha" {
		t.Errorf("Bina's summary: %+v", ms)
	}
	// Only whoever shared it changes it; the owner can stop any share.
	post(h, "/api/shares/save", `{"name":"Family","people":[{"id":"bina"}]}`)
	if req("POST", "/api/shares/save", `{"name":"Family","path":"Trip"}`).Code != http.StatusConflict {
		t.Error("Asha took over the owner's share")
	}
	if req("POST", "/api/shares/remove", `{"name":"Family"}`).Code != http.StatusForbidden {
		t.Error("Asha stopped the owner's share")
	}
	if b := get(h, "/api/list?path=").Body.String(); strings.Contains(b, `"name":"Shared"`) || strings.Contains(b, `"name":"Users"`) {
		t.Errorf("Shared has its own tab and people's spaces are under People, not folders at the top: %s", b)
	}
	// What a person keeps is theirs: the owner sees how much, never what.
	for _, u := range []string{"/api/list?path=.nas_users/asha", "/api/file?path=.nas_users/asha/Trip/a.txt", "/api/thumb?path=.nas_users/asha/Trip/a.jpg",
		"/api/zip?paths=.nas_users/asha"} {
		if w := get(h, u); w.Code == 200 || strings.Contains(w.Body.String(), "Trip") {
			t.Errorf("the owner reached a person's files: %s → %d %s", u, w.Code, w.Body.String())
		}
	}
	for _, body := range []string{`{"paths":[".nas_users/asha"]}`, `{"paths":[".nas_users/asha/Trip"]}`} {
		if w := post(h, "/api/zip", body); w.Code == 200 {
			t.Errorf("the owner zipped a person's files: %s → %d", body, w.Code)
		}
	}
	// Someone removed: what they shared stops being shared.
	post(h, "/api/people/change", `{"id":"asha","remove":true}`)
	if d := loadUsers(s.cfg.state); len(d.Shares) != 1 || d.Shares[0].Name != "Family" {
		t.Errorf("Asha's shares should go with him: %+v", d.Shares)
	}
}

// Shares and links follow what they share when it's renamed or moved, and end, after asking, when it's trashed.
func TestSharesFollowFiles(t *testing.T) {
	s, h, root := setup(t)
	post(h, "/api/people/add", `{"login":"a@x.com","name":"Asha"}`)
	_ = os.MkdirAll(filepath.Join(root, "Trip/Day 1"), 0o755)
	_ = os.MkdirAll(filepath.Join(root, "Archive"), 0o755)
	_ = os.WriteFile(filepath.Join(root, "Trip/Day 1/beach.jpg"), []byte("x"), 0o644)
	post(h, "/api/shares/save", `{"name":"Trip","path":"Trip","people":[{"id":"asha"}]}`)
	post(h, "/api/links", `{"path":"Trip/Day 1/beach.jpg","hours":24}`)
	if w := post(h, "/api/rename", `{"path":"Trip","name":"Kullu"}`); w.Code != 200 {
		t.Fatalf("rename: %d %s", w.Code, w.Body.String())
	}
	if sh := loadUsers(s.cfg.state).Shares[0]; sh.Path != "Kullu" {
		t.Errorf("the share follows a rename: %+v", sh)
	}
	if l := links.Load(s.cfg.state)[0]; l.Path != "Kullu/Day 1/beach.jpg" {
		t.Errorf("so does a link to something inside: %+v", l)
	}
	if w := post(h, "/api/move", `{"paths":["Kullu"],"dest":"Archive"}`); w.Code != 200 {
		t.Fatalf("move: %d %s", w.Code, w.Body.String())
	}
	if sh, l := loadUsers(s.cfg.state).Shares[0], links.Load(s.cfg.state)[0]; sh.Path != "Archive/Kullu" || l.Path != "Archive/Kullu/Day 1/beach.jpg" {
		t.Errorf("and a move: %+v %+v", sh, l)
	}
	w := post(h, "/api/trash", `{"path":"Archive/Kullu"}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "shared with Asha") || !strings.Contains(w.Body.String(), "1 link") {
		t.Fatalf("trashing something shared asks first: %d %s", w.Code, w.Body.String())
	}
	if _, err := os.Stat(filepath.Join(root, "Archive/Kullu")); err != nil {
		t.Error("nothing is trashed before the answer")
	}
	if w := post(h, "/api/trash", `{"path":"Archive/Kullu","confirm":true}`); w.Code != 200 {
		t.Fatalf("confirmed: %d %s", w.Code, w.Body.String())
	}
	if len(loadUsers(s.cfg.state).Shares) != 0 || len(links.Load(s.cfg.state)) != 0 {
		t.Error("trashed, its share and link end")
	}
	// A shared folder that has gone missing is skipped by the person's Vault rather than stopping it.
	if d := shareDropIn("/mnt/nas", member{ID: "asha"}, []share{{Name: "Gone", Path: "Gone", Members: []string{"asha"}}}); !strings.Contains(d, `BindReadOnlyPaths=-"/mnt/nas/Gone"`) {
		t.Errorf("drop-in: %s", d)
	}
	// Someone removed: their links stop with them.
	_ = os.MkdirAll(filepath.Join(root, ".nas_users/asha/Docs"), 0o755)
	m := loadMembers(s.cfg.state)[0]
	_ = s.handleLinkMake(httptest.NewRecorder(), withMember(httptest.NewRequest("POST", "/api/links", strings.NewReader(`{"path":"Docs","hours":24}`)), m))
	if len(links.Load(s.cfg.state)) != 1 {
		t.Fatal("Asha's link")
	}
	post(h, "/api/people/change", `{"id":"asha","remove":true}`)
	if len(links.Load(s.cfg.state)) != 0 {
		t.Error("removing Asha stops her links")
	}
}

// Someone's rename in their own space, or inside a folder shared with them, keeps shares and links in step too.
func TestMemberRenamesFollowed(t *testing.T) {
	s, h, root := setup(t)
	post(h, "/api/people/add", `{"login":"a@x.com","name":"Asha"}`)
	_ = os.MkdirAll(filepath.Join(root, "Shared/Family/Old"), 0o755)
	post(h, "/api/shares/save", `{"name":"Family","people":[{"id":"asha","editor":true}]}`)
	post(h, "/api/links", `{"path":"Shared/Family/Old","hours":24}`)
	m := loadMembers(s.cfg.state)[0]
	drive := s.driveOf(m)
	if drive("Shared/Family/Old") != "Shared/Family/Old" || drive("Docs/x") != ".nas_users/asha/Docs/x" {
		t.Errorf("drive: %q %q", drive("Shared/Family/Old"), drive("Docs/x"))
	}
	// Her Vault would do the rename; here it's done on the drive as her Vault would.
	r := httptest.NewRequest("POST", "/api/rename", strings.NewReader(`{"path":"Shared/Family/Old","name":"New"}`))
	s.followAnswer(httptest.NewRecorder(), r, drive, func(w http.ResponseWriter, r *http.Request) {
		_ = os.Rename(filepath.Join(root, "Shared/Family/Old"), filepath.Join(root, "Shared/Family/New"))
		movesAnswer(w, map[string]any{"path": "Shared/Family/New"}, []move{{"Shared/Family/Old", "Shared/Family/New"}})
	})
	if l := links.Load(s.cfg.state)[0]; l.Path != "Shared/Family/New" {
		t.Errorf("the owner's link follows Asha's rename: %+v", l)
	}
}

// Removing someone keeps their space for 30 days, to restore or delete, with a warning 3 days before it goes.
func TestRemovedPeople(t *testing.T) {
	s, h, root := setup(t)
	post(h, "/api/people/add", `{"login":"a@x.com","name":"Asha","media":true}`)
	_ = os.MkdirAll(filepath.Join(root, ".nas_users/asha/Docs"), 0o755)
	_ = os.WriteFile(filepath.Join(root, ".nas_users/asha/Docs/cv.pdf"), []byte("cv"), 0o644)
	post(h, "/api/people/change", `{"id":"asha","remove":true}`)
	doc := loadUsers(s.cfg.state)
	if len(doc.Members) != 0 || len(doc.Removed) != 1 || !doc.Removed[0].Media {
		t.Fatalf("removed: %+v", doc)
	}
	folder := doc.Removed[0].Folder
	if _, err := os.Stat(filepath.Join(root, removedDir, folder, "Docs/cv.pdf")); err != nil {
		t.Errorf("her files wait in %s: %v", folder, err)
	}
	if b := get(h, "/api/people").Body.String(); !strings.Contains(b, `"folder":"`+folder+`"`) {
		t.Errorf("People lists her as removed: %s", b)
	}
	// Restored, as she was.
	if w := post(h, "/api/people/restore", `{"folder":"`+folder+`"}`); w.Code != 200 {
		t.Fatalf("restore: %d %s", w.Code, w.Body.String())
	}
	if m := loadMembers(s.cfg.state); len(m) != 1 || m[0].ID != "asha" || !m[0].Media {
		t.Errorf("back: %+v", m)
	}
	if _, err := os.Stat(filepath.Join(root, ".nas_users/asha/Docs/cv.pdf")); err != nil {
		t.Error("with her files where they were")
	}
	// Removed again, then deleted at once.
	post(h, "/api/people/change", `{"id":"asha","remove":true}`)
	folder = loadUsers(s.cfg.state).Removed[0].Folder
	if w := post(h, "/api/people/forget", `{"folder":"`+folder+`"}`); w.Code != 200 {
		t.Fatalf("forget: %d", w.Code)
	}
	if _, err := os.Stat(filepath.Join(root, removedDir, folder)); err == nil || len(loadUsers(s.cfg.state).Removed) != 0 {
		t.Error("deleting now deletes them")
	}
	// Left to run out: a warning 3 days before, then gone.
	post(h, "/api/people/add", `{"login":"b@x.com","name":"Bina"}`)
	post(h, "/api/people/change", `{"id":"bina","remove":true}`)
	folder = loadUsers(s.cfg.state).Removed[0].Folder
	start := time.Unix(loadUsers(s.cfg.state).Removed[0].RemovedAt, 0)
	s.purgeRemoved(start.Add(20 * 24 * time.Hour))
	if strings.Contains(get(h, "/api/notifications").Body.String(), "Bina") {
		t.Error("no warning yet at 20 days")
	}
	s.purgeRemoved(start.Add(28 * 24 * time.Hour))
	s.purgeRemoved(start.Add(28*24*time.Hour + time.Hour))
	if b := get(h, "/api/notifications").Body.String(); strings.Count(b, "Bina's files go soon") != 1 {
		t.Errorf("one warning at 28 days: %s", b)
	}
	if _, err := os.Stat(filepath.Join(root, removedDir, folder)); err != nil {
		t.Error("not deleted before 30 days")
	}
	s.purgeRemoved(start.Add(31 * 24 * time.Hour))
	if _, err := os.Stat(filepath.Join(root, removedDir, folder)); err == nil || len(loadUsers(s.cfg.state).Removed) != 0 {
		t.Error("deleted after 30 days")
	}
}

// The older layout moves itself: Users becomes the hidden .nas_users, with shares and links following.
func TestMoveUsersFolder(t *testing.T) {
	s, h, root := setup(t)
	post(h, "/api/people/add", `{"login":"a@x.com","name":"Asha"}`)
	_ = os.RemoveAll(filepath.Join(root, usersDir))
	_ = os.MkdirAll(filepath.Join(root, "Users/asha/Trip"), 0o755)
	doc := loadUsers(s.cfg.state)
	doc.Shares = []share{{Name: "Trip", Owner: "asha", Path: "Users/asha/Trip", Members: []string{ownerID}}}
	_ = saveUsers(s.cfg.state, doc)
	seedLinks(s.cfg.state, []shareLink{{Token: strings.Repeat("a", 22), Path: "Users/asha/Trip", Name: "Trip", Dir: true, By: "asha", Expires: time.Now().Add(time.Hour).Unix()}})
	s.moveUsersFolder()
	if _, err := os.Stat(filepath.Join(root, ".nas_users/asha/Trip")); err != nil {
		t.Error("moved")
	}
	if sh, l := loadUsers(s.cfg.state).Shares[0], links.Load(s.cfg.state)[0]; sh.Path != ".nas_users/asha/Trip" || l.Path != ".nas_users/asha/Trip" {
		t.Errorf("followed: %+v %+v", sh, l)
	}
	if b := get(h, "/api/list?path=").Body.String(); strings.Contains(b, "nas_users") || strings.Contains(b, `"Users"`) {
		t.Errorf("hidden from Files: %s", b)
	}
	if w := get(h, "/api/list?path=.nas_users/asha"); w.Code == 200 {
		t.Errorf("nor can the owner open a person's space: %d", w.Code)
	}
}

// The house can be given to someone, as media can: they use the lights, the AC and the buttons through the
// owner's Vault, but can't set anything up. Without it, their requests go to their own Vault, which has no house.
func TestHomeSharing(t *testing.T) {
	house := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("house: " + r.Method + " " + r.URL.Path))
	}))
	t.Cleanup(house.Close)
	old := homeAddr
	homeAddr = strings.TrimPrefix(house.URL, "http://") // before Vault sets up its routes, which read it
	defer func() { homeAddr = old }()
	s, h, _ := setup(t)
	as := func(r *http.Request) { r.Header.Set("Tailscale-User-Login", "friend@gmail.com") }
	if post(h, "/api/people/add", `{"login":"friend@gmail.com","name":"Asha"}`).Code != 200 {
		t.Fatal("add")
	}
	theirs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("their vault: " + r.URL.Path))
	}))
	t.Cleanup(theirs.Close)
	list := loadMembers(s.cfg.state)
	list[0].Port, _ = strconv.Atoi(theirs.URL[strings.LastIndex(theirs.URL, ":")+1:])
	_ = saveMembers(s.cfg.state, list)

	if b := get(h, "/api/home", as).Body.String(); b != "their vault: /api/home" {
		t.Errorf("without the house, their V-alt answers: %q", b)
	}
	if post(h, "/api/people/change", `{"id":"asha","home":true}`).Code != 200 || !loadMembers(s.cfg.state)[0].Home || !strings.Contains(get(h, "/api/people").Body.String(), `"home":true`) {
		t.Fatal("giving the house")
	}
	if b := get(h, "/api/shares").Body.String(); !strings.Contains(b, `"home":[{"id":"asha","name":"Asha"}]`) {
		t.Errorf("Shared lists who has the house: %s", b)
	}
	for _, p := range []string{"/api/home/light", "/api/home/press", "/api/home/ac/set", "/api/home/saved"} {
		if b := post(h, p, `{}`, as).Body.String(); b != "house: POST "+p {
			t.Errorf("%s with the house: %q", p, b)
		}
	}
	if b := get(h, "/api/home", as).Body.String(); b != "house: GET /api/home" {
		t.Errorf("the house, read: %q", b)
	}
	// Setting up stays the owner's.
	for _, p := range []string{"/api/home/learn", "/api/home/buttons", "/api/home/remove", "/api/home/schedule", "/api/home/discover", "/api/home/ac", "/api/home/rename"} {
		if b := post(h, p, `{}`, as).Body.String(); strings.HasPrefix(b, "house:") {
			t.Errorf("%s reached the house for someone given it", p)
		}
	}
	// Their own Vault says they have it, so the Home tab shows.
	st := t.TempDir()
	_ = os.WriteFile(filepath.Join(st, "access.json"), []byte(`{"media":false,"home":true}`), 0o600)
	m, err := newServer(config{root: t.TempDir(), owner: "friend@gmail.com", host: host, state: st, member: true, name: "Asha"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.root.Close() })
	if b := get(m.routes(), "/api/me", as).Body.String(); !strings.Contains(b, `"home":true`) {
		t.Errorf("me: %s", b)
	}
}

// People's V-alts get ports from 8090 up, never one V-alt's own parts use (the house on 8095, the add-on on 8097).
func TestPeoplePortsSkipReserved(t *testing.T) {
	var list []member
	for range 8 {
		list = append(list, member{Port: freePort(list)})
	}
	for _, m := range list {
		if reservedPort(m.Port) {
			t.Errorf("a person was given %d, which V-alt uses itself", m.Port)
		}
	}
	if !reservedPort(8095) || !reservedPort(8097) || reservedPort(8090) {
		t.Error("the reserved ports come from the install profile")
	}
	// A gap left by someone removed is used again.
	list = slices.Delete(list, 1, 2)
	if p := freePort(list); p != 8091 {
		t.Errorf("the freed port: %d", p)
	}
}
