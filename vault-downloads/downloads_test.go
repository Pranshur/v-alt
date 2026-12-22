package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestDownloads(t *testing.T) {
	s, h, _ := setup(t)
	if w := get(h, "/api/torrents"); w.Code != http.StatusServiceUnavailable {
		t.Errorf("without setup: %d", w.Code)
	}
	srv, calls := fakeTransmission(t)
	cfg, _ := json.Marshal(map[string]string{"url": srv.URL, "user": "vault", "pass": "secret"})
	_ = os.WriteFile(filepath.Join(s.cfg.state, "torrents.json"), cfg, 0o600)
	s.torrentClient = nil
	if w := get(h, "/api/torrents"); w.Code != 200 || !strings.Contains(w.Body.String(), `"name":"Film"`) {
		t.Fatalf("list: %d %s", w.Code, w.Body.String())
	}
	for _, bad := range []string{
		`{"magnet":"http://evil.example/x"}`,
		`{"file":"bm90IGEgdG9ycmVudA=="}`,
		`{}`,
	} {
		if w := post(h, "/api/torrents/add", bad); w.Code == 200 {
			t.Errorf("accepted %s", bad)
		}
	}
	if w := post(h, "/api/torrents/add", `{"magnet":"magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567&dn=x","kind":"tv"}`); w.Code != 200 {
		t.Fatalf("add: %d %s", w.Code, w.Body.String())
	}
	set := (*calls)[len(*calls)-1]
	if set["method"] != "torrent-set" || fmt.Sprint(set["arguments"]) != "map[ids:[7] seedRatioLimit:0 seedRatioMode:1]" {
		t.Errorf("a new download should be set to stop seeding when complete: %v", set)
	}
	last := (*calls)[len(*calls)-2]
	args := last["arguments"].(map[string]any)
	if last["method"] != "torrent-add" || !strings.HasSuffix(args["download-dir"].(string), "/.nas_tvshows") {
		t.Errorf("add call: %v", last)
	}
	if w := post(h, "/api/torrents/action", `{"id":1,"action":"rm -rf"}`); w.Code == 200 {
		t.Error("unknown action accepted")
	}
	if w := post(h, "/api/torrents/action", `{"id":1,"action":"pause"}`); w.Code != 200 {
		t.Errorf("pause: %d", w.Code)
	}
	for _, bad := range []string{`{"id":1,"action":"move","folder":"Pictures"}`, `{"id":1,"action":"move","folder":"../.."}`, `{"id":1,"action":"move"}`} {
		if w := post(h, "/api/torrents/action", bad); w.Code == 200 {
			t.Errorf("move accepted %s", bad)
		}
	}
	if w := post(h, "/api/torrents/action", `{"id":1,"action":"move","kind":"tv"}`); w.Code != 200 {
		t.Fatalf("move: %d %s", w.Code, w.Body.String())
	}
	last = (*calls)[len(*calls)-1]
	args = last["arguments"].(map[string]any)
	if last["method"] != "torrent-set-location" || args["move"] != true || !strings.HasSuffix(args["location"].(string), "/.nas_tvshows") {
		t.Errorf("move call: %v", last)
	}
	// The queue: moving one asks the torrent app to move it; a place sets its position; one still downloading is
	// taken off with its part-files; nothing else can be done through it.
	for body, want := range map[string]string{
		`{"id":1,"action":"top"}`:          "queue-move-top map[ids:[1]]",
		`{"id":1,"action":"down"}`:         "queue-move-down map[ids:[1]]",
		`{"id":1,"action":"place","to":2}`: "torrent-set map[ids:[1] queuePosition:2]",
		`{"id":1,"action":"remove"}`:       "torrent-remove map[delete-local-data:true ids:[1]]",
	} {
		if w := post(h, "/api/torrents/queue", body); w.Code != 200 {
			t.Fatalf("queue %s: %d %s", body, w.Code, w.Body.String())
		}
		last := (*calls)[len(*calls)-1]
		if got := fmt.Sprint(last["method"], " ", last["arguments"]); got != want {
			t.Errorf("queue %s: %s, want %s", body, got, want)
		}
	}
	for _, bad := range []string{`{"id":1,"action":"delete"}`, `{"id":1,"action":"move","kind":"tv"}`, `{"id":1,"action":"place","to":-1}`, `{"action":"top"}`} {
		if w := post(h, "/api/torrents/queue", bad); w.Code == 200 {
			t.Errorf("queue accepted %s", bad)
		}
	}
}

