package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"vault/links"

	"vault/helpers"
	"vault/thumbs"
)

// exifJPEG builds a tiny JPEG header with the given EXIF: taken time, camera, and optional GPS.
func exifJPEG(taken, mk string, lat, lon [3]uint32, latRef, lonRef string) []byte {
	le := binary.LittleEndian
	var t []byte
	t = append(t, 'I', 'I', 42, 0, 8, 0, 0, 0)
	type ent struct {
		tag, typ uint16
		n        uint32
		val      []byte
	}
	var data []byte
	ifd := func(base int, ents []ent) []byte {
		n := len(ents)
		out := make([]byte, 2+n*12+4)
		le.PutUint16(out, uint16(n))
		extra := base + len(out)
		var tail []byte
		for i, e := range ents {
			o := 2 + i*12
			le.PutUint16(out[o:], e.tag)
			le.PutUint16(out[o+2:], e.typ)
			le.PutUint32(out[o+4:], e.n)
			if len(e.val) <= 4 {
				copy(out[o+8:], e.val)
			} else {
				le.PutUint32(out[o+8:], uint32(extra+len(tail)))
				tail = append(tail, e.val...)
			}
		}
		return append(out, tail...)
	}
	u32 := func(v uint32) []byte { b := make([]byte, 4); le.PutUint32(b, v); return b }
	asc := func(s string) []byte { return append([]byte(s), 0) }
	rat := func(v [3]uint32) []byte {
		var b []byte
		for _, x := range v {
			b = append(b, u32(x)...)
			b = append(b, u32(1)...)
		}
		return b
	}
	// IFD0 at 8 with Make, Exif pointer, GPS pointer. Offsets are patched after sizes are known.
	ifd0 := ifd(8, []ent{{0x010F, 2, uint32(len(mk) + 1), asc(mk)}, {0x8769, 4, 1, u32(0)}, {0x8825, 4, 1, u32(0)}})
	exifOff := 8 + len(ifd0)
	exif := ifd(exifOff, []ent{{0x9003, 2, 20, asc(taken)}})
	gpsOff := exifOff + len(exif)
	gps := ifd(gpsOff, []ent{{1, 2, 2, asc(latRef)}, {2, 5, 3, rat(lat)}, {3, 2, 2, asc(lonRef)}, {4, 5, 3, rat(lon)}})
	le.PutUint32(ifd0[2+12+8:], uint32(exifOff))
	le.PutUint32(ifd0[2+24+8:], uint32(gpsOff))
	data = append(append(append(t, ifd0...), exif...), gps...)
	body := append([]byte("Exif\x00\x00"), data...)
	seg := []byte{0xFF, 0xE1, 0, 0}
	binary.BigEndian.PutUint16(seg[2:], uint16(len(body)+2))
	out := append([]byte{0xFF, 0xD8}, seg...)
	out = append(out, body...)
	return append(out, 0xFF, 0xD9)
}

func TestTimelineUsesDateTaken(t *testing.T) {
	_, h, root := setup(t)
	_ = os.WriteFile(filepath.Join(root, "Pictures/old.jpg"), exifJPEG("2012:01:02 03:04:05", "x", [3]uint32{}, [3]uint32{}, "N", "E"), 0o644)
	_ = os.WriteFile(filepath.Join(root, "Pictures/IMG_20190101_120000.jpg"), []byte("not really a jpeg"), 0o644)
	var res struct{ Entries []entry }
	_ = json.Unmarshal(get(h, "/api/photos").Body.Bytes(), &res)
	if len(res.Entries) != 2 || res.Entries[0].Name != "IMG_20190101_120000.jpg" || res.Entries[1].Taken != time.Date(2012, 1, 2, 3, 4, 5, 0, time.UTC).Unix() {
		t.Fatalf("%+v", res.Entries)
	}
}

