package main

import (
	"encoding/hex"
	"errors"
	"os"
	"testing"
)

// RunHome on the Pi only, against the real devices: VAULT_LIVE=1. Nothing it does is visible: the light is sent the
// colour it already has, and the remote is asked to learn and then only asked what it heard.
func TestLiveDevices(t *testing.T) {
	if os.Getenv("VAULT_LIVE") == "" {
		t.Skip("live devices only")
	}
	found := discover()
	t.Logf("found: %+v", found)
	for _, d := range found {
		switch d.Kind {
		case "remote":
			mac, _ := hex.DecodeString(d.MAC)
			raw := []byte{mac[5], mac[4], mac[3], mac[2], mac[1], mac[0]}
			b := newBroadlink(d.IP, raw, d.DevType)
			if err := b.auth(); err != nil {
				t.Fatalf("remote auth: %v", err)
			}
			t.Logf("remote signed in, id %d", b.id)
			if err := b.learn(); err != nil {
				t.Fatalf("learn: %v", err)
			}
			if _, err := b.heard(); !errors.Is(err, errNoCode) {
				t.Errorf("nothing pressed, so nothing heard: %v", err)
			}
		case "light":
			m := &magicHome{ip: d.IP}
			st, err := m.state()
			if err != nil {
				t.Fatalf("light state: %v", err)
			}
			t.Logf("light: %+v", st)
			if err := m.colour(st.R, st.G, st.B); err != nil {
				t.Fatalf("same colour again: %v", err)
			}
			after, err := m.state()
			if err != nil || after.RGB != st.RGB || after.On != st.On {
				t.Errorf("after: %+v %v", after, err)
			}
		}
	}
}
