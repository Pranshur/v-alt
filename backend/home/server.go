// Package home is `vault home`: the house's devices (lights, infrared remotes and the AC learned from them) and
// schedules. It's its own small service because it needs the home network and Vault is kept off it; Vault passes
// /api/home/ through to it on this machine only.
package home

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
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

	"vault/helpers"
	"vault/install"
)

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

func Run(args []string) {
	fl := flag.NewFlagSet("home", flag.ExitOnError)
	state := fl.String("state", install.HomeState, "where the house's devices and learned buttons are kept")
	addr := fl.String("addr", install.HomeAddr, "where V-alt reaches this; this machine only")
	_ = fl.Parse(args)
	h := &homeServer{state: *state, remotes: map[string]*broadlink{}, lights: map[string]*magicHome{}}
	helpers.ReadJSONFile(filepath.Join(*state, homeFile), &h.data)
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
	log.Printf("home on %s", *addr)
	<-ctx.Done()
	shut, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(shut)
	h.mu.Lock() // a schedule's save, finished
	log.Print("home stopped")
}

func (h *homeServer) save() error {
	b, _ := json.MarshalIndent(h.data, "", " ")
	return helpers.WriteFileAtomic(filepath.Join(h.state, homeFile), b, 0o600)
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
			h.data.Lights = append(h.data.Lights, homeLight{ID: helpers.RandomID(), Name: fmt.Sprintf("Light %d", len(h.data.Lights)+1), IP: f.IP, MAC: f.MAC, Model: f.Model})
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
			h.data.Remotes = append(h.data.Remotes, homeRemote{ID: helpers.RandomID(), Name: name, IP: f.IP, MAC: f.MAC, Model: f.Model, DevType: f.DevType})
			added++
		}
	}
	_ = h.save()
	return added
}

// lookAgain searches the home network for devices that have moved, unless it did within the last minute.
func (h *homeServer) lookAgain() {
	h.mu.Lock()
	if time.Since(h.lookedAt) < time.Minute {
		h.mu.Unlock()
		return
	}
	h.lookedAt = time.Now()
	h.mu.Unlock()
	go h.merge(discover())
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
		return m.effect(l.Effect, speed, l.Level)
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

func (h *homeServer) do(a homeAction) error {
	if a.AC != "" && a.ACState != nil {
		return h.setAC(a.AC, *a.ACState)
	}
	if a.Button != "" {
		return h.press(a.Button)
	}
	if a.Light != "" {
		return h.setLight(a.Light, a)
	}
	return errors.New("Nothing to do.")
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
			if err := h.do(s.Action); err != nil {
				log.Printf("home: %s: %v", s.Name, err)
			}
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
	helpers.WriteJSONStatus(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
}

func (h *homeServer) routes() http.Handler {
	mux := http.NewServeMux()
	read := func(r *http.Request, v any) error {
		return helpers.ReadJSON(r, v)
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
				h.lookAgain()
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
		helpers.WriteJSONStatus(w, 200, out)
	})

	h.acRoutes(mux, read)
	mux.HandleFunc("POST /api/home/discover", func(w http.ResponseWriter, r *http.Request) {
		found := discover()
		added := h.merge(found)
		helpers.WriteJSONStatus(w, 200, map[string]any{"found": len(found), "added": added})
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
		helpers.WriteJSONStatus(w, 200, h.withLook(a.Light, st))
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
		helpers.WriteJSONStatus(w, 200, map[string]string{"state": "waiting"})
	})
	mux.HandleFunc("GET /api/home/learn", func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		helpers.WriteJSONStatus(w, 200, h.learning)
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
		btn := homeButton{ID: helpers.RandomID(), Remote: req.Remote, Group: req.Group, Label: req.Label, Code: base64.StdEncoding.EncodeToString(h.learning.Code)}
		h.data.Buttons = append(h.data.Buttons, btn)
		h.learning.State, h.learning.Code = "", nil
		if err := h.save(); err != nil {
			homeErr(w, err)
			return
		}
		btn.Code = ""
		helpers.WriteJSONStatus(w, 200, btn)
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
		helpers.WriteJSONStatus(w, 200, map[string]bool{"ok": true})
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
		helpers.WriteJSONStatus(w, 200, map[string]bool{"ok": true})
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
		helpers.WriteJSONStatus(w, 200, map[string]bool{"ok": true})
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
		helpers.WriteJSONStatus(w, 200, map[string]bool{"ok": true})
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
		req.ID = helpers.RandomID()
		h.data.Saved = append(h.data.Saved, req)
		_ = h.save()
		helpers.WriteJSONStatus(w, 200, req)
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
		helpers.WriteJSONStatus(w, 200, map[string]bool{"ok": true})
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
			s.ID = helpers.RandomID()
			h.data.Schedules = append(h.data.Schedules, s)
		}
		_ = h.save()
		helpers.WriteJSONStatus(w, 200, s)
	})
	return mux
}
