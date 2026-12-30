package main

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

// This part (home) is `vault home`: the house's devices (lights, infrared remotes and the AC learned from them) and
// schedules. It's its own small service because it needs the home network and Vault is kept off it; Vault passes
// /api/home/ through to it on this machine only.

const homeFile = "home.json"

type homeLight struct {
	ID     string     `json:"id"`
	Name   string     `json:"name"`
	IP     string     `json:"ip"`
	MAC    string     `json:"mac"`
	Model  string     `json:"model"`
	Look   *lightLook `json:"look,omitempty"`   // what Vault last set it to, if more than one colour
	Pixels int        `json:"pixels,omitempty"` // how many LEDs its strip has, as set in Vault
}

// A look for a strip: colours along it, split into equal parts or blended into each other, still or moving; or
// one of the controller's own effects.
type lightLook struct {
	Colours []string `json:"colours,omitempty"`
	Blend   bool     `json:"blend,omitempty"`
	Motion  string   `json:"motion,omitempty"` // still, flow, breathe, strobe, jump
	Speed   int      `json:"speed,omitempty"`  // 1 to 100
	Effect  int      `json:"effect,omitempty"` // the controller's own, 1 to 100
	Level   int      `json:"level,omitempty"`  // brightness, 1 to 100
}

// A look someone liked and kept, for any light.
type savedLook struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	lightLook
}

type homeRemote struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	IP      string `json:"ip"`
	MAC     string `json:"mac"`
	Model   string `json:"model"`
	DevType uint16 `json:"devtype"`
}

// A button learned from a remote, kept as the infrared code the Broadlink heard.
type homeButton struct {
	ID     string `json:"id"`
	Remote string `json:"remote"` // which Broadlink sends it
	Group  string `json:"group"`  // what it controls: "TV", "AC"...
	Label  string `json:"label"`
	Code   string `json:"code,omitempty"`
}

type homeAction struct {
	Light      string     `json:"light,omitempty"`
	Power      *bool      `json:"power,omitempty"`
	RGB        string     `json:"rgb,omitempty"`
	Brightness *int       `json:"brightness,omitempty"`
	Look       *lightLook `json:"look,omitempty"`
	Pixels     *int       `json:"pixels,omitempty"`
	Button     string     `json:"button,omitempty"`
	AC         string     `json:"ac,omitempty"`
	ACState    *acState   `json:"acState,omitempty"`
}

type homeSchedule struct {
	ID      string     `json:"id"`
	Name    string     `json:"name"`
	At      string     `json:"at"`   // "HH:MM"
	Days    []int      `json:"days"` // 0 Sunday to 6; empty for every day
	Zone    string     `json:"zone"`
	Enabled bool       `json:"enabled"`
	Action  homeAction `json:"action"`
	Last    int64      `json:"last,omitempty"`
}

type homeData struct {
	Lights    []homeLight    `json:"lights"`
	Remotes   []homeRemote   `json:"remotes"`
	Buttons   []homeButton   `json:"buttons"`
	Schedules []homeSchedule `json:"schedules"`
	ACs       []homeAC       `json:"acs"`
	Saved     []savedLook    `json:"saved"`
}

type homeServer struct {
	mu      sync.Mutex
	state   string
	data    homeData
	remotes map[string]*broadlink
	lights  map[string]*magicHome
	// lookedAt is when the home network was last searched for devices that moved.
	lookedAt time.Time
	// Learning a button: the remote listens for up to half a minute; what it heard waits here to be named.
	learning struct {
		Remote string `json:"remote"`
		State  string `json:"state"` // "waiting", "heard", "timeout", "failed"
		Code   []byte `json:"-"`
		Last   []byte `json:"-"` // the latest press heard, kept across listening again
		Heard  int    `json:"heard"`
		Error  string `json:"error,omitempty"`
		Until  int64  `json:"until"`
	}
}

