package home

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// Against a real AC's learned codes (VAULT_AC_JSON, a copy of home.json): its layout is found, checked, and makes
// the swing code that was learned, from a code without swing.
func TestRealACLayout(t *testing.T) {
	p := os.Getenv("VAULT_AC_JSON")
	if p == "" {
		t.Skip("needs a copy of a real home.json")
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var d homeData
	if err := json.Unmarshal(b, &d); err != nil || len(d.ACs) == 0 {
		t.Fatal(err)
	}
	a := d.ACs[0]
	L, ok := layoutOf(a)
	if !ok {
		t.Fatal("layout not found")
	}
	t.Logf("temperature at byte %d (+%d), fan at byte %d %v, clock bytes %v, swing %v, checked %d", L.tempAt+1, L.tempBase, L.fanAt+1, L.fanVals, L.free, L.swing, L.checked)
	// Every learned setting, made from another, matches outside the clock bytes.
	for k, c := range a.Codes {
		if k == "off" || strings.Contains(k, "@") {
			continue
		}
		want, ok := readFrame(c)
		if !ok || len(want.bytes) != L.size || ones(want.bytes[:L.size-1]) != want.bytes[L.size-1] {
			continue // the one recorded badly
		}
		var s acState
		parts := strings.Split(k, "/")
		s.Power, s.Mode, s.Fan = true, parts[0], parts[1]
		for _, ch := range parts[2] {
			s.Temp = s.Temp*10 + int(ch-'0')
		}
		gotCode, ok := a.generate(s)
		if !ok {
			t.Fatalf("%s: not made", k)
		}
		got, _ := readFrame(gotCode)
		for i := range got.bytes {
			if !containsInt(L.free, i) && i != L.size-1 && got.bytes[i] != want.bytes[i] {
				t.Errorf("%s byte %d: %02x, learned %02x", k, i+1, got.bytes[i], want.bytes[i])
			}
		}
	}
}

func containsInt(xs []int, v int) bool {
	for _, x := range xs {
		if x == v {
			return true
		}
	}
	return false
}

// The setting that was recorded badly is made right, and a swing setting never learned is made from its one press.
func TestRealACMakesWhatWasntLearned(t *testing.T) {
	p := os.Getenv("VAULT_AC_JSON")
	if p == "" {
		t.Skip("needs a copy of a real home.json")
	}
	b, _ := os.ReadFile(p)
	var d homeData
	_ = json.Unmarshal(b, &d)
	a := d.ACs[0]
	for _, s := range []acState{{Power: true, Mode: "cool", Fan: "medium", Temp: 25}, {Power: true, Mode: "cool", Fan: "high", Temp: 22, Swing: "vertical"}} {
		code, ok := a.generate(s)
		if !ok {
			t.Fatalf("%+v not made", s)
		}
		f, _ := readFrame(code)
		if len(f.bytes) != 10 || f.bytes[3] != byte(s.Temp) || ones(f.bytes[:9]) != f.bytes[9] {
			t.Errorf("%+v: % x", s, f.bytes)
		}
		if (s.Swing == "vertical") != (f.bytes[2]&0x02 != 0) {
			t.Errorf("%+v: swing flag % x", s, f.bytes)
		}
		t.Logf("%+v -> % x", s, f.bytes)
	}
}