func TestStarsFollowRenameAndMove(t *testing.T) {
	_, h, _ := setup(t)
	post(h, "/api/mkdir", `{"path":"","name":"Box"}`)
	if w := post(h, "/api/star", `{"paths":["Pictures","page.html","../x"],"on":true}`); !strings.Contains(w.Body.String(), `"changed":2`) {
		t.Fatalf("star: %s", w.Body.String())
	}
	post(h, "/api/rename", `{"path":"Pictures","name":"Photos"}`)
	post(h, "/api/move", `{"paths":["page.html"],"dest":"Box"}`)
	b := get(h, "/api/stars").Body.String()
	if !strings.Contains(b, `"path":"Photos"`) || !strings.Contains(b, `"path":"Box/page.html"`) || strings.Contains(b, `"path":"Pictures"`) {
		t.Fatalf("stars: %s", b)
	}
	if !strings.Contains(get(h, "/api/list?path=Box").Body.String(), `"star":true`) {
		t.Error("list doesn't show the star")
	}
	post(h, "/api/trash", `{"path":"Box/page.html"}`)
	if strings.Contains(get(h, "/api/stars").Body.String(), "page.html") {
		t.Error("trashed item still starred")
	}
}

func TestCopy(t *testing.T) {
	_, h, root := setup(t)
	_ = os.MkdirAll(filepath.Join(root, "Pictures/Sub"), 0o755)
	_ = os.WriteFile(filepath.Join(root, "Pictures/Sub/b.txt"), []byte("deep"), 0o644)
	_ = os.WriteFile(filepath.Join(root, "Pictures/.hidden"), []byte("no"), 0o644)
	post(h, "/api/mkdir", `{"path":"","name":"Dest"}`)
	if w := post(h, "/api/copy", `{"paths":["Pictures","page.html"],"dest":"Dest"}`); !strings.Contains(w.Body.String(), `"copied":2`) {
		t.Fatalf("copy: %s", w.Body.String())
	}
	if b, _ := os.ReadFile(filepath.Join(root, "Dest/Pictures/Sub/b.txt")); string(b) != "deep" {
		t.Error("nested file not copied")
	}
	if _, err := os.Stat(filepath.Join(root, "Dest/Pictures/.hidden")); err == nil {
		t.Error("hidden file copied")
	}
	if _, err := os.Stat(filepath.Join(root, "Pictures/a.txt")); err != nil {
		t.Error("original removed")
	}
	// Copying again keeps both, and a folder can't be copied into itself.
	post(h, "/api/copy", `{"paths":["page.html"],"dest":"Dest"}`)
	if _, err := os.Stat(filepath.Join(root, "Dest/page (1).html")); err != nil {
		t.Error("second copy missing")
	}
	if w := post(h, "/api/copy", `{"paths":["Pictures"],"dest":"Pictures/Sub"}`); !strings.Contains(w.Body.String(), `"copied":0`) {
		t.Errorf("copied into itself: %s", w.Body.String())
	}
}

