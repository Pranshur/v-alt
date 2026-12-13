package home

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeLight answers like a Magic Home addressable controller and records the colours it's sent.
func fakeLight(t *testing.T) (ip string, got func() [][]byte) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	old := mhPort
	mhPort = port
	t.Cleanup(func() { mhPort = old })
	var mu sync.Mutex
	var msgs [][]byte
	r, g, b, on, mode, px := byte(0), byte(111), byte(222), byte(0x23), byte(0x61), 30
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				buf := make([]byte, 256)
				for {
					_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
					n, err := c.Read(buf)
					if err != nil {
						return
					}
					m := append([]byte(nil), buf[:n]...)
					mu.Lock()
					msgs = append(msgs, m)
					// What a newer controller is asked, by the message in its frame.
					cmd := byte(0)
					if m[0] == 0xb0 && len(m) > 10 {
						cmd = m[10]
					}
					switch cmd {
					case 0x41:
						r, g, b, mode = m[12], m[13], m[14], 0x61
					case 0x59:
						mode = 0x24
					case 0x42:
						mode = 0x25
					case 0x62:
						px = int(m[11])<<8 | int(m[12])
					}
					if cmd == 0x63 {
						st := []byte{0x00, 0x63, byte(px >> 8), byte(px), 0x00, 0x01, 0x01, 0x03, byte(px), 0x01}
						mu.Unlock()
						_, _ = c.Write(append(st, mhSum(st)))
						continue
					}
					if i := bytes.Index(m, []byte{0x71}); i >= 0 && len(m) > i+1 && m[0] == 0xb0 {
						on = m[i+1]
					}
					st := []byte{0x81, 0xa3, on, mode, 0x01, 0x01, r, g, b, 0, 3, 0, 0x1e}
					mu.Unlock()
					if m[0] == 0x81 {
						_, _ = c.Write(append(st, mhSum(st)))
					}
				}
			}(c)
		}
	}()
	return "127.0.0.1", func() [][]byte { mu.Lock(); defer mu.Unlock(); return msgs }
}

