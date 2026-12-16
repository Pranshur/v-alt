// Package macjob is what V-alt and a helper (the Mac, or a phone lent to it) say to each other, over the helper's keyed port on the home
// network: the Mac asks for a film (GET /mac/next), fetches it (GET /mac/file), reports how it's going
// (POST /mac/progress), and sends the result back (PUT /mac/result) or says it gave up (POST /mac/failed).
// Both sides use these types, so they can't drift apart.
package main

// HelperJob is the answer to GET /mac/next: the film to convert.
type HelperJob struct {
	Path  string `json:"path"`
	Size  int64  `json:"size"`
	MTime int64  `json:"mtime"`
	Left  int    `json:"left"` // how many more are waiting after this one
	Lang  string `json:"lang"` // the language wanted first: its sound track goes first (older NASes don't say: English)
	// For a phone, which converts only the picture (the NAS adds the sound and subtitles): how long the film is, and
	// the picture's bitrate in bits a second.
	Seconds float64 `json:"seconds,omitempty"`
	Rate    int     `json:"rate,omitempty"`
	Height  int     `json:"height,omitempty"` // the picture's height: converting takes longer the bigger it is
}

// Progress is POST /mac/progress: how far the Mac has got with a film.
type Progress struct {
	Path   string  `json:"path"`
	Stage  string  `json:"stage"`
	Done   float64 `json:"done"` // 0 to 1
	Paused bool    `json:"paused,omitempty"`
	Why    string  `json:"why,omitempty"`    // why it's paused: "on battery", "Mac in use"
	Device string  `json:"device,omitempty"` // which device: set by the NAS, from its key
}

// Failed is POST /mac/failed: the Mac gave up on a film.
type Failed struct {
	Path string `json:"path"`
	Why  string `json:"why"`
}
