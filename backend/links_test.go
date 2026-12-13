package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"vault/install"
	"vault/links"
)

// A link opens just what it names, read-only, until it runs out or is stopped; nothing else on the drive is reachable.
func TestShareLinks(t *testing.T) {
	s, h, root := setup(t)
	_ = os.MkdirAll(filepath.Join(root, "Trip/Day 1"), 0o755)
	_ = os.WriteFile(filepath.Join(root, "Trip/Day 1/beach.jpg"), []byte("jpeg"), 0o644)
	_ = os.WriteFile(filepath.Join(root, "Trip/.secret"), []byte("no"), 0o644)
	_ = os.WriteFile(filepath.Join(root, "notes.txt"), []byte("private notes"), 0o644)
	for _, bad := range []string{`{"path":"Trip","hours":5}`, `{"path":"../x","hours":24}`, `{"path":"","hours":24}`, `{"path":"Nope","hours":24}`} {
		if post(h, "/api/links", bad).Code == 200 {
			t.Errorf("accepted %s", bad)
		}
	}
	var made struct{ URL, Token string }
	w := post(h, "/api/links", `{"path":"Trip","hours":24}`)
	_ = json.Unmarshal(w.Body.Bytes(), &made)
	if w.Code != 200 || !strings.HasPrefix(made.URL, "https://"+host+":"+install.LinksPort+"/s/") || len(made.Token) != 22 {
		t.Fatalf("make: %d %s", w.Code, w.Body.String())
	}
	if b := get(h, "/api/links?path=Trip").Body.String(); !strings.Contains(b, made.Token) {
		t.Errorf("listed: %s", b)
	}
	pub := links.Handler(s.cfg.state, root, t.TempDir(), linkSubtitles)
	open := func(p string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		pub.ServeHTTP(w, httptest.NewRequest("GET", p, nil))
		return w
	}
	if b := open("/s/" + made.Token).Body.String(); !strings.Contains(b, "Day 1") || strings.Contains(b, "secret") {
		t.Errorf("folder page: %s", b)
	}
	if b := open("/s/" + made.Token + "/d/Day%201").Body.String(); !strings.Contains(b, "beach.jpg") || !strings.Contains(b, "Download all") {
		t.Errorf("subfolder page: %s", b)
	}
	if b := open("/s/" + made.Token + "/f/Day%201/beach.jpg").Body.String(); !strings.Contains(b, `<div class="stage"><img`) || !strings.Contains(b, "Download") {
		t.Errorf("preview page: %s", b)
	}
	zw := open("/s/" + made.Token + "/zip")
	zr, err := zip.NewReader(bytes.NewReader(zw.Body.Bytes()), int64(zw.Body.Len()))
	if err != nil || len(zr.File) != 1 || zr.File[0].Name != "Trip/Day 1/beach.jpg" {
		t.Errorf("zip: %v %d", err, zw.Code)
	}
	if w := open("/s/" + made.Token + "/raw/Day%201/beach.jpg?dl=1"); w.Code != 200 || w.Body.String() != "jpeg" || !strings.Contains(w.Header().Get("Content-Disposition"), "attachment") {
		t.Errorf("download: %d %q %v", w.Code, w.Body.String(), w.Header())
	}
	for _, p := range []string{"/s/" + made.Token + "/raw/../notes.txt", "/s/" + made.Token + "/raw/.secret", "/s/" + made.Token + "/raw/%2e%2e/notes.txt", "/s/" + made.Token + "/zip/..", "/s/AAAAAAAAAAAAAAAAAAAAAA", "/api/list"} {
		if w := open(p); w.Code == 200 || strings.Contains(w.Body.String(), "private notes") || strings.Contains(w.Body.String(), `"no"`) {
			t.Errorf("%s reached: %d", p, w.Code)
		}
	}
	// A file link plays images in the page; anything else is only a download.
	var one struct{ Token string }
	_ = json.Unmarshal(post(h, "/api/links", `{"path":"Trip/Day 1/beach.jpg","hours":1}`).Body.Bytes(), &one)
	if b := open("/s/" + one.Token).Body.String(); !strings.Contains(b, `<div class="stage"><img`) || !strings.Contains(b, "Download") {
		t.Errorf("file page: %s", b)
	}
	// Expired, and stopped.
	list := links.Load(s.cfg.state)
	list[1].Expires = time.Now().Add(-time.Minute).Unix()
	seedLinks(s.cfg.state, list)
	if open("/s/"+one.Token).Code != http.StatusGone {
		t.Error("an expired link should say so")
	}
	post(h, "/api/links/remove", `{"token":"`+made.Token+`"}`)
	if open("/s/"+made.Token).Code != http.StatusNotFound {
		t.Error("a stopped link should stop at once")
	}
	// Someone let in links only their own things.
	post(h, "/api/people/add", `{"login":"a@x.com","name":"Asha"}`)
	_ = os.MkdirAll(filepath.Join(root, ".nas_users/asha/Docs"), 0o755)
	m := loadMembers(s.cfg.state)[0]
	mk := func(body string) int {
		r := withMember(httptest.NewRequest("POST", "/api/links", strings.NewReader(body)), m)
		err := s.handleLinkMake(httptest.NewRecorder(), r)
		var he httpError
		if errors.As(err, &he) {
			return he.Code
		}
		if err != nil {
			return 500
		}
		return 200
	}
	if mk(`{"path":"Docs","hours":24}`) != 200 || links.Load(s.cfg.state)[len(links.Load(s.cfg.state))-1].Path != ".nas_users/asha/Docs" {
		t.Error("Asha links his own folder")
	}
	if mk(`{"path":"Shared/Family","hours":24}`) == 200 || mk(`{"path":".nas_movies","hours":24}`) == 200 {
		t.Error("only his own things")
	}
}

