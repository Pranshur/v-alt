// Vault: a small private file and photo app for this NAS.
//
// There is no login. It listens on localhost only, and `tailscale serve` is the single way in: Tailscale proves which
// account is connecting and passes it in the Tailscale-User-Login header, and only the owner is accepted.
// Every file operation goes through os.Root, so a path can never leave the storage folder, even through a symlink.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"mime"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	_ "time/tzdata" // every time zone and its old names, whatever the system has: a phone may send either
	"unicode"
	"unicode/utf8"
)

//go:embed web
var webFiles embed.FS

const (
	internalDir = InternalDir
	trashDir    = internalDir + "/trash"
	tmpDir      = TmpDir
	thumbDir    = ThumbDir
	freeMargin  = 1 << 30 // uploads never fill the last GB
	trashDays   = 30
	maxResults  = 200
)

// TMDB: search suggestions come straight from the film database to the phone, with their posters.
const appCSP = "default-src 'none'; script-src 'self' 'wasm-unsafe-eval' https://www.gstatic.com; style-src 'self'; img-src 'self' blob: https://image.tmdb.org; media-src 'self'; " +
	"font-src 'self'; connect-src 'self' https://api.themoviedb.org; manifest-src 'self'; worker-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

// serveFile sends a stored file (see ServeFile), saying "That isn't a file." for a folder.
func serveFile(w http.ResponseWriter, r *http.Request, root *os.Root, p string, a Access) error {
	if err := ServeFile(w, r, root, p, a); errors.Is(err, ErrNotFile) {
		return httpError{Code: http.StatusBadRequest, Msg: "That isn't a file."}
	} else {
		return err
	}
}

type config struct {
	root, addr, owner, host, state string
	opens                          string // where the link server counts opens (LINKS_STATE)
	dev, requireMount              bool
	member                         bool   // this Vault serves one person the owner let in, not the owner
	name                           string // that person's name
	quota                          int64  // their storage limit in bytes, 0 for none
}

type server struct {
	priv   privateState
	cfg    config
	root   *os.Root
	mu     sync.Mutex // names and renames
	thumbs *Thumbnailer

	indexMu  sync.Mutex
	index    []indexItem
	indexGen uint64
	gen      atomic.Uint64
	indexAt  time.Time
	wake     chan struct{}

	coverMu sync.Mutex
	covers  map[string]coverEntry
	pushMu  sync.Mutex
	zipMu   sync.Mutex
	zips    map[string]zipJob
	meta    *MetaStore
	stars   *starStore

	people    members
	usage     usageCache
	downloads http.Handler // the Downloads add-on, beside Vault

	// work is the Pi's rules for long drive work: one job at a time, only while it's calm and nobody is watching.
	work *Workload

	formatsMu   sync.Mutex
	formatsSave *time.Timer            // a write of the kept formats, coming
	formats     map[string]videoFormat // by path, size and date
	inside      sync.Map               // subtitle tracks inside each video, by path, size and date
	tvSeen      atomic.Int64           // when the TV last asked for anything to play (it asks while at Home)
	castTaken   atomic.Value           // the last film the TV took, by its request's id
	netState
	prep      Job             // a film being made ready for an old Chromecast, by its path
	restoring Job             // a copy coming back from the backup, by the id it was given
	life      context.Context // ends when V-alt stops: background work started for someone stops with it
}

// homeAddr is where vault home answers, on this machine.
var homeAddr = HomeAddr

type httpError = HTTPError

var errBadPath = httpError{Code: http.StatusBadRequest, Msg: "That path isn't allowed."}

// safePath cleans a path from a request (SafePath), as an error to answer with.
func safePath(p string) (string, error) {
	if clean, ok := SafePath(p); ok {
		return clean, nil
	}
	return "", errBadPath
}

// safePath is SafePath for this server: for the NAS's owner it also lets in a folder someone shared with them, which
// sits in that person's hidden space (and only that folder: the rest of their space stays theirs alone).
func (s *server) safePath(p string) (string, error) {
	if clean, ok := SafePath(p); ok {
		return clean, nil
	}
	if sh, ok := s.sharedWithOwner(p); ok {
		return strings.Trim(p, "/"), nil
	} else if sh.Name != "" {
		log.Printf("[shares] a path inside %q refused", sh.Name)
	}
	return "", errBadPath
}

// sharedWithOwner finds the share by someone else, with the owner among its people, that p is inside: the shared
// folder itself or anything visible in it. The share comes back named but not ok for a hidden name inside it.
func (s *server) sharedWithOwner(p string) (share, bool) {
	if s.cfg.member || s.cfg.state == "" {
		return share{}, false
	}
	p = strings.Trim(p, "/")
	if !utf8.ValidString(p) || !fs.ValidPath(p) || !strings.HasPrefix(p, UsersDir+"/") {
		return share{}, false
	}
	for _, sh := range loadUsers(s.cfg.state).Shares {
		if sh.Owner == "" || sh.Path == "" || !slices.Contains(sh.Members, ownerID) || !validShare(sh.Name) || !validSource(sh) {
			continue
		}
		if p == sh.Path {
			return sh, true
		}
		if rest, ok := strings.CutPrefix(p, sh.Path+"/"); ok {
			_, visible := SafePath(rest)
			return sh, visible
		}
	}
	return share{}, false
}

// ownerChangesReadOnly says whether a change the owner asked for would write into a folder shared with them only to
// open: only the folder's own person (and its editors) change it, as a reader's mount is read-only for a person.
func (s *server) ownerChangesReadOnly(r *http.Request) bool {
	if s.cfg.member || r.Method == http.MethodGet || r.Method == http.MethodHead {
		return false
	}
	route := strings.TrimPrefix(r.URL.Path, "/api/")
	reads := map[string]bool{"zip": true, "star": true, "progress": true, "mylist": true, "cast": true, "cast/link": true,
		"cast/prepare": true, "cast/report": true, "cast/taken": true, "party/invite": true, "party/act": true}
	if reads[route] {
		return false
	}
	var readOnly []string
	for _, sh := range loadUsers(s.cfg.state).Shares {
		if sh.Owner != "" && sh.Path != "" && slices.Contains(sh.Members, ownerID) && !sh.Editor(ownerID) {
			readOnly = append(readOnly, sh.Path)
		}
	}
	if len(readOnly) == 0 {
		return false
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBatchBody))
	r.Body.Close()
	r.Body = io.NopCloser(bytes.NewReader(body))
	if err != nil {
		return true
	}
	// A copy only writes where it goes; everything else may write wherever it names.
	var where []string
	if route == "copy" {
		var req struct{ Dest string }
		_ = json.Unmarshal(body, &req)
		where = []string{req.Dest}
	} else {
		where = append(where, string(body), r.URL.RawQuery)
		if q, err := url.QueryUnescape(r.URL.RawQuery); err == nil {
			where = append(where, q)
		}
	}
	for _, src := range readOnly {
		quoted, _ := json.Marshal(src)
		for _, w := range where {
			if route == "copy" && Under(strings.Trim(w, "/"), src) ||
				route != "copy" && (strings.Contains(w, strings.TrimSuffix(string(quoted), `"`)) || strings.Contains(w, src)) {
				return true
			}
		}
	}
	return false
}

// extFromContent is the extension a file's first bytes say it should have (".pdf", ".jpg"…), or "" if they don't say.
func extFromContent(r io.Reader) string {
	head := make([]byte, 512)
	n, _ := io.ReadFull(r, head)
	head = head[:n]
	if bytes.HasPrefix(head, []byte("%PDF-")) {
		return ".pdf"
	}
	switch t, _, _ := strings.Cut(http.DetectContentType(head), ";"); t {
	case "image/jpeg":
		return ".jpg"
	case "image/png":
		return ".png"
	case "image/gif":
		return ".gif"
	case "image/webp":
		return ".webp"
	case "image/bmp":
		return ".bmp"
	case "video/mp4":
		return ".mp4"
	case "video/webm":
		return ".webm"
	case "audio/mpeg":
		return ".mp3"
	case "audio/wave":
		return ".wav"
	case "application/ogg":
		return ".ogg"
	case "text/plain":
		return ".txt"
	case "application/zip":
		// Word, Excel and PowerPoint files are zips that name their kind inside, near the start.
		switch {
		case bytes.Contains(head, []byte("word/")):
			return ".docx"
		case bytes.Contains(head, []byte("xl/")):
			return ".xlsx"
		case bytes.Contains(head, []byte("ppt/")):
			return ".pptx"
		}
		return ".zip"
	}
	return ""
}

// cleanName makes a name from elsewhere (a phone, Google Drive) one the NAS takes, rather than turning the file away:
// slashes and control characters out, no spaces around it, no leading dots (which would hide it), and at most 255
// bytes, keeping its extension. An empty result is "Untitled".
func cleanName(n string) string {
	n = strings.Map(func(c rune) rune {
		switch {
		case c == '/' || c == '\\':
			return '-'
		case unicode.IsControl(c) || c == utf8.RuneError:
			return -1
		}
		return c
	}, strings.ToValidUTF8(n, ""))
	n = strings.TrimLeft(strings.TrimSpace(n), ". ")
	if n == "" || n == "lost+found" {
		n = "Untitled"
	}
	if len(n) > 255 {
		ext := filepath.Ext(n)
		if len(ext) > 16 {
			ext = ""
		}
		base := n[:len(n)-len(ext)]
		for len(base)+len(ext) > 255 || !utf8.ValidString(base) {
			base = base[:len(base)-1]
		}
		n = strings.TrimSpace(base) + ext
	}
	return n
}

// cleanRel tidies the file's own name, the last part of where it goes ("Trip/Day 1/photo.jpg"); the folders before
// it are left for validRel to judge, so a made-up path ("../x", ".hidden/x") is still turned away.
func cleanRel(rel string) string {
	i := strings.LastIndex(rel, "/")
	return rel[:i+1] + cleanName(rel[i+1:])
}

func validName(n string) error {
	if n == "" || len(n) > 255 || !utf8.ValidString(n) || !VisibleName(n) || n != strings.TrimSpace(n) {
		return httpError{Code: http.StatusBadRequest, Msg: "That name isn't allowed."}
	}
	for _, c := range n {
		if c == '/' || c == '\\' || unicode.IsControl(c) {
			return httpError{Code: http.StatusBadRequest, Msg: "That name isn't allowed."}
		}
	}
	return nil
}

func newServer(cfg config) (*server, error) {
	s := &server{cfg: cfg, wake: make(chan struct{}, 1), covers: map[string]coverEntry{}, zips: map[string]zipJob{}, life: context.Background()}
	s.downloads = s.toDownloads()
	useLanguagesOf(s.ownerState())
	if !cfg.member {
		// From before the languages had their own file: written once from the subtitle settings.
		if _, err := os.Stat(filepath.Join(cfg.state, languagesFile)); os.IsNotExist(err) {
			var subs subsConfig
			if ReadJSONFile(filepath.Join(cfg.state, subsConfigFile), &subs) {
				_ = saveLanguages(cfg.state, subs.Languages)
			}
		}
	}
	s.work = NewWorkload(Sensors{
		CPUTempC:   CPUTempC,
		Load1:      Load1,
		PowerShort: PowerShort,
		DriveTempC: func() (int, bool) { return driveTempIn(cfg.state) },
		DriveAsleep: func() bool {
			h, _, _ := LoadStatus(cfg.state)
			return h.Drive.Asleep
		},
		Previews: func() int64 {
			if s.thumbs == nil {
				return 0
			}
			return s.thumbs.Foreground.Load()
		},
		Night: NightWindow,
		Stamp:          stampOf(cfg.state),
		OthersWatching: othersWatching(cfg.state, cfg.member),
	})
	// The Pi's one heavy lane: a file in the owner's state folder, made by the owner's V-alt.
	if cfg.member {
		s.work.Lane = filepath.Join(filepath.Dir(filepath.Dir(cfg.state)), heavyLane)
	} else {
		s.work.Lane = filepath.Join(cfg.state, heavyLane)
		if f, err := os.OpenFile(s.work.Lane, os.O_CREATE|os.O_RDONLY, 0o644); err == nil {
			f.Close()
		}
	}
	if !cfg.member {
		MakeToken(s.cfg.state) // made now, not part way through something else
	}
	s.people.path = UsersFile(cfg.state).Path
	s.gen.Store(1)
	if cfg.state != "" {
		if err := os.MkdirAll(cfg.state, 0o755); err != nil {
			return nil, err
		}
	}
	if cfg.requireMount && !IsMounted(cfg.root) {
		log.Printf("[start] %s isn't mounted: running without storage", cfg.root)
		return s, nil
	}
	root, err := os.OpenRoot(cfg.root)
	if err != nil {
		return nil, err
	}
	for _, d := range []string{trashDir, tmpDir, thumbDir, uploadsDir} {
		if err := root.MkdirAll(d, 0o755); err != nil {
			return nil, err
		}
	}
	// Half-finished uploads from a crash or power cut.
	if err := root.RemoveAll(tmpDir); err != nil {
		return nil, err
	}
	if err := root.MkdirAll(tmpDir, 0o755); err != nil {
		return nil, err
	}
	s.root = root
	s.thumbs = NewThumbs(root)
	// What photos say about themselves, and the starred paths, as saved on the drive.
	s.meta = &MetaStore{root: root, m: map[string]*fileMeta{}}
	if b, err := root.ReadFile(metaFile); err == nil {
		_ = json.Unmarshal(b, &s.meta.m)
	}
	s.stars = &starStore{root: root, set: map[string]bool{}}
	var starred []string
	if b, err := root.ReadFile(starsFile); err == nil && json.Unmarshal(b, &starred) == nil {
		for _, p := range starred {
			s.stars.set[p] = true
		}
	}
	return s, nil
}