func TestHomeLightsAndSchedules(t *testing.T) {
	ip, msgs := fakeLight(t)
	h := &homeServer{state: t.TempDir(), remotes: map[string]*broadlink{}, lights: map[string]*magicHome{}}
	h.data.Lights = []homeLight{{ID: "l1", Name: "Light 1", IP: ip, MAC: "aa", Model: "AK001"}}
	h.data.Remotes = []homeRemote{{ID: "r1", Name: "Remote", IP: "127.0.0.1", MAC: "0a1b2c3d4e5f", DevType: 0x2737}}
	srv := httptest.NewServer(h.routes())
	defer srv.Close()
	call := func(method, path, body string) (int, map[string]any) {
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(res.Body).Decode(&out)
		return res.StatusCode, out
	}

	code, all := call("GET", "/api/home", "")
	if code != 200 || len(all["states"].([]any)) != 1 || all["states"].([]any)[0].(map[string]any)["rgb"] != "#006fde" {
		t.Fatalf("home: %d %v", code, all)
	}
	// A colour at half brightness: the colour at full strength, scaled.
	if code, st := call("POST", "/api/home/light", `{"light":"l1","rgb":"#ff8000","brightness":50}`); code != 200 || st["rgb"] != "#7f4000" {
		t.Errorf("colour: %d %v", code, st)
	}
	wrapped := 0
	for _, m := range msgs() {
		if len(m) > 0 && m[0] == 0xb0 {
			wrapped++
			if mhSum(m[:len(m)-1]) != m[len(m)-1] {
				t.Errorf("frame checksum: % x", m)
			}
		}
	}
	if wrapped < 2 {
		t.Errorf("colour and power, each in the newer controllers' frame: %d", wrapped)
	}
	if code, _ := call("POST", "/api/home/light", `{"light":"l1","rgb":"red"}`); code == 200 {
		t.Error("a colour that isn't one")
	}
	// Nothing heard, nothing kept.
	if !strings.Contains(fmtJSON(all), `"buttons":[]`) || !strings.Contains(fmtJSON(all), `"schedules":[]`) {
		t.Errorf("nothing learned yet is an empty list: %v", all)
	}
	if code, _ := call("POST", "/api/home/buttons", `{"remote":"r1","group":"TV","label":"Power"}`); code == 200 {
		t.Error("a button kept with nothing heard")
	}
	h.learning.Remote, h.learning.State, h.learning.Code = "r1", "heard", []byte{0x26, 0x00, 0x10, 0x00, 0x01}
	code, btn := call("POST", "/api/home/buttons", `{"remote":"r1","group":"TV","label":"Power"}`)
	if code != 200 || btn["code"] != nil || btn["label"] != "Power" {
		t.Fatalf("button: %d %v", code, btn)
	}
	if _, all := call("GET", "/api/home", ""); strings.Contains(fmtJSON(all), "JgAQ") {
		t.Error("learned codes are kept on the NAS, not sent to the page")
	}
	// Schedules: a name, a time, and something to do.
	if code, _ := call("POST", "/api/home/schedule", `{"name":"","at":"19:00","action":{"light":"l1"}}`); code == 200 {
		t.Error("a schedule with no name")
	}
	code, s := call("POST", "/api/home/schedule", `{"name":"Evening","at":"7:5","zone":"Asia/Calcutta","enabled":true,"days":[1,2],"action":{"light":"l1","power":true}}`)
	if code != 200 || s["at"] != "07:05" || s["id"] == "" {
		t.Fatalf("schedule: %d %v", code, s)
	}
	loc, _ := time.LoadLocation("Asia/Calcutta")
	mon := time.Date(2026, 11, 23, 7, 5, 30, 0, loc) // a Monday
	sc := homeSchedule{At: "07:05", Zone: "Asia/Calcutta", Days: []int{1, 2}}
	if !scheduleDue(sc, mon) || scheduleDue(sc, mon.Add(time.Minute)) || scheduleDue(sc, mon.AddDate(0, 0, 2)) {
		t.Error("due at its minute, on its days only")
	}
	sc.Last = mon.Unix()
	if scheduleDue(sc, mon.Add(20*time.Second)) {
		t.Error("runs once in its minute")
	}
	// Buttons: renamed, moved to another group, put in order.
	h.data.Buttons = append(h.data.Buttons, homeButton{ID: "b2", Remote: "r1", Group: "TV", Label: "Mute", Code: "AQ=="}, homeButton{ID: "b3", Remote: "r1", Group: "Fan", Label: "Speed", Code: "AQ=="}, homeButton{ID: "b4", Remote: "r1", Group: "TV", Label: "Vol +", Code: "AQ=="})
	first := h.data.Buttons[0].ID
	if code, _ := call("POST", "/api/home/order", `{"ids":["b4","b2","`+first+`"]}`); code != 200 {
		t.Fatal("order")
	}
	var order []string
	for _, b := range h.data.Buttons {
		order = append(order, b.Label)
	}
	if strings.Join(order, ",") != "Vol +,Mute,Speed,Power" {
		t.Errorf("TV's buttons reordered, the fan's left in place: %v", order)
	}
	if code, _ := call("POST", "/api/home/rename", `{"id":"b2","name":"Mute TV","group":"Living room TV"}`); code != 200 || h.data.Buttons[1].Label != "Mute TV" || h.data.Buttons[1].Group != "Living room TV" {
		t.Errorf("rename a button: %+v", h.data.Buttons[1])
	}
	if code, _ := call("POST", "/api/home/rename", `{"id":"l1","name":"Desk strip"}`); code != 200 || h.data.Lights[0].Name != "Desk strip" {
		t.Error("rename")
	}
}

func fmtJSON(v any) string { b, _ := json.Marshal(v); return string(b) }

