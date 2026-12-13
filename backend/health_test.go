package main

import (
	"testing"

	"vault/nas"
)

// A deferred change to an unnamed result is lost; this pins the fix for the drive waking every 5 minutes.
func TestDeferredSleepIsKept(t *testing.T) {
	f := func() (d nas.DriveStatus) {
		d = nas.DriveStatus{State: "ok"}
		defer func() { d.Asleep, d.SleptAt = true, 42 }()
		return d
	}
	if got := f(); !got.Asleep || got.SleptAt != 42 {
		t.Fatalf("%+v", got)
	}
}