func (s *server) changed() {
	s.gen.Add(1)
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *server) routes() http.Handler {
	mux := http.NewServeMux()
	plain := func(pattern string, fn func(http.ResponseWriter, *http.Request) error) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if err := fn(w, r); err != nil {
				writeError(w, r, err)
			}
		})
	}
	api := func(pattern string, fn func(http.ResponseWriter, *http.Request) error) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if s.root == nil {
				WriteJSONStatus(w, http.StatusServiceUnavailable, map[string]any{"error": "The drive isn't connected.", "offline": true})
				return
			}
			if err := fn(w, r); err != nil {
				writeError(w, r, err)
			}
		})
	}
	api("GET /api/stats", s.handleStats)
	api("GET /api/list", s.handleList)
	api("GET /api/photos", s.handlePhotos)
	api("GET /api/search", s.handleSearch)
	api("GET /api/file", s.handleFile)
	api("GET /api/thumb", s.handleThumb)
	api("GET /api/media/frame", s.handleFrame)
	api("GET /api/media/trickplay", s.handleTrick)
	api("GET /api/media/trickplay/sheet", s.handleTrickSheet)
	api("GET /api/trash", s.handleTrashList)
	api("POST /api/mkdir", s.handleMkdir)
	api("POST /api/rename", s.handleRename)
	api("POST /api/trash", s.handleTrash)
	api("POST /api/restore", s.handleRestore)
	api("POST /api/purge", s.handlePurge)
	api("POST /api/trash/batch", s.handleTrashBatch)
	api("POST /api/restore/batch", s.handleRestoreBatch)
	api("POST /api/move", s.handleMove)
	api("POST /api/zip", s.handleZipPrepare)
	api("GET /api/zip", s.handleZip)
	api("POST /api/star", s.handleStar)
	api("GET /api/stars", s.handleStars)
	api("GET /api/info", s.handleInfo)
	api("POST /api/copy", s.handleCopy)
	api("GET /api/private", s.handlePrivate)
	api("GET /api/private/file", s.handlePrivateFile)
	api("POST /api/private/pin", s.handlePrivatePin)
	api("POST /api/private/unlock", s.handlePrivateUnlock)
	api("POST /api/private/lock", s.handlePrivateLock)
	api("POST /api/private/add", s.handlePrivateAdd)
	api("POST /api/private/out", s.handlePrivateOut)
	api("GET /api/insights", s.handleInsights)
	api("GET /api/library", s.handleLibrary)
	api("GET /api/media/format", s.handleFormat)
	api("GET /api/duplicates", s.handleDuplicates)
	api("POST /api/upload/start", s.handleUploadStart)
	api("PUT /api/upload/chunk", s.handleUploadChunk)
	api("POST /api/upload/finish", s.handleUploadFinish)
	api("POST /api/upload/cancel", s.handleUploadCancel)
	api("GET /api/me", s.handleMe)
	api("GET /api/people", s.handlePeople)
	api("GET /api/party", s.handleParty)
	api("GET /api/party/people", s.handlePartyPeople)
	api("POST /api/party/invite", s.handlePartyInvite)
	api("POST /api/party/act", s.handlePartyAct)
	api("POST /api/people/add", s.handlePeopleAdd)
	api("POST /api/people/change", s.handlePeopleChange)
	api("GET /api/shares", s.handleShares)
	api("GET /api/links", s.handleLinks)
	api("GET /api/shared-paths", s.handleSharedPaths)
	api("POST /api/links", s.handleLinkMake)
	api("POST /api/links/remove", s.handleLinkRemove)
	api("POST /api/links/change", s.handleLinkChange)
	api("GET /api/subtitles/fetch", s.handleSubtitlesFetch)
	api("GET /api/subtitles/state", s.handleSubtitlesState)
	api("POST /api/subtitles/fetch", s.handleSubtitlesFetch)
	api("POST /api/shares/save", s.handleShareSave)
	api("POST /api/people/restore", s.handlePeopleRestore)
	api("POST /api/people/forget", s.handlePeopleForget)
	api("POST /api/shares/remove", s.handleShareRemove)
	plain("GET /api/health", s.handleHealth)
	plain("POST /api/health/refresh", s.handleRefresh)
	plain("POST /api/health/seen", s.handleAlertSeen)
	plain("GET /api/push/key", s.handlePushKey)
	plain("POST /api/push/subscribe", s.handlePushSubscribe)
	plain("POST /api/push/unsubscribe", s.handlePushUnsubscribe)
	plain("POST /api/push/test", s.handlePushTest)
	api("GET /api/settings", s.handleSettings)
	api("POST /api/settings/tmdb", s.handleSettingsTMDB)
	api("GET /api/suggest-key", s.handleTMDBKey)
	api("POST /api/settings/opensubtitles", s.handleSettingsSubs)
	api("POST /api/settings/opensubtitles/check", s.handleSettingsSubsCheck)
	api("GET /api/subtitles", s.handleSubtitles)
	api("GET /api/everywhere", s.handleEverywhere)
	api("GET /api/everywhere/status", s.handleEverywhereStatus)
	api("GET /api/helpers", s.handleHelpers)
	api("POST /api/helpers/join", s.handleHelperJoin)
	api("POST /api/helpers/leave", s.handleHelperLeave)
	for route, fn := range map[string]helperFn{"GET /api/helper/next": s.handleMacNext, "GET /api/helper/file": s.handleMacFile, "POST /api/helper/progress": s.handleMacProgress, "POST /api/helper/failed": s.handleMacFailed, "POST /api/helper/release": s.handleRelease, "PUT /api/helper/picture": s.handlePicture, "GET /api/helper/pieces": s.handlePieces, "GET /api/helper/piece": s.handlePiece} {
		api(route, func(w http.ResponseWriter, r *http.Request) error {
			id, me, mine := s.helperFor(r), who(r), false
			for _, l := range s.lentDevices() {
				if l.ID == id && l.Who == me {
					mine = true
				}
			}
			if !mine {
				wrongKey()
				return httpError{Code: http.StatusForbidden, Msg: "This device isn't lent to the NAS."}
			}
			return fn(w, withNear(r, r.URL.Query().Get("near") == "1"), s.desk(), id)
		})
	}
	api("GET /api/mylist", s.handleMyList)
	api("POST /api/mylist", s.handleMyListSet)
	api("POST /api/everywhere", s.handleEverywhereAsk)
	api("POST /api/everywhere/nightly", s.handleNightlySet)
	api("GET /api/everywhere/queue", s.handleConvQueue)
	api("POST /api/everywhere/queue", s.handleConvQueueChange)
	api("GET /api/subtitle.vtt", s.handleSubtitleVTT)
	api("GET /api/notifications", s.handleNotices)
	api("POST /api/notifications/read", s.handleNoticesRead)
	api("POST /api/notifications/clear", s.handleNoticesClear)
	api("POST /api/layout-report", s.handleLayoutReport)
	api("POST /api/cast", s.handleCast)
	api("GET /api/cast", s.handleCastPending)
	api("POST /api/cast/taken", s.handleCastTaken)
	api("GET /api/cast/status", s.handleCastStatus)
	// Looking after the NAS works with the drive Ejected too: turning off, network drives, updates.
	plain("GET /api/netdrives", s.handleNetDrives)
	plain("GET /api/addons", s.handleAddons)
	plain("POST /api/addons", s.handleAddonsSet)
	plain("GET /api/app", s.handleApp)
	plain("GET /app/vault.apk", s.handleAPK)
	plain("GET /app/vault-armv7.apk", s.handleAPK)
	api("GET /api/backup/status", s.handleBackupStatus)
	api("GET /api/backup/versions", s.handleBackupVersions)
	api("POST /api/backup/restore", s.handleBackupRestore)
	api("GET /api/backup/restore", s.handleBackupRestoreState)
	api("GET /api/backup/deleted", s.handleBackupDeleted)
	// The house's lights and remotes: answered by vault home, which can reach the home network; Vault can't.
	homeProxy := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: homeAddr})
	homeProxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		WriteJSONStatus(w, http.StatusBadGateway, map[string]string{"error": "Home controls aren't running on the NAS right now."})
	}
	mux.Handle("GET /api/home", homeProxy)
	mux.Handle("GET /api/home/", homeProxy)
	mux.Handle("POST /api/home/", homeProxy)
	plain("GET /api/care", s.handleCare)
	plain("POST /api/care/settings", s.handleCareSettings)
	api("POST /api/backup/schedule", s.handleBackupSchedule)
	plain("POST /api/netdrives", s.handleNetDriveAsk)
	api("POST /api/cast/link", s.handleCastLink)
	api("POST /api/cast/report", s.handleCastReport)
	api("POST /api/cast/prepare", s.handleCastPrepare)
	api("GET /api/cast/prepare", s.handleCastPrepareState)
	api("GET /api/progress", s.handleProgress)
	api("POST /api/progress", s.handleProgressSave)

	web, _ := fs.Sub(webFiles, "web")
	static := http.FileServerFS(web)
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		// File names in assets/ contain a hash of their content, so they never go stale.
		if strings.HasPrefix(r.URL.Path, "/assets/") || r.URL.Path == "/inter.ttf" {
			w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		static.ServeHTTP(w, r)
	})
	return s.guard(mux)
}

