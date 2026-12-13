package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"vault/links"
	"vault/statefile"

	"vault/helpers"
	"vault/media"
)

// Sharing: anyone on the NAS can share one of their folders with chosen people, each as a reader (open, watch and
// download) or an editor (add, change and delete too). The owner can also make a new folder to share, which lives in
// Shared/<name>. Everyone in a share finds it in their Shared tab, with who shared it and what they may do; the
// folder itself is plugged into each person's space by `vault users`, read-only for readers.

// A shared folder and the people in it. Only they see it, under Shared in their space and in their Shared tab.
type share = statefile.Share

// validSharePath keeps a shared folder of the owner's to plain folders outside the people's own areas, with names
// that can go in a system file.
func validSharePath(p string) bool {
	if p == "" || strings.ContainsAny(p, "\"\\:\n\r\t") || p == "Shared" || strings.HasPrefix(p, ".") || strings.Contains(p, "/.") {
		return false
	}
	clean, err := safePath(p)
	return err == nil && clean == p
}

// Shared folder names end up in a system file, so they're kept to letters, digits, spaces, dashes, dots and underscores.
var reShare = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._-]{0,39}$`)

func validShare(name string) bool {
	return reShare.MatchString(name) && !strings.Contains(name, "..") && strings.TrimSpace(name) == name
}

// shareDropIn is the systemd drop-in that shows a person their shared folders, each bound into Shared in their space.
func shareDropIn(root string, m member, shares []share) string {
	id := m.ID
	var b strings.Builder
	b.WriteString("# Written by `vault users`: the shared folders this person is in. Changes here are overwritten.\n[Service]\n")
	// Media access: the library, hidden at the top of their space as it is in the owner's, to watch but not change.
	if m.Media {
		for _, d := range []string{media.MoviesDir, media.ShowsDir} {
			fmt.Fprintf(&b, "BindReadOnlyPaths=\"%s/%s\":\"%s/%s/%s\"\n", root, d, root, helpers.SpaceOf(id), d)
		}
	}
	for _, sh := range shares {
		if !validShare(sh.Name) || !validSource(sh) {
			continue
		}
		// Each side quoted on its own: names can have spaces, and systemd splits source from target at the colon. The
		// leading "-" skips a shared folder that has gone missing, instead of stopping this person's whole Vault.
		directive := "BindPaths"
		if !sh.Editor(id) {
			directive = "BindReadOnlyPaths"
		}
		for _, m := range sh.Members {
			if m == id {
				fmt.Fprintf(&b, "%s=-\"%s/%s\":\"%s/%s/Shared/%s\"\n", directive, root, sh.Source(), root, helpers.SpaceOf(id), sh.Name)
			}
		}
	}
	return b.String()
}

// What a person's Vault knows about their shared folders, written by `vault users` into their state folder: the ones
// shared with them, under Shared, and the ones they share, where they are in their space.
type memberShare struct {
	Name     string     `json:"name"`
	ReadOnly bool       `json:"readOnly,omitempty"`
	Path     string     `json:"path,omitempty"` // for one they share: the folder in their space
	People   []shareWho `json:"people"`         // everyone else who has it, whoever shared it first
}

type shareWho struct {
	Name     string `json:"name"`
	ReadOnly bool   `json:"readOnly,omitempty"`
	Shared   bool   `json:"sharedIt,omitempty"`
}

// memberShares is the summary each person's Vault is given.
func memberShares(id string, doc usersDoc) []memberShare {
	names := shareNames(doc)
	out := []memberShare{}
	for _, sh := range doc.Shares {
		mine := sh.Owner == id
		if (!mine && !slices.Contains(sh.Members, id)) || !validShare(sh.Name) || !validSource(sh) {
			continue
		}
		ms := memberShare{Name: sh.Name, ReadOnly: !mine && !sh.Editor(id), People: []shareWho{}}
		if mine {
			ms.Path = strings.TrimPrefix(sh.Path, helpers.SpaceOf(id)+"/")
		} else {
			ms.People = append(ms.People, shareWho{Name: names[sh.By()], Shared: true})
		}
		for _, m := range sh.Members {
			if m != id && names[m] != "" {
				ms.People = append(ms.People, shareWho{Name: names[m], ReadOnly: !sh.Editor(m)})
			}
		}
		out = append(out, ms)
	}
	return out
}

// myShares reads the summary in a person's Vault.
func (s *server) myShares() []memberShare {
	var list []memberShare
	helpers.ReadJSONFile(filepath.Join(s.cfg.state, "shares.json"), &list)
	return list
}

// accessFor lists who besides the viewer can open a folder: for the owner, the people it's shared with (or whose
// space it is); for a person, everyone else in that shared folder.
func (s *server) accessFor(p string) []map[string]any {
	out := []map[string]any{}
	if s.cfg.member {
		for _, sh := range s.myShares() {
			top := "Shared/" + sh.Name
			if sh.Path != "" {
				top = sh.Path
			}
			if p == top || strings.HasPrefix(p, top+"/") {
				for _, who := range sh.People {
					out = append(out, map[string]any{"name": who.Name, "readOnly": who.ReadOnly, "sharedIt": who.Shared})
				}
			}
		}
		return out
	}
	doc := loadUsers(s.cfg.state)
	names := map[string]string{}
	for _, m := range doc.Members {
		names[m.ID] = m.Name
	}
	seen := map[string]bool{}
	for _, m := range doc.Members {
		if helpers.Under(p, helpers.SpaceOf(m.ID)) {
			out = append(out, map[string]any{"name": m.Name, "private": true})
			seen[m.ID] = true
		}
	}
	for _, sh := range doc.Shares {
		src := sh.Source()
		if p != src && !strings.HasPrefix(p, src+"/") {
			continue
		}
		for _, id := range sh.Members {
			if !seen[id] && names[id] != "" {
				seen[id] = true
				out = append(out, map[string]any{"name": names[id], "readOnly": !sh.Editor(id), "via": sh.Name})
			}
		}
	}
	return out
}

// shareAlias: in the owner's Files, .nas_users/<id>/Shared/<name> is only where that person's Vault plugs the shared folder
// in, so on the drive it's empty. Opened there, the owner sees what the person sees: the folder it shows.
func (s *server) shareAlias(p string) (string, bool) {
	if s.cfg.member || !strings.HasPrefix(p, usersDir+"/") {
		return p, false
	}
	parts := strings.SplitN(p, "/", 5) // Users, id, Shared, name, rest
	if len(parts) < 4 || parts[2] != "Shared" {
		return p, false
	}
	for _, sh := range loadUsers(s.cfg.state).Shares {
		if sh.Name != parts[3] {
			continue
		}
		for _, id := range sh.Members {
			if id == parts[1] {
				if len(parts) == 5 {
					return sh.Source() + "/" + parts[4], true
				}
				return sh.Source(), true
			}
		}
	}
	return p, false
}

const ownerID = statefile.Owner // the NAS owner, as someone a person shares with

type memberKey struct{}

// sharer is who's asking: a person let in, handed on by the front door, or else the owner.
func sharer(r *http.Request) (member, bool) {
	m, ok := r.Context().Value(memberKey{}).(member)
	return m, ok
}

func withMember(r *http.Request, m member) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), memberKey{}, m))
}

// editor says whether someone in a share may change it.

// validSource keeps a share to a folder its sharer owns: anywhere for the owner but people's spaces, and within
// their own space for a person.
func validSource(sh share) bool {
	if sh.Path == "" {
		return true
	}
	if sh.Owner == "" {
		return validSharePath(sh.Path)
	}
	rest, ok := strings.CutPrefix(sh.Path, helpers.SpaceOf(sh.Owner)+"/")
	return ok && validSharePath(rest)
}

func shareNames(doc usersDoc) map[string]string {
	names := map[string]string{ownerID: "NAS owner"}
	for _, m := range doc.Members {
		names[m.ID] = m.Name
	}
	return names
}

func role(editor bool) string {
	if editor {
		return "editor"
	}
	return "reader"
}

// handleShares is the Shared tab: what's shared with the asker, what they share, and for the owner, the shares
// between others.
func (s *server) handleShares(w http.ResponseWriter, r *http.Request) error {
	me, isMember := sharer(r)
	myID := ownerID
	if isMember {
		myID = me.ID
	}
	doc := loadUsers(s.cfg.state)
	names := shareNames(doc)
	people := []map[string]string{}
	if isMember {
		people = append(people, map[string]string{"id": ownerID, "name": names[ownerID]})
	}
	for _, m := range doc.Members {
		if m.ID != myID {
			people = append(people, map[string]string{"id": m.ID, "name": m.Name})
		}
	}
	view := func(sh share) map[string]any {
		who := []map[string]string{}
		for _, id := range sh.Members {
			if names[id] != "" {
				who = append(who, map[string]string{"id": id, "name": names[id], "role": role(sh.Editor(id))})
			}
		}
		mine := sh.By() == myID
		p := sh.Source()
		if isMember {
			if mine {
				p = strings.TrimPrefix(p, helpers.SpaceOf(me.ID)+"/")
			} else {
				p = "Shared/" + sh.Name
			}
		}
		v := map[string]any{"name": sh.Name, "path": p, "by": names[sh.By()], "mine": mine, "people": who, "newFolder": sh.Path == ""}
		if st, err := s.root.Stat(sh.Source()); err == nil && st.Mode().IsRegular() {
			v["file"] = true
		}
		if !mine {
			v["role"] = role(sh.Editor(myID))
		}
		if !isMember {
			v["used"] = s.usageOf(sh.Source(), 10*time.Minute, nil)
		}
		return v
	}
	withMe, byMe, others := []map[string]any{}, []map[string]any{}, []map[string]any{}
	for _, sh := range doc.Shares {
		if !validShare(sh.Name) || !validSource(sh) {
			continue
		}
		switch {
		case sh.By() == myID:
			byMe = append(byMe, view(sh))
		case slices.Contains(sh.Members, myID):
			withMe = append(withMe, view(sh))
		case !isMember:
			others = append(others, view(sh))
		}
	}
	// The film and series library and the house are shared too, by access: the owner sees who has each, a person
	// whether they do.
	given := func(has func(member) bool) any {
		if isMember {
			return slices.ContainsFunc(doc.Members, func(m member) bool { return m.ID == me.ID && has(m) })
		}
		list := []map[string]string{}
		for _, m := range doc.Members {
			if has(m) {
				list = append(list, map[string]string{"id": m.ID, "name": m.Name})
			}
		}
		return list
	}
	media := given(func(m member) bool { return m.Media })
	home := given(func(m member) bool { return m.Home })
	helpers.WriteJSON(w, map[string]any{"withMe": withMe, "byMe": byMe, "others": others, "people": people, "media": media, "home": home})
	return nil
}

// handleShareSave shares a folder, or changes who's in it and what each may do.
func (s *server) handleShareSave(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Name   string
		Path   string // the folder to share; for the owner, empty makes a new one in Shared
		People []struct {
			ID     string
			Editor bool
		}
	}
	if err := helpers.ReadJSON(r, &req); err != nil {
		return err
	}
	me, isMember := sharer(r)
	if !validShare(req.Name) {
		return httpError{Code: http.StatusBadRequest, Msg: "Name it with letters, numbers, spaces, dashes or dots, up to 40."}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	doc := loadUsers(s.cfg.state)
	allowed := map[string]bool{}
	for _, m := range doc.Members {
		allowed[m.ID] = true
	}
	if isMember {
		allowed[ownerID] = true
		delete(allowed, me.ID)
	}
	members, editors := []string{}, []string{}
	for _, p := range req.People {
		if !allowed[p.ID] {
			return httpError{Code: http.StatusBadRequest, Msg: "That person isn't on this NAS."}
		}
		if slices.Contains(members, p.ID) {
			continue
		}
		members = append(members, p.ID)
		if p.Editor {
			editors = append(editors, p.ID)
		}
	}
	for i := range doc.Shares {
		sh := &doc.Shares[i]
		if !strings.EqualFold(sh.Name, req.Name) {
			continue
		}
		if isMember && sh.Owner != me.ID {
			return httpError{Code: http.StatusConflict, Msg: "There's already a shared folder with that name. Pick another."}
		}
		sh.Members, sh.Editors = members, editors
		return s.saveShares(w, doc)
	}
	sh := share{Name: req.Name, Members: members, Editors: editors}
	switch {
	case isMember:
		rel, err := safePath(req.Path)
		if err != nil || rel == "." || !validSharePath(rel) {
			return httpError{Code: http.StatusBadRequest, Msg: "That folder can't be shared."}
		}
		sh.Owner, sh.Path = me.ID, helpers.SpaceOf(me.ID)+"/"+rel
	case req.Path != "":
		if !validSharePath(req.Path) {
			return httpError{Code: http.StatusBadRequest, Msg: "That folder can't be shared."}
		}
		sh.Path = req.Path
	}
	if sh.Path != "" {
		if st, err := s.root.Stat(sh.Path); err != nil || !(st.IsDir() || st.Mode().IsRegular()) {
			return httpError{Code: http.StatusNotFound, Msg: "That isn't on the drive."}
		}
	} else if err := s.root.MkdirAll("Shared/"+req.Name, 0o755); err != nil {
		return err
	}
	doc.Shares = append(doc.Shares, sh)
	return s.saveShares(w, doc)
}

func (s *server) saveShares(w http.ResponseWriter, doc usersDoc) error {
	if err := saveUsers(s.cfg.state, doc); err != nil {
		return err
	}
	helpers.WriteJSON(w, map[string]bool{"ok": true})
	return nil
}

// handleShareRemove stops sharing a folder: by whoever shared it, or the owner. Its files stay where they are.
func (s *server) handleShareRemove(w http.ResponseWriter, r *http.Request) error {
	var req struct{ Name string }
	if err := helpers.ReadJSON(r, &req); err != nil {
		return err
	}
	me, isMember := sharer(r)
	s.mu.Lock()
	defer s.mu.Unlock()
	doc := loadUsers(s.cfg.state)
	kept := doc.Shares[:0]
	for _, sh := range doc.Shares {
		if sh.Name == req.Name {
			if isMember && sh.Owner != me.ID {
				return httpError{Code: http.StatusForbidden, Msg: "Only whoever shared it can stop sharing it."}
			}
			continue
		}
		kept = append(kept, sh)
	}
	doc.Shares = kept
	return s.saveShares(w, doc)
}

/* Following what's shared */

// Shares and links name what they share by its path, so they follow it when it moves (moves.go), and end when it's
// trashed, after asking. Everyone's renames, moves and trashing pass through the owner's V-alt for this, as only it
// can change shares and links.

// driveOf turns a path in someone's space into one on the drive: inside a folder shared with them, where it really is.
func (s *server) driveOf(m member) func(string) string {
	shares := loadUsers(s.cfg.state).Shares
	return func(p string) string {
		if rest, ok := strings.CutPrefix(p, "Shared/"); ok {
			name, inner, _ := strings.Cut(rest, "/")
			for _, sh := range shares {
				if sh.Name == name && slices.Contains(sh.Members, m.ID) {
					return strings.TrimSuffix(sh.Source()+"/"+inner, "/")
				}
			}
		}
		return helpers.SpaceOf(m.ID) + "/" + p
	}
}

// sharedUnder describes what would stop if these paths went: shares of them or of anything in them, and links.
func (s *server) sharedUnder(paths []string) string {
	names := shareNames(loadUsers(s.cfg.state))
	var people []string
	sent := 0
	for _, p := range paths {
		for _, sh := range loadUsers(s.cfg.state).Shares {
			if helpers.Under(sh.Source(), p) {
				for _, id := range sh.Members {
					if n := names[id]; n != "" && !slices.Contains(people, n) {
						people = append(people, n)
					}
				}
			}
		}
		for _, l := range links.Load(s.cfg.state) {
			if helpers.Under(l.Path, p) && l.Expires > time.Now().Unix() {
				sent++
			}
		}
	}
	var bits []string
	if len(people) > 0 {
		bits = append(bits, "shared with "+strings.Join(people, ", "))
	}
	if sent > 0 {
		bits = append(bits, fmt.Sprintf("sent as %d %s", sent, map[bool]string{true: "link", false: "links"}[sent == 1]))
	}
	if len(bits) == 0 {
		return ""
	}
	return "It's " + strings.Join(bits, " and ") + ". Moving it to the Trash stops that."
}

// askBeforeTrash stops trashing something shared or sent as a link until the asker confirms, since the people it's
// shared with lose it; drive turns the asker's paths into the drive's. It says whether the request may go on.
func (s *server) askBeforeTrash(w http.ResponseWriter, r *http.Request, drive func(string) string) bool {
	if !strings.HasPrefix(r.URL.Path, "/api/trash") {
		return true
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBatchBody))
	r.Body.Close()
	if err != nil {
		http.Error(w, "That request wasn't understood.", http.StatusBadRequest)
		return false
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	var req struct {
		Path    string
		Paths   []string
		Confirm bool
	}
	_ = json.Unmarshal(body, &req)
	if req.Confirm {
		return true
	}
	var paths []string
	for _, p := range append(req.Paths, req.Path) {
		if c, err := safePath(p); err == nil && c != "." {
			paths = append(paths, drive(c))
		}
	}
	if what := s.sharedUnder(paths); what != "" {
		helpers.WriteJSONStatus(w, http.StatusConflict, map[string]any{"error": what, "shared": true})
		return false
	}
	return true
}

// handleSharedPaths lists what of the asker's is shared with people, or out as a live link, in their own paths, so
// Files can badge it.
func (s *server) handleSharedPaths(w http.ResponseWriter, r *http.Request) error {
	me, isMember := sharer(r)
	mine := func(p string) (string, bool) {
		if !isMember {
			return p, true
		}
		return strings.CutPrefix(p, helpers.SpaceOf(me.ID)+"/")
	}
	people, linked := []string{}, []string{}
	for _, sh := range loadUsers(s.cfg.state).Shares {
		if p, ok := mine(sh.Source()); ok && len(sh.Members) > 0 && (!isMember || sh.Owner == me.ID) {
			people = append(people, p)
		}
	}
	now := time.Now().Unix()
	for _, l := range links.Load(s.cfg.state) {
		if p, ok := mine(l.Path); ok && l.Expires > now && (!isMember || l.By == me.ID) {
			linked = append(linked, p)
		}
	}
	helpers.WriteJSON(w, map[string]any{"people": people, "links": linked})
	return nil
}
