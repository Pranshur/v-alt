package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"
)

// Talking to the devices of the house on the home network, directly, without their makers' clouds: Broadlink
// infrared remotes (learning a button from a remote, and sending it), and Magic Home light controllers.

// ---- Broadlink ----

var (
	blDefaultKey = []byte{0x09, 0x76, 0x28, 0x34, 0x3f, 0xe9, 0x9e, 0x23, 0x76, 0x5c, 0x15, 0x13, 0xac, 0xcf, 0x8b, 0x02}
	blIV         = []byte{0x56, 0x2e, 0x17, 0x99, 0x6d, 0x09, 0x3d, 0x28, 0xdd, 0xb3, 0xba, 0x69, 0x5a, 0x2e, 0x6f, 0x58}
	errNoCode    = errors.New("no button heard yet")
)

type broadlink struct {
	mu      sync.Mutex
	ip      string
	mac     []byte // as the device sends it
	devtype uint16
	id      uint32
	key     []byte
	count   uint16
}

func newBroadlink(ip string, mac []byte, devtype uint16) *broadlink {
	b := make([]byte, 2)
	_, _ = rand.Read(b)
	return &broadlink{ip: ip, mac: mac, devtype: devtype, key: blDefaultKey, count: binary.LittleEndian.Uint16(b)}
}

func (b *broadlink) crypt(data []byte, enc bool) []byte {
	block, _ := aes.NewCipher(b.key)
	out := make([]byte, len(data))
	if enc {
		cipher.NewCBCEncrypter(block, blIV).CryptBlocks(out, data)
	} else {
		cipher.NewCBCDecrypter(block, blIV).CryptBlocks(out, data)
	}
	return out
}

// packet sends one command and returns the decrypted answer.
func (b *broadlink) packet(cmd uint16, payload []byte) ([]byte, error) {
	b.count = (b.count + 1) | 0x8000
	p := make([]byte, 0x38)
	copy(p, []byte{0x5a, 0xa5, 0xaa, 0x55, 0x5a, 0xa5, 0xaa, 0x55})
	binary.LittleEndian.PutUint16(p[0x24:], b.devtype)
	binary.LittleEndian.PutUint16(p[0x26:], cmd)
	binary.LittleEndian.PutUint16(p[0x28:], b.count)
	for i := 0; i < 6; i++ {
		p[0x2a+i] = b.mac[5-i]
	}
	binary.LittleEndian.PutUint32(p[0x30:], b.id)
	sum := 0xbeaf
	for _, c := range payload {
		sum += int(c)
	}
	binary.LittleEndian.PutUint16(p[0x34:], uint16(sum))
	if pad := (16 - len(payload)%16) % 16; pad > 0 {
		payload = append(payload, make([]byte, pad)...)
	}
	p = append(p, b.crypt(payload, true)...)
	sum = 0xbeaf
	for _, c := range p {
		sum += int(c)
	}
	binary.LittleEndian.PutUint16(p[0x20:], uint16(sum))

	conn, err := net.Dial("udp4", net.JoinHostPort(b.ip, "80"))
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	var resp []byte
	for try := 0; try < 3 && resp == nil; try++ {
		if _, err := conn.Write(p); err != nil {
			return nil, err
		}
		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		buf := make([]byte, 2048)
		n, err := conn.Read(buf)
		if err == nil && n >= 0x38 {
			resp = buf[:n]
		}
	}
	if resp == nil {
		return nil, errors.New("the remote didn't answer")
	}
	if e := int16(binary.LittleEndian.Uint16(resp[0x22:])); e != 0 {
		// -5 (storage empty) and -10 (read error) are how the remotes say no button was heard yet; -7, an expired
		// session, falls through to signing in again.
		if e == -5 || e == -10 {
			return nil, errNoCode
		}
		return nil, fmt.Errorf("the remote said error %d", e)
	}
	if len(resp) <= 0x38 || (len(resp)-0x38)%16 != 0 {
		return nil, nil
	}
	return b.crypt(resp[0x38:], false), nil
}