// guard is the whole security boundary: who may connect, and from which page.
func (s *server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Every change is logged, with how it ended and how long it took; a read only when it fails or is slow (a
		// film or a zip streams for as long as it's watched or fetched, so those aren't slow). Only the route is
		// written, never the query: that holds people's file names.
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w, code: http.StatusOK}
		w = sw
		defer func() {
			took := time.Since(start)
			tag, _, _ := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/api/"), "/"), "/")
			streams := r.URL.Path == "/api/file" || r.URL.Path == "/api/zip" || r.URL.Path == "/api/subtitle.vtt" || r.URL.Path == "/api/party"
			change := r.Method != http.MethodGet && r.Method != http.MethodHead
			failed := sw.code >= 500 || (sw.code >= 400 && sw.code != http.StatusNotFound)
			if change || failed || (took > time.Second && !streams) {
				log.Printf("[%s] %s %s %d in %v", tag, r.Method, r.URL.Path, sw.code, took.Round(time.Millisecond))
			}
		}()
		h := w.Header()
		h.Set("Content-Security-Policy", appCSP)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=()")
		// The TV's cast receiver is a web page of Google's, so it loads the film as another site would: for it alone,
		// and only the film and its subtitles, that's allowed. Everything is still only reachable over the tailnet.
		if (r.URL.Path == "/api/file" || r.URL.Path == "/api/subtitle.vtt") && strings.Contains(r.UserAgent(), "CrKey") {
			h.Set("Cross-Origin-Resource-Policy", "cross-origin")
			h.Set("Access-Control-Allow-Origin", "*")
		}

		// Add-ons telling Vault something, on this machine: before the checks for people, which these aren't.
		if s.internal(w, r) {
			return
		}
		if !s.cfg.dev {
			// The Host check stops a website from reaching this through DNS rebinding.
			if r.Host != s.cfg.host {
				http.Error(w, "Forbidden", http.StatusForbidden)
				return
			}
			if login := r.Header.Get("Tailscale-User-Login"); login != s.cfg.owner {
				// Someone the owner let in: their own Vault answers, with its own headers.
				let := false
				if !s.cfg.member {
					if m, proxy, ok := s.people.forLogin(login); ok {
						// With media access, finding and downloading films and series: answered here.
						// Their Shared tab and sharing their folders: answered here too, where every share is known.
						route := r.Method + " " + r.URL.Path
						if memberAnswered(m, route) {
							r = withMember(r, m)
							let = true
						} else {
							for k := range h {
								h.Del(k)
							}
							if pathRoutes[route] {
								if drive := s.driveOf(m); s.askBeforeTrash(w, r, drive) {
									s.followAnswer(w, r, drive, proxy.ServeHTTP)
								}
								return
							}
							proxy.ServeHTTP(w, r)
							return
						}
					}
				}
				if !let {
					http.Error(w, "Forbidden", http.StatusForbidden)
					return
				}
			}
		}
		// Trying V-alt out on this computer (dev): a request can be someone the owner let in, so two TVs (or a test) can
		// be two people. Never outside dev, where Tailscale says who's asking.
		if s.cfg.dev && !s.cfg.member {
			if login := r.Header.Get("X-Dev-As"); login != "" {
				if m, _, ok := s.people.forLogin(login); ok {
					r = withMember(r, m)
				}
			}
		}
		if s.cfg.member && isOwnerOnly(r.URL.Path) {
			http.Error(w, "Not found", http.StatusNotFound)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			scheme := "https://"
			if s.cfg.dev {
				scheme = "http://"
			}
			// Changes may only come from Vault's own page. The custom header cannot be sent cross-site without permission.
			if r.Header.Get("Origin") != scheme+r.Host || r.Header.Get("X-Vault") != "1" {
				http.Error(w, "Forbidden", http.StatusForbidden)
				return
			}
			if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
				http.Error(w, "Forbidden", http.StatusForbidden)
				return
			}
		}
		// A folder shared with the owner only to open stays as its person keeps it.
		if s.ownerChangesReadOnly(r) {
			WriteJSONStatus(w, http.StatusForbidden, map[string]string{"error": "That folder is shared with you to open, not to change."})
			return
		}
		// The Downloads add-on answers its own requests, once they've passed every check above.
		if !s.cfg.member && isDownloadRoute(r.URL.Path) {
			if !addonsOf(s.cfg.state).Downloads {
				WriteJSONStatus(w, http.StatusNotFound, map[string]string{"error": "The Downloads add-on is off. Turn it on in NAS → Services."})
				return
			}
			s.downloads.ServeHTTP(w, r)
			return
		}
		if !s.cfg.member && s.root != nil && pathRoutes[r.Method+" "+r.URL.Path] {
			if s.askBeforeTrash(w, r, func(p string) string { return p }) {
				next.ServeHTTP(w, r)
			}
			return
		}
		next.ServeHTTP(w, r)
	})
}

func writeError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, ErrNoPreview):
		WriteJSONStatus(w, http.StatusNotFound, map[string]string{"error": err.Error()})
	case errors.Is(err, context.Canceled):
		// The viewer scrolled away or closed the page.
	default:
		var he HTTPError
		switch {
		case errors.As(err, &he):
			WriteJSONStatus(w, he.Code, map[string]string{"error": he.Msg})
		case errors.Is(err, fs.ErrNotExist):
			WriteJSONStatus(w, http.StatusNotFound, map[string]string{"error": "That item no longer exists."})
		default:
			log.Printf("[%s] %s %s failed: %v", strings.TrimPrefix(r.URL.Path, "/api/"), r.Method, r.URL.Path, err)
			WriteJSONStatus(w, http.StatusInternalServerError, map[string]string{"error": "Something went wrong on the NAS."})
		}
	}
}

// statusWriter remembers the status a request was answered with, for its log line. Unwrap lets streaming reach
// the connection underneath (http.NewResponseController), and Flush passes through for answers sent in parts.
type statusWriter struct {
	http.ResponseWriter
	code int
}

