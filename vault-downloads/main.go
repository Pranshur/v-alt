// vault-downloads is the Downloads add-on for V-alt: finding films and series through a search service, and
// downloading them with a download client, both of which the owner installs, runs and sets up themselves. It ships
// no content and no sources. It runs beside V-alt on the same machine, answering only there; V-alt passes the
// add-on's requests through to it while the owner has it turned on, and is told here when the library changed.
//
// Two files: this one (starting up, the routes, the sites the owner chose and searching them) and torrents.go
// (the download client, finished downloads, and reading release names).
package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"encoding/xml"
	"errors"
	"flag"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
)

// Where things are on the Pi, as V-alt's install profile (backend/profile.env) has them.
const (
	defaultRoot  = "/mnt/nas"
	defaultState = "/var/lib/vault"
	defaultAddr  = "127.0.0.1:8097"
	defaultVault = "127.0.0.1:8081"
)

type config struct {
	root  string // the drive, where downloads land
	state string // V-alt's settings folder, shared with it
	addr  string // where this listens, on this machine only
	vault string // where V-alt listens, to tell it the library changed
}

type server struct {
	cfg           config
	root          *os.Root
	torrentClient *torrentClient
	torrentsDone  int
}

func main() {
	var cfg config
	flag.StringVar(&cfg.root, "root", defaultRoot, "the drive")
	flag.StringVar(&cfg.state, "state", defaultState, "V-alt's settings folder")
	flag.StringVar(&cfg.addr, "addr", defaultAddr, "where to listen, on this machine")
	flag.StringVar(&cfg.vault, "vault", defaultVault, "where V-alt listens")
	every := flag.Duration("every", 15*time.Second, "how often finished downloads are looked for")
	flag.Parse()
	log.SetFlags(0) // journald stamps each line with the time already
	root, err := os.OpenRoot(cfg.root)
	if err != nil {
		log.Fatalf("[main] error: can't open the drive at %s: %v", cfg.root, err)
	}
	s := &server{cfg: cfg, root: root}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Peers: past a few dozen, the Pi's one slow core spends more on bookkeeping than it gains in speed. One download
	// at a time, in the queue's order, so one finishes soon rather than all crawling; one nobody has shared for half
	// an hour stops holding up the rest (it's tried again). The torrent app keeps the settings, so they only need to
	// land once per start; the app may still be starting, so it's tried for ten minutes.
	go func() {
		for try := 1; try <= 20 && ctx.Err() == nil; try++ {
			c, err := s.client()
			if err == nil {
				err = c.call("session-set", map[string]any{"peer-limit-global": 60, "peer-limit-per-torrent": 30,
					"download-queue-enabled": true, "download-queue-size": 1, "queue-stalled-enabled": true, "queue-stalled-minutes": 30}, nil)
			}
			if err == nil {
				log.Printf("[main] torrent app's peer limits set (try %d)", try)
				return
			}
			select {
			case <-ctx.Done():
			case <-time.After(30 * time.Second):
			}
		}
	}()

	// Finished downloads are looked for every 15 seconds while the add-on is on (sooner in the browser tests).
	go func() {
		for {
			var a struct{ Downloads bool }
			if s.readState("addons.json", &a) && a.Downloads {
				s.checkDownloads()
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(*every):
			}
		}
	}()

	srv := &http.Server{Addr: cfg.addr, Handler: s.routes(), ReadHeaderTimeout: 10 * time.Second}
	go func() { <-ctx.Done(); _ = srv.Shutdown(context.Background()) }()
	log.Printf("[main] Downloads add-on on %s (drive %s, V-alt at %s)", cfg.addr, cfg.root, cfg.vault)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("[main] error: %v", err)
	}
	log.Printf("[main] stopped")
}

