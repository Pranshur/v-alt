package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The health check's own messages: a warning hovering around its line is said once; a serious problem's end is said.
func TestAlertMessagesStayQuiet(t *testing.T) {
	st := map[string]*alertState{}
	warm := []Alert{{Key: "drive-warm", Level: "warning", Title: "Drive is running warm"}}
	gone := []Alert{{Key: "drive-missing", Level: "critical", Title: "Drive not connected"}}
	n := int64(1_000_000)
	said := 0
	for i := 0; i < 6; i++ { // on, off, on, off… every few minutes
		if i%2 == 0 {
			said += len(reconcileAlerts(st, warm, n))
		} else {
			said += len(reconcileAlerts(st, nil, n))
		}
		n += 300
	}
	if said != 1 {
		t.Errorf("a warning flapping for half an hour: %d messages, want 1", said)
	}
	reconcileAlerts(st, gone, n)
	out := reconcileAlerts(st, nil, n+60)
	if len(out) != 1 || out[0].Title != "Drive connected again" {
		t.Errorf("a serious problem's end: %+v", out)
	}
}

func TestCPUSince(t *testing.T) {
	saved := filepath.Join(t.TempDir(), "cpu.json")
	now := cpuTimes{Busy: 100, Idle: 800, IOWait: 100}
	read := func() (cpuTimes, bool) { return now, true }
	if b, w := cpuSince(saved, read); b != nil || w != nil {
		t.Error("the first check has nothing to compare with")
	}
	now = cpuTimes{Busy: 200, Idle: 1500, IOWait: 300} // +100 busy, +700 idle, +200 waiting
	b, w := cpuSince(saved, read)
	if b == nil || w == nil || *b != 10 || *w != 20 {
		t.Errorf("got %v %v, want 10%% busy and 20%% waiting", b, w)
	}
	now = cpuTimes{Busy: 5, Idle: 50, IOWait: 1} // the Pi restarted: counters went back
	if b, _ := cpuSince(saved, read); b != nil {
		t.Error("a restart should give no figure rather than a wrong one")
	}
}

// The HTTPS certificate's end date is read from Tailscale's copy, and two weeks before, a warning says it isn't renewing.
func TestCertExpiry(t *testing.T) {
	dir := t.TempDir()
	if certExpiry(dir) != "" {
		t.Error("no certificate, no date")
	}
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	end := time.Now().Add(10 * 24 * time.Hour).Truncate(time.Second)
	der, _ := x509.CreateCertificate(rand.Reader, &x509.Certificate{SerialNumber: big.NewInt(1), NotAfter: end}, &x509.Certificate{SerialNumber: big.NewInt(1), NotAfter: end}, &key.PublicKey, key)
	_ = os.WriteFile(filepath.Join(dir, "example.ts.net.crt"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644)
	got := certExpiry(dir)
	if got != end.UTC().Format(time.RFC3339) {
		t.Fatalf("expiry: %q", got)
	}
	st := Status{CertExpiry: got, TailOnline: true}
	found := false
	for _, a := range BuildAlerts(&st, time.Now()) {
		found = found || a.Key == "https-cert"
	}
	if !found {
		t.Error("ten days left should warn")
	}
}

// A dip for a few seconds, while a drive spins up, isn't low power now; power still low a moment later is.
func TestPowerDipIsntLowNow(t *testing.T) {
	old, oldWait := readThrottled, powerRecheck
	defer func() { readThrottled, powerRecheck = old, oldWait }()
	powerRecheck = 0
	reads := []uint64{0x50005, 0x50000}
	readThrottled = func() (uint64, bool) {
		v := reads[0]
		if len(reads) > 1 {
			reads = reads[1:]
		}
		return v, true
	}
	if p := collectPower(); p.LowNow || p.SlowedNow || !p.LowSinceBoot {
		t.Errorf("a passing dip: %+v", p)
	}
	reads = []uint64{0x50005, 0x50005}
	if p := collectPower(); !p.LowNow {
		t.Errorf("still low a moment later: %+v", p)
	}
}

func TestAlertsAreRaisedOnceAndCleared(t *testing.T) {
	st := map[string]*alertState{}
	now := int64(1000)
	bad := []Alert{{Key: "drive-missing", Level: "critical", Title: "Drive missing"}}
	if got := reconcileAlerts(st, bad, now); len(got) != 1 {
		t.Fatalf("first: %d", len(got))
	}
	if got := reconcileAlerts(st, bad, now+300); len(got) != 0 {
		t.Fatalf("repeat notified: %d", len(got))
	}
	if got := reconcileAlerts(st, bad, now+90000); len(got) != 1 {
		t.Fatalf("daily reminder: %d", len(got))
	}
	got := reconcileAlerts(st, nil, now+90300)
	if len(got) != 1 || got[0].Title != "Drive connected again" || got[0].Level != "resolved" {
		t.Fatalf("resolved: %+v", got)
	}
	// One low-voltage reading is a spin-up dip, and only a second one in a row is worth a message.
	flicker := []Alert{{Key: "power-low", Level: "warning", Title: "Low voltage", AfterSeen: 2}}
	if got := reconcileAlerts(st, flicker, now); len(got) != 0 {
		t.Fatalf("flicker notified: %d", len(got))
	}
	if got := reconcileAlerts(st, flicker, now+300); len(got) != 1 {
		t.Fatalf("sustained: %d", len(got))
	}
}
