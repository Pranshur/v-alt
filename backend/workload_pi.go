package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// The Pi's own readings, shared with the health check.

// CPUTempC is the processor's temperature.
func CPUTempC() (float64, bool) {
	return firstNumberIn("/sys/class/thermal/thermal_zone0/temp", 1000)
}

// Load1 is the Pi's 1-minute load.
func Load1() (float64, bool) { return firstNumberIn("/proc/loadavg", 1) }

// PowerShort says the supply is under the Pi's limit now (the firmware's under-voltage alarm).
func PowerShort() bool {
	alarms, _ := filepath.Glob("/sys/devices/platform/soc/soc:firmware/raspberrypi-hwmon/hwmon/hwmon*/in0_lcrit_alarm")
	if len(alarms) == 0 {
		return false
	}
	b, err := os.ReadFile(alarms[0])
	return err == nil && strings.TrimSpace(string(b)) != "0"
}

// NightWindow is 1 to 7 in the morning, when the nightly jobs run so the drive rests by day.
func NightWindow() bool {
	h := time.Now().Hour()
	return h >= 1 && h < 7
}

func firstNumberIn(file string, scale float64) (float64, bool) {
	b, err := os.ReadFile(file)
	if err != nil {
		return 0, false
	}
	f := strings.Fields(string(b))
	if len(f) == 0 {
		return 0, false
	}
	v, err := strconv.ParseFloat(f[0], 64)
	if err != nil {
		return 0, false
	}
	return v / scale, true
}

// DiskStats is how many bytes a partition or disk (as /proc/diskstats names it, say "sda1") has read and written.
func DiskStats(name string) (read, written int64, ok bool) {
	b, _ := os.ReadFile("/proc/diskstats")
	for _, line := range strings.Split(string(b), "\n") {
		if f := strings.Fields(line); len(f) > 9 && name != "" && f[2] == name {
			r, _ := strconv.ParseInt(f[5], 10, 64)
			w, _ := strconv.ParseInt(f[9], 10, 64)
			return r * 512, w * 512, true
		}
	}
	return 0, 0, false
}

// PartitionOf names the partition a file is on, as /proc/diskstats calls it; empty where unknown.
func PartitionOf(file string) string {
	var st syscall.Stat_t
	if syscall.Stat(file, &st) != nil {
		return ""
	}
	dev := uint64(st.Dev)
	major := (dev>>8)&0xfff | (dev>>32)&^0xfff
	minor := dev&0xff | (dev>>12)&^0xff
	b, _ := os.ReadFile("/proc/diskstats")
	for _, line := range strings.Split(string(b), "\n") {
		if f := strings.Fields(line); len(f) > 5 && f[0] == strconv.FormatUint(major, 10) && f[1] == strconv.FormatUint(minor, 10) {
			return f[2]
		}
	}
	return ""
}

// How a command runs beside what people are doing: its processor and drive priority.
type Priority int

const (
	// ForSomeone: made while someone waits for it (a preview being looked at).
	ForSomeone Priority = iota
	// Background: long work nobody is waiting on (repackaging, trickplay frames, PDF previews).
	Background
	// Idle: only ever in time nobody else wants (previews made ahead, checks).
	Idle
)

// Command is a command line run at priority p.
func Command(p Priority, args ...string) []string {
	var pre []string
	switch p {
	case ForSomeone:
		pre = []string{"nice", "-n", "5", "ionice", "-c", "2", "-n", "4"}
	case Background:
		pre = []string{"nice", "-n", "10", "ionice", "-c", "2", "-n", "7"}
	default:
		pre = []string{"nice", "-n", "19", "ionice", "-c", "3"}
	}
	return append(pre, args...)
}