// routes is every request the add-on answers. Each is logged when it changes something, fails, or takes over a
// second; routine reads (the download list, polled every few seconds) only then.
func (s *server) routes() http.Handler {
	mux := http.NewServeMux()
	route := func(pattern, tag string, fn func(http.ResponseWriter, *http.Request) error) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			rec := &statusWriter{ResponseWriter: w, code: http.StatusOK}
			err := fn(rec, r)
			if err != nil {
				var he httpError
				switch {
				case errors.As(err, &he):
					rec.code = he.Code
					writeJSON(rec, he.Code, map[string]string{"error": he.Msg})
				case errors.Is(err, fs.ErrNotExist):
					rec.code = http.StatusNotFound
					writeJSON(rec, http.StatusNotFound, map[string]string{"error": "That item no longer exists."})
				default:
					rec.code = http.StatusInternalServerError
					writeJSON(rec, http.StatusInternalServerError, map[string]string{"error": "Something went wrong on the NAS."})
				}
			}
			took := time.Since(start)
			switch {
			case err != nil && rec.code >= 500:
				log.Printf("[%s] error: %s %s → %d in %s: %v", tag, r.Method, r.URL.Path, rec.code, took.Round(time.Millisecond), err)
			case err != nil:
				log.Printf("[%s] %s %s refused (%d): %v", tag, r.Method, r.URL.Path, rec.code, err)
			case r.Method != "GET" || took > time.Second:
				log.Printf("[%s] %s %s → %d in %s", tag, r.Method, r.URL.Path, rec.code, took.Round(time.Millisecond))
			}
		})
	}
	route("GET /api/torrents", "torrents", s.torrents)
	route("POST /api/torrents/add", "torrents", s.torrents)
	route("POST /api/torrents/action", "torrents", s.torrents)
	route("POST /api/torrents/queue", "torrents", s.torrents)
	route("POST /api/torrent-search/get", "torrents", s.torrents)
	route("POST /internal/forget", "torrents", s.torrents) // V-alt, saying what went to the Trash
	route("GET /api/sites", "search", s.search)
	route("GET /api/torrent-search", "search", s.search)
	route("GET /api/sites/catalog", "sites", s.sites)
	route("GET /api/sites/config", "sites", s.sites)
	route("POST /api/sites/add", "sites", s.sites)
	route("POST /api/sites/remove", "sites", s.sites)
	route("POST /api/sites/use", "sites", s.sites)
	return mux
}

// statusWriter remembers the status a handler answered with, for the log. Unwrap lets a streamed search flush.
type statusWriter struct {
	http.ResponseWriter
	code int
}

func (w *statusWriter) WriteHeader(code int)        { w.code = code; w.ResponseWriter.WriteHeader(code) }
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// ---- The basics every part uses ----

// httpError is a failure the asker is told about in words; anything else is a fault on the NAS, kept in the log.
type httpError struct {
	Code int
	Msg  string
}

func (e httpError) Error() string { return e.Msg }

var errBadRequest = httpError{Code: http.StatusBadRequest, Msg: "That request wasn't understood."}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// readJSON reads a request's JSON body, at most limit bytes of it.
func readJSON(r *http.Request, v any, limit int64) error {
	if json.NewDecoder(io.LimitReader(r.Body, limit)).Decode(v) != nil {
		return errBadRequest
	}
	return nil
}

// readState reads one of V-alt's settings files; false when it isn't there or can't be read.
func (s *server) readState(name string, v any) bool {
	b, err := os.ReadFile(filepath.Join(s.cfg.state, name))
	return err == nil && json.Unmarshal(b, v) == nil
}

// writeState writes one of the add-on's settings files all at once, so a crash never leaves half of one.
func (s *server) writeState(name string, v any, perm os.FileMode) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.cfg.state, ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(data); err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp.Name(), perm)
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(s.cfg.state, name))
}

// tell sends V-alt something on this machine, with the secret they share (the addon-token file). V-alt is told
// when the library changed, about notifications, and which new films want subtitles.
func (s *server) tell(path string, body any) {
	data, _ := json.Marshal(body)
	token, _ := os.ReadFile(filepath.Join(s.cfg.state, "addon-token"))
	req, err := http.NewRequest("POST", "http://"+s.cfg.vault+path, bytes.NewReader(data))
	if err == nil {
		req.Header.Set("X-Vault-Addon", strings.TrimSpace(string(token)))
		req.Header.Set("Content-Type", "application/json")
		var res *http.Response
		if res, err = (&http.Client{Timeout: 5 * time.Second}).Do(req); err == nil {
			res.Body.Close()
			if res.StatusCode >= 300 {
				err = errors.New(res.Status)
			}
		}
	}
	if err != nil {
		log.Printf("[tell] error: telling V-alt %s: %v", path, err)
	}
}

