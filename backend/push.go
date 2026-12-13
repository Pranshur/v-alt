package main

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"vault/helpers"
)

// Phone alerts use standard Web Push: no account, and the message is encrypted so that only the phone can read it.

type pushKeys struct {
	Public  string `json:"public"`
	Private string `json:"private"`
}

type subscription struct {
	Endpoint string `json:"endpoint"`
	P256dh   string `json:"p256dh"`
	Auth     string `json:"auth"`
}

var b64 = base64.RawURLEncoding

func loadOrCreateKeys(state string) (pushKeys, error) {
	p := filepath.Join(state, "vapid.json")
	var k pushKeys
	data, err := os.ReadFile(p)
	if err == nil {
		return k, json.Unmarshal(data, &k)
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return k, err
	}
	priv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return k, err
	}
	k = pushKeys{Public: b64.EncodeToString(priv.PublicKey().Bytes()), Private: b64.EncodeToString(priv.Bytes())}
	data, _ = json.Marshal(k)
	return k, helpers.WriteFileAtomic(p, data, 0o600)
}

func loadSubscriptions(state string) []subscription {
	var subs []subscription
	helpers.ReadJSONFile(filepath.Join(state, "push.json"), &subs)
	return subs
}

func saveSubscriptions(state string, subs []subscription) error {
	data, err := json.Marshal(subs)
	if err != nil {
		return err
	}
	return helpers.WriteFileAtomic(filepath.Join(state, "push.json"), data, 0o600)
}

// Only real push services: this stops a stored address from making the Pi call somewhere else.
func validEndpoint(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" {
		return false
	}
	h := strings.ToLower(u.Hostname())
	if h == "fcm.googleapis.com" || h == "updates.push.services.mozilla.com" || h == "web.push.apple.com" {
		return true
	}
	return strings.HasSuffix(h, ".notify.windows.com")
}

func (s *server) handlePushKey(w http.ResponseWriter, r *http.Request) error {
	s.pushMu.Lock()
	defer s.pushMu.Unlock()
	k, err := loadOrCreateKeys(s.cfg.state)
	if err != nil {
		return err
	}
	helpers.WriteJSON(w, map[string]any{"key": k.Public, "count": len(loadSubscriptions(s.cfg.state))})
	return nil
}

func (s *server) handlePushSubscribe(w http.ResponseWriter, r *http.Request) error {
	var sub subscription
	if err := helpers.ReadJSON(r, &sub); err != nil {
		return err
	}
	bad := httpError{Code: http.StatusBadRequest, Msg: "That subscription isn't valid."}
	if !validEndpoint(sub.Endpoint) {
		return bad
	}
	pub, err := b64.DecodeString(sub.P256dh)
	if err != nil {
		return bad
	}
	if _, err := ecdh.P256().NewPublicKey(pub); err != nil {
		return bad
	}
	if auth, err := b64.DecodeString(sub.Auth); err != nil || len(auth) != 16 {
		return bad
	}
	s.pushMu.Lock()
	defer s.pushMu.Unlock()
	subs := []subscription{sub}
	for _, old := range loadSubscriptions(s.cfg.state) {
		if old.Endpoint != sub.Endpoint && len(subs) < 8 {
			subs = append(subs, old)
		}
	}
	if err := saveSubscriptions(s.cfg.state, subs); err != nil {
		return err
	}
	helpers.WriteJSON(w, map[string]bool{"ok": true})
	return nil
}

func (s *server) handlePushUnsubscribe(w http.ResponseWriter, r *http.Request) error {
	var req struct{ Endpoint string }
	if err := helpers.ReadJSON(r, &req); err != nil {
		return err
	}
	s.pushMu.Lock()
	defer s.pushMu.Unlock()
	subs := []subscription{}
	for _, old := range loadSubscriptions(s.cfg.state) {
		if old.Endpoint != req.Endpoint {
			subs = append(subs, old)
		}
	}
	if err := saveSubscriptions(s.cfg.state, subs); err != nil {
		return err
	}
	helpers.WriteJSON(w, map[string]bool{"ok": true})
	return nil
}

