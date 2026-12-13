package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"sync"
	"time"

	"vault/addon"
	"vault/helpers"
	"vault/nas"
)

// The notification trail: finished downloads, and alerts from the health check as they start and clear.
// Vault itself can't reach the internet (its service only talks to localhost), so anything that should also
// reach a phone goes into an outbox that the health check, which may go online, sends straight away.

const (
	noticesFile = "notifications.json"
	outboxFile  = "push-outbox"
	maxNotices  = 200
)

type notice = addon.Notice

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
	helpers.ReadJSONFile(filepath.Join(state, noticesFile), &ns)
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
	return helpers.WriteFileAtomic(filepath.Join(state, noticesFile), b, 0o600)
}

// outbox holds push messages for the health check, which may go online, to send. V-alt and each person's V-alt add
// to it; the health check's path unit notices and takes them.
func outbox(state string) helpers.Doc[[]map[string]string] {
	return helpers.Doc[[]map[string]string]{Path: filepath.Join(state, outboxFile), Perm: 0o600}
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
	if h, _, ok := nas.LoadStatus(s.cfg.state); ok {
		active, levels := map[string]string{}, map[string]string{}
		for _, a := range h.Alerts {
			active[a.Key], levels[a.Key] = a.Title, a.Level
			// New, and not just back after clearing a little while ago (a drive hovering around a line).
			if _, seen := ns.Alerts[a.Key]; !seen && now.Unix()-ns.Cleared[a.Key] >= nas.QuietAfterClear {
				add(notice{Kind: "alert", Level: a.Level, Title: a.Title, Body: a.Detail, Link: "#/nas"})
			}
		}
		for key, title := range ns.Alerts {
			if _, still := active[key]; !still {
				ns.Cleared[key] = now.Unix()
				changed = true
				// Only a serious one's going away is said; a warning that passes just leaves.
				if nas.AnnounceRecovery(ns.Levels[key]) {
					t, body := nas.Recovered(key, title)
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
	helpers.WriteJSON(w, map[string]any{"items": ns.Items, "unread": unread, "readUpTo": ns.ReadUpTo})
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
	helpers.WriteJSON(w, map[string]bool{"ok": true})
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
	helpers.WriteJSON(w, map[string]bool{"ok": true})
	return nil
}