func (w *statusWriter) WriteHeader(code int) {
	w.code = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// writeTagged lets the browser ask "has this changed?" and get a tiny answer when it hasn't.
func writeTagged(w http.ResponseWriter, r *http.Request, v any) error {
	body, err := json.Marshal(v)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(body)
	tag := `"` + hex.EncodeToString(sum[:12]) + `"`
	h := w.Header()
	h.Set("ETag", tag)
	h.Set("Cache-Control", "private, no-cache")
	if r.Header.Get("If-None-Match") == tag {
		w.WriteHeader(http.StatusNotModified)
		return nil
	}
	h.Set("Content-Type", "application/json")
	_, err = w.Write(body)
	return err
}

// background makes thumbnails ahead of time, one at a time, stepping aside whenever someone is browsing.
func (s *server) background(ctx context.Context) {
	daily := time.NewTicker(24 * time.Hour)
	defer daily.Stop()
	s.purgeOld()
	if !s.cfg.member {
		s.purgeRemoved(time.Now())
	}
	s.purgeUploads()
	for {
		lib := s.library()
		live := map[string]bool{}
		for _, it := range lib {
			if it.Kind != "image" && it.Kind != "video" {
				continue
			}
			// The owner's films and series, shown to someone let in: the owner's Vault already makes their previews,
			// and making them again for each person had the Pi decoding every new episode three times over.
			if s.cfg.member && Kind(it.Path) != "" {
				continue
			}
			live[it.Path] = true
			if ctx.Err() != nil {
				return
			}
			s.meta.Get(it.Path, it.Size, it.MTime)
		}
		s.meta.KeepOnly(live)
		s.meta.Save()
		for _, it := range lib {
			if !s.thumbs.Can(it.Name) {
				continue
			}
			for s.thumbs.Foreground.Load() > 0 {
				select {
				case <-ctx.Done():
					return
				case <-time.After(2 * time.Second):
				}
			}
			st, err := s.root.Stat(it.Path)
			if err != nil || !st.Mode().IsRegular() {
				continue
			}
			release, ok := s.work.Take(ctx)
			if !ok {
				return
			}
			_, err = s.thumbs.Get(ctx, it.Path, st, SizeSmall)
			release()
			if err != nil && ctx.Err() != nil {
				return
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-s.wake:
		case <-daily.C:
			s.purgeOld()
			if !s.cfg.member {
				s.purgeRemoved(time.Now())
			}
			s.purgeUploads()
		}
	}
}

func main() {
	log.SetFlags(0) // journald stamps each line with the time already
	// The jobs systemd starts (health, care, backup, netdrives, users) each end with a line saying how long they took.
	if len(os.Args) > 1 && slices.Contains([]string{"health", "care", "backup", "netdrives", "users"}, os.Args[1]) {
		start := time.Now()
		defer func() {
			log.Printf("[%s] %s finished in %v", os.Args[1], strings.Join(os.Args[2:], " "), time.Since(start).Round(time.Millisecond))
		}()
	}
	if len(os.Args) > 1 && os.Args[1] == "health" {
		RunHealth(os.Args[2:], HealthHooks{SendPush: sendPush, SendOutbox: sendOutbox, FetchSubtitles: fetchSubtitles})
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "links" {
		args := os.Args[2:]
		fl := flag.NewFlagSet("links", flag.ExitOnError)
		state := fl.String("state", State, "V-alt's state folder, for links.json")
		root := fl.String("root", Root, "the storage drive")
		opens := fl.String("opens", LinksState, "where opens are counted")
		addr := fl.String("addr", LinksAddr, "where Tailscale Funnel sends link requests")
		_ = fl.Parse(args)
		srv := &http.Server{Addr: *addr, Handler: Handler(*state, *root, *opens, linkSubtitles), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: time.Minute}
		log.Printf("[links] listening on %s", *addr)
		log.Fatal(srv.ListenAndServe())
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "home" {
		RunHome(os.Args[2:])
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "units" {
		args := os.Args[2:]
		if len(args) != 1 || unitGroups[args[0]] == nil {
			fmt.Fprintln(os.Stderr, "usage: vault units services|triggers|drive-checks|drive-writers|need-drive")
			os.Exit(2)
		}
		fmt.Println(strings.Join(unitGroups[args[0]], " "))
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "care" {
		RunCare(os.Args[2:])
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "backup" {
		RunBackup(os.Args[2:])
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "netdrives" {
		RunNetDrives(os.Args[2:])
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "users" {
		runUsers(os.Args[2:])
		return
	}
	var cfg config
	flag.StringVar(&cfg.root, "root", Root, "storage folder")
	flag.StringVar(&cfg.addr, "addr", AppAddr, "listen address")
	flag.StringVar(&cfg.owner, "owner", "", "the only Tailscale login allowed in")
	flag.StringVar(&cfg.host, "host", "", "the only host name allowed")
	flag.StringVar(&cfg.state, "state", State, "folder for health data and phone alert keys, off the storage drive")
	flag.StringVar(&cfg.opens, "opens", LinksState, "where the link server counts how often each link was opened")
	flag.BoolVar(&cfg.requireMount, "require-mount", true, "refuse to store anything unless the storage folder is a mounted drive")
	flag.BoolVar(&cfg.dev, "dev", false, "development only: no identity check, loopback only")
	flag.BoolVar(&cfg.member, "member", false, "serve one person the owner let in (-owner is their login)")
	flag.StringVar(&cfg.name, "name", "", "that person's name")
	flag.Int64Var(&cfg.quota, "quota", 0, "their storage limit in bytes, 0 for none")
	flag.Parse()
	if cfg.dev {
		if !strings.HasPrefix(cfg.addr, "127.0.0.1:") {
			log.Fatal("[start] -dev only runs on 127.0.0.1")
		}
	} else if cfg.owner == "" || cfg.host == "" {
		log.Fatal("[start] -owner and -host are required")
	}
	_ = mime.AddExtensionType(".webmanifest", "application/manifest+json")
	_ = mime.AddExtensionType(".mjs", "text/javascript")

	s, err := newServer(cfg)
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	s.life = ctx
	if s.root != nil && !cfg.member {
		s.moveToMediaFolders()
		s.moveUsersFolder()
	}
	if s.root != nil {
		go s.background(ctx)
		if !cfg.member {
			go s.muxLoop(ctx)
			go func() {
				_, err := os.Stat(filepath.Join(s.cfg.state, macTokenFile))
				if err != nil && len(s.lentDevices()) == 0 {
					return
				}
				helperPortOnce.Do(func() {
					go s.listenHelpers(ctx)
				})
			}()
			s.collapseLent()
			s.resumeFinishing()
		}
	}
	if !cfg.member {
		go func() {
			for {
				s.checkNotices(time.Now())
				select {
				case <-ctx.Done():
					return
				case <-time.After(15 * time.Second):
				}
			}
		}()
	}
	if cfg.member && s.root != nil {
		// The library's moves, followed as they happen: stars and places go with the films.
		go func() {
			for {
				s.catchUpMoves()
				select {
				case <-ctx.Done():
					return
				case <-time.After(time.Minute):
				}
			}
		}()
	}
	if cfg.requireMount {
		// When the drive comes or goes, restart cleanly and let systemd bring Vault back in the right mode.
		go func() {
			had := s.root != nil
			for {
				select {
				case <-ctx.Done():
					return
				case <-time.After(10 * time.Second):
					if IsMounted(cfg.root) != had {
						log.Printf("[start] drive state changed: restarting")
						os.Exit(75)
					}
				}
			}
		}()
	}

	srv := &http.Server{
		Addr:              cfg.addr,
		Handler:           s.routes(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
	}
	go func() {
		<-ctx.Done()
		if s.meta != nil {
			s.meta.Save()
		}
		shut, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shut)
	}()
	log.Printf("[start] V-alt on %s", cfg.addr)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

// handleLayoutReport logs a page that came out wider than the phone's screen, with what stuck out, so a layout bug
// seen only on a real phone can be found and fixed. It's text the app measured, kept short.
func (s *server) handleLayoutReport(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Page, Element string
		Width, Right  int
	}
	if err := ReadJSON(r, &req); err != nil {
		return err
	}
	clean := func(v string) string {
		v = strings.Map(func(r rune) rune {
			if r < 32 || r == 127 {
				return -1
			}
			return r
		}, v)
		if len(v) > 120 {
			v = v[:120]
		}
		return v
	}
	log.Printf("[layout] %q is wider than the screen (%d px): %q reaches %d px", clean(req.Page), req.Width, clean(req.Element), req.Right)
	WriteJSON(w, map[string]bool{"ok": true})
	return nil
}

// Subtitles inside the films: a film's subtitle files are copied into the video file itself as tracks named
// "<language> V-alt" (say "en V-alt"), so every player has them, VLC on a phone or the TV included, which can't be handed
// subtitles separately. Nothing is re-encoded: the picture and sound are copied as they are, so it's mostly disk work.
// One file at a time, as the lowest of priorities, only while the Pi is cool, calm and well powered, the drive is
// awake, and nobody is playing anything; it steps aside the moment that changes and picks up again later. Each is
// written beside the original, checked, and only then put in its place. The subtitle files stay, for Vault's own player.

const (
	muxFile     = "mux.json"
	muxEvery    = 10 * time.Minute
	muxRetry    = 24 * time.Hour
	muxMaxTries = 3
	muxSuffix   = " V-alt"      // what our tracks are called after their language, and how they're known again
	muxRescan   = 6 * time.Hour // with nothing new on the drive, how often to look again anyway (for retries)
)

// The steps muxNext can end on.
type muxStep int

const (
	muxNothing muxStep = iota // nothing left to do
	muxDid                    // did one, done or failed
	muxYielded                // stepped aside for someone, to be done later
)

var errYield = errors.New("stepped aside")

// What happened to each video: the subtitles it was given (to notice new ones), or why it couldn't be done.
type muxRecord struct {
	Subs  string `json:"subs"`
	At    int64  `json:"at"`
	Error string `json:"error,omitempty"`
	Tries int    `json:"tries,omitempty"`
}

// muxKick wakes the background jobs at once: something was just asked for (a film to play everywhere), so it
// needn't wait for the next round.
var muxKick = make(chan struct{}, 1)

func (s *server) muxLoop(ctx context.Context) {
	// Nothing is converting at start: a conversion cut short (Vault restarting) leaves no "converting" behind.
	_ = os.Remove(filepath.Join(s.cfg.state, everywhereNowFile))
	s.removeRewriteLeftovers()
	s.removeRestoreLeftovers()
	t := time.NewTicker(muxEvery)
	defer t.Stop()
	var idleGen uint64
	var idleAt time.Time
	// The first look comes a minute after starting (time to settle), not a whole round later: Vault restarting
	// (an update) mustn't keep putting off what's waiting.
	first := time.After(time.Minute)
	for {
		// Something asked to be converted (by hand, or nightly at night) is looked at every 30 seconds, so it
		// starts as soon as the drive is cool enough and nobody needs the NAS, not at the next 10-minute round.
		var soon <-chan time.Time
		night := s.nightlyOn() && s.work.Night()
		for _, a := range s.queued() {
			if a.runs(night) {
				soon = time.After(30 * time.Second)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-first:
		case <-soon:
		case <-muxKick:
		}
		// Nothing changed since it last found nothing to do: the drive isn't even looked at, so it can sleep.
		gen := s.gen.Load()
		if gen == idleGen && time.Since(idleAt) < muxRescan && !s.everywhereWaiting() {
			continue
		}
		// One at a time while it stays quiet; the next round picks up the rest.
		for ctx.Err() == nil && s.work.Quiet() {
			// What the owner asked to play everywhere goes first, then the nightly conversions.
			s.queueNightly(ctx)
			if s.everywhereNext(ctx) {
				continue
			}
			// Then scrubbing frames for films that don't have them yet.
			if s.trickNext(ctx) {
				continue
			}
			if step := s.muxNext(ctx); step != muxDid {
				// Nothing to put inside: subtitles already inside are pulled out instead, ready to play.
				if step == muxNothing && s.warmInside(ctx) {
					continue
				}
				if step == muxNothing {
					idleGen, idleAt = gen, time.Now()
				}
				break
			}
		}
	}
}

// driveTempIn is the drive's temperature as the health check in a state folder (the owner's, for a person's
// V-alt) last read it, if that was in the last 20 minutes.
func driveTempIn(dir string) (int, bool) {
	h, at, ok := LoadStatus(dir)
	if !ok || time.Since(at) > 20*time.Minute || h.Drive.TempC == nil {
		return 0, false
	}
	return *h.Drive.TempC, true
}

func (s *server) loadMux() map[string]muxRecord {
	out := map[string]muxRecord{}
	ReadJSONFile(filepath.Join(s.cfg.state, muxFile), &out)
	return out
}

func (s *server) saveMux(m map[string]muxRecord) {
	_ = WriteJSONFile(filepath.Join(s.cfg.state, muxFile), m, 0o600)
}

// muxable are the subtitle files that can go inside a video: text ones.
func muxable(subs []subtitle) []subtitle {
	return slices.DeleteFunc(slices.Clone(subs), func(x subtitle) bool { return !subtitleExts[strings.ToLower(path.Ext(x.Path))] })
}

// subsKey sums up a video's subtitle files, so new or changed ones are noticed.
func (s *server) subsKey(subs []subtitle) string {
	var parts []string
	for _, x := range subs {
		if st, err := s.root.Stat(x.Path); err == nil {
			parts = append(parts, fmt.Sprintf("%s:%d", x.Path, st.Size()))
		}
	}
	sort.Strings(parts)
	return strings.Join(parts, "|")
}

// muxNext puts subtitles into the next film or episode that needs them.
func (s *server) muxNext(ctx context.Context) muxStep {
	records := s.loadMux()
	now := time.Now()
	for _, it := range s.library() {
		if it.Kind != "video" || Kind(it.Path) == "" || now.Sub(time.Unix(it.MTime, 0)) < 10*time.Minute {
			continue
		}
		subs := muxable(subtitlesFor(s.root, it.Path))
		if len(subs) == 0 {
			continue
		}
		// A file that already carries subtitles in the first language (from the release, or put there before) needs no rewriting:
		// that's gigabytes of drive work for nothing.
		if st, err := s.root.Stat(it.Path); err == nil && hasInside(s.formatFor(ctx, it.Path, st), preferredLang()) {
			if rec, seen := records[it.Path]; !seen || rec.Error != "" {
				continue
			}
		}
		key := s.subsKey(subs)
		rec, seen := records[it.Path]
		if seen && rec.Subs == key && rec.Error == "" {
			continue // done, with these subtitles
		}
		if seen && rec.Subs == key && (rec.Tries >= muxMaxTries || now.Sub(time.Unix(rec.At, 0)) < muxRetry) {
			continue // failed lately, or too often
		}
		release, ok := s.work.Take(ctx)
		if !ok {
			return muxYielded
		}
		err := s.mux(ctx, it.Path, subs)
		release()
		if ctx.Err() != nil || errors.Is(err, errYield) {
			return muxYielded
		}
		r := muxRecord{Subs: key, At: now.Unix()}
		if err != nil {
			log.Printf("[everywhere] subtitles into %s: %v", it.Path, err)
			r.Error = err.Error()
			if rec.Subs == key {
				r.Tries = rec.Tries + 1
			} else {
				r.Tries = 1
			}
		}
		records[it.Path] = r
		s.saveMux(records)
		if err == nil {
			s.changed()
		}
		return muxDid
	}
	return muxNothing
}

// watchMux keeps an eye on a running mux and stops it, saying so, when the Pi stops being quiet: it got hot, busy or
// short on power, someone started playing something here, or something else (the TV, another person's Vault) is
// reading the drive: whatever the drive reads beyond what ffmpeg itself does.
func (s *server) watchMux(ctx context.Context, pid int, src string, stop func()) bool {
	part := PartitionOf(src)
	others := 0
	lastDisk, lastOwn := diskReadBytes(part), procReadBytes(pid)
	for {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(5 * time.Second):
		}
		disk, own := diskReadBytes(part), procReadBytes(pid)
		if disk-lastDisk > own-lastOwn+15<<20 { // more than 3 MB/s besides ffmpeg's own
			others++
		} else {
			others = 0
		}
		lastDisk, lastOwn = disk, own
		if why := s.work.PauseReason(others >= 2); why != "" {
			log.Printf("[everywhere] %s: pausing (%s)", filepath.Base(src), why)
			// Paused, not lost: the job is frozen where it is and carries on once what paused it has passed, unless
			// that takes longer than maxPause, when it gives up (and starts again another night).
			if !s.pauseUntilQuiet(ctx, pid, why) {
				stop()
				return true
			}
			log.Printf("[everywhere] %s: carrying on", filepath.Base(src))
			others = 0
			lastDisk, lastOwn = diskReadBytes(part), procReadBytes(pid)
		}
	}
}

// maxPause is how long a paused job waits for quiet before giving up; pauseEvery, how often it looks.
const maxPause = 3 * time.Hour

var pauseEvery = 30 * time.Second

// pauseUntilQuiet freezes a job (SIGSTOP) and wakes it (SIGCONT) once what paused it has passed: for heat, the drive
// back at StartDriveMax or cooler; for anything else, that thing over (MayResume). It
// says whether it woke it, or gave up waiting.
func (s *server) pauseUntilQuiet(ctx context.Context, pid int, why string) bool {
	if syscall.Kill(pid, syscall.SIGSTOP) != nil {
		return false
	}
	s.convPaused(pid, why)
	defer s.convPaused(pid, "")
	since := time.Now()
	for {
		select {
		case <-ctx.Done():
			_ = syscall.Kill(pid, syscall.SIGCONT)
			return false
		case <-time.After(pauseEvery):
		}
		if time.Since(since) > maxPause {
			_ = syscall.Kill(pid, syscall.SIGCONT)
			return false
		}
		if s.work.MayResume(why) {
			return syscall.Kill(pid, syscall.SIGCONT) == nil
		}
	}
}

func diskReadBytes(part string) int64 {
	r, _, _ := DiskStats(part)
	return r
}

func procReadBytes(pid int) int64 {
	b, _ := os.ReadFile(fmt.Sprintf("/proc/%d/io", pid))
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "read_bytes: "); ok {
			n, _ := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
			return n
		}
	}
	return 0
}

// mux writes the video again with its subtitles inside, beside it, and swaps it in once it checks out.
func (s *server) mux(ctx context.Context, p string, subs []subtitle) error {
	ext := strings.ToLower(path.Ext(p))
	mp4 := ext == ".mp4" || ext == ".m4v" || ext == ".mov"
	if !mp4 && ext != ".mkv" {
		return fmt.Errorf("only MKV and MP4 files take subtitles inside")
	}
	rw, err := s.startRewrite(ctx, p, muxTemp, 0)
	if err != nil {
		return err
	}
	defer rw.Close()
	src, before := rw.src, rw.before
	// Everything the file has, except subtitles we put in before, which these replace.
	// Read no faster than a few times playing speed, so the drive is never flat out for long.
	args := []string{"-nostdin", "-v", "error", "-readrate", "6", "-i", src}
	for _, x := range subs {
		args = append(args, "-i", filepath.Join(s.cfg.root, x.Path))
	}
	args = append(args, "-map", "0")
	kept := 0
	for _, st := range before.Streams {
		if st.CodecType != "subtitle" {
			continue
		}
		if strings.Contains(st.Title(), muxSuffix) {
			args = append(args, "-map", fmt.Sprintf("-0:%d", st.Index))
		} else {
			kept++
		}
	}
	used := map[string]bool{}
	for i, x := range subs {
		args = append(args, "-map", strconv.Itoa(i+1))
		title := x.Lang + muxSuffix
		if x.HI {
			title += " (SDH)"
		}
		for n := 2; used[title]; n++ {
			title = fmt.Sprintf("%s%s %d", x.Lang, muxSuffix, n)
		}
		used[title] = true
		at := fmt.Sprintf("-metadata:s:s:%d", kept+i)
		args = append(args, at, "title="+title, at, "handler_name="+title)
		if l := Code3(x.Lang); l != "" {
			args = append(args, at, "language="+l)
		}
	}
	// Everything is copied as it is; only the new subtitles are written in the format the file takes.
	args = append(args, "-c", "copy")
	subCodec := "srt"
	if mp4 {
		subCodec = "mov_text"
	}
	for i := range subs {
		args = append(args, fmt.Sprintf("-c:s:%d", kept+i), subCodec)
	}
	if mp4 {
		args = append(args, "-movflags", "+faststart", "-f", "mp4")
	} else {
		args = append(args, "-f", "matroska")
	}
	args = append(args, "-y", rw.tmp)
	if err := rw.ffmpeg(ctx, args, ffmpegRun{yield: true}); err != nil {
		return err
	}
	// Checked before it takes the original's place: as long, about as big, with the subtitles in.
	if why := rw.check(ctx, func(before, after Probe) string {
		out, err := os.Stat(rw.tmp)
		if err != nil {
			return err.Error()
		}
		ours := 0
		for _, st := range after.Streams {
			if st.CodecType == "subtitle" && strings.Contains(st.Title(), muxSuffix) {
				ours++
			}
		}
		why := SameFilm(before, after, before.Count("audio"))
		if why != "" || out.Size() < rw.info.Size()*95/100 || ours != len(subs) {
			return fmt.Sprintf("%s %.0fs vs %.0fs, %d of %d subtitles", why, after.Seconds(), before.Seconds(), ours, len(subs))
		}
		return ""
	}); why != "" {
		return fmt.Errorf("the new file didn't check out (%s)", why)
	}
	if err := rw.replace(); err != nil {
		return err
	}
	log.Printf("[everywhere] subtitles into %s: %d %s", p, len(subs), map[bool]string{true: "track", false: "tracks"}[len(subs) == 1])
	return nil
}

// Who may call which route, all in one place. guard (main.go) applies it:
//   - The owner may call every route.
//   - Someone the owner let in is answered by their own V-alt, except for the routes the owner's V-alt answers for
//     them (memberAnswered); renames, moves and trashing pass through the owner's so shares follow (pathRoutes).
//   - A person's own V-alt offers none of the owner-only routes.
//   - The Downloads add-on answers its routes, when it's on.

// memberAnswered says whether the owner's V-alt answers this route itself for someone let in, given what they were
// given.
func memberAnswered(m member, route string) bool {
	return (m.Media && (memberTorrentRoutes[route] || memberHelperRoutes[route])) || (m.Home && memberHomeRoutes[route]) || memberShareRoutes[route]
}

// ownerOnly lists what a person's Vault doesn't offer: downloads, search, the NAS's health, notifications, the TV
// library and managing people.
var ownerOnly = []string{"/api/torrent", "/api/sites", "/api/health", "/api/push", "/api/notifications",
	"/api/people", "/api/shares", "/api/cast", "/api/settings", "/api/links", "/api/netdrives", "/api/backup", "/api/care", "/api/home", "/api/addons", "/api/everywhere", "/api/helper"}

func isOwnerOnly(p string) bool {
	if p == "/api/cast/link" || p == "/api/everywhere/status" {
		return false // casting from the library they were given; seeing what's being converted in it
	}
	for _, pre := range ownerOnly {
		if strings.HasPrefix(p, pre) {
			return true
		}
	}
	return false
}

// Someone with media access can also find and download films and series, through the owner's search and
// downloads: only these requests, answered by the owner's Vault.
var memberTorrentRoutes = map[string]bool{
	"GET /api/sites": true, "GET /api/torrent-search": true, "GET /api/subtitles/fetch": true, "POST /api/subtitles/fetch": true, "POST /api/torrent-search/get": true, "GET /api/torrents": true,
	// The download and conversion queues: the library is everyone's, so anyone with it may arrange them.
	"POST /api/torrents/queue": true, "GET /api/everywhere/queue": true, "POST /api/everywhere/queue": true,
	// Casting to a TV off the tailnet: the film by a link, and made ready for the TV if it must be.
	"POST /api/cast/link": true, "POST /api/cast/prepare": true, "GET /api/cast/prepare": true, "POST /api/cast/report": true,
}

// Someone with the film and series library lends their phones to convert it: joining, and a phone's own requests,
// answered by the owner's Vault.
var memberHelperRoutes = map[string]bool{
	"GET /api/helpers": true, "POST /api/helpers/join": true, "GET /api/helper/next": true, "GET /api/helper/file": true,
	"POST /api/helper/progress": true, "POST /api/helper/failed": true, "POST /api/helper/release": true, "PUT /api/helper/picture": true, "GET /api/helper/pieces": true, "GET /api/helper/piece": true,
}

// memberHomeRoutes (home.go): what someone given the house may use.

// memberShareRoutes are answered by the owner's Vault for everyone: it alone knows every share.
var memberShareRoutes = map[string]bool{"GET /api/shares": true, "GET /api/shared-paths": true, "POST /api/shares/save": true, "POST /api/shares/remove": true,
	"GET /api/links": true, "POST /api/links": true, "POST /api/links/remove": true, "POST /api/links/change": true,
	// Watching together: every party is the owner's V-alt's, so people on different V-alts meet in one.
	"GET /api/party": true, "GET /api/party/people": true, "POST /api/party/invite": true, "POST /api/party/act": true,
	// The Android app, for everyone let in: one copy, on the owner's side.
	"GET /api/app": true, "GET /app/vault.apk": true, "GET /app/vault-armv7.apk": true}

// pathRoutes change where things are: everyone's pass through the owner's V-alt, so shares and links follow them.
var pathRoutes = map[string]bool{"POST /api/rename": true, "POST /api/move": true, "POST /api/trash": true, "POST /api/trash/batch": true, "POST /api/private/add": true}

// downloadRoutes are the requests that belong to the Downloads add-on.
var downloadRoutes = []string{"/api/torrent", "/api/sites"}

func isDownloadRoute(p string) bool {
	for _, pre := range downloadRoutes {
		if strings.HasPrefix(p, pre) {
			return true
		}
	}
	return false
}

// The Android app: Vault's pages with VLC built in. Its newest APK sits in the state folder, fetched from V-alt's
// GitHub release with a note of its version (nas/selfupdate.go), for phones to download and to see when theirs is
// out of date.

type appRelease struct {
	Version int    `json:"version"` // the APK's versionCode
	Name    string `json:"name"`    // its versionName
	Size    int64  `json:"size"`
}

func (s *server) appDir() string { return filepath.Join(s.cfg.state, "app") }

func (s *server) appRelease() (appRelease, bool) {
	var a appRelease
	b, err := os.ReadFile(filepath.Join(s.appDir(), "version.json"))
	if err != nil || json.Unmarshal(b, &a) != nil {
		return a, false
	}
	st, err := os.Stat(filepath.Join(s.appDir(), "vault.apk"))
	if err != nil {
		return a, false
	}
	a.Size = st.Size()
	return a, true
}

func (s *server) handleApp(w http.ResponseWriter, r *http.Request) error {
	a, ok := s.appRelease()
	if !ok {
		return httpError{Code: http.StatusNotFound, Msg: "The app isn't on this NAS yet."}
	}
	WriteJSON(w, a)
	return nil
}

// handleAPK serves the app: vault.apk for 64-bit phones, vault-armv7.apk for 32-bit devices (many TVs).
func (s *server) handleAPK(w http.ResponseWriter, r *http.Request) error {
	if _, ok := s.appRelease(); !ok {
		return httpError{Code: http.StatusNotFound, Msg: "The app isn't on this NAS yet."}
	}
	name := "vault.apk"
	if strings.HasSuffix(r.URL.Path, "/vault-armv7.apk") {
		name = "vault-armv7.apk"
	}
	if _, err := os.Stat(filepath.Join(s.appDir(), name)); err != nil {
		return httpError{Code: http.StatusNotFound, Msg: "That version of the app isn't on this NAS yet."}
	}
	w.Header().Set("Content-Type", "application/vnd.android.package-archive")
	w.Header().Set("Content-Disposition", `attachment; filename="V-alt.apk"`)
	w.Header().Set("Cache-Control", "no-cache")
	http.ServeFile(w, r, filepath.Join(s.appDir(), name))
	return nil
}

// Services: the owner's panel for what Vault connects to. Keys and passwords are written here and never read back
// out; the panel only learns whether each is set, and the last few characters to tell them apart.

const (
	subsStatusFile = "subs-status.json" // written by the health check, readable by Vault
	subsNowFile    = "subs-now"         // asks the health check to fetch subtitles now
)

var reSecret = regexp.MustCompile(`^[A-Za-z0-9._~+/=-]{16,512}$`)

func hint(secret string) string {
	if len(secret) < 8 {
		return ""
	}
	return "…" + secret[len(secret)-4:]
}

type subsStatus struct {
	At        int64    `json:"at"`
	LoginOK   *bool    `json:"loginOK,omitempty"`
	Saved     []string `json:"saved,omitempty"`
	Error     string   `json:"error,omitempty"`
	Remaining *int     `json:"remaining,omitempty"`
}

func (s *server) readJSONFile(name string, v any) bool {
	return ReadJSONFile(filepath.Join(s.cfg.state, name), v)
}

func (s *server) handleSettings(w http.ResponseWriter, r *http.Request) error {
	var tmdb struct{ Key string }
	s.readJSONFile("tmdb.json", &tmdb)
	var subs subsConfig
	subsSet := s.readJSONFile(subsConfigFile, &subs) && subs.APIKey != ""
	var status subsStatus
	s.readJSONFile(subsStatusFile, &status)
	health, _, _ := LoadStatus(s.cfg.state)
	search, _ := SearchFile(s.cfg.state).Load()
	searchSet := search.Key != ""
	torrents, _ := TorrentsFile(s.cfg.state).Load()
	torrentsSet := torrents.URL != ""
	langs := subs.Languages
	if len(langs) == 0 {
		langs = Default
	}
	_, pending := os.Stat(filepath.Join(s.cfg.state, subsNowFile))
	WriteJSON(w, map[string]any{
		"tmdb": map[string]any{"set": tmdb.Key != "", "hint": hint(tmdb.Key)},
		"opensubtitles": map[string]any{
			"set": subsSet, "hint": hint(subs.APIKey), "username": subs.Username, "passwordSet": subs.Password != "",
			"languages": langs, "status": status, "checking": pending == nil,
		},
		"tailscale": map[string]any{"online": health.TailOnline, "keyExpiry": health.KeyExpiry, "certExpiry": health.CertExpiry, "host": s.cfg.host},
		"search":    map[string]any{"set": searchSet},
		"torrents":  map[string]any{"set": torrentsSet},
	})
	return nil
}

// handleTMDBKey gives the pages the film database key the owner set, for posters, details and Discover: to everyone
// who can open Media, people the owner let in included (whose own V-alt keeps its settings in a folder of its own, so
// the key is read from the owner's).
func (s *server) handleTMDBKey(w http.ResponseWriter, r *http.Request) error {
	dir := s.cfg.state
	if s.cfg.member {
		dir = filepath.Dir(filepath.Dir(dir)) // /var/lib/vault/users/<person> → /var/lib/vault
	}
	var k struct{ Key string }
	ReadJSONFile(filepath.Join(dir, "tmdb.json"), &k)
	WriteJSON(w, map[string]string{"key": k.Key})
	return nil
}

func (s *server) handleSettingsTMDB(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Key    string
		Remove bool
	}
	if err := ReadJSON(r, &req); err != nil {
		return err
	}
	p := filepath.Join(s.cfg.state, "tmdb.json")
	if req.Remove {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return err
		}
		_ = saveLanguages(s.cfg.state, nil)
		WriteJSON(w, map[string]bool{"ok": true})
		return nil
	}
	req.Key = strings.TrimSpace(req.Key)
	if !reSecret.MatchString(req.Key) {
		return httpError{Code: http.StatusBadRequest, Msg: "That doesn't look like a TMDB API key."}
	}
	if err := WriteJSONFile(p, map[string]string{"key": req.Key}, 0o600); err != nil {
		return err
	}
	WriteJSON(w, map[string]bool{"ok": true})
	return nil
}

var reLang = regexp.MustCompile(`^[a-z]{2,3}(-[a-z]{2})?$`)

func (s *server) handleSettingsSubs(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		APIKey, Username, Password string
		Languages                  []string
		Remove                     bool
	}
	if err := ReadJSON(r, &req); err != nil {
		return err
	}
	p := filepath.Join(s.cfg.state, subsConfigFile)
	if req.Remove {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return err
		}
		WriteJSON(w, map[string]bool{"ok": true})
		return nil
	}
	var cfg subsConfig
	s.readJSONFile(subsConfigFile, &cfg)
	// A blank field keeps what's there, so a password never has to be typed again to change something else.
	if k := strings.TrimSpace(req.APIKey); k != "" {
		if !reSecret.MatchString(k) {
			return httpError{Code: http.StatusBadRequest, Msg: "That doesn't look like an OpenSubtitles API key."}
		}
		cfg.APIKey = k
	}
	if u := strings.TrimSpace(req.Username); u != "" {
		if len(u) > 100 || strings.ContainsAny(u, "\"\\\n") {
			return httpError{Code: http.StatusBadRequest, Msg: "That username doesn't look right."}
		}
		cfg.Username = u
	}
	if req.Password != "" {
		if len(req.Password) > 200 {
			return httpError{Code: http.StatusBadRequest, Msg: "That password is too long."}
		}
		cfg.Password = req.Password
	}
	if req.Languages != nil {
		var langs []string
		for _, l := range req.Languages {
			if l = strings.ToLower(strings.TrimSpace(l)); reLang.MatchString(l) && len(langs) < 5 {
				langs = append(langs, l)
			}
		}
		if len(langs) == 0 {
			return httpError{Code: http.StatusBadRequest, Msg: "Choose at least one language."}
		}
		cfg.Languages = langs
	}
	if cfg.APIKey == "" {
		return httpError{Code: http.StatusBadRequest, Msg: "Add the API key from your OpenSubtitles account."}
	}
	if err := WriteJSONFile(p, cfg, 0o600); err != nil {
		return err
	}
	if err := saveLanguages(s.cfg.state, cfg.Languages); err != nil {
		return err
	}
	// Check the new settings straight away.
	_ = WriteFileAtomic(filepath.Join(s.cfg.state, subsNowFile), []byte("1"), 0o644)
	WriteJSON(w, map[string]bool{"ok": true})
	return nil
}

func (s *server) handleSettingsSubsCheck(w http.ResponseWriter, r *http.Request) error {
	if err := WriteFileAtomic(filepath.Join(s.cfg.state, subsNowFile), []byte(time.Now().Format(time.RFC3339)), 0o644); err != nil {
		return err
	}
	WriteJSON(w, map[string]bool{"ok": true})
	return nil
}

// runUsers is `vault users`, run as root whenever users.json changes: it gives each person their folders and their
// own Vault, and stops the Vault of anyone removed. Their files are never deleted here.
func runUsers(args []string) {
	fl := flag.NewFlagSet("users", flag.ExitOnError)
	state := fl.String("state", State, "V-alt's state folder")
	root := fl.String("root", Root, "the storage drive")
	units := fl.String("units", Units, "where each person's shared-folder settings are written")
	_ = fl.Parse(args)
	if !IsMounted(*root) {
		log.Print("[users] the drive isn't mounted; nothing to do until it is")
		return
	}
	// Files belong to the user Vault runs as, the owner of its state folder.
	st, err := os.Stat(*state)
	if err != nil {
		log.Fatal(err)
	}
	sys := st.Sys().(*syscall.Stat_t)
	uid, gid := int(sys.Uid), int(sys.Gid)
	mk := func(p string, mode os.FileMode) {
		if err := os.MkdirAll(p, mode); err != nil {
			log.Printf("[users] %v", err)
		}
		_ = os.Chown(p, uid, gid)
	}
	// The parents too: made by root they'd be root's, and a person's Vault couldn't get through to its own folders.
	mk(filepath.Join(*root, "Shared"), 0o755)
	mk(filepath.Join(*root, usersDir), 0o755)
	mk(filepath.Join(*state, "users"), 0o755)
	mk(filepath.Join(*root, MoviesDir), 0o755)
	mk(filepath.Join(*root, ShowsDir), 0o755)
	doc := loadUsers(*state)
	list := doc.Members
	for _, sh := range doc.Shares {
		if validShare(sh.Name) && sh.Path == "" {
			mk(filepath.Join(*root, "Shared", sh.Name), 0o755)
		}
	}
	reloaded := false
	want := map[string]bool{}
	for _, m := range list {
		if !regexp.MustCompile(`^[a-z0-9-]{1,24}$`).MatchString(m.ID) || m.Port < firstPort || m.Port > 65535 {
			log.Printf("[users] skipping a bad entry %q", m.ID)
			continue
		}
		want[m.ID] = true
		mk(filepath.Join(*root, usersDir, m.ID), 0o755)
		mk(filepath.Join(*root, usersDir, m.ID, "Shared"), 0o755) // where their shared folders appear in their space
		// Their shared folders: a mount point for each they're in; empty ones they've left are tidied away.
		in := map[string]bool{}
		for _, sh := range doc.Shares {
			for _, id := range sh.Members {
				if id == m.ID && validShare(sh.Name) {
					in[sh.Name] = true
					mount := filepath.Join(*root, usersDir, m.ID, "Shared", sh.Name)
					if st, err := os.Stat(filepath.Join(*root, sh.Source())); err == nil && st.Mode().IsRegular() {
						// A shared file is plugged in over an empty file of its own.
						if f, err := os.OpenFile(mount, os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
							f.Close()
							_ = os.Chown(mount, uid, gid)
						}
					} else {
						mk(mount, 0o755)
					}
				}
			}
		}
		if old, err := os.ReadDir(filepath.Join(*root, usersDir, m.ID, "Shared")); err == nil {
			for _, e := range old {
				if in[e.Name()] {
					continue
				}
				// Only empty mount points: a folder with nothing in it, or a file of nothing.
				if info, err := e.Info(); err == nil && (e.IsDir() || (info.Mode().IsRegular() && info.Size() == 0)) {
					_ = os.Remove(filepath.Join(*root, usersDir, m.ID, "Shared", e.Name()))
				}
			}
		}
		// Where the media library appears in their space, with media access; tidied away without.
		for _, d := range []string{MoviesDir, ShowsDir} {
			if p := filepath.Join(*root, usersDir, m.ID, d); m.Media {
				mk(p, 0o755)
			} else {
				_ = os.Remove(p) // only if empty
			}
		}
		dropDir := filepath.Join(*units, "vault@"+m.ID+".service.d")
		drop := shareDropIn(*root, m, doc.Shares)
		dropChanged := false
		if have, _ := os.ReadFile(filepath.Join(dropDir, "shares.conf")); string(have) != drop {
			_ = os.MkdirAll(dropDir, 0o755)
			if err := WriteFileAtomic(filepath.Join(dropDir, "shares.conf"), []byte(drop), 0o644); err != nil {
				log.Printf("[users] %v", err)
				continue
			}
			dropChanged = true
			if !reloaded {
				systemctl("daemon-reload")
				reloaded = true
			}
		}
		dir := filepath.Join(*state, "users", m.ID)
		mk(dir, 0o700)
		// Their shared folders, for their Vault to show, and the film database key, so their library has posters too.
		access, want := AccessFile(dir), MemberAccess{Media: m.Media, Home: m.Home, Downloads: m.Media && addonsOf(*state).Downloads}
		if have, ok := access.Load(); !ok || have != want {
			if err := WriteJSONFile(access.Path, want, access.Perm); err != nil {
				log.Printf("[users] %v", err)
			}
			_ = os.Chown(access.Path, uid, gid)
		}
		if b, err := json.Marshal(memberShares(m.ID, doc)); err == nil {
			if have, _ := os.ReadFile(filepath.Join(dir, "shares.json")); string(have) != string(b) {
				_ = WriteFileAtomic(filepath.Join(dir, "shares.json"), b, 0o600)
				_ = os.Chown(filepath.Join(dir, "shares.json"), uid, gid)
			}
		}
		if b, err := os.ReadFile(filepath.Join(*state, "tmdb.json")); err == nil {
			_ = WriteFileAtomic(filepath.Join(dir, "tmdb.json"), b, 0o600)
			_ = os.Chown(filepath.Join(dir, "tmdb.json"), uid, gid)
		} else {
			_ = os.Remove(filepath.Join(dir, "tmdb.json")) // the owner removed the key
		}
		env := fmt.Sprintf("VAULT_LOGIN=%s\nVAULT_NAME=\"%s\"\nVAULT_PORT=%d\nVAULT_QUOTA=%d\n", m.Login, m.Name, m.Port, m.Quota)
		envPath := filepath.Join(dir, "env")
		old, _ := os.ReadFile(envPath)
		if string(old) != env || dropChanged {
			if err := WriteFileAtomic(envPath, []byte(env), 0o644); err != nil {
				log.Printf("[users] %v", err)
				continue
			}
			systemctl("enable", "vault@"+m.ID+".service")
			systemctl("restart", "vault@"+m.ID+".service")
		} else {
			systemctl("start", "vault@"+m.ID+".service")
		}
	}
	// Stop the Vaults of people who were removed.
	entries, _ := os.ReadDir(filepath.Join(*state, "users"))
	var gone []string
	for _, e := range entries {
		if e.IsDir() && !want[e.Name()] {
			gone = append(gone, e.Name())
		}
	}
	sort.Strings(gone)
	for _, id := range gone {
		if _, err := os.Stat(filepath.Join(*state, "users", id, "env")); err != nil {
			continue
		}
		systemctl("disable", "--now", "vault@"+id+".service")
		_ = os.Remove(filepath.Join(*state, "users", id, "env"))
		_ = os.RemoveAll(filepath.Join(*units, "vault@"+id+".service.d"))
	}
}

func systemctl(args ...string) {
	if err := Systemctl(args...); err != nil {
		log.Printf("[systemctl] %v", err)
	}
}

/* Info */

func (s *server) handleInfo(w http.ResponseWriter, r *http.Request) error {
	p, err := s.safePath(r.URL.Query().Get("path"))
	if err != nil || p == "." {
		return errBadPath
	}
	info, err := s.root.Lstat(p)
	if err != nil {
		return err
	}
	e, ok := s.entryFor(path.Dir(p), info)
	if !ok {
		return errBadPath
	}
	e.Star = s.stars.has(p)
	out := map[string]any{"entry": e}
	if e.Dir {
		out["access"] = s.accessFor(p)
		files, dirs, size := 0, 0, int64(0)
		_ = fs.WalkDir(s.root.FS(), p, func(cur string, d fs.DirEntry, err error) error {
			if err != nil || r.Context().Err() != nil {
				return fs.SkipDir
			}
			if cur == p {
				return nil
			}
			if !VisibleName(d.Name()) {
				if d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				dirs++
			} else if d.Type().IsRegular() {
				files++
				if fi, err := d.Info(); err == nil {
					size += fi.Size()
				}
			}
			return nil
		})
		out["files"], out["folders"], out["bytes"] = files, dirs, size
	} else {
		m := s.meta.Get(p, e.Size, e.MTime)
		out["meta"] = map[string]any{"taken": m.Taken, "w": m.W, "h": m.H, "make": m.Make, "model": m.Model, "gps": m.GPS, "lat": m.Lat, "lon": m.Lon}
	}
	WriteJSON(w, out)
	return nil
}

// This part (install) is V-alt's install profile: where it keeps things on the Pi and the ports its parts use. The
// values are in profile.env, which deploy.sh, install.sh and the systemd units read too, so each lives in one place.
//
//go:embed profile.env
var profile string

// Values reads profile.env: KEY=value lines, # comments.
func Values() map[string]string {
	v := map[string]string{}
	for _, line := range strings.Split(profile, "\n") {
		if k, val, ok := strings.Cut(strings.TrimSpace(line), "="); ok && !strings.HasPrefix(k, "#") {
			v[k] = val
		}
	}
	return v
}

var p = Values()

var (
	State         = p["STATE"]          // V-alt's settings and what its parts share
	HomeState     = p["HOME_STATE"]     // the house's (lights, AC, remotes)
	LinksState    = p["LINKS_STATE"]    // how often each share link was opened
	Root          = p["ROOT"]           // where the drive is mounted
	AppAddr       = p["APP_ADDR"]       // V-alt, behind Tailscale
	LinksAddr     = p["LINKS_ADDR"]     // share links, behind Tailscale Funnel
	LinksPort     = p["LINKS_PORT"]     // the public port Funnel serves them on
	HomeAddr      = p["HOME_ADDR"]      // the house
	DownloadsAddr = p["DOWNLOADS_ADDR"] // the Downloads add-on
	MacAddr       = p["MAC_ADDR"]       // the Mac helper's port

	Units          = p["UNITS"]           // systemd's units: each person's V-alt, the network drives' mounts
	NetCreds       = p["NET_CREDS"]       // each network drive's sign-in, for root only
	TailscaleCerts = p["TAILSCALE_CERTS"] // the HTTPS certificate Tailscale keeps for the NAS
)

// Set when a release is built (-ldflags "-X main.Version=v1.2.3 -X main.Repo=owner/name"): which
// V-alt this is, and the GitHub repository its updates come from. A build from source says "dev".
var (
	Version = "dev"
	Repo    = "Pranshur/v-alt"
)

// This part (statefile) names the files in V-alt's state folder (/var/lib/vault) that more than one program reads: the
// owner's V-alt, each person's V-alt, `vault users` (run as root), the nightly backup, and the Downloads add-on. Each
// is typed once here, as a Doc: read with Load, changed with Update under a lock all of them respect. A file only
// one program reads stays beside that program.
// Users is users.json, in the owner's state folder: the people on this NAS, the folders shared with them, and those
// removed lately. The owner's V-alt writes it; `vault users` reads it to set up each person's V-alt; the backup
// reads who's left out of it.
type Users struct {
	Members []Member  `json:"members"`
	Shares  []Share   `json:"shares"`
	Removed []Removed `json:"removed,omitempty"`
}

func UsersFile(dir string) Doc[Users] {
	return Doc[Users]{Path: filepath.Join(dir, "users.json"), Perm: 0o644}
}

// Member is someone the owner added. Each has their own V-alt, on their own port, and their own space on the drive.
// watchingStamp is the file, in each V-alt's state folder, whose time says it was sending a film a moment ago.
const watchingStamp = "watching"

// heavyLane is the file, in the owner's state folder, whose lock is the Pi's one heavy job at a time.
const heavyLane = "heavy.lock"

// stampOf notes, in this V-alt's own state folder (the only place a person's V-alt may write), that it's sending a film.
func stampOf(state string) func() {
	return func() { _ = os.WriteFile(filepath.Join(state, watchingStamp), nil, 0o644) }
}

// othersWatching says another V-alt on the Pi sent a film a moment ago: every V-alt reads all the stamps, from the
// owner's state folder down.
func othersWatching(state string, member bool) func() bool {
	base := state
	if member {
		base = filepath.Dir(filepath.Dir(state)) // <owner state>/users/<id>
	}
	mine := filepath.Join(state, watchingStamp)
	return func() bool {
		stamps, _ := filepath.Glob(filepath.Join(base, "users", "*", watchingStamp))
		for _, f := range append(stamps, filepath.Join(base, watchingStamp)) {
			if f == mine {
				continue
			}
			if st, err := os.Stat(f); err == nil && time.Since(st.ModTime()) < watchingFor {
				return true
			}
		}
		return false
	}
}

type Member struct {
	ID    string `json:"id"`
	Login string `json:"login"`
	Name  string `json:"name"`
	Port  int    `json:"port"`
	Quota int64  `json:"quota"` // bytes; 0 for no limit
	Added int64  `json:"added"`
	Media bool   `json:"media,omitempty"` // can watch the film and series library, and add to it
	Home  bool   `json:"home,omitempty"`  // can use the house's lights, AC and remotes
	// NoBackup leaves their space out of the nightly backup (it's in by default).
	NoBackup bool `json:"noBackup,omitempty"`
}

// Owner is the NAS owner, as someone a person shares with.
const Owner = "owner"

// Share is a folder shared with people.
type Share struct {
	Name    string   `json:"name"`
	Owner   string   `json:"owner,omitempty"`   // who shares it: a person's id, or empty for the NAS owner
	Members []string `json:"members"`           // their ids; Owner for the NAS owner, in a person's share
	Editors []string `json:"editors,omitempty"` // those of them who can change it; the rest only open it
	Path    string   `json:"path,omitempty"`    // what's shared; empty for a new Shared/<name> of the owner's
}

// Source is the folder on the drive a share shows.
func (sh Share) Source() string {
	if sh.Path != "" {
		return sh.Path
	}
	return "Shared/" + sh.Name
}

// Editor says whether someone can change what's in the share.
func (sh Share) Editor(id string) bool { return slices.Contains(sh.Editors, id) }

// By is who shares it: a person's id, or Owner.
func (sh Share) By() string {
	if sh.Owner == "" {
		return Owner
	}
	return sh.Owner
}

// Removed is someone removed: their space is kept, in .nas_users/Removed, for 30 days in case they're wanted back,
// then deleted.
type Removed struct {
	Member
	Folder    string `json:"folder"` // their space, now in the removed folder
	RemovedAt int64  `json:"removedAt"`
	Warned    bool   `json:"warned,omitempty"` // the owner was told it's about to go
}

// MemberAccess is access.json, in a person's state folder: what the owner gave them. `vault users` writes it; their V-alt
// reads it.
type MemberAccess struct {
	Media     bool `json:"media"`
	Home      bool `json:"home"`
	Downloads bool `json:"downloads"`
}

func AccessFile(dir string) Doc[MemberAccess] {
	return Doc[MemberAccess]{Path: filepath.Join(dir, "access.json"), Perm: 0o600}
}

// Search is search.json: where the Torznab search service (Jackett) listens, and its key. Written by hand when it's
// installed (vault-downloads/README.md); the add-on searches with it; V-alt says whether it's set up.
type Search struct {
	URL string `json:"url"`
	Key string `json:"key"`
}

func SearchFile(dir string) Doc[Search] {
	return Doc[Search]{Path: filepath.Join(dir, "search.json"), Perm: 0o600}
}

// Torrents is torrents.json: how to reach Transmission's control port. Written by hand when it's installed
// (vault-downloads/README.md); the add-on downloads with it; V-alt says whether it's set up.
type Torrents struct {
	URL  string `json:"url"`
	User string `json:"user"`
	Pass string `json:"pass"`
}

func TorrentsFile(dir string) Doc[Torrents] {
	return Doc[Torrents]{Path: filepath.Join(dir, "torrents.json"), Perm: 0o600}
}

// Doc is one JSON file in the state folder holding a T, shared by V-alt's processes: V-alt itself, each person's
// V-alt, the health check and the other root-side jobs. Update changes it under a lock that all of them respect,
// so two changing it at once never lose each other's change.
type Doc[T any] struct {
	Path string
	Perm os.FileMode
}

// Load reads the file, and says whether there was one to read.
func (d Doc[T]) Load() (T, bool) {
	var v T
	return v, ReadJSONFile(d.Path, &v)
}

// Update reads the file (or starts from T's zero value), lets change alter it, and writes it back all at once,
// holding the lock throughout. If change returns an error, nothing is written.
func (d Doc[T]) Update(change func(*T) error) error {
	unlock := d.Lock()
	defer unlock()
	v, _ := d.Load()
	if err := change(&v); err != nil {
		return err
	}
	return WriteJSONFile(d.Path, v, d.Perm)
}

// Lock holds the file's lock until the returned func is called, for changes Update can't make (taking the file
// away to work on it, say). Locking is best effort: with no lock file it carries on unlocked.
func (d Doc[T]) Lock() (unlock func()) {
	// Opened to read only, so the lock works whichever user made the lock file.
	f, err := os.OpenFile(filepath.Join(filepath.Dir(d.Path), "."+filepath.Base(d.Path)+".lock"), os.O_RDONLY|os.O_CREATE, 0o644)
	if err != nil {
		return func() {}
	}
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX) != nil {
		f.Close()
		return func() {}
	}
	return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }
}

// Take reads the file and removes it, under the lock: whatever is added afterwards waits for the next Take.
func (d Doc[T]) Take() (T, bool, error) {
	unlock := d.Lock()
	defer unlock()
	var v T
	b, err := os.ReadFile(d.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return v, false, nil
	} else if err != nil {
		return v, false, err
	}
	if err := os.Remove(d.Path); err != nil {
		return v, false, err
	}
	return v, true, json.Unmarshal(b, &v)
}

// Job is work the NAS does in the background while someone waits for it (GLOSSARY.md: Job). One runs at a time,
// known by a key the asker holds (a path, or an id it was given). Its state is "working", "done" or "failed", or ""
// to an asker whose job it doesn't know, so nobody waits forever.
type Job struct {
	mu     sync.Mutex
	key    string
	state  string
	done   float64
	total  float64
	err    string
	result map[string]any
}

// JobProgress is how the work says how far it got: done of total (total 0 when done is a fraction).
type JobProgress func(done, total float64)

// Start runs work in the background under key, with result known from the start (nil for none). If a job is under
// way it starts nothing, and says whether that job is this one (same key). The work stops when ctx ends; what it
// returns is added to the result.
func (j *Job) Start(ctx context.Context, key string, result map[string]any, work func(context.Context, JobProgress) (map[string]any, error)) (started, same bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.state == "working" {
		return false, j.key == key
	}
	if result == nil {
		result = map[string]any{}
	}
	j.key, j.state, j.done, j.total, j.err, j.result = key, "working", 0, 0, "", result
	go func() {
		more, err := work(ctx, func(done, total float64) {
			j.mu.Lock()
			j.done, j.total = done, total
			j.mu.Unlock()
		})
		j.mu.Lock()
		defer j.mu.Unlock()
		for k, v := range more {
			j.result[k] = v
		}
		if err != nil {
			j.state, j.err = "failed", err.Error()
			return
		}
		j.state = "done"
		if j.total == 0 {
			j.done = 1
		} else {
			j.done = j.total
		}
	}()
	return true, false
}

// Status is the job's state for whoever holds key: {"state": ""} when that isn't the job it has.
func (j *Job) Status(key string) map[string]any {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.key != key || j.state == "" {
		return map[string]any{"state": ""}
	}
	out := map[string]any{"state": j.state, "done": j.done, "total": j.total, "error": j.err}
	for k, v := range j.result {
		out[k] = v
	}
	return out
}

// Cap empties a cache that has reached max entries before one more is added, so a V-alt that runs for months doesn't
// grow with every file it has ever looked at (the Pi has 1 GB). What's still wanted is worked out again.
func Cap[K comparable, V any](cache map[K]V, max int) {
	if len(cache) >= max {
		clear(cache)
	}
}

// HTTPError is an answer for the person asking: the status, and words they can act on.
type HTTPError struct {
	Code int
	Msg  string
}

func (e HTTPError) Error() string { return e.Msg }

// WriteJSONStatus answers with v as JSON, never cached.
func WriteJSONStatus(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// WriteJSON answers OK with v as JSON.
func WriteJSON(w http.ResponseWriter, v any) { WriteJSONStatus(w, http.StatusOK, v) }

// MaxJSONBody is the most a JSON request may send. Bigger bodies (a batch of paths) say so where they're read.
const MaxJSONBody = 64 << 10

// ReadJSON reads a request's JSON body into v, at most MaxJSONBody of it; an HTTPError the asker can read if it
// can't be.
func ReadJSON(r *http.Request, v any) error {
	return ReadJSONUpTo(r, v, MaxJSONBody)
}

// ReadJSONUpTo is ReadJSON with its own limit.
func ReadJSONUpTo(r *http.Request, v any, limit int64) error {
	if err := json.NewDecoder(io.LimitReader(r.Body, limit)).Decode(v); err != nil {
		return HTTPError{Code: http.StatusBadRequest, Msg: "That request wasn't understood."}
	}
	return nil
}

// HumanBytes is a size as people read it: 4.2 GB.
func HumanBytes(n int64) string {
	units := []string{"B", "KB", "MB", "GB", "TB"}
	f := float64(n)
	i := 0
	for f >= 1000 && i < len(units)-1 {
		f /= 1000
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%d B", n)
	}
	return fmt.Sprintf("%.1f %s", f, units[i])
}

// Tail is the last n bytes of s, for logs.
func Tail(s string, n int) string {
	if len(s) > n {
		return s[len(s)-n:]
	}
	return s
}

// ScanLinesOrCR splits rsync's output at either end of line: its progress line is redrawn with carriage returns.
func ScanLinesOrCR(data []byte, atEOF bool) (int, []byte, error) {
	if i := bytes.IndexAny(data, "\r\n"); i >= 0 {
		return i + 1, data[:i], nil
	}
	if atEOF && len(data) > 0 {
		return len(data), data, nil
	}
	return 0, nil, nil
}

// ShellQuote quotes s for a shell command line.
func ShellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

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
		if !VisibleName(part) && !(i == 0 && Dirs[part] != "") {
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

// This part (helpers) holds the small utilities Vault's server and its services share: files, IDs, text and JSON
// replies.
// WriteFileAtomic replaces a file all at once: written beside it, synced, then renamed over it, so a power cut
// leaves the old file or the new one, never half of one.
func WriteFileAtomic(p string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(p), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(data); err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), mode); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), p)
}