// fromVault says whether a request carries the secret V-alt and its add-ons share. With no secret yet, none does.
func (s *server) fromVault(r *http.Request) bool {
	token, _ := os.ReadFile(filepath.Join(s.cfg.state, "addon-token"))
	t := strings.TrimSpace(string(token))
	return t != "" && subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Vault-Addon")), []byte(t)) == 1
}

// safePath checks a path on the drive as V-alt does: below the top, no hidden names except the library folders.
func safePath(p string) (string, error) {
	p = strings.Trim(p, "/")
	if p == "" || !utf8.ValidString(p) || !fs.ValidPath(p) {
		return "", httpError{Code: http.StatusBadRequest, Msg: "That path isn't allowed."}
	}
	for i, part := range strings.Split(p, "/") {
		visible := part != "" && !strings.HasPrefix(part, ".") && part != "lost+found"
		if !visible && !(i == 0 && libraryKind[part] != "") {
			return "", httpError{Code: http.StatusBadRequest, Msg: "That path isn't allowed."}
		}
	}
	return p, nil
}

// ---- The search service and the sites the owner chose ----

// searchBackend is search.json: where the Torznab search service (Jackett or Prowlarr) listens on the Pi, e.g.
// http://127.0.0.1:9117, and its key. Written by hand when it's installed (README.md). The app never names the
// service; it shows the sites themselves.
type searchBackend struct {
	URL string `json:"url"`
	Key string `json:"key"`
}

func (s *server) backend() (searchBackend, error) {
	var b searchBackend
	s.readState("search.json", &b)
	if b.URL == "" || b.Key == "" {
		return b, httpError{Code: http.StatusServiceUnavailable, Msg: "Torrent search isn't set up on this NAS."}
	}
	return b, nil
}

type site struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Anime: a site for anime, by its own description ("a Public torrent site for ANIME").
	Anime bool `json:"anime,omitempty"`
	// Use: what it's searched for, as the owner chose on the Sites page: "general" (films and series), "anime" or
	// "both". Until chosen, anime sites are for anime and the rest for films and series.
	Use string `json:"use"`
}

const siteUsesFile = "site-uses.json"

var reAnimeSite = regexp.MustCompile(`(?i)\banime\b`)

// Some sites take over half a minute to answer through the Pi; the others' results wait for them.
var searchHTTP = &http.Client{Timeout: 45 * time.Second}

// A site's id, as the search service names it: letters, digits, - _ and . only, so it can go in a path.
var reSiteID = regexp.MustCompile(`^[A-Za-z0-9._-]{1,80}$`)

var (
	adminMu     sync.Mutex
	adminClient *http.Client
)

