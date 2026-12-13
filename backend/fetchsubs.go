package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"vault/lang"

	"vault/helpers"
	"vault/media"
)

// Fetching subtitles a film or episode lacks, from OpenSubtitles, in the root health check (the one part of the NAS
// allowed online). It runs when asked: Vault leaves a note per video (Get subtitles on its page), or one for a check of
// everything (Check now under Services), and the next health check picks it up. Each finished download is asked for
// too, on its own: those notes wait in a queue, and stay there past a day whose free downloads are used up.
// Each video is matched by OpenSubtitles' file hash, so the subtitles fit that exact release, or failing that by its
// title and year. Saved as "<video name>.<lang>.srt" next to it, where Vault, VLC and the TV find it.

const (
	subsConfigFile  = "opensubtitles.json"
	subsStateFile   = "subs-fetch.json"
	subsWantDir     = "subs-want"         // one file per video someone asked subtitles for, written by Vault
	subsResultsFile = "subs-results.json" // what came of each ask, for Vault to show
	subsAutoDir     = "subs-auto"         // one file per video of a finished download, fetched for unasked
)

// subsAuto is a finished download's video waiting for its subtitles: when to try next, and how often it has.
type subsAuto struct {
	Path  string `json:"path"`
	Due   int64  `json:"due"`
	Tries int    `json:"tries"`
}

type subsConfig struct {
	APIKey    string   `json:"apiKey"`
	Username  string   `json:"username"`
	Password  string   `json:"password"`
	Languages []string `json:"languages"` // e.g. ["en"]
	APIURL    string   `json:"apiURL,omitempty"`
}

type subsState struct {
	Token   string `json:"token,omitempty"`
	BaseURL string `json:"baseURL,omitempty"`
	TokenAt int64  `json:"tokenAt,omitempty"`
}

// openSubtitlesHash is the file's size plus the 64-bit little-endian words of its first and last 64 KB, summed.
func openSubtitlesHash(f io.ReaderAt, size int64) (string, error) {
	const chunk = 64 << 10
	if size < chunk {
		return "", errors.New("too small to hash")
	}
	sum := uint64(size)
	buf := make([]byte, chunk)
	for _, off := range []int64{0, size - chunk} {
		if _, err := f.ReadAt(buf, off); err != nil && !errors.Is(err, io.EOF) {
			return "", err
		}
		for i := 0; i < chunk; i += 8 {
			sum += binary.LittleEndian.Uint64(buf[i:])
		}
	}
	return fmt.Sprintf("%016x", sum), nil
}

type subsClient struct {
	cfg   subsConfig
	state *subsState
	http  *http.Client
}

func (c *subsClient) base() string {
	if c.cfg.APIURL != "" {
		return strings.TrimSuffix(c.cfg.APIURL, "/")
	}
	if c.state.BaseURL != "" {
		return "https://" + c.state.BaseURL + "/api/v1"
	}
	return "https://api.opensubtitles.com/api/v1"
}

func (c *subsClient) call(method, p string, body any, out any, auth bool) error {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, c.base()+p, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Api-Key", c.cfg.APIKey)
	req.Header.Set("User-Agent", "V-alt v1")
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if auth && c.state.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.state.Token)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 || !strings.Contains(res.Header.Get("Content-Type"), "json") {
		b, _ := io.ReadAll(io.LimitReader(res.Body, 300))
		return fmt.Errorf("opensubtitles %s %s: %d %s", method, p, res.StatusCode, strings.TrimSpace(string(b)))
	}
	return json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(out)
}

// login keeps a token for a day; downloads need one.
func (c *subsClient) login(now time.Time) error {
	if c.state.Token != "" && now.Unix()-c.state.TokenAt < 20*3600 {
		return nil
	}
	if c.cfg.Username == "" {
		return nil
	}
	var res struct {
		Token   string `json:"token"`
		BaseURL string `json:"base_url"`
	}
	if err := c.call("POST", "/login", map[string]string{"username": c.cfg.Username, "password": c.cfg.Password}, &res, false); err != nil {
		return err
	}
	c.state.Token, c.state.BaseURL, c.state.TokenAt = res.Token, res.BaseURL, now.Unix()
	return nil
}

type subsResult struct {
	Attributes struct {
		HearingImpaired bool `json:"hearing_impaired"`
		HashMatch       bool `json:"moviehash_match"`
		Files           []struct {
			FileID int `json:"file_id"`
		} `json:"files"`
	} `json:"attributes"`
}