// ReadJSONFile reads a JSON file into v, and says whether there was one to read.
func ReadJSONFile(path string, v any) bool {
	b, err := os.ReadFile(path)
	return err == nil && json.Unmarshal(b, v) == nil
}

// WriteJSONFile writes v to a file as JSON, all at once.
func WriteJSONFile(path string, v any, perm os.FileMode) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return WriteFileAtomic(path, b, perm)
}

// RandomID is a new random 16-character hex ID.
func RandomID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// InternalDir is V-alt's own folder at the top of the drive: previews, caches and what's on the way to the Trash.
const InternalDir = ".vault"

// Kinds are what each file extension holds, for showing and previewing it.
var Kinds = map[string]string{
	".jpg": "image", ".jpeg": "image", ".png": "image", ".gif": "image", ".webp": "image", ".bmp": "image", ".heic": "image",
	".mp4": "video", ".m4v": "video", ".mov": "video", ".webm": "video", ".mkv": "video", ".avi": "video",
	".mp3": "audio", ".m4a": "audio", ".aac": "audio", ".ogg": "audio", ".opus": "audio", ".wav": "audio", ".flac": "audio",
	".pdf": "pdf",
	".txt": "text", ".md": "text", ".markdown": "text", ".json": "text", ".csv": "text", ".tsv": "text", ".log": "text",
	".xml": "text", ".yml": "text", ".yaml": "text", ".ini": "text", ".conf": "text", ".cfg": "text", ".toml": "text",
	".srt": "text", ".vtt": "text", ".sql": "text", ".sh": "text", ".py": "text", ".js": "text", ".ts": "text", ".jsx": "text",
	".tsx": "text", ".go": "text", ".java": "text", ".kt": "text", ".c": "text", ".h": "text", ".cpp": "text", ".rs": "text",
	".css": "text", ".html": "text", ".htm": "text", ".dart": "text", ".swift": "text", ".rb": "text", ".php": "text",
}

