package main

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// People: the owner can let others in. Each person gets their own Vault, a separate process that the system lets see
// only their own folder (.nas_users/<id>) and Shared, so no bug in the app can show one person another's files. The
// owner's Vault is the front door: it recognises each person from Tailscale and hands their requests to their Vault.
// Adding someone only writes users.json; `vault users`, run as root when that file changes, creates their folders
// and starts their Vault (vault@<id>.service).

const (
	usersDir    = UsersDir              // everyone's spaces, hidden at the top of the drive
	removedDir  = usersDir + "/Removed" // the spaces of people removed, kept a while; ids are lowercase, so none is "Removed"
	keepRemoved = 30 * 24 * time.Hour
	firstPort   = 8090
	maxMembers  = 20
)

// The people on this NAS, as kept in users.json (Users).
type (
	member   = Member
	usersDoc = Users
	removed  = Removed
)

type members struct {
	mu      sync.Mutex
	path    string
	seen    os.FileInfo // users.json as last read
	list    []member
	proxies map[string]*httputil.ReverseProxy
}

func loadUsers(state string) usersDoc {
	d, _ := UsersFile(state).Load()
	return d
}

func saveUsers(state string, d usersDoc) error {
	if d.Members == nil {
		d.Members = []member{}
	}
	if d.Shares == nil {
		d.Shares = []share{}
	}
	b, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return err
	}
	// Under the file's lock, as every change to a shared state file is (the owner's V-alt is its only writer; its
	// callers hold s.mu for the read before).
	f := UsersFile(state)
	unlock := f.Lock()
	defer unlock()
	return WriteFileAtomic(f.Path, b, f.Perm)
}

func loadMembers(state string) []member { return loadUsers(state).Members }

func saveMembers(state string, list []member) error {
	d := loadUsers(state)
	d.Members = list
	// Someone removed leaves every shared folder too, and what they shared stops being shared.
	ids := map[string]bool{ownerID: true}
	for _, m := range list {
		ids[m.ID] = true
	}
	kept := d.Shares[:0]
	for _, sh := range d.Shares {
		if sh.Owner == "" || ids[sh.Owner] {
			kept = append(kept, sh)
		}
	}
	d.Shares = kept
	if slices.ContainsFunc(Load(state), func(l shareLink) bool { return !ids[l.By] }) {
		_ = changeLinks(state, func(list []shareLink) ([]shareLink, error) {
			return slices.DeleteFunc(list, func(l shareLink) bool { return !ids[l.By] }), nil
		})
	}
	for i := range d.Shares {
		kept := d.Shares[i].Members[:0]
		for _, id := range d.Shares[i].Members {
			if ids[id] {
				kept = append(kept, id)
			}
		}
		d.Shares[i].Members = kept
	}
	return saveUsers(state, d)
}

// forLogin finds the person a Tailscale login belongs to, rereading users.json when it changes.
func (ms *members) forLogin(login string) (member, *httputil.ReverseProxy, bool) {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	// Changed: another file put in its place (every save is one), or the same file rewritten. Its time alone can
	// miss two saves within one tick of the clock.
	if st, err := os.Stat(ms.path); err == nil && (ms.seen == nil || !os.SameFile(st, ms.seen) || !st.ModTime().Equal(ms.seen.ModTime()) || st.Size() != ms.seen.Size()) {
		ms.seen = st
		ms.list = loadMembers(filepath.Dir(ms.path))
		ms.proxies = map[string]*httputil.ReverseProxy{}
	} else if err != nil {
		ms.list = nil
	}
	for _, m := range ms.list {
		if login != "" && strings.EqualFold(m.Login, login) {
			p := ms.proxies[m.ID]
			if p == nil {
				target, _ := url.Parse(fmt.Sprintf("http://127.0.0.1:%d", m.Port))
				p = httputil.NewSingleHostReverseProxy(target)
				p.FlushInterval = -1 // streamed answers pass straight through
				name := m.Name
				p.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
					log.Printf("%s's V-alt: %v", name, err)
					http.Error(w, "Your space on this NAS is starting up. Try again in a minute.", http.StatusServiceUnavailable)
				}
				ms.proxies[m.ID] = p
			}
			return m, p, true
		}
	}
	return member{}, nil, false
}

// Storage use, by walking a folder. Results are kept for a few minutes, since walking is slow on the Pi.
type usageCache struct {
	mu   sync.Mutex
	when map[string]time.Time
	size map[string]int64
}

func (s *server) usageOf(p string, maxAge time.Duration, skip func(string) bool) int64 {
	s.usage.mu.Lock()
	if s.usage.size == nil {
		s.usage.size, s.usage.when = map[string]int64{}, map[string]time.Time{}
	}
	if t, ok := s.usage.when[p]; ok && time.Since(t) < maxAge {
		n := s.usage.size[p]
		s.usage.mu.Unlock()
		return n
	}
	s.usage.mu.Unlock()
	var total int64
	_ = fs.WalkDir(s.root.FS(), p, func(q string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() && q != p && ((skip != nil && skip(q)) || s.netDriveFolder(q)) {
			return fs.SkipDir
		}
		if d.Type().IsRegular() {
			if info, err := d.Info(); err == nil {
				total += info.Size()
			}
		}
		return nil
	})
	s.usage.mu.Lock()
	s.usage.size[p], s.usage.when[p] = total, time.Now()
	s.usage.mu.Unlock()
	return total
}

