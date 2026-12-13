package home

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"vault/helpers"
)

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

func acKey(mode, fan string, temp int) string { return fmt.Sprintf("%s/%s/%d", mode, fan, temp) }

// acSettingKey is the learned code a setting uses: fan only has a speed and no temperature, and turbo is one press.
// With swing on, the same settings again, each with its own code: "cool/auto/24@vertical".
func acSettingKey(s acState) string {
	k := acKey(s.Mode, s.Fan, s.Temp)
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

// acCodeFor is the code for a setting: the one learned for it, or for a mode without a temperature (fan only,
// dry) the one learned at any temperature.
func (a homeAC) codeFor(s acState) (string, bool) {
	if !s.Power {
		c, ok := a.Codes["off"]
		return c, ok
	}
	c, ok := a.Codes[acSettingKey(s)]
	return c, ok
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
			req.ID, req.Codes = helpers.RandomID(), map[string]string{}
			req.State = acState{Mode: req.Modes[0], Fan: req.Fans[0], Temp: min(max(24, req.Min), req.Max)}
			h.data.ACs = append(h.data.ACs, req)
		}
		_ = h.save()
		helpers.WriteJSONStatus(w, 200, req.forPage())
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
		helpers.WriteJSONStatus(w, 200, h.data.ACs[i].forPage())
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
		helpers.WriteJSONStatus(w, 200, h.data.ACs[i].forPage())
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
	code, ok := a.codeFor(s)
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
