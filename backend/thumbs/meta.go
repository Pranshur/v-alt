package thumbs

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"image"
	"io"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"vault/helpers"
)

// What's known about a file beyond its name: when a photo was taken, its size and camera, and a content hash for
// finding duplicates. It's worked out once per file version and kept on the drive.

const metaFile = helpers.InternalDir + "/meta.json"

type fileMeta struct {
	Size  int64   `json:"s"`
	MTime int64   `json:"m"`
	Taken int64   `json:"t,omitempty"`
	W     int     `json:"w,omitempty"`
	H     int     `json:"h,omitempty"`
	Make  string  `json:"mk,omitempty"`
	Model string  `json:"md,omitempty"`
	Lat   float64 `json:"la,omitempty"`
	Lon   float64 `json:"lo,omitempty"`
	GPS   bool    `json:"g,omitempty"`
	Hash  string  `json:"x,omitempty"`
}

type MetaStore struct {
	mu    sync.Mutex
	root  *os.Root
	m     map[string]*fileMeta
	dirty bool
}

func NewMetaStore(root *os.Root) *MetaStore {
	ms := &MetaStore{root: root, m: map[string]*fileMeta{}}
	if b, err := root.ReadFile(metaFile); err == nil {
		_ = json.Unmarshal(b, &ms.m)
	}
	return ms
}

func (ms *MetaStore) cached(p string, size, mtime int64) (fileMeta, bool) {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	if c, ok := ms.m[p]; ok && c.Size == size && c.MTime == mtime {
		return *c, true
	}
	return fileMeta{}, false
}

func (ms *MetaStore) Get(p string, size, mtime int64) fileMeta {
	if m, ok := ms.cached(p, size, mtime); ok {
		return m
	}
	m := readMeta(ms.root, p)
	m.Size, m.MTime = size, mtime
	ms.mu.Lock()
	ms.m[p] = &m
	ms.dirty = true
	ms.mu.Unlock()
	return m
}