func RunHome(args []string) {
	fl := flag.NewFlagSet("home", flag.ExitOnError)
	state := fl.String("state", HomeState, "where the house's devices and learned buttons are kept")
	addr := fl.String("addr", HomeAddr, "where V-alt reaches this; this machine only")
	_ = fl.Parse(args)
	h := &homeServer{state: *state, remotes: map[string]*broadlink{}, lights: map[string]*magicHome{}}
	ReadJSONFile(filepath.Join(*state, homeFile), &h.data)
	if len(h.data.Lights)+len(h.data.Remotes) == 0 {
		h.merge(discover())
	}
	// Stopped (an update, a restart): requests under way finish and schedules stop, then it ends with nothing half
	// written, as each save holds h.mu.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go h.runSchedules(ctx)
	srv := &http.Server{Addr: *addr, Handler: h.routes(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if err := srv.ListenAndServe(); err != http.ErrServerClosed {
			log.Fatal(err)
		}
	}()
	log.Printf("[home] home on %s", *addr)
	<-ctx.Done()
	shut, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(shut)
	h.mu.Lock() // a schedule's save, finished
	log.Print("[home] home stopped")
}

func (h *homeServer) save() error {
	b, _ := json.MarshalIndent(h.data, "", " ")
	return WriteFileAtomic(filepath.Join(h.state, homeFile), b, 0o600)
}

// merge adds what was found that isn't known yet, and follows known devices to a new address.
func (h *homeServer) merge(found []foundDevice) (added int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, f := range found {
		switch f.Kind {
		case "light":
			if i := slices.IndexFunc(h.data.Lights, func(l homeLight) bool { return l.MAC == f.MAC }); i >= 0 {
				h.data.Lights[i].IP = f.IP
				delete(h.lights, h.data.Lights[i].ID)
				continue
			}
			h.data.Lights = append(h.data.Lights, homeLight{ID: RandomID(), Name: fmt.Sprintf("Light %d", len(h.data.Lights)+1), IP: f.IP, MAC: f.MAC, Model: f.Model})
			added++
		case "remote":
			if i := slices.IndexFunc(h.data.Remotes, func(r homeRemote) bool { return r.MAC == f.MAC }); i >= 0 {
				h.data.Remotes[i].IP = f.IP
				delete(h.remotes, h.data.Remotes[i].ID)
				continue
			}
			name := "Remote"
			if len(h.data.Remotes) > 0 {
				name = fmt.Sprintf("Remote %d", len(h.data.Remotes)+1)
			}
			h.data.Remotes = append(h.data.Remotes, homeRemote{ID: RandomID(), Name: name, IP: f.IP, MAC: f.MAC, Model: f.Model, DevType: f.DevType})
			added++
		}
	}
	_ = h.save()
	return added
}

func (h *homeServer) light(id string) (*magicHome, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if m := h.lights[id]; m != nil {
		return m, nil
	}
	i := slices.IndexFunc(h.data.Lights, func(l homeLight) bool { return l.ID == id })
	if i < 0 {
		return nil, errors.New("That light isn't set up.")
	}
	m := &magicHome{ip: h.data.Lights[i].IP}
	h.lights[id] = m
	return m, nil
}

func (h *homeServer) remote(id string) (*broadlink, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if b := h.remotes[id]; b != nil {
		return b, nil
	}
	i := slices.IndexFunc(h.data.Remotes, func(r homeRemote) bool { return r.ID == id })
	if i < 0 {
		return nil, errors.New("That remote isn't set up.")
	}
	r := h.data.Remotes[i]
	mac, err := hex.DecodeString(r.MAC)
	if err != nil || len(mac) != 6 {
		return nil, errors.New("That remote's address isn't right.")
	}
	b := newBroadlink(r.IP, []byte{mac[5], mac[4], mac[3], mac[2], mac[1], mac[0]}, r.DevType)
	h.remotes[id] = b
	return b, nil
}

// retry runs a device action, and if the device can't be reached, looks for it again (its address may have
// changed) and tries once more.
func (h *homeServer) retry(do func() error) error {
	err := do()
	if err == nil {
		return nil
	}
	h.merge(discover())
	return do()
}

var reRGB = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

// setLight does what's asked of a light: power, a colour, a look along its strip, a brightness (the colour or
// look scaled), its strip's length, or several.
func (h *homeServer) setLight(id string, a homeAction) error {
	if a.Look != nil {
		if err := a.Look.check(); err != nil {
			return err
		}
	}
	return h.retry(func() error {
		m, err := h.light(id)
		if err != nil {
			return err
		}
		h.mu.Lock()
		i := slices.IndexFunc(h.data.Lights, func(l homeLight) bool { return l.ID == id })
		var kept *lightLook
		if i >= 0 && h.data.Lights[i].Look != nil {
			c := *h.data.Lights[i].Look
			kept = &c
		}
		h.mu.Unlock()
		if a.Pixels != nil {
			if err := m.setStrip(*a.Pixels); err != nil {
				return err
			}
			h.keep(id, func(l *homeLight) { l.Pixels = *a.Pixels })
			// Its length, to check against the strip: dim along it, its last light bright.
			px := make([][3]byte, *a.Pixels)
			for k := range px {
				px[k] = [3]byte{40, 40, 40}
			}
			px[len(px)-1] = [3]byte{255, 0, 0}
			if err := m.row(px, 1, 100); err != nil {
				return err
			}
			return m.power(true)
		}
		// Dimming a look dims the look, unless the light was since set to one colour elsewhere.
		if a.Look == nil && a.RGB == "" && a.Brightness != nil && kept != nil {
			if st, err := m.state(); err == nil && st.Mode != 0x61 {
				a.Look = kept
			}
		}
		switch {
		case a.Look != nil:
			look := *a.Look
			if a.Brightness != nil {
				look.Level = *a.Brightness
			}
			if look.Level == 0 {
				look.Level = 100
			}
			look.Level = min(max(look.Level, 1), 100)
			if err := h.show(m, look); err != nil {
				return err
			}
			h.keep(id, func(l *homeLight) { l.Look = &look })
		case a.RGB != "" || a.Brightness != nil:
			r, g, b := 255, 255, 255
			if a.RGB != "" {
				if !reRGB.MatchString(a.RGB) {
					return errors.New("That colour isn't right.")
				}
				fmt.Sscanf(a.RGB[1:], "%02x%02x%02x", &r, &g, &b)
			} else if st, err := m.state(); err == nil {
				r, g, b = st.R, st.G, st.B
			}
			if a.Brightness != nil {
				// Scaled from the colour at full strength, so dimming and brightening again don't drift.
				mx := max(r, g, b, 1)
				lvl := min(max(*a.Brightness, 1), 100)
				r, g, b = r*255/mx*lvl/100, g*255/mx*lvl/100, b*255/mx*lvl/100
			}
			if err := m.colour(r, g, b); err != nil {
				return err
			}
			h.keep(id, func(l *homeLight) { l.Look = nil })
		}
		if a.Look != nil || a.RGB != "" || a.Brightness != nil {
			if a.Power == nil {
				on := true
				a.Power = &on
			}
		}
		if a.Power != nil {
			return m.power(*a.Power)
		}
		return nil
	})
}

// keep changes a light's record and saves it.
func (h *homeServer) keep(id string, change func(*homeLight)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if i := slices.IndexFunc(h.data.Lights, func(l homeLight) bool { return l.ID == id }); i >= 0 {
		change(&h.data.Lights[i])
		_ = h.save()
	}
}

func (l lightLook) check() error {
	if l.Effect != 0 {
		if l.Effect < 1 || l.Effect > 100 {
			return errors.New("That effect isn't one of the light's.")
		}
		return nil
	}
	if len(l.Colours) < 1 || len(l.Colours) > 8 {
		return errors.New("Pick between one and eight colours.")
	}
	for _, c := range l.Colours {
		if !reRGB.MatchString(c) {
			return errors.New("That colour isn't right.")
		}
	}
	if _, ok := stripMotions[l.Motion]; !ok && l.Motion != "" {
		return errors.New("That way of moving isn't one the light has.")
	}
	return nil
}

// show puts a look on a light's strip, at its brightness.
func (h *homeServer) show(m *magicHome, l lightLook) error {
	speed := l.Speed
	if speed == 0 {
		speed = 50
	}
	if l.Effect != 0 {
		q := []byte{0x42, byte(l.Effect), byte(min(max(speed, 1), 100)), byte(min(max(l.Level, 1), 100))}
		_, err := m.exchange([][]byte{m.wrap(q)}, false)
		return err
	}
	n, err := m.strip()
	if err != nil {
		return err
	}
	motion := stripMotions[l.Motion]
	if motion == 0 {
		motion = 1
	}
	return m.row(l.pixels(n), motion, speed)
}

// pixels is the look as the colour of each of n LEDs: equal parts, or blended from one colour to the next (round
// to the first again when it flows, so the join doesn't jump).
func (l lightLook) pixels(n int) [][3]byte {
	cols := make([][3]float64, len(l.Colours))
	for i, c := range l.Colours {
		var r, g, b int
		fmt.Sscanf(c[1:], "%02x%02x%02x", &r, &g, &b)
		cols[i] = [3]float64{float64(r), float64(g), float64(b)}
	}
	k := len(cols)
	lvl := float64(min(max(l.Level, 1), 100)) / 100
	px := make([][3]byte, n)
	for i := range px {
		var c [3]float64
		switch {
		case k == 1:
			c = cols[0]
		case l.Blend:
			var t float64
			if l.Motion == "flow" {
				t = float64(i) / float64(n) * float64(k)
			} else {
				t = float64(i) / float64(max(n-1, 1)) * float64(k-1)
			}
			j := int(t)
			f := t - float64(j)
			a, b := cols[j%k], cols[(j+1)%k]
			for x := range 3 {
				c[x] = a[x] + (b[x]-a[x])*f
			}
		default:
			c = cols[min(i*k/n, k-1)]
		}
		px[i] = [3]byte{byte(c[0]*lvl + .5), byte(c[1]*lvl + .5), byte(c[2]*lvl + .5)}
	}
	return px
}

// lookState is how a light is, with the look Vault last gave it, while it still shows one.
type lookState struct {
	lightState
	Look   *lightLook `json:"look,omitempty"`
	Pixels int        `json:"pixels,omitempty"`
}

func (h *homeServer) withLook(id string, st lightState) lookState {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := lookState{lightState: st}
	if i := slices.IndexFunc(h.data.Lights, func(l homeLight) bool { return l.ID == id }); i >= 0 {
		l := h.data.Lights[i]
		out.Pixels = l.Pixels
		// One colour set since, here or in the light's own app: the look is gone.
		if l.Look != nil && st.Reachable && st.Mode != 0x61 {
			out.Look = l.Look
			out.Brightness = l.Look.Level
		}
	}
	return out
}

func (h *homeServer) press(buttonID string) error {
	h.mu.Lock()
	i := slices.IndexFunc(h.data.Buttons, func(b homeButton) bool { return b.ID == buttonID })
	var btn homeButton
	if i >= 0 {
		btn = h.data.Buttons[i]
	}
	h.mu.Unlock()
	if i < 0 {
		return errors.New("That button isn't set up.")
	}
	code, err := base64.StdEncoding.DecodeString(btn.Code)
	if err != nil {
		return errors.New("That button's code is damaged. Learn it again.")
	}
	return h.retry(func() error {
		b, err := h.remote(btn.Remote)
		if err != nil {
			return err
		}
		return b.send(code)
	})
}

// runSchedules does each schedule's action at its time, checking twice a minute.
func (h *homeServer) runSchedules(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(20 * time.Second):
		}
		now := time.Now()
		h.mu.Lock()
		var due []int
		for i, s := range h.data.Schedules {
			if s.Enabled && scheduleDue(s, now) {
				due = append(due, i)
				h.data.Schedules[i].Last = now.Unix()
			}
		}
		acts := make([]homeSchedule, 0, len(due))
		for _, i := range due {
			acts = append(acts, h.data.Schedules[i])
		}
		if len(due) > 0 {
			_ = h.save()
		}
		h.mu.Unlock()
		for _, s := range acts {
			start := time.Now()
			var err error
			switch {
			case s.Action.AC != "" && s.Action.ACState != nil:
				err = h.setAC(s.Action.AC, *s.Action.ACState)
			case s.Action.Button != "":
				err = h.press(s.Action.Button)
			case s.Action.Light != "":
				err = h.setLight(s.Action.Light, s.Action)
			default:
				err = errors.New("Nothing to do.")
			}
			if err != nil {
				log.Printf("[schedule] %s failed: %v", s.Name, err)
				continue
			}
			log.Printf("[schedule] %s ran in %v", s.Name, time.Since(start).Round(time.Millisecond))
		}
	}
}