// Only these open in the browser, in V-alt and through share links alike. Everything else, including HTML and SVG,
// is always a download.
var InlineTypes = map[string]string{
	".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".png": "image/png", ".gif": "image/gif", ".webp": "image/webp", ".bmp": "image/bmp", ".avif": "image/avif",
	".pdf": "application/pdf",
	".mp4": "video/mp4", ".m4v": "video/mp4", ".mov": "video/mp4", ".webm": "video/webm",
	".mp3": "audio/mpeg", ".m4a": "audio/mp4", ".aac": "audio/aac", ".ogg": "audio/ogg", ".opus": "audio/ogg", ".wav": "audio/wav", ".flac": "audio/flac",
}

// KindOf says what a file holds by its name: image, video, audio, pdf, text, or file.
func KindOf(name string) string {
	if k, ok := Kinds[strings.ToLower(path.Ext(name))]; ok {
		return k
	}
	return "file"
}

// TmpDir holds what's being written, ThumbDir the previews: both inside InternalDir.
const (
	TmpDir   = InternalDir + "/tmp"
	ThumbDir = InternalDir + "/thumbs"
)

// IsMounted tells a mounted drive from the empty folder underneath it, so nothing is ever saved to the SD card by mistake.
// On Linux it reads the kernel's list of mounts, which never touches the drive, so a drive that has stopped answering
// can't leave it waiting; elsewhere it compares the folder with the one above it.
func IsMounted(p string) bool {
	if b, err := os.ReadFile("/proc/self/mountinfo"); err == nil {
		return mountedIn(string(b), filepath.Clean(p))
	}
	var a, b syscall.Stat_t
	if syscall.Stat(p, &a) != nil || syscall.Stat(path.Dir(p), &b) != nil {
		return false
	}
	return a.Dev != b.Dev
}

