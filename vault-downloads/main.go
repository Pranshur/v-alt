// vault-downloads is the Downloads add-on for Vault: finding films and series through a search service, and
// downloading them with a download client, both of which the owner installs, runs and sets up themselves. It ships
// no content and no sources. It runs beside Vault on the same machine, answering only there; Vault passes the
// add-on's requests through to it while the owner has it turned on, and is told here when the library changed.
package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"vault/addon"
	"vault/helpers"
	"vault/install"
	"vault/media"
)

type config struct {
	root  string // the drive, where downloads land
	state string // Vault's settings folder, shared with it
	addr  string // where this listens, on this machine only
	vault string // where Vault listens, to tell it the library changed
}

type server struct {
	cfg           config
	root          *os.Root
	torrentClient *torrentClient
	torrentsDone  int
}

func main() {
	var cfg config
	flag.StringVar(&cfg.root, "root", install.Root, "the drive")
	flag.StringVar(&cfg.state, "state", install.State, "V-alt's settings folder")
	flag.StringVar(&cfg.addr, "addr", install.DownloadsAddr, "where to listen, on this machine")
	flag.StringVar(&cfg.vault, "vault", install.AppAddr, "where V-alt listens")
	flag.Parse()
	root, err := os.OpenRoot(cfg.root)
	if err != nil {
		log.Fatal(err)
	}
	s := &server{cfg: cfg, root: root}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go s.tuneTorrents(ctx)
	go s.watchDownloads(ctx)
	srv := &http.Server{Addr: cfg.addr, Handler: s.routes(), ReadHeaderTimeout: 10 * time.Second}
	go func() { <-ctx.Done(); _ = srv.Shutdown(context.Background()) }()
	log.Printf("downloads add-on on %s", cfg.addr)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

func (s *server) routes() http.Handler {
	mux := http.NewServeMux()
	api := func(pattern string, fn func(http.ResponseWriter, *http.Request) error) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if err := fn(w, r); err != nil {
				writeError(w, r, err)
			}
		})
	}
	api("GET /api/torrents", s.handleTorrents)
	api("POST /api/torrents/add", s.handleTorrentAdd)
	api("POST /api/torrents/action", s.handleTorrentAction)
	api("GET /api/sites", s.handleSites)
	api("GET /api/sites/catalog", s.handleSiteCatalog)
	api("GET /api/sites/config", s.handleSiteConfig)
	api("POST /api/sites/add", s.handleSiteAdd)
	api("POST /api/sites/remove", s.handleSiteRemove)
	api("POST /api/sites/use", s.handleSiteUse)
	api("GET /api/torrent-search", s.handleTorrentSearch)
	api("POST /api/torrent-search/get", s.handleGet)
	// Vault, saying a person was removed: their downloads are forgotten.
	api("POST /internal/forget", func(w http.ResponseWriter, r *http.Request) error {
		if !addon.Verify(r, s.cfg.state) {
			return httpError{Code: http.StatusForbidden, Msg: "Forbidden"}
		}
		var gone []string
		if err := readJSON(r, &gone); err != nil {
			return err
		}
		s.forgetDownloads(gone)
		w.WriteHeader(http.StatusNoContent)
		return nil
	})
	return mux
}

// changed tells Vault the library changed (a download landed or was removed), so it looks again.
func (s *server) changed() { go s.tell("/internal/changed", nil) }

func (s *server) readJSONFile(name string, v any) bool {
	return helpers.ReadJSONFile(filepath.Join(s.cfg.state, name), v)
}

// ---- Requests and answers ----

type httpError = helpers.HTTPError

var errBadPath = httpError{Code: http.StatusBadRequest, Msg: "That path isn't allowed."}

func writeError(w http.ResponseWriter, r *http.Request, err error) { helpers.WriteError(w, r, err) }

// A notification for Vault to show, and to send to the owner's phone.
type notice = addon.Notice

// addNotices gives Vault notifications to keep and phone messages to send.
func (s *server) addNotices(items []notice, push []map[string]string) {
	s.tell("/internal/notices", map[string]any{"items": items, "push": push})
}

// tell sends Vault something, with the secret they share.
func (s *server) tell(path string, body any) {
	if err := addon.Tell(s.cfg.vault, s.cfg.state, path, body); err != nil {
		log.Printf("telling V-alt %s: %v", path, err)
	}
}

func readJSON(r *http.Request, v any) error { return helpers.ReadJSON(r, v) }

func under(p, dir string) bool { return helpers.Under(p, dir) }

// safePath checks a path from a request, as V-alt does (helpers.SafePath); here it must name something below the top.
func safePath(p string) (string, error) {
	if clean, ok := helpers.SafePath(p); ok && clean != "." {
		return clean, nil
	}
	return "", errBadPath
}

// on says whether the owner has the add-on turned on in Vault.
func on(state string) bool {
	var a struct{ Downloads bool }
	return helpers.ReadJSONFile(filepath.Join(state, "addons.json"), &a) && a.Downloads
}

// episodesIn says whether a download's videos are numbered as episodes.
func episodesIn(files []torrentFile) bool {
	for _, f := range files {
		if media.IsVideo(f.Name) && media.ReEpisode.MatchString(strings.NewReplacer("_", " ", ".", " ").Replace(path.Base(f.Name))) {
			return true
		}
	}
	return false
}

// mediaLink is where a film or series shows in the app: its tab of Media.
func mediaLink(kind string) string {
	if kind == "tv" {
		return "#/library/tv"
	}
	return "#/library/movies"
}