// admin asks the search service's own admin interface (on the Pi, no password) to list, set up or remove a site.
// The first call signs in by opening its dashboard once.
func (b searchBackend) admin(method, path string, body any, out any) error {
	adminMu.Lock()
	if adminClient == nil {
		jar, _ := cookiejar.New(nil)
		adminClient = &http.Client{Timeout: 60 * time.Second, Jar: jar}
	}
	c := adminClient
	adminMu.Unlock()
	base := strings.TrimRight(b.URL, "/")
	for try := 0; try < 2; try++ {
		var rd io.Reader
		if body != nil {
			data, _ := json.Marshal(body)
			rd = bytes.NewReader(data)
		}
		req, err := http.NewRequest(method, base+path, rd)
		if err != nil {
			return err
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		res, err := c.Do(req)
		if err != nil {
			log.Printf("[sites] error: search service unreachable for %s %s: %v", method, path, err)
			return httpError{Code: http.StatusServiceUnavailable, Msg: "The search service on the NAS isn't running."}
		}
		data, _ := io.ReadAll(io.LimitReader(res.Body, 16<<20))
		res.Body.Close()
		if res.Request.URL.Path == "/UI/Login" || strings.Contains(res.Header.Get("Content-Type"), "text/html") {
			if try == 0 {
				log.Printf("[sites] signing in to the search service")
				if r, err := c.Get(base + "/UI/Dashboard"); err == nil {
					_, _ = io.Copy(io.Discard, r.Body)
					r.Body.Close()
				}
				continue
			}
			return httpError{Code: http.StatusServiceUnavailable, Msg: "The search service on the NAS refused the change."}
		}
		if res.StatusCode >= 400 {
			var e struct {
				Error string `json:"error"`
			}
			_ = json.Unmarshal(data, &e)
			msg := strings.TrimSpace(e.Error)
			log.Printf("[sites] search service said %d for %s %s: %s", res.StatusCode, method, path, msg)
			if msg == "" {
				msg = "That site couldn't be added. It may be down, or blocked from the NAS."
			} else if len(msg) > 220 {
				msg = msg[:220] + "…"
			}
			return httpError{Code: http.StatusBadGateway, Msg: msg}
		}
		if out != nil && len(data) > 0 {
			return json.Unmarshal(data, out)
		}
		return nil
	}
	return httpError{Code: http.StatusServiceUnavailable, Msg: "The search service on the NAS didn't answer."}
}

// sites is the Sites page: the catalogue of sites the search service knows, one site's settings, adding or
// changing one, removing one, and what each is searched for. The owner picks every site; V-alt adds none.
func (s *server) sites(w http.ResponseWriter, r *http.Request) error {
	if r.URL.Path == "/api/sites/use" {
		var req struct{ ID, Use string }
		if err := readJSON(r, &req, 64<<10); err != nil {
			return err
		}
		if !reSiteID.MatchString(req.ID) || (req.Use != "general" && req.Use != "anime" && req.Use != "both") {
			return errBadRequest
		}
		uses := map[string]string{}
		s.readState(siteUsesFile, &uses)
		uses[req.ID] = req.Use
		if err := s.writeState(siteUsesFile, uses, 0o644); err != nil {
			return err
		}
		log.Printf("[sites] %s is now searched for %s", req.ID, req.Use)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return nil
	}
	b, err := s.backend()
	if err != nil {
		return err
	}
	switch r.URL.Path {
	case "/api/sites/catalog":
		var list []struct {
			ID          string `json:"id"`
			Name        string `json:"name"`
			Description string `json:"description"`
			Type        string `json:"type"`
			Configured  bool   `json:"configured"`
			Language    string `json:"language"`
		}
		if err := b.admin("GET", "/api/v2.0/indexers?configured=false", nil, &list); err != nil {
			return err
		}
		sort.Slice(list, func(i, j int) bool { return strings.ToLower(list[i].Name) < strings.ToLower(list[j].Name) })
		writeJSON(w, http.StatusOK, map[string]any{"sites": list})

	case "/api/sites/config":
		id := r.URL.Query().Get("id")
		if !reSiteID.MatchString(id) {
			return errBadRequest
		}
		var fields []map[string]any
		if err := b.admin("GET", "/api/v2.0/indexers/"+id+"/config", nil, &fields); err != nil {
			return err
		}
		for _, f := range fields {
			if f["type"] == "password" {
				f["value"] = "" // a saved password is never sent back to the phone
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"fields": fields})

	case "/api/sites/add":
		var req struct {
			ID     string
			Values map[string]any
		}
		if err := readJSON(r, &req, 64<<10); err != nil {
			return err
		}
		if !reSiteID.MatchString(req.ID) {
			return errBadRequest
		}
		var fields []map[string]any
		if err := b.admin("GET", "/api/v2.0/indexers/"+req.ID+"/config", nil, &fields); err != nil {
			return err
		}
		for _, f := range fields {
			id, _ := f["id"].(string)
			if v, ok := req.Values[id]; ok && !(f["type"] == "password" && v == "") { // a blank password keeps the saved one
				f["value"] = v
			}
		}
		if err := b.admin("POST", "/api/v2.0/indexers/"+req.ID+"/config", fields, nil); err != nil {
			return err
		}
		log.Printf("[sites] added or changed %s", req.ID)
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})

	case "/api/sites/remove":
		var req struct{ ID string }
		if err := readJSON(r, &req, 64<<10); err != nil {
			return err
		}
		if !reSiteID.MatchString(req.ID) {
			return errBadRequest
		}
		if err := b.admin("DELETE", "/api/v2.0/indexers/"+req.ID, nil, nil); err != nil {
			return err
		}
		log.Printf("[sites] removed %s", req.ID)
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}
	return nil
}

