package main

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// How long a step on the Pi may take before it's given up on. A drive that has stopped answering can leave any of
// these waiting for ever; V-alt says so and carries on rather than hanging with it.
const (
	StopLimit    = 60 * time.Second // starting or stopping services, which may have to let go of the drive first
	UnmountLimit = 30 * time.Second // writing out what's in memory and unmounting
	DiskLimit    = 15 * time.Second // asking about a disk or telling it to park
	MountLimit   = 90 * time.Second // mounting, which may first replay the drive's journal
)

// ErrBusy is a step that ran out of time. Nothing was half done: each step either happens or doesn't.
var ErrBusy = errors.New("The drive is busy. Nothing was lost; try again.")

// RunCommand runs a command on the Pi, for at most limit, and says what it printed. If it fails, the error says what it
// said; if it ran out of time, the error is ErrBusy.
func RunCommand(limit time.Duration, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).Output()
	switch {
	case ctx.Err() != nil:
		return string(out), fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), ErrBusy)
	case err != nil:
		var ee *exec.ExitError
		if errors.As(err, &ee) && len(ee.Stderr) > 0 {
			return string(out), fmt.Errorf("%s %s: %v: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(ee.Stderr)))
		}
		return string(out), fmt.Errorf("%s %s: %v", name, strings.Join(args, " "), err)
	}
	return string(out), nil
}

// Systemctl starts, stops or asks about services, within StopLimit.
func Systemctl(args ...string) error {
	_, err := RunCommand(StopLimit, "systemctl", args...)
	return err
}

// active says whether a service is running.
func active(unit string) bool { return Systemctl("is-active", "--quiet", unit) == nil }