// scheduleDue says whether a schedule's minute has come and it hasn't run in it.
func scheduleDue(s homeSchedule, now time.Time) bool {
	loc, err := time.LoadLocation(s.Zone)
	if err != nil {
		loc = time.Local
	}
	t := now.In(loc)
	var hh, mm int
	if _, err := fmt.Sscanf(s.At, "%d:%d", &hh, &mm); err != nil {
		return false
	}
	if len(s.Days) > 0 && !slices.Contains(s.Days, int(t.Weekday())) {
		return false
	}
	if t.Hour() != hh || t.Minute() != mm {
		return false
	}
	return now.Unix()-s.Last > 90
}

// ---- The API, reached through Vault ----

func homeErr(w http.ResponseWriter, err error) {
	WriteJSONStatus(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
}

// Someone given the house can use what's set up in it: lights, the AC, remote buttons, and keeping a look they
// like. Setting things up, learning and schedules stay the owner's.
var memberHomeRoutes = map[string]bool{
	"GET /api/home": true, "POST /api/home/light": true, "POST /api/home/press": true, "POST /api/home/ac/set": true, "POST /api/home/saved": true,
}

// routes are the house's requests; memberHomeRoutes, just above, says which of them someone given the house may use.
func (h *homeServer) routes() http.Handler {
	mux := http.NewServeMux()
	read := func(r *http.Request, v any) error {
		return ReadJSON(r, v)
	}

	// Everything, and how each light is right now.
	mux.HandleFunc("GET /api/home", func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		d := h.data
		d.ACs = slices.Clone(d.ACs)
		d.Buttons = slices.Clone(d.Buttons)
		for i := range d.Buttons {
			d.Buttons[i].Code = ""
		}
		lights := slices.Clone(d.Lights)
		// Copies of every list the answer sends: a look for lights (merge) edits them in place meanwhile.
		d.Remotes = slices.Clone(d.Remotes)
		d.Schedules = slices.Clone(d.Schedules)
		d.Saved = slices.Clone(d.Saved)
		h.mu.Unlock()
		states := make([]lookState, len(lights))
		var wg sync.WaitGroup
		for i, l := range lights {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if m, err := h.light(l.ID); err == nil {
					if st, err := m.state(); err == nil {
						states[i] = h.withLook(l.ID, st)
					}
				}
			}()
		}
		wg.Wait()
		// A light that doesn't answer may have a new address (after a power cut the router hands them out again):
		// looked for in the background, at most once a minute, so the next look at the page finds it.
		for _, st := range states {
			if !st.Reachable {
				h.mu.Lock()
				again := time.Since(h.lookedAt) >= time.Minute
				if again {
					h.lookedAt = time.Now()
				}
				h.mu.Unlock()
				if again {
					log.Printf("[home] a light didn't answer; looking for lights again")
					go h.merge(discover())
				}
				break
			}
		}
		// Empty lists, not nothing, for the page to count.
		nz := func(v any, empty any) any {
			switch x := v.(type) {
			case []homeLight:
				if x == nil {
					return empty
				}
			case []homeRemote:
				if x == nil {
					return empty
				}
			case []homeButton:
				if x == nil {
					return empty
				}
			case []homeSchedule:
				if x == nil {
					return empty
				}
			}
			return v
		}
		acs := make([]homeAC, 0, len(d.ACs))
		for _, a := range d.ACs {
			acs = append(acs, a.forPage())
		}
		saved := d.Saved
		if saved == nil {
			saved = []savedLook{}
		}
		out := map[string]any{"saved": saved, "lights": nz(lights, []homeLight{}), "states": states, "remotes": nz(d.Remotes, []homeRemote{}), "buttons": nz(d.Buttons, []homeButton{}), "schedules": nz(d.Schedules, []homeSchedule{}), "acs": acs}
		WriteJSONStatus(w, 200, out)
	})

	h.acRoutes(mux, read)
	mux.HandleFunc("POST /api/home/discover", func(w http.ResponseWriter, r *http.Request) {
		found := discover()
		added := h.merge(found)
		WriteJSONStatus(w, 200, map[string]any{"found": len(found), "added": added})
	})

	mux.HandleFunc("POST /api/home/light", func(w http.ResponseWriter, r *http.Request) {
		var a homeAction
		if err := read(r, &a); err != nil || a.Light == "" {
			homeErr(w, errors.New("That request wasn't understood."))
			return
		}
		if err := h.setLight(a.Light, a); err != nil {
			homeErr(w, err)
			return
		}
		st := lightState{}
		if m, err := h.light(a.Light); err == nil {
			st, _ = m.state()
		}
		WriteJSONStatus(w, 200, h.withLook(a.Light, st))
	})

	// Learning: the remote listens; press the button on the original remote, pointed at it.
	mux.HandleFunc("POST /api/home/learn", func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Remote string }
		if err := read(r, &req); err != nil {
			homeErr(w, errors.New("That request wasn't understood."))
			return
		}
		b, err := h.remote(req.Remote)
		if err == nil {
			err = h.retry(b.learn)
		}
		if err != nil {
			homeErr(w, err)
			return
		}
		h.mu.Lock()
		if h.learning.Remote != req.Remote {
			h.learning.Last, h.learning.Heard = nil, 0
		}
		h.learning.Remote, h.learning.State, h.learning.Code, h.learning.Error, h.learning.Until = req.Remote, "waiting", nil, "", time.Now().Add(30*time.Second).Unix()
		h.mu.Unlock()
		until := time.Now().Add(30 * time.Second).Unix()
		go func() {
			for time.Now().Unix() < until {
				time.Sleep(time.Second)
				code, err := b.heard()
				h.mu.Lock()
				stillMine := h.learning.Remote == req.Remote && h.learning.State == "waiting"
				if !stillMine {
					h.mu.Unlock()
					return
				}
				if err == nil {
					h.learning.State, h.learning.Code, h.learning.Last = "heard", code, code
					h.learning.Heard++
					h.mu.Unlock()
					return
				}
				if !errors.Is(err, errNoCode) {
					h.learning.State, h.learning.Error = "failed", err.Error()
					h.mu.Unlock()
					return
				}
				h.mu.Unlock()
			}
			h.mu.Lock()
			if h.learning.State == "waiting" {
				h.learning.State = "timeout"
			}
			h.mu.Unlock()
		}()
		WriteJSONStatus(w, 200, map[string]string{"state": "waiting"})
	})
	mux.HandleFunc("GET /api/home/learn", func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		WriteJSONStatus(w, 200, h.learning)
	})

	// Keeping what was heard, as a named button; trying it before keeping it.
	mux.HandleFunc("POST /api/home/buttons", func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Remote, Group, Label string }
		if err := read(r, &req); err != nil {
			homeErr(w, errors.New("That request wasn't understood."))
			return
		}
		req.Group, req.Label = strings.TrimSpace(req.Group), strings.TrimSpace(req.Label)
		if req.Label == "" || len(req.Label) > 40 || len(req.Group) > 40 {
			homeErr(w, errors.New("Give the button a short name."))
			return
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.learning.State != "heard" || h.learning.Remote != req.Remote {
			homeErr(w, errors.New("Nothing was heard to keep. Learn the button again."))
			return
		}
		btn := homeButton{ID: RandomID(), Remote: req.Remote, Group: req.Group, Label: req.Label, Code: base64.StdEncoding.EncodeToString(h.learning.Code)}
		h.data.Buttons = append(h.data.Buttons, btn)
		h.learning.State, h.learning.Code = "", nil
		if err := h.save(); err != nil {
			homeErr(w, err)
			return
		}
		btn.Code = ""
		WriteJSONStatus(w, 200, btn)
	})
	mux.HandleFunc("POST /api/home/try", func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		code, remoteID := h.learning.Code, h.learning.Remote
		h.mu.Unlock()
		if code == nil {
			homeErr(w, errors.New("Nothing was heard to try."))
			return
		}
		err := h.retry(func() error {
			b, err := h.remote(remoteID)
			if err != nil {
				return err
			}
			return b.send(code)
		})
		if err != nil {
			homeErr(w, err)
			return
		}
		WriteJSONStatus(w, 200, map[string]bool{"ok": true})
	})
	mux.HandleFunc("POST /api/home/press", func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Button string }
		if err := read(r, &req); err != nil {
			homeErr(w, errors.New("That request wasn't understood."))
			return
		}
		if err := h.press(req.Button); err != nil {
			homeErr(w, err)
			return
		}
		WriteJSONStatus(w, 200, map[string]bool{"ok": true})
	})

	// Renaming, removing, and the schedules.
	mux.HandleFunc("POST /api/home/rename", func(w http.ResponseWriter, r *http.Request) {
		var req struct{ ID, Name, Group string }
		if err := read(r, &req); err != nil || strings.TrimSpace(req.Name) == "" || len(req.Name) > 40 {
			homeErr(w, errors.New("Give it a short name."))
			return
		}
		name := strings.TrimSpace(req.Name)
		h.mu.Lock()
		defer h.mu.Unlock()
		done := false
		for i := range h.data.Lights {
			if h.data.Lights[i].ID == req.ID {
				h.data.Lights[i].Name, done = name, true
			}
		}
		for i := range h.data.Remotes {
			if h.data.Remotes[i].ID == req.ID {
				h.data.Remotes[i].Name, done = name, true
			}
		}
		for i := range h.data.ACs {
			if h.data.ACs[i].ID == req.ID {
				h.data.ACs[i].Name, done = name, true
			}
		}
		for i := range h.data.Saved {
			if h.data.Saved[i].ID == req.ID {
				h.data.Saved[i].Name, done = name, true
			}
		}
		for i := range h.data.Buttons {
			if h.data.Buttons[i].ID == req.ID {
				h.data.Buttons[i].Label, done = name, true
				if req.Group != "" {
					h.data.Buttons[i].Group = strings.TrimSpace(req.Group)
				}
			}
		}
		if !done {
			homeErr(w, errors.New("That isn't set up."))
			return
		}
		_ = h.save()
		WriteJSONStatus(w, 200, map[string]bool{"ok": true})
	})
	// A group's buttons in a new order: the ones named take the places that group's buttons had, in the order given.
	mux.HandleFunc("POST /api/home/order", func(w http.ResponseWriter, r *http.Request) {
		var req struct{ IDs []string }
		if err := read(r, &req); err != nil || len(req.IDs) == 0 {
			homeErr(w, errors.New("That request wasn't understood."))
			return
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		byID := map[string]homeButton{}
		for _, b := range h.data.Buttons {
			byID[b.ID] = b
		}
		var slots []int
		for i, b := range h.data.Buttons {
			if slices.Contains(req.IDs, b.ID) {
				slots = append(slots, i)
			}
		}
		if len(slots) != len(req.IDs) {
			homeErr(w, errors.New("Those buttons have changed. Try again."))
			return
		}
		for k, i := range slots {
			h.data.Buttons[i] = byID[req.IDs[k]]
		}
		_ = h.save()
		WriteJSONStatus(w, 200, map[string]bool{"ok": true})
	})
	// Keeping a look: a colour or several, for any light.
	mux.HandleFunc("POST /api/home/saved", func(w http.ResponseWriter, r *http.Request) {
		var req savedLook
		if err := read(r, &req); err != nil {
			homeErr(w, errors.New("That request wasn't understood."))
			return
		}
		req.Name = strings.TrimSpace(req.Name)
		if req.Name == "" || len(req.Name) > 40 {
			homeErr(w, errors.New("Give it a short name."))
			return
		}
		if err := req.check(); err != nil {
			homeErr(w, err)
			return
		}
		req.Level = 0
		h.mu.Lock()
		defer h.mu.Unlock()
		if len(h.data.Saved) >= 48 {
			homeErr(w, errors.New("That's as many as can be kept. Remove one first."))
			return
		}
		req.ID = RandomID()
		h.data.Saved = append(h.data.Saved, req)
		_ = h.save()
		WriteJSONStatus(w, 200, req)
	})
	mux.HandleFunc("POST /api/home/remove", func(w http.ResponseWriter, r *http.Request) {
		var req struct{ ID string }
		if err := read(r, &req); err != nil {
			homeErr(w, errors.New("That request wasn't understood."))
			return
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		h.data.Buttons = slices.DeleteFunc(h.data.Buttons, func(b homeButton) bool { return b.ID == req.ID })
		h.data.Schedules = slices.DeleteFunc(h.data.Schedules, func(s homeSchedule) bool { return s.ID == req.ID })
		h.data.ACs = slices.DeleteFunc(h.data.ACs, func(a homeAC) bool { return a.ID == req.ID })
		h.data.Saved = slices.DeleteFunc(h.data.Saved, func(l savedLook) bool { return l.ID == req.ID })
		_ = h.save()
		WriteJSONStatus(w, 200, map[string]bool{"ok": true})
	})
	mux.HandleFunc("POST /api/home/schedule", func(w http.ResponseWriter, r *http.Request) {
		var s homeSchedule
		if err := read(r, &s); err != nil {
			homeErr(w, errors.New("That request wasn't understood."))
			return
		}
		var hh, mm int
		if _, err := fmt.Sscanf(s.At, "%d:%d", &hh, &mm); err != nil || hh < 0 || hh > 23 || mm < 0 || mm > 59 {
			homeErr(w, errors.New("Pick a time."))
			return
		}
		s.At = fmt.Sprintf("%02d:%02d", hh, mm)
		if _, err := time.LoadLocation(s.Zone); err != nil {
			s.Zone = "Local" // the Pi's own
		}
		s.Name = strings.TrimSpace(s.Name)
		if s.Name == "" || len(s.Name) > 60 {
			homeErr(w, errors.New("Give it a short name."))
			return
		}
		if s.Action.Light == "" && s.Action.Button == "" && s.Action.AC == "" {
			homeErr(w, errors.New("Pick what it should do."))
			return
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		if i := slices.IndexFunc(h.data.Schedules, func(x homeSchedule) bool { return x.ID == s.ID && s.ID != "" }); i >= 0 {
			s.Last = h.data.Schedules[i].Last
			h.data.Schedules[i] = s
		} else {
			s.ID = RandomID()
			h.data.Schedules = append(h.data.Schedules, s)
		}
		_ = h.save()
		WriteJSONStatus(w, 200, s)
	})
	return mux
}

// Talking to the devices of the house on the home network, directly, without their makers' clouds: Broadlink
// infrared remotes (learning a button from a remote, and sending it), and Magic Home light controllers.

// ---- Broadlink ----

var (
	blDefaultKey = []byte{0x09, 0x76, 0x28, 0x34, 0x3f, 0xe9, 0x9e, 0x23, 0x76, 0x5c, 0x15, 0x13, 0xac, 0xcf, 0x8b, 0x02}
	blIV         = []byte{0x56, 0x2e, 0x17, 0x99, 0x6d, 0x09, 0x3d, 0x28, 0xdd, 0xb3, 0xba, 0x69, 0x5a, 0x2e, 0x6f, 0x58}
	errNoCode    = errors.New("no button heard yet")
)

type broadlink struct {
	mu      sync.Mutex
	ip      string
	mac     []byte // as the device sends it
	devtype uint16
	id      uint32
	key     []byte
	count   uint16
}

func newBroadlink(ip string, mac []byte, devtype uint16) *broadlink {
	b := make([]byte, 2)
	_, _ = rand.Read(b)
	return &broadlink{ip: ip, mac: mac, devtype: devtype, key: blDefaultKey, count: binary.LittleEndian.Uint16(b)}
}

func (b *broadlink) crypt(data []byte, enc bool) []byte {
	block, _ := aes.NewCipher(b.key)
	out := make([]byte, len(data))
	if enc {
		cipher.NewCBCEncrypter(block, blIV).CryptBlocks(out, data)
	} else {
		cipher.NewCBCDecrypter(block, blIV).CryptBlocks(out, data)
	}
	return out
}

// packet sends one command and returns the decrypted answer.
func (b *broadlink) packet(cmd uint16, payload []byte) ([]byte, error) {
	b.count = (b.count + 1) | 0x8000
	p := make([]byte, 0x38)
	copy(p, []byte{0x5a, 0xa5, 0xaa, 0x55, 0x5a, 0xa5, 0xaa, 0x55})
	binary.LittleEndian.PutUint16(p[0x24:], b.devtype)
	binary.LittleEndian.PutUint16(p[0x26:], cmd)
	binary.LittleEndian.PutUint16(p[0x28:], b.count)
	for i := 0; i < 6; i++ {
		p[0x2a+i] = b.mac[5-i]
	}
	binary.LittleEndian.PutUint32(p[0x30:], b.id)
	sum := 0xbeaf
	for _, c := range payload {
		sum += int(c)
	}
	binary.LittleEndian.PutUint16(p[0x34:], uint16(sum))
	if pad := (16 - len(payload)%16) % 16; pad > 0 {
		payload = append(payload, make([]byte, pad)...)
	}
	p = append(p, b.crypt(payload, true)...)
	sum = 0xbeaf
	for _, c := range p {
		sum += int(c)
	}
	binary.LittleEndian.PutUint16(p[0x20:], uint16(sum))

	conn, err := net.Dial("udp4", net.JoinHostPort(b.ip, "80"))
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	var resp []byte
	for try := 0; try < 3 && resp == nil; try++ {
		if _, err := conn.Write(p); err != nil {
			return nil, err
		}
		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		buf := make([]byte, 2048)
		n, err := conn.Read(buf)
		if err == nil && n >= 0x38 {
			resp = buf[:n]
		}
	}
	if resp == nil {
		return nil, errors.New("the remote didn't answer")
	}
	if e := int16(binary.LittleEndian.Uint16(resp[0x22:])); e != 0 {
		// -5 (storage empty) and -10 (read error) are how the remotes say no button was heard yet; -7, an expired
		// session, falls through to signing in again.
		if e == -5 || e == -10 {
			return nil, errNoCode
		}
		return nil, fmt.Errorf("the remote said error %d", e)
	}
	if len(resp) <= 0x38 || (len(resp)-0x38)%16 != 0 {
		return nil, nil
	}
	return b.crypt(resp[0x38:], false), nil
}

// auth gets the session key the device uses from then on.
func (b *broadlink) auth() error {
	b.id, b.key = 0, blDefaultKey
	p := make([]byte, 0x50)
	for i := 0x04; i < 0x14; i++ {
		p[i] = 0x31
	}
	p[0x1e], p[0x2d] = 0x01, 0x01
	copy(p[0x30:], "V-alt")
	out, err := b.packet(0x65, p)
	if err != nil {
		return err
	}
	if len(out) < 0x14 {
		return errors.New("the remote didn't accept V-alt")
	}
	b.id = binary.LittleEndian.Uint32(out[0:4])
	b.key = append([]byte(nil), out[0x04:0x14]...)
	return nil
}

// rm sends one remote command (RM mini and RM pro: 2 send, 3 learn, 4 check), signing in first if needed.
func (b *broadlink) rm(cmd uint32, data []byte) ([]byte, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		if b.id == 0 {
			if err := b.auth(); err != nil {
				return nil, err
			}
		}
		payload := make([]byte, 4, 4+len(data))
		binary.LittleEndian.PutUint32(payload, cmd)
		out, err := b.packet(0x6a, append(payload, data...))
		if errors.Is(err, errNoCode) {
			return nil, err
		}
		if err != nil {
			lastErr = err
			b.id = 0 // sign in again and retry once
			continue
		}
		if len(out) > 4 {
			return out[4:], nil
		}
		return nil, nil
	}
	return nil, fmt.Errorf("the remote didn't accept the command: %w", lastErr)
}

func (b *broadlink) send(code []byte) error { _, err := b.rm(2, code); return err }
func (b *broadlink) learn() error           { _, err := b.rm(3, nil); return err }

// heard is the button the remote picked up since learn, or errNoCode.
func (b *broadlink) heard() ([]byte, error) {
	out, err := b.rm(4, nil)
	if err != nil {
		return nil, err
	}
	// The code is padded to the block size: trailing zeros after its end aren't part of it.
	for len(out) > 0 && out[len(out)-1] == 0 {
		out = out[:len(out)-1]
	}
	if len(out) < 4 {
		return nil, errNoCode
	}
	return out, nil
}

// ---- Magic Home ----

// mhPort is the port Magic Home controllers listen on (a test uses its own).
var mhPort = "5577"

type magicHome struct {
	mu      sync.Mutex
	ip      string
	counter byte
	pixels  int     // how many lights the strip has in a row, once asked
	ic      [2]byte // its LED chip and colour order, kept when its length changes
}

type lightState struct {
	On         bool   `json:"on"`
	R, G, B    int    `json:"-"`
	RGB        string `json:"rgb"` // "#rrggbb", as it is now
	Model      int    `json:"model"`
	Reachable  bool   `json:"reachable"`
	Brightness int    `json:"brightness"` // 0 to 100, from the brightest of the three
	Mode       byte   `json:"-"`          // 0x61 one colour; others a pattern or an effect
}

func mhSum(b []byte) byte {
	s := 0
	for _, c := range b {
		s += int(c)
	}
	return byte(s)
}

// wrap puts a message in the frame newer controllers (addressable, model A3) expect; the classic ones take the
// inner message alone, and these take both.
func (m *magicHome) wrap(inner []byte) []byte {
	inner = append(inner, mhSum(inner))
	m.counter++
	f := []byte{0xb0, 0xb1, 0xb2, 0xb3, 0x00, 0x01, 0x01, m.counter, byte(len(inner) >> 8), byte(len(inner))}
	f = append(f, inner...)
	return append(f, mhSum(f))
}

func (m *magicHome) exchange(msgs [][]byte, wantState bool) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(m.ip, mhPort), 3*time.Second)
	if err != nil {
		return nil, errors.New("the light can't be reached")
	}
	defer conn.Close()
	for _, msg := range msgs {
		if _, err := conn.Write(msg); err != nil {
			return nil, err
		}
		time.Sleep(60 * time.Millisecond)
	}
	if !wantState {
		return nil, nil
	}
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, 256)
	n, err := conn.Read(buf)
	if err != nil {
		return nil, errors.New("the light didn't answer")
	}
	return buf[:n], nil
}