// auth gets the session key the device uses from then on.
func (b *broadlink) auth() error {
	b.id, b.key = 0, blDefaultKey
	p := make([]byte, 0x50)
	for i := 0x04; i < 0x14; i++ {
		p[i] = 0x31
	}
	p[0x1e], p[0x2d] = 0x01, 0x01
	copy(p[0x30:], "V-alt")
	out, err := b.packet(0x65, p)
	if err != nil {
		return err
	}
	if len(out) < 0x14 {
		return errors.New("the remote didn't accept V-alt")
	}
	b.id = binary.LittleEndian.Uint32(out[0:4])
	b.key = append([]byte(nil), out[0x04:0x14]...)
	return nil
}

// rm sends one remote command (RM mini and RM pro: 2 send, 3 learn, 4 check), signing in first if needed.
func (b *broadlink) rm(cmd uint32, data []byte) ([]byte, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		if b.id == 0 {
			if err := b.auth(); err != nil {
				return nil, err
			}
		}
		payload := make([]byte, 4, 4+len(data))
		binary.LittleEndian.PutUint32(payload, cmd)
		out, err := b.packet(0x6a, append(payload, data...))
		if errors.Is(err, errNoCode) {
			return nil, err
		}
		if err != nil {
			lastErr = err
			b.id = 0 // sign in again and retry once
			continue
		}
		if len(out) > 4 {
			return out[4:], nil
		}
		return nil, nil
	}
	return nil, fmt.Errorf("the remote didn't accept the command: %w", lastErr)
}

func (b *broadlink) send(code []byte) error { _, err := b.rm(2, code); return err }
func (b *broadlink) learn() error           { _, err := b.rm(3, nil); return err }

// heard is the button the remote picked up since learn, or errNoCode.
func (b *broadlink) heard() ([]byte, error) {
	out, err := b.rm(4, nil)
	if err != nil {
		return nil, err
	}
	// The code is padded to the block size: trailing zeros after its end aren't part of it.
	for len(out) > 0 && out[len(out)-1] == 0 {
		out = out[:len(out)-1]
	}
	if len(out) < 4 {
		return nil, errNoCode
	}
	return out, nil
}

// ---- Magic Home ----

// mhPort is the port Magic Home controllers listen on (a test uses its own).
var mhPort = "5577"

type magicHome struct {
	mu      sync.Mutex
	ip      string
	counter byte
	pixels  int     // how many lights the strip has in a row, once asked
	ic      [2]byte // its LED chip and colour order, kept when its length changes
}

type lightState struct {
	On         bool   `json:"on"`
	R, G, B    int    `json:"-"`
	RGB        string `json:"rgb"` // "#rrggbb", as it is now
	Model      int    `json:"model"`
	Reachable  bool   `json:"reachable"`
	Brightness int    `json:"brightness"` // 0 to 100, from the brightest of the three
	Mode       byte   `json:"-"`          // 0x61 one colour; others a pattern or an effect
}

func mhSum(b []byte) byte {
	s := 0
	for _, c := range b {
		s += int(c)
	}
	return byte(s)
}

// wrap puts a message in the frame newer controllers (addressable, model A3) expect; the classic ones take the
// inner message alone, and these take both.
func (m *magicHome) wrap(inner []byte) []byte {
	inner = append(inner, mhSum(inner))
	m.counter++
	f := []byte{0xb0, 0xb1, 0xb2, 0xb3, 0x00, 0x01, 0x01, m.counter, byte(len(inner) >> 8), byte(len(inner))}
	f = append(f, inner...)
	return append(f, mhSum(f))
}

func (m *magicHome) exchange(msgs [][]byte, wantState bool) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(m.ip, mhPort), 3*time.Second)
	if err != nil {
		return nil, errors.New("the light can't be reached")
	}
	defer conn.Close()
	for _, msg := range msgs {
		if _, err := conn.Write(msg); err != nil {
			return nil, err
		}
		time.Sleep(60 * time.Millisecond)
	}
	if !wantState {
		return nil, nil
	}
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, 256)
	n, err := conn.Read(buf)
	if err != nil {
		return nil, errors.New("the light didn't answer")
	}
	return buf[:n], nil
}

