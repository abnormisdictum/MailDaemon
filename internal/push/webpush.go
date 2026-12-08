// Package push sends notifications to phones through UnifiedPush gateways
// (such as ntfy). Messages are Web Push messages: encrypted for the phone
// (RFC 8291, aes128gcm), so the gateway sees only ciphertext, and signed
// with this instance's VAPID key (RFC 8292).
package push

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/url"
	"strings"
	"time"
)

var b64 = base64.RawURLEncoding

// decodeB64 accepts base64url with or without padding, and standard base64.
func decodeB64(s string) ([]byte, error) {
	s = strings.TrimRight(strings.TrimSpace(s), "=")
	if b, err := b64.DecodeString(s); err == nil {
		return b, nil
	}
	return base64.RawStdEncoding.DecodeString(s)
}

// Keys are a phone's Web Push keys.
type Keys struct {
	P256dh []byte // uncompressed P-256 point, 65 bytes
	Auth   []byte // 16 bytes
}

// ParseKeys checks and decodes keys as the phone sends them (base64url).
func ParseKeys(p256dh, auth string) (Keys, error) {
	pub, err := decodeB64(p256dh)
	if err != nil {
		return Keys{}, errors.New("p256dh is not base64")
	}
	if _, err := ecdh.P256().NewPublicKey(pub); err != nil {
		return Keys{}, errors.New("p256dh is not a P-256 public key")
	}
	a, err := decodeB64(auth)
	if err != nil || len(a) != 16 {
		return Keys{}, errors.New("auth must be 16 bytes of base64")
	}
	return Keys{P256dh: pub, Auth: a}, nil
}

const recordSize = 4096

// MaxPayload is the most plaintext one message carries: a record of 4096
// bytes less the tag and the delimiter, and gateways such as ntfy accept
// 4096-byte messages including the 86-byte header.
const MaxPayload = recordSize - 86 - 16 - 1

func hmacSHA256(key []byte, parts ...[]byte) []byte {
	m := hmac.New(sha256.New, key)
	for _, p := range parts {
		m.Write(p)
	}
	return m.Sum(nil)
}

// Encrypt makes the body of a Web Push message (RFC 8291, one aes128gcm
// record). salt and the sender key are random unless given (for tests).
func Encrypt(k Keys, plaintext []byte, salt []byte, sender *ecdh.PrivateKey) ([]byte, error) {
	if len(plaintext) > MaxPayload {
		return nil, fmt.Errorf("push message too large: %d bytes", len(plaintext))
	}
	ua, err := ecdh.P256().NewPublicKey(k.P256dh)
	if err != nil {
		return nil, err
	}
	if sender == nil {
		if sender, err = ecdh.P256().GenerateKey(rand.Reader); err != nil {
			return nil, err
		}
	}
	if salt == nil {
		salt = make([]byte, 16)
		if _, err := io.ReadFull(rand.Reader, salt); err != nil {
			return nil, err
		}
	}
	shared, err := sender.ECDH(ua)
	if err != nil {
		return nil, err
	}
	asPublic := sender.PublicKey().Bytes()

	// IKM = HKDF(auth, ecdh_secret, "WebPush: info" || 0 || ua_public || as_public, 32)
	prkKey := hmacSHA256(k.Auth, shared)
	ikm := hmacSHA256(prkKey, []byte("WebPush: info\x00"), k.P256dh, asPublic, []byte{1})
	// CEK and nonce = HKDF(salt, IKM, ...)
	prk := hmacSHA256(salt, ikm)
	cek := hmacSHA256(prk, []byte("Content-Encoding: aes128gcm\x00\x01"))[:16]
	nonce := hmacSHA256(prk, []byte("Content-Encoding: nonce\x00\x01"))[:12]

	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	record := append(append([]byte{}, plaintext...), 2) // 2: the last record, no padding
	header := make([]byte, 0, 86)
	header = append(header, salt...)
	header = binary.BigEndian.AppendUint32(header, recordSize)
	header = append(header, byte(len(asPublic)))
	header = append(header, asPublic...)
	return gcm.Seal(header, nonce, record, nil), nil
}

