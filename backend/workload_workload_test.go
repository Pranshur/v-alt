package main

import (
	"context"
	"testing"
	"time"
)

// pi is a made-up Pi: calm, cool and awake unless a test says otherwise.
type pi struct {
	cpu, load float64
	short     bool
	drive     int
	asleep    bool
	previews  int64
}

func (p *pi) workload() *Workload {
	return NewWorkload(Sensors{
		CPUTempC:    func() (float64, bool) { return p.cpu, true },
		Load1:       func() (float64, bool) { return p.load, true },
		PowerShort:  func() bool { return p.short },
		DriveTempC:  func() (int, bool) { return p.drive, p.drive > 0 },
		DriveAsleep: func() bool { return p.asleep },
		Previews:    func() int64 { return p.previews },
		Night:       func() bool { return true },
	})
}

// Long drive work keeps to the drive's temperature: started at 48 °C or cooler, paused at 54 °C or warmer, and
// after a pause for heat carries on only once back at 48.
func TestDriveTemperature(t *testing.T) {
	p := &pi{cpu: 50, load: 1}
	w := p.workload()
	for _, c := range []struct {
		drive       int
		start       bool
		pauseReason string
	}{
		{40, true, ""}, {48, true, ""}, {49, false, ""}, {53, false, ""}, {54, false, "hot"},
	} {
		p.drive = c.drive
		if w.Quiet() != c.start {
			t.Errorf("at %d °C, starting: %v", c.drive, !c.start)
		}
		if got := w.PauseReason(false); got != c.pauseReason {
			t.Errorf("at %d °C, pausing for %q, want %q", c.drive, got, c.pauseReason)
		}
	}
	p.drive = 50
	if w.MayResume("hot") {
		t.Error("after heat, carries on only at 48 °C or cooler")
	}
	p.drive = 48
	if !w.MayResume("hot") {
		t.Error("cooled down: carries on")
	}
}

// The Pi itself: hot, busy or short on power stops new work; running work only steps aside past a higher load.
func TestPiRules(t *testing.T) {
	p := &pi{cpu: 50, load: 1}
	w := p.workload()
	if !w.Quiet() {
		t.Fatal("calm Pi")
	}
	p.load = 3
	if w.Quiet() || w.PauseReason(false) != "" {
		t.Error("load 3: nothing new starts, running work carries on")
	}
	p.load = 7
	if w.PauseReason(false) != "busy" {
		t.Error("load 7: running work steps aside")
	}
	p.load, p.cpu = 1, 70
	if w.Quiet() || w.PauseReason(false) != "busy" {
		t.Error("a hot processor")
	}
	p.cpu, p.short = 50, true
	if w.Quiet() || w.PauseReason(false) != "busy" {
		t.Error("short on power")
	}
	p.short, p.asleep = false, true
	if w.Quiet() {
		t.Error("the drive asleep isn't woken for long work")
	}
	p.asleep, p.previews = false, 1
	if w.Quiet() || w.PauseReason(false) != "previews" {
		t.Error("someone browsing")
	}
	p.previews = 0
	if w.PauseReason(true) != "disk" {
		t.Error("something else reading the drive")
	}
}

// Someone watching holds long work back, until a while after the film stops.
func TestWatching(t *testing.T) {
	p := &pi{cpu: 50, load: 1}
	w := p.workload()
	done := w.Streaming()
	if !w.Watching() || w.Quiet() || w.PauseReason(false) != "watching" {
		t.Fatal("playing")
	}
	done()
	if !w.Watching() {
		t.Error("players pause between requests: still watching just after")
	}
	w.lastStream.Store(time.Now().Add(-3 * time.Minute).Unix())
	if w.Watching() {
		t.Error("watching long after it stopped")
	}
}

// One long job at a time; waiting for the lane ends with the caller's context.
func TestHeavyLane(t *testing.T) {
	w := (&pi{}).workload()
	release, ok := w.Take(context.Background())
	if !ok {
		t.Fatal("free lane")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, ok := w.Take(ctx); ok {
		t.Fatal("two at once")
	}
	release()
	if r, ok := w.Take(context.Background()); !ok {
		t.Fatal("given back")
	} else {
		r()
	}
}

func TestCommand(t *testing.T) {
	if got := Command(Idle, "ffprobe"); got[0] != "nice" || got[len(got)-1] != "ffprobe" {
		t.Errorf("%v", got)
	}
}
