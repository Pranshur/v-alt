package home

import (
	"encoding/base64"
	"slices"
	"strings"
)

// Working out an AC's codes instead of learning every one. An AC remote sends its whole setting as one short
// message of bytes, the same layout every time: a byte for the temperature, one for the fan, flags for swing and
// power, some that are only the remote's clock, and a checksum. From the codes learned, Vault finds which byte is
// which; a setting not learned is then made from a learned one, changing only those bytes, in the learned code's own
// pulses. It's trusted only when it remakes the learned codes exactly.

// irFrame is a Broadlink infrared code read as the bytes it carries: where each bit's space is in the code, and the
// two lengths a space has.
type irFrame struct {
	code      []byte // the Broadlink code
	spaceAt   []int  // the offset in code of each data bit's space
	bytes     []byte // the message, first bit of each byte sent first
	zero, one byte   // a 0's and a 1's space, as the code writes them
}

// readFrame reads a learned code as its message: pairs of a pulse and a gap, a long gap a 1, up to the first
// very long gap, which ends the message.
func readFrame(b64 string) (irFrame, bool) {
	code, err := base64.StdEncoding.DecodeString(b64)
	if err != nil || len(code) < 8 || code[0] != 0x26 {
		return irFrame{}, false
	}
	n := int(code[2]) | int(code[3])<<8
	type tok struct {
		at  int
		val int
	}
	var toks []tok
	for i := 4; i < 4+n && i < len(code); i++ {
		v, at := int(code[i]), i
		if v == 0 {
			if i+2 >= len(code) {
				break
			}
			v = int(code[i+1])<<8 | int(code[i+2])
			i += 2
		}
		toks = append(toks, tok{at, v})
	}
	// In the code's units (about 30.5 µs): a gap over about 1.5 ms is a 1, over about 5 ms ends the message.
	const oneOver, endOver = 46, 150
	f := irFrame{code: code}
	var bits []byte
	for i := 0; i+1 < len(toks); i += 2 {
		gap := toks[i+1]
		if gap.val > endOver || len(bits) >= 256 {
			break
		}
		if code[gap.at] == 0 { // a long gap written in three bytes isn't a data bit this layout can change
			return irFrame{}, false
		}
		bit := byte(0)
		if gap.val > oneOver {
			bit = 1
			f.one = byte(gap.val)
		} else {
			f.zero = byte(gap.val)
		}
		bits = append(bits, bit)
		f.spaceAt = append(f.spaceAt, gap.at)
	}
	if len(bits) < 32 || f.zero == 0 || f.one == 0 {
		return irFrame{}, false
	}
	for i := 0; i+8 <= len(bits); i += 8 {
		var v byte
		for k := 0; k < 8; k++ {
			v = v<<1 | bits[i+k]
		}
		f.bytes = append(f.bytes, v)
	}
	return f, true
}

// with is the code with its message changed to msg, in the same pulses.
func (f irFrame) with(msg []byte) string {
	code := slices.Clone(f.code)
	for i, at := range f.spaceAt {
		if i/8 >= len(msg) {
			break
		}
		if msg[i/8]>>(7-i%8)&1 == 1 {
			code[at] = f.one
		} else {
			code[at] = f.zero
		}
	}
	return base64.StdEncoding.EncodeToString(code)
}

// acLayout is what Vault found out about one AC's messages.
type acLayout struct {
	size     int
	tempAt   int // the byte that is the temperature, plus tempBase
	tempBase int
	fanAt    int               // the byte that depends only on the fan speed (and mode)
	fanVals  map[string]byte   // its value for each mode and fan, "cool/auto"
	free     []int             // bytes that change with nothing set (the remote's clock): copied as they are
	swing    map[string][]byte // what turning each swing on changes, as a mask to XOR, by swing
	checked  int               // learned codes remade exactly from others
}

func ones(b []byte) byte {
	var s int
	for _, x := range b {
		s += int(x)
	}
	return byte(^s)
}

