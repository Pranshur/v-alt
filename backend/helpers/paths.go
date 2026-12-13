package helpers

import (
	"io/fs"
	"strings"
	"unicode/utf8"

	"vault/media"
)

// SafePath cleans a path from a request, from the top of the drive: "." for the top itself. ok is false for anything
// outside the drive, or reaching hidden names: those start with a dot (the app's own folders, everyone's spaces),
// except the library's two folders at the top, and lost+found. What people keep is theirs alone, the NAS's owner
// included (who sees how much each uses, and can remove someone, but never what's there).
// V-alt, the link server and the Downloads add-on all check paths with this.
func SafePath(p string) (clean string, ok bool) {
	p = strings.Trim(p, "/")
	if p == "" {
		return ".", true
	}
	if !utf8.ValidString(p) || !fs.ValidPath(p) {
		return "", false
	}
	for i, part := range strings.Split(p, "/") {
		if !VisibleName(part) && !(i == 0 && media.Dirs[part] != "") {
			return "", false
		}
	}
	return p, true
}

// VisibleName says whether a file or folder is shown: not hidden (a leading dot), and not lost+found.
func VisibleName(n string) bool {
	return n != "" && !strings.HasPrefix(n, ".") && n != "lost+found"
}

// Under says whether path p is dir or inside it.
func Under(p, dir string) bool { return p == dir || strings.HasPrefix(p, dir+"/") }