func TestHomeAC(t *testing.T) {
	h := &homeServer{state: t.TempDir(), remotes: map[string]*broadlink{}, lights: map[string]*magicHome{}}
	h.data.Remotes = []homeRemote{{ID: "r1", Name: "Remote", IP: "127.0.0.1", MAC: "0a1b2c3d4e5f", DevType: 0x2737}}
	srv := httptest.NewServer(h.routes())
	defer srv.Close()
	call := func(path, body string) (int, map[string]any) {
		res, err := http.Post(srv.URL+path, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(res.Body).Decode(&out)
		return res.StatusCode, out
	}
	for _, bad := range []string{`{"name":"","remote":"r1","modes":["cool"],"fans":["auto"],"min":18,"max":26}`,
		`{"name":"AC","remote":"r1","modes":["cool"],"fans":["auto"],"min":10,"max":26}`,
		`{"name":"AC","remote":"r1","modes":["blast"],"fans":["auto"],"min":18,"max":26}`,
		`{"name":"AC","remote":"nope","modes":["cool"],"fans":["auto"],"min":18,"max":26}`} {
		if code, _ := call("/api/home/ac", bad); code == 200 {
			t.Errorf("taken: %s", bad)
		}
	}
	code, ac := call("/api/home/ac", `{"name":"Bedroom AC","remote":"r1","modes":["cool","dry"],"fans":["auto","medium"],"min":18,"max":26}`)
	if code != 200 || ac["id"] == "" {
		t.Fatalf("make: %d %v", code, ac)
	}
	id := ac["id"].(string)
	// What the Broadlink heard is kept for one setting, and only for a setting it's set up for.
	h.learning.Remote, h.learning.State, h.learning.Code = "r1", "heard", []byte{1, 2, 3}
	if code, _ := call("/api/home/ac/keep", `{"ac":"`+id+`","key":"heat/auto/30"}`); code == 200 {
		t.Error("a setting it isn't set up for")
	}
	code, ac = call("/api/home/ac/keep", `{"ac":"`+id+`","key":"cool/auto/24"}`)
	if code != 200 || fmtJSON(ac["learned"]) != `["cool/auto/24"]` || ac["codes"] != nil {
		t.Fatalf("keep: %d %v", code, ac)
	}
	if code, _ := call("/api/home/ac/keep", `{"ac":"`+id+`","key":"off"}`); code == 200 {
		t.Error("kept twice from one press")
	}
	// A setting not learned yet says so, plainly.
	code, out := call("/api/home/ac/set", `{"ac":"`+id+`","power":true,"mode":"cool","fan":"auto","temp":25}`)
	if code == 200 || !strings.Contains(fmt.Sprint(out["error"]), "Cool at 25° with the fan on auto isn't set up yet") {
		t.Errorf("not learned: %d %v", code, out)
	}
	code, out = call("/api/home/ac/set", `{"ac":"`+id+`","power":false}`)
	if code == 200 || !strings.Contains(fmt.Sprint(out["error"]), "Off press") {
		t.Errorf("off not learned: %d %v", code, out)
	}
	if !validACKey(h.data.ACs[0], "dry/medium/18") || validACKey(h.data.ACs[0], "cool/high/20") || validACKey(h.data.ACs[0], "cool/auto/27") {
		t.Error("settings it's set up for")
	}
	// Fan only has speeds and no temperatures; turbo is one press.
	fanAC := homeAC{Modes: []string{"cool", "fan", "turbo"}, Fans: []string{"low", "high"}, Min: 18, Max: 26}
	if !validACKey(fanAC, "fan/low") || validACKey(fanAC, "fan/low/24") || !validACKey(fanAC, "turbo") || validACKey(h.data.ACs[0], "turbo") {
		t.Error("fan speeds and turbo")
	}
	swingAC := homeAC{Modes: []string{"cool", "fan"}, Fans: []string{"auto"}, Swings: []string{"vertical"}, Min: 18, Max: 26}
	if !validACKey(swingAC, "cool/auto/24@vertical") || validACKey(swingAC, "cool/auto/24@horizontal") || !validACKey(swingAC, "fan/auto@vertical") || validACKey(fanAC, "cool/low/24@vertical") {
		t.Error("the same settings again with swing on, for the swings it has")
	}
	if acSettingKey(acState{Power: true, Mode: "cool", Fan: "auto", Temp: 22, Swing: "vertical"}) != "cool/auto/22@vertical" {
		t.Error("swing's codes")
	}
	if acSettingKey(acState{Power: true, Mode: "fan", Fan: "high", Temp: 24}) != "fan/high" || acSettingKey(acState{Power: true, Mode: "turbo"}) != "turbo" {
		t.Error("the code a fan or turbo setting uses")
	}
	// The last press heard while listening again is kept on asking.
	h.learning.State, h.learning.Code, h.learning.Last = "waiting", nil, []byte{9, 9}
	if code, ac := call("/api/home/ac/keep", `{"ac":"`+id+`","key":"off","last":true}`); code != 200 || !strings.Contains(fmtJSON(ac["learned"]), "off") {
		t.Errorf("keep the last press: %d %v", code, ac)
	}
}

// A strip shows a look: colours split or blended along all its LEDs, moving or still, or one of its own effects;
// dimming dims the look, a colour ends it, and looks can be kept.
func TestHomeLooks(t *testing.T) {
	ip, msgs := fakeLight(t)
	h := &homeServer{state: t.TempDir(), remotes: map[string]*broadlink{}, lights: map[string]*magicHome{}}
	h.data.Lights = []homeLight{{ID: "l1", Name: "Strip", IP: ip, MAC: "aa", Model: "AK001"}}
	srv := httptest.NewServer(h.routes())
	defer srv.Close()
	call := func(path, body string) (int, map[string]any) {
		res, err := http.Post(srv.URL+path, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(res.Body).Decode(&out)
		return res.StatusCode, out
	}
	last := func(cmd byte) []byte {
		all := msgs()
		for i := len(all) - 1; i >= 0; i-- {
			if m := all[i]; len(m) > 10 && m[0] == 0xb0 && m[10] == cmd {
				return m[10 : len(m)-1]
			}
		}
		return nil
	}

	// Its length, as tide seekers: the controller is told, and its last LED lit to check against.
	if code, _ := call("/api/home/light", `{"light":"l1","pixels":40}`); code != 200 {
		t.Fatal("strip length")
	}
	if c := last(0x62); c == nil || int(c[1])<<8|int(c[2]) != 40 || c[4] != 1 || c[5] != 0x01 || c[6] != 0x03 {
		t.Errorf("length kept with its chip and colour order: % x", c)
	}
	if row := last(0x59); row == nil || len(row) != 3+40*3+5+1 || row[3+39*3] != 255 || row[3] != 40 {
		t.Errorf("its last LED lit red, the rest dim: % x", row)
	}
	if h.data.Lights[0].Pixels != 40 {
		t.Error("the length is remembered")
	}

	// Half red, half blue, still.
	code, st := call("/api/home/light", `{"light":"l1","look":{"colours":["#ff0000","#0000ff"]},"brightness":100}`)
	row := last(0x59)
	if code != 200 || row == nil || row[3] != 255 || row[3+19*3] != 255 || row[3+20*3+2] != 255 || row[3+39*3+2] != 255 || row[3+40*3+2] != 1 {
		t.Fatalf("a 50-50 split along 40 LEDs, still: %d %v % x", code, st, row)
	}
	if look, _ := st["look"].(map[string]any); look == nil || look["level"] != float64(100) {
		t.Errorf("the light says it shows the look: %v", st)
	}
	// Dimmed: the same look at a quarter.
	call("/api/home/light", `{"light":"l1","brightness":25}`)
	if row := last(0x59); row == nil || row[3] != 64 || row[3+39*3+2] != 64 {
		t.Errorf("dimming dims the look: % x", row)
	}
	// Blended and flowing: from red to blue and round to red again, moving at its speed.
	call("/api/home/light", `{"light":"l1","look":{"colours":["#ff0000","#0000ff"],"blend":true,"motion":"flow","speed":70}}`)
	row = last(0x59)
	if row == nil || row[3] != 255 || row[3+20*3+2] != 255 || row[3+10*3] < 100 || row[3+10*3+2] < 100 || row[3+40*3+2] != 2 || row[3+40*3+3] != 70 {
		t.Errorf("a flowing blend: % x", row)
	}
	// The light's own effect.
	call("/api/home/light", `{"light":"l1","look":{"effect":37,"speed":40},"brightness":80}`)
	if fx := last(0x42); fx == nil || fx[1] != 37 || fx[2] != 40 || fx[3] != 80 {
		t.Errorf("effect 37: % x", fx)
	}
	for _, bad := range []string{`{"colours":[]}`, `{"colours":["red"]}`, `{"colours":["#ff0000"],"motion":"spin"}`, `{"effect":101}`} {
		if code, _ := call("/api/home/light", `{"light":"l1","look":`+bad+`}`); code == 200 {
			t.Errorf("accepted the look %s", bad)
		}
	}
	// One colour ends the look.
	_, st = call("/api/home/light", `{"light":"l1","rgb":"#00ff00"}`)
	if st["look"] != nil || h.data.Lights[0].Look != nil {
		t.Errorf("a colour ends the look: %v", st)
	}

	// Keeping a look, renaming it, removing it.
	code, saved := call("/api/home/saved", `{"name":"Evening","colours":["#ff2a00","#ff9a00"],"blend":true,"motion":"flow","speed":20}`)
	if code != 200 || saved["id"] == "" || saved["name"] != "Evening" || len(h.data.Saved) != 1 || !h.data.Saved[0].Blend {
		t.Fatalf("saved: %d %v", code, saved)
	}
	if code, _ := call("/api/home/saved", `{"name":"","colours":["#ff0000"]}`); code == 200 {
		t.Error("a look needs a name")
	}
	call("/api/home/rename", `{"id":"`+saved["id"].(string)+`","name":"Dusk"}`)
	res, _ := http.Get(srv.URL + "/api/home")
	var all map[string]any
	_ = json.NewDecoder(res.Body).Decode(&all)
	res.Body.Close()
	if s, _ := all["saved"].([]any); len(s) != 1 || s[0].(map[string]any)["name"] != "Dusk" || s[0].(map[string]any)["colours"] == nil {
		t.Errorf("saved looks, in the house: %v", all["saved"])
	}
	call("/api/home/remove", `{"id":"`+saved["id"].(string)+`"}`)
	if len(h.data.Saved) != 0 {
		t.Error("removing a saved look")
	}
}
