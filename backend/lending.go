package main

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Helpers: devices converting pictures for older Chromecast devices. The Pi can repackage a film in minutes, but it
// can't change its picture: HEVC to H.264 is about 12 hours a film on it. So the films an older Chromecast can't show
// are handed, one each, to devices that can: the Mac helper, and the phones of everyone with the film and series
// library, lent to the NAS (on Wi-Fi, at 75% battery or more, or while they charge).
//
// A helper fetches its film, converts it, and sends back the copy, which is checked and takes the original's place
// (the original kept in the Trash). The Mac sends a whole film; a phone sends only the picture, and the NAS adds the
// film's own sound and subtitles to it (cheap on the Pi), so the copy plays on every device. Each helper has a key
// only it has, and can only fetch the film it was given and send back its copy, nothing else. The Mac speaks to
// V-alt on the home network, on a port of its own. A phone gets its key over the tailnet, as the person it belongs
// to, and uses it from any Wi-Fi: over the tailnet as that person, or at home on the helpers' port, which is faster.
// Phones far from home are given the smallest films first, the phones at home the biggest.

const (
	macTokenFile   = "mac-helper-token" // in the state folder: the Mac's key
	helpersFile    = "helpers.json"     // the phones lent to the NAS: whose, which, their keys' hashes, what they did
	helpersNowFile = "helpers-now.json" // what each helper is doing, for the film's page (anyone's V-alt reads it)
	macSkipFile    = "mac-skip.json"    // films no helper could convert, and why: not handed out again
	handoutsFile   = "handouts.json"    // the hand-out desk: films handed to helpers, and those the NAS is finishing
	macClaimFor    = 45 * time.Minute   // a film handed out and not heard of for this long can go to another
	macStatusLife  = 3 * time.Minute    // a helper's report, shown while it's this fresh
	maxLent        = 10                 // devices one person can lend
	phonePart      = ".phone-part.mp4"  // a phone's picture, arriving beside its film
	phoneDone      = ".phone-done.mp4"  // the finished film, written beside it (read as an MP4)
	maxPiece       = 32 << 20           // the most of a picture one request carries
	macID          = "mac"              // the Mac helper, among the helpers
)

var macAddr = MacAddr // the helpers' port, on the home network

// lent is a device lent to the NAS: a phone.
type lent struct {
	ID     string `json:"id"`
	Key    string `json:"key"` // the hash of its key: the key itself is only on the phone
	Who    string `json:"who"` // the person it belongs to (ownerID for the owner)
	Device string `json:"device"`
	// Install is the app's own id on the device (Android's, for this app): the same phone joining again is known
	// by it, whatever it's called. Older apps don't say: their name is all there is.
	Install string `json:"install,omitempty"`
	Added   int64  `json:"added"`
	Done    int    `json:"done"` // films it converted
	Seen    int64  `json:"seen"` // when it last asked for a film (whether or not one was handed out)
	// Why is why it got nothing the last time it asked ("" when it got a film); Blocked is when Android last kept
	// the app from starting in the background (0: never said), so a device that never works shows why.
	Why     string `json:"why,omitempty"`
	Blocked int64  `json:"blocked,omitempty"`
}

func lentDoc(state string) Doc[[]lent] {
	return Doc[[]lent]{Path: filepath.Join(state, helpersFile), Perm: 0o600}
}

func (s *server) lentDevices() []lent {
	l, _ := lentDoc(s.cfg.state).Load()
	return l
}

func keyHash(key string) string {
	h := sha256.Sum256([]byte(key))
	return hex.EncodeToString(h[:])
}

// helperDesk is the hand-out desk: which film each helper has, and which films' pictures came back and the NAS is
// adding their sound to. One film to a helper at a time, never the same film to two. Everything it knows is kept in
// handouts.json, so V-alt restarting (an update, a power cut) changes nothing for a phone halfway through a film: it
// carries on with the same film, and a film the NAS was finishing is finished again from its picture.
//
// The handlers ask it: pick (the film for a helper), holds (is this the helper's film), release, finishing and
// finished; files moving are followed (moved), and any process can ask nasConverting whether a restart would cut
// work short.
type helperDesk struct {
	mu    sync.Mutex
	doc   Doc[deskState]
	st    deskState
	saved time.Time // when it was last written: a helper's "still here" is written at most once a minute
}

type deskState struct {
	Claims    map[string]handout   `json:"claims"`    // by helper
	Finishing map[string]finishing `json:"finishing"` // by film
}

type handout struct {
	Path string `json:"path"`
	Seen int64  `json:"seen"` // when the helper last spoke of it (unix seconds)
}

type finishing struct {
	Helper string `json:"helper"`
	Device string `json:"device"`
	Since  int64  `json:"since"`
}

// live says whether a hand-out still holds: its helper spoke of it within macClaimFor.
func (h handout) live() bool { return time.Since(time.Unix(h.Seen, 0)) <= macClaimFor }

func newDesk(state string) *helperDesk {
	d := &helperDesk{doc: Doc[deskState]{Path: filepath.Join(state, handoutsFile), Perm: 0o644}}
	d.st, _ = d.doc.Load()
	if d.st.Claims == nil {
		d.st.Claims = map[string]handout{}
	}
	if d.st.Finishing == nil {
		d.st.Finishing = map[string]finishing{}
	}
	if n := len(d.st.Claims) + len(d.st.Finishing); n > 0 {
		log.Printf("[helper] hand-outs kept from before: %d with helpers, %d being finished", len(d.st.Claims), len(d.st.Finishing))
	}
	return d
}

// save writes the desk (d.mu held); force: now, else at most once a minute (only "still here" changed).
func (d *helperDesk) save(force bool) {
	if !force && time.Since(d.saved) < time.Minute {
		return
	}
	d.saved = time.Now()
	if err := WriteJSONFile(d.doc.Path, d.st, d.doc.Perm); err != nil {
		log.Printf("[helper] keeping the hand-outs: %v", err)
	}
}

// pick is the film for a helper: the one it has, while it keeps in touch and the film still waits (in q); else the
// first in order that no other helper has, isn't being finished, and fits (fits may be slow: it's asked in turn).
// "" for none.
func (d *helperDesk) pick(id string, q, order []string, fits func(p string) bool) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if h, ok := d.st.Claims[id]; ok {
		if h.live() && slices.Contains(q, h.Path) && d.st.Finishing[h.Path].Helper == "" {
			h.Seen = time.Now().Unix()
			d.st.Claims[id] = h
			d.save(false)
			return h.Path
		}
		delete(d.st.Claims, id)
		d.save(true)
	}
	taken := map[string]bool{}
	for other, h := range d.st.Claims {
		if other != id && h.live() {
			taken[h.Path] = true
		}
	}
	for _, p := range order {
		if taken[p] || d.st.Finishing[p].Helper != "" || !fits(p) {
			continue
		}
		d.st.Claims[id] = handout{Path: p, Seen: time.Now().Unix()}
		d.save(true)
		return p
	}
	return ""
}

// holds says whether p is the film handed to this helper, keeping its hand-out alive.
func (d *helperDesk) holds(id, p string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	h, ok := d.st.Claims[id]
	if p == "" || !ok || h.Path != p {
		return false
	}
	h.Seen = time.Now().Unix()
	d.st.Claims[id] = h
	d.save(false)
	return true
}

