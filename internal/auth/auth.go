// Package auth provides password hashing, session tokens and login rate
// limiting, using only the Go standard library.
package auth

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
)

// PBKDF2-HMAC-SHA256 with 600,000 iterations is OWASP's current recommendation
// for PBKDF2. The algorithm and cost are stored in each hash, so they can be
// raised (or replaced) later without invalidating existing passwords.
const (
	iterations = 600_000
	saltLen    = 16
	keyLen     = 32
	scheme     = "pbkdf2-sha256"
)

// MaxPasswordLen bounds input size.
const MaxPasswordLen = 256

var b64 = base64.RawStdEncoding

// HashPassword returns an encoded hash of password.
func HashPassword(password string) (string, error) {
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	dk, err := pbkdf2.Key(sha256.New, password, salt, iterations, keyLen)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s$%d$%s$%s", scheme, iterations, b64.EncodeToString(salt), b64.EncodeToString(dk)), nil
}

// dummyHash is verified against when a user does not exist, so that response
// time does not reveal which email addresses have accounts.
var dummyHash, _ = HashPassword("not-a-real-password")

// VerifyPassword reports whether password matches encoded. An empty encoded
// value is checked against a dummy hash, taking the same time as a real check.
func VerifyPassword(encoded, password string) bool {
	if encoded == "" {
		verify(dummyHash, password)
		return false
	}
	return verify(encoded, password)
}

func verify(encoded, password string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 4 || parts[0] != scheme {
		return false
	}
	iter, err := strconv.Atoi(parts[1])
	if err != nil || iter < 1 {
		return false
	}
	salt, err1 := b64.DecodeString(parts[2])
	want, err2 := b64.DecodeString(parts[3])
	if err1 != nil || err2 != nil {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, password, salt, iter, len(want))
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(got, want) == 1
}

// CheckPassword enforces the password policy.
func CheckPassword(password string, minLen int) error {
	n := len([]rune(password))
	switch {
	case n < minLen:
		return fmt.Errorf("Password must be at least %d characters.", minLen)
	case len(password) > MaxPasswordLen:
		return fmt.Errorf("Password must be at most %d bytes.", MaxPasswordLen)
	}
	return nil
}

// NewToken returns a random URL-safe token (256 bits) and its SHA-256 hash.
// Only the hash is stored, so a database leak does not reveal live sessions.
func NewToken() (token string, hash []byte, err error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", nil, err
	}
	token = base64.RawURLEncoding.EncodeToString(b)
	return token, HashToken(token), nil
}

// HashToken hashes a token for lookup.
func HashToken(token string) []byte {
	h := sha256.Sum256([]byte(token))
	return h[:]
}

// ErrRateLimited is returned when too many attempts were made.
var ErrRateLimited = errors.New("too many attempts")

// Limiter counts failures per key within a window. It is in-memory, which is
// enough for a single instance.
type Limiter struct {
	mu     sync.Mutex
	max    int
	window time.Duration
	hits   map[string][]time.Time
}

// NewLimiter allows max failures per key within window.
func NewLimiter(max int, window time.Duration) *Limiter {
	return &Limiter{max: max, window: window, hits: map[string][]time.Time{}}
}

// Allow reports whether every key is under the limit.
func (l *Limiter) Allow(keys ...string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	for _, k := range keys {
		if len(l.prune(k, now)) >= l.max {
			return false
		}
	}
	return true
}

// Fail records a failure for every key.
func (l *Limiter) Fail(keys ...string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	for _, k := range keys {
		l.hits[k] = append(l.prune(k, now), now)
	}
	if len(l.hits) > 10_000 { // bound memory under attack
		for k := range l.hits {
			if len(l.prune(k, now)) == 0 {
				delete(l.hits, k)
			}
		}
	}
}

// Reset clears a key after a success.
func (l *Limiter) Reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.hits, key)
}

func (l *Limiter) prune(k string, now time.Time) []time.Time {
	h := l.hits[k]
	i := 0
	for i < len(h) && now.Sub(h[i]) > l.window {
		i++
	}
	h = h[i:]
	if len(h) == 0 {
		delete(l.hits, k)
		return nil
	}
	l.hits[k] = h
	return h
}