type searchResult struct {
	Site    string `json:"site"`
	Via     string `json:"via"`
	Hash    string `json:"hash,omitempty"`
	Title   string `json:"title"`
	Size    int64  `json:"size"`
	Seeders int    `json:"seeders"`
	Peers   int    `json:"peers"`
	Date    int64  `json:"date"`
	Link    string `json:"link"`
}

type siteReport struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Found int    `json:"found"`
	Error string `json:"error,omitempty"`
	Ms    int64  `json:"ms"`
}

// merge keeps one entry per torrent (its info hash, the same whichever site lists it), the listing with the most
// people sharing it, sorted by that.
func merge(lists ...[]searchResult) []searchResult {
	best := map[string]int{}
	out := []searchResult{}
	for _, list := range lists {
		for _, r := range list {
			key := r.Hash
			if key == "" {
				key = strings.ToLower(r.Title) + "|" + strconv.FormatInt(r.Size, 10)
			}
			if at, ok := best[key]; ok {
				if r.Seeders > out[at].Seeders {
					out[at] = r
				}
				continue
			}
			best[key] = len(out)
			out = append(out, r)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Seeders > out[j].Seeders })
	if len(out) > 150 {
		out = out[:150]
	}
	return out
}

// search lists the sites the owner chose (GET /api/sites), or searches them (GET /api/torrent-search): every chosen
// site at once with every spelling of the query, or just one site, merging the answers one per torrent. A slow or
// broken site doesn't hold up the rest. With stream=1 a line goes out as each site answers.
func (s *server) search(w http.ResponseWriter, r *http.Request) error {
	start := time.Now()
	b, err := s.backend()
	if err != nil {
		return err
	}
	res, err := searchHTTP.Get(strings.TrimRight(b.URL, "/") + "/api/v2.0/indexers/all/results/torznab/api?" +
		url.Values{"t": {"indexers"}, "configured": {"true"}, "apikey": {b.Key}}.Encode())
	if err != nil {
		log.Printf("[search] error: search service unreachable: %v", err)
		return httpError{Code: http.StatusServiceUnavailable, Msg: "The search service on the NAS isn't running."}
	}
	var listed struct {
		Items []struct {
			ID          string `xml:"id,attr"`
			Title       string `xml:"title"`
			Description string `xml:"description"`
		} `xml:"indexer"`
	}
	bad := res.StatusCode != http.StatusOK || xml.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(&listed) != nil
	res.Body.Close()
	if bad {
		log.Printf("[search] error: the search service's site list was unreadable (%d)", res.StatusCode)
		return httpError{Code: http.StatusServiceUnavailable, Msg: "The search service on the NAS didn't answer."}
	}
	uses := map[string]string{}
	s.readState(siteUsesFile, &uses)
	all := []site{}
	for _, it := range listed.Items {
		if it.ID == "" {
			continue
		}
		st := site{ID: it.ID, Name: strings.TrimSpace(it.Title), Anime: reAnimeSite.MatchString(it.Description), Use: uses[it.ID]}
		if st.Name == "" {
			st.Name = it.ID
		}
		if st.Use == "" {
			st.Use = map[bool]string{true: "anime", false: "general"}[st.Anime]
		}
		all = append(all, st)
	}
	sort.Slice(all, func(i, j int) bool { return strings.ToLower(all[i].Name) < strings.ToLower(all[j].Name) })
	if r.URL.Path == "/api/sites" {
		writeJSON(w, http.StatusOK, map[string]any{"sites": all})
		return nil
	}

	q, kind, only, scope := r.URL.Query().Get("q"), r.URL.Query().Get("kind"), r.URL.Query().Get("site"), r.URL.Query().Get("scope")
	if strings.TrimSpace(q) == "" {
		return httpError{Code: http.StatusBadRequest, Msg: "Type something to search for."}
	}
	// Which sites: just the one asked for; or those used for anime, or for films and series; or all of them. With
	// none for that scope, all of them rather than nothing.
	var sites []site
	for _, st := range all {
		if only != "" && st.ID == only || only == "" && (scope != "anime" && scope != "general" || st.Use == scope || st.Use == "both") {
			sites = append(sites, st)
		}
	}
	if len(sites) == 0 && only == "" {
		sites = all
	}
	if len(sites) == 0 {
		return httpError{Code: http.StatusNotFound, Msg: "No sites to search yet."}
	}
	// Every spelling of the query (sites match words literally: "sunfox" misses "Sun-Fox"), plus up to three extra
	// searches the phone suggests from the film database, such as "welcome 2007" for "welcome": a short title
	// matches thousands of torrents, and each site only returns its first hundred.
	variants := queryVariants(q)
	spellings := len(variants)
	for _, a := range r.URL.Query()["also"] {
		a = strings.Join(strings.Fields(a), " ")
		dup := a == "" || len(a) > 100 || len(variants)-spellings >= 3
		for _, v := range variants {
			dup = dup || strings.EqualFold(v, a)
		}
		if !dup {
			variants = append(variants, a)
		}
	}
	log.Printf("[search] %q (%s, scope %q) on %d site(s) as %q", q, kind, scope, len(sites), variants)

	streamed := r.URL.Query().Get("stream") == "1"
	var send func(any)
	if streamed {
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Accel-Buffering", "no")
		rc := http.NewResponseController(w)
		enc := json.NewEncoder(w)
		var sendMu sync.Mutex
		send = func(v any) { sendMu.Lock(); _ = enc.Encode(v); _ = rc.Flush(); sendMu.Unlock() }
		names := make([]map[string]string, len(sites))
		for i, st := range sites {
			names[i] = map[string]string{"id": st.ID, "name": st.Name}
		}
		send(map[string]any{"type": "start", "sites": names})
	}

	// Every site with every spelling, six at a time so the Pi and the sites aren't flooded.
	lists := make([][]searchResult, len(sites)*len(variants))
	reports := make([]siteReport, len(sites))
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, 6)
	for i, st := range sites {
		reports[i] = siteReport{ID: st.ID, Name: st.Name}
		for k, v := range variants {
			wg.Add(1)
			go func() {
				defer wg.Done()
				slots <- struct{}{}
				defer func() { <-slots }()
				began := time.Now()
				list, err := searchOne(b, st, v, kind)
				mu.Lock()
				defer mu.Unlock()
				if ms := time.Since(began).Milliseconds(); ms > reports[i].Ms {
					reports[i].Ms = ms
				}
				if err != nil {
					log.Printf("[search] %s %s (%q, %dms)", st.Name, err, v, time.Since(began).Milliseconds())
					if reports[i].Found == 0 {
						reports[i].Error = err.Error()
					}
					if streamed {
						send(map[string]any{"type": "results", "site": st.ID, "results": nil, "report": reports[i]})
					}
					return
				}
				reports[i].Error = ""
				// Other spellings must still be about the query, and extra searches must contain all their own
				// words, ignoring spaces and hyphens, so a split like "net flix" can't bring in noise.
				if k > 0 {
					want := q
					if k >= spellings {
						want = v
					}
					kept := list[:0]
					for _, res := range list {
						t := squash(res.Title)
						relevant := true
						for _, word := range strings.Fields(strings.NewReplacer("-", "", ".", "", "'", "").Replace(strings.ToLower(want))) {
							relevant = relevant && strings.Contains(t, squash(word))
						}
						if relevant {
							kept = append(kept, res)
						}
					}
					list = kept
				}
				lists[i*len(variants)+k] = list
				reports[i].Found = len(merge(lists[i*len(variants) : (i+1)*len(variants)]...))
				if streamed {
					send(map[string]any{"type": "results", "site": st.ID, "results": list, "report": reports[i]})
				}
			}()
		}
	}
	wg.Wait()
	for i := range sites { // a site's count is what it found across all spellings, once each
		reports[i].Found = len(merge(lists[i*len(variants) : (i+1)*len(variants)]...))
	}
	results := merge(lists...)
	log.Printf("[search] %q: %d results from %d site(s) in %s", q, len(results), len(sites), time.Since(start).Round(time.Millisecond))
	if streamed {
		send(map[string]any{"type": "done", "sites": reports, "tried": variants})
	} else {
		writeJSON(w, http.StatusOK, map[string]any{"results": results, "sites": reports, "tried": variants})
	}
	return nil
}

