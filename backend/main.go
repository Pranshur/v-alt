// Vault: a small private file and photo app for this NAS.
//
// There is no login. It listens on localhost only, and `tailscale serve` is the single way in: Tailscale proves which
// account is connecting and passes it in the Tailscale-User-Login header, and only the owner is accepted.
// Every file operation goes through os.Root, so a path can never leave the storage folder, even through a symlink.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"io/fs"
	"log"
	"mime"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	_ "time/tzdata" // every time zone and its old names, whatever the system has: a phone may send either
	"unicode"
	"unicode/utf8"
	"vault/statefile"
	"vault/workload"

	"vault/addon"
	"vault/helpers"
	"vault/home"
	"vault/install"
	"vault/media"
	"vault/nas"
	"vault/thumbs"
)

//go:embed web
var webFiles embed.FS

const (
	internalDir = helpers.InternalDir
	trashDir    = internalDir + "/trash"
	tmpDir      = helpers.TmpDir
	thumbDir    = helpers.ThumbDir
	freeMargin  = 1 << 30 // uploads never fill the last GB
	trashDays   = 30
	maxResults  = 200
)

// TMDB: search suggestions come straight from the film database to the phone, with their posters.
const appCSP = "default-src 'none'; script-src 'self' 'wasm-unsafe-eval' https://www.gstatic.com; style-src 'self'; img-src 'self' blob: https://image.tmdb.org; media-src 'self'; " +
	"font-src 'self'; connect-src 'self' https://api.themoviedb.org; manifest-src 'self'; worker-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

