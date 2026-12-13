package main

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"vault/install"
	"vault/lang"
	"vault/links"
	"vault/statefile"

	"vault/helpers"
	"vault/media"
)

// People: the owner can let others in. Each person gets their own Vault, a separate process that the system lets see
// only their own folder (.nas_users/<id>) and Shared, so no bug in the app can show one person another's files. The
// owner's Vault is the front door: it recognises each person from Tailscale and hands their requests to their Vault.
// Adding someone only writes users.json; `vault users`, run as root when that file changes, creates their folders
// and starts their Vault (vault@<id>.service).

const (
	usersDir    = helpers.UsersDir      // everyone's spaces, hidden at the top of the drive
	removedDir  = usersDir + "/Removed" // the spaces of people removed, kept a while; ids are lowercase, so none is "Removed"
	keepRemoved = 30 * 24 * time.Hour
	firstPort   = 8090
	maxMembers  = 20
)

// The people on this NAS, as kept in users.json (statefile.Users).
type (
	member   = statefile.Member
	usersDoc = statefile.Users
	removed  = statefile.Removed
)

type members struct {
	mu      sync.Mutex
	path    string
	seen    os.FileInfo // users.json as last read
	list    []member
	proxies map[string]*httputil.ReverseProxy
}

func loadUsers(state string) usersDoc {
	d, _ := statefile.UsersFile(state).Load()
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
	f := statefile.UsersFile(state)
	unlock := f.Lock()
	defer unlock()
	return helpers.WriteFileAtomic(f.Path, b, f.Perm)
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
	if slices.ContainsFunc(links.Load(state), func(l shareLink) bool { return !ids[l.By] }) {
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
	_, library := media.Dirs[q]
	return q == "Shared" || library
}

// roomFor checks a person's storage limit before something new is stored. Only what they keep counts towards it.
func (s *server) roomFor(size int64) error {
	if !s.cfg.member || s.cfg.quota <= 0 {
		return nil
	}
	used := s.usageOf(".", time.Minute, notTheirs)
	if used+size > s.cfg.quota {
		return httpError{Code: http.StatusInsufficientStorage, Msg: fmt.Sprintf("Your space is full: %s of %s used. Delete something, or ask for more.", helpers.HumanBytes(used), helpers.HumanBytes(s.cfg.quota))}
	}
	return nil
}

func (s *server) handleMe(w http.ResponseWriter, r *http.Request) error {
	if s.cfg.member {
		used := s.usageOf(".", time.Minute, notTheirs)
		helpers.WriteJSON(w, map[string]any{"role": "member", "name": s.cfg.name, "quota": s.cfg.quota, "used": used, "shares": s.myShares(), "media": s.hasMedia(), "home": s.hasHome(), "downloads": s.access().Downloads,
			"pdfPreviews": s.thumbs.Can("a.pdf"), "lang": preferredLang(), "langWords": lang.Words(preferredLang())})
		return nil
	}
	helpers.WriteJSON(w, map[string]any{"role": "owner", "media": true, "home": true, "downloads": addonsOf(s.cfg.state).Downloads, "pdfPreviews": s.thumbs.Can("a.pdf"), "lang": preferredLang(), "langWords": lang.Words(preferredLang())})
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
		used := s.usageOf(helpers.SpaceOf(m.ID), age, nil)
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
	helpers.WriteJSON(w, map[string]any{"members": out, "removed": gone, "removedUsed": goneUsed, "shared": shared, "owner": mine, "total": total, "free": free})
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
	if err := helpers.ReadJSON(r, &req); err != nil {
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
	if err := s.root.MkdirAll(helpers.SpaceOf(id), 0o755); err != nil {
		return err
	}
	_ = s.root.MkdirAll("Shared", 0o755)
	doc := loadUsers(s.cfg.state)
	doc.Members = append(list, m)
	if err := saveUsers(s.cfg.state, doc); err != nil {
		return err
	}
	helpers.WriteJSON(w, map[string]any{"id": id})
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
	if err := helpers.ReadJSON(r, &req); err != nil {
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
	helpers.WriteJSON(w, map[string]bool{"ok": true})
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
	if _, err := s.root.Stat(helpers.SpaceOf(m.ID)); err == nil {
		if err := s.root.Rename(helpers.SpaceOf(m.ID), removedDir+"/"+folder); err != nil {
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
	if err := helpers.ReadJSON(r, &req); err != nil {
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
	if err := s.root.Rename(removedDir+"/"+req.Folder, helpers.SpaceOf(m.ID)); err != nil {
		return err
	}
	doc.Members = append(doc.Members, m)
	doc.Removed = slices.Delete(doc.Removed, i, i+1)
	if err := saveUsers(s.cfg.state, doc); err != nil {
		return err
	}
	helpers.WriteJSON(w, map[string]bool{"ok": true})
	return nil
}

// handlePeopleForget deletes a removed person's files now, without waiting.
func (s *server) handlePeopleForget(w http.ResponseWriter, r *http.Request) error {
	var req struct{ Folder string }
	if err := helpers.ReadJSON(r, &req); err != nil {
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
	helpers.WriteJSON(w, map[string]bool{"ok": true})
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
func (s *server) access() statefile.Access {
	a, _ := statefile.AccessFile(s.cfg.state).Load()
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
	for _, addr := range []string{install.AppAddr, install.LinksAddr, install.HomeAddr, install.DownloadsAddr, install.MacAddr} {
		if _, p, err := net.SplitHostPort(addr); err == nil && p == strconv.Itoa(port) {
			return true
		}
	}
	return false
}