func TestResumableUpload(t *testing.T) {
	_, h, root := setup(t)
	content := strings.Repeat("abcdefgh", 1000)
	start := func() (string, int64) {
		w := post(h, "/api/upload/start", `{"path":"Pictures","rel":"Trip/Day 1/clip.bin","size":8000,"key":"k1"}`)
		var r struct {
			ID       string
			Received int64
		}
		_ = json.Unmarshal(w.Body.Bytes(), &r)
		if r.ID == "" {
			t.Fatalf("start: %s", w.Body.String())
		}
		return r.ID, r.Received
	}
	put := func(id string, off int64, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("PUT", fmt.Sprintf("/api/upload/chunk?id=%s&offset=%d", id, off), strings.NewReader(body))
		r.Host = host
		r.Header.Set("Tailscale-User-Login", owner)
		r.Header.Set("Origin", "https://"+host)
		r.Header.Set("X-Vault", "1")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	id, got := start()
	if got != 0 {
		t.Fatal("new upload not at zero")
	}
	put(id, 0, content[:3000])
	// The connection drops, and the page asks again: it continues from 3000.
	id2, got2 := start()
	if id2 != id || got2 != 3000 {
		t.Fatalf("resume: %s %d", id2, got2)
	}
	if w := put(id, 1000, "x"); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"received":3000`) {
		t.Fatalf("wrong offset accepted: %d %s", w.Code, w.Body.String())
	}
	if w := put(id, 3000, content[3000:]+"overflow"); w.Code != http.StatusBadRequest {
		t.Fatalf("too much data accepted: %d", w.Code)
	}
	if w := post(h, "/api/upload/finish", `{"id":"`+id+`"}`); w.Code != http.StatusConflict {
		t.Fatalf("finished early: %d", w.Code)
	}
	put(id, 3000, content[3000:])
	if w := post(h, "/api/upload/finish", `{"id":"`+id+`"}`); w.Code != 200 {
		t.Fatalf("finish: %d %s", w.Code, w.Body.String())
	}
	if b, _ := os.ReadFile(filepath.Join(root, "Pictures/Trip/Day 1/clip.bin")); string(b) != content {
		t.Fatal("file content wrong")
	}
	for _, rel := range []string{"../evil.bin", "a/../../evil.bin", ".hidden/x", "a//b"} {
		body, _ := json.Marshal(map[string]any{"path": "", "rel": rel, "size": 1})
		if w := post(h, "/api/upload/start", string(body)); w.Code == 200 {
			t.Errorf("rel %q accepted", rel)
		}
	}
}

func TestInsightsAndDuplicates(t *testing.T) {
	_, h, root := setup(t)
	big := strings.Repeat("z", 9000)
	_ = os.WriteFile(filepath.Join(root, "Pictures/one.bin"), []byte(big), 0o644)
	_ = os.WriteFile(filepath.Join(root, "two.bin"), []byte(big), 0o644)
	_ = os.WriteFile(filepath.Join(root, "other.bin"), []byte(strings.Repeat("y", 9000)), 0o644)
	var ins struct {
		Kinds []struct {
			Kind  string
			Bytes int64
		}
		Largest []entry
	}
	_ = json.Unmarshal(get(h, "/api/insights").Body.Bytes(), &ins)
	if len(ins.Kinds) != 5 || len(ins.Largest) == 0 || ins.Largest[0].Size != 9000 {
		t.Fatalf("insights: %+v", ins)
	}
	var d struct {
		Groups []struct{ Files []entry }
		Wasted int64
	}
	_ = json.Unmarshal(get(h, "/api/duplicates").Body.Bytes(), &d)
	if len(d.Groups) != 1 || len(d.Groups[0].Files) != 2 || d.Wasted != 9000 {
		t.Fatalf("duplicates: %+v", d)
	}
}

func TestInfo(t *testing.T) {
	_, h, root := setup(t)
	_ = os.WriteFile(filepath.Join(root, "Pictures/cam.jpg"), exifJPEG("2018:03:04 05:06:07", "Canon", [3]uint32{28, 36, 0}, [3]uint32{77, 12, 0}, "N", "E"), 0o644)
	b := get(h, "/api/info?path=Pictures%2Fcam.jpg").Body.String()
	if !strings.Contains(b, `"make":"Canon"`) || !strings.Contains(b, `"gps":true`) {
		t.Errorf("file info: %s", b)
	}
	if b := get(h, "/api/info?path=Pictures").Body.String(); !strings.Contains(b, `"files":2`) {
		t.Errorf("folder info: %s", b)
	}
	if w := get(h, "/api/info?path=..%2Fsecret.txt"); w.Code == 200 {
		t.Error("escape allowed")
	}
}

// On the Pi (32-bit), files over 2 GB used to fail to open inside the root. A sparse file costs no space.
func TestLargeFileOpens(t *testing.T) {
	dir := t.TempDir()
	f, err := os.Create(filepath.Join(dir, "big.mkv"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(3 << 30); err != nil {
		t.Skip("no sparse files here:", err)
	}
	f.Close()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	g, err := helpers.OpenRead(root, "big.mkv")
	if err != nil {
		t.Fatalf("a 3 GB file doesn't open: %v", err)
	}
	defer g.Close()
	if _, err := g.Seek(3<<30-1, 0); err != nil {
		t.Fatalf("seeking past 2 GB: %v", err)
	}
	if _, err := root.Open("big.mkv"); err != nil {
		t.Logf("without the fix this platform fails: %v", err)
	}
}

// A file that can't be previewed is tried once, not again on every pass, until it changes; a film's half-written copy
// left by a freeze is cleared away when Vault starts.
func TestFailedPreviewsAndLeftovers(t *testing.T) {
	s, _, root := setup(t)
	_ = os.WriteFile(filepath.Join(root, "broken.jpg"), []byte("not a picture"), 0o644)
	st, _ := s.root.Stat("broken.jpg")
	ctx := context.Background()
	if _, err := s.thumbs.Get(ctx, "broken.jpg", st, thumbs.SizeSmall); err == nil {
		t.Fatal("a broken picture has no preview")
	}
	if s.thumbs.Failures() != 1 {
		t.Errorf("the failure is remembered: %v", s.thumbs.Failures())
	}
	_ = os.WriteFile(filepath.Join(root, "broken.jpg"), []byte("still not a picture"), 0o644)
	st, _ = s.root.Stat("broken.jpg")
	_, _ = s.thumbs.Get(ctx, "broken.jpg", st, thumbs.SizeSmall)
	if s.thumbs.Failures() != 2 {
		t.Errorf("a changed file is tried again: %v", s.thumbs.Failures())
	}

	dir := filepath.Join(root, ".nas_movies/Film 2020")
	_ = os.MkdirAll(dir, 0o755)
	for _, temp := range rewriteTemps {
		_ = os.WriteFile(filepath.Join(dir, ".Film.2020.mp4"+temp), []byte("half"), 0o644)
	}
	_ = os.WriteFile(filepath.Join(dir, "Film.2020.mp4"), []byte("film"), 0o644)
	s.removeRewriteLeftovers()
	for _, temp := range rewriteTemps {
		if _, err := os.Stat(filepath.Join(dir, ".Film.2020.mp4"+temp)); err == nil {
			t.Errorf("the half-written %s copy should be gone", temp)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "Film.2020.mp4")); err != nil {
		t.Error("the film itself stays")
	}
}

// An original set aside after converting is kept only its few days; everything else, the usual 30.
func TestTrashShortKeep(t *testing.T) {
	s, _, root := setup(t)
	_ = os.WriteFile(filepath.Join(root, "a.txt"), []byte("a"), 0o644)
	_ = os.WriteFile(filepath.Join(root, "b.txt"), []byte("b"), 0o644)
	s.mu.Lock()
	short, _ := s.trashKeepLocked("a.txt", 3)
	usual, _ := s.trashLocked("b.txt")
	s.mu.Unlock()
	// Both deleted five days ago.
	for _, id := range []string{short, usual} {
		var m trashMeta
		b, _ := s.root.ReadFile(trashDir + "/" + id + "/meta.json")
		_ = json.Unmarshal(b, &m)
		m.Deleted = time.Now().AddDate(0, 0, -5).Unix()
		b, _ = json.Marshal(m)
		_ = s.root.WriteFile(trashDir+"/"+id+"/meta.json", b, 0o644)
	}
	s.purgeOld()
	items, _ := s.trashItems()
	if len(items) != 1 || items[0].ID != usual {
		t.Fatalf("after purging: %+v", items)
	}
}

// Names from elsewhere (Google Drive allows slashes, leading dots and spaces) are tidied, not turned away.
func TestCleanName(t *testing.T) {
	long := strings.Repeat("é", 200) + ".pdf"
	for in, want := range map[string]string{
		"Invoice 11/2026.pdf": "Invoice 11-2026.pdf",
		" .hidden notes.txt ": "hidden notes.txt",
		"tab\there.docx":      "tabhere.docx",
		"bad\x00name\x7f.pdf": "badname.pdf",
		"...":                 "Untitled",
		"":                    "Untitled",
		"Report (final).pdf":  "Report (final).pdf",
	} {
		if got := cleanName(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
		if validName(cleanName(in)) != nil {
			t.Errorf("%q: cleaned name still refused", in)
		}
	}
	if got := cleanName(long); len(got) > 255 || !strings.HasSuffix(got, ".pdf") || validName(got) != nil {
		t.Errorf("long name: %d bytes %q", len(got), got[len(got)-8:])
	}
	if got := cleanRel("Trip/Day 1/ .photo.jpg "); got != "Trip/Day 1/photo.jpg" {
		t.Errorf("folder upload: %q", got)
	}
}

// A document from Google Drive often comes named by its title alone ("Aadhaar Card"): what's inside gives it its
// extension, so it opens, previews and downloads as what it is.
func TestUploadAddsMissingExtension(t *testing.T) {
	_, h, root := setup(t)
	pdf := "%PDF-1.5\n" + strings.Repeat("x", 200)
	w := post(h, "/api/upload/start", fmt.Sprintf(`{"path":"","name":"Aadhaar Card","size":%d,"key":"a1"}`, len(pdf)))
	var st struct{ ID string }
	_ = json.Unmarshal(w.Body.Bytes(), &st)
	if st.ID == "" {
		t.Fatalf("start: %s", w.Body.String())
	}
	r := httptest.NewRequest("PUT", "/api/upload/chunk?id="+st.ID+"&offset=0", strings.NewReader(pdf))
	r.Host = host
	r.Header.Set("Tailscale-User-Login", owner)
	r.Header.Set("Origin", "https://"+host)
	r.Header.Set("X-Vault", "1")
	h.ServeHTTP(httptest.NewRecorder(), r)
	if w := post(h, "/api/upload/finish", `{"id":"`+st.ID+`"}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"name":"Aadhaar Card.pdf"`) {
		t.Fatalf("finish: %d %s", w.Code, w.Body.String())
	}
	if _, err := os.Stat(filepath.Join(root, "Aadhaar Card.pdf")); err != nil {
		t.Fatal(err)
	}
	for in, want := range map[string]string{"\x89PNG\r\n\x1a\n" + strings.Repeat("\x00", 20): ".png", "\xff\xd8\xff\xe0" + strings.Repeat("\x00", 20): ".jpg", "just some words": ".txt", "\x00\x01\x02\x03": ""} {
		if got := extFromContent(strings.NewReader(in)); got != want {
			t.Errorf("%q: %q, want %q", in[:4], got, want)
		}
	}
}

// Private: hidden everywhere else, opened only by the PIN, and wrong PINs soon have to wait.
func TestPrivate(t *testing.T) {
	_, h, root := setup(t)
	if w := post(h, "/api/private/add", `{"paths":["Pictures/a.txt"]}`); w.Code != http.StatusConflict {
		t.Fatalf("added before a PIN was set: %d", w.Code)
	}
	if w := post(h, "/api/private/pin", `{"pin":"12"}`); w.Code != 400 {
		t.Fatalf("short PIN accepted: %d", w.Code)
	}
	if w := post(h, "/api/private/pin", `{"pin":"2468"}`); w.Code != 200 {
		t.Fatalf("set PIN: %d %s", w.Code, w.Body.String())
	}
	if w := post(h, "/api/private/pin", `{"pin":"1111","old":"0000"}`); w.Code == 200 {
		t.Fatal("PIN changed without the current one")
	}
	if w := post(h, "/api/private/add", `{"paths":["Pictures/a.txt","",".vault/trash"]}`); !strings.Contains(w.Body.String(), `"failed":2,"moved":1`) {
		t.Fatalf("add: %s", w.Body.String())
	}
	if _, err := os.Stat(filepath.Join(root, "Pictures/a.txt")); err == nil {
		t.Fatal("still in Files")
	}
	for _, u := range []string{"/api/list?path=Pictures", "/api/search?q=a.txt", "/api/list?path=.vault/private"} {
		if strings.Contains(get(h, u).Body.String(), "a.txt") {
			t.Errorf("%s shows it", u)
		}
	}
	if get(h, "/api/file?path=.vault/private/a.txt").Code == 200 {
		t.Error("served through Files")
	}
	if w := get(h, "/api/private"); strings.Contains(w.Body.String(), "a.txt") || !strings.Contains(w.Body.String(), `"open":false`) {
		t.Errorf("listed while locked: %s", w.Body.String())
	}
	if get(h, "/api/private/file?path=a.txt").Code == 200 {
		t.Error("served while locked")
	}
	if w := post(h, "/api/private/unlock", `{"pin":"1357"}`); w.Code != 403 {
		t.Fatalf("wrong PIN: %d", w.Code)
	}
	w := post(h, "/api/private/unlock", `{"pin":"2468"}`)
	var res struct{ Key string }
	_ = json.Unmarshal(w.Body.Bytes(), &res)
	if res.Key == "" {
		t.Fatalf("unlock: %s", w.Body.String())
	}
	withKey := func(r *http.Request) { r.Header.Set("X-Private", res.Key) }
	if w := get(h, "/api/private", withKey); !strings.Contains(w.Body.String(), `"path":"a.txt"`) {
		t.Fatalf("list: %s", w.Body.String())
	}
	if w := get(h, "/api/private/file?path=a.txt&k="+res.Key); w.Body.String() != "hello" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("file: %d %q", w.Code, w.Body.String())
	}
	if get(h, "/api/private/file?path=../../page.html&k="+res.Key).Code == 200 {
		t.Error("escaped Private")
	}
	if w := post(h, "/api/private/out", `{"paths":["a.txt"],"dest":"Pictures"}`, withKey); !strings.Contains(w.Body.String(), `"done":1`) {
		t.Fatalf("out: %s", w.Body.String())
	}
	if b, _ := os.ReadFile(filepath.Join(root, "Pictures/a.txt")); string(b) != "hello" {
		t.Fatal("not back in Files")
	}
	post(h, "/api/private/add", `{"paths":["Pictures/a.txt"]}`)
	if w := post(h, "/api/private/out", `{"paths":["a.txt"],"delete":true}`, withKey); !strings.Contains(w.Body.String(), `"done":1`) {
		t.Fatalf("delete: %s", w.Body.String())
	}
	if _, err := os.Stat(filepath.Join(root, ".vault/private/a.txt")); err == nil {
		t.Fatal("not deleted")
	}
	post(h, "/api/private/lock", "", withKey)
	if strings.Contains(get(h, "/api/private", withKey).Body.String(), `"open":true`) {
		t.Fatal("still open after locking")
	}
	for i := 0; i < 5; i++ {
		post(h, "/api/private/unlock", `{"pin":"0000"}`)
	}
	if w := post(h, "/api/private/unlock", `{"pin":"2468"}`); w.Code != http.StatusTooManyRequests {
		t.Fatalf("no wait after five wrong PINs: %d", w.Code)
	}
}

// Guesses sent all at once still meet the wait after five wrong ones.
func TestPrivatePinGuessesAtOnce(t *testing.T) {
	_, h, _ := setup(t)
	if post(h, "/api/private/pin", `{"pin":"2468"}`).Code != 200 {
		t.Fatal("set PIN")
	}
	var wg sync.WaitGroup
	var wrong atomic.Int32
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if post(h, "/api/private/unlock", fmt.Sprintf(`{"pin":"%04d"}`, 1000+i)).Code == 403 {
				wrong.Add(1)
			}
		}()
	}
	wg.Wait()
	if n := wrong.Load(); n > 5 {
		t.Errorf("%d guesses were checked; the wait should stop all but 5", n)
	}
	if w := post(h, "/api/private/unlock", `{"pin":"2468"}`); w.Code != http.StatusTooManyRequests {
		t.Errorf("the right PIN during the wait: %d", w.Code)
	}
}

// Every record that names a file by its path follows it: stars, where it was left, shares and links. Something put
// in Private is gone from all of them, so no old link can serve what's later saved in its place.
func TestRecordsFollowMoves(t *testing.T) {
	s, h, root := setup(t)
	write := func(p string) {
		_ = os.MkdirAll(filepath.Join(root, filepath.Dir(p)), 0o755)
		_ = os.WriteFile(filepath.Join(root, p), []byte("x"), 0o644)
	}
	for _, p := range []string{".nas_movies/a.mkv", "Docs/b.txt", "Docs/c.txt", "Pics/d.jpg"} {
		write(p)
	}
	_ = os.MkdirAll(filepath.Join(root, "Moved"), 0o755)
	post(h, "/api/star", `{"paths":[".nas_movies/a.mkv"],"on":true}`)
	post(h, "/api/progress", `{"path":".nas_movies/a.mkv","position":600,"duration":6000}`)
	for _, p := range []string{".nas_movies/a.mkv", "Docs/b.txt", "Pics/d.jpg"} {
		if w := post(h, "/api/links", `{"path":"`+p+`","hours":24}`); w.Code != 200 {
			t.Fatalf("link %s: %d %s", p, w.Code, w.Body.String())
		}
	}
	linkPaths := func() []string {
		var out []string
		for _, l := range links.Load(s.cfg.state) {
			out = append(out, l.Path)
		}
		slices.Sort(out)
		return out
	}

	if w := post(h, "/api/rename", `{"path":".nas_movies/a.mkv","name":"z.mkv"}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"moves":[{"from":".nas_movies/a.mkv","to":".nas_movies/z.mkv"}]`) {
		t.Fatalf("rename: %d %s", w.Code, w.Body.String())
	}
	if b := get(h, "/api/progress").Body.String(); !strings.Contains(b, `"path":".nas_movies/z.mkv","position":600`) {
		t.Error("where it was left didn't follow the rename")
	}
	if !slices.Contains(s.stars.all(), ".nas_movies/z.mkv") {
		t.Error("the star didn't follow the rename")
	}
	// Moving onto a name that's taken: the real new name is what everything follows.
	write("Moved/b.txt")
	if w := post(h, "/api/move", `{"paths":["Docs/b.txt"],"dest":"Moved"}`); w.Code != 200 {
		t.Fatalf("move: %d %s", w.Code, w.Body.String())
	}
	if got := linkPaths(); !slices.Contains(got, "Moved/b (1).txt") && !slices.Contains(got, "Moved/b 2.txt") {
		t.Errorf("the link didn't follow to where it really went: %v", got)
	}
	if w := post(h, "/api/private/pin", `{"pin":"2468"}`); w.Code != 200 {
		t.Fatal("pin")
	}
	if w := post(h, "/api/private/add", `{"paths":["Pics/d.jpg"]}`); w.Code != 200 {
		t.Fatalf("private: %d %s", w.Code, w.Body.String())
	}
	if got := linkPaths(); slices.Contains(got, "Pics/d.jpg") {
		t.Errorf("a link outlived its file going into Private: %v", got)
	}
	// A new file in its old place isn't served through the old link.
	write("Pics/d.jpg")
	for _, l := range links.Load(s.cfg.state) {
		if l.Path == "Pics/d.jpg" {
			t.Error("the old link would serve the new file")
		}
	}
}