// state asks the light how it is now.
func (m *magicHome) state() (lightState, error) {
	q := []byte{0x81, 0x8a, 0x8b}
	b, err := m.exchange([][]byte{append(q, mhSum(q))}, true)
	if err != nil {
		return lightState{}, err
	}
	// A wrapped answer has its frame around the 14 bytes.
	if i := strings.Index(string(b), "\x81"); i > 0 {
		b = b[i:]
	}
	if len(b) < 14 || b[0] != 0x81 {
		return lightState{}, errors.New("the light's answer wasn't understood")
	}
	st := lightState{Reachable: true, Model: int(b[1]), On: b[2] == 0x23, Mode: b[3], R: int(b[6]), G: int(b[7]), B: int(b[8])}
	st.RGB = fmt.Sprintf("#%02x%02x%02x", st.R, st.G, st.B)
	mx := max(st.R, st.G, st.B)
	st.Brightness = mx * 100 / 255
	return st, nil
}

func (m *magicHome) power(on bool) error {
	b := byte(0x24)
	if on {
		b = 0x23
	}
	_, err := m.exchange([][]byte{m.wrap([]byte{0x71, b, 0x0f})}, false)
	return err
}

// colour sets a fixed colour; brightness is the colour scaled, as these strips have no separate dimmer.
func (m *magicHome) colour(r, g, b int) error {
	msg := []byte{0x41, 0x01, byte(r), byte(g), byte(b), 0, 0, 0, 0x60, 0xff, 0, 0}
	_, err := m.exchange([][]byte{m.wrap(msg)}, false)
	return err
}

// Addressable strips (model A3) light each of their LEDs on its own: a row of colours, still or moving, or one of
// the controller's own effects.

// strip asks how many LEDs the strip has in a row: the pattern sent is that long. A strip set up as several
// segments repeats it along each.
func (m *magicHome) strip() (int, error) {
	if m.pixels > 0 && m.ic[0] != 0 {
		return m.pixels, nil
	}
	b, err := m.exchange([][]byte{m.wrap([]byte{0x63, 0x12, 0x21, 0x0f})}, true)
	if err != nil {
		return 0, err
	}
	i := strings.Index(string(b), "\x00\x63")
	if i < 0 || len(b) < i+6 {
		return 0, errors.New("the light's answer wasn't understood")
	}
	n := int(b[i+2])<<8 | int(b[i+3])
	if n < 1 || n > 300 {
		return 0, errors.New("the light's answer wasn't understood")
	}
	if len(b) >= i+8 {
		m.ic = [2]byte{b[i+6], b[i+7]}
	}
	m.pixels = n
	return n, nil
}

// setStrip tells the controller how many LEDs the strip has, as one piece, so a pattern runs its whole length.
func (m *magicHome) setStrip(n int) error {
	if n < 1 || n > 300 {
		return errors.New("A strip has between 1 and 300 lights.")
	}
	if m.ic[0] == 0 {
		if _, err := m.strip(); err != nil {
			return err
		}
	}
	// The same chip and colour order as before; music mode the same length.
	msg := []byte{0x62, byte(n >> 8), byte(n), 0x00, 0x01, m.ic[0], m.ic[1], byte(min(n, 150)), 0x01, 0xf0}
	if _, err := m.exchange([][]byte{m.wrap(msg)}, false); err != nil {
		return err
	}
	m.pixels = n
	return nil
}

// Ways a row of colours can move.
var stripMotions = map[string]byte{"still": 1, "flow": 2, "strobe": 3, "jump": 4, "breathe": 5}

// row lights the strip LED by LED; motion is how it moves, speed 1 to 100.
func (m *magicHome) row(px [][3]byte, motion byte, speed int) error {
	n := len(px)
	msg := []byte{0x59, byte((9 + n*3) >> 8), byte(9 + n*3)}
	for _, p := range px {
		msg = append(msg, p[0], p[1], p[2])
	}
	msg = append(msg, 0x00, 0x1e, motion, byte(min(max(speed, 1), 100)), 0x00)
	_, err := m.exchange([][]byte{m.wrap(msg)}, false)
	return err
}

