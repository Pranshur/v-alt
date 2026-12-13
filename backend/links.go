package main

import (
	"flag"
	"fmt"
	"log"
	"net/http"
	"path"
	"slices"
	"sort"
	"strings"
	"time"
	"vault/links"

	"vault/helpers"
	"vault/install"
	"vault/media"
)

// Share links: a file or folder anyone can open, without Tailscale, until the link runs out. Links are made here, in
// the owner's Vault, for the owner and for people let in (their own things only), and kept in links.json. They're
// opened through a separate program, `vault links`, the one part of the NAS the internet can reach (by Tailscale
// Funnel, on its own port): it answers only /s/<code>, hands out only what that link names, read-only, and knows
// nothing else about the NAS.

// The link server itself is package links.

type shareLink = links.Link

// A link that has ended stays listed, to delete or bring back, for this long; then it's tidied away.
const keepEnded = 30 * 24 * time.Hour

// The lifetimes a link can have, in hours.
var linkHours = []int{1, 24, 7 * 24, 30 * 24}

func (s *server) linkURL(token string) string {
	return fmt.Sprintf("https://%s:%s/s/%s", s.cfg.host, install.LinksPort, token)
}

// linkPath turns the path someone asked about into one on the drive: theirs is their own space.
func linkPath(r *http.Request, p string) (string, error) {
	clean, err := safePath(p)
	if err != nil || clean == "." {
		return "", httpError{Code: http.StatusBadRequest, Msg: "Pick a file or folder to share."}
	}
	if me, ok := sharer(r); ok {
		if clean == "Shared" || strings.HasPrefix(clean, "Shared/") || media.Kind(clean) != "" {
			return "", httpError{Code: http.StatusBadRequest, Msg: "Only your own files and folders can be sent as a link."}
		}
		return helpers.SpaceOf(me.ID) + "/" + clean, nil
	}
	return clean, nil
}

// handleLinks lists the asker's live links (the owner's lists everyone's), optionally just those for one path.
func (s *server) handleLinks(w http.ResponseWriter, r *http.Request) error {
	me, isMember := sharer(r)
	names := shareNames(loadUsers(s.cfg.state))
	var only string
	if p := r.URL.Query().Get("path"); p != "" {
		var err error
		if only, err = linkPath(r, p); err != nil {
			return err
		}
	}
	now := time.Now().Unix()
	if slices.ContainsFunc(links.Load(s.cfg.state), linkOver(time.Now())) {
		_ = changeLinks(s.cfg.state, func(list []shareLink) ([]shareLink, error) { return list, nil })
	}
	counts := links.ReadOpens(s.cfg.opens)
	out := []map[string]any{}
	for _, l := range links.Load(s.cfg.state) {
		if l.Cast || (isMember && l.By != me.ID) || (only != "" && l.Path != only) {
			continue
		}
		p := l.Path
		if isMember {
			p = strings.TrimPrefix(p, helpers.SpaceOf(me.ID)+"/")
		}
		out = append(out, map[string]any{"token": l.Token, "url": s.linkURL(l.Token), "name": l.Name, "path": p, "dir": l.Dir,
			"by": names[l.By], "mine": (isMember && l.By == me.ID) || (!isMember && l.By == ownerID), "expires": l.Expires,
			"opens": counts[l.Token], "maxOpens": l.MaxOpens, "expired": l.Expires <= now, "usedUp": l.MaxOpens > 0 && counts[l.Token] >= l.MaxOpens})
	}
	// Live links first, soonest to end at the top; then the ones that have ended.
	sort.Slice(out, func(i, j int) bool {
		if out[i]["expired"] != out[j]["expired"] {
			return !out[i]["expired"].(bool)
		}
		return out[i]["expires"].(int64) < out[j]["expires"].(int64)
	})
	helpers.WriteJSON(w, map[string]any{"links": out})
	return nil
}

