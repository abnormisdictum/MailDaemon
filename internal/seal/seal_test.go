package seal

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRoundTrip(t *testing.T) {
	dir := t.TempDir()
	s, err := LoadOrCreate(dir)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, keyFile))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("key file must exist with mode 0600: %v %v", info, err)
	}
	sealed, err := s.Seal("sk-secret", "platform:ai.localai_api_key")
	if err != nil {
		t.Fatal(err)
	}
	// Reloading the same key must decrypt.
	s2, err := LoadOrCreate(dir)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s2.Open(sealed, "platform:ai.localai_api_key")
	if err != nil || got != "sk-secret" {
		t.Fatalf("got %q, %v", got, err)
	}
	if _, err := s2.Open(sealed, "platform:other"); err == nil {
		t.Fatal("ciphertext must be bound to its context")
	}
	other, _ := New(make([]byte, 32))
	if _, err := other.Open(sealed, "platform:ai.localai_api_key"); err == nil {
		t.Fatal("wrong key must fail")
	}
}
