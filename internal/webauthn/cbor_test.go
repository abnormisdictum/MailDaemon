package webauthn

import "testing"

func TestCBOR(t *testing.T) {
	// {"fmt": "none", 1: h'0102', -3: "x", "a": [true, null]}
	in := []byte{0xa4, 0x63, 'f', 'm', 't', 0x64, 'n', 'o', 'n', 'e', 0x01, 0x42, 1, 2, 0x22, 0x61, 'x', 0x61, 'a', 0x82, 0xf5, 0xf6}
	v, n, err := cborDecode(in)
	m, _ := v.(map[any]any)
	if err != nil || n != len(in) || m["fmt"] != "none" || m[int64(-3)] != "x" || len(m[int64(1)].([]byte)) != 2 || len(m["a"].([]any)) != 2 {
		t.Fatalf("got %#v %d %v", v, n, err)
	}
	for _, bad := range [][]byte{{0x9f, 0xff}, {0x5a, 0xff, 0xff, 0xff, 0xff}, {0xa1, 0x40, 0x00}, {}} {
		if _, _, err := cborDecode(bad); err == nil {
			t.Errorf("accepted %x", bad)
		}
	}
}

func FuzzCBOR(f *testing.F) {
	f.Add([]byte{0xa2, 0x63, 'f', 'm', 't', 0x64, 'n', 'o', 'n', 'e', 0x01, 0x42, 1, 2})
	f.Add([]byte{0x9f, 0xff})
	f.Fuzz(func(t *testing.T, b []byte) {
		cborDecode(b)
		parseAuthData(b)
		parseKey(b)
	})
}
