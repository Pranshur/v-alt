package main

import (
	"archive/zip"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"text/template"
	"time"
)

// Share links: a file or folder anyone can open, without Tailscale, until the link runs out. Links are made here, in
// the owner's Vault, for the owner and for people let in (their own things only), and kept in links.json. They're
// opened through a separate program, `vault links`, the one part of the NAS the internet can reach (by Tailscale
// Funnel, on its own port): it answers only /s/<code>, hands out only what that link names, read-only, and knows
// nothing else about the NAS.

// The link server itself is package links.

type shareLink = Link

// A link that has ended stays listed, to delete or bring back, for this long; then it's tidied away.
const keepEnded = 30 * 24 * time.Hour

// The lifetimes a link can have, in hours.
var linkHours = []int{1, 24, 7 * 24, 30 * 24}

func (s *server) linkURL(token string) string {
	return fmt.Sprintf("https://%s:%s/s/%s", s.cfg.host, LinksPort, token)
}

// linkPath turns the path someone asked about into one on the drive: theirs is their own space.
func linkPath(r *http.Request, p string) (string, error) {
	clean, err := safePath(p)
	if err != nil || clean == "." {
		return "", httpError{Code: http.StatusBadRequest, Msg: "Pick a file or folder to share."}
	}
	if me, ok := sharer(r); ok {
		if clean == "Shared" || strings.HasPrefix(clean, "Shared/") || Kind(clean) != "" {
			return "", httpError{Code: http.StatusBadRequest, Msg: "Only your own files and folders can be sent as a link."}
		}
		return SpaceOf(me.ID) + "/" + clean, nil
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
	if slices.ContainsFunc(Load(s.cfg.state), linkOver(time.Now())) {
		_ = changeLinks(s.cfg.state, func(list []shareLink) ([]shareLink, error) { return list, nil })
	}
	counts := ReadOpens(s.cfg.opens)
	out := []map[string]any{}
	for _, l := range Load(s.cfg.state) {
		if l.Cast || (isMember && l.By != me.ID) || (only != "" && l.Path != only) {
			continue
		}
		p := l.Path
		if isMember {
			p = strings.TrimPrefix(p, SpaceOf(me.ID)+"/")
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
	WriteJSON(w, map[string]any{"links": out})
	return nil
}

// handleLinkMake makes a link to a file or folder, for a while.
func (s *server) handleLinkMake(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Path  string
		Hours int
		Opens int // 0 for no limit
	}
	if err := ReadJSON(r, &req); err != nil {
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
	WriteJSON(w, map[string]any{"url": s.linkURL(l.Token), "token": l.Token, "expires": l.Expires})
	return nil
}

// handleLinkChange changes how long a link lasts (from now) or how many may open it: by whoever made it, or the owner.
func (s *server) handleLinkChange(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Token string
		Hours *int
		Opens *int
	}
	if err := ReadJSON(r, &req); err != nil {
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
	WriteJSON(w, map[string]any{"ok": true, "expires": expires})
	return nil
}

// handleLinkRemove stops a link at once: by whoever made it, or the owner.
func (s *server) handleLinkRemove(w http.ResponseWriter, r *http.Request) error {
	var req struct{ Token string }
	if err := ReadJSON(r, &req); err != nil {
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
	WriteJSON(w, map[string]bool{"ok": true})
	return nil
}

/* The public side */

// runLinks is `vault links`: it serves links, and nothing else. The only thing it writes is how many times each link
// has been opened, in its own folder.
// linkSubtitles is what the link server is given of V-alt's subtitles (Subtitles).
var linkSubtitles = Subtitles{
	Inside: insideCacheFile,
	ToVTT:  srtToVTT,
}

func runLinks(args []string) {
	fl := flag.NewFlagSet("links", flag.ExitOnError)
	state := fl.String("state", State, "V-alt's state folder, for links.json")
	root := fl.String("root", Root, "the storage drive")
	opens := fl.String("opens", LinksState, "where opens are counted")
	addr := fl.String("addr", LinksAddr, "where Tailscale Funnel sends link requests")
	_ = fl.Parse(args)
	srv := &http.Server{Addr: *addr, Handler: Handler(*state, *root, *opens, linkSubtitles), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: time.Minute}
	log.Printf("links on %s", *addr)
	log.Fatal(srv.ListenAndServe())
}

// This part (links) is the share-link server, `vault links`: the one part of the NAS the internet can reach (by Tailscale
// Funnel, on its own port). It answers only /s/<code>, hands out only what that link names, read-only, and knows
// nothing else about the NAS: just the links file, the drive, and where it counts opens.
//
// Share links: a file or folder anyone can open, without Tailscale, until the link runs out. Links are made here, in
// the owner's Vault, for the owner and for people let in (their own things only), and kept in links.json. They're
// opened through a separate program, `vault links`, the one part of the NAS the internet can reach (by Tailscale
// Funnel, on its own port): it answers only /s/<code>, hands out only what that link names, read-only, and knows
// nothing else about the NAS.
// File is links.json, in V-alt's state folder (and in each person's, for their own).
const File = "links.json"

// Link is a share link: what it opens, who made it, and until when.
type Link struct {
	Token   string `json:"token"`
	Path    string `json:"path"` // on the drive, from its top
	Name    string `json:"name"`
	Dir     bool   `json:"dir"`
	By      string `json:"by"` // "owner" or a person's id
	Created int64  `json:"created"`
	Expires int64  `json:"expires"`
	// How many people may open it; 0 for no limit. Each visitor counts once, however much they look around.
	MaxOpens int `json:"maxOpens,omitempty"`
	// Cast: made for a TV that can't reach the NAS any other way (an old Chromecast), to play one film from; not
	// listed with the links people make, and it serves the film as video and its subtitles as WebVTT to any page.
	Cast bool `json:"cast,omitempty"`
	// Subs: a cast link's subtitle files, from the drive's top, in the order its f/<n> addresses number them: decided
	// when the link is made, as the phone was shown them.
	Subs []string `json:"subs,omitempty"`
}

// LinkDoc is the links file in a state folder: read by the link server, changed by that folder's V-alt under its lock.
func LinkDoc(state string) Doc[[]Link] {
	return Doc[[]Link]{Path: filepath.Join(state, File), Perm: 0o644}
}

// Load reads the links kept in a state folder.
func Load(state string) []Link {
	list, _ := LinkDoc(state).Load()
	return list
}

// MembersCast are the TV links made by people the owner let in, kept in their own state folders (each runs
// shut off from the owner's): only those, whose files are the owner's library and so open the same here.
func MembersCast(state string) []Link {
	var out []Link
	files, _ := filepath.Glob(filepath.Join(state, "users", "*", File))
	for _, f := range files {
		for _, l := range Load(filepath.Dir(f)) {
			if l.Cast && Kind(l.Path) != "" {
				out = append(out, l)
			}
		}
	}
	return out
}

// linkOpens counts each link's visitors: a visitor is counted once, then carries a signed cookie, so looking around,
// refreshing or downloading doesn't use up the link.
type linkOpens struct {
	dir      string
	mu       sync.Mutex
	key      []byte
	castSeen sync.Map // TV links already fetched since this started (logged once each)
}

func (o *linkOpens) secret() []byte {
	if o.key != nil {
		return o.key
	}
	p := filepath.Join(o.dir, "cookie.key")
	if b, err := os.ReadFile(p); err == nil && len(b) >= 32 {
		o.key = b
		return b
	}
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	_ = os.MkdirAll(o.dir, 0o755)
	_ = WriteFileAtomic(p, b, 0o600)
	o.key = b
	return b
}

func (o *linkOpens) stamp(token string) string {
	m := hmac.New(sha256.New, o.secret())
	m.Write([]byte(token))
	return hex.EncodeToString(m.Sum(nil))
}

// ReadOpens is how many have opened each link, by token, as the link server counted them in dir.
func ReadOpens(dir string) map[string]int {
	counts := map[string]int{}
	ReadJSONFile(filepath.Join(dir, "opens.json"), &counts)
	return counts
}

// admit counts a new visitor, unless the link has had all the opens it's allowed. It says whether to let them in.
func (o *linkOpens) admit(w http.ResponseWriter, r *http.Request, l Link, live []Link) bool {
	if l.Cast {
		if _, seen := o.castSeen.LoadOrStore(l.Token, true); !seen {
			log.Printf("cast link opened by the TV: %s (%s)", l.Name, r.UserAgent())
		}
		return true
	}
	name := "v_" + l.Token[:10]
	if c, err := r.Cookie(name); err == nil && hmac.Equal([]byte(c.Value), []byte(o.stamp(l.Token))) {
		return true
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	counts := ReadOpens(o.dir)
	if l.MaxOpens > 0 && counts[l.Token] >= l.MaxOpens {
		return false
	}
	counts[l.Token]++
	known := map[string]bool{}
	for _, x := range live {
		known[x.Token] = true
	}
	for t := range counts {
		if !known[t] {
			delete(counts, t)
		}
	}
	if b, err := json.Marshal(counts); err == nil {
		_ = os.MkdirAll(o.dir, 0o755)
		_ = WriteFileAtomic(filepath.Join(o.dir, "opens.json"), b, 0o644)
	}
	http.SetCookie(w, &http.Cookie{Name: name, Value: o.stamp(l.Token), Path: "/s/" + l.Token, Expires: time.Unix(l.Expires, 0),
		HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
	return true
}

const linkCSS = `:root{--bg:#f5f5f7;--card:#fff;--text:#1d1d1f;--dim:#6e6e73;--line:#e5e5ea;--accent:#0071e3;--tile:#ececf0}
@media (prefers-color-scheme:dark){:root{--bg:#000;--card:#1c1c1e;--text:#f5f5f7;--dim:#98989d;--line:#2c2c2e;--accent:#0a84ff;--tile:#2c2c2e}}
*{box-sizing:border-box}body{margin:0;background:var(--bg);color:var(--text);font:16px/1.45 -apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,sans-serif}
a{color:inherit}main{max-width:1100px;margin:0 auto;padding:20px 16px 48px}
header{display:flex;flex-wrap:wrap;align-items:flex-end;justify-content:space-between;gap:12px;margin-bottom:14px}
h1{font-size:24px;margin:0;word-break:break-word;letter-spacing:-.02em}.dim{color:var(--dim);font-size:14px;margin:2px 0 0}
.btn{display:inline-flex;align-items:center;gap:8px;padding:10px 18px;border-radius:999px;background:var(--accent);color:#fff;text-decoration:none;font-weight:600;font-size:15px;white-space:nowrap}
.btn.ghost{background:var(--tile);color:var(--text)}.btn svg{width:18px;height:18px}
.crumbs{display:flex;flex-wrap:wrap;gap:4px;font-size:14px;color:var(--dim);margin-bottom:10px}.crumbs a{color:var(--accent);text-decoration:none}
.grid{display:grid;grid-template-columns:repeat(auto-fill,minmax(150px,1fr));gap:12px}
.tile{position:relative;background:var(--card);border-radius:16px;overflow:hidden}.tile .open{display:flex;flex-direction:column;text-decoration:none;color:var(--text)}
.tile .get{position:absolute;top:8px;right:8px;width:34px;height:34px;border-radius:50%;background:rgba(0,0,0,.55);color:#fff;display:flex;align-items:center;justify-content:center;-webkit-backdrop-filter:blur(8px);backdrop-filter:blur(8px)}.tile .get svg{width:17px;height:17px}
.tile .pic{aspect-ratio:1;background:var(--tile);display:flex;align-items:center;justify-content:center;overflow:hidden}
.tile .pic img{width:100%;height:100%;object-fit:cover}.tile .pic svg{width:44px;height:44px;color:var(--dim)}
.tile .pic.dir svg{color:var(--accent)}.tile .meta{padding:8px 10px 10px;min-width:0}
.tile .name{font-size:14px;font-weight:500;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}.tile .sub{font-size:12px;color:var(--dim)}
.card{background:var(--card);border-radius:20px;padding:22px}
.view{display:flex;flex-direction:column;gap:14px}.stage{background:#000;border-radius:16px;overflow:hidden;display:flex;align-items:center;justify-content:center;min-height:200px}
.stage img,.stage video{max-width:100%;max-height:72vh;display:block}.stage audio{width:100%;margin:40px 16px}
.stage iframe{width:100%;height:78vh;border:0;background:#fff}
pre{margin:0;padding:16px;background:var(--card);border-radius:16px;overflow:auto;max-height:72vh;font:13px/1.5 ui-monospace,Menlo,monospace;white-space:pre-wrap;word-break:break-word}
.nav{display:flex;justify-content:space-between;gap:10px}.empty{padding:40px 0;text-align:center;color:var(--dim)}
footer{color:var(--dim);font-size:13px;text-align:center;margin-top:28px}`

const linkIcons = `{{define "icon"}}{{if eq . "dir"}}<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6"><path d="M3 7.5A2.5 2.5 0 0 1 5.5 5h4l2 2.5h7A2.5 2.5 0 0 1 21 10v7.5a2.5 2.5 0 0 1-2.5 2.5h-13A2.5 2.5 0 0 1 3 17.5z"/></svg>{{else if eq . "video"}}<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6"><rect x="3" y="5" width="18" height="14" rx="2.5"/><path d="m10 9 5 3-5 3z"/></svg>{{else if eq . "image"}}<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6"><rect x="3" y="4" width="18" height="16" rx="2.5"/><circle cx="9" cy="10" r="1.6"/><path d="m4 18 5-5 4 4 3-3 4 4"/></svg>{{else if eq . "audio"}}<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6"><path d="M9 18V6l10-2v12"/><circle cx="6.5" cy="18" r="2.5"/><circle cx="16.5" cy="16" r="2.5"/></svg>{{else}}<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6"><path d="M7 3h6.5L19 8.5V19a2 2 0 0 1-2 2H7a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2z"/><path d="M13 3v6h6"/></svg>{{end}}{{end}}
{{define "dl"}}<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="M12 4v11m0 0 4.5-4.5M12 15l-4.5-4.5M5 19.5h14"/></svg>{{end}}`

var linkTmpl = template.Must(template.New("page").Funcs(template.FuncMap{"size": sizeText}).Parse(linkIcons + `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="robots" content="noindex, nofollow"><title>{{.Title}}</title><style>` + linkCSS + `</style></head><body><main>
{{if .Message}}<div class="card"><h1>{{.Title}}</h1><p class="dim">{{.Message}}</p></div>
{{else if .Folder}}
{{if .Crumbs}}<nav class="crumbs">{{range $i, $c := .Crumbs}}{{if $i}}<span>/</span>{{end}}{{if $c.Href}}<a href="{{$c.Href}}">{{$c.Name}}</a>{{else}}<span>{{$c.Name}}</span>{{end}}{{end}}</nav>{{end}}
<header><div><h1>{{.Title}}</h1><p class="dim">{{len .Files}} {{if eq (len .Files) 1}}item{{else}}items{{end}}{{if .Size}} · {{size .Size}}{{end}} · available until {{.Ends}}</p></div>
{{if .Files}}<a class="btn" href="{{.Zip}}">{{template "dl"}}Download all (.zip{{if .Size}}, {{size .Size}}{{end}})</a>{{end}}</header>
{{if .Files}}<div class="grid">{{range .Files}}<div class="tile"><a class="open" href="{{.Href}}"><span class="pic{{if .Dir}} dir{{end}}">{{if .Thumb}}<img src="{{.Thumb}}" alt="" loading="lazy">{{else}}{{template "icon" .Kind}}{{end}}</span>
<span class="meta"><div class="name">{{.Name}}</div><div class="sub">{{if .Dir}}Folder{{else}}{{size .Size}}{{end}}</div></span></a><a class="get" href="{{.Get}}" aria-label="Download {{.Name}}" title="Download{{if .Dir}} as .zip{{end}}">{{template "dl"}}</a></div>{{end}}</div>
{{else}}<p class="empty">This folder is empty.</p>{{end}}
{{else}}
{{if .Crumbs}}<nav class="crumbs">{{range $i, $c := .Crumbs}}{{if $i}}<span>/</span>{{end}}{{if $c.Href}}<a href="{{$c.Href}}">{{$c.Name}}</a>{{else}}<span>{{$c.Name}}</span>{{end}}{{end}}</nav>{{end}}
<div class="view"><header><div><h1>{{.Title}}</h1><p class="dim">{{size .Size}} · available until {{.Ends}}</p></div>
<a class="btn" href="{{.Download}}">{{template "dl"}}Download</a></header>
{{if eq .Kind "image"}}<div class="stage"><img src="{{.Inline}}" alt=""></div>
{{else if eq .Kind "video"}}<div class="stage"><video src="{{.Inline}}" controls playsinline preload="metadata"></video></div>
{{else if eq .Kind "audio"}}<div class="stage"><audio src="{{.Inline}}" controls></audio></div>
{{else if eq .Kind "pdf"}}<div class="stage"><iframe src="{{.Inline}}" title="{{.Title}}"></iframe></div>
{{else if .Text}}<pre>{{.Text}}</pre>
{{else}}<div class="card"><p class="dim">There's no preview for this kind of file. Download it to open it.</p></div>{{end}}
{{if or .Prev .Next}}<div class="nav">{{if .Prev}}<a class="btn ghost" href="{{.Prev}}">‹ Previous</a>{{else}}<span></span>{{end}}{{if .Next}}<a class="btn ghost" href="{{.Next}}">Next ›</a>{{end}}</div>{{end}}
</div>{{end}}
<footer>Shared from a private NAS</footer></main></body></html>`))

type linkFile struct {
	Name, Href, Get, Kind, Thumb string
	Dir                          bool
	Size                         int64
}

type crumb struct{ Name, Href string }

type linkPage struct {
	Title, Message, Ends, Kind, Inline, Download, Zip, Prev, Next string
	Text                                                          string
	Size                                                          int64
	Folder                                                        bool
	Files                                                         []linkFile
	Crumbs                                                        []crumb
}

func sizeText(n int64) string {
	units := []string{"B", "KB", "MB", "GB", "TB"}
	f, i := float64(n), 0
	for f >= 1000 && i < len(units)-1 {
		f /= 1000
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%d B", n)
	}
	return fmt.Sprintf("%.1f %s", f, units[i])
}

var linkTextExt = map[string]bool{".txt": true, ".md": true, ".csv": true, ".json": true, ".log": true, ".srt": true, ".vtt": true,
	".xml": true, ".yaml": true, ".yml": true, ".ini": true, ".conf": true}

func mimeOf(name string) string {
	return strings.SplitN(mime.TypeByExtension(strings.ToLower(path.Ext(name))), ";", 2)[0]
}

func linkKind(name string) string {
	m := mimeOf(name)
	switch {
	case m == "application/pdf":
		return "pdf"
	case strings.HasPrefix(InlineTypes[strings.ToLower(path.Ext(name))], "image/"):
		return "image"
	case strings.HasPrefix(m, "video/") || IsVideo(name):
		return "video"
	case strings.HasPrefix(m, "audio/"):
		return "audio"
	}
	return "file"
}

// thumbFor finds a thumbnail Vault already made, for the owner's paths or, inside someone's space, theirs. This side
// never makes one.
func thumbFor(root *os.Root, p string, st fs.FileInfo) string {
	try := func(rel, prefix string) string {
		sum := sha256.Sum256(fmt.Appendf(nil, "%s|%s|%d|%d|%d", ThumbsVersion(rel), rel, st.Size(), st.ModTime().UnixNano(), SizeSmall))
		key := hex.EncodeToString(sum[:])
		c := prefix + ThumbDir + "/" + key[:2] + "/" + key + ".jpg"
		if _, err := root.Stat(c); err == nil {
			return c
		}
		return ""
	}
	if c := try(p, ""); c != "" {
		return c
	}
	if parts := strings.SplitN(p, "/", 3); len(parts) == 3 && parts[0] == UsersDir {
		return try(parts[2], SpaceOf(parts[1])+"/")
	}
	return ""
}

// Handler is the link server: it answers only /s/<code>, for the links in state (and people's TV links), serving
// what each names from rootDir, read-only. opensDir is where it counts visitors and keeps its cookie key.
//
// subs is all it's given of V-alt's own code: how to find a film's subtitles, for TV links.
func Handler(state, rootDir, opensDir string, subs Subtitles) http.Handler {
	opens := &linkOpens{dir: opensDir}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; img-src 'self'; media-src 'self'; frame-src 'self'; style-src 'unsafe-inline'; base-uri 'none'; form-action 'none'; frame-ancestors 'self'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Robots-Tag", "noindex, nofollow")
		h.Set("Cache-Control", "private, no-store")
		page := func(code int, p linkPage) {
			// A file refused (a TV's film or subtitles, or a download): kept in the log, as nobody sees this page.
			if strings.Contains(r.URL.Path, "/raw/") || strings.Contains(r.URL.Path, "/vtt/") {
				log.Printf("link refused a file (%d %s): %s", code, p.Title, r.UserAgent())
			}
			h.Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(code)
			_ = linkTmpl.Execute(w, p)
		}
		notFound := func(msg string) { page(http.StatusNotFound, linkPage{Title: "Not found", Message: msg}) }
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "Not allowed", http.StatusMethodNotAllowed)
			return
		}
		rest, ok := strings.CutPrefix(r.URL.Path, "/s/")
		token, sub, _ := strings.Cut(rest, "/")
		live := append(Load(state), MembersCast(state)...)
		var link *Link
		if ok && len(token) == 22 {
			for i := range live {
				if live[i].Token == token {
					link = &live[i]
					break
				}
			}
		}
		if link == nil {
			page(http.StatusNotFound, linkPage{Title: "This link doesn't exist", Message: "Check you have the whole link, or ask for a new one."})
			return
		}
		if time.Now().Unix() >= link.Expires {
			page(http.StatusGone, linkPage{Title: "This link has expired", Message: "Ask whoever sent it for a new one."})
			return
		}
		if !opens.admit(w, r, *link, live) {
			page(http.StatusGone, linkPage{Title: "This link has been used up", Message: "It could only be opened a set number of times. Ask whoever sent it for a new one."})
			return
		}
		root, err := os.OpenRoot(rootDir) // each time: the drive may have been mounted since this started
		if err != nil {
			page(http.StatusServiceUnavailable, linkPage{Title: "Not available right now", Message: "Try again in a little while."})
			return
		}
		defer root.Close()
		base := "/s/" + token
		ends := time.Unix(link.Expires, 0).Format("2 Jan, 15:04 MST")
		// action/inner: "" (the link itself), d/<folder>, f/<file>, raw/<file>, thumb/<file>, zip/<folder>.
		action, inner, _ := strings.Cut(sub, "/")
		if action == "vtt" && link.Cast {
			serveCastSubtitle(w, root, state, *link, inner, subs)
			return
		}
		rel := ""
		if link.Dir && inner != "" {
			p, ok := SafePath(inner)
			if !ok {
				notFound("That isn't in the shared folder.")
				return
			}
			if p != "." {
				rel = p
			}
		}
		target := link.Path
		if rel != "" {
			target += "/" + rel
		}
		info, err := root.Stat(target)
		if err != nil {
			notFound("It may have been moved or deleted.")
			return
		}
		// Breadcrumbs: the link's folder, then each folder down to here.
		crumbs := func(upTo string, last bool) []crumb {
			if !link.Dir {
				return nil
			}
			out := []crumb{{Name: path.Base(link.Path), Href: base}}
			if upTo == "" {
				if !last {
					return out
				}
				out[0].Href = ""
				return out
			}
			parts := strings.Split(upTo, "/")
			for i, name := range parts {
				c := crumb{Name: name, Href: base + "/d/" + EscapePath(strings.Join(parts[:i+1], "/"))}
				if i == len(parts)-1 && last {
					c.Href = ""
				}
				out = append(out, c)
			}
			return out
		}
		list := func(dir, relDir string) []linkFile {
			entries, _ := fs.ReadDir(root.FS(), dir)
			var files []linkFile
			for _, e := range entries {
				fi, err := e.Info()
				if err != nil || !VisibleName(e.Name()) || !(fi.IsDir() || fi.Mode().IsRegular()) {
					continue
				}
				r := strings.TrimPrefix(relDir+"/"+e.Name(), "/")
				f := linkFile{Name: e.Name(), Dir: fi.IsDir(), Size: fi.Size(), Kind: "dir", Href: base + "/d/" + EscapePath(r), Get: base + "/zip/" + EscapePath(r)}
				if !fi.IsDir() {
					f.Kind, f.Href, f.Get = linkKind(e.Name()), base+"/f/"+EscapePath(r), base+"/raw/"+EscapePath(r)+"?dl=1"
					if (f.Kind == "image" || f.Kind == "video") && thumbFor(root, dir+"/"+e.Name(), fi) != "" {
						f.Thumb = base + "/thumb/" + EscapePath(r)
					}
				}
				files = append(files, f)
			}
			sort.SliceStable(files, func(i, j int) bool {
				if files[i].Dir != files[j].Dir {
					return files[i].Dir
				}
				return strings.ToLower(files[i].Name) < strings.ToLower(files[j].Name)
			})
			return files
		}
		rawHref := func(r string) string {
			if !link.Dir {
				return base + "/raw"
			}
			return base + "/raw/" + EscapePath(r)
		}
		switch {
		case info.IsDir() && link.Dir && (action == "" || action == "d"):
			page(http.StatusOK, linkPage{Title: path.Base(target), Ends: ends, Folder: true, Files: list(target, rel), Crumbs: crumbs(rel, true), Size: folderSize(root, target),
				Zip: strings.TrimSuffix(base+"/zip/"+EscapePath(rel), "/")})
		case info.IsDir() && link.Dir && action == "zip":
			name := path.Base(target)
			h.Set("Content-Type", "application/zip")
			h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name + ".zip"}))
			if r.Method == http.MethodHead {
				return
			}
			if err := writeZip(w, root, target, name); err != nil {
				log.Printf("links: zip of %s: %v", target, err)
			}
		case info.Mode().IsRegular() && ((action == "" && !link.Dir) || action == "f"):
			name := path.Base(target)
			p := linkPage{Title: name, Ends: ends, Size: info.Size(), Kind: linkKind(name), Inline: rawHref(rel), Download: rawHref(rel) + "?dl=1", Crumbs: crumbs(path.Dir(rel), false)}
			if path.Dir(rel) == "." {
				p.Crumbs = crumbs("", false)
			}
			if p.Kind == "file" && linkTextExt[strings.ToLower(path.Ext(name))] && info.Size() <= 512<<10 {
				if f, err := OpenRead(root, target); err == nil {
					b, _ := io.ReadAll(io.LimitReader(f, 512<<10))
					f.Close()
					p.Text = strings.ToValidUTF8(string(b), "�")
				}
			}
			if link.Dir {
				// Previous and next among the files beside it.
				dirRel := path.Dir(rel)
				if dirRel == "." {
					dirRel = ""
				}
				dir := link.Path
				if dirRel != "" {
					dir += "/" + dirRel
				}
				var files []linkFile
				for _, f := range list(dir, dirRel) {
					if !f.Dir {
						files = append(files, f)
					}
				}
				for i, f := range files {
					if f.Name == name {
						if i > 0 {
							p.Prev = files[i-1].Href
						}
						if i+1 < len(files) {
							p.Next = files[i+1].Href
						}
					}
				}
			}
			page(http.StatusOK, p)
		case info.Mode().IsRegular() && action == "raw":
			access := ForLink
			if link.Cast {
				access = ServeCast
			}
			if ServeFile(w, r, root, target, access) != nil {
				notFound("It may have been moved or deleted.")
			}
		case info.Mode().IsRegular() && action == "thumb":
			c := thumbFor(root, target, info)
			f, err := OpenRead(root, c)
			if c == "" || err != nil {
				http.NotFound(w, r)
				return
			}
			defer f.Close()
			h.Set("Content-Type", "image/jpeg")
			_, _ = io.Copy(w, f)
		default:
			notFound("That isn't part of this link.")
		}
	})
}

