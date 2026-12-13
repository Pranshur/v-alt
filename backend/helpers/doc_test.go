package helpers

import (
	"path/filepath"
	"sync"
	"testing"
)

func TestDocUpdateLosesNothing(t *testing.T) {
	d := Doc[[]int]{Path: filepath.Join(t.TempDir(), "list.json"), Perm: 0o600}
	var wg sync.WaitGroup
	for i := range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = d.Update(func(l *[]int) error { *l = append(*l, i); return nil })
		}()
	}
	wg.Wait()
	if l, _ := d.Load(); len(l) != 50 {
		t.Fatalf("%d of 50 kept", len(l))
	}
	got, ok, err := d.Take()
	if !ok || err != nil || len(got) != 50 {
		t.Fatalf("take: %d %v %v", len(got), ok, err)
	}
	if _, ok, _ := d.Take(); ok {
		t.Fatal("taken twice")
	}
}