// release lets a film go from a helper.
func (d *helperDesk) release(id string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, ok := d.st.Claims[id]; ok {
		delete(d.st.Claims, id)
		d.save(true)
	}
}

// finishing: a helper's picture of p came back whole; the NAS now adds the sound, and the helper is free.
func (d *helperDesk) finishing(id, p, device string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.st.Claims, id)
	d.st.Finishing[p] = finishing{Helper: id, Device: device, Since: time.Now().Unix()}
	d.save(true)
}

// finished: p is done with (converted, or given up on).
func (d *helperDesk) finished(p string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.st.Finishing, p)
	d.save(true)
}

// unfinished is the films the NAS was finishing, to finish again after a restart.
func (d *helperDesk) unfinished() map[string]finishing {
	d.mu.Lock()
	defer d.mu.Unlock()
	return maps.Clone(d.st.Finishing)
}

// on is which helper has p ("" for none), and whether the NAS is finishing it.
func (d *helperDesk) on(p string) (helper string, finishingIt bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if f, ok := d.st.Finishing[p]; ok {
		return f.Helper, true
	}
	for id, h := range d.st.Claims {
		if h.Path == p && h.live() {
			return id, false
		}
	}
	return "", false
}

// moved follows files moving: a film handed out or being finished keeps its hand-out under its new name; one gone
// is let go.
func (d *helperDesk) moved(ms []move) {
	d.mu.Lock()
	defer d.mu.Unlock()
	changed := followMoves(d.st.Finishing, ms)
	for id, h := range d.st.Claims {
		m := map[string]bool{h.Path: true}
		if followMoves(m, ms) {
			changed = true
			delete(d.st.Claims, id)
			for np := range m {
				h.Path = np
				d.st.Claims[id] = h
			}
		}
	}
	if changed {
		d.save(true)
	}
}

// nasConverting says whether the NAS itself is converting a film now (repackaging one, or adding the sound to a
// helper's picture): work a restart would start again from the beginning. Asked by the updater, in its own process.
// Films with helpers don't count: their hand-outs are kept, and they carry on.
func nasConverting(state string) bool {
	if b, err := os.ReadFile(filepath.Join(state, everywhereNowFile)); err == nil && len(strings.TrimSpace(string(b))) > 0 {
		return true
	}
	st, _ := Doc[deskState]{Path: filepath.Join(state, handoutsFile)}.Load()
	return len(st.Finishing) > 0
}

// macNow is what a helper is doing with a film: downloading, converting or uploading (the NAS then finishing it),
// how far, and whether it has stopped for a while.
type macNow struct {
	Progress
	At int64 `json:"at"`
}

// macQueue is the library's videos that need re-encoding (needsOf: an older Chromecast can't show their picture),
// films before episodes; only those whose format is known (the rest are read in the background as the library is
// listed). One waiting for the Pi's repackaging, or being repackaged, waits for that first: never both at once.
//
// In the order people arranged (the Queue screen); held ones only when all is asked for (the screen shows them).
func (s *server) macQueue(all bool) []string {
	plan, _ := convPlanDoc(s.cfg.state).Load()
	skip := s.macSkipped()
	pi := s.queued()
	nightly := s.nightlyOn()
	now := ""
	var n convNow
	if ReadJSONFile(filepath.Join(s.cfg.state, everywhereNowFile), &n) {
		now = n.Path
	}
	var films, episodes []string
	for _, it := range s.library() {
		kind := Kind(it.Path)
		if it.Kind != "video" || kind == "" || skip[it.Path] != "" || IsSample(it.Name, it.Size) {
			continue
		}
		if it.Path == now || pi[it.Path].runs(nightly) || (!all && plan.held(it.Path)) {
			continue
		}
		st, err := s.root.Stat(it.Path)
		if err != nil {
			continue
		}
		if f, known := s.knownFormat(it.Path, st); !known || needsOf(f.plays()) != needReencoding {
			continue
		}
		if kind == "movie" {
			films = append(films, it.Path)
		} else {
			episodes = append(episodes, it.Path)
		}
	}
	slices.Sort(films)
	slices.Sort(episodes)
	return plan.arranged(append(films, episodes...))
}

func (s *server) macSkipped() map[string]string {
	out := map[string]string{}
	if b, err := os.ReadFile(filepath.Join(s.cfg.state, macSkipFile)); err == nil {
		_ = json.Unmarshal(b, &out)
	}
	return out
}

// helperPortOnce starts the helpers' port at most once: at start when there's a helper, or when the first phone is
// lent.
var helperPortOnce sync.Once

func (s *server) listenHelpers(ctx context.Context) {
	srv := &http.Server{Addr: macAddr, Handler: s.macHandler(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 16 << 10}
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()
	log.Printf("[helper] helpers' port on %s", macAddr)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Printf("[helper] helpers' port: %v", err)
	}
}

// macHandler is the helpers' requests, each needing a key. The Mac's are under /mac/, the phones' under /helper/,
// the same but for what comes back: the Mac's whole copy, or a phone's picture.
func (s *server) macHandler() http.Handler {
	mux := http.NewServeMux()
	d := s.desk()
	handle := func(pattern string, fn helperFn) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			id := s.helperFor(r)
			if id == "" {
				log.Printf("[helper] %s from %s: wrong key", pattern, r.RemoteAddr)
				wrongKey()
				http.Error(w, "Not allowed", http.StatusForbidden)
				return
			}
			r = withNear(r, true) // on the home network
			sw := &statusWriter{ResponseWriter: w, code: http.StatusOK}
			err := fn(sw, r, d, id)
			var he httpError
			switch {
			case err == nil:
			case errors.As(err, &he):
				http.Error(sw, he.Msg, he.Code)
			default:
				log.Printf("[helper] %s %s failed: %v", id, pattern, err)
				http.Error(sw, "Something went wrong", http.StatusInternalServerError)
			}
			// Progress comes every few seconds and "nothing to do" every few minutes: those only when they fail.
			routine := strings.HasSuffix(pattern, "progress") || strings.HasSuffix(pattern, "here") || sw.code == http.StatusNoContent
			if !routine || sw.code >= 400 {
				log.Printf("[helper] %s %s %d in %v", id, pattern, sw.code, time.Since(start).Round(time.Millisecond))
			}
		})
	}
	for _, pre := range []string{"/mac/", "/helper/"} {
		handle("GET "+pre+"next", s.handleMacNext)
		handle("GET "+pre+"file", s.handleMacFile)
		handle("POST "+pre+"progress", s.handleMacProgress)
		handle("POST "+pre+"failed", s.handleMacFailed)
		handle("POST "+pre+"release", s.handleRelease)
	}
	handle("PUT /mac/result", s.handleMacResult)
	handle("PUT /helper/picture", s.handlePicture)
	handle("GET /helper/pieces", s.handlePieces)
	handle("GET /helper/piece", s.handlePiece)
	handle("GET /helper/here", func(w http.ResponseWriter, r *http.Request, d *helperDesk, id string) error {
		WriteJSON(w, map[string]any{"ok": true}) // a phone checking it's at home
		return nil
	})
	return mux
}

