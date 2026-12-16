package main

import (
	"strings"
	"testing"
	"time"
)

func TestNetDriveOptions(t *testing.T) {
	n := &NetRoot{root: "/mnt/nas", uid: 1000, gid: 1000}
	o := n.options(NetDrive{Host: "192.168.1.1", Share: "usb1"}, "/etc/vault/netdrives/x", "1.0")
	for _, want := range []string{"credentials=/etc/vault/netdrives/x", "vers=1.0", "uid=1000", "soft", "nofail"} {
		if !strings.Contains(o, want) {
			t.Errorf("%s lacks %s", o, want)
		}
	}
	if strings.Contains(o, "password") {
		t.Error("a password in the mount options")
	}
	if string(CredsText("", "p")) != "username=guest\npassword=p\n" {
		t.Error("no username: as a guest")
	}
}

func TestBackupSchedule(t *testing.T) {
	sc := BackupSchedule{Files: "daily", System: "weekly", Check: "monthly", FilesAt: 3, SystemAt: 4, Zone: "Asia/Kolkata"}
	loc := sc.zone()
	at := func(y int, m time.Month, d, h, min int) time.Time { return time.Date(y, m, d, h, min, 0, 0, loc) }
	last := at(2026, 11, 21, 3, 5).Unix()
	cases := []struct {
		every string
		hour  int
		now   time.Time
		want  time.Time
	}{
		{"daily", 3, at(2026, 11, 21, 10, 0), at(2026, 11, 22, 3, 0)},   // the next morning at 3
		{"daily", 22, at(2026, 11, 21, 10, 0), at(2026, 11, 21, 22, 0)}, // moved to 10 pm: tonight
		{"weekly", 4, at(2026, 11, 21, 10, 0), at(2026, 11, 28, 4, 0)},  // a week on, at 4
		{"monthly", 3, at(2026, 11, 21, 10, 0), at(2026, 12, 21, 3, 0)}, // 30 days on
	}
	for _, c := range cases {
		if got := sc.NextRun(last, c.every, c.hour, 0, c.now); !got.Equal(c.want) {
			t.Errorf("%s at %d: %v, want %v", c.every, c.hour, got, c.want)
		}
	}
	// Never run: at the next of its hour, or straight away if that hour passed today.
	if got := sc.NextRun(last, "daily", 21, 45, at(2026, 11, 21, 10, 0)); !got.Equal(at(2026, 11, 21, 21, 45)) {
		t.Errorf("to the minute: %v", got)
	}
	if got := sc.NextRun(0, "weekly", 4, 0, at(2026, 11, 21, 10, 0)); got.After(at(2026, 11, 21, 10, 0)) {
		t.Errorf("never run is due now: %v", got)
	}
	// The Pi was off at 3: the next hourly check after catches up.
	if at(2026, 11, 22, 7, 0).Before(sc.NextRun(last, "daily", 3, 0, at(2026, 11, 22, 7, 0))) {
		t.Error("a missed run isn't caught up")
	}
}