// notTheirs says a folder in a person's space isn't theirs to count: Shared (what others shared with them), and the
// owner's films and series, which appear in their space to watch.
func notTheirs(q string) bool {
	_, library := Dirs[q]
	return q == "Shared" || library
}

// roomFor checks a person's storage limit before something new is stored. Only what they keep counts towards it.
func (s *server) roomFor(size int64) error {
	if !s.cfg.member || s.cfg.quota <= 0 {
		return nil
	}
	used := s.usageOf(".", time.Minute, notTheirs)
	if used+size > s.cfg.quota {
		return httpError{Code: http.StatusInsufficientStorage, Msg: fmt.Sprintf("Your space is full: %s of %s used. Delete something, or ask for more.", HumanBytes(used), HumanBytes(s.cfg.quota))}
	}
	return nil
}

func (s *server) handleMe(w http.ResponseWriter, r *http.Request) error {
	if s.cfg.member {
		used := s.usageOf(".", time.Minute, notTheirs)
		WriteJSON(w, map[string]any{"role": "member", "name": s.cfg.name, "quota": s.cfg.quota, "used": used, "shares": s.myShares(), "media": s.hasMedia(), "home": s.hasHome(), "downloads": s.access().Downloads,
			"pdfPreviews": s.thumbs.Can("a.pdf"), "lang": preferredLang(), "langWords": Words(preferredLang())})
		return nil
	}
	WriteJSON(w, map[string]any{"role": "owner", "media": true, "home": true, "downloads": addonsOf(s.cfg.state).Downloads, "pdfPreviews": s.thumbs.Can("a.pdf"), "lang": preferredLang(), "langWords": Words(preferredLang())})
	return nil
}

func (s *server) handlePeople(w http.ResponseWriter, r *http.Request) error {
	list := loadMembers(s.cfg.state)
	fresh := r.URL.Query().Get("fresh") == "1"
	age := 10 * time.Minute
	if fresh {
		age = 0
	}
	out := make([]map[string]any, 0, len(list))
	var others int64
	for _, m := range list {
		used := s.usageOf(SpaceOf(m.ID), age, nil)
		others += used
		out = append(out, map[string]any{"id": m.ID, "login": m.Login, "name": m.Name, "quota": m.Quota, "used": used, "added": m.Added, "media": m.Media, "home": m.Home, "backup": !m.NoBackup})
	}
	gone := []map[string]any{}
	var goneUsed int64
	for _, x := range loadUsers(s.cfg.state).Removed {
		used := s.usageOf(removedDir+"/"+x.Folder, age, nil)
		goneUsed += used
		gone = append(gone, map[string]any{"name": x.Name, "login": x.Login, "folder": x.Folder, "path": removedDir + "/" + x.Folder,
			"used": used, "deletes": time.Unix(x.RemovedAt, 0).Add(keepRemoved).Unix()})
	}
	shared := s.usageOf("Shared", age, nil)
	var total, free int64
	var st syscall.Statfs_t
	if err := syscall.Statfs(s.cfg.root, &st); err == nil {
		total, free = int64(st.Blocks)*int64(st.Bsize), int64(st.Bavail)*int64(st.Bsize)
	}
	// Everything else on the drive is the owner's.
	mine := total - free - others - shared - goneUsed
	if mine < 0 {
		mine = 0
	}
	WriteJSON(w, map[string]any{"members": out, "removed": gone, "removedUsed": goneUsed, "shared": shared, "owner": mine, "total": total, "free": free})
	return nil
}

var (
	reLogin = regexp.MustCompile(`^[^\s@]+@[^\s@]+$`)
	reID    = regexp.MustCompile(`[^a-z0-9]+`)
)

func (s *server) handlePeopleAdd(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Login, Name string
		QuotaGB     float64
		Media, Home bool
	}
	if err := ReadJSON(r, &req); err != nil {
		return err
	}
	req.Login = strings.ToLower(strings.TrimSpace(req.Login))
	req.Name = strings.Join(strings.Fields(req.Name), " ")
	if !reLogin.MatchString(req.Login) || len(req.Login) > 254 {
		return httpError{Code: http.StatusBadRequest, Msg: "Enter the email address they sign in to Tailscale with."}
	}
	if strings.EqualFold(req.Login, s.cfg.owner) {
		return httpError{Code: http.StatusBadRequest, Msg: "That's you."}
	}
	if req.Name == "" || len(req.Name) > 40 || strings.ContainsAny(req.Name, "\"\\$`\n") {
		return httpError{Code: http.StatusBadRequest, Msg: "Give them a short name, without quotes."}
	}
	if req.QuotaGB < 0 || req.QuotaGB > 100000 {
		return httpError{Code: http.StatusBadRequest, Msg: "The storage limit doesn't look right."}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	list := loadMembers(s.cfg.state)
	if len(list) >= maxMembers {
		return httpError{Code: http.StatusBadRequest, Msg: "That's as many people as this NAS can serve."}
	}
	base := strings.Trim(reID.ReplaceAllString(strings.ToLower(req.Name), "-"), "-")
	if base == "" {
		base = "person"
	}
	if len(base) > 20 {
		base = base[:20]
	}
	id, port := base, freePort(list)
	taken := map[string]bool{}
	for _, m := range list {
		if strings.EqualFold(m.Login, req.Login) {
			return httpError{Code: http.StatusConflict, Msg: m.Name + " already has that login."}
		}
		taken[m.ID] = true
	}
	for n := 2; taken[id]; n++ {
		id = base + strconv.Itoa(n)
	}
	m := member{ID: id, Login: req.Login, Name: req.Name, Port: port, Quota: int64(req.QuotaGB * 1e9), Added: time.Now().Unix(), Media: req.Media, Home: req.Home}
	if err := s.root.MkdirAll(SpaceOf(id), 0o755); err != nil {
		return err
	}
	_ = s.root.MkdirAll("Shared", 0o755)
	doc := loadUsers(s.cfg.state)
	doc.Members = append(list, m)
	if err := saveUsers(s.cfg.state, doc); err != nil {
		return err
	}
	WriteJSON(w, map[string]any{"id": id})
	return nil
}