// helperFn answers a helper's request: id is which helper.
type helperFn func(w http.ResponseWriter, r *http.Request, d *helperDesk, id string) error

var wrongMu sync.Mutex

// wrongKey makes a wrong key wait its turn, so guessing stays slow even when guesses come all at once.
func wrongKey() {
	wrongMu.Lock()
	time.Sleep(time.Second)
	wrongMu.Unlock()
}

var (
	deskMu sync.Mutex
	desks  = map[*server]*helperDesk{}
)

// desk is the server's one helperDesk, which both ways in (the helpers' port, the tailnet) share.
func (s *server) desk() *helperDesk {
	deskMu.Lock()
	defer deskMu.Unlock()
	if desks[s] == nil {
		desks[s] = newDesk(s.cfg.state)
	}
	return desks[s]
}

type nearKey struct{}

func withNear(r *http.Request, near bool) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), nearKey{}, near))
}

// isNear says whether a helper's request comes from the home network.
func isNear(r *http.Request) bool {
	n, _ := r.Context().Value(nearKey{}).(bool)
	return n
}

// helperFor is which helper a request's key is (macID, or a phone's id), or "" for none. Keys are read each time, so
// one can be taken back without a restart, and compared in constant time.
func (s *server) helperFor(r *http.Request) string {
	got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || len(got) < 32 {
		return ""
	}
	if want, err := os.ReadFile(filepath.Join(s.cfg.state, macTokenFile)); err == nil {
		key := strings.TrimSpace(string(want))
		if len(key) >= 32 && subtle.ConstantTimeCompare([]byte(got), []byte(key)) == 1 {
			return macID
		}
	}
	h := keyHash(got)
	var me *lent
	all := s.lentDevices()
	for i, l := range all {
		if subtle.ConstantTimeCompare([]byte(h), []byte(l.Key)) == 1 {
			me = &all[i]
		}
	}
	if me == nil {
		return ""
	}
	return me.ID
}

// collapseLent merges devices lent more than once before joining knew them again (one person's, same name, not told
// apart by install ids): the
// newest record stays, with their films counted together. A phone holding an older key is refused once, forgets it,
// and joins again into the record that stayed.
func (s *server) collapseLent() {
	_ = lentDoc(s.cfg.state).Update(func(all *[]lent) error {
		var keep []lent
		for _, l := range *all {
			i := slices.IndexFunc(keep, func(x lent) bool {
				return x.Who == l.Who && x.Device == l.Device && (x.Install == "" || l.Install == "" || x.Install == l.Install)
			})
			if i < 0 {
				keep = append(keep, l)
				continue
			}
			k := &keep[i]
			done, seen := k.Done+l.Done, max(k.Seen, l.Seen)
			if l.Added > k.Added {
				*k = l
			}
			k.Done, k.Seen = done, seen
			log.Printf("[helper] %s was lent more than once: kept once", l.Device)
		}
		*all = keep
		return nil
	})
}

// deviceName is what a helper is called on a film's page.
func (s *server) deviceName(id string) string {
	if id == macID {
		return "Mac"
	}
	for _, l := range s.lentDevices() {
		if l.ID == id {
			return l.Device
		}
	}
	return "a phone"
}

// The film handed out: the one this helper already has, while it keeps in touch; else the first waiting that no
// other helper has.
func (s *server) handleMacNext(w http.ResponseWriter, r *http.Request, d *helperDesk, id string) error {
	q := s.macQueue(false)
	room, _ := strconv.ParseInt(r.URL.Query().Get("room"), 10, 64) // a device's free space; not said: any
	// How fast a phone fetches, converts and sends, and how long it has: a film it can't finish isn't given.
	num := func(k string) float64 { v, _ := strconv.ParseFloat(r.URL.Query().Get(k), 64); return v }
	pace := pace{down: num("down"), up: num("up"), conv: num("conv"), budget: num("budget")}
	tenBit := r.URL.Query().Get("ten") != "0" // older phones say they can't decode 10-bit pictures
	blocked, _ := strconv.ParseInt(r.URL.Query().Get("blocked"), 10, 64)
	// A device that converts in pieces needs room for about one piece (not the whole film), and has no time budget:
	// stopping loses at most the piece it was on.
	inPieces := r.URL.Query().Get("pieces") == "1"
	if inPieces {
		pace.budget = 0
	}
	// Why films were passed over, counted, so a device that's never given one says why.
	var noRoom, noTen, noTime int
	p := d.pick(id, q, s.forHelper(q, id == macID || isNear(r)), func(p string) bool {
		st, err := s.root.Stat(p)
		if err != nil {
			return false
		}
		if need := 3 * st.Size(); room > 0 && (inPieces && 3*maxPieceBytes > room || !inPieces && need > room) { // the film (or a piece), the picture and the copy
			noRoom++
			return false
		}
		if f, _ := s.knownFormat(p, st); !tenBit && strings.Contains(f.Profile, "10") {
			noTen++
			return false
		}
		if !s.inTime(r.Context(), p, pace) {
			noTime++
			return false
		}
		return true
	})
	why := ""
	if p == "" {
		switch {
		case len(q) == 0:
			why = "nothing to convert"
		case noRoom >= noTen && noRoom >= noTime && noRoom > 0:
			why = "not enough free space"
		case noTime >= noTen && noTime > 0:
			why = "too long to finish on battery"
		case noTen > 0:
			why = "can't read 10-bit films"
		default:
			why = "others are converting the rest"
		}
	}
	// Every ask is noted: when, and why nothing was given (at most every 5 minutes, unless the answer changed).
	_ = lentDoc(s.cfg.state).Update(func(l *[]lent) error {
		for i := range *l {
			x := &(*l)[i]
			if x.ID != id || (time.Since(time.Unix(x.Seen, 0)) < 5*time.Minute && x.Why == why && (blocked == 0 || x.Blocked == blocked)) {
				continue
			}
			if why != x.Why && why != "" {
				log.Printf("[helper] %s got nothing: %s", x.Device, why)
			}
			if blocked > x.Blocked {
				log.Printf("[helper] %s: Android kept V-alt from starting in the background", x.Device)
				x.Blocked = blocked
			}
			x.Seen, x.Why = time.Now().Unix(), why
		}
		return nil
	})
	if p == "" {
		w.Header().Set("X-Why", why)
		w.WriteHeader(http.StatusNoContent)
		return nil
	}
	src := filepath.Join(s.cfg.root, p)
	st, err := os.Stat(src)
	if err != nil {
		d.release(id)
		return httpError{Code: http.StatusConflict, Msg: "That film isn't there any more."}
	}
	job := HelperJob{Path: p, Size: st.Size(), MTime: st.ModTime().Unix(), Left: len(q) - 1, Lang: preferredLang(), Pieces: inPieces}
	if id != macID {
		// A phone has no ffprobe: the NAS says how long the film is and how dense to make its picture.
		p, err := probe(r.Context(), src)
		if err != nil {
			return errRewriteUnreadable
		}
		job.Seconds, job.Rate, job.Height = p.Seconds(), PictureRate(p), height(p)
	}
	WriteJSON(w, job)
	return nil
}