// SpaceOf is a person's own folder on the drive.
func SpaceOf(id string) string { return UsersDir + "/" + id }

// UsersDir holds everyone's own folders, hidden at the top of the drive.
const UsersDir = ".nas_users"

// mountedIn says whether mountinfo (the kernel's list of mounts) has something mounted at p.
func mountedIn(mountinfo, p string) bool {
	for _, line := range strings.Split(mountinfo, "\n") {
		// "36 35 98:0 /mnt1 /mnt/parent rw,noatime master:1 - ext3 /dev/root rw": the fifth field is where it's
		// mounted, with spaces and the like written as octal escapes.
		if f := strings.Fields(line); len(f) > 4 && unescapeMount(f[4]) == p {
			return true
		}
	}
	return false
}

func unescapeMount(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// OpenRead and OpenFile open files inside a root. On 32-bit Linux, os.Root opens files without O_LARGEFILE, unlike os.Open, so anything
// over 2 GB fails with "value too large for defined data type". Every open inside the
// root goes through these two, which add the flag where it exists.
func OpenRead(r *os.Root, name string) (*os.File, error) {
	return r.OpenFile(name, os.O_RDONLY|oLargeFile, 0)
}

func OpenFile(r *os.Root, name string, flag int, perm os.FileMode) (*os.File, error) {
	return r.OpenFile(name, flag|oLargeFile, perm)
}

// oLargeFile is Linux's O_LARGEFILE on the 32-bit processors that need it (syscall only names it when built for one),
// and nothing elsewhere.
var oLargeFile = map[string]int{"linux/arm": 0x20000, "linux/386": 0x8000, "linux/mips": 0x2000, "linux/mipsle": 0x2000}[runtime.GOOS+"/"+runtime.GOARCH]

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
	ServeCast                // to a TV: the film as video, readable by its player wherever that is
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
	case ServeCast:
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

// This part (lang) reads languages as files and tracks name them ("en", "eng", "English") and says them one way: a
// two-letter code and an English name.
// Default is the languages wanted when the owner hasn't chosen: subtitles and sound in English first.
var Default = []string{"en"}

// Of reads a token (a file-name part, or a track's language tag) as a language: its code and name.
func Of(token string) (code, name string, ok bool) {
	l, ok := names[strings.ToLower(strings.TrimSpace(token))]
	return l[0], l[1], ok
}

// Is says whether a token names the language with this code.
func Is(token, code string) bool {
	c, _, ok := Of(token)
	return ok && c == code
}

// Words are the ways a language is written in a track's name, lower case: its codes and its name ("en", "eng",
// "english"), for a player that only has names to go by.
func Words(code string) []string {
	out := []string{code}
	if c := Code3(code); c != "" {
		out = append(out, c)
	}
	if _, name, ok := Of(code); ok {
		out = append(out, strings.ToLower(name))
	}
	return out
}

// Code3 is the three-letter code players expect in a track's language tag (ISO 639-2), for a two-letter one. Where
// a language has two (fre and fra), it's the one players most often write.
func Code3(code string) string {
	if c, ok := code3[code]; ok {
		return c
	}
	for token, l := range names {
		if len(token) == 3 && l[0] == code {
			return token
		}
	}
	return ""
}

var code3 = map[string]string{"fr": "fre", "de": "ger", "zh": "chi", "nl": "dut", "no": "nor"}

var names = map[string][2]string{ // a name's token: code, name
	"en": {"en", "English"}, "eng": {"en", "English"}, "english": {"en", "English"},
	"hi": {"hi", "Hindi"}, "hin": {"hi", "Hindi"}, "hindi": {"hi", "Hindi"},
	"es": {"es", "Spanish"}, "spa": {"es", "Spanish"}, "spanish": {"es", "Spanish"},
	"fr": {"fr", "French"}, "fre": {"fr", "French"}, "fra": {"fr", "French"}, "french": {"fr", "French"},
	"de": {"de", "German"}, "ger": {"de", "German"}, "deu": {"de", "German"}, "german": {"de", "German"},
	"it": {"it", "Italian"}, "ita": {"it", "Italian"}, "italian": {"it", "Italian"},
	"pt": {"pt", "Portuguese"}, "por": {"pt", "Portuguese"}, "portuguese": {"pt", "Portuguese"},
	"ja": {"ja", "Japanese"}, "jpn": {"ja", "Japanese"}, "japanese": {"ja", "Japanese"},
	"ko": {"ko", "Korean"}, "kor": {"ko", "Korean"}, "korean": {"ko", "Korean"},
	"zh": {"zh", "Chinese"}, "chi": {"zh", "Chinese"}, "zho": {"zh", "Chinese"}, "chinese": {"zh", "Chinese"}, "mandarin": {"zh", "Chinese"},
	"ar": {"ar", "Arabic"}, "ara": {"ar", "Arabic"}, "arabic": {"ar", "Arabic"},
	"ru": {"ru", "Russian"}, "rus": {"ru", "Russian"}, "russian": {"ru", "Russian"},
	"ta": {"ta", "Tamil"}, "tam": {"ta", "Tamil"}, "tamil": {"ta", "Tamil"},
	"te": {"te", "Telugu"}, "tel": {"te", "Telugu"}, "telugu": {"te", "Telugu"},
	"ml": {"ml", "Malayalam"}, "mal": {"ml", "Malayalam"}, "malayalam": {"ml", "Malayalam"},
	"kn": {"kn", "Kannada"}, "kan": {"kn", "Kannada"}, "kannada": {"kn", "Kannada"},
	"nl": {"nl", "Dutch"}, "dut": {"nl", "Dutch"}, "nld": {"nl", "Dutch"}, "dutch": {"nl", "Dutch"},
	"sv": {"sv", "Swedish"}, "swe": {"sv", "Swedish"}, "swedish": {"sv", "Swedish"},
	"no": {"no", "Norwegian"}, "nor": {"no", "Norwegian"}, "nob": {"no", "Norwegian"}, "norwegian": {"no", "Norwegian"},
	"da": {"da", "Danish"}, "dan": {"da", "Danish"}, "danish": {"da", "Danish"},
	"fi": {"fi", "Finnish"}, "fin": {"fi", "Finnish"}, "finnish": {"fi", "Finnish"},
	"pl": {"pl", "Polish"}, "pol": {"pl", "Polish"}, "polish": {"pl", "Polish"},
	"tr": {"tr", "Turkish"}, "tur": {"tr", "Turkish"}, "turkish": {"tr", "Turkish"},
	"he": {"he", "Hebrew"}, "heb": {"he", "Hebrew"}, "hebrew": {"he", "Hebrew"},
	"el": {"el", "Greek"}, "gre": {"el", "Greek"}, "ell": {"el", "Greek"}, "greek": {"el", "Greek"},
	"hu": {"hu", "Hungarian"}, "hun": {"hu", "Hungarian"}, "hungarian": {"hu", "Hungarian"},
	"cs": {"cs", "Czech"}, "cze": {"cs", "Czech"}, "ces": {"cs", "Czech"}, "czech": {"cs", "Czech"},
	"ro": {"ro", "Romanian"}, "rum": {"ro", "Romanian"}, "ron": {"ro", "Romanian"}, "romanian": {"ro", "Romanian"},
	"th": {"th", "Thai"}, "tha": {"th", "Thai"}, "thai": {"th", "Thai"},
	"vi": {"vi", "Vietnamese"}, "vie": {"vi", "Vietnamese"}, "vietnamese": {"vi", "Vietnamese"},
	"id": {"id", "Indonesian"}, "ind": {"id", "Indonesian"}, "indonesian": {"id", "Indonesian"},
	"ms": {"ms", "Malay"}, "may": {"ms", "Malay"}, "msa": {"ms", "Malay"}, "malay": {"ms", "Malay"},
	"fil": {"fil", "Filipino"}, "filipino": {"fil", "Filipino"},
	"bn": {"bn", "Bengali"}, "ben": {"bn", "Bengali"}, "bengali": {"bn", "Bengali"},
	"mr": {"mr", "Marathi"}, "mar": {"mr", "Marathi"}, "marathi": {"mr", "Marathi"},
	"ur": {"ur", "Urdu"}, "urd": {"ur", "Urdu"}, "urdu": {"ur", "Urdu"},
}
