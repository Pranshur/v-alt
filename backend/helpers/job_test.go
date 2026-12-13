package helpers

import (
	"context"
	"errors"
	"testing"
	"time"
)

func waitFor(t *testing.T, j *Job, key, state string) map[string]any {
	t.Helper()
	for range 200 {
		if st := j.Status(key); st["state"] == state {
			return st
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("never %s: %v", state, j.Status(key))
	return nil
}

// A Job runs one at a time, is known only to whoever holds its key, and ends done, failed, or stopped with V-alt.
func TestJob(t *testing.T) {
	var j Job
	if st := j.Status("a"); st["state"] != "" {
		t.Fatalf("before any: %v", st)
	}
	release := make(chan struct{})
	started, _ := j.Start(context.Background(), "a", map[string]any{"dest": "x"}, func(ctx context.Context, p JobProgress) (map[string]any, error) {
		p(5, 10)
		<-release
		return map[string]any{"new": "y"}, nil
	})
	if !started {
		t.Fatal("didn't start")
	}
	st := waitFor(t, &j, "a", "working")
	if st["dest"] != "x" {
		t.Errorf("result known from the start: %v", st)
	}
	if ok, same := j.Start(context.Background(), "a", nil, nil); ok || !same {
		t.Error("the same job asked again should go on waiting for it")
	}
	if ok, same := j.Start(context.Background(), "b", nil, nil); ok || same {
		t.Error("another job while one runs")
	}
	if st := j.Status("b"); st["state"] != "" {
		t.Errorf("another key knows nothing: %v", st)
	}
	close(release)
	st = waitFor(t, &j, "a", "done")
	if st["new"] != "y" || st["dest"] != "x" || st["done"] != float64(10) {
		t.Errorf("done: %v", st)
	}

	j.Start(context.Background(), "c", nil, func(context.Context, JobProgress) (map[string]any, error) {
		return nil, errors.New("The drive went away.")
	})
	if st := waitFor(t, &j, "c", "failed"); st["error"] != "The drive went away." {
		t.Errorf("failed: %v", st)
	}

	ctx, stop := context.WithCancel(context.Background())
	j.Start(ctx, "d", nil, func(ctx context.Context, _ JobProgress) (map[string]any, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	stop()
	waitFor(t, &j, "d", "failed")
}