// forHelper orders the queue for a helper: biggest first at home, smallest first far away, where each film comes
// and goes over the internet.
func (s *server) forHelper(q []string, near bool) []string {
	size := map[string]int64{}
	for _, p := range q {
		if st, err := s.root.Stat(p); err == nil {
			size[p] = st.Size()
		}
	}
	out := slices.Clone(q)
	slices.SortStableFunc(out, func(a, b string) int {
		if near {
			return cmp.Compare(size[b], size[a])
		}
		return cmp.Compare(size[a], size[b])
	})
	// Ones people placed on the Queue screen go in their order, before the rest.
	plan, _ := convPlanDoc(s.cfg.state).Load()
	return plan.arranged(out)
}

// pace is how fast a device works, as it measured itself, and how long it may take (budget, seconds; 0: no limit):
// a phone on battery takes only a film it can finish in its budget.
type pace struct {
	down, up float64 // bytes a second, fetching and sending back
	conv     float64 // seconds of a 1080p film converted in a second
	budget   float64
}

// estimate is how long a device takes for a film, start to end, in seconds: fetching it, converting its picture (in
// proportion to its pixels), and sending the picture back.
func (pc pace) estimate(size int64, seconds float64, height, rate int) float64 {
	pixels := 1.0
	if height > 0 {
		pixels = float64(height*height) / (1080 * 1080)
	}
	picture := float64(rate) / 8 * seconds
	return float64(size)/pc.down + seconds*pixels/pc.conv + picture/pc.up
}

func height(p Probe) int {
	for _, st := range p.Streams {
		if st.CodecType == "video" {
			return st.Height
		}
	}
	return 0
}

// probed keeps what ffprobe read of the films a device's budget is weighed against, so each is read once.
var (
	probedMu sync.Mutex
	probed   = map[string]Probe{}
)

// inTime says whether a device can finish a film within its budget (always, without one).
func (s *server) inTime(ctx context.Context, p string, pc pace) bool {
	if pc.budget <= 0 || pc.down <= 0 || pc.up <= 0 || pc.conv <= 0 {
		return true
	}
	st, err := s.root.Stat(p)
	if err != nil {
		return false
	}
	key := fmt.Sprintf("%s|%d|%d", p, st.Size(), st.ModTime().Unix())
	probedMu.Lock()
	pr, ok := probed[key]
	probedMu.Unlock()
	if !ok {
		if pr, err = probe(ctx, filepath.Join(s.cfg.root, p)); err != nil {
			return false
		}
		probedMu.Lock()
		probed[key] = pr
		probedMu.Unlock()
	}
	return pc.estimate(st.Size(), pr.Seconds(), height(pr), PictureRate(pr)) <= pc.budget
}

func (s *server) handleMacFile(w http.ResponseWriter, r *http.Request, d *helperDesk, id string) error {
	p := r.URL.Query().Get("path")
	if !d.holds(id, p) {
		return httpError{Code: http.StatusForbidden, Msg: "That isn't the film handed out."}
	}
	if err := serveFile(w, r, s.root, p, ForCopy); err != nil {
		return httpError{Code: http.StatusNotFound, Msg: "That film isn't there any more."}
	}
	return nil
}

func (s *server) handleMacProgress(w http.ResponseWriter, r *http.Request, d *helperDesk, id string) error {
	var req macNow
	if err := ReadJSONUpTo(r, &req, 4<<10); err != nil {
		return err
	}
	if !d.holds(id, req.Path) {
		return httpError{Code: http.StatusForbidden, Msg: "That isn't the film handed out."}
	}
	if !slices.Contains([]string{"downloading", "converting", "uploading"}, req.Stage) {
		return httpError{Code: http.StatusBadRequest, Msg: "Bad stage."}
	}
	req.Done = min(max(req.Done, 0), 1)
	if len(req.Why) > 40 {
		req.Why = req.Why[:40]
	}
	req.Device = s.deviceName(id)
	s.setHelperNow(id, &req)
	WriteJSON(w, map[string]any{"ok": true})
	return nil
}

// setHelperNow keeps what a helper is doing (nil: nothing) for the films' pages.
func (s *server) setHelperNow(id string, now *macNow) {
	_ = Doc[map[string]macNow]{Path: filepath.Join(s.cfg.state, helpersNowFile), Perm: 0o644}.Update(func(m *map[string]macNow) error {
		if *m == nil {
			*m = map[string]macNow{}
		}
		for k, v := range *m {
			if time.Since(time.Unix(v.At, 0)) > macStatusLife {
				delete(*m, k)
			}
		}
		if now == nil {
			delete(*m, id)
		} else {
			now.At = time.Now().Unix()
			(*m)[id] = *now
		}
		return nil
	})
}

