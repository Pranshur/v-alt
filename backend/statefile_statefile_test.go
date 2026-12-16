package main

import (
	"os"
	"path/filepath"
	"testing"
)

// The files as they are on NASes today read into their types: users.json (indented, as V-alt writes it),
// access.json (as `vault users` wrote it before, with its keys in another order) and the hand-written ones.
func TestFilesAsWritten(t *testing.T) {
	dir := t.TempDir()
	write := func(name, s string) { _ = os.WriteFile(filepath.Join(dir, name), []byte(s), 0o600) }
	write("users.json", `{
  "members": [{"id": "ana", "login": "ana@example.com", "name": "Ana", "port": 8090, "quota": 0, "added": 1, "media": true, "noBackup": true}],
  "shares": [{"name": "Trips", "members": ["ana"], "editors": ["ana"]}, {"name": "x", "owner": "ana", "members": ["owner"], "path": ".nas_users/ana/Films"}],
  "removed": [{"id": "bo", "login": "bo@example.com", "name": "Bo", "port": 8091, "quota": 0, "added": 1, "folder": "Removed/bo", "removedAt": 5}]
}`)
	write("access.json", `{"downloads":true,"home":false,"media":true}`)
	write("search.json", `{"url":"http://127.0.0.1:9117","key":"k"}`)
	write("torrents.json", `{"url":"http://127.0.0.1:9091/transmission/rpc","user":"u","pass":"p"}`)

	u, ok := UsersFile(dir).Load()
	if !ok || len(u.Members) != 1 || !u.Members[0].Media || !u.Members[0].NoBackup || u.Removed[0].ID != "bo" || u.Removed[0].Folder != "Removed/bo" {
		t.Fatalf("users: %+v", u)
	}
	if sh := u.Shares[0]; sh.Source() != "Shared/Trips" || sh.By() != Owner || !sh.Editor("ana") {
		t.Errorf("owner's share: %s %s", sh.Source(), sh.By())
	}
	if sh := u.Shares[1]; sh.Source() != ".nas_users/ana/Films" || sh.By() != "ana" || sh.Editor("owner") {
		t.Errorf("person's share: %s %s", sh.Source(), sh.By())
	}
	if a, _ := AccessFile(dir).Load(); a != (MemberAccess{Media: true, Downloads: true}) {
		t.Errorf("access: %+v", a)
	}
	if s, _ := SearchFile(dir).Load(); s.URL != "http://127.0.0.1:9117" || s.Key != "k" {
		t.Errorf("search: %+v", s)
	}
	if tr, _ := TorrentsFile(dir).Load(); tr.User != "u" || tr.Pass != "p" {
		t.Errorf("torrents: %+v", tr)
	}
}