// find picks the subtitles for a video: a file-hash match first, then a title match; not for the hard of hearing
// when there's a choice.
func (c *subsClient) find(hash, title, year, lang string, tv bool, season, episode int) (int, error) {
	pick := func(list []subsResult, needHash bool) int {
		for _, wantHI := range []bool{false, true} {
			for _, r := range list {
				if (needHash && !r.Attributes.HashMatch) || r.Attributes.HearingImpaired != wantHI || len(r.Attributes.Files) == 0 {
					continue
				}
				return r.Attributes.Files[0].FileID
			}
		}
		return 0
	}
	var res struct {
		Data []subsResult `json:"data"`
	}
	// The API wants lowercase values; anything else gets a redirect page rather than results.
	q := url.Values{"moviehash": {strings.ToLower(hash)}, "languages": {lang}}
	if err := c.call("GET", "/subtitles?"+q.Encode(), nil, &res, false); err != nil {
		return 0, err
	}
	if id := pick(res.Data, true); id != 0 {
		return id, nil
	}
	q = url.Values{"query": {strings.ToLower(title)}, "languages": {lang}, "order_by": {"download_count"}}
	if tv && season > 0 {
		q.Set("type", "episode")
		q.Set("season_number", fmt.Sprint(season))
		q.Set("episode_number", fmt.Sprint(episode))
	} else {
		q.Set("type", "movie")
		if year != "" {
			q.Set("year", year)
		}
	}
	res.Data = nil
	if err := c.call("GET", "/subtitles?"+q.Encode(), nil, &res, false); err != nil {
		return 0, err
	}
	return pick(res.Data, false), nil
}

// download fetches a subtitle file's text, and says how many downloads are left today.
func (c *subsClient) download(fileID int) ([]byte, int, error) {
	var res struct {
		Link      string `json:"link"`
		Remaining int    `json:"remaining"`
	}
	if err := c.call("POST", "/download", map[string]int{"file_id": fileID}, &res, true); err != nil {
		return nil, 0, err
	}
	u, err := url.Parse(res.Link)
	if err != nil || (u.Scheme != "https" && c.cfg.APIURL == "") {
		return nil, 0, errors.New("opensubtitles: an unexpected download link")
	}
	r, err := c.http.Get(res.Link)
	if err != nil {
		return nil, 0, err
	}
	defer r.Body.Close()
	b, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	return b, res.Remaining, err
}

// fetchSubtitles runs from the health check, only when asked: the subtitles pill on a film or episode asks for that
// one video's, and the Services panel's "Check now" checks the account. Subtitles are small and seldom wanted, so
// nothing is fetched ahead of time and the drive is never woken for them. What happened is written for Vault to show.
func fetchSubtitles(state, mount string, now time.Time) {
	// Which subtitles a film has already (a file named just after it counts as the first language) follows the
	// owner's choice, as in V-alt itself.
	useLanguagesOf(state)
	nowFile := filepath.Join(state, subsNowFile)
	_, err := os.Stat(nowFile)
	forced := err == nil
	if forced {
		_ = os.Remove(nowFile)
	}
	wantDir := filepath.Join(state, subsWantDir)
	wants, _ := os.ReadDir(wantDir)
	// Finished downloads whose turn has come.
	autoDir := filepath.Join(state, subsAutoDir)
	autoFiles, _ := os.ReadDir(autoDir)
	autos := map[string]subsAuto{}
	autoFile := map[string]string{}
	for _, e := range autoFiles {
		var a subsAuto
		if b, err := os.ReadFile(filepath.Join(autoDir, e.Name())); err != nil || json.Unmarshal(b, &a) != nil {
			_ = os.Remove(filepath.Join(autoDir, e.Name()))
			continue
		}
		if a.Due <= now.Unix() {
			autos[a.Path], autoFile[a.Path] = a, e.Name()
		}
	}
	if !forced && len(wants) == 0 && len(autos) == 0 {
		return
	}
	// The asks are used up whatever happens, so a bad one can't keep the health check running.
	var paths []string
	for _, e := range wants {
		var req struct{ Path string }
		if helpers.ReadJSONFile(filepath.Join(wantDir, e.Name()), &req) {
			if p, err := safePath(req.Path); err == nil && media.Kind(p) != "" && media.IsVideo(p) && !slices.Contains(paths, p) {
				paths = append(paths, p)
			}
		}
		_ = os.Remove(filepath.Join(wantDir, e.Name()))
	}
	for p := range autos {
		if q, err := safePath(p); err == nil && media.Kind(q) != "" && media.IsVideo(q) && !slices.Contains(paths, q) {
			paths = append(paths, q)
		}
	}
	var status subsStatus
	helpers.ReadJSONFile(filepath.Join(state, subsStatusFile), &status)
	status.At, status.Error, status.Saved = now.Unix(), "", nil
	results := map[string]subsOutcome{}
	helpers.ReadJSONFile(filepath.Join(state, subsResultsFile), &results)
	for p, r := range results {
		if now.Unix()-r.At > 86400 {
			delete(results, p)
		}
	}
	// What each finished download's turn came to: done, or tried again later (tomorrow, once the day's free downloads
	// are used up; in a few minutes if it was still being moved), up to a point.
	defer func() {
		for p, a := range autos {
			name := filepath.Join(autoDir, autoFile[p])
			res, ran := results[p]
			if !ran || res.At != now.Unix() {
				continue
			}
			a.Tries++
			switch {
			case res.Error == "", strings.Contains(res.Error, "has none"), strings.Contains(res.Error, "aren't set up"):
				_ = os.Remove(name)
				continue
			case strings.Contains(res.Error, "used up"):
				a.Due = now.Add(6 * time.Hour).Unix()
			case strings.Contains(res.Error, "isn't there") && a.Tries < 6:
				a.Due = now.Add(10 * time.Minute).Unix()
			case a.Tries < 4:
				a.Due = now.Add(time.Hour).Unix()
			default:
				_ = os.Remove(name)
				continue
			}
			_ = helpers.WriteJSONFile(name, a, 0o644)
		}
	}()
	fail := func(msg string) {
		status.Error = msg
		for _, p := range paths {
			results[p] = subsOutcome{At: now.Unix(), Error: msg}
		}
	}
	defer func() {
		_ = helpers.WriteJSONFile(filepath.Join(state, subsStatusFile), status, 0o644)
		_ = helpers.WriteJSONFile(filepath.Join(state, subsResultsFile), results, 0o644)
	}()
	b, err := os.ReadFile(filepath.Join(state, subsConfigFile))
	var cfg subsConfig
	if err != nil || json.Unmarshal(b, &cfg) != nil || cfg.APIKey == "" {
		fail("Subtitles aren't set up: the NAS owner can add OpenSubtitles in Services.")
		return
	}
	if len(cfg.Languages) == 0 {
		cfg.Languages = lang.Default
	}
	var st subsState
	helpers.ReadJSONFile(filepath.Join(state, subsStateFile), &st)
	defer func() {
		_ = helpers.WriteJSONFile(filepath.Join(state, subsStateFile), st, 0o600)
	}()
	c := &subsClient{cfg: cfg, state: &st, http: &http.Client{Timeout: 30 * time.Second}}
	if forced && cfg.Username != "" {
		st.Token = "" // a fresh login, to check it
		ok := c.login(now) == nil
		status.LoginOK = &ok
		if !ok {
			fail("OpenSubtitles didn't accept that username and password.")
			return
		}
	}
	if len(paths) == 0 {
		return
	}
	root, err := os.OpenRoot(mount)
	if err != nil {
		fail("The drive isn't available.")
		return
	}
	defer root.Close()
	lang := cfg.Languages[0]
	for _, p := range paths {
		res := subsOutcome{At: now.Unix()}
		info, err := root.Stat(p)
		switch {
		case err != nil:
			res.Error = "That video isn't there any more."
		case slices.ContainsFunc(subtitlesFor(root, p), func(s subtitle) bool { return s.Lang == lang }):
			// already there
		case hasInside(readFormat(context.Background(), filepath.Join(mount, p)), lang):
			// the release carries them inside the file already: films and episodes alike
		default:
			remaining, err := c.fetchOne(root, p, info.Size(), lang, media.Kind(p), now)
			if remaining >= 0 {
				status.Remaining = &remaining
			}
			switch {
			case err == nil:
				status.Saved = append(status.Saved, p)
			case strings.Contains(err.Error(), ": 401") || strings.Contains(err.Error(), ": 403"):
				res.Error = "OpenSubtitles refused the API key or login."
			case strings.Contains(err.Error(), ": 406") || remaining == 0:
				res.Error = "Today's OpenSubtitles downloads are used up. Try again tomorrow."
			case err.Error() == "none found":
				res.Error = "OpenSubtitles has none for this one yet."
			default:
				log.Printf("subtitles for %s: %v", p, err)
				res.Error = "OpenSubtitles didn't answer. Try again in a bit."
			}
		}
		results[p] = res
	}
}

