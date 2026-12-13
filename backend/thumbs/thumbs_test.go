package thumbs

import (
	"bytes"
	"context"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
	"vault/helpers"
)

func TestDateFromName(t *testing.T) {
	cases := map[string]string{
		"IMG_20170604_061945.jpg":            "2017-06-04 06:19:45",
		"20150524_085012.jpg":                "2015-05-24 08:50:12",
		"IMG-20190101-WA0003.jpg":            "2019-01-01 00:00:00",
		"4 Dec 2016_231328.jpg":              "2016-12-04 12:00:00",
		"Screenshot_2023-11-30-21-04-05.png": "2023-11-30 21:04:05",
		"holiday.jpg":                        "",
		"IMG_20171345_000000.jpg":            "",
	}
	for name, want := range cases {
		got := ""
		if v := DateFromName(name); v != 0 {
			got = time.Unix(v, 0).UTC().Format("2006-01-02 15:04:05")
		}
		if got != want {
			t.Errorf("%s: got %q want %q", name, got, want)
		}
	}
}

func TestExifDetails(t *testing.T) {
	b := exifJPEG("2017:06:04 06:19:45", "samsung", [3]uint32{32, 15, 0}, [3]uint32{77, 9, 36}, "N", "E")
	x := ParseExif(FindExifTIFF(b))
	want := time.Date(2017, 6, 4, 6, 19, 45, 0, time.UTC).Unix()
	if x.taken != want || x.make != "samsung" || !x.gps || x.lat < 32.24 || x.lat > 32.26 || x.lon < 77.15 || x.lon > 77.17 {
		t.Fatalf("%+v", x)
	}
	// Truncated or corrupted headers must never crash.
	for n := range len(b) {
		_ = ParseExif(FindExifTIFF(b[:n]))
	}
	for i := 4; i < len(b); i++ {
		c := append([]byte(nil), b...)
		c[i] ^= 0xFF
		_ = ParseExif(FindExifTIFF(c))
	}
}

func TestExifOrientationNeverPanics(t *testing.T) {
	good := append([]byte{0xFF, 0xD8, 0xFF, 0xE1, 0, 34}, []byte("Exif\x00\x00")...)
	good = append(good, []byte("II\x2a\x00\x08\x00\x00\x00\x01\x00\x12\x01\x03\x00\x01\x00\x00\x00\x06\x00\x00\x00\x00\x00\x00\x00")...)
	if got := ExifOrientation(good); got != 6 {
		t.Errorf("orientation %d", got)
	}
	for n := range len(good) {
		_ = ExifOrientation(good[:n])
	}
	for i := range good {
		b := bytes.Clone(good)
		b[i] = 0xFF
		_ = ExifOrientation(b)
	}
}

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

// A PDF's preview is its first page, where pdftoppm is installed (the Pi).
func TestPDFPreview(t *testing.T) {
	if _, err := exec.LookPath("pdftoppm"); err != nil {
		t.Skip("no pdftoppm here")
	}
	dir := t.TempDir()
	// The smallest PDF there is: one blank A4 page.
	pdf := "%PDF-1.4\n1 0 obj<</Type/Catalog/Pages 2 0 R>>endobj 2 0 obj<</Type/Pages/Kids[3 0 R]/Count 1>>endobj 3 0 obj<</Type/Page/Parent 2 0 R/MediaBox[0 0 595 842]>>endobj\ntrailer<</Root 1 0 R>>\n%%EOF\n"
	_ = os.WriteFile(filepath.Join(dir, "doc.pdf"), []byte(pdf), 0o644)
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	_ = root.MkdirAll(helpers.TmpDir, 0o755)
	th := New(root)
	if !th.Can("doc.pdf") {
		t.Fatal("a PDF should be previewable")
	}
	st, _ := os.Stat(filepath.Join(dir, "doc.pdf"))
	p, err := th.Get(context.Background(), "doc.pdf", st, SizeSmall)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := root.ReadFile(p)
	if len(b) < 100 || b[0] != 0xff || b[1] != 0xd8 {
		t.Fatalf("not a JPEG: %d bytes", len(b))
	}
}