// effect runs one of the controller's own effects, 1 to 100, at a speed and brightness, each 1 to 100.
func (m *magicHome) effect(n, speed, level int) error {
	q := []byte{0x42, byte(n), byte(min(max(speed, 1), 100)), byte(min(max(level, 1), 100))}
	_, err := m.exchange([][]byte{m.wrap(q)}, false)
	return err
}

// ---- Finding them ----

type foundDevice struct {
	Kind    string `json:"kind"` // "light" or "remote"
	IP      string `json:"ip"`
	MAC     string `json:"mac"`
	Model   string `json:"model"`
	DevType uint16 `json:"devtype,omitempty"`
	Locked  bool   `json:"locked,omitempty"`
}

// discover asks the home network who's there, for a few seconds.
func discover() []foundDevice {
	var out []foundDevice
	var mu sync.Mutex
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		c, err := net.ListenUDP("udp4", &net.UDPAddr{})
		if err != nil {
			return
		}
		defer c.Close()
		for i := 0; i < 3; i++ {
			_, _ = c.WriteToUDP([]byte("HF-A11ASSISTHREAD"), &net.UDPAddr{IP: net.IPv4bcast, Port: 48899})
			time.Sleep(150 * time.Millisecond)
		}
		_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
		buf := make([]byte, 512)
		seen := map[string]bool{}
		for {
			n, _, err := c.ReadFromUDP(buf)
			if err != nil {
				return
			}
			parts := strings.Split(string(buf[:n]), ",")
			if len(parts) >= 3 && !seen[parts[1]] {
				seen[parts[1]] = true
				mu.Lock()
				out = append(out, foundDevice{Kind: "light", IP: parts[0], MAC: strings.ToLower(parts[1]), Model: parts[2]})
				mu.Unlock()
			}
		}
	}()
	go func() {
		defer wg.Done()
		c, err := net.ListenUDP("udp4", &net.UDPAddr{})
		if err != nil {
			return
		}
		defer c.Close()
		p := make([]byte, 0x30)
		now := time.Now()
		binary.LittleEndian.PutUint16(p[0x0c:], uint16(now.Year()))
		p[0x0e], p[0x0f], p[0x10], p[0x11], p[0x12], p[0x13] = byte(now.Minute()), byte(now.Hour()), byte(now.Year()%100), byte(now.Weekday()), byte(now.Day()), byte(now.Month())
		binary.LittleEndian.PutUint16(p[0x1c:], uint16(c.LocalAddr().(*net.UDPAddr).Port))
		p[0x26] = 6
		sum := 0xbeaf
		for _, b := range p {
			sum += int(b)
		}
		binary.LittleEndian.PutUint16(p[0x20:], uint16(sum))
		for i := 0; i < 3; i++ {
			_, _ = c.WriteToUDP(p, &net.UDPAddr{IP: net.IPv4bcast, Port: 80})
			time.Sleep(150 * time.Millisecond)
		}
		_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
		buf := make([]byte, 1024)
		seen := map[string]bool{}
		for {
			n, a, err := c.ReadFromUDP(buf)
			if err != nil {
				return
			}
			if n < 0x40 || seen[a.IP.String()] {
				continue
			}
			seen[a.IP.String()] = true
			m := buf[0x3a:0x40]
			mu.Lock()
			out = append(out, foundDevice{Kind: "remote", IP: a.IP.String(), MAC: fmt.Sprintf("%x", []byte{m[5], m[4], m[3], m[2], m[1], m[0]}),
				Model: broadlinkModel(binary.LittleEndian.Uint16(buf[0x34:])), DevType: binary.LittleEndian.Uint16(buf[0x34:]), Locked: n > 0x7f && buf[0x7f] != 0})
			mu.Unlock()
		}
	}()
	wg.Wait()
	return out
}

func broadlinkModel(t uint16) string {
	switch t {
	case 0x2737, 0x278f, 0x27c2, 0x27c7, 0x27cc, 0x27cd, 0x27d0, 0x27d1, 0x27d3, 0x27de:
		return "RM mini 3"
	case 0x2712, 0x272a, 0x273d, 0x277c, 0x2783, 0x2787, 0x278b, 0x279d, 0x27a1, 0x27a6, 0x27a9:
		return "RM pro"
	}
	return fmt.Sprintf("Broadlink 0x%04x", t)
}
