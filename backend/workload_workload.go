// Package workload is the Pi's rules for long drive work: repackaging films, putting subtitles inside them,
// trickplay frames, previews made ahead. A Pi 2 shares one power supply with its USB drive, and heavy drive work
// at the wrong moment has made the drive drop off and the Pi freeze. So long work runs one job at a time (the heavy
// lane), starts only when the Pi is calm and nobody is watching, and steps aside when that changes.
//
// The rules read the Pi through Sensors: the real ones on the Pi, made-up ones in tests.
package main

import (
	"context"
	"sync/atomic"
	"time"
)

// The drive: long work starts only at StartDriveMax °C or cooler, and pauses once it reaches StopDriveTemp, so a
// drive in a warm case cools between jobs rather than climbing to its limit (55 °C).
const (
	StartDriveMax = 48
	StopDriveTemp = 54
)

// The Pi: how busy it may be (its 1-minute load) for long work to start, and for work already running (which raises
// the load itself) to carry on; and how hot its processor may get.
const (
	startLoad = 2.5
	keepLoad  = 6
	maxCPUC   = 65
)

// watchingFor is how long after the last request for a film someone still counts as watching: players pause
// between requests.
const watchingFor = 2 * time.Minute

// Sensors are what the rules read. Each says false when it can't tell, and the rules then don't hold anything back.
type Sensors struct {
	CPUTempC    func() (float64, bool)
	Load1       func() (float64, bool)
	PowerShort  func() bool        // the supply has dipped too low: heavy disk work can freeze the Pi
	DriveTempC  func() (int, bool) // as the health check last read it
	DriveAsleep func() bool        // spun down, as the health check last saw it
	Previews    func() int64       // thumbnails being made now for someone browsing
	Night       func() bool        // the night window (1 to 7 in the morning) the nightly jobs keep to
}

// Workload holds the heavy lane and who is watching, and answers the rules.
type Workload struct {
	Sensors    Sensors
	heavy      chan struct{}
	streams    atomic.Int64
	lastStream atomic.Int64
}

func NewWorkload(s Sensors) *Workload {
	return &Workload{Sensors: s, heavy: make(chan struct{}, 1)}
}

// Take waits for the heavy lane; release gives it back. ok is false if ctx ended first.
func (w *Workload) Take(ctx context.Context) (release func(), ok bool) {
	select {
	case w.heavy <- struct{}{}:
		return func() { <-w.heavy }, true
	case <-ctx.Done():
		return func() {}, false
	}
}

// Streaming notes that a film is being sent to someone, until done is called.
func (w *Workload) Streaming() (done func()) {
	w.streams.Add(1)
	return func() {
		w.streams.Add(-1)
		w.lastStream.Store(time.Now().Unix())
	}
}

// Watching says someone is playing or downloading a file, or was a moment ago.
func (w *Workload) Watching() bool {
	return w.streams.Load() > 0 || time.Since(time.Unix(w.lastStream.Load(), 0)) < watchingFor
}

// Night says whether it's the nightly jobs' window.
func (w *Workload) Night() bool { return w.Sensors.Night() }

// Quiet says long drive work may start: the Pi is calm, the drive awake, and nobody watching or browsing.
func (w *Workload) Quiet() bool {
	return w.Calm() && !w.Sensors.DriveAsleep() && !w.Watching() && w.Sensors.Previews() == 0
}

// Calm says the Pi has room to spare to start: the drive cool enough, the Pi not hot, busy or short on power.
func (w *Workload) Calm() bool { return w.calm(false) }

// calm is Calm for work about to start, or (running) for work already under way, which carries on until the drive
// reaches StopDriveTemp and past a higher load.
func (w *Workload) calm(running bool) bool {
	if t, ok := w.Sensors.DriveTempC(); ok {
		if running && t >= StopDriveTemp || !running && t > StartDriveMax {
			return false
		}
	}
	maxLoad := float64(startLoad)
	if running {
		maxLoad = keepLoad
	}
	if c, ok := w.Sensors.CPUTempC(); ok && c > maxCPUC {
		return false
	}
	if l, ok := w.Sensors.Load1(); ok && l > maxLoad {
		return false
	}
	return !w.Sensors.PowerShort()
}

// PauseReason says why work under way should step aside now, or "" if it needn't: "hot" (the drive has reached
// StopDriveTemp), "watching", "previews" (someone browsing), "disk" (othersReading: something else reading the drive
// hard) or "busy" (the Pi short of room or power).
func (w *Workload) PauseReason(othersReading bool) string {
	switch t, ok := w.Sensors.DriveTempC(); {
	case ok && t >= StopDriveTemp:
		return "hot"
	case w.Watching():
		return "watching"
	case w.Sensors.Previews() > 0:
		return "previews"
	case othersReading:
		return "disk"
	case !w.calm(true):
		return "busy"
	}
	return ""
}

// MayResume says paused work may carry on: what paused it (why) has passed. After heat, the drive must be back at
// StartDriveMax or cooler.
func (w *Workload) MayResume(why string) bool {
	if why == "hot" {
		return w.Calm() && !w.Watching() && w.Sensors.Previews() == 0
	}
	return w.PauseReason(false) == ""
}
