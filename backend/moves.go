package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"vault/links"

	"vault/helpers"
)

/* Records that follow a file when it moves */

// Several records name things on the drive by their path: stars, where a film was left, and (the owner's) shares and
// share links. Every file operation that changes where something is says so here, with where each thing really went,
// so all of them stay in step:
//   - this V-alt's own records follow at once (moved);
//   - shares and links live with the owner, so a person's V-alt reports its moves in its answer ("moves"), and the
//     owner's follows them from there (followAnswer).

// A move: what was at From is now at To; To is "" when it's gone (trashed, or put in Private).
type move struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// moved keeps this V-alt's records in step with moves it made. Holds s.mu.
func (s *server) moved(ms []move) {
	if len(ms) == 0 {
		return
	}
	for _, m := range ms {
		if m.To == "" {
			s.stars.drop(m.From)
		} else {
			s.stars.rename(m.From, m.To)
		}
	}
	s.moveProgress(ms)
	s.moveRecords(ms)
	if !s.cfg.member {
		s.followShares(ms)
	}
}

// moveRecords keeps the per-film records in step: what's queued to play everywhere, what the Mac couldn't convert
// (so it isn't handed out again under a new name), and which subtitles are inside. A film that's gone keeps none.
func (s *server) moveRecords(ms []move) {
	if followMoves(s.queued(), ms) {
		s.changeQueue(func(m map[string]asked) { followMoves(m, ms) })
	}
	if skip := s.macSkipped(); followMoves(skip, ms) {
		_ = helpers.WriteJSONFile(filepath.Join(s.cfg.state, macSkipFile), skip, 0o644)
	}
	if records := s.loadMux(); followMoves(records, ms) {
		s.saveMux(records)
	}
}

// followMoves renames a record's keys (paths) as the moves say, dropping those whose file is gone; it says whether
// anything changed.
func followMoves[V any](m map[string]V, ms []move) bool {
	changed := false
	for _, mv := range ms {
		var hit []string
		for p := range m {
			if helpers.Under(p, mv.From) {
				hit = append(hit, p)
			}
		}
		for _, p := range hit {
			v := m[p]
			delete(m, p)
			if mv.To != "" {
				m[mv.To+strings.TrimPrefix(p, mv.From)] = v
			}
			changed = true
		}
	}
	return changed
}

// moveProgress keeps where films were left when they move. Something gone keeps its place, for if it's restored.
func (s *server) moveProgress(ms []move) {
	mediaMu.Lock()
	defer mediaMu.Unlock()
	pf := filepath.Join(s.cfg.state, progressFile)
	var list []progress
	if b, err := os.ReadFile(pf); err != nil || json.Unmarshal(b, &list) != nil {
		return
	}
	changed := false
	for _, m := range ms {
		for i := range list {
			if m.To != "" && helpers.Under(list[i].Path, m.From) {
				list[i].Path = m.To + strings.TrimPrefix(list[i].Path, m.From)
				changed = true
			}
		}
	}
	if changed {
		_ = helpers.WriteJSONFile(pf, list, 0o600)
	}
}

// followShares points the owner's shares and links at things' new places, and ends those of things gone; the
// Downloads add-on forgets downloads that are gone. Holds s.mu.
func (s *server) followShares(ms []move) {
	if gone := gonePaths(ms); len(gone) > 0 && addonsOf(s.cfg.state).Downloads {
		go s.tellAddon("/internal/forget", gone)
	}
	doc := loadUsers(s.cfg.state)
	sharesChanged := false
	for _, m := range ms {
		if m.To == "" {
			gone := func(p string) bool { return helpers.Under(p, m.From) }
			if kept := slices.DeleteFunc(doc.Shares, func(sh share) bool { return gone(sh.Source()) }); len(kept) != len(doc.Shares) {
				doc.Shares, sharesChanged = kept, true
			}
			continue
		}
		for i := range doc.Shares {
			if src := doc.Shares[i].Source(); helpers.Under(src, m.From) {
				doc.Shares[i].Path = m.To + strings.TrimPrefix(src, m.From)
				sharesChanged = true
			}
		}
	}
	if sharesChanged {
		_ = saveUsers(s.cfg.state, doc)
	}
	touched := func(l shareLink) bool {
		return slices.ContainsFunc(ms, func(m move) bool { return helpers.Under(l.Path, m.From) })
	}
	if slices.ContainsFunc(links.Load(s.cfg.state), touched) {
		_ = changeLinks(s.cfg.state, func(list []shareLink) ([]shareLink, error) { return followLinks(list, ms), nil })
	}
}

// followLinks points links at things' new places, and drops those of things gone.
func followLinks(list []shareLink, ms []move) []shareLink {
	for _, m := range ms {
		if m.To == "" {
			list = slices.DeleteFunc(list, func(l shareLink) bool { return helpers.Under(l.Path, m.From) })
			continue
		}
		for i := range list {
			if helpers.Under(list[i].Path, m.From) {
				list[i].Path = m.To + strings.TrimPrefix(list[i].Path, m.From)
				list[i].Name = path.Base(list[i].Path)
			}
		}
	}
	return list
}

// movesAnswer writes a file operation's answer with the moves it made, for the owner's V-alt to follow.
func movesAnswer(w http.ResponseWriter, answer map[string]any, ms []move) {
	if ms == nil {
		ms = []move{}
	}
	answer["moves"] = ms
	helpers.WriteJSON(w, answer)
}

// answerWriter keeps a copy of a (small) answer as it's sent, to read the moves in it.
type answerWriter struct {
	http.ResponseWriter
	code int
	body []byte
}

func (w *answerWriter) WriteHeader(code int) {
	w.code = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *answerWriter) Write(b []byte) (int, error) {
	if len(w.body) < 1<<20 {
		w.body = append(w.body, b...)
	}
	return w.ResponseWriter.Write(b)
}

func (w *answerWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// followAnswer runs a person's file operation on their own V-alt (run), with drive turning their paths into the
// drive's, and has the owner's shares and links follow the moves it answers with.
func (s *server) followAnswer(w http.ResponseWriter, r *http.Request, drive func(string) string, run func(http.ResponseWriter, *http.Request)) {
	aw := &answerWriter{ResponseWriter: w, code: http.StatusOK}
	run(aw, r)
	if aw.code != http.StatusOK {
		return
	}
	var answer struct{ Moves []move }
	if json.Unmarshal(aw.body, &answer) != nil || len(answer.Moves) == 0 {
		return
	}
	ms := make([]move, 0, len(answer.Moves))
	for _, m := range answer.Moves {
		from, err := safePath(m.From)
		if err != nil || from == "." {
			continue
		}
		to := ""
		if m.To != "" {
			if t, err := safePath(m.To); err == nil && t != "." {
				to = drive(t)
			} else {
				continue
			}
		}
		ms = append(ms, move{drive(from), to})
	}
	s.mu.Lock()
	s.followShares(ms)
	s.mu.Unlock()
}

func gonePaths(ms []move) []string {
	var out []string
	for _, m := range ms {
		if m.To == "" {
			out = append(out, m.From)
		}
	}
	return out
}