func (s *server) handlePushTest(w http.ResponseWriter, r *http.Request) error {
	// Written in place, not replaced: the path unit watching it reacts to a write, not to a new file put over it.
	if err := os.WriteFile(filepath.Join(s.cfg.state, "push-test"), []byte("1"), 0o644); err != nil {
		return err
	}
	helpers.WriteJSON(w, map[string]bool{"ok": true})
	return nil
}

// encryptPush is the aes128gcm message format of RFC 8188, keyed as RFC 8291 describes.
func encryptPush(plain, uaPublic, authSecret []byte) ([]byte, error) {
	peer, err := ecdh.P256().NewPublicKey(uaPublic)
	if err != nil {
		return nil, err
	}
	as, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	shared, err := as.ECDH(peer)
	if err != nil {
		return nil, err
	}
	asPublic := as.PublicKey().Bytes()
	ikm, err := hkdf.Key(sha256.New, shared, authSecret, "WebPush: info\x00"+string(uaPublic)+string(asPublic), 32)
	if err != nil {
		return nil, err
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	cek, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, err
	}
	nonce, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	out.Write(salt)
	_ = binary.Write(&out, binary.BigEndian, uint32(4096))
	out.WriteByte(byte(len(asPublic)))
	out.Write(asPublic)
	out.Write(gcm.Seal(nil, nonce, append(bytes.Clone(plain), 2), nil))
	return out.Bytes(), nil
}

func vapidHeader(endpoint, subject string, k pushKeys) (string, error) {
	raw, err := b64.DecodeString(k.Private)
	if err != nil {
		return "", err
	}
	key, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), raw)
	if err != nil {
		return "", err
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", err
	}
	claims, _ := json.Marshal(map[string]any{"aud": u.Scheme + "://" + u.Host, "exp": time.Now().Add(12 * time.Hour).Unix(), "sub": subject})
	signing := b64.EncodeToString([]byte(`{"typ":"JWT","alg":"ES256"}`)) + "." + b64.EncodeToString(claims)
	digest := sha256.Sum256([]byte(signing))
	r, s, err := ecdsa.Sign(rand.Reader, key, digest[:])
	if err != nil {
		return "", err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return fmt.Sprintf("vapid t=%s.%s, k=%s", signing, b64.EncodeToString(sig), k.Public), nil
}

// sendPush delivers one message to every registered device and forgets any the push service says are gone.
func sendPush(state, subject string, payload any, urgent bool) (sent int, err error) {
	subs := loadSubscriptions(state)
	if len(subs) == 0 {
		return 0, nil
	}
	keys, err := loadOrCreateKeys(state)
	if err != nil {
		return 0, err
	}
	plain, err := json.Marshal(payload)
	if err != nil {
		return 0, err
	}
	client := &http.Client{Timeout: 20 * time.Second}
	keep := subs[:0:0]
	for _, sub := range subs {
		if !validEndpoint(sub.Endpoint) {
			continue
		}
		keep = append(keep, sub)
		pub, e1 := b64.DecodeString(sub.P256dh)
		auth, e2 := b64.DecodeString(sub.Auth)
		if e1 != nil || e2 != nil {
			continue
		}
		body, e := encryptPush(plain, pub, auth)
		if e != nil {
			err = e
			continue
		}
		header, e := vapidHeader(sub.Endpoint, subject, keys)
		if e != nil {
			err = e
			continue
		}
		req, e := http.NewRequest("POST", sub.Endpoint, bytes.NewReader(body))
		if e != nil {
			err = e
			continue
		}
		req.Header.Set("Authorization", header)
		req.Header.Set("Content-Encoding", "aes128gcm")
		req.Header.Set("Content-Type", "application/octet-stream")
		req.Header.Set("TTL", "86400")
		if urgent {
			req.Header.Set("Urgency", "high")
		}
		res, e := client.Do(req)
		if e != nil {
			err = e
			continue
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
		res.Body.Close()
		switch {
		case res.StatusCode == 404 || res.StatusCode == 410:
			keep = keep[:len(keep)-1]
		case res.StatusCode >= 300:
			err = fmt.Errorf("push service answered %d", res.StatusCode)
		default:
			sent++
		}
	}
	if len(keep) != len(subs) {
		_ = saveSubscriptions(state, keep)
	}
	return sent, err
}
