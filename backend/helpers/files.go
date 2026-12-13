// Package helpers holds the small utilities Vault's server and its services share: files, IDs, text and JSON
// replies.
package helpers

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// WriteFileAtomic replaces a file all at once: written beside it, synced, then renamed over it, so a power cut
// leaves the old file or the new one, never half of one.
func WriteFileAtomic(p string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(p), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(data); err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), mode); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), p)
}

// ReadJSONFile reads a JSON file into v, and says whether there was one to read.
func ReadJSONFile(path string, v any) bool {
	b, err := os.ReadFile(path)
	return err == nil && json.Unmarshal(b, v) == nil
}

// WriteJSONFile writes v to a file as JSON, all at once.
func WriteJSONFile(path string, v any, perm os.FileMode) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return WriteFileAtomic(path, b, perm)
}

// RandomID is a new random 16-character hex ID.
func RandomID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// InternalDir is V-alt's own folder at the top of the drive: previews, caches and what's on the way to the Trash.
const InternalDir = ".vault"

// Kinds are what each file extension holds, for showing and previewing it.
var Kinds = map[string]string{
	".jpg": "image", ".jpeg": "image", ".png": "image", ".gif": "image", ".webp": "image", ".bmp": "image", ".heic": "image",
	".mp4": "video", ".m4v": "video", ".mov": "video", ".webm": "video", ".mkv": "video", ".avi": "video",
	".mp3": "audio", ".m4a": "audio", ".aac": "audio", ".ogg": "audio", ".opus": "audio", ".wav": "audio", ".flac": "audio",
	".pdf": "pdf",
	".txt": "text", ".md": "text", ".markdown": "text", ".json": "text", ".csv": "text", ".tsv": "text", ".log": "text",
	".xml": "text", ".yml": "text", ".yaml": "text", ".ini": "text", ".conf": "text", ".cfg": "text", ".toml": "text",
	".srt": "text", ".vtt": "text", ".sql": "text", ".sh": "text", ".py": "text", ".js": "text", ".ts": "text", ".jsx": "text",
	".tsx": "text", ".go": "text", ".java": "text", ".kt": "text", ".c": "text", ".h": "text", ".cpp": "text", ".rs": "text",
	".css": "text", ".html": "text", ".htm": "text", ".dart": "text", ".swift": "text", ".rb": "text", ".php": "text",
}

// Only these open in the browser, in V-alt and through share links alike. Everything else, including HTML and SVG,
// is always a download.
var InlineTypes = map[string]string{
	".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".png": "image/png", ".gif": "image/gif", ".webp": "image/webp", ".bmp": "image/bmp", ".avif": "image/avif",
	".pdf": "application/pdf",
	".mp4": "video/mp4", ".m4v": "video/mp4", ".mov": "video/mp4", ".webm": "video/webm",
	".mp3": "audio/mpeg", ".m4a": "audio/mp4", ".aac": "audio/aac", ".ogg": "audio/ogg", ".opus": "audio/ogg", ".wav": "audio/wav", ".flac": "audio/flac",
}

// KindOf says what a file holds by its name: image, video, audio, pdf, text, or file.
func KindOf(name string) string {
	if k, ok := Kinds[strings.ToLower(path.Ext(name))]; ok {
		return k
	}
	return "file"
}

// TmpDir holds what's being written, ThumbDir the previews: both inside InternalDir.
const (
	TmpDir   = InternalDir + "/tmp"
	ThumbDir = InternalDir + "/thumbs"
)

// IsMounted tells a mounted drive from the empty folder underneath it, so nothing is ever saved to the SD card by mistake.
// On Linux it reads the kernel's list of mounts, which never touches the drive, so a drive that has stopped answering
// can't leave it waiting; elsewhere it compares the folder with the one above it.
func IsMounted(p string) bool {
	if b, err := os.ReadFile("/proc/self/mountinfo"); err == nil {
		return mountedIn(string(b), filepath.Clean(p))
	}
	var a, b syscall.Stat_t
	if syscall.Stat(p, &a) != nil || syscall.Stat(path.Dir(p), &b) != nil {
		return false
	}
	return a.Dev != b.Dev
}

// SpaceOf is a person's own folder on the drive.
func SpaceOf(id string) string { return UsersDir + "/" + id }

// UsersDir holds everyone's own folders, hidden at the top of the drive.
const UsersDir = ".nas_users"

// mountedIn says whether mountinfo (the kernel's list of mounts) has something mounted at p.
func mountedIn(mountinfo, p string) bool {
	for _, line := range strings.Split(mountinfo, "\n") {
		// "36 35 98:0 /mnt1 /mnt/parent rw,noatime master:1 - ext3 /dev/root rw": the fifth field is where it's
		// mounted, with spaces and the like written as octal escapes.
		if f := strings.Fields(line); len(f) > 4 && unescapeMount(f[4]) == p {
			return true
		}
	}
	return false
}

func unescapeMount(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