// Programs in a film download are skipped before they download; ones already on the drive can be removed alone.
func TestRiskyFiles(t *testing.T) {
	s, h, _ := setup(t)
	var calls []map[string]any
	wanted := map[string]bool{"setup.exe": true}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Transmission-Session-Id") != "sid1" {
			w.Header().Set("X-Transmission-Session-Id", "sid1")
			w.WriteHeader(http.StatusConflict)
			return
		}
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		calls = append(calls, req)
		if req["method"] == "torrent-set" {
			wanted["setup.exe"] = false
		}
		torrents := fmt.Sprintf(`[{"id":1,"hashString":"h1","name":"Film 2024","percentDone":0.5,"status":4,"downloadDir":%q,`+
			`"files":[{"name":"Film 2024/Film.2024.1080p.mkv","length":9},{"name":"Film 2024/setup.exe","length":1}],`+
			`"fileStats":[{"wanted":true},{"wanted":%v}]},`+
			`{"id":2,"hashString":"h2","name":"Some App","percentDone":0.5,"status":4,"downloadDir":%q,`+
			`"files":[{"name":"Some App/install.exe","length":1}],"fileStats":[{"wanted":true}]}]`,
			s.cfg.root+"/.nas_movies", wanted["setup.exe"], s.cfg.root+"/.nas_movies")
		_, _ = w.Write([]byte(`{"result":"success","arguments":{"torrents":` + torrents + `}}`))
	}))
	t.Cleanup(srv.Close)
	cfg, _ := json.Marshal(map[string]string{"url": srv.URL, "user": "vault", "pass": "secret"})
	_ = os.WriteFile(filepath.Join(s.cfg.state, "torrents.json"), cfg, 0o600)
	s.torrentClient = nil

	s.checkDownloads()
	var set map[string]any
	for _, c := range calls {
		if c["method"] == "torrent-set" {
			if set != nil {
				t.Fatal("only the film download should be touched")
			}
			set = c
		}
	}
	if set == nil || fmt.Sprint(set["arguments"]) != "map[files-unwanted:[1] ids:[1]]" {
		t.Fatalf("the program should be skipped: %v", set)
	}
	if b := heard(s); !strings.Contains(b, "Film 2024 came with setup.exe") {
		t.Errorf("notice: %s", b)
	}
	b := get(h, "/api/torrents").Body.String()
	if !strings.Contains(b, `"skipped":["setup.exe"]`) || !strings.Contains(b, `"programs":["install.exe"]`) {
		t.Errorf("list: %s", b)
	}

	_ = os.MkdirAll(filepath.Join(s.cfg.root, ".nas_movies/Film 2024"), 0o755)
	_ = os.WriteFile(filepath.Join(s.cfg.root, ".nas_movies/Film 2024/Film.2024.1080p.mkv"), []byte("x"), 0o644)
	_ = os.WriteFile(filepath.Join(s.cfg.root, ".nas_movies/Film 2024/setup.exe"), []byte("x"), 0o644)
	if w := post(h, "/api/torrents/action", `{"id":1,"action":"remove-programs"}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"removed":1`) {
		t.Fatalf("remove: %d %s", w.Code, w.Body.String())
	}
	if _, err := os.Stat(filepath.Join(s.cfg.root, ".nas_movies/Film 2024/setup.exe")); err == nil {
		t.Error("the program is still there")
	}
	if _, err := os.Stat(filepath.Join(s.cfg.root, ".nas_movies/Film 2024/Film.2024.1080p.mkv")); err != nil {
		t.Error("the film must stay")
	}
}

