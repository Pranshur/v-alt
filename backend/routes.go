package main

import "strings"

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
	// Casting to a TV off the tailnet: the film by a link, and made ready for the TV if it must be.
	"POST /api/cast/link": true, "POST /api/cast/prepare": true, "GET /api/cast/prepare": true, "POST /api/cast/report": true,
}

// Someone with the film and series library lends their phones to convert it: joining, and a phone's own requests,
// answered by the owner's Vault.
var memberHelperRoutes = map[string]bool{
	"GET /api/helpers": true, "POST /api/helpers/join": true, "GET /api/helper/next": true, "GET /api/helper/file": true,
	"POST /api/helper/progress": true, "POST /api/helper/failed": true, "POST /api/helper/release": true, "PUT /api/helper/picture": true,
}

// Someone given the house can use what's set up in it: lights, the AC, remote buttons, and keeping a look they
// like. Setting things up, learning and schedules stay the owner's.
var memberHomeRoutes = map[string]bool{
	"GET /api/home": true, "POST /api/home/light": true, "POST /api/home/press": true, "POST /api/home/ac/set": true, "POST /api/home/saved": true,
}

// memberShareRoutes are answered by the owner's Vault for everyone: it alone knows every share.
var memberShareRoutes = map[string]bool{"GET /api/shares": true, "GET /api/shared-paths": true, "POST /api/shares/save": true, "POST /api/shares/remove": true,
	"GET /api/links": true, "POST /api/links": true, "POST /api/links/remove": true, "POST /api/links/change": true,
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
