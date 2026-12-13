// Package addon is what V-alt and its add-ons share to talk to each other on the Pi: the secret that proves a
// request comes from one of them, telling V-alt something, and the notices an add-on can add.
//
// An add-on is a separate program beside V-alt (the Downloads add-on is one). V-alt passes it the requests for its
// routes once they have passed every check; the add-on tells V-alt things by POSTing to V-alt's /internal/ routes
// on this machine.
package addon

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"vault/helpers"
)

// Header carries the secret on every request between V-alt and an add-on.
const Header = "X-Vault-Addon"

const tokenFile = "addon-token" // in V-alt's state folder, readable only by V-alt and its add-ons

// Token is the shared secret, or "" if V-alt hasn't made one yet.
func Token(state string) string {
	b, _ := os.ReadFile(filepath.Join(state, tokenFile))
	return strings.TrimSpace(string(b))
}

// MakeToken is the shared secret, made the first time it's asked for. Only V-alt makes it.
func MakeToken(state string) string {
	if t := Token(state); len(t) >= 32 {
		return t
	}
	t := helpers.RandomID() + helpers.RandomID() + helpers.RandomID() + helpers.RandomID()
	_ = helpers.WriteFileAtomic(filepath.Join(state, tokenFile), []byte(t), 0o600)
	return t
}

// Verify says whether a request carries the shared secret. With no secret yet, nothing passes.
func Verify(r *http.Request, state string) bool {
	t := Token(state)
	return t != "" && subtle.ConstantTimeCompare([]byte(r.Header.Get(Header)), []byte(t)) == 1
}

// Notice is a notification for V-alt to keep and show.
type Notice struct {
	ID    string `json:"id"`
	Time  int64  `json:"time"`
	Kind  string `json:"kind"`  // download, alert or resolved
	Level string `json:"level"` // good, warning or critical
	Title string `json:"title"`
	Body  string `json:"body,omitempty"`
	Link  string `json:"link,omitempty"`
}

// Tell POSTs body as JSON to one of the other side's routes at addr (host:port, on this machine), with the secret.
func Tell(addr, state, path string, body any) error {
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequest("POST", "http://"+addr+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set(Header, Token(state))
	req.Header.Set("Content-Type", "application/json")
	res, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	res.Body.Close()
	if res.StatusCode >= 300 {
		return fmt.Errorf("%s: %s", path, res.Status)
	}
	return nil
}