// hash reads the whole file the first time, so it's only asked for files that might be duplicates.
func (ms *MetaStore) Hash(p string, size, mtime int64) (string, error) {
	m := ms.Get(p, size, mtime)
	if m.Hash != "" {
		return m.Hash, nil
	}
	f, err := helpers.OpenRead(ms.root, p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	sum := hex.EncodeToString(h.Sum(nil))
	ms.mu.Lock()
	if c, ok := ms.m[p]; ok && c.Size == size && c.MTime == mtime {
		c.Hash = sum
		ms.dirty = true
	}
	ms.mu.Unlock()
	return sum, nil
}

func (ms *MetaStore) Save() {
	ms.mu.Lock()
	if !ms.dirty {
		ms.mu.Unlock()
		return
	}
	data, err := json.Marshal(ms.m)
	ms.dirty = false
	ms.mu.Unlock()
	if err != nil {
		return
	}
	tmp := helpers.TmpDir + "/" + helpers.RandomID()
	if err := ms.root.WriteFile(tmp, data, 0o644); err == nil {
		_ = ms.root.Rename(tmp, metaFile)
	}
}

// forget drops entries for files that are gone, so the store doesn't grow forever.
func (ms *MetaStore) KeepOnly(live map[string]bool) {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	for p := range ms.m {
		if !live[p] {
			delete(ms.m, p)
			ms.dirty = true
		}
	}
}

func readMeta(root *os.Root, p string) fileMeta {
	var m fileMeta
	name := path.Base(p)
	if helpers.KindOf(name) == "image" {
		if f, err := helpers.OpenRead(root, p); err == nil {
			head := make([]byte, 192<<10)
			n, _ := io.ReadFull(f, head)
			if t := FindExifTIFF(head[:n]); t != nil {
				x := ParseExif(t)
				m.Taken, m.W, m.H, m.Make, m.Model = x.taken, x.w, x.h, x.make, x.model
				if x.gps {
					m.Lat, m.Lon, m.GPS = x.lat, x.lon, true
				}
			}
			if m.W == 0 || m.H == 0 {
				if _, err := f.Seek(0, io.SeekStart); err == nil {
					if cfg, _, err := image.DecodeConfig(f); err == nil {
						m.W, m.H = cfg.Width, cfg.Height
					}
				}
			}
			f.Close()
		}
	}
	if m.Taken == 0 {
		m.Taken = DateFromName(name)
	}
	return m
}

var (
	nameDate  = regexp.MustCompile(`(?:^|[^0-9])(20[0-9]{2}|19[89][0-9])[-_.]?(0[1-9]|1[0-2])[-_.]?(0[1-9]|[12][0-9]|3[01])(?:[-_ T.]?([01][0-9]|2[0-3])[-_.]?([0-5][0-9])[-_.]?([0-5][0-9]))?(?:[^0-9]|$)`)
	nameDate2 = regexp.MustCompile(`(?i)(?:^|[^0-9])([0-3]?[0-9])[ _-](jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)[a-z]*[ _-]((?:19|20)[0-9]{2})`)
	months    = map[string]time.Month{"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6, "jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12}
)

// DateFromName reads dates that phones and apps put in file names, such as IMG_20170604_061945 or "4 Dec 2016".
func DateFromName(name string) int64 {
	num := func(s string) int { v, _ := strconv.Atoi(s); return v }
	valid := func(t time.Time, y, mo, d int) bool { return t.Year() == y && int(t.Month()) == mo && t.Day() == d }
	if m := nameDate.FindStringSubmatch(name); m != nil {
		y, mo, d := num(m[1]), num(m[2]), num(m[3])
		t := time.Date(y, time.Month(mo), d, num(m[4]), num(m[5]), num(m[6]), 0, time.UTC)
		if valid(t, y, mo, d) && t.Before(time.Now().Add(48*time.Hour)) {
			return t.Unix()
		}
	}
	if m := nameDate2.FindStringSubmatch(name); m != nil {
		y, mo, d := num(m[3]), int(months[strings.ToLower(m[2])]), num(m[1])
		t := time.Date(y, time.Month(mo), d, 12, 0, 0, 0, time.UTC)
		if valid(t, y, mo, d) && t.Before(time.Now().Add(48*time.Hour)) {
			return t.Unix()
		}
	}
	return 0
}

// FindExifTIFF returns the TIFF block inside a JPEG's EXIF segment, or nil.
func FindExifTIFF(b []byte) []byte {
	if len(b) < 4 || b[0] != 0xFF || b[1] != 0xD8 {
		return nil
	}
	for i := 2; i+4 <= len(b) && b[i] == 0xFF; {
		marker, length := b[i+1], int(binary.BigEndian.Uint16(b[i+2:]))
		if marker == 0xDA || length < 2 {
			return nil
		}
		end := min(i+2+length, len(b))
		if marker == 0xE1 && i+10 <= end && string(b[i+4:i+10]) == "Exif\x00\x00" {
			return b[i+10 : end]
		}
		i += 2 + length
	}
	return nil
}

type exifInfo struct {
	taken       int64
	w, h        int
	make, model string
	lat, lon    float64
	gps         bool
}

type tiffReader struct {
	b []byte
	o binary.ByteOrder
}

var tiffTypeSize = map[uint16]int{1: 1, 2: 1, 3: 2, 4: 4, 5: 8, 7: 1, 9: 4, 10: 8}

func (r tiffReader) each(off int, fn func(tag, typ uint16, n uint32, vo int)) {
	if off < 8 || off+2 > len(r.b) {
		return
	}
	count := int(r.o.Uint16(r.b[off:]))
	if count > 512 {
		return
	}
	for i := range count {
		e := off + 2 + i*12
		if e+12 > len(r.b) {
			return
		}
		fn(r.o.Uint16(r.b[e:]), r.o.Uint16(r.b[e+2:]), r.o.Uint32(r.b[e+4:]), e+8)
	}
}

func (r tiffReader) data(typ uint16, n uint32, vo int) []byte {
	size := tiffTypeSize[typ]
	if size == 0 || n == 0 || n > 4096 {
		return nil
	}
	total := size * int(n)
	off := vo
	if total > 4 {
		off = int(r.o.Uint32(r.b[vo:]))
	}
	if off < 0 || off+total > len(r.b) {
		return nil
	}
	return r.b[off : off+total]
}

func (r tiffReader) ascii(typ uint16, n uint32, vo int) string {
	if typ != 2 {
		return ""
	}
	s := strings.TrimRight(string(r.data(typ, n, vo)), "\x00 ")
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	if len(s) > 64 {
		s = s[:64]
	}
	return strings.TrimSpace(s)
}

func (r tiffReader) number(typ uint16, vo int) int {
	d := r.data(typ, 1, vo)
	switch {
	case typ == 3 && len(d) == 2:
		return int(r.o.Uint16(d))
	case typ == 4 && len(d) == 4:
		return int(r.o.Uint32(d))
	}
	return 0
}

func (r tiffReader) rationals(typ uint16, n uint32, vo int) []float64 {
	if typ != 5 {
		return nil
	}
	d := r.data(typ, n, vo)
	var out []float64
	for i := 0; i+8 <= len(d); i += 8 {
		num, den := r.o.Uint32(d[i:]), r.o.Uint32(d[i+4:])
		if den == 0 {
			return nil
		}
		out = append(out, float64(num)/float64(den))
	}
	return out
}

// ParseExif never trusts an offset or count: a damaged or hostile photo just yields fewer details.
func ParseExif(t []byte) exifInfo {
	var x exifInfo
	if len(t) < 8 {
		return x
	}
	r := tiffReader{b: t}
	switch string(t[:2]) {
	case "II":
		r.o = binary.LittleEndian
	case "MM":
		r.o = binary.BigEndian
	default:
		return x
	}
	var exifOff, gpsOff int
	var stamp string
	r.each(int(r.o.Uint32(t[4:])), func(tag, typ uint16, n uint32, vo int) {
		switch tag {
		case 0x010F:
			x.make = r.ascii(typ, n, vo)
		case 0x0110:
			x.model = r.ascii(typ, n, vo)
		case 0x0132:
			stamp = r.ascii(typ, n, vo)
		case 0x8769:
			exifOff = r.number(typ, vo)
		case 0x8825:
			gpsOff = r.number(typ, vo)
		}
	})
	r.each(exifOff, func(tag, typ uint16, n uint32, vo int) {
		switch tag {
		case 0x9003:
			if s := r.ascii(typ, n, vo); s != "" {
				stamp = s
			}
		case 0xA002:
			x.w = r.number(typ, vo)
		case 0xA003:
			x.h = r.number(typ, vo)
		}
	})
	if tm, err := time.Parse("2006:01:02 15:04:05", stamp); err == nil && tm.Year() > 1980 && tm.Before(time.Now().Add(48*time.Hour)) {
		x.taken = tm.Unix()
	}
	var latRef, lonRef string
	var lat, lon []float64
	r.each(gpsOff, func(tag, typ uint16, n uint32, vo int) {
		switch tag {
		case 1:
			latRef = r.ascii(typ, n, vo)
		case 2:
			lat = r.rationals(typ, n, vo)
		case 3:
			lonRef = r.ascii(typ, n, vo)
		case 4:
			lon = r.rationals(typ, n, vo)
		}
	})
	if len(lat) == 3 && len(lon) == 3 {
		la, lo := lat[0]+lat[1]/60+lat[2]/3600, lon[0]+lon[1]/60+lon[2]/3600
		if latRef == "S" {
			la = -la
		}
		if lonRef == "W" {
			lo = -lo
		}
		if (la != 0 || lo != 0) && la >= -90 && la <= 90 && lo >= -180 && lo <= 180 {
			x.lat, x.lon, x.gps = la, lo, true
		}
	}
	return x
}