// The Mac's converted copy: written beside the film, checked (one picture an older Chromecast shows, at most 1080p,
// as long as the film, with its sound), and put in the film's place.
func (s *server) handleMacResult(w http.ResponseWriter, r *http.Request, d *helperDesk, id string) error {
	p := r.URL.Query().Get("path")
	if !d.holds(id, p) {
		return httpError{Code: http.StatusForbidden, Msg: "That isn't the film handed out."}
	}
	// Room for the copy as said, or, when it isn't said, for one as big as the film.
	rw, err := s.startRewrite(r.Context(), p, macPart, r.ContentLength)
	if err != nil {
		return err
	}
	defer rw.Close()
	out, err := os.OpenFile(rw.tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	n, err := io.Copy(out, r.Body)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil || r.ContentLength > 0 && n != r.ContentLength {
		log.Printf("[helper] %s: copy of %s arrived short: %s of %s (%v)", id, p, HumanBytes(n), HumanBytes(r.ContentLength), err)
		return httpError{Code: http.StatusBadRequest, Msg: "The copy didn't arrive whole."}
	}
	if why := rw.check(r.Context(), func(before, after Probe) string { return macCheck(r.Context(), rw.tmp, before, after) }); why != "" {
		log.Printf("[helper] helper %s: copy of %s refused: %s", id, p, why)
		return httpError{Code: http.StatusUnprocessableEntity, Msg: why}
	}
	np, err := rw.replaceAsMP4(0)
	if err != nil {
		return err
	}
	d.release(id)
	s.setHelperNow(id, nil)
	log.Printf("[helper] plays on older Chromecast devices now (converted on the %s): %s", s.deviceName(id), np)
	WriteJSON(w, map[string]any{"ok": true, "path": np})
	return nil
}

// macCheck says what's wrong with a converted copy, or "": it must be the same film, no bigger than 1080p, and one an
// older Chromecast plays.
func macCheck(ctx context.Context, tmp string, before, after Probe) string {
	if why := SameFilm(before, after, -1); why != "" {
		return why
	}
	f := readFormat(ctx, tmp)
	if ok, _, why := ForCast(f.plays()); !ok {
		return "An older Chromecast couldn't play the copy: " + why
	}
	return ""
}

// A phone's picture, sent in pieces so a dropped connection costs only the piece: each PUT carries where it starts
// (at) and the whole picture's size (size); one that doesn't start where the picture has got to is refused with how
// much the NAS has (have), to carry on from. Once it's all there it's checked, and the phone is done: the NAS adds
// the film's sound and subtitles to it, checks the whole, and puts it in the film's place.
func (s *server) handlePicture(w http.ResponseWriter, r *http.Request, d *helperDesk, id string) error {
	q := r.URL.Query()
	p := q.Get("path")
	if !d.holds(id, p) {
		return httpError{Code: http.StatusForbidden, Msg: "That isn't the film handed out."}
	}
	at, err1 := strconv.ParseInt(q.Get("at"), 10, 64)
	size, err2 := strconv.ParseInt(q.Get("size"), 10, 64)
	if err1 != nil || err2 != nil || at < 0 || size <= 0 || at > size {
		return httpError{Code: http.StatusBadRequest, Msg: "Say where the piece starts and how big the picture is."}
	}
	src := filepath.Join(s.cfg.root, p)
	info, err := os.Stat(src)
	if err != nil {
		return errRewriteGone
	}
	if q.Has("piece") {
		return s.pictureOfPiece(w, r, d, id, p, src, q.Get("piece"), at, size)
	}
	pic := rewriteTemp(src, phonePart)
	have := int64(0)
	if st, err := os.Stat(pic); err == nil && at > 0 {
		have = st.Size()
	}
	if at != have {
		WriteJSONStatus(w, http.StatusConflict, map[string]any{"error": "Carry on from where the NAS has got to.", "have": have})
		return nil
	}
	// Room for the picture, and then the finished film beside it.
	if at == 0 && !roomFor(filepath.Dir(src), 2*size+info.Size()/4) {
		return errNoRoom
	}
	flags := os.O_CREATE | os.O_WRONLY | os.O_APPEND
	if at == 0 {
		flags |= os.O_TRUNC
	}
	out, err := os.OpenFile(pic, flags, 0o644)
	if err != nil {
		return err
	}
	n, err := io.Copy(out, http.MaxBytesReader(w, r.Body, min(maxPiece, size-at)))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	have = at + n
	if err != nil {
		// Kept as far as it got: the phone carries on from there.
		WriteJSONStatus(w, http.StatusConflict, map[string]any{"error": "The piece didn't arrive whole.", "have": have})
		return nil
	}
	if have < size {
		WriteJSON(w, map[string]any{"have": have})
		return nil
	}
	before, err := probe(r.Context(), src)
	if err != nil {
		return errRewriteUnreadable
	}
	// The picture must be one video as long as the film, that an older Chromecast plays once the sound is added.
	why := ""
	if after, err := probe(r.Context(), pic); err != nil {
		why = "The picture couldn't be read."
	} else if after.Count("video") != 1 || !CloseTo(after.Format.Duration, before.Seconds()) {
		why = "The picture isn't as long as the film."
	} else {
		f := readFormat(r.Context(), pic)
		f.Audio, f.Container = "aac", "mp4"
		if ok, _, castWhy := ForCast(f.plays()); !ok {
			why = "An older Chromecast couldn't play the picture: " + castWhy
		}
	}
	if why != "" {
		_ = os.Remove(pic)
		log.Printf("[helper] helper %s: picture of %s refused: %s", id, p, why)
		return httpError{Code: http.StatusUnprocessableEntity, Msg: why}
	}
	s.finishInBackground(d, id, p, pic, s.deviceName(id))
	WriteJSON(w, map[string]any{"have": have, "done": true})
	return nil
}

// finishInBackground adds the sound to a helper's picture of p while the NAS carries on, as finishPicture, and keeps
// the desk told: a picture back from a phone, or one left half-finished by a restart (resumeFinishing).
func (s *server) finishInBackground(d *helperDesk, id, p, pic, device string) {
	d.finishing(id, p, device)
	s.setHelperNow(id, &macNow{Progress: Progress{Path: p, Stage: "finishing", Done: 0, Device: device}})
	go func() {
		ctx := s.life
		if ctx == nil {
			ctx = context.Background()
		}
		// Never under someone watching it: the film's file is replaced once nobody has had it open for a while.
		for told := false; filmInUse(s.cfg.state, p); told = true {
			if !told {
				log.Printf("[helper] %s is being watched: finished once nobody has had it open for %v", p, filmInUseFor)
			}
			select {
			case <-ctx.Done():
			case <-time.After(time.Minute):
			}
			if ctx.Err() != nil {
				log.Printf("[helper] finishing %s waits for the restart", p)
				return
			}
		}
		np, err := s.finishPicture(ctx, p, pic, func(f float64) {
			s.setHelperNow(id, &macNow{Progress: Progress{Path: p, Stage: "finishing", Done: f, Device: device}})
		})
		if ctx.Err() != nil {
			// V-alt is stopping: the picture and the hand-out stay, and it's finished again once V-alt is back.
			log.Printf("[helper] finishing %s stopped with V-alt: finished again after the restart", p)
			return
		}
		_ = os.Remove(pic)
		if err == nil {
			_ = os.RemoveAll(piecesDir(filepath.Join(s.cfg.root, p)))
		}
		d.finished(p)
		s.setHelperNow(id, nil)
		if err != nil {
			s.skipFilm(p, err.Error())
			log.Printf("[helper] helper %s: finishing %s: %v", id, p, err)
			return
		}
		_ = lentDoc(s.cfg.state).Update(func(l *[]lent) error {
			for i := range *l {
				if (*l)[i].ID == id {
					(*l)[i].Done++
				}
			}
			return nil
		})
		log.Printf("[helper] plays on older Chromecast devices now (converted on %s): %s", device, np)
	}()
}

// resumeFinishing finishes again the films whose sound the NAS was adding when V-alt stopped, from their pictures;
// one whose picture is gone is let go, to be handed out again.
func (s *server) resumeFinishing() {
	d := s.desk()
	for p, f := range d.unfinished() {
		pic := rewriteTemp(filepath.Join(s.cfg.root, p), phonePart)
		if _, err := os.Stat(pic); err != nil {
			log.Printf("[helper] %s was being finished, but its picture is gone: handed out again", p)
			d.finished(p)
			continue
		}
		log.Printf("[helper] finishing %s again after the restart", p)
		s.finishInBackground(d, f.Helper, p, pic, f.Device)
	}
}

// finishPicture puts a film's sound and subtitles with a picture made for it, checks the whole, and puts it in the
// film's place, the original going to the Trash. It says where the film is now.
func (s *server) finishPicture(ctx context.Context, p, pic string, progress func(float64)) (string, error) {
	rw, err := s.startRewrite(ctx, p, phoneDone, 0)
	if err != nil {
		return "", err
	}
	defer rw.Close()
	args := []string{"-nostdin", "-v", "error", "-progress", "pipe:1", "-i", pic, "-i", rw.src, "-map", "0:v:0", "-c:v", "copy"}
	tracks, sounds := SoundAndSubtitlesOf(1, rw.before.Streams, preferredSound, true)
	args = append(append(args, tracks...), "-map_metadata", "1", "-movflags", "+faststart", "-f", "mp4", "-y", rw.tmp)
	total := rw.before.Seconds()
	err = rw.ffmpeg(ctx, args, ffmpegRun{line: func(l string) {
		if v, ok := strings.CutPrefix(l, "out_time_us="); ok && total > 0 {
			var us float64
			if _, err := fmt.Sscan(v, &us); err == nil {
				progress(min(0.99, us/1e6/total))
			}
		}
	}})
	if err != nil {
		return "", fmt.Errorf("adding the sound: %w", err)
	}
	if why := rw.check(ctx, func(before, after Probe) string {
		if why := SameFilm(before, after, sounds); why != "" {
			return why
		}
		return macCheck(ctx, rw.tmp, before, after)
	}); why != "" {
		return "", errors.New(why)
	}
	return rw.replaceAsMP4(0)
}

// skipFilm keeps a film from being handed out again, with why.
func (s *server) skipFilm(p, why string) {
	if len(why) > 200 {
		why = why[:200]
	}
	skip := s.macSkipped()
	skip[p] = why + " (" + time.Now().Format("2 Jan") + ")"
	_ = os.RemoveAll(piecesDir(filepath.Join(s.cfg.root, p)))
	_ = WriteJSONFile(filepath.Join(s.cfg.state, macSkipFile), skip, 0o644)
}

// A helper lets a film go, unconverted but not for good (it had to stop): it can be handed out again.
func (s *server) handleRelease(w http.ResponseWriter, r *http.Request, d *helperDesk, id string) error {
	var req Failed
	if err := ReadJSONUpTo(r, &req, 4<<10); err != nil {
		return err
	}
	if d.holds(id, req.Path) {
		d.release(id)
		s.setHelperNow(id, nil)
	}
	WriteJSON(w, map[string]any{"ok": true})
	return nil
}

// A helper couldn't convert a film: it isn't handed out again (it's in mac-skip.json with why).
func (s *server) handleMacFailed(w http.ResponseWriter, r *http.Request, d *helperDesk, id string) error {
	var req Failed
	if err := ReadJSONUpTo(r, &req, 4<<10); err != nil {
		return err
	}
	if !d.holds(id, req.Path) {
		return httpError{Code: http.StatusForbidden, Msg: "That isn't the film handed out."}
	}
	s.skipFilm(req.Path, req.Why)
	d.release(id)
	s.setHelperNow(id, nil)
	log.Printf("[helper] %s couldn't convert %s: %s", s.deviceName(id), req.Path, req.Why)
	WriteJSON(w, map[string]any{"ok": true})
	return nil
}

// lanURL is where the helpers' port is on the home network: the NAS's own home address (never the tailnet's).
func lanURL() string {
	_, port, err := net.SplitHostPort(macAddr)
	if err != nil {
		return ""
	}
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok {
			if ip := n.IP.To4(); ip != nil && ip.IsPrivate() {
				return "http://" + net.JoinHostPort(ip.String(), port) + "/"
			}
		}
	}
	return ""
}

