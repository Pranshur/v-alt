package main

import (
	"archive/zip"
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"vault/helpers"
)

const (
	owner = "owner@example.com"
	host  = "nas.example.ts.net"
)

func setup(t *testing.T) (*server, http.Handler, string) {
	t.Helper()
	base := t.TempDir()
	root := filepath.Join(base, "storage")
	if err := os.MkdirAll(filepath.Join(root, "Pictures"), 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(p, data string) {
		if err := os.WriteFile(filepath.Join(root, p), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("Pictures/a.txt", "hello")
	write("page.html", "<script>alert(1)</script>")
	write("drawing.svg", "<svg onload=alert(1)/>")
	if err := os.WriteFile(filepath.Join(base, "secret.txt"), []byte("outside"), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := newServer(config{root: root, owner: owner, host: host, state: filepath.Join(base, "state"), opens: filepath.Join(base, "vault-links")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.root.Close() })
	return s, s.routes(), root
}

func get(h http.Handler, target string, mutate ...func(*http.Request)) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", target, nil)
	r.Host = host
	r.Header.Set("Tailscale-User-Login", owner)
	for _, m := range mutate {
		m(r)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func post(h http.Handler, target, body string, mutate ...func(*http.Request)) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", target, strings.NewReader(body))
	r.Host = host
	r.Header.Set("Tailscale-User-Login", owner)
	r.Header.Set("Origin", "https://"+host)
	r.Header.Set("X-Vault", "1")
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	for _, m := range mutate {
		m(r)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestIdentityIsRequired(t *testing.T) {
	_, h, _ := setup(t)
	cases := map[string]func(*http.Request){
		"no identity":    func(r *http.Request) { r.Header.Del("Tailscale-User-Login") },
		"someone else":   func(r *http.Request) { r.Header.Set("Tailscale-User-Login", "other@example.com") },
		"empty identity": func(r *http.Request) { r.Header.Set("Tailscale-User-Login", "") },
		"wrong host":     func(r *http.Request) { r.Host = "evil.example" },
		"direct address": func(r *http.Request) { r.Host = "127.0.0.1:8081" },
	}
	for name, m := range cases {
		for _, target := range []string{"/", "/api/list", "/api/file?path=page.html"} {
			if w := get(h, target, m); w.Code != http.StatusForbidden {
				t.Errorf("%s %s: got %d", name, target, w.Code)
			}
		}
	}
	if w := get(h, "/api/list"); w.Code != 200 {
		t.Errorf("owner refused: %d", w.Code)
	}
}

func TestChangesNeedVaultsOwnPage(t *testing.T) {
	s, h, root := setup(t)
	_ = s
	cases := map[string]func(*http.Request){
		"other origin":  func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") },
		"no origin":     func(r *http.Request) { r.Header.Del("Origin") },
		"no header":     func(r *http.Request) { r.Header.Del("X-Vault") },
		"cross site":    func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") },
		"no identity":   func(r *http.Request) { r.Header.Del("Tailscale-User-Login") },
		"http origin":   func(r *http.Request) { r.Header.Set("Origin", "http://"+host) },
		"other subhost": func(r *http.Request) { r.Header.Set("Origin", "https://x."+host) },
	}
	for name, m := range cases {
		if w := post(h, "/api/trash", `{"path":"page.html"}`, m); w.Code != http.StatusForbidden {
			t.Errorf("%s: got %d", name, w.Code)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "page.html")); err != nil {
		t.Fatal("a refused request changed a file")
	}
}

func TestPathsCannotEscape(t *testing.T) {
	_, h, root := setup(t)
	if err := os.Symlink(filepath.Join(filepath.Dir(root), "secret.txt"), filepath.Join(root, "link.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(root), filepath.Join(root, "linkdir")); err != nil {
		t.Fatal(err)
	}
	bad := []string{
		"../secret.txt", "Pictures/../../secret.txt", "..", "/../secret.txt", "./page.html", "Pictures//a.txt",
		".vault/tmp", ".vault", "lost+found", "Pictures/.hidden", "a\x00b", "link.txt", "linkdir/secret.txt",
		"%2e%2e/secret.txt",
	}
	for _, p := range bad {
		for _, ep := range []string{"/api/file", "/api/list", "/api/thumb"} {
			w := get(h, ep+"?path="+url.QueryEscape(p))
			if w.Code == 200 {
				t.Errorf("%s %q was allowed", ep, p)
			}
			if strings.Contains(w.Body.String(), "outside") {
				t.Errorf("%s %q leaked the file", ep, p)
			}
		}
	}
}

func TestSymlinksAreNotListed(t *testing.T) {
	s, h, root := setup(t)
	_ = os.Symlink(filepath.Join(filepath.Dir(root), "secret.txt"), filepath.Join(root, "link.txt"))
	s.changed()
	if strings.Contains(get(h, "/api/list").Body.String(), "link.txt") {
		t.Error("symlink listed")
	}
	if strings.Contains(get(h, "/api/search?q=link").Body.String(), "link.txt") {
		t.Error("symlink found by search")
	}
}

func TestStoredFilesCannotRunAsPages(t *testing.T) {
	_, h, _ := setup(t)
	for _, p := range []string{"page.html", "drawing.svg"} {
		w := get(h, "/api/file?path="+p)
		if w.Code != 200 {
			t.Fatalf("%s: %d", p, w.Code)
		}
		if !strings.HasPrefix(w.Header().Get("Content-Disposition"), "attachment") {
			t.Errorf("%s isn't a download", p)
		}
		if w.Header().Get("Content-Type") != "application/octet-stream" {
			t.Errorf("%s type %s", p, w.Header().Get("Content-Type"))
		}
		if !strings.Contains(w.Header().Get("Content-Security-Policy"), "sandbox") {
			t.Errorf("%s isn't sandboxed", p)
		}
		if w.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s can be sniffed", p)
		}
	}
}

// upload sends a file the way the apps do: started, sent in one chunk, finished. The answer is the first that
// isn't OK, or the finish's.
func upload(h http.Handler, dir, name, body string) *httptest.ResponseRecorder {
	req, _ := json.Marshal(map[string]any{"path": dir, "name": name, "size": len(body)})
	w := post(h, "/api/upload/start", string(req))
	var st struct{ ID string }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &st) != nil {
		return w
	}
	r := httptest.NewRequest("PUT", "/api/upload/chunk?id="+st.ID+"&offset=0", strings.NewReader(body))
	r.Host = host
	for k, v := range map[string]string{"Tailscale-User-Login": owner, "Origin": "https://" + host, "X-Vault": "1", "Sec-Fetch-Site": "same-origin"} {
		r.Header.Set(k, v)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 200 {
		return w
	}
	return post(h, "/api/upload/finish", `{"id":"`+st.ID+`"}`)
}

func TestUploadRulesAndNoOverwrite(t *testing.T) {
	_, h, root := setup(t)
	// Names are cleaned rather than refused: slashes become dashes, control characters and leading dots go, and
	// lost+found becomes Untitled. Nothing hidden, odd or outside the folder ever lands on the drive.
	for _, name := range []string{".hidden", "", "lost+found", "ok\nname", "../evil.txt", "a/b.txt", " spaced "} {
		upload(h, "", name, "x")
	}
	entries, _ := os.ReadDir(root)
	for _, e := range entries {
		if n := e.Name(); n != helpers.InternalDir && !helpers.VisibleName(n) || strings.ContainsAny(n, "\n/") || n != strings.TrimSpace(n) {
			t.Errorf("an upload landed as %q", n)
		}
	}
	if w := upload(h, "../..", "x.txt", "x"); w.Code == 200 {
		t.Error("escaping folder accepted")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(root), "evil.txt")); err == nil {
		t.Error("wrote outside the storage folder")
	}
	w := upload(h, "Pictures", "a.txt", "new content")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "a (1).txt") {
		t.Fatalf("got %d %s", w.Code, w.Body.String())
	}
	if b, _ := os.ReadFile(filepath.Join(root, "Pictures/a.txt")); string(b) != "hello" {
		t.Error("existing file was overwritten")
	}
	left, _ := os.ReadDir(filepath.Join(root, tmpDir))
	if len(left) != 0 {
		t.Errorf("%d temp files left", len(left))
	}
}

func TestTrashAndRestore(t *testing.T) {
	_, h, root := setup(t)
	w := post(h, "/api/trash", `{"path":"Pictures/a.txt"}`)
	if w.Code != 200 {
		t.Fatalf("trash: %d %s", w.Code, w.Body.String())
	}
	var res struct{ ID string }
	_ = json.Unmarshal(w.Body.Bytes(), &res)
	if _, err := os.Stat(filepath.Join(root, "Pictures/a.txt")); err == nil {
		t.Fatal("still in place")
	}
	if get(h, "/api/file?path=Pictures/a.txt").Code == 200 {
		t.Fatal("trashed file still served")
	}
	if !strings.Contains(get(h, "/api/trash").Body.String(), "a.txt") {
		t.Fatal("not listed in trash")
	}
	if w := post(h, "/api/restore", `{"id":"../../page.html"}`); w.Code == 200 {
		t.Error("bad trash ID accepted")
	}
	if w := post(h, "/api/restore", `{"id":"`+res.ID+`"}`); w.Code != 200 {
		t.Fatalf("restore: %d %s", w.Code, w.Body.String())
	}
	if b, _ := os.ReadFile(filepath.Join(root, "Pictures/a.txt")); string(b) != "hello" {
		t.Fatal("not restored")
	}
	if w := post(h, "/api/trash", `{"path":""}`); w.Code == 200 {
		t.Error("trashing the whole storage folder was allowed")
	}
}

func TestRenameCannotMoveOrOverwrite(t *testing.T) {
	_, h, root := setup(t)
	for _, name := range []string{"../../evil", "x/y", ".vault", ""} {
		body, _ := json.Marshal(map[string]string{"path": "page.html", "name": name})
		if w := post(h, "/api/rename", string(body)); w.Code == 200 {
			t.Errorf("rename to %q allowed", name)
		}
	}
	body, _ := json.Marshal(map[string]string{"path": "page.html", "name": "Pictures"})
	if w := post(h, "/api/rename", string(body)); w.Code != http.StatusConflict {
		t.Errorf("overwrite got %d", w.Code)
	}
	if _, err := os.Stat(filepath.Join(root, "page.html")); err != nil {
		t.Error("source lost")
	}
}

func TestWithoutDriveNothingIsStored(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "empty-mountpoint")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	s, err := newServer(config{root: root, owner: owner, host: host, state: filepath.Join(base, "state"), requireMount: true})
	if err != nil {
		t.Fatal(err)
	}
	h := s.routes()
	if w := upload(h, "", "x.txt", "x"); w.Code != http.StatusServiceUnavailable {
		t.Errorf("upload got %d", w.Code)
	}
	if w := get(h, "/api/list"); w.Code != http.StatusServiceUnavailable {
		t.Errorf("list got %d", w.Code)
	}
	if w := get(h, "/api/health"); w.Code != 200 {
		t.Errorf("health should still work, got %d", w.Code)
	}
	if left, _ := os.ReadDir(root); len(left) != 0 {
		t.Errorf("wrote to the bare folder: %v", left)
	}
}

func TestListAnswersUnchangedCheaply(t *testing.T) {
	_, h, _ := setup(t)
	first := get(h, "/api/list")
	tag := first.Header().Get("ETag")
	if tag == "" {
		t.Fatal("no tag")
	}
	w := get(h, "/api/list", func(r *http.Request) { r.Header.Set("If-None-Match", tag) })
	if w.Code != http.StatusNotModified || w.Body.Len() != 0 {
		t.Errorf("got %d with %d bytes", w.Code, w.Body.Len())
	}
}

func TestPushEndpointsAreRestricted(t *testing.T) {
	_, h, _ := setup(t)
	k := get(h, "/api/push/key")
	if k.Code != 200 || !strings.Contains(k.Body.String(), "key") {
		t.Fatalf("key: %d %s", k.Code, k.Body.String())
	}
	if strings.Contains(k.Body.String(), "private") {
		t.Fatal("private key exposed")
	}
	good := base64.RawURLEncoding.EncodeToString
	key, _ := ecdh.P256().GenerateKey(rand.Reader)
	for _, ep := range []string{"http://fcm.googleapis.com/x", "https://evil.example/x", "https://127.0.0.1/x", "file:///etc/passwd", "https://fcm.googleapis.com.evil.example/x"} {
		body, _ := json.Marshal(map[string]string{"endpoint": ep, "p256dh": good(key.PublicKey().Bytes()), "auth": good(make([]byte, 16))})
		if w := post(h, "/api/push/subscribe", string(body)); w.Code == 200 {
			t.Errorf("endpoint %s accepted", ep)
		}
	}
	body, _ := json.Marshal(map[string]string{"endpoint": "https://fcm.googleapis.com/fcm/send/abc", "p256dh": "bad", "auth": good(make([]byte, 16))})
	if w := post(h, "/api/push/subscribe", string(body)); w.Code == 200 {
		t.Error("bad key accepted")
	}
	body, _ = json.Marshal(map[string]string{"endpoint": "https://fcm.googleapis.com/fcm/send/abc", "p256dh": good(key.PublicKey().Bytes()), "auth": good(make([]byte, 16))})
	if w := post(h, "/api/push/subscribe", string(body)); w.Code != 200 {
		t.Errorf("good subscription refused: %d %s", w.Code, w.Body.String())
	}
}

// A browser decrypts per RFC 8291, so this does the same and must recover the message.
func TestPushEncryptionRoundTrip(t *testing.T) {
	ua, _ := ecdh.P256().GenerateKey(rand.Reader)
	auth := make([]byte, 16)
	_, _ = rand.Read(auth)
	msg := []byte(`{"title":"Drive missing"}`)
	body, err := encryptPush(msg, ua.PublicKey().Bytes(), auth)
	if err != nil {
		t.Fatal(err)
	}
	salt, idlen := body[:16], int(body[20])
	asPub := body[21 : 21+idlen]
	peer, err := ecdh.P256().NewPublicKey(asPub)
	if err != nil {
		t.Fatal(err)
	}
	shared, _ := ua.ECDH(peer)
	ikm, _ := hkdf.Key(sha256.New, shared, auth, "WebPush: info\x00"+string(ua.PublicKey().Bytes())+string(asPub), 32)
	cek, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	nonce, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	block, _ := aes.NewCipher(cek)
	gcm, _ := cipher.NewGCM(block)
	plain, err := gcm.Open(nil, nonce, body[21+idlen:], nil)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(plain, append(bytes.Clone(msg), 2)) {
		t.Fatalf("got %q", plain)
	}
}

func TestBatchTrashAndRestore(t *testing.T) {
	_, h, root := setup(t)
	w := post(h, "/api/trash/batch", `{"paths":["page.html","drawing.svg","../secret.txt",""]}`)
	if w.Code != 200 {
		t.Fatalf("batch: %d %s", w.Code, w.Body.String())
	}
	var res struct {
		IDs    []string `json:"ids"`
		Failed int      `json:"failed"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &res)
	if len(res.IDs) != 2 || res.Failed != 2 {
		t.Fatalf("got %+v", res)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(root), "secret.txt")); err != nil {
		t.Fatal("a file outside storage was touched")
	}
	body, _ := json.Marshal(map[string]any{"ids": res.IDs})
	if w := post(h, "/api/restore/batch", string(body)); w.Code != 200 {
		t.Fatalf("restore: %d %s", w.Code, w.Body.String())
	}
	for _, f := range []string{"page.html", "drawing.svg"} {
		if _, err := os.Stat(filepath.Join(root, f)); err != nil {
			t.Errorf("%s not restored", f)
		}
	}
}

func TestMoveRules(t *testing.T) {
	_, h, root := setup(t)
	_ = os.MkdirAll(filepath.Join(root, "Pictures/Sub"), 0o755)
	_ = os.WriteFile(filepath.Join(root, "Pictures/Sub/a.txt"), []byte("deep"), 0o644)
	// Into itself, and out of storage, must never work.
	for _, b := range []string{`{"paths":["Pictures"],"dest":"Pictures/Sub"}`, `{"paths":["Pictures"],"dest":"Pictures"}`, `{"paths":["page.html"],"dest":"../.."}`, `{"paths":["page.html"],"dest":".vault"}`, `{"paths":["page.html"],"dest":"Pictures/a.txt"}`} {
		w := post(h, "/api/move", b)
		var res struct {
			Moved int `json:"moved"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &res)
		if w.Code == 200 && res.Moved > 0 {
			t.Errorf("%s moved something", b)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "Pictures/Sub/a.txt")); err != nil {
		t.Fatal("source damaged")
	}
	// A name clash keeps both.
	_ = os.WriteFile(filepath.Join(root, "a.txt"), []byte("top"), 0o644)
	if w := post(h, "/api/move", `{"paths":["a.txt"],"dest":"Pictures"}`); w.Code != 200 {
		t.Fatalf("move: %d %s", w.Code, w.Body.String())
	}
	if b, _ := os.ReadFile(filepath.Join(root, "Pictures/a.txt")); string(b) != "hello" {
		t.Error("move overwrote a file")
	}
	if b, _ := os.ReadFile(filepath.Join(root, "Pictures/a (1).txt")); string(b) != "top" {
		t.Error("moved file missing")
	}
	// Moving to the root uses an empty folder path.
	if w := post(h, "/api/move", `{"paths":["Pictures/Sub/a.txt"],"dest":""}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"moved":1`) {
		t.Errorf("to root: %d %s", w.Code, w.Body.String())
	}
}

func TestZipContainsOnlyWhatWasAsked(t *testing.T) {
	_, h, root := setup(t)
	_ = os.WriteFile(filepath.Join(root, "Pictures/.hidden"), []byte("no"), 0o644)
	_ = os.Symlink(filepath.Join(filepath.Dir(root), "secret.txt"), filepath.Join(root, "Pictures/link.txt"))
	if w := post(h, "/api/zip", `{"paths":["../secret.txt"]}`); w.Code == 200 {
		t.Error("escaping path accepted")
	}
	w := post(h, "/api/zip", `{"paths":["Pictures","page.html"]}`)
	if w.Code != 200 {
		t.Fatalf("prepare: %d %s", w.Code, w.Body.String())
	}
	var res struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &res)
	if g := get(h, "/api/zip?id=wrong"); g.Code == 200 {
		t.Error("made-up download ID accepted")
	}
	g := get(h, "/api/zip?id="+res.ID)
	if g.Code != 200 || !strings.HasPrefix(g.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("zip: %d %v", g.Code, g.Header())
	}
	zr, err := zip.NewReader(bytes.NewReader(g.Body.Bytes()), int64(g.Body.Len()))
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, f := range zr.File {
		names[f.Name] = true
		if strings.Contains(f.Name, "..") {
			t.Errorf("bad entry %s", f.Name)
		}
	}
	if !names["Pictures/a.txt"] || !names["page.html"] {
		t.Errorf("missing files: %v", names)
	}
	if names["Pictures/.hidden"] || names["Pictures/link.txt"] {
		t.Errorf("hidden or symlink included: %v", names)
	}
}

func TestFolderCards(t *testing.T) {
	_, h, root := setup(t)
	_ = os.MkdirAll(filepath.Join(root, "Album"), 0o755)
	for _, n := range []string{"1.jpg", "2.jpg", "3.jpg", "4.jpg", "5.jpg", "6.jpg"} {
		_ = os.WriteFile(filepath.Join(root, "Album", n), []byte("x"), 0o644)
	}
	var res struct{ Entries []entry }
	_ = json.Unmarshal(get(h, "/api/list").Body.Bytes(), &res)
	found := false
	for _, e := range res.Entries {
		if e.Name == "Album" {
			found = true
			if len(e.Covers) != 4 || e.Count != 6 {
				t.Errorf("covers %v count %d", e.Covers, e.Count)
			}
		}
	}
	if !found {
		t.Fatal("album not listed")
	}
}