// state asks the light how it is now.
func (m *magicHome) state() (lightState, error) {
	q := []byte{0x81, 0x8a, 0x8b}
	b, err := m.exchange([][]byte{append(q, mhSum(q))}, true)
	if err != nil {
		return lightState{}, err
	}
	// A wrapped answer has its frame around the 14 bytes.
	if i := strings.Index(string(b), "\x81"); i > 0 {
		b = b[i:]
	}
	if len(b) < 14 || b[0] != 0x81 {
		return lightState{}, errors.New("the light's answer wasn't understood")
	}
	st := lightState{Reachable: true, Model: int(b[1]), On: b[2] == 0x23, Mode: b[3], R: int(b[6]), G: int(b[7]), B: int(b[8])}
	st.RGB = fmt.Sprintf("#%02x%02x%02x", st.R, st.G, st.B)
	mx := max(st.R, st.G, st.B)
	st.Brightness = mx * 100 / 255
	return st, nil
}

func (m *magicHome) power(on bool) error {
	b := byte(0x24)
	if on {
		b = 0x23
	}
	_, err := m.exchange([][]byte{m.wrap([]byte{0x71, b, 0x0f})}, false)
	return err
}

// colour sets a fixed colour; brightness is the colour scaled, as these strips have no separate dimmer.
func (m *magicHome) colour(r, g, b int) error {
	msg := []byte{0x41, 0x01, byte(r), byte(g), byte(b), 0, 0, 0, 0x60, 0xff, 0, 0}
	_, err := m.exchange([][]byte{m.wrap(msg)}, false)
	return err
}