// who is who's asking: a person let in (their id), or the owner (ownerID). Everything kept per person (links,
// lists, lent devices, shares) is kept under it.
func who(r *http.Request) string {
	if m, ok := sharer(r); ok {
		return m.ID
	}
	return ownerID
}

// handleHelpers is the asker's lent devices, and for the owner everyone's (names and counts only).
func (s *server) handleHelpers(w http.ResponseWriter, r *http.Request) error {
	me := who(r)
	mine, all := []map[string]any{}, []map[string]any{}
	names := shareNames(loadUsers(s.cfg.state))
	var now map[string]macNow
	_ = ReadJSONFile(filepath.Join(s.cfg.state, helpersNowFile), &now)
	for _, l := range s.lentDevices() {
		row := map[string]any{"id": l.ID, "device": l.Device, "done": l.Done, "seen": l.Seen, "who": names[l.Who], "why": l.Why, "blocked": l.Blocked}
		// What it's doing now (no film's name: only how far), and which piece, for one converting in pieces.
		if n, ok := now[l.ID]; ok && time.Since(time.Unix(n.At, 0)) <= macStatusLife {
			st := map[string]any{"stage": n.Stage, "done": n.Done, "paused": n.Paused, "why": n.Why}
			if list, back, _ := piecesOf(filepath.Join(s.cfg.root, n.Path)); len(list) > 0 {
				st["piece"], st["pieces"] = min(len(back)+1, len(list)), len(list)
			}
			row["now"] = st
		}
		if l.Who == me {
			mine = append(mine, row)
		}
		if me == ownerID {
			all = append(all, row)
		}
	}
	out := map[string]any{"mine": mine, "lan": lanURL()}
	if me == ownerID {
		out["all"] = all
	}
	WriteJSON(w, out)
	return nil
}

// handleHelperJoin lends a device to the NAS: it gets its key, once, and where to find the NAS at home.
func (s *server) handleHelperJoin(w http.ResponseWriter, r *http.Request) error {
	var req struct{ Device, Install string }
	if err := ReadJSONUpTo(r, &req, 4<<10); err != nil {
		return err
	}
	req.Device = strings.TrimSpace(req.Device)
	if req.Device == "" || len(req.Device) > 60 {
		return httpError{Code: http.StatusBadRequest, Msg: "Name the device."}
	}
	lan := lanURL() // "" if the NAS has no home address: the phone then always goes over the tailnet
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return err
	}
	key := hex.EncodeToString(b)
	idb := make([]byte, 6)
	_, _ = rand.Read(idb)
	if len(req.Install) > 64 {
		req.Install = req.Install[:64]
	}
	l := lent{ID: hex.EncodeToString(idb), Key: keyHash(key), Who: who(r), Device: req.Device, Install: req.Install, Added: time.Now().Unix()}
	again := false
	err := lentDoc(s.cfg.state).Update(func(all *[]lent) error {
		// The same device joining again (it lost its key, or the app was put on afresh) keeps its record, with a new
		// key: one record a device, whatever happens. Known by its install id, or for older apps by its name.
		same := func(x lent) bool {
			if x.Who != l.Who {
				return false
			}
			if l.Install != "" && x.Install != "" {
				return x.Install == l.Install
			}
			return x.Device == l.Device
		}
		if i := slices.IndexFunc(*all, same); i >= 0 {
			x := &(*all)[i]
			l.ID, l.Done, l.Seen, l.Added = x.ID, x.Done, x.Seen, x.Added
			*x = l
			again = true
			return nil
		}
		n := 0
		for _, x := range *all {
			if x.Who == l.Who {
				n++
			}
		}
		if n >= maxLent {
			return httpError{Code: http.StatusConflict, Msg: "That's as many devices as one person can lend."}
		}
		*all = append(*all, l)
		return nil
	})
	if err != nil {
		return err
	}
	if s.life != nil {
		helperPortOnce.Do(func() { go s.listenHelpers(s.life) })
	}
	if again {
		log.Printf("[helper] %s joined again: same record, new key", l.Device)
	} else {
		log.Printf("[helper] a device was lent to the NAS: %s", l.Device)
	}
	WriteJSON(w, map[string]any{"id": l.ID, "key": key, "lan": lan})
	return nil
}

// handleHelperLeave takes a device back (a lost or replaced phone): the owner's to do, as lending comes with having
// the library.
func (s *server) handleHelperLeave(w http.ResponseWriter, r *http.Request) error {
	var req struct{ ID string }
	if err := ReadJSONUpTo(r, &req, 4<<10); err != nil {
		return err
	}
	if who(r) != ownerID {
		return httpError{Code: http.StatusForbidden, Msg: "Only the NAS owner can take a device back."}
	}
	err := lentDoc(s.cfg.state).Update(func(all *[]lent) error {
		*all = slices.DeleteFunc(*all, func(l lent) bool { return l.ID == req.ID })
		return nil
	})
	if err != nil {
		return err
	}
	WriteJSON(w, map[string]any{"ok": true})
	return nil
}