func (s *server) handlePeopleChange(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		ID      string
		Remove  bool
		QuotaGB *float64
		Media   *bool
		Home    *bool
		Backup  *bool
	}
	if err := ReadJSON(r, &req); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	list := loadMembers(s.cfg.state)
	kept := list[:0]
	var gone *member
	found := false
	for _, m := range list {
		if m.ID == req.ID {
			found = true
			if req.Remove {
				gone = &m
				continue
			}
			if req.QuotaGB != nil {
				if *req.QuotaGB < 0 || *req.QuotaGB > 100000 {
					return httpError{Code: http.StatusBadRequest, Msg: "The storage limit doesn't look right."}
				}
				m.Quota = int64(*req.QuotaGB * 1e9)
			}
			if req.Media != nil {
				m.Media = *req.Media
			}
			if req.Home != nil {
				m.Home = *req.Home
			}
			if req.Backup != nil {
				m.NoBackup = !*req.Backup
			}
		}
		kept = append(kept, m)
	}
	if !found {
		return httpError{Code: http.StatusNotFound, Msg: "That person isn't on this NAS."}
	}
	if err := saveMembers(s.cfg.state, kept); err != nil {
		return err
	}
	if gone != nil {
		if err := s.setAside(*gone); err != nil {
			return err
		}
	}
	WriteJSON(w, map[string]bool{"ok": true})
	return nil
}

// setAside moves someone's space to removedDir, to be deleted in 30 days unless they're restored first. Holds s.mu.
func (s *server) setAside(m member) error {
	now := time.Now()
	if err := s.root.MkdirAll(removedDir, 0o755); err != nil {
		return err
	}
	folder, err := s.uniqueName(removedDir, m.ID+" "+now.Format("2006-01-02"))
	if err != nil {
		return err
	}
	if _, err := s.root.Stat(SpaceOf(m.ID)); err == nil {
		if err := s.root.Rename(SpaceOf(m.ID), removedDir+"/"+folder); err != nil {
			return err
		}
	} else if err := s.root.Mkdir(removedDir+"/"+folder, 0o755); err != nil {
		return err
	}
	doc := loadUsers(s.cfg.state)
	doc.Removed = append(doc.Removed, removed{Member: m, Folder: folder, RemovedAt: now.Unix()})
	return saveUsers(s.cfg.state, doc)
}

func findRemoved(doc usersDoc, folder string) int {
	return slices.IndexFunc(doc.Removed, func(x removed) bool { return x.Folder == folder })
}

// handlePeopleRestore lets someone removed back in, with their space as they left it.
func (s *server) handlePeopleRestore(w http.ResponseWriter, r *http.Request) error {
	var req struct{ Folder string }
	if err := ReadJSON(r, &req); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	doc := loadUsers(s.cfg.state)
	i := findRemoved(doc, req.Folder)
	if i < 0 {
		return httpError{Code: http.StatusNotFound, Msg: "Their files aren't kept any more."}
	}
	m := doc.Removed[i].Member
	for _, x := range doc.Members {
		if x.ID == m.ID {
			return httpError{Code: http.StatusConflict, Msg: "Someone else on this NAS has their name now. Rename or remove them first."}
		}
		if strings.EqualFold(x.Login, m.Login) {
			return httpError{Code: http.StatusConflict, Msg: x.Name + " has that login now."}
		}
	}
	if slices.ContainsFunc(doc.Members, func(x member) bool { return x.Port == m.Port }) || reservedPort(m.Port) {
		m.Port = freePort(doc.Members)
	}
	if len(doc.Members) >= maxMembers {
		return httpError{Code: http.StatusBadRequest, Msg: "That's as many people as this NAS can serve."}
	}
	if err := s.root.Rename(removedDir+"/"+req.Folder, SpaceOf(m.ID)); err != nil {
		return err
	}
	doc.Members = append(doc.Members, m)
	doc.Removed = slices.Delete(doc.Removed, i, i+1)
	if err := saveUsers(s.cfg.state, doc); err != nil {
		return err
	}
	WriteJSON(w, map[string]bool{"ok": true})
	return nil
}