type subsOutcome struct {
	At    int64  `json:"at"`
	Error string `json:"error,omitempty"`
}

func (c *subsClient) fetchOne(root *os.Root, p string, size int64, lang, kind string, now time.Time) (int, error) {
	f, err := helpers.OpenRead(root, p)
	if err != nil {
		return -1, err
	}
	hash, err := openSubtitlesHash(f, size)
	f.Close()
	if err != nil {
		return -1, err
	}
	title, year, season, episode := media.ParseTitle(path.Base(p))
	if kind == "tv" {
		if parts := strings.Split(p, "/"); len(parts) >= 3 {
			if show, _, _, _ := media.ParseTitle(parts[1]); show != "" {
				title = show
			}
		}
	}
	id, err := c.find(hash, title, year, lang, kind == "tv", season, episode)
	if err != nil {
		return -1, err
	}
	if id == 0 {
		return -1, errors.New("none found")
	}
	if err := c.login(now); err != nil {
		return -1, err
	}
	text, remaining, err := c.download(id)
	if err != nil {
		return -1, err
	}
	if len(text) < 20 {
		return remaining, errors.New("an empty subtitle file")
	}
	dest := strings.TrimSuffix(p, path.Ext(p)) + "." + lang + ".srt"
	out, err := helpers.OpenFile(root, dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return remaining, err
	}
	_, err = out.Write(text)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	// The file belongs to whoever owns the video's folder (Vault's user), not to root.
	if dirInfo, e := root.Stat(path.Dir(p)); e == nil {
		if sys, ok := dirInfo.Sys().(*syscall.Stat_t); ok {
			_ = root.Chown(dest, int(sys.Uid), int(sys.Gid))
		}
	}
	log.Printf("subtitles: saved %s (%d downloads left today)", dest, remaining)
	return remaining, err
}