// Addressable strips (model A3) light each of their LEDs on its own: a row of colours, still or moving, or one of
// the controller's own effects.

// strip asks how many LEDs the strip has in a row: the pattern sent is that long. A strip set up as several
// segments repeats it along each.
func (m *magicHome) strip() (int, error) {
	if m.pixels > 0 && m.ic[0] != 0 {
		return m.pixels, nil
	}
	b, err := m.exchange([][]byte{m.wrap([]byte{0x63, 0x12, 0x21, 0x0f})}, true)
	if err != nil {
		return 0, err
	}
	i := strings.Index(string(b), "\x00\x63")
	if i < 0 || len(b) < i+6 {
		return 0, errors.New("the light's answer wasn't understood")
	}
	n := int(b[i+2])<<8 | int(b[i+3])
	if n < 1 || n > 300 {
		return 0, errors.New("the light's answer wasn't understood")
	}
	if len(b) >= i+8 {
		m.ic = [2]byte{b[i+6], b[i+7]}
	}
	m.pixels = n
	return n, nil
}

// setStrip tells the controller how many LEDs the strip has, as one piece, so a pattern runs its whole length.
func (m *magicHome) setStrip(n int) error {
	if n < 1 || n > 300 {
		return errors.New("A strip has between 1 and 300 lights.")
	}
	if m.ic[0] == 0 {
		if _, err := m.strip(); err != nil {
			return err
		}
	}
	// The same chip and colour order as before; music mode the same length.
	msg := []byte{0x62, byte(n >> 8), byte(n), 0x00, 0x01, m.ic[0], m.ic[1], byte(min(n, 150)), 0x01, 0xf0}
	if _, err := m.exchange([][]byte{m.wrap(msg)}, false); err != nil {
		return err
	}
	m.pixels = n
	return nil
}