// handleLinkMake makes a link to a file or folder, for a while.
func (s *server) handleLinkMake(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Path  string
		Hours int
		Opens int // 0 for no limit
	}
	if err := helpers.ReadJSON(r, &req); err != nil {
		return err
	}
	if !slices.Contains(linkHours, req.Hours) {
		return httpError{Code: http.StatusBadRequest, Msg: "Pick how long the link lasts."}
	}
	if req.Opens < 0 || req.Opens > 10000 {
		return httpError{Code: http.StatusBadRequest, Msg: "The open limit doesn't look right."}
	}
	p, err := linkPath(r, req.Path)
	if err != nil {
		return err
	}
	st, err := s.root.Stat(p)
	if err != nil || !(st.IsDir() || st.Mode().IsRegular()) {
		return httpError{Code: http.StatusNotFound, Msg: "That isn't on the drive."}
	}
	by := ownerID
	if me, ok := sharer(r); ok {
		by = me.ID
	}
	now := time.Now()
	l, err := makeLink(s.cfg.state, shareLink{Path: p, Name: path.Base(p), Dir: st.IsDir(), By: by,
		Created: now.Unix(), Expires: now.Add(time.Duration(req.Hours) * time.Hour).Unix(), MaxOpens: req.Opens})
	if err != nil {
		return err
	}
	helpers.WriteJSON(w, map[string]any{"url": s.linkURL(l.Token), "token": l.Token, "expires": l.Expires})
	return nil
}

// handleLinkChange changes how long a link lasts (from now) or how many may open it: by whoever made it, or the owner.
func (s *server) handleLinkChange(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Token string
		Hours *int
		Opens *int
	}
	if err := helpers.ReadJSON(r, &req); err != nil {
		return err
	}
	if req.Hours != nil && !slices.Contains(linkHours, *req.Hours) {
		return httpError{Code: http.StatusBadRequest, Msg: "Pick how long the link lasts."}
	}
	if req.Opens != nil && (*req.Opens < 0 || *req.Opens > 10000) {
		return httpError{Code: http.StatusBadRequest, Msg: "The open limit doesn't look right."}
	}
	me, isMember := sharer(r)
	var expires int64
	err := changeLinks(s.cfg.state, func(list []shareLink) ([]shareLink, error) {
		i := slices.IndexFunc(list, func(l shareLink) bool { return l.Token == req.Token })
		if i < 0 {
			return nil, httpError{Code: http.StatusNotFound, Msg: "That link isn't there any more."}
		}
		if isMember && list[i].By != me.ID {
			return nil, httpError{Code: http.StatusForbidden, Msg: "Only whoever made a link can change it."}
		}
		if req.Hours != nil {
			list[i].Expires = time.Now().Add(time.Duration(*req.Hours) * time.Hour).Unix()
		}
		if req.Opens != nil {
			list[i].MaxOpens = *req.Opens
		}
		expires = list[i].Expires
		return list, nil
	})
	if err != nil {
		return err
	}
	helpers.WriteJSON(w, map[string]any{"ok": true, "expires": expires})
	return nil
}

// handleLinkRemove stops a link at once: by whoever made it, or the owner.
func (s *server) handleLinkRemove(w http.ResponseWriter, r *http.Request) error {
	var req struct{ Token string }
	if err := helpers.ReadJSON(r, &req); err != nil {
		return err
	}
	me, isMember := sharer(r)
	err := changeLinks(s.cfg.state, func(list []shareLink) ([]shareLink, error) {
		i := slices.IndexFunc(list, func(l shareLink) bool { return l.Token == req.Token })
		if i < 0 {
			return list, nil
		}
		if isMember && list[i].By != me.ID {
			return nil, httpError{Code: http.StatusForbidden, Msg: "Only whoever made a link can stop it."}
		}
		return slices.Delete(list, i, i+1), nil
	})
	if err != nil {
		return err
	}
	helpers.WriteJSON(w, map[string]bool{"ok": true})
	return nil
}

/* The public side */

// runLinks is `vault links`: it serves links, and nothing else. The only thing it writes is how many times each link
// has been opened, in its own folder.
// linkSubtitles is what the link server is given of V-alt's subtitles (links.Subtitles).
var linkSubtitles = links.Subtitles{
	Inside: insideCacheFile,
	ToVTT:  srtToVTT,
}

func runLinks(args []string) {
	fl := flag.NewFlagSet("links", flag.ExitOnError)
	state := fl.String("state", install.State, "V-alt's state folder, for links.json")
	root := fl.String("root", install.Root, "the storage drive")
	opens := fl.String("opens", install.LinksState, "where opens are counted")
	addr := fl.String("addr", install.LinksAddr, "where Tailscale Funnel sends link requests")
	_ = fl.Parse(args)
	srv := &http.Server{Addr: *addr, Handler: links.Handler(*state, *root, *opens, linkSubtitles), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: time.Minute}
	log.Printf("links on %s", *addr)
	log.Fatal(srv.ListenAndServe())
}