// layoutOf works out an AC's layout from its learned codes, or says it can't.
func layoutOf(a homeAC) (*acLayout, bool) {
	type sample struct {
		mode, fan, swing string
		temp             int
		f                irFrame
	}
	var all []sample
	for k, c := range a.Codes {
		base, swing, _ := strings.Cut(k, "@")
		parts := strings.Split(base, "/")
		if len(parts) != 3 {
			continue
		}
		t := 0
		for _, ch := range parts[2] {
			t = t*10 + int(ch-'0')
		}
		f, ok := readFrame(c)
		if !ok {
			continue
		}
		all = append(all, sample{parts[0], parts[1], swing, t, f})
	}
	if len(all) < 6 {
		return nil, false
	}
	// The usual message length, and those with a good checksum (the last byte, ones' complement of the rest).
	size := len(all[0].f.bytes)
	var good []sample
	for _, s := range all {
		b := s.f.bytes
		if len(b) == size && ones(b[:size-1]) == b[size-1] {
			good = append(good, s)
		}
	}
	if len(good) < len(all)*3/4 {
		return nil, false
	}
	L := &acLayout{size: size, tempAt: -1, fanAt: -1, fanVals: map[string]byte{}, swing: map[string][]byte{}}
	plain := slices.DeleteFunc(slices.Clone(good), func(s sample) bool { return s.swing != "" })
	// The temperature: the byte that is always the temperature plus the same number.
	for i := 0; i < size-1 && L.tempAt < 0; i++ {
		base := int(plain[0].f.bytes[i]) - plain[0].temp
		if slices.IndexFunc(plain, func(s sample) bool { return int(s.f.bytes[i])-s.temp != base }) < 0 {
			L.tempAt, L.tempBase = i, base
		}
	}
	// The fan: the byte, other than the temperature, that is the same whenever the mode and fan are, and differs
	// between fan speeds.
	for i := 0; i < size-1 && L.fanAt < 0; i++ {
		if i == L.tempAt {
			continue
		}
		vals, ok := map[string]byte{}, true
		for _, s := range plain {
			k := s.mode + "/" + s.fan
			if v, seen := vals[k]; seen && v != s.f.bytes[i] {
				ok = false
				break
			}
			vals[k] = s.f.bytes[i]
		}
		distinct := map[byte]bool{}
		for _, v := range vals {
			distinct[v] = true
		}
		if ok && len(distinct) == len(vals) && len(vals) > 1 {
			L.fanAt, L.fanVals = i, vals
		}
	}
	if L.tempAt < 0 || L.fanAt < 0 {
		return nil, false
	}
	// The clock: bytes that differ between codes for the same mode and fan other than the temperature byte.
	for i := 0; i < size-1; i++ {
		if i == L.tempAt || i == L.fanAt {
			continue
		}
		v := plain[0].f.bytes[i]
		if slices.IndexFunc(plain, func(s sample) bool { return s.f.bytes[i] != v }) >= 0 {
			L.free = append(L.free, i)
		}
	}
	// Swing: what a swing code changes from the same setting without it, outside the clock and the checksum.
	for _, s := range good {
		if s.swing == "" || L.swing[s.swing] != nil {
			continue
		}
		j := slices.IndexFunc(plain, func(p sample) bool { return p.mode == s.mode && p.fan == s.fan && p.temp == s.temp })
		if j < 0 {
			continue
		}
		mask := make([]byte, size)
		for i := 0; i < size-1; i++ {
			if !slices.Contains(L.free, i) {
				mask[i] = s.f.bytes[i] ^ plain[j].f.bytes[i]
			}
		}
		L.swing[s.swing] = mask
	}
	// Trusted only if it remakes what was learned: each code from another of a different temperature and fan.
	for _, s := range good {
		from := slices.IndexFunc(good, func(o sample) bool { return o.temp != s.temp && o.fan != s.fan && o.mode == s.mode && o.swing == "" })
		if from < 0 {
			continue
		}
		msg, ok := L.make(good[from].f.bytes, s.mode, s.fan, s.temp, s.swing)
		if !ok {
			return nil, false
		}
		for i := range msg {
			if i != size-1 && !slices.Contains(L.free, i) && msg[i] != s.f.bytes[i] {
				return nil, false
			}
		}
		L.checked++
	}
	return L, L.checked >= 5
}

// make is a message for a setting, from another one's: its temperature and fan bytes, swing, and checksum.
func (L *acLayout) make(from []byte, mode, fan string, temp int, swing string) ([]byte, bool) {
	fv, ok := L.fanVals[mode+"/"+fan]
	if !ok || len(from) != L.size {
		return nil, false
	}
	msg := slices.Clone(from)
	msg[L.tempAt] = byte(temp + L.tempBase)
	msg[L.fanAt] = fv
	// It's made from a code without swing, so swing is only ever turned on here.
	if swing != "" {
		mask, ok := L.swing[swing]
		if !ok {
			return nil, false
		}
		for i, m := range mask {
			msg[i] ^= m
		}
	}
	msg[L.size-1] = ones(msg[:L.size-1])
	return msg, true
}

// wellRecorded says whether a learned code reads as a whole message with a good checksum. Codes in another layout
// say yes: only one that reads as this kind of message and fails its own checksum is known to be bad.
func wellRecorded(b64 string) bool {
	f, ok := readFrame(b64)
	if !ok || len(f.bytes) < 4 {
		return true
	}
	return ones(f.bytes[:len(f.bytes)-1]) == f.bytes[len(f.bytes)-1] || len(f.bytes) != 10
}

// generate makes the code for a setting that wasn't learned, from one that was, if this AC's layout is known.
func (a homeAC) generate(s acState) (string, bool) {
	if !s.Power || s.Mode == "fan" || s.Mode == "turbo" {
		return "", false
	}
	L, ok := layoutOf(a)
	if !ok {
		return "", false
	}
	// From a code without swing, of the same mode, preferably the same fan.
	var from irFrame
	found := false
	for _, pref := range []string{s.Fan, ""} {
		for k, c := range a.Codes {
			if strings.Contains(k, "@") || !strings.HasPrefix(k, s.Mode+"/"+pref) {
				continue
			}
			if f, ok := readFrame(c); ok && len(f.bytes) == L.size && ones(f.bytes[:L.size-1]) == f.bytes[L.size-1] {
				from, found = f, true
				break
			}
		}
		if found {
			break
		}
	}
	if !found {
		return "", false
	}
	msg, ok := L.make(from.bytes, s.Mode, s.Fan, s.Temp, s.Swing)
	if !ok {
		return "", false
	}
	return from.with(msg), true
}
