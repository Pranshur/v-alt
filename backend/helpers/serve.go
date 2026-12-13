package helpers

import (
	"errors"
	"mime"
	"net/http"
	"os"
	"path"
	"strings"
)

// FileCSP keeps a stored file from ever running as a page: it is sandboxed even if it is an HTML file opened directly.
const FileCSP = "sandbox; default-src 'none'; img-src 'self'; media-src 'self'; style-src 'unsafe-inline'; frame-ancestors 'none'"

// linkCSP lets a share link's own page show the file in a frame, and nothing more.
const linkCSP = "default-src 'none'; frame-ancestors 'self'"

// Access is who a file is being handed to. It decides the headers; what opens in the browser (InlineTypes) is the
// same for everyone.
type Access int

const (
	ForApp     Access = iota // someone in V-alt: opens in the browser where that's safe, sandboxed, checked again each time
	ForPrivate               // from Private: as for the app, but never kept by the browser and never named to another site
	ForLink                  // through a share link: shown in the link's own page
	ForCast                  // to a TV: the film as video, readable by its player wherever that is
	ForCopy                  // to the Mac helper: only the bytes
)

// ErrNotFile says the path is a folder or something else that isn't a file.
var ErrNotFile = errors.New("not a file")

// ServeFile sends the file at p inside root, with ranges for seeking, as a download when the request says dl.
func ServeFile(w http.ResponseWriter, r *http.Request, root *os.Root, p string, a Access) error {
	f, err := OpenRead(root, p)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return ErrNotFile
	}
	name := path.Base(p)
	h := w.Header()
	ct, inline := InlineTypes[strings.ToLower(path.Ext(name))]
	if r.URL.Query().Get("dl") != "" {
		inline = false
	}
	switch a {
	case ForCast:
		if !strings.HasPrefix(ct, "video/") {
			ct = "video/mp4"
		}
		h.Set("Content-Type", ct)
		h.Set("Access-Control-Allow-Origin", "*")
	case ForCopy:
		h.Set("Content-Type", "application/octet-stream")
	default:
		disposition := "attachment"
		if inline {
			disposition = "inline"
		} else {
			ct = "application/octet-stream"
		}
		h.Set("Content-Type", ct)
		h.Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": name}))
		switch a {
		case ForApp:
			h.Set("Content-Security-Policy", FileCSP)
			h.Set("Cache-Control", "private, no-cache")
		case ForPrivate:
			h.Set("Content-Security-Policy", FileCSP)
			h.Set("Cache-Control", "no-store")
			h.Set("Referrer-Policy", "no-referrer")
		case ForLink:
			h.Set("Content-Security-Policy", linkCSP)
		}
	}
	http.ServeContent(w, r, "", st.ModTime(), f)
	return nil
}
