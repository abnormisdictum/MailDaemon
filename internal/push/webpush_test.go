package push

import (
	"bytes"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"testing"
	"time"
)

func mustB64(t *testing.T, s string) []byte {
	t.Helper()
	b, err := decodeB64(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestRFC8291Example encrypts the example of RFC 8291, section 5, and must
// produce its exact message.
func TestRFC8291Example(t *testing.T) {
	sender, err := ecdh.P256().NewPrivateKey(mustB64(t, "yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw"))
	if err != nil {
		t.Fatal(err)
	}
	keys, err := ParseKeys("BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4", "BTBZMqHH6r4Tts7J_aSIgg")
	if err != nil {
		t.Fatal(err)
	}
	got, err := Encrypt(keys, []byte("When I grow up, I want to be a watermelon"), mustB64(t, "DGv6ra1nlYgDCS1FRnbzlw"), sender)
	if err != nil {
		t.Fatal(err)
	}
	want := mustB64(t, "DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPTpK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN")
	if !bytes.Equal(got, want) {
		t.Fatalf("encrypted message differs from RFC 8291:\n got %x\nwant %x", got, want)
	}
}

func TestEncryptRoundTripAndVAPID(t *testing.T) {
	ua, _ := ecdh.P256().GenerateKey(rand.Reader)
	auth := make([]byte, 16)
	rand.Read(auth)
	keys := Keys{P256dh: ua.PublicKey().Bytes(), Auth: auth}
	msg := bytes.Repeat([]byte("x"), MaxPayload)
	body, err := Encrypt(keys, msg, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(body) > 4096 {
		t.Fatalf("a full message is %d bytes, more than gateways accept", len(body))
	}
	plain, err := Decrypt(ua, auth, body)
	if err != nil || !bytes.Equal(plain, msg) {
		t.Fatal("round trip failed")
	}
	if _, err := Encrypt(keys, append(msg, 'y'), nil, nil); err == nil {
		t.Fatal("an oversized message was accepted")
	}

	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	v, _ := NewVAPID(key)
	h, err := v.Authorization("https://ntfy.example.com/upABC?up=1", "https://mail.example.com", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	claims, err := verifyVAPID(h, &key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	if claims["aud"] != "https://ntfy.example.com" || claims["sub"] != "https://mail.example.com" {
		t.Fatalf("claims: %v", claims)
	}
	if _, err := ParseKeys("bm90IGEga2V5", "BTBZMqHH6r4Tts7J_aSIgg"); err == nil {
		t.Fatal("a bad public key was accepted")
	}
}