// handlePeopleForget deletes a removed person's files now, without waiting.
func (s *server) handlePeopleForget(w http.ResponseWriter, r *http.Request) error {
	var req struct{ Folder string }
	if err := ReadJSON(r, &req); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	doc := loadUsers(s.cfg.state)
	i := findRemoved(doc, req.Folder)
	if i < 0 {
		return httpError{Code: http.StatusNotFound, Msg: "Their files aren't kept any more."}
	}
	if err := s.root.RemoveAll(removedDir + "/" + req.Folder); err != nil {
		return err
	}
	doc.Removed = slices.Delete(doc.Removed, i, i+1)
	if err := saveUsers(s.cfg.state, doc); err != nil {
		return err
	}
	WriteJSON(w, map[string]bool{"ok": true})
	return nil
}

// purgeRemoved, daily, deletes removed people's spaces once kept 30 days, telling the owner 3 days before.
func (s *server) purgeRemoved(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	doc := loadUsers(s.cfg.state)
	kept, changed := doc.Removed[:0], false
	var notes []notice
	var push []map[string]string
	for _, x := range doc.Removed {
		ends := time.Unix(x.RemovedAt, 0).Add(keepRemoved)
		switch {
		case !now.Before(ends):
			if err := s.root.RemoveAll(removedDir + "/" + x.Folder); err != nil {
				log.Printf("removed people: %v", err)
				kept = append(kept, x)
				continue
			}
			changed = true
			continue
		case !x.Warned && ends.Sub(now) <= 3*24*time.Hour:
			n := notice{ID: fmt.Sprintf("%d-removed-%s", now.UnixNano(), x.ID), Time: now.Unix(), Kind: "removed", Level: "warning",
				Title: x.Name + "'s files go soon",
				Body:  fmt.Sprintf("They'll be deleted for good on %s. To keep them, restore %s or copy them out, in People.", ends.Format("2 Jan"), x.Name),
				Link:  "#/people"}
			notes = append(notes, n)
			push = append(push, map[string]string{"title": n.Title, "body": n.Body, "tag": "removed-" + x.Folder, "link": n.Link})
			x.Warned, changed = true, true
		}
		kept = append(kept, x)
	}
	if !changed {
		return
	}
	doc.Removed = kept
	if err := saveUsers(s.cfg.state, doc); err != nil {
		log.Printf("removed people: %v", err)
	}
	if len(notes) > 0 {
		s.addNotices(notes, push)
	}
}