// Subtitles is what the link server uses of V-alt's to give a TV its film's subtitles.
type Subtitles struct {
	Inside func(state, video string, st fs.FileInfo, track int) string // where a track V-alt pulled out of a film is kept
	ToVTT  func([]byte) []byte                                         // a subtitle file as WebVTT
}

// serveCastSubtitle hands a TV one of its film's subtitles as WebVTT: f/<n>, the nth file the link was made with, or s/<track>,
// a track inside it that Vault has already pulled out. Nothing else is reachable this way.
func serveCastSubtitle(w http.ResponseWriter, root *os.Root, state string, link Link, which string, subs Subtitles) {
	kind, n, _ := strings.Cut(which, "/")
	i, err := strconv.Atoi(n)
	var b []byte
	switch {
	case err != nil || i < 0:
	case kind == "f":
		if i < len(link.Subs) {
			if f, err := OpenRead(root, link.Subs[i]); err == nil {
				b, _ = io.ReadAll(io.LimitReader(f, 8<<20))
				f.Close()
			}
		}
	case kind == "s":
		if st, err := root.Stat(link.Path); err == nil {
			b, _ = os.ReadFile(subs.Inside(state, link.Path, st, i))
		}
	}
	if b == nil {
		http.NotFound(w, nil)
		return
	}
	w.Header().Set("Content-Type", "text/vtt; charset=utf-8")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	_, _ = w.Write(subs.ToVTT(b))
}