// Decrypt opens a Web Push message, as the phone does. MailDaemon only
// sends; this is for tests and tools.
func Decrypt(ua *ecdh.PrivateKey, auth, body []byte) ([]byte, error) {
	if len(body) < 21 {
		return nil, errors.New("message too short")
	}
	salt, idlen := body[:16], int(body[20])
	if len(body) < 21+idlen {
		return nil, errors.New("message too short")
	}
	as, err := ecdh.P256().NewPublicKey(body[21 : 21+idlen])
	if err != nil {
		return nil, err
	}
	shared, err := ua.ECDH(as)
	if err != nil {
		return nil, err
	}
	prkKey := hmacSHA256(auth, shared)
	ikm := hmacSHA256(prkKey, []byte("WebPush: info\x00"), ua.PublicKey().Bytes(), as.Bytes(), []byte{1})
	prk := hmacSHA256(salt, ikm)
	block, err := aes.NewCipher(hmacSHA256(prk, []byte("Content-Encoding: aes128gcm\x00\x01"))[:16])
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	plain, err := gcm.Open(nil, hmacSHA256(prk, []byte("Content-Encoding: nonce\x00\x01"))[:12], body[21+idlen:], nil)
	if err != nil {
		return nil, err
	}
	end := len(plain) - 1
	for end >= 0 && plain[end] == 0 { // padding
		end--
	}
	if end < 0 || plain[end] != 2 {
		return nil, errors.New("missing last-record delimiter")
	}
	return plain[:end], nil
}

// VAPID is this instance's application server key (RFC 8292).
type VAPID struct {
	key *ecdsa.PrivateKey
}

// NewVAPID wraps a P-256 key.
func NewVAPID(key *ecdsa.PrivateKey) (*VAPID, error) {
	if key.Curve != elliptic.P256() {
		return nil, errors.New("VAPID key must be P-256")
	}
	return &VAPID{key: key}, nil
}

// PublicKey is the key phones register with, base64url (uncompressed point).
func (v *VAPID) PublicKey() string {
	pub, err := v.key.PublicKey.ECDH()
	if err != nil {
		return ""
	}
	return b64.EncodeToString(pub.Bytes())
}

// Authorization returns the Authorization header value for a push to
// endpoint: "vapid t=<JWT>, k=<public key>".
func (v *VAPID) Authorization(endpoint, subject string, now time.Time) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", err
	}
	claims := map[string]any{"aud": u.Scheme + "://" + u.Host, "exp": now.Add(12 * time.Hour).Unix()}
	if subject != "" {
		claims["sub"] = subject
	}
	head, _ := json.Marshal(map[string]string{"typ": "JWT", "alg": "ES256"})
	body, _ := json.Marshal(claims)
	signed := b64.EncodeToString(head) + "." + b64.EncodeToString(body)
	sum := sha256.Sum256([]byte(signed))
	r, s, err := ecdsa.Sign(rand.Reader, v.key, sum[:])
	if err != nil {
		return "", err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return "vapid t=" + signed + "." + b64.EncodeToString(sig) + ", k=" + v.PublicKey(), nil
}

// verifyVAPID checks a VAPID header against a public key (for tests).
func verifyVAPID(header string, pub *ecdsa.PublicKey) (map[string]any, error) {
	t, _, _ := strings.Cut(strings.TrimPrefix(header, "vapid t="), ",")
	parts := strings.Split(t, ".")
	if len(parts) != 3 {
		return nil, errors.New("malformed JWT")
	}
	sig, err := b64.DecodeString(parts[2])
	if err != nil || len(sig) != 64 {
		return nil, errors.New("malformed signature")
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if !ecdsa.Verify(pub, sum[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		return nil, errors.New("bad signature")
	}
	raw, _ := b64.DecodeString(parts[1])
	var claims map[string]any
	return claims, json.Unmarshal(raw, &claims)
}
