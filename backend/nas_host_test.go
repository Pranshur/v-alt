package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestRunGivesUp(t *testing.T) {
	start := time.Now()
	_, err := RunCommand(200*time.Millisecond, "sleep", "5")
	if !errors.Is(err, ErrBusy) || time.Since(start) > 3*time.Second {
		t.Fatalf("a stuck step: %v after %v", err, time.Since(start))
	}
	if _, err := RunCommand(5*time.Second, "sh", "-c", "echo oops >&2; exit 3"); err == nil || errors.Is(err, ErrBusy) || !strings.Contains(err.Error(), "oops") {
		t.Fatalf("a failed step should say what it said: %v", err)
	}
	if out, err := RunCommand(5*time.Second, "echo", "hi"); err != nil || out != "hi\n" {
		t.Fatalf("%q %v", out, err)
	}
}

// Every unit V-alt names exists in backend/systemd (or is one of the add-on's, a person's own or another job's), and
// every unit file there is either always running or started by a trigger.
func TestUnitsExist(t *testing.T) {
	files, _ := filepath.Glob("systemd/*")
	have := map[string]bool{}
	for _, f := range files {
		have[filepath.Base(f)] = true
	}
	outside := []string{"vault-torrents.service", "vault-downloads.service"}
	for g, units := range unitGroups {
		for _, u := range units {
			base := u
			if i := strings.Index(u, "@"); i > 0 {
				base = u[:i+1] + "." + u[strings.LastIndex(u, ".")+1:]
			}
			if !have[base] && !slices.Contains(outside, u) {
				t.Errorf("%s: %s isn't in backend/systemd", g, u)
			}
		}
	}
	for f := range have {
		if strings.HasSuffix(f, ".timer") || strings.HasSuffix(f, ".path") {
			if !slices.Contains(Triggers, f) {
				t.Errorf("%s isn't among the triggers, so it would never be turned on", f)
			}
		}
	}
	if _, err := os.Stat("systemd/vault.service"); err != nil {
		t.Fatal(err)
	}
}