// A stand-in for the search service: two sites, one of which is down, listing the same torrent.
func TestTorrentSearch(t *testing.T) {
	s, h, _ := setup(t)
	if w := get(h, "/api/sites"); w.Code != http.StatusServiceUnavailable {
		t.Errorf("not set up: %d", w.Code)
	}
	var base string
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/dl/") {
			http.Redirect(w, r, "magnet:?xt=urn:btih:ffff", http.StatusFound)
			return
		}
		if r.URL.Query().Get("apikey") != "k" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		site := ""
		if parts := strings.Split(r.URL.Path, "/"); len(parts) > 4 {
			site = parts[4]
		}
		switch {
		case r.URL.Query().Get("t") == "indexers":
			_, _ = w.Write([]byte(`<indexers><indexer id="beta" configured="true"><title>Beta Site</title></indexer><indexer id="alpha" configured="true"><title>Alpha Site</title></indexer><indexer id="down" configured="true"><title>Down Site</title></indexer></indexers>`))
		case site == "down":
			w.WriteHeader(http.StatusInternalServerError)
		case strings.HasPrefix(r.URL.Path, "/dl/"):
			http.Redirect(w, r, "magnet:?xt=urn:btih:ffff", http.StatusFound)
		default:
			seeders := map[string]string{"alpha": "5", "beta": "50"}[site]
			_, _ = w.Write([]byte(`<rss xmlns:torznab="http://torznab.com/schemas/2015/feed"><channel>
<item><title>Same Film 1080p</title><size>9</size><link>` + base + `/dl/x</link><torznab:attr name="infohash" value="ABC"/><torznab:attr name="seeders" value="` + seeders + `"/></item>
<item><title>Only On ` + site + `</title><size>9</size><torznab:attr name="magneturl" value="magnet:?xt=urn:btih:` + site + `"/><torznab:attr name="seeders" value="1"/></item>
</channel></rss>`))
		}
	}))
	defer fake.Close()
	base = fake.URL
	cfg, _ := json.Marshal(map[string]string{"url": fake.URL, "key": "k"})
	_ = os.WriteFile(filepath.Join(s.cfg.state, "search.json"), cfg, 0o600)
	if b := get(h, "/api/sites").Body.String(); !strings.Contains(b, `"name":"Alpha Site"`) || strings.Index(b, "Alpha") > strings.Index(b, "Beta") {
		t.Errorf("sites: %s", b)
	}
	var res struct {
		Results []searchResult
		Sites   []struct {
			Name  string
			Found int
			Error string
		}
	}
	_ = json.Unmarshal(get(h, "/api/torrent-search?q=film").Body.Bytes(), &res)
	if len(res.Results) != 3 || res.Results[0].Via != "Beta Site" || res.Results[0].Seeders != 50 {
		t.Fatalf("merged: %+v", res.Results)
	}
	down := 0
	for _, st := range res.Sites {
		if st.Error != "" {
			down++
		}
	}
	if len(res.Sites) != 3 || down != 1 {
		t.Errorf("site report: %+v", res.Sites)
	}
	_ = json.Unmarshal(get(h, "/api/torrent-search?q=film&site=alpha").Body.Bytes(), &res)
	if len(res.Sites) != 1 || len(res.Results) != 2 {
		t.Errorf("one site: %+v", res)
	}
	srv, calls := fakeTransmission(t)
	tcfg, _ := json.Marshal(map[string]string{"url": srv.URL, "user": "vault", "pass": "secret"})
	_ = os.WriteFile(filepath.Join(s.cfg.state, "torrents.json"), tcfg, 0o600)
	s.torrentClient = nil
	if w := post(h, "/api/torrent-search/get", `{"link":"http://elsewhere.example/dl/x"}`); w.Code == 200 {
		t.Error("a link from elsewhere was fetched")
	}
	if w := post(h, "/api/torrent-search/get", `{"link":"`+base+`/dl/x"}`); w.Code != 200 {
		t.Fatalf("get: %d %s", w.Code, w.Body.String())
	}
	var last map[string]any
	for _, c := range *calls {
		if c["method"] == "torrent-add" {
			last = c["arguments"].(map[string]any)
		}
	}
	if last["filename"] != "magnet:?xt=urn:btih:ffff" {
		t.Errorf("redirect to magnet not followed: %v", last)
	}
	if b := get(h, "/api/torrent-search?q=film&site=alpha").Body.String(); !strings.Contains(b, `"hash":"alpha"`) {
		t.Errorf("a magnet link's info hash: %s", b)
	}

	// Streamed: a start line naming the sites, a line per finished search, then the final reports.
	lines := strings.Split(strings.TrimSpace(get(h, "/api/torrent-search?q=film&stream=1&also=film%202007").Body.String()), "\n")
	var first, end struct {
		Type  string
		Sites []struct{ Name string }
		Tried []string
	}
	_ = json.Unmarshal([]byte(lines[0]), &first)
	_ = json.Unmarshal([]byte(lines[len(lines)-1]), &end)
	if first.Type != "start" || len(first.Sites) != 3 || end.Type != "done" || len(lines) < 4 {
		t.Fatalf("stream: %d lines, first %+v, end %+v", len(lines), first, end)
	}
	if !strings.Contains(strings.Join(end.Tried, "|"), "film 2007") {
		t.Errorf("the suggested extra search should run: %v", end.Tried)
	}
	if !strings.Contains(strings.Join(lines, ""), `"hash":"abc"`) {
		t.Error("results should carry their info hash, so the phone can merge them as they arrive")
	}
}

