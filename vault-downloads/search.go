package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/url"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"vault/statefile"

	"vault/helpers"
	"vault/media"
)

// Torrent search: Jackett on this Pi does the searching, across the sites the owner chose in its own page. The app
// never names Jackett; it shows the sites themselves. Vault asks each site through Jackett at once and merges the
// answers, one per torrent. Jackett listens on localhost only, so Vault needs no internet access for this.

// searchBackend is the search service, as search.json says (statefile.Search): its address, e.g.
// http://127.0.0.1:9117, and key.
type searchBackend statefile.Search

type site struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Anime: a site for anime, by its own description ("a Public torrent site for ANIME").
	Anime bool `json:"anime,omitempty"`
	// Use: what it's searched for, as the owner chose on the Sites page: "general" (films and series), "anime" or
	// "both". Until chosen, anime sites are for anime and the rest for films and series.
	Use string `json:"use"`
}

func (st site) use() string {
	if st.Use != "" {
		return st.Use
	}
	if st.Anime {
		return "anime"
	}
	return "general"
}

const siteUsesFile = "site-uses.json"

// withUses adds what each site is used for, as chosen.
func (s *server) withUses(list []site) []site {
	uses := map[string]string{}
	s.readJSONFile(siteUsesFile, &uses)
	for i := range list {
		list[i].Use = uses[list[i].ID]
		list[i].Use = list[i].use()
	}
	return list
}

// handleSiteUse sets what a site is searched for.
func (s *server) handleSiteUse(w http.ResponseWriter, r *http.Request) error {
	var req struct{ ID, Use string }
	if err := readJSON(r, &req); err != nil {
		return err
	}
	if !validSiteID(req.ID) || (req.Use != "general" && req.Use != "anime" && req.Use != "both") {
		return errBadPath
	}
	uses := map[string]string{}
	s.readJSONFile(siteUsesFile, &uses)
	uses[req.ID] = req.Use
	if err := helpers.WriteJSONFile(filepath.Join(s.cfg.state, siteUsesFile), uses, 0o644); err != nil {
		return err
	}
	helpers.WriteJSON(w, map[string]any{"ok": true})
	return nil
}

var reAnimeSite = regexp.MustCompile(`(?i)\banime\b`)

// Some sites take over half a minute to answer through the Pi; the others' results wait for them.
var searchHTTP = &http.Client{Timeout: 45 * time.Second}

func (s *server) backend() (searchBackend, error) {
	c, _ := statefile.SearchFile(s.cfg.state).Load()
	b := searchBackend(c)
	if b.URL == "" || b.Key == "" {
		return b, httpError{Code: http.StatusServiceUnavailable, Msg: "Torrent search isn't set up on this NAS."}
	}
	return b, nil
}

func (b searchBackend) torznab(siteID string, args url.Values) string {
	args.Set("apikey", b.Key)
	return strings.TrimRight(b.URL, "/") + "/api/v2.0/indexers/" + url.PathEscape(siteID) + "/results/torznab/api?" + args.Encode()
}