// A link can be limited to a number of people, each counted once however much they look around, and changed later.
func TestLinkLimits(t *testing.T) {
	s, h, root := setup(t)
	_ = os.WriteFile(filepath.Join(root, "notes.txt"), []byte("hello"), 0o644)
	var made struct{ Token string }
	_ = json.Unmarshal(post(h, "/api/links", `{"path":"notes.txt","hours":24,"opens":1}`).Body.Bytes(), &made)
	opens := t.TempDir()
	pub := links.Handler(s.cfg.state, root, opens, linkSubtitles)
	visit := func(p string, cookies []*http.Cookie) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", p, nil)
		for _, c := range cookies {
			r.AddCookie(c)
		}
		w := httptest.NewRecorder()
		pub.ServeHTTP(w, r)
		return w
	}
	first := visit("/s/"+made.Token, nil)
	if first.Code != 200 || !strings.Contains(first.Body.String(), "hello") {
		t.Fatalf("first visitor: %d", first.Code)
	}
	jar := first.Result().Cookies()
	if visit("/s/"+made.Token+"/raw?dl=1", jar).Code != 200 || visit("/s/"+made.Token, jar).Code != 200 {
		t.Error("the same visitor looking around isn't counted again")
	}
	if w := visit("/s/"+made.Token, nil); w.Code != http.StatusGone || !strings.Contains(w.Body.String(), "used up") {
		t.Errorf("a second person: %d", w.Code)
	}
	forged := []*http.Cookie{{Name: jar[0].Name, Value: strings.Repeat("0", 64)}}
	if visit("/s/"+made.Token, forged).Code != http.StatusGone {
		t.Error("a made-up cookie doesn't get in")
	}
	// Changed afterwards: more opens, longer.
	if w := post(h, "/api/links/change", `{"token":"`+made.Token+`","opens":5,"hours":720}`); w.Code != 200 {
		t.Fatalf("change: %d %s", w.Code, w.Body.String())
	}
	if l := links.Load(s.cfg.state)[0]; l.MaxOpens != 5 || l.Expires < time.Now().Add(700*time.Hour).Unix() {
		t.Errorf("changed: %+v", l)
	}
	if visit("/s/"+made.Token, nil).Code != 200 {
		t.Error("with more opens allowed, someone new gets in")
	}
	if post(h, "/api/links/change", `{"token":"`+made.Token+`","hours":3}`).Code == 200 {
		t.Error("only the offered lifetimes")
	}
}