// A stand-in for Transmission that checks the session handshake and records what Vault asks.
func fakeTransmission(t *testing.T) (*httptest.Server, *[]map[string]any) {
	var calls []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, ok := r.BasicAuth(); !ok || u != "vault" || p != "secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Header.Get("X-Transmission-Session-Id") != "sid1" {
			w.Header().Set("X-Transmission-Session-Id", "sid1")
			w.WriteHeader(http.StatusConflict)
			return
		}
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		calls = append(calls, req)
		switch req["method"] {
		case "torrent-get":
			_, _ = w.Write([]byte(`{"result":"success","arguments":{"torrents":[{"id":1,"name":"Film","status":4,"percentDone":0.5,"downloadDir":"` + "ROOT" + `/.nas_movies"}]}}`))
		case "torrent-add":
			_, _ = w.Write([]byte(`{"result":"success","arguments":{"torrent-added":{"id":7,"name":"Film"}}}`))
		default:
			_, _ = w.Write([]byte(`{"result":"success","arguments":{}}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

// Deleting a film from the library takes its finished download off the list, keeping the files in the Trash.
func TestTrashForgetsDownload(t *testing.T) {
	s, h, root := setup(t)
	_ = os.MkdirAll(filepath.Join(root, ".nas_movies/Film 2024"), 0o755)
	_ = os.WriteFile(filepath.Join(root, ".nas_movies/Film 2024/Film.2024.mkv"), []byte("x"), 0o644)
	var removed []any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Transmission-Session-Id") != "sid" {
			w.Header().Set("X-Transmission-Session-Id", "sid")
			w.WriteHeader(http.StatusConflict)
			return
		}
		var req struct {
			Method    string
			Arguments map[string]any
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Method == "torrent-remove" {
			removed = append(removed, req.Arguments["ids"], req.Arguments["delete-local-data"])
		}
		_, _ = w.Write([]byte(`{"result":"success","arguments":{"torrents":[{"id":7,"name":"Film 2024","downloadDir":"` + filepath.Join(root, ".nas_movies") + `"},{"id":8,"name":"Other","downloadDir":"` + filepath.Join(root, ".nas_movies") + `"}]}}`))
	}))
	t.Cleanup(srv.Close)
	cfg, _ := json.Marshal(map[string]string{"url": srv.URL})
	_ = os.WriteFile(filepath.Join(s.cfg.state, "torrents.json"), cfg, 0o600)
	s.torrentClient = nil
	// Vault, having moved it to the Trash, says so; only it may.
	_ = os.WriteFile(filepath.Join(s.cfg.state, "addon-token"), []byte("secret"), 0o600)
	if w := post(h, "/internal/forget", `[".nas_movies/Film 2024"]`); w.Code != http.StatusForbidden || len(removed) != 0 {
		t.Fatalf("without the secret: %d %v", w.Code, removed)
	}
	if w := post(h, "/internal/forget", `[".nas_movies/Film 2024"]`, func(r *http.Request) { r.Header.Set("X-Vault-Addon", "secret") }); w.Code != http.StatusNoContent {
		t.Fatalf("forget: %d %s", w.Code, w.Body.String())
	}
	if len(removed) != 2 || fmt.Sprint(removed[0]) != "[7]" || removed[1] != false {
		t.Errorf("only its download comes off the list, files kept: %v", removed)
	}
}

func TestSiteManagement(t *testing.T) {
	s, h, _ := setup(t)
	var saved []map[string]any
	removed := ""
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/UI/Dashboard" {
			http.SetCookie(w, &http.Cookie{Name: "Jackett", Value: "ok", Path: "/"})
			return
		}
		if r.URL.Path == "/UI/Login" {
			w.Header().Set("Content-Type", "text/html")
			return
		}
		if c, err := r.Cookie("Jackett"); err != nil || c.Value != "ok" {
			http.Redirect(w, r, "/UI/Login", http.StatusFound)
			return
		}
		switch {
		case r.URL.Path == "/UI/Login":
			w.Header().Set("Content-Type", "text/html")
		case r.URL.Path == "/api/v2.0/indexers":
			_, _ = w.Write([]byte(`[{"id":"zeta","name":"Zeta","type":"public","configured":false},{"id":"alpha","name":"Alpha","type":"private","configured":true}]`))
		case strings.HasSuffix(r.URL.Path, "/config") && r.Method == "GET":
			_, _ = w.Write([]byte(`[{"id":"username","type":"inputstring","name":"Username","value":"me"},{"id":"password","type":"password","name":"Password","value":"hunter2"}]`))
		case strings.HasSuffix(r.URL.Path, "/config") && r.Method == "POST":
			_ = json.NewDecoder(r.Body).Decode(&saved)
		case r.Method == "DELETE":
			removed = strings.TrimPrefix(r.URL.Path, "/api/v2.0/indexers/")
		}
	}))
	defer fake.Close()
	cfg, _ := json.Marshal(map[string]string{"url": fake.URL, "key": "k"})
	_ = os.WriteFile(filepath.Join(s.cfg.state, "search.json"), cfg, 0o600)
	if b := get(h, "/api/sites/catalog").Body.String(); !strings.Contains(b, `"name":"Alpha"`) || strings.Index(b, "Alpha") > strings.Index(b, "Zeta") {
		t.Fatalf("catalogue: %s", b)
	}
	if b := get(h, "/api/sites/config?id=alpha").Body.String(); strings.Contains(b, "hunter2") {
		t.Fatal("a saved password was sent to the phone")
	}
	if w := get(h, "/api/sites/config?id=../x"); w.Code == 200 {
		t.Error("bad id accepted")
	}
	if w := post(h, "/api/sites/add", `{"id":"alpha","values":{"username":"new","password":""}}`); w.Code != 200 {
		t.Fatalf("add: %d %s", w.Code, w.Body.String())
	}
	if saved[0]["value"] != "new" || saved[1]["value"] != "hunter2" {
		t.Errorf("saved: %v", saved)
	}
	if w := post(h, "/api/sites/remove", `{"id":"zeta"}`); w.Code != 200 || removed != "zeta" {
		t.Errorf("remove: %d %q", w.Code, removed)
	}
}

// setup makes an add-on with an empty drive and settings folder, turned on, Vault not answering.
func setup(t *testing.T) (*server, http.Handler, string) {
	t.Helper()
	base := t.TempDir()
	root, state := filepath.Join(base, "storage"), filepath.Join(base, "state")
	for _, d := range []string{root, state} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(state, "addons.json"), []byte(`{"downloads":true}`), 0o644)
	r, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	// A stand-in for Vault, keeping what it's told.
	var told strings.Builder
	vault := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		told.WriteString(r.URL.Path + " " + string(b) + "\n")
	}))
	t.Cleanup(vault.Close)
	s := &server{cfg: config{root: root, state: state, vault: strings.TrimPrefix(vault.URL, "http://")}, root: r}
	heardBy[s] = &told
	return s, s.routes(), root
}

// heardBy is what each test's add-on told Vault: its notifications, mostly.
var heardBy = map[*server]*strings.Builder{}

func heard(s *server) string { return heardBy[s].String() }

func get(h http.Handler, target string, mutate ...func(*http.Request)) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", target, nil)
	for _, m := range mutate {
		m(r)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func post(h http.Handler, target, body string, mutate ...func(*http.Request)) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", target, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	for _, m := range mutate {
		m(r)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// fakeSearch is a stand-in for the search service: the sites listed (id → description), and each search answered
// by answer(site, query); what was searched is kept.
func fakeSearch(t *testing.T, s *server, sites map[string]string, answer func(site, q string, w http.ResponseWriter)) *[]string {
	var asked []string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("t") == "indexers" {
			var b strings.Builder
			b.WriteString("<indexers>")
			for id, desc := range sites {
				b.WriteString(`<indexer id="` + id + `" configured="true"><title>` + strings.ToUpper(id[:1]) + id[1:] + `</title><description>` + desc + `</description></indexer>`)
			}
			b.WriteString("</indexers>")
			_, _ = w.Write([]byte(b.String()))
			return
		}
		site := strings.Split(r.URL.Path, "/")[4]
		mu.Lock()
		asked = append(asked, site)
		mu.Unlock()
		answer(site, r.URL.Query().Get("q"), w)
	}))
	t.Cleanup(srv.Close)
	cfg, _ := json.Marshal(map[string]string{"url": srv.URL, "key": "k"})
	_ = os.WriteFile(filepath.Join(s.cfg.state, "search.json"), cfg, 0o600)
	return &asked
}

// A site behind Cloudflare is named as such, even though the search service answers with an error status.
func TestSiteBehindBotCheck(t *testing.T) {
	s, h, _ := setup(t)
	fakeSearch(t, s, map[string]string{"kat": "a site"}, func(_, _ string, w http.ResponseWriter) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`<?xml version="1.0"?><error code="900" description="Jackett.Common.IndexerException: Exception (kat): Challenge detected but FlareSolverr is not configured"/>`))
	})
	if b := get(h, "/api/torrent-search?q=orbit").Body.String(); !strings.Contains(b, "Cloudflare") {
		t.Errorf("got %s", b)
	}
}

// Films (2000s) or series (5000s) are kept by the standard categories; a result with only a site's own numbers is
// kept rather than lost.
func TestWantedKind(t *testing.T) {
	s, h, _ := setup(t)
	fakeSearch(t, s, map[string]string{"alpha": "a site"}, func(_, _ string, w http.ResponseWriter) {
		item := func(title, cats string) string {
			out := `<item><title>` + title + `</title><size>9</size><torznab:attr name="magneturl" value="magnet:?xt=urn:btih:` + strings.ReplaceAll(title, " ", "") + `"/>`
			for _, c := range strings.Fields(cats) {
				out += `<torznab:attr name="category" value="` + c + `"/>`
			}
			return out + `</item>`
		}
		_, _ = w.Write([]byte(`<rss xmlns:torznab="http://torznab.com/schemas/2015/feed"><channel>` +
			item("Film HD", "2040 100207") + item("A Series", "5040") + item("Own Number", "100207") + item("No Category", "") + `</channel></rss>`))
	})
	for kind, want := range map[string]string{"movie": "Film HD,Own Number,No Category", "tv": "A Series,Own Number,No Category", "": "Film HD,A Series,Own Number,No Category"} {
		var res struct{ Results []searchResult }
		_ = json.Unmarshal(get(h, "/api/torrent-search?q=thing&kind="+kind).Body.Bytes(), &res)
		var got []string
		for _, r := range res.Results {
			got = append(got, r.Title)
		}
		slices.Sort(got)
		w := strings.Split(want, ",")
		slices.Sort(w)
		if !slices.Equal(got, w) {
			t.Errorf("kind %q: %v, want %v", kind, got, w)
		}
	}
}

// Anime is searched on the anime sites, films and series on the others; with none of a kind, on all of them.
func TestSearchScope(t *testing.T) {
	s, h, _ := setup(t)
	asked := fakeSearch(t, s, map[string]string{
		"alpha": "a general public site",
		"beta":  "a public site focused on East Asian media including anime and manga",
		"gamma": "a general public site",
	}, func(_, _ string, w http.ResponseWriter) { _, _ = w.Write([]byte(`<rss><channel></channel></rss>`)) })
	if w := post(h, "/api/sites/use", `{"id":"gamma","use":"both"}`); w.Code != 200 {
		t.Fatalf("use: %d %s", w.Code, w.Body.String())
	}
	if w := post(h, "/api/sites/use", `{"id":"gamma","use":"everything"}`); w.Code == 200 {
		t.Error("an unknown use was accepted")
	}
	for scope, want := range map[string]string{"anime": "beta,gamma", "general": "alpha,gamma", "": "alpha,beta,gamma"} {
		*asked = nil
		get(h, "/api/torrent-search?q=thing&scope="+scope)
		got := slices.Clone(*asked)
		slices.Sort(got)
		if strings.Join(slices.Compact(got), ",") != want {
			t.Errorf("scope %q: %v, want %s", scope, got, want)
		}
	}
	// With no anime site at all, anime is searched on every site rather than none.
	_ = os.WriteFile(filepath.Join(s.cfg.state, "site-uses.json"), []byte(`{"beta":"general"}`), 0o644)
	*asked = nil
	get(h, "/api/torrent-search?q=thing&scope=anime")
	if got := slices.Compact(slices.Sorted(slices.Values(*asked))); strings.Join(got, ",") != "alpha,beta,gamma" {
		t.Errorf("no anime sites: %v, want all", got)
	}
	var sites struct{ Sites []site }
	_ = json.Unmarshal(get(h, "/api/sites").Body.Bytes(), &sites)
	if len(sites.Sites) != 3 || !sites.Sites[1].Anime || sites.Sites[0].Use != "general" {
		t.Errorf("sites: %+v", sites.Sites)
	}
}

// One episode out of a pack: every other file is skipped, and a pack without it is taken away again.
func TestPickEpisodeFromPack(t *testing.T) {
	s, h, _ := setup(t)
	episodeWait = time.Second
	var calls []map[string]any
	files := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		calls = append(calls, req)
		switch req["method"] {
		case "torrent-get":
			_, _ = w.Write([]byte(`{"result":"success","arguments":{"torrents":[{"files":` + files + `}]}}`))
		case "torrent-add":
			_, _ = w.Write([]byte(`{"result":"success","arguments":{"torrent-added":{"id":7,"name":"Pack"}}}`))
		default:
			_, _ = w.Write([]byte(`{"result":"success","arguments":{}}`))
		}
	}))
	t.Cleanup(srv.Close)
	cfg, _ := json.Marshal(map[string]string{"url": srv.URL})
	_ = os.WriteFile(filepath.Join(s.cfg.state, "torrents.json"), cfg, 0o600)
	pick := func(episode string, check bool) *httptest.ResponseRecorder {
		calls = nil
		return post(h, "/api/torrent-search/get", `{"link":"magnet:?xt=urn:btih:abc&dn=Pack","kind":"tv","check":`+fmt.Sprint(check)+`,"episode":`+episode+`}`)
	}
	last := func() any { return calls[len(calls)-1]["method"] }
	var got struct {
		File string
		Size int64
	}
	files = `[{"name":"Pack/[RawCrew] Tide Seekers - 0904 [1080p].mkv","length":900},{"name":"Pack/[RawCrew] Tide Seekers - 0905 [1080p].mkv","length":800},{"name":"Pack/readme.txt","length":1}]`
	w := pick(`{"absolute":905}`, false)
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if w.Code != 200 || got.File != "[RawCrew] Tide Seekers - 0905 [1080p].mkv" || got.Size != 800 {
		t.Fatalf("picked %d %s", w.Code, w.Body.String())
	}
	var set map[string]any
	for _, c := range calls {
		if c["method"] == "torrent-set" && c["arguments"].(map[string]any)["files-wanted"] != nil {
			set = c["arguments"].(map[string]any)
		}
	}
	if fmt.Sprint(set["files-wanted"]) != "[1]" || fmt.Sprint(set["files-unwanted"]) != "[0 2]" {
		t.Errorf("set %v", set)
	}
	// By season and number, as a pack of a season names them.
	files = `[{"name":"Pokemon S25E27.mkv","length":5},{"name":"Pokemon S25E28.mkv","length":6}]`
	if w := pick(`{"absolute":1206,"pairs":[{"season":25,"episode":28}]}`, false); !strings.Contains(w.Body.String(), "Pokemon S25E28.mkv") {
		t.Errorf("by season: %d %s", w.Code, w.Body.String())
	}
	// Not in it: the pack is removed again.
	if w := pick(`{"absolute":1300}`, false); w.Code != http.StatusNotFound || last() != "torrent-remove" {
		t.Errorf("numbered pack without it: %d, last %v", w.Code, last())
	}
	// Zipped: it may be in there, but only comes whole.
	files = `[{"name":"Pack/pack.part1.rar","length":5},{"name":"Pack/pack.r00","length":5}]`
	if w := pick(`{"absolute":5}`, false); w.Code != http.StatusUnprocessableEntity {
		t.Errorf("zipped pack: %d", w.Code)
	}
	// A check only says which file, and the pack goes again.
	files = `[{"name":"Pokemon S25E28.mkv","length":6}]`
	if w := pick(`{"pairs":[{"season":25,"episode":28}]}`, true); !strings.Contains(w.Body.String(), "Pokemon S25E28.mkv") || last() != "torrent-remove" {
		t.Errorf("check: %s, last %v", w.Body.String(), last())
	}
	// The list of files never comes: the pack goes again and the phone is told.
	files = `[]`
	if w := pick(`{"absolute":5}`, false); w.Code != http.StatusGatewayTimeout || last() != "torrent-remove" {
		t.Errorf("no file list: %d, last %v", w.Code, last())
	}
}

// Release names are read the same way V-alt reads them, so finished downloads are announced by their title.
func TestReleaseNames(t *testing.T) {
	for name, want := range map[string]string{
		"Lanternfall.2010.1080p.BluRay.x264.mkv":        "Lanternfall|2010|0|0",
		"Show.S01E02.720p.mkv":                          "Show||1|2",
		"[RawCrew] Tide Seekers - 1158 (1080p).mkv":     "Tide Seekers||1|1158",
		"www.site.org - Glass Harbour (2026) 1080p.mkv": "Glass Harbour|2026|0|0",
	} {
		title, year, season, episode := parseTitle(name)
		if got := fmt.Sprintf("%s|%s|%d|%d", title, year, season, episode); got != want {
			t.Errorf("%s: %s, want %s", name, got, want)
		}
	}
	if guessKind("Show S01 Complete") != "tv" || guessKind("Film 2020 1080p") != "movie" {
		t.Error("kinds")
	}
	if v := queryVariants("sunfox"); !slices.Contains(v, "sun fox") || !slices.Contains(v, "sun-fox") {
		t.Errorf("spellings: %v", v)
	}
	if v := queryVariants("Pokémon"); !slices.Contains(v, "pokemon") {
		t.Errorf("accents: %v", v)
	}
}

// The notification's summary: only what's on its way, weighted by size, the longest time left, paused only when all are.
func TestSummary(t *testing.T) {
	list := []map[string]any{
		{"name": "A", "progress": 0.5, "size": int64(300), "eta": int64(600), "status": 4, "error": ""},
		{"name": "B", "progress": 0.0, "size": int64(100), "eta": int64(-1), "status": 0, "error": ""},
		{"name": "Done", "progress": 1.0, "size": int64(900), "eta": int64(0), "status": 6, "error": ""},
		{"name": "Stuck", "progress": 0.2, "size": int64(900), "eta": int64(-1), "status": 0, "error": "No space"},
	}
	s := summarize(list)
	if s.Count != 2 || s.Progress != 150.0/400 || s.ETA != 600 || s.Paused || len(s.Names) != 2 {
		t.Errorf("summary: %+v", s)
	}
	if s := summarize(list[1:2]); !s.Paused || s.ETA != -1 {
		t.Errorf("all paused: %+v", s)
	}
	if s := summarize(nil); s.Count != 0 || s.Paused {
		t.Errorf("nothing: %+v", s)
	}
}