func (b searchBackend) sites() ([]site, error) {
	res, err := searchHTTP.Get(b.torznab("all", url.Values{"t": {"indexers"}, "configured": {"true"}}))
	if err != nil {
		return nil, httpError{Code: http.StatusServiceUnavailable, Msg: "The search service on the NAS isn't running."}
	}
	defer res.Body.Close()
	var list struct {
		Items []struct {
			ID          string `xml:"id,attr"`
			Title       string `xml:"title"`
			Description string `xml:"description"`
		} `xml:"indexer"`
	}
	if res.StatusCode != http.StatusOK || xml.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(&list) != nil {
		return nil, httpError{Code: http.StatusServiceUnavailable, Msg: "The search service on the NAS didn't answer."}
	}
	out := []site{}
	for _, it := range list.Items {
		if it.ID != "" {
			name := strings.TrimSpace(it.Title)
			if name == "" {
				name = it.ID
			}
			out = append(out, site{ID: it.ID, Name: name, Anime: reAnimeSite.MatchString(it.Description)})
		}
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out, nil
}

// inScope picks the sites to search: "anime" the ones used for anime, "general" the ones used for films and series,
// anything else all of them. With none for that, all of them, rather than nothing.
func inScope(all []site, scope string) []site {
	if scope != "anime" && scope != "general" {
		return all
	}
	var out []site
	for _, st := range all {
		if u := st.use(); u == scope || u == "both" {
			out = append(out, st)
		}
	}
	if len(out) == 0 {
		return all
	}
	return out
}

type torznabItem struct {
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

func (b searchBackend) searchSite(st site, query, kind string) ([]searchResult, error) {
	// Films or series are picked out here, from each result's category, rather than asked of the site: some sites
	// file films only under subcategories ("Movies/HD"), and asking for the parent category finds none of them.
	args := url.Values{"t": {"search"}, "q": {strings.TrimSpace(query)}, "limit": {"100"}}
	res, err := searchHTTP.Get(b.torznab(st.ID, args))
	if err != nil {
		return nil, errors.New("didn't answer in time")
	}
	defer res.Body.Close()
	// An error comes either as the whole reply, <error description="…"/>, or inside a feed.
	var feed struct {
		XMLName     xml.Name
		Description string `xml:"description,attr"`
		Error       *struct {
			Description string `xml:"description,attr"`
		} `xml:"error"`
		Items []torznabItem `xml:"channel>item"`
	}
	// A failed search can still explain itself in the body, so that's read before the status decides.
	decodeErr := xml.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(&feed)
	if feed.XMLName.Local == "error" && feed.Error == nil {
		feed.Error = &struct {
			Description string `xml:"description,attr"`
		}{feed.Description}
	}
	if res.StatusCode != http.StatusOK && feed.Error == nil {
		return nil, errors.New("answered with an error")
	}
	if decodeErr != nil && feed.Error == nil {
		return nil, errors.New("sent something unreadable")
	}
	if feed.Error != nil {
		// Sites behind Cloudflare's bot check turn every search away; say so, since trying again won't help.
		if strings.Contains(feed.Error.Description, "Challenge detected") {
			return nil, errors.New("is behind a bot check (Cloudflare), so the NAS can't search it")
		}
		return nil, errors.New("is having trouble right now")
	}
	out := []searchResult{}
	for _, it := range feed.Items {
		r := searchResult{Site: st.ID, Via: st.Name, Title: it.Title, Size: it.Size, Link: it.Enclosure.URL}
		if r.Size == 0 {
			r.Size = it.Enclosure.Length
		}
		if r.Link == "" {
			r.Link = it.Link
		}
		var cats []int
		for _, a := range it.Attrs {
			switch a.Name {
			case "category":
				if c, err := strconv.Atoi(a.Value); err == nil {
					cats = append(cats, c)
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
		if r.Hash == "" {
			r.Hash = infoHash(r.Link)
		}
		if t, err := time.Parse(time.RFC1123Z, it.PubDate); err == nil {
			r.Date = t.Unix()
		}
		if r.Title != "" && r.Link != "" && wantedKind(cats, kind) {
			out = append(out, r)
		}
	}
	return out, nil
}

// infoHash reads a magnet link's torrent id, which is the same whichever site lists it.
func infoHash(link string) string {
	u, err := url.Parse(link)
	if err != nil || u.Scheme != "magnet" {
		return ""
	}
	for _, xt := range u.Query()["xt"] {
		if h, ok := strings.CutPrefix(strings.ToLower(xt), "urn:btih:"); ok {
			return h
		}
	}
	return ""
}

// merge keeps one entry per torrent, the listing with the most people sharing it, and sorts by that.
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

func (s *server) handleSites(w http.ResponseWriter, r *http.Request) error {
	b, err := s.backend()
	if err != nil {
		return err
	}
	list, err := b.sites()
	if err != nil {
		return err
	}
	helpers.WriteJSON(w, map[string]any{"sites": s.withUses(list)})
	return nil
}

// handleTorrentSearch asks every chosen site at once, or just one; a slow or broken site doesn't hold up the rest.
func (s *server) handleTorrentSearch(w http.ResponseWriter, r *http.Request) error {
	b, err := s.backend()
	if err != nil {
		return err
	}
	q, kind, only := r.URL.Query().Get("q"), r.URL.Query().Get("kind"), r.URL.Query().Get("site")
	if strings.TrimSpace(q) == "" {
		return httpError{Code: http.StatusBadRequest, Msg: "Type something to search for."}
	}
	all, err := b.sites()
	if err != nil {
		return err
	}
	sites := inScope(s.withUses(all), r.URL.Query().Get("scope"))
	if only != "" {
		sites = nil
		for _, st := range all {
			if st.ID == only {
				sites = append(sites, st)
			}
		}
	}
	if len(sites) == 0 {
		return httpError{Code: http.StatusNotFound, Msg: "No sites to search yet."}
	}
	// Extra searches the phone suggests from the film database, such as "welcome 2007" for "welcome": a short
	// title matches thousands of torrents, and each site only returns its first hundred.
	var also []string
	for _, a := range r.URL.Query()["also"] {
		if a = strings.Join(strings.Fields(a), " "); a != "" && len(a) <= 100 && len(also) < 3 {
			also = append(also, a)
		}
	}
	if r.URL.Query().Get("stream") != "1" {
		results, reports, variants := b.searchAll(sites, q, kind, also, nil)
		helpers.WriteJSON(w, map[string]any{"results": results, "sites": reports, "tried": variants})
		return nil
	}
	// Streamed: one line per finished search, so results show as each site answers rather than with the slowest.
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	rc := http.NewResponseController(w)
	enc := json.NewEncoder(w)
	send := func(v any) { _ = enc.Encode(v); _ = rc.Flush() }
	names := make([]map[string]string, len(sites))
	for i, st := range sites {
		names[i] = map[string]string{"id": st.ID, "name": st.Name}
	}
	send(map[string]any{"type": "start", "sites": names})
	_, reports, variants := b.searchAll(sites, q, kind, also, func(i int, list []searchResult, rep siteReport) {
		send(map[string]any{"type": "results", "site": sites[i].ID, "results": list, "report": rep})
	})
	send(map[string]any{"type": "done", "sites": reports, "tried": variants})
	return nil
}

// handleGet downloads a picked result. Web links are only fetched from the search service itself, which hands them
// out, so a result can't make the NAS fetch from anywhere else.
func (s *server) handleGet(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Link, Kind string
		// Episode: just this episode's file out of a pack, by its number straight through, or its season and
		// number (any of a few ways it may be named).
		Episode *wantEpisode
		// Check: only find the episode's file and say which it is; nothing is downloaded and the pack goes again.
		Check bool
	}
	if err := readJSON(r, &req); err != nil {
		return err
	}
	c, err := s.torrents()
	if err != nil {
		return err
	}
	b, err := s.backend()
	if err != nil {
		return err
	}
	args := map[string]any{}
	if strings.HasPrefix(req.Link, "magnet:") {
		args["filename"] = req.Link
	} else {
		link, err := url.Parse(req.Link)
		base, _ := url.Parse(b.URL)
		if err != nil || (link.Scheme != "http" && link.Scheme != "https") || link.Host != base.Host {
			return httpError{Code: http.StatusBadRequest, Msg: "That link didn't come from your search."}
		}
		data, magnet, err := fetchTorrent(link.String())
		if err != nil {
			return httpError{Code: http.StatusBadGateway, Msg: "The site didn't hand over that torrent."}
		}
		if magnet != "" {
			args["filename"] = magnet
		} else {
			args["metainfo"] = base64.StdEncoding.EncodeToString(data)
		}
	}
	name, dup, id, err := s.addTorrentID(c, args, req.Kind)
	if err != nil {
		return err
	}
	if req.Episode != nil && id > 0 {
		// A magnet's list of files only comes while it runs, so it runs, slowed to a trickle until the other
		// files are skipped: no more than a few hundred kilobytes of them meanwhile.
		if !dup {
			_ = c.call("torrent-set", map[string]any{"ids": []int{id}, "downloadLimited": true, "downloadLimit": 64}, nil)
		}
		file, size, err := pickEpisode(c, id, *req.Episode, dup, req.Check, 90*time.Second)
		if err == nil && !dup && !req.Check {
			_ = c.call("torrent-set", map[string]any{"ids": []int{id}, "downloadLimited": false}, nil)
		}
		if req.Check && !dup {
			_ = c.call("torrent-remove", map[string]any{"ids": []int{id}, "delete-local-data": true}, nil)
		}
		if err != nil {
			return err
		}
		helpers.WriteJSON(w, map[string]any{"name": name, "duplicate": false, "file": file, "size": size})
		return nil
	}
	helpers.WriteJSON(w, map[string]any{"name": name, "duplicate": dup})
	return nil
}

// numbered: a pack whose videos are separate, numbered episodes, and nothing zipped.
func numbered(files []torrentFile) bool {
	n := 0
	for _, f := range files {
		ext := strings.ToLower(path.Ext(f.Name))
		if ext == ".rar" || ext == ".zip" || ext == ".7z" || (len(ext) == 4 && ext[1] == 'r' && ext[2] >= '0' && ext[2] <= '9') {
			return false
		}
		if media.IsVideo(f.Name) {
			if _, _, _, ep := media.ParseTitle(path.Base(f.Name)); ep > 0 {
				n++
			}
		}
	}
	return n > 0
}

type wantEpisode struct {
	Absolute int
	Pairs    []struct{ Season, Episode int }
}

// matches says whether a file is this episode, read the way the library reads names.
func (w wantEpisode) matches(file string) bool {
	if !media.IsVideo(file) {
		return false
	}
	_, _, season, episode := media.ParseTitle(path.Base(file))
	if episode == 0 {
		return false
	}
	if w.Absolute > 0 && episode == w.Absolute && season <= 1 {
		return true
	}
	for _, p := range w.Pairs {
		if p.Season == season && p.Episode == episode {
			return true
		}
	}
	return false
}

// pickEpisode downloads one episode out of a pack: once the pack's list of files has arrived, every other file is
// skipped and it starts. A pack that turns out not to have it is taken away again (unless it was already here).
// dry: only say which file it is.
func pickEpisode(c *torrentClient, id int, want wantEpisode, already, dry bool, wait time.Duration) (string, int64, error) {
	var files []torrentFile
	for until := time.Now().Add(wait); ; {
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
			if !already && !dry {
				_ = c.call("torrent-remove", map[string]any{"ids": []int{id}, "delete-local-data": true}, nil)
			}
			return "", 0, httpError{Code: http.StatusGatewayTimeout, Msg: "The pack's list of files didn't arrive. Nobody may be sharing it right now."}
		}
		time.Sleep(500 * time.Millisecond)
	}
	var keep, skip []int
	var name string
	var size int64
	for i, f := range files {
		if want.matches(f.Name) && name == "" {
			keep = append(keep, i)
			name, size = path.Base(f.Name), f.Length
		} else {
			skip = append(skip, i)
		}
	}
	if len(keep) == 0 {
		if !already && !dry {
			_ = c.call("torrent-remove", map[string]any{"ids": []int{id}, "delete-local-data": true}, nil)
		}
		// Its episodes are separate files and this isn't one of them: it isn't in the pack, whatever the pack's name
		// says. Zipped, or not split by episode: it may be in there, but only comes with the rest.
		if numbered(files) {
			return "", 0, httpError{Code: http.StatusNotFound, Msg: "That pack doesn't have this episode after all."}
		}
		return "", 0, httpError{Code: http.StatusUnprocessableEntity, Msg: "That pack isn't split into episodes, so it only comes whole."}
	}
	if dry {
		return name, size, nil
	}
	set := map[string]any{"ids": []int{id}, "files-wanted": keep}
	if !already && len(skip) > 0 {
		set["files-unwanted"] = skip
	}
	if err := c.call("torrent-set", set, nil); err != nil {
		return "", 0, err
	}
	_ = c.call("torrent-start", map[string]any{"ids": []int{id}}, nil)
	return name, size, nil
}

// fetchTorrent follows redirects itself: a site may answer with a .torrent file or redirect to a magnet link.
func fetchTorrent(link string) (data []byte, magnet string, err error) {
	client := &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	next := link
	for hop := 0; hop < 6; hop++ {
		res, err := client.Get(next)
		if err != nil {
			return nil, "", err
		}
		if res.StatusCode >= 300 && res.StatusCode < 400 {
			loc := res.Header.Get("Location")
			res.Body.Close()
			if strings.HasPrefix(loc, "magnet:") {
				return nil, loc, nil
			}
			u, err := res.Request.URL.Parse(loc)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
				return nil, "", errors.New("bad redirect")
			}
			next = u.String()
			continue
		}
		data, _ := io.ReadAll(io.LimitReader(res.Body, 5<<20))
		res.Body.Close()
		if res.StatusCode != http.StatusOK || len(data) == 0 || data[0] != 'd' || !bytes.Contains(data, []byte("4:info")) {
			return nil, "", errors.New("not a torrent")
		}
		return data, "", nil
	}
	return nil, "", errors.New("too many redirects")
}

// wantedKind keeps films (2000s) or series (5000s) by the standard categories; a result with none of those, only a
// site's own numbers, is kept rather than lost.
func wantedKind(cats []int, kind string) bool {
	lo := map[string]int{"movie": 2000, "tv": 5000}[kind]
	if lo == 0 {
		return true
	}
	standard := false
	for _, c := range cats {
		if c >= 1000 && c < 10000 {
			standard = true
			if c >= lo && c < lo+1000 {
				return true
			}
		}
	}
	return !standard
}

type siteReport struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Found int    `json:"found"`
	Error string `json:"error,omitempty"`
	Ms    int64  `json:"ms"`
}

// searchAll searches every site with every spelling of the query, and merges the results, one per torrent.
// also adds searches beyond the spellings, kept to results that contain all their words. onBatch, if given, hears
// each search as it finishes, with that site's report so far.
func (b searchBackend) searchAll(sites []site, q, kind string, also []string, onBatch func(int, []searchResult, siteReport)) ([]searchResult, []siteReport, []string) {
	variants := media.QueryVariants(q)
	spellings := len(variants)
	for _, a := range also {
		dup := false
		for _, v := range variants {
			dup = dup || strings.EqualFold(v, a)
		}
		if !dup {
			variants = append(variants, a)
		}
	}
	// Every site with every spelling, a few at a time so the Pi and the sites aren't flooded.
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
				start := time.Now()
				list, err := b.searchSite(st, v, kind)
				mu.Lock()
				defer mu.Unlock()
				if ms := time.Since(start).Milliseconds(); ms > reports[i].Ms {
					reports[i].Ms = ms
				}
				if err != nil {
					if reports[i].Found == 0 {
						reports[i].Error = err.Error()
					}
					if onBatch != nil {
						onBatch(i, nil, reports[i])
					}
					return
				}
				reports[i].Error = ""
				// Other spellings must still be about the query; extra searches must contain all their own words.
				if k > 0 {
					want := q
					if k >= spellings {
						want = v
					}
					kept := list[:0]
					for _, r := range list {
						if media.Relevant(r.Title, want) {
							kept = append(kept, r)
						}
					}
					list = kept
				}
				lists[i*len(variants)+k] = list
				reports[i].Found = len(merge(lists[i*len(variants) : (i+1)*len(variants)]...))
				if onBatch != nil {
					onBatch(i, list, reports[i])
				}
			}()
		}
	}
	wg.Wait()
	// A site's count is what it found across all spellings, once each.
	for i := range sites {
		reports[i].Found = len(merge(lists[i*len(variants) : (i+1)*len(variants)]...))
	}
	return merge(lists...), reports, variants
}
