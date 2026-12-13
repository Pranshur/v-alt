package helpers

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// Doc is one JSON file in the state folder holding a T, shared by V-alt's processes: V-alt itself, each person's
// V-alt, the health check and the other root-side jobs. Update changes it under a lock that all of them respect,
// so two changing it at once never lose each other's change.
type Doc[T any] struct {
	Path string
	Perm os.FileMode
}

// Load reads the file, and says whether there was one to read.
func (d Doc[T]) Load() (T, bool) {
	var v T
	return v, ReadJSONFile(d.Path, &v)
}

// Update reads the file (or starts from T's zero value), lets change alter it, and writes it back all at once,
// holding the lock throughout. If change returns an error, nothing is written.
func (d Doc[T]) Update(change func(*T) error) error {
	unlock := d.Lock()
	defer unlock()
	v, _ := d.Load()
	if err := change(&v); err != nil {
		return err
	}
	return WriteJSONFile(d.Path, v, d.Perm)
}

// Lock holds the file's lock until the returned func is called, for changes Update can't make (taking the file
// away to work on it, say). Locking is best effort: with no lock file it carries on unlocked.
func (d Doc[T]) Lock() (unlock func()) {
	// Opened to read only, so the lock works whichever user made the lock file.
	f, err := os.OpenFile(filepath.Join(filepath.Dir(d.Path), "."+filepath.Base(d.Path)+".lock"), os.O_RDONLY|os.O_CREATE, 0o644)
	if err != nil {
		return func() {}
	}
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX) != nil {
		f.Close()
		return func() {}
	}
	return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }
}

// Take reads the file and removes it, under the lock: whatever is added afterwards waits for the next Take.
func (d Doc[T]) Take() (T, bool, error) {
	unlock := d.Lock()
	defer unlock()
	var v T
	b, err := os.ReadFile(d.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return v, false, nil
	} else if err != nil {
		return v, false, err
	}
	if err := os.Remove(d.Path); err != nil {
		return v, false, err
	}
	return v, true, json.Unmarshal(b, &v)
}