// Ways a row of colours can move.
var stripMotions = map[string]byte{"still": 1, "flow": 2, "strobe": 3, "jump": 4, "breathe": 5}

// row lights the strip LED by LED; motion is how it moves, speed 1 to 100.
func (m *magicHome) row(px [][3]byte, motion byte, speed int) error {
	n := len(px)
	msg := []byte{0x59, byte((9 + n*3) >> 8), byte(9 + n*3)}
	for _, p := range px {
		msg = append(msg, p[0], p[1], p[2])
	}
	msg = append(msg, 0x00, 0x1e, motion, byte(min(max(speed, 1), 100)), 0x00)
	_, err := m.exchange([][]byte{m.wrap(msg)}, false)
	return err
}

// ---- Finding them ----

type foundDevice struct {
	Kind    string `json:"kind"` // "light" or "remote"
	IP      string `json:"ip"`
	MAC     string `json:"mac"`
	Model   string `json:"model"`
	DevType uint16 `json:"devtype,omitempty"`
	Locked  bool   `json:"locked,omitempty"`
}

// discover asks the home network who's there, for a few seconds.
func discover() []foundDevice {
	var out []foundDevice
	var mu sync.Mutex
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		c, err := net.ListenUDP("udp4", &net.UDPAddr{})
		if err != nil {
			return
		}
		defer c.Close()
		for i := 0; i < 3; i++ {
			_, _ = c.WriteToUDP([]byte("HF-A11ASSISTHREAD"), &net.UDPAddr{IP: net.IPv4bcast, Port: 48899})
			time.Sleep(150 * time.Millisecond)
		}
		_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
		buf := make([]byte, 512)
		seen := map[string]bool{}
		for {
			n, _, err := c.ReadFromUDP(buf)
			if err != nil {
				return
			}
			parts := strings.Split(string(buf[:n]), ",")
			if len(parts) >= 3 && !seen[parts[1]] {
				seen[parts[1]] = true
				mu.Lock()
				out = append(out, foundDevice{Kind: "light", IP: parts[0], MAC: strings.ToLower(parts[1]), Model: parts[2]})
				mu.Unlock()
			}
		}
	}()
	go func() {
		defer wg.Done()
		c, err := net.ListenUDP("udp4", &net.UDPAddr{})
		if err != nil {
			return
		}
		defer c.Close()
		p := make([]byte, 0x30)
		now := time.Now()
		binary.LittleEndian.PutUint16(p[0x0c:], uint16(now.Year()))
		p[0x0e], p[0x0f], p[0x10], p[0x11], p[0x12], p[0x13] = byte(now.Minute()), byte(now.Hour()), byte(now.Year()%100), byte(now.Weekday()), byte(now.Day()), byte(now.Month())
		binary.LittleEndian.PutUint16(p[0x1c:], uint16(c.LocalAddr().(*net.UDPAddr).Port))
		p[0x26] = 6
		sum := 0xbeaf
		for _, b := range p {
			sum += int(b)
		}
		binary.LittleEndian.PutUint16(p[0x20:], uint16(sum))
		for i := 0; i < 3; i++ {
			_, _ = c.WriteToUDP(p, &net.UDPAddr{IP: net.IPv4bcast, Port: 80})
			time.Sleep(150 * time.Millisecond)
		}
		_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
		buf := make([]byte, 1024)
		seen := map[string]bool{}
		for {
			n, a, err := c.ReadFromUDP(buf)
			if err != nil {
				return
			}
			if n < 0x40 || seen[a.IP.String()] {
				continue
			}
			seen[a.IP.String()] = true
			m := buf[0x3a:0x40]
			mu.Lock()
			out = append(out, foundDevice{Kind: "remote", IP: a.IP.String(), MAC: fmt.Sprintf("%x", []byte{m[5], m[4], m[3], m[2], m[1], m[0]}),
				Model: broadlinkModel(binary.LittleEndian.Uint16(buf[0x34:])), DevType: binary.LittleEndian.Uint16(buf[0x34:]), Locked: n > 0x7f && buf[0x7f] != 0})
			mu.Unlock()
		}
	}()
	wg.Wait()
	return out
}

func broadlinkModel(t uint16) string {
	switch t {
	case 0x2737, 0x278f, 0x27c2, 0x27c7, 0x27cc, 0x27cd, 0x27d0, 0x27d1, 0x27d3, 0x27de:
		return "RM mini 3"
	case 0x2712, 0x272a, 0x273d, 0x277c, 0x2783, 0x2787, 0x278b, 0x279d, 0x27a1, 0x27a6, 0x27a9:
		return "RM pro"
	}
	return fmt.Sprintf("Broadlink 0x%04x", t)
}

// An air conditioner, driven through a Broadlink: its remote sends the whole setting with every press (mode,
// temperature, fan), so each setting is one code. The codes are learned once, a row at a time: set the remote to
// the lowest temperature and press TEMP up, each press the next one. The AC can't say how it is, so its state here
// is what was last sent.

type homeAC struct {
	ID      string            `json:"id"`
	Name    string            `json:"name"`
	Remote  string            `json:"remote"`
	Modes   []string          `json:"modes"`  // of "cool", "dry", "fan", "auto", "heat"
	Fans    []string          `json:"fans"`   // of "auto", "low", "medium", "high"
	Swings  []string          `json:"swings"` // the swings it has: "vertical", "horizontal"
	Min     int               `json:"min"`
	Max     int               `json:"max"`
	Codes   map[string]string `json:"codes,omitempty"` // "off", or "cool/auto/24"
	State   acState           `json:"state"`
	Learned []string          `json:"learned"` // which settings have a code; for the page, which never gets the codes
	// Worked out: Vault understands this AC's messages (checked against Checked learned codes) and makes any
	// setting of a mode it has learned some of, swing included once one swing press is learned.
	WorkedOut bool `json:"workedOut,omitempty"`
	Checked   int  `json:"checked,omitempty"`
}

type acState struct {
	Power bool   `json:"power"`
	Mode  string `json:"mode"`
	Fan   string `json:"fan"`
	Temp  int    `json:"temp"`
	Swing string `json:"swing,omitempty"` // "", "vertical" or "horizontal"
}

var (
	acModes  = []string{"cool", "dry", "fan", "auto", "heat", "turbo"}
	acFans   = []string{"auto", "low", "medium", "high"}
	acSwings = []string{"vertical", "horizontal"}
)

// acSettingKey is the learned code a setting uses: fan only has a speed and no temperature, and turbo is one press.
// With swing on, the same settings again, each with its own code: "cool/auto/24@vertical".
func acSettingKey(s acState) string {
	k := fmt.Sprintf("%s/%s/%d", s.Mode, s.Fan, s.Temp)
	switch s.Mode {
	case "turbo":
		return "turbo"
	case "fan":
		k = "fan/" + s.Fan
	}
	if s.Swing != "" {
		k += "@" + s.Swing
	}
	return k
}

