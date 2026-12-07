package auth

import (
	"strings"
	"testing"
	"time"
)

func TestPasswordHashing(t *testing.T) {
	h, err := HashPassword("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, "pbkdf2-sha256$600000$") {
		t.Fatalf("unexpected format %q", h)
	}
	if !VerifyPassword(h, "correct horse battery") {
		t.Fatal("correct password rejected")
	}
	if VerifyPassword(h, "wrong") {
		t.Fatal("wrong password accepted")
	}
	if VerifyPassword("", "not-a-real-password") {
		t.Fatal("dummy hash must never match")
	}
	if VerifyPassword("garbage", "x") {
		t.Fatal("malformed hash accepted")
	}
}

func TestCheckPassword(t *testing.T) {
	if CheckPassword("short", 12) == nil {
		t.Fatal("short password accepted")
	}
	if CheckPassword(strings.Repeat("a", MaxPasswordLen+1), 12) == nil {
		t.Fatal("overlong password accepted")
	}
	if err := CheckPassword("long enough pass", 12); err != nil {
		t.Fatal(err)
	}
}

func TestTokens(t *testing.T) {
	a, ha, _ := NewToken()
	b, _, _ := NewToken()
	if a == b || len(a) < 40 || string(HashToken(a)) != string(ha) {
		t.Fatal("tokens must be random and hash consistently")
	}
}

func TestLimiter(t *testing.T) {
	l := NewLimiter(2, time.Minute)
	l.Fail("ip", "email")
	l.Fail("ip")
	if l.Allow("ip") {
		t.Fatal("limit not enforced")
	}
	if !l.Allow("email") {
		t.Fatal("keys must be independent")
	}
	l.Reset("ip")
	if !l.Allow("ip") {
		t.Fatal("reset failed")
	}
}