// moveUsersFolder brings the older layout up to date, once: people's spaces move from Users to the hidden .nas_users,
// and shares and links follow them.
func (s *server) moveUsersFolder() {
	if _, err := s.root.Stat("Users"); err != nil {
		return
	}
	if _, err := s.root.Stat(usersDir); err == nil {
		return
	}
	if err := s.root.Rename("Users", usersDir); err != nil {
		log.Printf("people's spaces: %v", err)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.followShares([]move{{"Users", usersDir}})
	s.changed()
}

// hasHome says whether this Vault's person was given the house, as `vault users` wrote it.
func (s *server) hasHome() bool { return s.access().Home }

// access is what this Vault's person was given, as `vault users` wrote it.
func (s *server) access() MemberAccess {
	a, _ := AccessFile(s.cfg.state).Load()
	return a
}

// hasMedia says whether this Vault's person was given media access, as `vault users` wrote it.
func (s *server) hasMedia() bool { return s.access().Media }

// freePort is the lowest port from firstPort up that no one's V-alt has and none of V-alt's own parts use.
func freePort(list []member) int {
	for p := firstPort; ; p++ {
		if !reservedPort(p) && !slices.ContainsFunc(list, func(m member) bool { return m.Port == p }) {
			return p
		}
	}
}

// reservedPort says whether one of V-alt's own parts (the house, the add-on, the link server, the Mac helper's
// port) listens on port, as the install profile sets them.
func reservedPort(port int) bool {
	for _, addr := range []string{AppAddr, LinksAddr, HomeAddr, DownloadsAddr, MacAddr} {
		if _, p, err := net.SplitHostPort(addr); err == nil && p == strconv.Itoa(port) {
			return true
		}
	}
	return false
}

// Sharing: anyone on the NAS can share one of their folders with chosen people, each as a reader (open, watch and
// download) or an editor (add, change and delete too). The owner can also make a new folder to share, which lives in
// Shared/<name>. Everyone in a share finds it in their Shared tab, with who shared it and what they may do; the
// folder itself is plugged into each person's space by `vault users`, read-only for readers.

// A shared folder and the people in it. Only they see it, under Shared in their space and in their Shared tab.
type share = Share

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
		for _, d := range []string{MoviesDir, ShowsDir} {
			fmt.Fprintf(&b, "BindReadOnlyPaths=\"%s/%s\":\"%s/%s/%s\"\n", root, d, root, SpaceOf(id), d)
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
				fmt.Fprintf(&b, "%s=-\"%s/%s\":\"%s/%s/Shared/%s\"\n", directive, root, sh.Source(), root, SpaceOf(id), sh.Name)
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
			ms.Path = strings.TrimPrefix(sh.Path, SpaceOf(id)+"/")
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
	ReadJSONFile(filepath.Join(s.cfg.state, "shares.json"), &list)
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
		if Under(p, SpaceOf(m.ID)) {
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

const ownerID = Owner // the NAS owner, as someone a person shares with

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
	rest, ok := strings.CutPrefix(sh.Path, SpaceOf(sh.Owner)+"/")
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
				p = strings.TrimPrefix(p, SpaceOf(me.ID)+"/")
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
	WriteJSON(w, map[string]any{"withMe": withMe, "byMe": byMe, "others": others, "people": people, "media": media, "home": home})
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
	if err := ReadJSON(r, &req); err != nil {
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
		sh.Owner, sh.Path = me.ID, SpaceOf(me.ID)+"/"+rel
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
	WriteJSON(w, map[string]bool{"ok": true})
	return nil
}

// handleShareRemove stops sharing a folder: by whoever shared it, or the owner. Its files stay where they are.
func (s *server) handleShareRemove(w http.ResponseWriter, r *http.Request) error {
	var req struct{ Name string }
	if err := ReadJSON(r, &req); err != nil {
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
		return SpaceOf(m.ID) + "/" + p
	}
}

// sharedUnder describes what would stop if these paths went: shares of them or of anything in them, and links.
func (s *server) sharedUnder(paths []string) string {
	names := shareNames(loadUsers(s.cfg.state))
	var people []string
	sent := 0
	for _, p := range paths {
		for _, sh := range loadUsers(s.cfg.state).Shares {
			if Under(sh.Source(), p) {
				for _, id := range sh.Members {
					if n := names[id]; n != "" && !slices.Contains(people, n) {
						people = append(people, n)
					}
				}
			}
		}
		for _, l := range Load(s.cfg.state) {
			if Under(l.Path, p) && l.Expires > time.Now().Unix() {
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
		WriteJSONStatus(w, http.StatusConflict, map[string]any{"error": what, "shared": true})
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
		return strings.CutPrefix(p, SpaceOf(me.ID)+"/")
	}
	people, linked := []string{}, []string{}
	for _, sh := range loadUsers(s.cfg.state).Shares {
		if p, ok := mine(sh.Source()); ok && len(sh.Members) > 0 && (!isMember || sh.Owner == me.ID) {
			people = append(people, p)
		}
	}
	now := time.Now().Unix()
	for _, l := range Load(s.cfg.state) {
		if p, ok := mine(l.Path); ok && l.Expires > now && (!isMember || l.By == me.ID) {
			linked = append(linked, p)
		}
	}
	WriteJSON(w, map[string]any{"people": people, "links": linked})
	return nil
}

// The notification trail: finished downloads, and alerts from the health check as they start and clear.
// Vault itself can't reach the internet (its service only talks to localhost), so anything that should also
// reach a phone goes into an outbox that the health check, which may go online, sends straight away.

const (
	noticesFile = "notifications.json"
	outboxFile  = "push-outbox"
	maxNotices  = 200
)

type notice = Notice

type noticeState struct {
	Items    []notice          `json:"items"`
	ReadUpTo int64             `json:"readUpTo"`
	Alerts   map[string]string `json:"alerts"`  // alerts in force, key to title
	Levels   map[string]string `json:"levels"`  // and their levels
	Cleared  map[string]int64  `json:"cleared"` // when alerts last went away, so one back soon after isn't said again
}

var noticeMu sync.Mutex

func loadNotices(state string) noticeState {
	var ns noticeState
	ReadJSONFile(filepath.Join(state, noticesFile), &ns)
	if ns.Alerts == nil {
		ns.Alerts = map[string]string{}
	}
	if ns.Levels == nil {
		ns.Levels = map[string]string{}
	}
	if ns.Cleared == nil {
		ns.Cleared = map[string]int64{}
	}
	return ns
}

func saveNotices(state string, ns noticeState) error {
	if len(ns.Items) > maxNotices {
		ns.Items = ns.Items[:maxNotices]
	}
	b, err := json.Marshal(ns)
	if err != nil {
		return err
	}
	return WriteFileAtomic(filepath.Join(state, noticesFile), b, 0o600)
}

// outbox holds push messages for the health check, which may go online, to send. V-alt and each person's V-alt add
// to it; the health check's path unit notices and takes them.
func outbox(state string) Doc[[]map[string]string] {
	return Doc[[]map[string]string]{Path: filepath.Join(state, outboxFile), Perm: 0o600}
}

// queuePush adds messages to the outbox.
func queuePush(state string, msgs []map[string]string) error {
	return outbox(state).Update(func(q *[]map[string]string) error { *q = append(*q, msgs...); return nil })
}

// sendOutbox runs in the health check. It takes the messages out under the outbox's lock, so one added meanwhile
// waits for the next run: never lost, never sent twice.
func sendOutbox(state, subject string) {
	msgs, _, err := outbox(state).Take()
	if err != nil {
		log.Printf("outbox: %v", err)
	}
	for _, m := range msgs {
		if _, err := sendPush(state, subject, m, false); err != nil {
			log.Printf("sending %q: %v", m["title"], err)
		}
	}
}

func (s *server) watchNotices(ctx context.Context) {
	for {
		s.checkNotices(time.Now())
		select {
		case <-ctx.Done():
			return
		case <-time.After(15 * time.Second):
		}
	}
}

// checkNotices compares downloads and alerts with what was seen last time and records what changed.
func (s *server) checkNotices(now time.Time) {
	noticeMu.Lock()
	defer noticeMu.Unlock()
	ns := loadNotices(s.cfg.state)
	var fresh []notice
	var push []map[string]string
	changed := false
	add := func(n notice) {
		n.Time = now.Unix()
		n.ID = fmt.Sprintf("%d-%d", now.UnixNano(), len(fresh))
		fresh = append(fresh, n)
	}

	// Alerts are pushed by the health check already; here they only join the trail, and say when they clear.
	if h, _, ok := LoadStatus(s.cfg.state); ok {
		active, levels := map[string]string{}, map[string]string{}
		for _, a := range h.Alerts {
			active[a.Key], levels[a.Key] = a.Title, a.Level
			// New, and not just back after clearing a little while ago (a drive hovering around a line).
			if _, seen := ns.Alerts[a.Key]; !seen && now.Unix()-ns.Cleared[a.Key] >= QuietAfterClear {
				add(notice{Kind: "alert", Level: a.Level, Title: a.Title, Body: a.Detail, Link: "#/nas"})
			}
		}
		for key, title := range ns.Alerts {
			if _, still := active[key]; !still {
				ns.Cleared[key] = now.Unix()
				changed = true
				// Only a serious one's going away is said; a warning that passes just leaves.
				if AnnounceRecovery(ns.Levels[key]) {
					t, body := Recovered(key, title)
					add(notice{Kind: "resolved", Level: "good", Title: t, Body: body, Link: "#/nas"})
				}
			}
		}
		if fmt.Sprint(active) != fmt.Sprint(ns.Alerts) || fmt.Sprint(levels) != fmt.Sprint(ns.Levels) {
			ns.Alerts, ns.Levels = active, levels
			changed = true
		}
	}

	if !changed && len(fresh) == 0 {
		return
	}
	// Newest first.
	for i, j := 0, len(fresh)-1; i < j; i, j = i+1, j-1 {
		fresh[i], fresh[j] = fresh[j], fresh[i]
	}
	ns.Items = append(fresh, ns.Items...)
	keepNotices(s.cfg.state, ns, push)
}

// addNotices records notifications from elsewhere (the downloads add-on) and queues their phone messages.
func (s *server) addNotices(items []notice, push []map[string]string) {
	noticeMu.Lock()
	defer noticeMu.Unlock()
	ns := loadNotices(s.cfg.state)
	ns.Items = append(items, ns.Items...)
	keepNotices(s.cfg.state, ns, push)
}

// keepNotices saves the notifications and queues their phone messages.
func keepNotices(state string, ns noticeState, push []map[string]string) {
	err := saveNotices(state, ns)
	if err == nil && len(push) > 0 {
		err = queuePush(state, push)
	}
	if err != nil {
		log.Printf("notifications: %v", err)
	}
}

func (s *server) handleNotices(w http.ResponseWriter, r *http.Request) error {
	noticeMu.Lock()
	ns := loadNotices(s.cfg.state)
	noticeMu.Unlock()
	unread := 0
	for _, n := range ns.Items {
		if n.Time > ns.ReadUpTo {
			unread++
		}
	}
	if ns.Items == nil {
		ns.Items = []notice{}
	}
	WriteJSON(w, map[string]any{"items": ns.Items, "unread": unread, "readUpTo": ns.ReadUpTo})
	return nil
}

func (s *server) handleNoticesRead(w http.ResponseWriter, r *http.Request) error {
	noticeMu.Lock()
	defer noticeMu.Unlock()
	ns := loadNotices(s.cfg.state)
	if len(ns.Items) > 0 {
		ns.ReadUpTo = ns.Items[0].Time
	}
	if err := saveNotices(s.cfg.state, ns); err != nil {
		return err
	}
	WriteJSON(w, map[string]bool{"ok": true})
	return nil
}

func (s *server) handleNoticesClear(w http.ResponseWriter, r *http.Request) error {
	noticeMu.Lock()
	defer noticeMu.Unlock()
	ns := loadNotices(s.cfg.state)
	ns.Items = nil
	ns.ReadUpTo = 0
	if err := saveNotices(s.cfg.state, ns); err != nil {
		return err
	}
	WriteJSON(w, map[string]bool{"ok": true})
	return nil
}

// Phone alerts use standard Web Push: no account, and the message is encrypted so that only the phone can read it.

type pushKeys struct {
	Public  string `json:"public"`
	Private string `json:"private"`
}

type subscription struct {
	Endpoint string `json:"endpoint"`
	P256dh   string `json:"p256dh"`
	Auth     string `json:"auth"`
}

var b64 = base64.RawURLEncoding

func loadOrCreateKeys(state string) (pushKeys, error) {
	p := filepath.Join(state, "vapid.json")
	var k pushKeys
	data, err := os.ReadFile(p)
	if err == nil {
		return k, json.Unmarshal(data, &k)
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return k, err
	}
	priv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return k, err
	}
	k = pushKeys{Public: b64.EncodeToString(priv.PublicKey().Bytes()), Private: b64.EncodeToString(priv.Bytes())}
	data, _ = json.Marshal(k)
	return k, WriteFileAtomic(p, data, 0o600)
}

func loadSubscriptions(state string) []subscription {
	var subs []subscription
	ReadJSONFile(filepath.Join(state, "push.json"), &subs)
	return subs
}

func saveSubscriptions(state string, subs []subscription) error {
	data, err := json.Marshal(subs)
	if err != nil {
		return err
	}
	return WriteFileAtomic(filepath.Join(state, "push.json"), data, 0o600)
}

// Only real push services: this stops a stored address from making the Pi call somewhere else.
func validEndpoint(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" {
		return false
	}
	h := strings.ToLower(u.Hostname())
	if h == "fcm.googleapis.com" || h == "updates.push.services.mozilla.com" || h == "web.push.apple.com" {
		return true
	}
	return strings.HasSuffix(h, ".notify.windows.com")
}

func (s *server) handlePushKey(w http.ResponseWriter, r *http.Request) error {
	s.pushMu.Lock()
	defer s.pushMu.Unlock()
	k, err := loadOrCreateKeys(s.cfg.state)
	if err != nil {
		return err
	}
	WriteJSON(w, map[string]any{"key": k.Public, "count": len(loadSubscriptions(s.cfg.state))})
	return nil
}

func (s *server) handlePushSubscribe(w http.ResponseWriter, r *http.Request) error {
	var sub subscription
	if err := ReadJSON(r, &sub); err != nil {
		return err
	}
	bad := httpError{Code: http.StatusBadRequest, Msg: "That subscription isn't valid."}
	if !validEndpoint(sub.Endpoint) {
		return bad
	}
	pub, err := b64.DecodeString(sub.P256dh)
	if err != nil {
		return bad
	}
	if _, err := ecdh.P256().NewPublicKey(pub); err != nil {
		return bad
	}
	if auth, err := b64.DecodeString(sub.Auth); err != nil || len(auth) != 16 {
		return bad
	}
	s.pushMu.Lock()
	defer s.pushMu.Unlock()
	subs := []subscription{sub}
	for _, old := range loadSubscriptions(s.cfg.state) {
		if old.Endpoint != sub.Endpoint && len(subs) < 8 {
			subs = append(subs, old)
		}
	}
	if err := saveSubscriptions(s.cfg.state, subs); err != nil {
		return err
	}
	WriteJSON(w, map[string]bool{"ok": true})
	return nil
}

func (s *server) handlePushUnsubscribe(w http.ResponseWriter, r *http.Request) error {
	var req struct{ Endpoint string }
	if err := ReadJSON(r, &req); err != nil {
		return err
	}
	s.pushMu.Lock()
	defer s.pushMu.Unlock()
	subs := []subscription{}
	for _, old := range loadSubscriptions(s.cfg.state) {
		if old.Endpoint != req.Endpoint {
			subs = append(subs, old)
		}
	}
	if err := saveSubscriptions(s.cfg.state, subs); err != nil {
		return err
	}
	WriteJSON(w, map[string]bool{"ok": true})
	return nil
}

func (s *server) handlePushTest(w http.ResponseWriter, r *http.Request) error {
	// Written in place, not replaced: the path unit watching it reacts to a write, not to a new file put over it.
	if err := os.WriteFile(filepath.Join(s.cfg.state, "push-test"), []byte("1"), 0o644); err != nil {
		return err
	}
	WriteJSON(w, map[string]bool{"ok": true})
	return nil
}

// encryptPush is the aes128gcm message format of RFC 8188, keyed as RFC 8291 describes.
func encryptPush(plain, uaPublic, authSecret []byte) ([]byte, error) {
	peer, err := ecdh.P256().NewPublicKey(uaPublic)
	if err != nil {
		return nil, err
	}
	as, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	shared, err := as.ECDH(peer)
	if err != nil {
		return nil, err
	}
	asPublic := as.PublicKey().Bytes()
	ikm, err := hkdf.Key(sha256.New, shared, authSecret, "WebPush: info\x00"+string(uaPublic)+string(asPublic), 32)
	if err != nil {
		return nil, err
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	cek, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, err
	}
	nonce, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	out.Write(salt)
	_ = binary.Write(&out, binary.BigEndian, uint32(4096))
	out.WriteByte(byte(len(asPublic)))
	out.Write(asPublic)
	out.Write(gcm.Seal(nil, nonce, append(bytes.Clone(plain), 2), nil))
	return out.Bytes(), nil
}

func vapidHeader(endpoint, subject string, k pushKeys) (string, error) {
	raw, err := b64.DecodeString(k.Private)
	if err != nil {
		return "", err
	}
	key, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), raw)
	if err != nil {
		return "", err
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", err
	}
	claims, _ := json.Marshal(map[string]any{"aud": u.Scheme + "://" + u.Host, "exp": time.Now().Add(12 * time.Hour).Unix(), "sub": subject})
	signing := b64.EncodeToString([]byte(`{"typ":"JWT","alg":"ES256"}`)) + "." + b64.EncodeToString(claims)
	digest := sha256.Sum256([]byte(signing))
	r, s, err := ecdsa.Sign(rand.Reader, key, digest[:])
	if err != nil {
		return "", err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return fmt.Sprintf("vapid t=%s.%s, k=%s", signing, b64.EncodeToString(sig), k.Public), nil
}

// sendPush delivers one message to every registered device and forgets any the push service says are gone.
func sendPush(state, subject string, payload any, urgent bool) (sent int, err error) {
	subs := loadSubscriptions(state)
	if len(subs) == 0 {
		return 0, nil
	}
	keys, err := loadOrCreateKeys(state)
	if err != nil {
		return 0, err
	}
	plain, err := json.Marshal(payload)
	if err != nil {
		return 0, err
	}
	client := &http.Client{Timeout: 20 * time.Second}
	keep := subs[:0:0]
	for _, sub := range subs {
		if !validEndpoint(sub.Endpoint) {
			continue
		}
		keep = append(keep, sub)
		pub, e1 := b64.DecodeString(sub.P256dh)
		auth, e2 := b64.DecodeString(sub.Auth)
		if e1 != nil || e2 != nil {
			continue
		}
		body, e := encryptPush(plain, pub, auth)
		if e != nil {
			err = e
			continue
		}
		header, e := vapidHeader(sub.Endpoint, subject, keys)
		if e != nil {
			err = e
			continue
		}
		req, e := http.NewRequest("POST", sub.Endpoint, bytes.NewReader(body))
		if e != nil {
			err = e
			continue
		}
		req.Header.Set("Authorization", header)
		req.Header.Set("Content-Encoding", "aes128gcm")
		req.Header.Set("Content-Type", "application/octet-stream")
		req.Header.Set("TTL", "86400")
		if urgent {
			req.Header.Set("Urgency", "high")
		}
		res, e := client.Do(req)
		if e != nil {
			err = e
			continue
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
		res.Body.Close()
		switch {
		case res.StatusCode == 404 || res.StatusCode == 410:
			keep = keep[:len(keep)-1]
		case res.StatusCode >= 300:
			err = fmt.Errorf("push service answered %d", res.StatusCode)
		default:
			sent++
		}
	}
	if len(keep) != len(subs) {
		_ = saveSubscriptions(state, keep)
	}
	return sent, err
}

/* Storage insights */

func kindGroup(k string) string {
	switch k {
	case "image":
		return "photos"
	case "video":
		return "videos"
	case "audio":
		return "audio"
	case "pdf", "text":
		return "documents"
	}
	return "other"
}

func (s *server) internalSize(dir string) int64 {
	var total int64
	_ = fs.WalkDir(s.root.FS(), dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if fi, err := d.Info(); err == nil {
				total += fi.Size()
			}
		}
		return nil
	})
	return total
}

func (s *server) handleInsights(w http.ResponseWriter, r *http.Request) error {
	lib := s.library()
	type group struct {
		Kind  string `json:"kind"`
		Bytes int64  `json:"bytes"`
		Count int    `json:"count"`
	}
	groups := map[string]*group{}
	for _, k := range []string{"photos", "videos", "audio", "documents", "other"} {
		groups[k] = &group{Kind: k}
	}
	folders := map[string]int64{}
	var files []entry
	for _, it := range lib {
		if it.Dir {
			continue
		}
		g := groups[kindGroup(it.Kind)]
		g.Bytes += it.Size
		g.Count++
		files = append(files, it.entry)
		for d := path.Dir(it.Path); d != "."; d = path.Dir(d) {
			folders[d] += it.Size
		}
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Size > files[j].Size })
	if len(files) > 15 {
		files = files[:15]
	}
	s.markStars(files)
	type folder struct {
		Path  string `json:"path"`
		Bytes int64  `json:"bytes"`
	}
	var top []folder
	for p, b := range folders {
		top = append(top, folder{p, b})
	}
	sort.Slice(top, func(i, j int) bool { return top[i].Bytes > top[j].Bytes })
	if len(top) > 10 {
		top = top[:10]
	}
	var kinds []*group
	for _, k := range []string{"photos", "videos", "audio", "documents", "other"} {
		kinds = append(kinds, groups[k])
	}
	total, free, _ := diskSpace(s.cfg.root)
	WriteJSON(w, map[string]any{
		"total": total, "free": free, "kinds": kinds, "largest": files, "folders": top,
		"trash": s.internalSize(trashDir), "cache": s.internalSize(thumbDir),
	})
	return nil
}