func (h *homeServer) acRoutes(mux *http.ServeMux, read func(*http.Request, any) error) {
	// Making one, or changing what it's set up for.
	mux.HandleFunc("POST /api/home/ac", func(w http.ResponseWriter, r *http.Request) {
		var req homeAC
		if err := read(r, &req); err != nil {
			homeErr(w, errors.New("That request wasn't understood."))
			return
		}
		req.Name = strings.TrimSpace(req.Name)
		if req.Name == "" || len(req.Name) > 40 {
			homeErr(w, errors.New("Give it a short name."))
			return
		}
		if req.Min < 16 || req.Max > 32 || req.Min > req.Max {
			homeErr(w, errors.New("Pick a temperature range between 16° and 32°."))
			return
		}
		req.Modes = slices.DeleteFunc(req.Modes, func(m string) bool { return !slices.Contains(acModes, m) })
		req.Fans = slices.DeleteFunc(req.Fans, func(f string) bool { return !slices.Contains(acFans, f) })
		req.Swings = slices.DeleteFunc(req.Swings, func(x string) bool { return !slices.Contains(acSwings, x) })
		if len(req.Modes) == 0 || len(req.Fans) == 0 {
			homeErr(w, errors.New("Pick at least one mode and one fan speed."))
			return
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		if !slices.ContainsFunc(h.data.Remotes, func(x homeRemote) bool { return x.ID == req.Remote }) {
			homeErr(w, errors.New("Pick the Broadlink the AC can see."))
			return
		}
		if i := slices.IndexFunc(h.data.ACs, func(a homeAC) bool { return a.ID == req.ID && req.ID != "" }); i >= 0 {
			a := &h.data.ACs[i]
			a.Name, a.Remote, a.Modes, a.Fans, a.Swings, a.Min, a.Max = req.Name, req.Remote, req.Modes, req.Fans, req.Swings, req.Min, req.Max
			req = *a
		} else {
			req.ID, req.Codes = RandomID(), map[string]string{}
			req.State = acState{Mode: req.Modes[0], Fan: req.Fans[0], Temp: min(max(24, req.Min), req.Max)}
			h.data.ACs = append(h.data.ACs, req)
		}
		_ = h.save()
		WriteJSONStatus(w, 200, req.forPage())
	})

	// Keeping what the Broadlink just heard as the code for one setting.
	mux.HandleFunc("POST /api/home/ac/keep", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			AC, Key string
			Last    bool // the last press heard, kept while listening for more
		}
		if err := read(r, &req); err != nil {
			homeErr(w, errors.New("That request wasn't understood."))
			return
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		i := slices.IndexFunc(h.data.ACs, func(a homeAC) bool { return a.ID == req.AC })
		if i < 0 {
			homeErr(w, errors.New("That AC isn't set up."))
			return
		}
		if !validACKey(h.data.ACs[i], req.Key) {
			homeErr(w, errors.New("That setting isn't one this AC is set up for."))
			return
		}
		code := h.learning.Code
		if req.Last {
			code = h.learning.Last
		} else if h.learning.State != "heard" {
			code = nil
		}
		if code == nil || h.learning.Remote != h.data.ACs[i].Remote {
			homeErr(w, errors.New("Nothing was heard to keep."))
			return
		}
		if h.data.ACs[i].Codes == nil {
			h.data.ACs[i].Codes = map[string]string{}
		}
		h.data.ACs[i].Codes[req.Key] = base64.StdEncoding.EncodeToString(code)
		h.learning.Last = nil
		h.learning.State, h.learning.Code = "", nil
		_ = h.save()
		WriteJSONStatus(w, 200, h.data.ACs[i].forPage())
	})

	// Setting it: the code for that setting is sent, and that's what it's taken to be now.
	mux.HandleFunc("POST /api/home/ac/set", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			AC string
			acState
		}
		if err := read(r, &req); err != nil {
			homeErr(w, errors.New("That request wasn't understood."))
			return
		}
		if err := h.setAC(req.AC, req.acState); err != nil {
			homeErr(w, err)
			return
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		i := slices.IndexFunc(h.data.ACs, func(a homeAC) bool { return a.ID == req.AC })
		WriteJSONStatus(w, 200, h.data.ACs[i].forPage())
	})
}

func validACKey(a homeAC, key string) bool {
	if key == "off" {
		return true
	}
	if key == "turbo" {
		return slices.Contains(a.Modes, "turbo")
	}
	if base, swing, ok := strings.Cut(key, "@"); ok {
		if !slices.Contains(a.Swings, swing) || base == "turbo" {
			return false
		}
		key = base
	}
	if fan, ok := strings.CutPrefix(key, "fan/"); ok {
		return slices.Contains(a.Modes, "fan") && slices.Contains(a.Fans, fan)
	}
	var mode, fan string
	var t int
	parts := strings.Split(key, "/")
	if len(parts) != 3 {
		return false
	}
	mode, fan = parts[0], parts[1]
	if _, err := fmt.Sscanf(parts[2], "%d", &t); err != nil {
		return false
	}
	return mode != "fan" && mode != "turbo" && slices.Contains(a.Modes, mode) && slices.Contains(a.Fans, fan) && t >= a.Min && t <= a.Max
}

func (h *homeServer) setAC(id string, s acState) error {
	h.mu.Lock()
	i := slices.IndexFunc(h.data.ACs, func(a homeAC) bool { return a.ID == id })
	if i < 0 {
		h.mu.Unlock()
		return errors.New("That AC isn't set up.")
	}
	a := h.data.ACs[i]
	h.mu.Unlock()
	if s.Mode == "" {
		s.Mode, s.Fan, s.Temp = a.State.Mode, a.State.Fan, a.State.Temp
	}
	key := "off"
	if s.Power {
		key = acSettingKey(s)
	}
	code, ok := a.Codes[key]
	if ok && !wellRecorded(code) {
		// Learned, but recorded badly (its checksum is wrong): the worked-out one, if there is one.
		if made, mok := a.generate(s); mok {
			code = made
		}
	}
	if !ok {
		// Not learned: made from the learned ones, if this AC's messages are understood.
		code, ok = a.generate(s)
	}
	if !ok {
		if !s.Power {
			return errors.New("Turning it off isn't set up yet: learn the Off press in its setup.")
		}
		return fmt.Errorf("%s at %d° with the fan on %s isn't set up yet.", strings.ToUpper(s.Mode[:1])+s.Mode[1:], s.Temp, s.Fan)
	}
	raw, err := base64.StdEncoding.DecodeString(code)
	if err != nil {
		return errors.New("That setting's code is damaged. Learn it again.")
	}
	if err := h.retry(func() error {
		b, err := h.remote(a.Remote)
		if err != nil {
			return err
		}
		return b.send(raw)
	}); err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if i := slices.IndexFunc(h.data.ACs, func(x homeAC) bool { return x.ID == id }); i >= 0 {
		if s.Power {
			h.data.ACs[i].State = s
		} else {
			h.data.ACs[i].State.Power = false
		}
		_ = h.save()
	}
	return nil
}

// forPage is the AC without its codes: which settings are learned, by name.
func (a homeAC) forPage() homeAC {
	out := a
	out.Learned = make([]string, 0, len(a.Codes))
	for k := range a.Codes {
		out.Learned = append(out.Learned, k)
	}
	slices.Sort(out.Learned)
	if L, ok := layoutOf(a); ok {
		out.WorkedOut, out.Checked = true, L.checked
	}
	out.Codes = nil
	return out
}

// Working out an AC's codes instead of learning every one. An AC remote sends its whole setting as one short
// message of bytes, the same layout every time: a byte for the temperature, one for the fan, flags for swing and
// power, some that are only the remote's clock, and a checksum. From the codes learned, Vault finds which byte is
// which; a setting not learned is then made from a learned one, changing only those bytes, in the learned code's own
// pulses. It's trusted only when it remakes the learned codes exactly.

// irFrame is a Broadlink infrared code read as the bytes it carries: where each bit's space is in the code, and the
// two lengths a space has.
type irFrame struct {
	code      []byte // the Broadlink code
	spaceAt   []int  // the offset in code of each data bit's space
	bytes     []byte // the message, first bit of each byte sent first
	zero, one byte   // a 0's and a 1's space, as the code writes them
}

// readFrame reads a learned code as its message: pairs of a pulse and a gap, a long gap a 1, up to the first
// very long gap, which ends the message.
func readFrame(b64 string) (irFrame, bool) {
	code, err := base64.StdEncoding.DecodeString(b64)
	if err != nil || len(code) < 8 || code[0] != 0x26 {
		return irFrame{}, false
	}
	n := int(code[2]) | int(code[3])<<8
	type tok struct {
		at  int
		val int
	}
	var toks []tok
	for i := 4; i < 4+n && i < len(code); i++ {
		v, at := int(code[i]), i
		if v == 0 {
			if i+2 >= len(code) {
				break
			}
			v = int(code[i+1])<<8 | int(code[i+2])
			i += 2
		}
		toks = append(toks, tok{at, v})
	}
	// In the code's units (about 30.5 µs): a gap over about 1.5 ms is a 1, over about 5 ms ends the message.
	const oneOver, endOver = 46, 150
	f := irFrame{code: code}
	var bits []byte
	for i := 0; i+1 < len(toks); i += 2 {
		gap := toks[i+1]
		if gap.val > endOver || len(bits) >= 256 {
			break
		}
		if code[gap.at] == 0 { // a long gap written in three bytes isn't a data bit this layout can change
			return irFrame{}, false
		}
		bit := byte(0)
		if gap.val > oneOver {
			bit = 1
			f.one = byte(gap.val)
		} else {
			f.zero = byte(gap.val)
		}
		bits = append(bits, bit)
		f.spaceAt = append(f.spaceAt, gap.at)
	}
	if len(bits) < 32 || f.zero == 0 || f.one == 0 {
		return irFrame{}, false
	}
	for i := 0; i+8 <= len(bits); i += 8 {
		var v byte
		for k := 0; k < 8; k++ {
			v = v<<1 | bits[i+k]
		}
		f.bytes = append(f.bytes, v)
	}
	return f, true
}