// Links say how they're doing (opened, used up, ended) and stay listed until deleted; Files learns what's shared.
func TestLinkStatusAndBadges(t *testing.T) {
	s, h, root := setup(t)
	_ = os.MkdirAll(filepath.Join(root, "Trip"), 0o755)
	_ = os.WriteFile(filepath.Join(root, "Trip/a.jpg"), []byte("12345"), 0o644)
	post(h, "/api/people/add", `{"login":"a@x.com","name":"Asha"}`)
	post(h, "/api/shares/save", `{"name":"Trip","path":"Trip","people":[{"id":"asha"}]}`)
	var made struct{ Token string }
	_ = json.Unmarshal(post(h, "/api/links", `{"path":"Trip/a.jpg","hours":1,"opens":1}`).Body.Bytes(), &made)
	if b := get(h, "/api/shared-paths").Body.String(); !strings.Contains(b, `"people":["Trip"]`) || !strings.Contains(b, `"links":["Trip/a.jpg"]`) {
		t.Errorf("shared paths: %s", b)
	}
	pub := links.Handler(s.cfg.state, root, s.cfg.opens, linkSubtitles)
	w := httptest.NewRecorder()
	pub.ServeHTTP(w, httptest.NewRequest("GET", "/s/"+made.Token, nil))
	if b := get(h, "/api/links").Body.String(); !strings.Contains(b, `"usedUp":true`) || !strings.Contains(b, `"opens":1`) {
		t.Errorf("used up: %s", b)
	}
	list := links.Load(s.cfg.state)
	list[0].Expires = time.Now().Add(-time.Hour).Unix()
	seedLinks(s.cfg.state, list)
	if b := get(h, "/api/links").Body.String(); !strings.Contains(b, `"expired":true`) {
		t.Errorf("an ended link stays listed, marked: %s", b)
	}
	if b := get(h, "/api/shared-paths").Body.String(); strings.Contains(b, "a.jpg") {
		t.Errorf("but isn't badged as live: %s", b)
	}
	post(h, "/api/links/change", `{"token":"`+made.Token+`","hours":24,"opens":0}`)
	if b := get(h, "/api/links").Body.String(); !strings.Contains(b, `"expired":false`) || !strings.Contains(b, `"usedUp":false`) {
		t.Errorf("changing it brings it back: %s", b)
	}
	list = links.Load(s.cfg.state)
	list[0].Expires = time.Now().Add(-31 * 24 * time.Hour).Unix()
	seedLinks(s.cfg.state, list)
	if get(h, "/api/links"); len(links.Load(s.cfg.state)) != 0 {
		t.Error("a month after ending, it's tidied away")
	}
	// The recipient's folder page: its size, and a download on each tile.
	var folder struct{ Token string }
	_ = json.Unmarshal(post(h, "/api/links", `{"path":"Trip","hours":1}`).Body.Bytes(), &folder)
	w = httptest.NewRecorder()
	pub.ServeHTTP(w, httptest.NewRequest("GET", "/s/"+folder.Token, nil))
	if b := w.Body.String(); !strings.Contains(b, "Download all (.zip, 5 B)") || !strings.Contains(b, `class="get" href="/s/`+folder.Token+`/raw/a.jpg?dl=1"`) {
		t.Errorf("folder page: %s", b)
	}
}

// Someone let in can cast from the library: the TV link is kept in their own folder, and the link server, reading
// the owner's, finds it there too; only TV links into the library, nothing else of theirs.
func TestMemberCastLinksReachLinkServer(t *testing.T) {
	state := t.TempDir()
	member := filepath.Join(state, "users", "dad")
	_ = os.MkdirAll(member, 0o700)
	seedLinks(member, []shareLink{
		{Token: "cast-token-0000000000a", Path: ".nas_movies/Film/Film.mp4", Cast: true, Expires: time.Now().Add(time.Hour).Unix()},
		{Token: "share-token-000000000b", Path: "Documents/tax.pdf", Expires: time.Now().Add(time.Hour).Unix()},
	})
	got := links.MembersCast(state)
	if len(got) != 1 || got[0].Token != "cast-token-0000000000a" {
		t.Fatalf("found %+v", got)
	}
}

// seedLinks puts list in state's links file as it is, for a test to start from.
func seedLinks(state string, list []shareLink) {
	_ = links.Doc(state).Update(func(l *[]shareLink) error { *l = list; return nil })
}

// Links made at once are all kept, and what's over is tidied away whenever the links change.
func TestLinkStoreKeepsEveryChange(t *testing.T) {
	state := t.TempDir()
	now := time.Now()
	seedLinks(state, []shareLink{
		{Token: "old", Path: "a", Expires: now.Add(-keepEnded - time.Hour).Unix()},
		{Token: "tv", Path: "b", Cast: true, Expires: now.Add(-time.Minute).Unix()},
		{Token: "ended", Path: "c", Expires: now.Add(-time.Hour).Unix()},
	})
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := makeLink(state, shareLink{Path: fmt.Sprint("f", i), Expires: now.Add(time.Hour).Unix()}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	list := links.Load(state)
	if len(list) != 21 {
		t.Fatalf("kept %d links, want the 20 made and the one only just ended", len(list))
	}
	if slices.ContainsFunc(list, func(l shareLink) bool { return l.Token == "old" || l.Token == "tv" }) {
		t.Error("a link long over, or a TV link that ended, is still kept")
	}
}