// serveFile sends a stored file (see helpers.ServeFile), saying "That isn't a file." for a folder.
func serveFile(w http.ResponseWriter, r *http.Request, root *os.Root, p string, a helpers.Access) error {
	if err := helpers.ServeFile(w, r, root, p, a); errors.Is(err, helpers.ErrNotFile) {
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
	thumbs *thumbs.Thumbnailer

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
	meta    *thumbs.MetaStore
	stars   *starStore

	people    members
	usage     usageCache
	downloads http.Handler // the Downloads add-on, beside Vault

	// work is the Pi's rules for long drive work: one job at a time, only while it's calm and nobody is watching.
	work *workload.Workload

	formatsMu   sync.Mutex
	formatsSave *time.Timer            // a write of the kept formats, coming
	formats     map[string]videoFormat // by path, size and date
	inside      sync.Map               // subtitle tracks inside each video, by path, size and date
	tvSeen      atomic.Int64           // when the TV last asked for anything to play (it asks while at Home)
	castTaken   atomic.Value           // the last film the TV took, by its request's id
	netState
	prep      helpers.Job     // a film being made ready for an old Chromecast, by its path
	restoring helpers.Job     // a copy coming back from the backup, by the id it was given
	life      context.Context // ends when V-alt stops: background work started for someone stops with it
}

// homeAddr is where vault home answers, on this machine.
var homeAddr = install.HomeAddr

type httpError = helpers.HTTPError

var errBadPath = httpError{Code: http.StatusBadRequest, Msg: "That path isn't allowed."}

// safePath cleans a path from a request (helpers.SafePath), as an error to answer with.
func safePath(p string) (string, error) {
	if clean, ok := helpers.SafePath(p); ok {
		return clean, nil
	}
	return "", errBadPath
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
	if n == "" || len(n) > 255 || !utf8.ValidString(n) || !helpers.VisibleName(n) || n != strings.TrimSpace(n) {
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
			if helpers.ReadJSONFile(filepath.Join(cfg.state, subsConfigFile), &subs) {
				_ = saveLanguages(cfg.state, subs.Languages)
			}
		}
	}
	s.work = workload.New(workload.Sensors{
		CPUTempC:   workload.CPUTempC,
		Load1:      workload.Load1,
		PowerShort: workload.PowerShort,
		DriveTempC: func() (int, bool) { return driveTempIn(cfg.state) },
		DriveAsleep: func() bool {
			h, _, _ := nas.LoadStatus(cfg.state)
			return h.Drive.Asleep
		},
		Previews: func() int64 {
			if s.thumbs == nil {
				return 0
			}
			return s.thumbs.Foreground.Load()
		},
		Night: workload.NightWindow,
	})
	if !cfg.member {
		addon.MakeToken(s.cfg.state) // made now, not part way through something else
	}
	s.people.path = statefile.UsersFile(cfg.state).Path
	s.gen.Store(1)
	if cfg.state != "" {
		if err := os.MkdirAll(cfg.state, 0o755); err != nil {
			return nil, err
		}
	}
	if cfg.requireMount && !helpers.IsMounted(cfg.root) {
		log.Printf("%s isn't mounted: running without storage", cfg.root)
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
	s.thumbs = thumbs.New(root)
	s.meta = thumbs.NewMetaStore(root)
	s.stars = loadStars(root)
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
				helpers.WriteJSONStatus(w, http.StatusServiceUnavailable, map[string]any{"error": "The drive isn't connected.", "offline": true})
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
	for route, fn := range s.helperRoutes() {
		api(route, s.overTailnet(fn))
	}
	api("GET /api/mylist", s.handleMyList)
	api("POST /api/mylist", s.handleMyListSet)
	api("POST /api/everywhere", s.handleEverywhereAsk)
	api("POST /api/everywhere/nightly", s.handleNightlySet)
	api("GET /api/subtitle.vtt", s.handleSubtitleVTT)
	api("GET /api/notifications", s.handleNotices)
	api("POST /api/notifications/read", s.handleNoticesRead)
	api("POST /api/notifications/clear", s.handleNoticesClear)
	api("POST /api/layout-report", s.handleLayoutReport)
	api("POST /api/cast", s.handleCast)
	api("GET /api/cast", s.handleCastPending)
	api("POST /api/cast/taken", s.handleCastTaken)
	api("GET /api/cast/status", s.handleCastStatus)
	// Looking after the NAS works with the drive nas.Ejected too: turning off, network drives, updates.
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
		helpers.WriteJSONStatus(w, http.StatusBadGateway, map[string]string{"error": "Home controls aren't running on the NAS right now."})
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
		// The Downloads add-on answers its own requests, once they've passed every check above.
		if !s.cfg.member && isDownloadRoute(r.URL.Path) {
			if !addonsOf(s.cfg.state).Downloads {
				helpers.WriteJSONStatus(w, http.StatusNotFound, map[string]string{"error": "The Downloads add-on is off. Turn it on in NAS → Services."})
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
	case errors.Is(err, thumbs.ErrNoPreview):
		helpers.WriteJSONStatus(w, http.StatusNotFound, map[string]string{"error": err.Error()})
	case errors.Is(err, context.Canceled):
		// The viewer scrolled away or closed the page.
	default:
		helpers.WriteError(w, r, err)
	}
}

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
			if s.cfg.member && media.Kind(it.Path) != "" {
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
			_, err = s.thumbs.Get(ctx, it.Path, st, thumbs.SizeSmall)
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
	if len(os.Args) > 1 && os.Args[1] == "health" {
		nas.RunHealth(os.Args[2:], nas.HealthHooks{SendPush: sendPush, SendOutbox: sendOutbox, FetchSubtitles: fetchSubtitles})
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "links" {
		runLinks(os.Args[2:])
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "home" {
		home.Run(os.Args[2:])
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "units" {
		nas.UnitsMain(os.Args[2:])
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "care" {
		nas.RunCare(os.Args[2:])
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "backup" {
		nas.RunBackup(os.Args[2:])
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "netdrives" {
		nas.RunNetDrives(os.Args[2:])
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "users" {
		runUsers(os.Args[2:])
		return
	}
	var cfg config
	flag.StringVar(&cfg.root, "root", install.Root, "storage folder")
	flag.StringVar(&cfg.addr, "addr", install.AppAddr, "listen address")
	flag.StringVar(&cfg.owner, "owner", "", "the only Tailscale login allowed in")
	flag.StringVar(&cfg.host, "host", "", "the only host name allowed")
	flag.StringVar(&cfg.state, "state", install.State, "folder for health data and phone alert keys, off the storage drive")
	flag.StringVar(&cfg.opens, "opens", install.LinksState, "where the link server counts how often each link was opened")
	flag.BoolVar(&cfg.requireMount, "require-mount", true, "refuse to store anything unless the storage folder is a mounted drive")
	flag.BoolVar(&cfg.dev, "dev", false, "development only: no identity check, loopback only")
	flag.BoolVar(&cfg.member, "member", false, "serve one person the owner let in (-owner is their login)")
	flag.StringVar(&cfg.name, "name", "", "that person's name")
	flag.Int64Var(&cfg.quota, "quota", 0, "their storage limit in bytes, 0 for none")
	flag.Parse()
	if cfg.dev {
		if !strings.HasPrefix(cfg.addr, "127.0.0.1:") {
			log.Fatal("-dev only runs on 127.0.0.1")
		}
	} else if cfg.owner == "" || cfg.host == "" {
		log.Fatal("-owner and -host are required")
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
			go s.serveMacHelper(ctx)
		}
	}
	if !cfg.member {
		go s.watchNotices(ctx)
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
					if helpers.IsMounted(cfg.root) != had {
						log.Printf("drive state changed: restarting")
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
	log.Printf("V-alt on %s", cfg.addr)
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
	if err := helpers.ReadJSON(r, &req); err != nil {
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
	log.Printf("layout: %q is wider than the screen (%d px): %q reaches %d px", clean(req.Page), req.Width, clean(req.Element), req.Right)
	helpers.WriteJSON(w, map[string]bool{"ok": true})
	return nil
}