// with is the code with its message changed to msg, in the same pulses.
func (f irFrame) with(msg []byte) string {
	code := slices.Clone(f.code)
	for i, at := range f.spaceAt {
		if i/8 >= len(msg) {
			break
		}
		if msg[i/8]>>(7-i%8)&1 == 1 {
			code[at] = f.one
		} else {
			code[at] = f.zero
		}
	}
	return base64.StdEncoding.EncodeToString(code)
}

// acLayout is what Vault found out about one AC's messages.
type acLayout struct {
	size     int
	tempAt   int // the byte that is the temperature, plus tempBase
	tempBase int
	fanAt    int               // the byte that depends only on the fan speed (and mode)
	fanVals  map[string]byte   // its value for each mode and fan, "cool/auto"
	free     []int             // bytes that change with nothing set (the remote's clock): copied as they are
	swing    map[string][]byte // what turning each swing on changes, as a mask to XOR, by swing
	checked  int               // learned codes remade exactly from others
}

func ones(b []byte) byte {
	var s int
	for _, x := range b {
		s += int(x)
	}
	return byte(^s)
}

// layoutOf works out an AC's layout from its learned codes, or says it can't.
func layoutOf(a homeAC) (*acLayout, bool) {
	type sample struct {
		mode, fan, swing string
		temp             int
		f                irFrame
	}
	var all []sample
	for k, c := range a.Codes {
		base, swing, _ := strings.Cut(k, "@")
		parts := strings.Split(base, "/")
		if len(parts) != 3 {
			continue
		}
		t := 0
		for _, ch := range parts[2] {
			t = t*10 + int(ch-'0')
		}
		f, ok := readFrame(c)
		if !ok {
			continue
		}
		all = append(all, sample{parts[0], parts[1], swing, t, f})
	}
	if len(all) < 6 {
		return nil, false
	}
	// The usual message length, and those with a good checksum (the last byte, ones' complement of the rest).
	size := len(all[0].f.bytes)
	var good []sample
	for _, s := range all {
		b := s.f.bytes
		if len(b) == size && ones(b[:size-1]) == b[size-1] {
			good = append(good, s)
		}
	}
	if len(good) < len(all)*3/4 {
		return nil, false
	}
	L := &acLayout{size: size, tempAt: -1, fanAt: -1, fanVals: map[string]byte{}, swing: map[string][]byte{}}
	plain := slices.DeleteFunc(slices.Clone(good), func(s sample) bool { return s.swing != "" })
	// The temperature: the byte that is always the temperature plus the same number.
	for i := 0; i < size-1 && L.tempAt < 0; i++ {
		base := int(plain[0].f.bytes[i]) - plain[0].temp
		if slices.IndexFunc(plain, func(s sample) bool { return int(s.f.bytes[i])-s.temp != base }) < 0 {
			L.tempAt, L.tempBase = i, base
		}
	}
	// The fan: the byte, other than the temperature, that is the same whenever the mode and fan are, and differs
	// between fan speeds.
	for i := 0; i < size-1 && L.fanAt < 0; i++ {
		if i == L.tempAt {
			continue
		}
		vals, ok := map[string]byte{}, true
		for _, s := range plain {
			k := s.mode + "/" + s.fan
			if v, seen := vals[k]; seen && v != s.f.bytes[i] {
				ok = false
				break
			}
			vals[k] = s.f.bytes[i]
		}
		distinct := map[byte]bool{}
		for _, v := range vals {
			distinct[v] = true
		}
		if ok && len(distinct) == len(vals) && len(vals) > 1 {
			L.fanAt, L.fanVals = i, vals
		}
	}
	if L.tempAt < 0 || L.fanAt < 0 {
		return nil, false
	}
	// The clock: bytes that differ between codes for the same mode and fan other than the temperature byte.
	for i := 0; i < size-1; i++ {
		if i == L.tempAt || i == L.fanAt {
			continue
		}
		v := plain[0].f.bytes[i]
		if slices.IndexFunc(plain, func(s sample) bool { return s.f.bytes[i] != v }) >= 0 {
			L.free = append(L.free, i)
		}
	}
	// Swing: what a swing code changes from the same setting without it, outside the clock and the checksum.
	for _, s := range good {
		if s.swing == "" || L.swing[s.swing] != nil {
			continue
		}
		j := slices.IndexFunc(plain, func(p sample) bool { return p.mode == s.mode && p.fan == s.fan && p.temp == s.temp })
		if j < 0 {
			continue
		}
		mask := make([]byte, size)
		for i := 0; i < size-1; i++ {
			if !slices.Contains(L.free, i) {
				mask[i] = s.f.bytes[i] ^ plain[j].f.bytes[i]
			}
		}
		L.swing[s.swing] = mask
	}
	// Trusted only if it remakes what was learned: each code from another of a different temperature and fan.
	for _, s := range good {
		from := slices.IndexFunc(good, func(o sample) bool { return o.temp != s.temp && o.fan != s.fan && o.mode == s.mode && o.swing == "" })
		if from < 0 {
			continue
		}
		msg, ok := L.make(good[from].f.bytes, s.mode, s.fan, s.temp, s.swing)
		if !ok {
			return nil, false
		}
		for i := range msg {
			if i != size-1 && !slices.Contains(L.free, i) && msg[i] != s.f.bytes[i] {
				return nil, false
			}
		}
		L.checked++
	}
	return L, L.checked >= 5
}

// make is a message for a setting, from another one's: its temperature and fan bytes, swing, and checksum.
func (L *acLayout) make(from []byte, mode, fan string, temp int, swing string) ([]byte, bool) {
	fv, ok := L.fanVals[mode+"/"+fan]
	if !ok || len(from) != L.size {
		return nil, false
	}
	msg := slices.Clone(from)
	msg[L.tempAt] = byte(temp + L.tempBase)
	msg[L.fanAt] = fv
	// It's made from a code without swing, so swing is only ever turned on here.
	if swing != "" {
		mask, ok := L.swing[swing]
		if !ok {
			return nil, false
		}
		for i, m := range mask {
			msg[i] ^= m
		}
	}
	msg[L.size-1] = ones(msg[:L.size-1])
	return msg, true
}

// wellRecorded says whether a learned code reads as a whole message with a good checksum. Codes in another layout
// say yes: only one that reads as this kind of message and fails its own checksum is known to be bad.
func wellRecorded(b64 string) bool {
	f, ok := readFrame(b64)
	if !ok || len(f.bytes) < 4 {
		return true
	}
	return ones(f.bytes[:len(f.bytes)-1]) == f.bytes[len(f.bytes)-1] || len(f.bytes) != 10
}

// generate makes the code for a setting that wasn't learned, from one that was, if this AC's layout is known.
func (a homeAC) generate(s acState) (string, bool) {
	if !s.Power || s.Mode == "fan" || s.Mode == "turbo" {
		return "", false
	}
	L, ok := layoutOf(a)
	if !ok {
		return "", false
	}
	// From a code without swing, of the same mode, preferably the same fan.
	var from irFrame
	found := false
	for _, pref := range []string{s.Fan, ""} {
		for k, c := range a.Codes {
			if strings.Contains(k, "@") || !strings.HasPrefix(k, s.Mode+"/"+pref) {
				continue
			}
			if f, ok := readFrame(c); ok && len(f.bytes) == L.size && ones(f.bytes[:L.size-1]) == f.bytes[L.size-1] {
				from, found = f, true
				break
			}
		}
		if found {
			break
		}
	}
	if !found {
		return "", false
	}
	msg, ok := L.make(from.bytes, s.Mode, s.Fan, s.Temp, s.Swing)
	if !ok {
		return "", false
	}
	return from.with(msg), true
}