// handleDuplicates compares content, not names: files are grouped by size first, so only possible matches are read.
func (s *server) handleDuplicates(w http.ResponseWriter, r *http.Request) error {
	bySize := map[int64][]entry{}
	for _, it := range s.library() {
		if !it.Dir && it.Size >= 4096 {
			bySize[it.Size] = append(bySize[it.Size], it.entry)
		}
	}
	type dupGroup struct {
		Size  int64   `json:"size"`
		Files []entry `json:"files"`
	}
	var out []dupGroup
	var wasted int64
	for size, list := range bySize {
		if len(list) < 2 {
			continue
		}
		byHash := map[string][]entry{}
		for _, e := range list {
			if err := r.Context().Err(); err != nil {
				return err
			}
			h, err := s.meta.Hash(e.Path, e.Size, e.MTime)
			if err != nil {
				continue
			}
			byHash[h] = append(byHash[h], e)
		}
		for _, same := range byHash {
			if len(same) > 1 {
				sort.Slice(same, func(i, j int) bool { return same[i].Path < same[j].Path })
				s.markStars(same)
				out = append(out, dupGroup{size, same})
				wasted += size * int64(len(same)-1)
			}
		}
	}
	s.meta.Save()
	sort.Slice(out, func(i, j int) bool {
		return out[i].Size*int64(len(out[i].Files)-1) > out[j].Size*int64(len(out[j].Files)-1)
	})
	WriteJSON(w, map[string]any{"groups": out, "wasted": wasted})
	return nil
}
