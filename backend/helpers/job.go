package helpers

import (
	"context"
	"sync"
)

// Job is work the NAS does in the background while someone waits for it (GLOSSARY.md: Job). One runs at a time,
// known by a key the asker holds (a path, or an id it was given). Its state is "working", "done" or "failed", or ""
// to an asker whose job it doesn't know, so nobody waits forever.
type Job struct {
	mu     sync.Mutex
	key    string
	state  string
	done   float64
	total  float64
	err    string
	result map[string]any
}

// JobProgress is how the work says how far it got: done of total (total 0 when done is a fraction).
type JobProgress func(done, total float64)

// Start runs work in the background under key, with result known from the start (nil for none). If a job is under
// way it starts nothing, and says whether that job is this one (same key). The work stops when ctx ends; what it
// returns is added to the result.
func (j *Job) Start(ctx context.Context, key string, result map[string]any, work func(context.Context, JobProgress) (map[string]any, error)) (started, same bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.state == "working" {
		return false, j.key == key
	}
	if result == nil {
		result = map[string]any{}
	}
	j.key, j.state, j.done, j.total, j.err, j.result = key, "working", 0, 0, "", result
	go func() {
		more, err := work(ctx, func(done, total float64) {
			j.mu.Lock()
			j.done, j.total = done, total
			j.mu.Unlock()
		})
		j.mu.Lock()
		defer j.mu.Unlock()
		for k, v := range more {
			j.result[k] = v
		}
		if err != nil {
			j.state, j.err = "failed", err.Error()
			return
		}
		j.state = "done"
		if j.total == 0 {
			j.done = 1
		} else {
			j.done = j.total
		}
	}()
	return true, false
}

// Status is the job's state for whoever holds key: {"state": ""} when that isn't the job it has.
func (j *Job) Status(key string) map[string]any {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.key != key || j.state == "" {
		return map[string]any{"state": ""}
	}
	out := map[string]any{"state": j.state, "done": j.done, "total": j.total, "error": j.err}
	for k, v := range j.result {
		out[k] = v
	}
	return out
}
