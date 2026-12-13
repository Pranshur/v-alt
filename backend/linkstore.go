package main

import (
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"slices"
	"time"

	"vault/links"
)

// The owner-side link store: this V-alt's links (links.json in its state folder), which the link server serves. Every
// change goes through changeLinks, under the file's lock, and tidies away what's over: links that ended more than
// keepEnded ago, and TV links once they end (nobody lists or brings those back). makeLink mints a new one.

// maxLinks is how many links one V-alt keeps.
const maxLinks = 500

// linkOver says whether a link is over for good, at now.
func linkOver(now time.Time) func(shareLink) bool {
	return func(l shareLink) bool {
		return now.Sub(time.Unix(l.Expires, 0)) > keepEnded || (l.Cast && l.Expires < now.Unix())
	}
}

// changeLinks reads the links in state, without those over, lets change alter them, and writes them back, all under
// the file's lock. If change returns an error, nothing is written.
func changeLinks(state string, change func([]shareLink) ([]shareLink, error)) error {
	return links.Doc(state).Update(func(list *[]shareLink) error {
		out, err := change(slices.DeleteFunc(*list, linkOver(time.Now())))
		if err != nil {
			return err
		}
		*list = out
		return nil
	})
}

// makeLink gives l a new token and keeps it, unless there are too many links already.
func makeLink(state string, l shareLink) (shareLink, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return l, err
	}
	l.Token = base64.RawURLEncoding.EncodeToString(b)
	err := changeLinks(state, func(list []shareLink) ([]shareLink, error) {
		if len(list) >= maxLinks {
			return nil, httpError{Code: http.StatusBadRequest, Msg: "That's a lot of links. Stop some first."}
		}
		return append(list, l), nil
	})
	return l, err
}
