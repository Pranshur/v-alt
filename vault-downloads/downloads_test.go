package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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

// A site behind Cloudflare is named as such, even though the search service answers with an error status.
func TestSiteBehindBotCheck(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`<?xml version="1.0"?><error code="900" description="Jackett.Common.IndexerException: Exception (kat): Challenge detected but FlareSolverr is not configured"/>`))
	}))
	t.Cleanup(srv.Close)
	_, err := searchBackend{URL: srv.URL, Key: "k"}.searchSite(site{ID: "kat", Name: "Kat"}, "orbit", "movie")
	if err == nil || !strings.Contains(err.Error(), "Cloudflare") {
		t.Errorf("got %v", err)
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
	if infoHash("magnet:?xt=urn:btih:ABCDEF&dn=x") != "abcdef" {
		t.Error("info hash")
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

// One episode out of a pack: every other file is skipped, and a pack without it is taken away again.
func TestPickEpisodeFromPack(t *testing.T) {
	var calls []map[string]any
	files := `[{"name":"Pack/[RawCrew] Tide Seekers - 0904 [1080p].mkv","length":900},{"name":"Pack/[RawCrew] Tide Seekers - 0905 [1080p].mkv","length":800},{"name":"Pack/readme.txt","length":1}]`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		calls = append(calls, req)
		if req["method"] == "torrent-get" {
			_, _ = w.Write([]byte(`{"result":"success","arguments":{"torrents":[{"files":` + files + `}]}}`))
			return
		}
		_, _ = w.Write([]byte(`{"result":"success","arguments":{}}`))
	}))
	defer srv.Close()
	c := &torrentClient{url: srv.URL, http: srv.Client()}
	name, size, err := pickEpisode(c, 7, wantEpisode{Absolute: 905}, false, false, time.Second)
	if err != nil || name != "[RawCrew] Tide Seekers - 0905 [1080p].mkv" || size != 800 {
		t.Fatalf("picked %q %d %v", name, size, err)
	}
	var set map[string]any
	for _, c := range calls {
		if c["method"] == "torrent-set" {
			set = c["arguments"].(map[string]any)
		}
	}
	if fmt.Sprint(set["files-wanted"]) != "[1]" || fmt.Sprint(set["files-unwanted"]) != "[0 2]" || calls[len(calls)-1]["method"] != "torrent-start" {
		t.Errorf("set %v, last %v", set, calls[len(calls)-1]["method"])
	}
	// By season and number, as a pack of a season names them.
	files = `[{"name":"Pokemon S25E27.mkv","length":5},{"name":"Pokemon S25E28.mkv","length":6}]`
	if name, _, err := pickEpisode(c, 7, wantEpisode{Absolute: 1206, Pairs: []struct{ Season, Episode int }{{25, 28}}}, false, false, time.Second); err != nil || name != "Pokemon S25E28.mkv" {
		t.Errorf("by season: %q %v", name, err)
	}
	// Not in it: the pack is removed again.
	calls = nil
	_, _, err = pickEpisode(c, 7, wantEpisode{Absolute: 1300}, false, false, time.Second)
	if err == nil || calls[len(calls)-1]["method"] != "torrent-remove" {
		t.Errorf("missing episode: %v, last %v", err, calls[len(calls)-1]["method"])
	}
	if he, ok := err.(httpError); !ok || he.Code != http.StatusNotFound {
		t.Errorf("numbered pack without it: %v", err)
	}
	// Zipped: it may be in there, but only comes whole.
	files = `[{"name":"Pack/pack.part1.rar","length":5},{"name":"Pack/pack.r00","length":5}]`
	if _, _, err := pickEpisode(c, 7, wantEpisode{Absolute: 5}, false, false, time.Second); err == nil {
		t.Error("zipped pack")
	} else if he, ok := err.(httpError); !ok || he.Code != http.StatusUnprocessableEntity {
		t.Errorf("zipped pack: %v", err)
	}
	// A check only says which file: nothing is set or started.
	calls = nil
	files = `[{"name":"Pokemon S25E28.mkv","length":6}]`
	if name, _, err := pickEpisode(c, 7, wantEpisode{Pairs: []struct{ Season, Episode int }{{25, 28}}}, false, true, time.Second); err != nil || name != "Pokemon S25E28.mkv" || calls[len(calls)-1]["method"] != "torrent-get" {
		t.Errorf("check: %q %v, last %v", name, err, calls[len(calls)-1]["method"])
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

func TestWantedKind(t *testing.T) {
	for _, c := range []struct {
		cats []int
		kind string
		want bool
	}{
		{[]int{2040, 100207}, "movie", true}, // Movies/HD, as some sites file them
		{[]int{5040}, "movie", false},
		{[]int{5040}, "tv", true},
		{[]int{100207}, "movie", true}, // only a site's own number: kept
		{nil, "tv", true},
		{[]int{3000}, "", true},
	} {
		if got := wantedKind(c.cats, c.kind); got != c.want {
			t.Errorf("%v %s: %v", c.cats, c.kind, got)
		}
	}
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

// Anime is searched on the anime sites, films and series on the others; with none of a kind, on all of them.
func TestSearchScope(t *testing.T) {
	all := []site{{ID: "alpha", Name: "Alpha"}, {ID: "beta", Name: "Beta", Anime: true}, {ID: "gamma", Name: "Gamma", Use: "both"}}
	names := func(l []site) string {
		var out []string
		for _, s := range l {
			out = append(out, s.ID)
		}
		return strings.Join(out, ",")
	}
	for scope, want := range map[string]string{"anime": "beta,gamma", "general": "alpha,gamma", "": "alpha,beta,gamma"} {
		if got := names(inScope(all, scope)); got != want {
			t.Errorf("scope %q: %s, want %s", scope, got, want)
		}
	}
	if got := names(inScope(all[:1], "anime")); got != "alpha" {
		t.Errorf("no anime sites: %s, want all", got)
	}
	if !reAnimeSite.MatchString("Beta is a public site focused on East Asian media including anime and manga") || reAnimeSite.MatchString("Gamma is a general public site") {
		t.Error("anime sites aren't told apart by their description")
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
