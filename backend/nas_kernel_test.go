package main

import "testing"

func TestNewerKernel(t *testing.T) {
	installed := []string{"6.18.50+rpt-rpi-v7", "6.18.60+rpt-rpi-v7", "6.18.65+rpt-rpi-v7", "6.18.70+rpt-rpi-v8"}
	for _, c := range []struct {
		running string
		want    bool
	}{
		{"6.18.60+rpt-rpi-v7", true},  // 6.18.65 installed, not running yet
		{"6.18.65+rpt-rpi-v7", false}, // the newest is running (a newer one of another kind doesn't count)
		{"6.19.1+rpt-rpi-v7", false},
		{"6.12.25-amd64", false}, // nothing installed of its kind
		{"weird", false},
	} {
		if got := newerKernel(c.running, installed); got != c.want {
			t.Errorf("%s: %v, want %v", c.running, got, c.want)
		}
	}
	if !newerKernel("6.12.25-amd64", []string{"6.12.25-amd64", "6.12.30-amd64"}) {
		t.Error("Debian's own kernels: 6.12.30 is newer")
	}
}