// This part (macjob) is what V-alt and a helper (the Mac, or a phone lent to it) say to each other, over the helper's keyed port on the home
// network: the Mac asks for a film (GET /mac/next), fetches it (GET /mac/file), reports how it's going
// (POST /mac/progress), and sends the result back (PUT /mac/result) or says it gave up (POST /mac/failed).
// Both sides use these types, so they can't drift apart.
// HelperJob is the answer to GET /mac/next: the film to convert.
type HelperJob struct {
	Path  string `json:"path"`
	Size  int64  `json:"size"`
	MTime int64  `json:"mtime"`
	Left  int    `json:"left"` // how many more are waiting after this one
	Lang  string `json:"lang"` // the language wanted first: its sound track goes first (older NASes don't say: English)
	// For a phone, which converts only the picture (the NAS adds the sound and subtitles): how long the film is, and
	// the picture's bitrate in bits a second.
	Seconds float64 `json:"seconds,omitempty"`
	Rate    int     `json:"rate,omitempty"`
	Height  int     `json:"height,omitempty"` // the picture's height: converting takes longer the bigger it is
	// Pieces: the device converts the film a piece at a time (GET pieces, GET piece, PUT picture with piece=i).
	Pieces bool `json:"pieces,omitempty"`
}

// Progress is POST /mac/progress: how far the Mac has got with a film.
type Progress struct {
	Path   string  `json:"path"`
	Stage  string  `json:"stage"`
	Done   float64 `json:"done"` // 0 to 1
	Paused bool    `json:"paused,omitempty"`
	Why    string  `json:"why,omitempty"`    // why it's paused: "on battery", "Mac in use"
	Device string  `json:"device,omitempty"` // which device: set by the NAS, from its key
}

// Failed is POST /mac/failed: the Mac gave up on a film.
type Failed struct {
	Path string `json:"path"`
	Why  string `json:"why"`
}

// ---- Converting in pieces ----
// A device converts a film a piece at a time: the NAS cuts the film's picture into pieces of a few minutes (copied,
// not re-encoded, so cheap on the Pi), the device fetches one, converts it, sends it back, and takes the next. A stop
// (unplugged, Wi-Fi gone, the TV switched on) loses at most the piece it was on: the pieces already back stay on the
// NAS, and whoever takes the film next carries on from there. Once every piece is back, the NAS joins them and adds
// the sound, as for a whole picture (finishInBackground).

const (
	maxPieceBytes = 120 << 20 // a piece is cut so it's at most about this big: what a device needs room for
	pieceList     = "list.csv"
	pieceCut      = "cut.done"
)

// piecesDir is where a film's pieces are kept, beside it, hidden: s0001.mkv as cut, o0001.mp4 as converted (and
// o0001.ok once it's whole and checked).
func piecesDir(src string) string { return rewriteTemp(src, ".pieces") }

// How long a piece is: at most five minutes, at least one (tests make them shorter).
var pieceLeast, pieceMost = 60.0, 300.0

var (
	cuttingMu sync.Mutex
	cutting   = map[string]bool{}
	cutFailed = map[string]time.Time{} // a film that couldn't be cut: not tried again for cutRetry, so it can't loop
)

const cutRetry = 6 * time.Hour

type piece struct {
	I     int     `json:"i"`
	Start float64 `json:"start"`
	End   float64 `json:"end"`
}

// cutPieces starts cutting a film's picture into pieces, once, in the background, pausing whenever the Pi is wanted
// (watchMux). The list grows as each piece is cut, so a device can start on the first while the rest are cut.
func (s *server) cutPieces(p, src string) error {
	dir := piecesDir(src)
	if _, err := os.Stat(filepath.Join(dir, pieceCut)); err == nil {
		return nil
	}
	cuttingMu.Lock()
	defer cuttingMu.Unlock()
	if cutting[p] {
		return nil
	}
	if at, ok := cutFailed[p]; ok && time.Since(at) < cutRetry {
		return errRewriteUnreadable
	}
	st, err := os.Stat(src)
	if err != nil {
		return errRewriteGone
	}
	if !roomFor(filepath.Dir(src), st.Size()) {
		return errNoRoom
	}
	pr, err := probe(context.Background(), src)
	if err != nil || pr.Seconds() <= 0 {
		return errRewriteUnreadable
	}
	// Each piece about maxPieceBytes of this film, between one and five minutes.
	every := min(pieceMost, max(pieceLeast, float64(maxPieceBytes)/(float64(st.Size())/pr.Seconds())))
	_ = os.RemoveAll(dir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	cutting[p] = true
	go func() {
		defer func() { cuttingMu.Lock(); delete(cutting, p); cuttingMu.Unlock() }()
		ctx := s.life
		if ctx == nil {
			ctx = context.Background()
		}
		// +genpts: old AVIs (XviD) carry frames without timestamps, which the MKV pieces can't take.
		args := Command(Background, "ffmpeg", "-nostdin", "-v", "error", "-fflags", "+genpts", "-i", src, "-map", "0:v:0", "-c", "copy",
			"-f", "segment", "-segment_time", fmt.Sprintf("%.0f", every), "-reset_timestamps", "1",
			"-segment_list", filepath.Join(dir, pieceList), "-segment_list_type", "csv", filepath.Join(dir, "s%04d.mkv"))
		cmd := exec.CommandContext(ctx, args[0], args[1:]...)
		started := time.Now()
		if err := cmd.Start(); err != nil {
			log.Printf("[helper] cutting %s into pieces: %v", p, err)
			return
		}
		watch, done := context.WithCancel(ctx)
		go s.watchMux(watch, cmd.Process.Pid, src, func() { _ = cmd.Process.Kill() })
		err := cmd.Wait()
		done()
		if err != nil {
			_ = os.RemoveAll(dir)
			// Killed (paused for someone watching, or the NAS stopping): cut again next time. ffmpeg's own error: wait.
			if ctx.Err() != nil || cmd.ProcessState != nil && !cmd.ProcessState.Exited() {
				log.Printf("[helper] cutting %s into pieces stopped: %v (cut again next time it's handed out)", p, err)
				return
			}
			cuttingMu.Lock()
			cutFailed[p] = time.Now()
			cuttingMu.Unlock()
			log.Printf("[helper] cutting %s into pieces failed: %v (not tried again for %v)", p, err, cutRetry)
			return
		}
		cuttingMu.Lock()
		delete(cutFailed, p)
		cuttingMu.Unlock()
		_ = os.WriteFile(filepath.Join(dir, pieceCut), nil, 0o644)
		log.Printf("[helper] %s cut into %.0f-second pieces in %v", filepath.Base(src), every, time.Since(started).Round(time.Second))
	}()
	log.Printf("[helper] cutting %s into pieces of %.0f s", filepath.Base(src), every)
	return nil
}

// piecesOf reads a film's pieces as cut so far, which are back, and whether the cutting has finished.
func piecesOf(src string) (list []piece, have []int, cut bool) {
	dir := piecesDir(src)
	b, _ := os.ReadFile(filepath.Join(dir, pieceList))
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var name string
		var pc piece
		f := strings.Split(line, ",")
		if len(f) != 3 {
			continue
		}
		name = f[0]
		if _, err := fmt.Sscanf(name, "s%04d.mkv", &pc.I); err != nil {
			continue
		}
		pc.Start, _ = strconv.ParseFloat(f[1], 64)
		pc.End, _ = strconv.ParseFloat(f[2], 64)
		list = append(list, pc)
		if _, err := os.Stat(filepath.Join(dir, fmt.Sprintf("o%04d.ok", pc.I))); err == nil {
			have = append(have, pc.I)
		}
	}
	_, err := os.Stat(filepath.Join(dir, pieceCut))
	return list, have, err == nil
}

