package main

import "testing"

// Who may call what, read as a table: a change to the policy shows up here.
func TestRoutePolicy(t *testing.T) {
	media, home, plain := member{Media: true}, member{Home: true}, member{}
	for _, c := range []struct {
		m     member
		route string
		here  bool
	}{
		{media, "GET /api/torrent-search", true},
		{plain, "GET /api/torrent-search", false},
		{home, "POST /api/home/light", true},
		{media, "POST /api/home/light", false},
		{home, "POST /api/home/learn", false}, // setting the house up stays the owner's
		{plain, "GET /api/shares", true},
		{plain, "GET /app/vault.apk", true},
		{plain, "GET /api/list", false},         // their own files: their own V-alt
		{media, "POST /api/helpers/join", true}, // the film and series library comes with lending a phone to it
		{media, "PUT /api/helper/picture", true},
		{plain, "POST /api/helpers/join", false},
		{media, "POST /api/helpers/leave", false}, // taking a phone back is the owner's
	} {
		if memberAnswered(c.m, c.route) != c.here {
			t.Errorf("%+v %s: answered by the owner's V-alt = %v", c.m, c.route, !c.here)
		}
	}
	for p, want := range map[string]bool{"/api/torrents": true, "/api/health": true, "/api/cast/link": false, "/api/everywhere/status": false, "/api/list": false, "/api/helper/next": true, "/api/helpers": true} {
		if isOwnerOnly(p) != want {
			t.Errorf("owner only %s: want %v", p, want)
		}
	}
	if !isDownloadRoute("/api/torrent-search/get") || isDownloadRoute("/api/list") {
		t.Error("download routes")
	}
}