// searchOne asks one site for one spelling, through the search service's Torznab interface. Films or series are
// picked out here by each result's category rather than asked of the site: some sites file films only under
// subcategories ("Movies/HD"), and asking for the parent category finds none of them.
func searchOne(b searchBackend, st site, query, kind string) ([]searchResult, error) {
	args := url.Values{"t": {"search"}, "q": {strings.TrimSpace(query)}, "limit": {"100"}, "apikey": {b.Key}}
	res, err := searchHTTP.Get(strings.TrimRight(b.URL, "/") + "/api/v2.0/indexers/" + url.PathEscape(st.ID) + "/results/torznab/api?" + args.Encode())
	if err != nil {
		return nil, errors.New("didn't answer in time")
	}
	defer res.Body.Close()
	// An error comes either as the whole reply, <error description="…"/>, or inside a feed; a failed search can
	// still explain itself in the body, so that's read before the status decides.
	var feed struct {
		XMLName     xml.Name
		Description string `xml:"description,attr"`
		Error       *struct {
			Description string `xml:"description,attr"`
		} `xml:"error"`
		Items []struct {
			Title     string `xml:"title"`
			Link      string `xml:"link"`
			Size      int64  `xml:"size"`
			PubDate   string `xml:"pubDate"`
			Enclosure struct {
				URL    string `xml:"url,attr"`
				Length int64  `xml:"length,attr"`
			} `xml:"enclosure"`
			Attrs []struct {
				Name  string `xml:"name,attr"`
				Value string `xml:"value,attr"`
			} `xml:"attr"`
		} `xml:"channel>item"`
	}
	decodeErr := xml.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(&feed)
	problem := ""
	if feed.Error != nil {
		problem = feed.Error.Description
	} else if feed.XMLName.Local == "error" {
		problem = feed.Description
	}
	switch {
	case strings.Contains(problem, "Challenge detected"):
		// Sites behind Cloudflare's bot check turn every search away; say so, since trying again won't help.
		return nil, errors.New("is behind a bot check (Cloudflare), so the NAS can't search it")
	case problem != "" || feed.XMLName.Local == "error":
		return nil, errors.New("is having trouble right now")
	case res.StatusCode != http.StatusOK:
		return nil, errors.New("answered with an error")
	case decodeErr != nil:
		return nil, errors.New("sent something unreadable")
	}
	// Films are the standard categories 2000-2999 and series 5000-5999. A result with neither, only a site's own
	// numbers, is kept rather than lost.
	lo := map[string]int{"movie": 2000, "tv": 5000}[kind]
	out := []searchResult{}
	for _, it := range feed.Items {
		r := searchResult{Site: st.ID, Via: st.Name, Title: it.Title, Size: it.Size, Link: it.Enclosure.URL}
		if r.Size == 0 {
			r.Size = it.Enclosure.Length
		}
		if r.Link == "" {
			r.Link = it.Link
		}
		standard, wanted := false, lo == 0
		for _, a := range it.Attrs {
			switch a.Name {
			case "category":
				if c, err := strconv.Atoi(a.Value); err == nil && c >= 1000 && c < 10000 {
					standard = true
					wanted = wanted || c >= lo && c < lo+1000
				}
			case "seeders":
				r.Seeders, _ = strconv.Atoi(a.Value)
			case "peers":
				r.Peers, _ = strconv.Atoi(a.Value)
			case "infohash":
				r.Hash = strings.ToLower(a.Value)
			case "magneturl":
				if strings.HasPrefix(a.Value, "magnet:") {
					r.Link = a.Value
				}
			case "size":
				if r.Size == 0 {
					r.Size, _ = strconv.ParseInt(a.Value, 10, 64)
				}
			}
		}
		if r.Hash == "" { // a magnet link's torrent id is the same whichever site lists it
			if u, err := url.Parse(r.Link); err == nil && u.Scheme == "magnet" {
				for _, xt := range u.Query()["xt"] {
					if h, ok := strings.CutPrefix(strings.ToLower(xt), "urn:btih:"); ok {
						r.Hash = h
					}
				}
			}
		}
		if t, err := time.Parse(time.RFC1123Z, it.PubDate); err == nil {
			r.Date = t.Unix()
		}
		if r.Title != "" && r.Link != "" && (wanted || !standard) {
			out = append(out, r)
		}
	}
	return out, nil
}