// GET pieces: the film's pieces cut so far, which are back, and whether all are cut (starting the cutting).
func (s *server) handlePieces(w http.ResponseWriter, r *http.Request, d *helperDesk, id string) error {
	p := r.URL.Query().Get("path")
	if !d.holds(id, p) {
		return httpError{Code: http.StatusForbidden, Msg: "That isn't the film handed out."}
	}
	src := filepath.Join(s.cfg.root, p)
	if err := s.cutPieces(p, src); err != nil {
		return err
	}
	list, have, cut := piecesOf(src)
	if list == nil {
		list = []piece{}
	}
	if have == nil {
		have = []int{}
	}
	WriteJSON(w, map[string]any{"pieces": list, "have": have, "cut": cut})
	return nil
}

// GET piece: one piece as cut (Range for carrying on).
func (s *server) handlePiece(w http.ResponseWriter, r *http.Request, d *helperDesk, id string) error {
	p := r.URL.Query().Get("path")
	if !d.holds(id, p) {
		return httpError{Code: http.StatusForbidden, Msg: "That isn't the film handed out."}
	}
	i, err := strconv.Atoi(r.URL.Query().Get("i"))
	if err != nil || i < 0 || i > 9999 {
		return httpError{Code: http.StatusBadRequest, Msg: "Which piece?"}
	}
	src := filepath.Join(s.cfg.root, p)
	list, _, _ := piecesOf(src)
	if !slices.ContainsFunc(list, func(pc piece) bool { return pc.I == i }) {
		return httpError{Code: http.StatusNotFound, Msg: "That piece isn't cut yet."}
	}
	f, err := os.Open(filepath.Join(piecesDir(src), fmt.Sprintf("s%04d.mkv", i)))
	if err != nil {
		return httpError{Code: http.StatusNotFound, Msg: "That piece is gone."}
	}
	defer f.Close()
	st, _ := f.Stat()
	w.Header().Set("Content-Type", "video/x-matroska")
	http.ServeContent(w, r, "", st.ModTime(), f)
	return nil
}

// pictureOfPiece takes a converted piece, in parts like a whole picture; whole, it's checked (one video, as long as
// the piece) and kept, the piece as cut is let go, and once every piece is back they're joined and finished.
func (s *server) pictureOfPiece(w http.ResponseWriter, r *http.Request, d *helperDesk, id, p, src, which string, at, size int64) error {
	i, err := strconv.Atoi(which)
	if err != nil || i < 0 || i > 9999 {
		return httpError{Code: http.StatusBadRequest, Msg: "Which piece?"}
	}
	list, _, cut := piecesOf(src)
	k := slices.IndexFunc(list, func(pc piece) bool { return pc.I == i })
	if k < 0 {
		return httpError{Code: http.StatusNotFound, Msg: "That piece isn't cut yet."}
	}
	dir := piecesDir(src)
	out := filepath.Join(dir, fmt.Sprintf("o%04d.mp4", i))
	have := int64(0)
	if st, err := os.Stat(out); err == nil && at > 0 {
		have = st.Size()
	}
	if at != have {
		WriteJSONStatus(w, http.StatusConflict, map[string]any{"error": "Carry on from where the NAS has got to.", "have": have})
		return nil
	}
	if at == 0 && !roomFor(dir, 2*size) {
		return errNoRoom
	}
	flags := os.O_CREATE | os.O_WRONLY | os.O_APPEND
	if at == 0 {
		flags |= os.O_TRUNC
	}
	f, err := os.OpenFile(out, flags, 0o644)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, http.MaxBytesReader(w, r.Body, min(maxPiece, size-at)))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	have = at + n
	if err != nil {
		WriteJSONStatus(w, http.StatusConflict, map[string]any{"error": "The piece didn't arrive whole.", "have": have})
		return nil
	}
	if have < size {
		WriteJSON(w, map[string]any{"have": have})
		return nil
	}
	pc := list[k]
	why := ""
	if after, err := probe(r.Context(), out); err != nil {
		why = "The piece couldn't be read."
	} else if after.Count("video") != 1 || !CloseTo(after.Format.Duration, pc.End-pc.Start) {
		why = fmt.Sprintf("Piece %d isn't as long as it should be.", i)
	}
	if why != "" {
		_ = os.Remove(out)
		log.Printf("[helper] helper %s: piece %d of %s refused: %s", id, i, p, why)
		return httpError{Code: http.StatusUnprocessableEntity, Msg: why}
	}
	_ = os.WriteFile(filepath.Join(dir, fmt.Sprintf("o%04d.ok", i)), nil, 0o644)
	_ = os.Remove(filepath.Join(dir, fmt.Sprintf("s%04d.mkv", i)))
	_, back, _ := piecesOf(src)
	log.Printf("[helper] piece %d of %s back from %s (%d of %d)", i, filepath.Base(p), s.deviceName(id), len(back), len(list))
	if !cut || len(back) < len(list) {
		WriteJSON(w, map[string]any{"have": have, "piece": true})
		return nil
	}
	// Every piece is back: joined into one picture (copied, not re-encoded), then finished like any other.
	pic := rewriteTemp(src, phonePart)
	var b strings.Builder
	for _, pc := range list {
		fmt.Fprintf(&b, "file '%s'\n", filepath.Join(dir, fmt.Sprintf("o%04d.mp4", pc.I)))
	}
	listFile := filepath.Join(dir, "join.txt")
	if err := os.WriteFile(listFile, []byte(b.String()), 0o644); err != nil {
		return err
	}
	args := Command(Background, "ffmpeg", "-nostdin", "-v", "error", "-f", "concat", "-safe", "0", "-i", listFile, "-c", "copy", "-movflags", "+faststart", "-y", pic)
	if out, err := exec.CommandContext(r.Context(), args[0], args[1:]...).CombinedOutput(); err != nil {
		log.Printf("[helper] joining the pieces of %s: %v %s", p, err, out)
		return httpError{Code: http.StatusInternalServerError, Msg: "The pieces couldn't be joined."}
	}
	log.Printf("[helper] all %d pieces of %s back: joined, adding the sound", len(list), filepath.Base(p))
	s.finishInBackground(d, id, p, pic, s.deviceName(id))
	WriteJSON(w, map[string]any{"have": have, "piece": true, "done": true})
	return nil
}