// folderSize adds up what a folder's download holds, as a zip would have it: visible files only. A very large folder
// is counted only so far, rather than keep the page waiting.
func folderSize(root *os.Root, dir string) int64 {
	var total int64
	files := 0
	_ = fs.WalkDir(root.FS(), dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || (p != dir && !VisibleName(d.Name())) {
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if files++; files > 20000 {
			return fs.SkipAll
		}
		if d.Type().IsRegular() {
			if fi, err := d.Info(); err == nil {
				total += fi.Size()
			}
		}
		return nil
	})
	return total
}

// writeZip streams a folder as a zip, as it's read: stored, not compressed, since photos and films don't shrink and
// the Pi's processor is better spent sending.
func writeZip(w io.Writer, root *os.Root, dir, name string) error {
	zw := zip.NewWriter(w)
	err := fs.WalkDir(root.FS(), dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if p != dir && !VisibleName(d.Name()) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		hdr := &zip.FileHeader{Name: name + "/" + strings.TrimPrefix(p, dir+"/"), Method: zip.Store, Modified: info.ModTime()}
		hdr.SetMode(0o644)
		out, err := zw.CreateHeader(hdr)
		if err != nil {
			return err
		}
		f, err := OpenRead(root, p)
		if err != nil {
			return nil
		}
		_, err = io.Copy(out, f)
		f.Close()
		return err
	})
	if err != nil {
		return err
	}
	return zw.Close()
}

// EscapePath writes a path for a link's address, each part escaped.
func EscapePath(p string) string {
	parts := strings.Split(p, "/")
	for i, s := range parts {
		parts[i] = strings.ReplaceAll(template.URLQueryEscaper(s), "+", "%20")
	}
	return strings.Join(parts, "/")
}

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
	return LinkDoc(state).Update(func(list *[]shareLink) error {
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
