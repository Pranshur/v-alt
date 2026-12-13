package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"path"
	"path/filepath"
	"slices"
	"time"
	"vault/links"

	"vault/helpers"
	"vault/playable"
)

// Casting to a TV that can't reach the NAS itself (an old Chromecast, not on Tailscale): the film goes to it by a
// private share link, made for the cast, on the same public port as share links and nothing more; the phone is then
// only a remote. Such a TV plays an MP4 with H.264 picture and AAC or MP3 sound; a film that isn't one but has
// H.264 picture can be made one here, by copying its picture and sound into an MP4 (and its sound into AAC where
// needed), which takes minutes, not the hours re-encoding the picture would on the Pi.

const castLinkFor = 8 * time.Hour

// handleCastLink makes the link a TV plays a film from, with its subtitles, in the order the player lists them.
func (s *server) handleCastLink(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Path  string
		Track *int // a subtitle track inside the video to have ready for the TV
	}
	if err := helpers.ReadJSON(r, &req); err != nil {
		return err
	}
	p, err := s.libraryFile(req.Path)
	if err != nil {
		return err
	}
	st, err := s.root.Stat(p)
	if err != nil {
		return err
	}
	ok, fixable, why := playable.ForCast(s.formatFor(r.Context(), p, st).plays())
	if s.cfg.member && fixable {
		fixable, why = false, why+" Ask the owner to make it play on every device."
	}
	if !ok {
		out := map[string]any{"error": why, "prepare": fixable}
		if fixable {
			if pr, err := probe(r.Context(), filepath.Join(s.cfg.root, p)); err == nil {
				out["changes"] = playable.Changes(pr)
			}
		}
		helpers.WriteJSONStatus(w, http.StatusConflict, out)
		return nil
	}
	// A track inside the video the viewer has on: pulled out now if it hasn't been yet, so the TV can have it.
	if req.Track != nil {
		_, _ = s.insideVTT(r.Context(), p, *req.Track, false)
	}
	by := ownerID
	if me, ok := sharer(r); ok {
		by = me.ID
	}
	// The subtitles the phone is shown, with the files beside the film recorded on the link in this order, so the
	// TV is given exactly the one picked.
	subs := s.subsList(r.Context(), p)
	var files []string
	for _, x := range subs {
		if x.Stream == nil && x.Path != "" {
			files = append(files, x.Path)
		}
	}
	now := time.Now()
	l, err := makeLink(s.cfg.state, shareLink{Path: p, Name: path.Base(p), By: by, Created: now.Unix(),
		Expires: now.Add(castLinkFor).Unix(), Cast: true, Subs: files})
	// Kept with this V-alt's own links; the link server reads the TV links of the people let in too (theirs are the
	// owner's library, the same files).
	if err != nil {
		return err
	}
	base := s.linkURL(l.Token)
	// Each subtitle by where the link finds it: a file beside the film by its place on the link, a track inside by its
	// number. path and stream are the player's names for it.
	tracks := []map[string]any{}
	for _, x := range subs {
		t := map[string]any{"lang": x.Lang, "name": x.Label, "path": x.Path, "stream": x.Stream}
		if x.Stream != nil {
			t["url"] = fmt.Sprintf("%s/vtt/s/%d", base, *x.Stream)
		} else if i := slices.Index(files, x.Path); i >= 0 {
			t["url"] = fmt.Sprintf("%s/vtt/f/%d", base, i)
		} else {
			continue
		}
		tracks = append(tracks, t)
	}
	helpers.WriteJSON(w, map[string]any{"url": base + "/raw/" + links.EscapePath(path.Base(p)), "tracks": tracks, "expires": l.Expires})
	return nil
}

// handleCastReport keeps, in the log, how a cast went as the phone saw it: the TV taking the film, or the reason it
// gave for not playing it. The TV itself tells V-alt nothing, so this is how a failed cast can be looked into.
func (s *server) handleCastReport(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Path, Stage, TV, Detail string
		Code                    int
	}
	if err := helpers.ReadJSON(r, &req); err != nil {
		return err
	}
	who := "owner"
	if me, ok := sharer(r); ok {
		who = me.ID
	}
	clip := func(x string, n int) string {
		if len(x) > n {
			return x[:n]
		}
		return x
	}
	log.Printf("cast %s: %s on %q, code %d: %s (%s)", clip(req.Stage, 20), who, clip(req.TV, 60), req.Code, clip(req.Detail, 200), clip(path.Base(req.Path), 120))
	helpers.WriteJSON(w, map[string]any{"ok": true})
	return nil
}

func (s *server) handleCastPrepare(w http.ResponseWriter, r *http.Request) error {
	var req struct{ Path string }
	if err := helpers.ReadJSON(r, &req); err != nil {
		return err
	}
	p, err := s.libraryFile(req.Path)
	if err != nil {
		return err
	}
	st, err := s.root.Stat(p)
	if err != nil {
		return err
	}
	if ok, fixable, why := playable.ForCast(s.formatFor(r.Context(), p, st).plays()); ok || !fixable {
		return httpError{Code: http.StatusBadRequest, Msg: map[bool]string{true: "It plays on a Chromecast already.", false: why}[ok]}
	}
	// One at a time: asking again for the film under way just goes on waiting for it.
	if started, same := s.prep.Start(s.life, p, nil, func(ctx context.Context, progress helpers.JobProgress) (map[string]any, error) {
		return s.prepareForCast(ctx, p, progress)
	}); !started && !same {
		return httpError{Code: http.StatusConflict, Msg: "Another film is being prepared. Try again in a few minutes."}
	}
	helpers.WriteJSON(w, map[string]any{"ok": true})
	return nil
}

func (s *server) handleCastPrepareState(w http.ResponseWriter, r *http.Request) error {
	p, err := safePath(r.URL.Query().Get("path"))
	if err != nil {
		return err
	}
	helpers.WriteJSON(w, s.prep.Status(p))
	return nil
}

// prepareForCast gets a film ready for an older Chromecast, now, for whoever asked: the same repackaging as "play on
// every device", watched as it goes. Its result is the film's new path ("new").
func (s *server) prepareForCast(ctx context.Context, p string, progress helpers.JobProgress) (map[string]any, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Hour)
	defer cancel()
	fail := func(err error) (map[string]any, error) {
		log.Printf("preparing %s for casting: %v", p, err)
		return nil, err
	}
	release, ok := s.work.Take(ctx)
	if !ok {
		return fail(errors.New("The NAS was busy."))
	}
	defer release()
	// Wanted now: if the nightly job has this film in hand, it lets go (and tries the rest another night).
	stopNightlyFor(p)
	time.Sleep(2 * time.Second) // its ffmpeg ends and its half-written copy is cleared
	end := s.convStart(p)
	np, err := s.convert(ctx, p, convertOpts{progress: func(f float64) {
		progress(f, 0)
		s.convDone(f)
	}})
	end()
	if err != nil {
		return fail(err)
	}
	return map[string]any{"new": np}, nil
}
