package mfa

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// RFC 6238 appendix B test vectors (SHA-1, truncated to six digits).
func TestTOTPVectors(t *testing.T) {
	secret := b32.EncodeToString([]byte("12345678901234567890"))
	for ts, want := range map[int64]string{59: "287082", 1111111109: "081804", 1234567890: "005924", 2000000000: "279037"} {
		got, err := Code(secret, time.Unix(ts, 0))
		if err != nil || got != want {
			t.Errorf("t=%d: got %q, want %q (%v)", ts, got, want, err)
		}
	}
}

func TestVerifyWindow(t *testing.T) {
	secret, _ := NewSecret()
	now := time.Unix(1_700_000_000, 0)
	for _, d := range []time.Duration{-Period, 0, Period} {
		c, _ := Code(secret, now.Add(d))
		if _, ok := Verify(secret, c[:3]+" "+c[3:], now); !ok {
			t.Errorf("drift %v rejected", d)
		}
	}
	c, _ := Code(secret, now.Add(3*Period))
	if _, ok := Verify(secret, c, now); ok {
		t.Error("code from 90 s in the future accepted")
	}
	if _, ok := Verify(secret, "abc", now); ok {
		t.Error("garbage accepted")
	}
}

func TestRecoveryCodes(t *testing.T) {
	codes, hashes, err := NewRecoveryCodes(10)
	if err != nil || len(codes) != 10 || len(hashes) != 10 {
		t.Fatal(err)
	}
	if HashRecoveryCode(" "+strings.ToUpper(strings.ReplaceAll(codes[3], "-", ""))+" ") != hashes[3] {
		t.Error("normalization failed")
	}
}

// TestQRWrite writes sample codes for an external decoder check (QR_OUT=dir).
func TestQRWrite(t *testing.T) {
	samples := []string{"A", "hello", strings.Repeat("x", 60), URI("MailDaemon", "anna@example.com", "JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP"),
		strings.Repeat("0123456789", 15), strings.Repeat("Z", 300), strings.Repeat("q", 412)}
	for i, s := range samples {
		q, err := EncodeQR([]byte(s))
		if err != nil {
			t.Fatalf("%d: %v", i, err)
		}
		if dir := os.Getenv("QR_OUT"); dir != "" {
			os.WriteFile(filepath.Join(dir, string(rune('a'+i))+".svg"), []byte(q.SVG()), 0o644)
			os.WriteFile(filepath.Join(dir, string(rune('a'+i))+".txt"), []byte(s), 0o644)
		}
	}
	if _, err := EncodeQR(make([]byte, 413)); err == nil {
		t.Error("oversized input accepted")
	}
}
