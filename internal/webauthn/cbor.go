package webauthn

import (
	"encoding/binary"
	"errors"
	"math"
)

// A minimal CBOR (RFC 8949) decoder for what WebAuthn sends: attestation
// objects and COSE keys. It supports unsigned and negative integers, byte and
// text strings, arrays, maps and simple values, with definite lengths only.

var errCBOR = errors.New("webauthn: malformed CBOR")

const maxDepth = 16

// cborDecode decodes one item and returns it with the number of bytes read.
// Integers become int64, byte strings []byte, text strings string, arrays
// []any and maps map[any]any (keys are int64 or string).
func cborDecode(b []byte) (any, int, error) { return decodeItem(b, 0) }

func decodeItem(b []byte, depth int) (any, int, error) {
	if depth > maxDepth || len(b) == 0 {
		return nil, 0, errCBOR
	}
	major, info := b[0]>>5, b[0]&0x1f
	var arg uint64
	n := 1
	switch {
	case info < 24:
		arg = uint64(info)
	case info == 24 && len(b) >= 2:
		arg, n = uint64(b[1]), 2
	case info == 25 && len(b) >= 3:
		arg, n = uint64(binary.BigEndian.Uint16(b[1:])), 3
	case info == 26 && len(b) >= 5:
		arg, n = uint64(binary.BigEndian.Uint32(b[1:])), 5
	case info == 27 && len(b) >= 9:
		arg, n = binary.BigEndian.Uint64(b[1:]), 9
	default:
		return nil, 0, errCBOR // reserved, indefinite length or truncated
	}
	switch major {
	case 0:
		if arg > math.MaxInt64 {
			return nil, 0, errCBOR
		}
		return int64(arg), n, nil
	case 1:
		if arg > math.MaxInt64 {
			return nil, 0, errCBOR
		}
		return -1 - int64(arg), n, nil
	case 2, 3:
		if arg > uint64(len(b)-n) {
			return nil, 0, errCBOR
		}
		s := b[n : n+int(arg)]
		if major == 3 {
			return string(s), n + int(arg), nil
		}
		return append([]byte(nil), s...), n + int(arg), nil
	case 4:
		if arg > uint64(len(b)) {
			return nil, 0, errCBOR
		}
		list := make([]any, 0, arg)
		for range arg {
			v, m, err := decodeItem(b[n:], depth+1)
			if err != nil {
				return nil, 0, err
			}
			list, n = append(list, v), n+m
		}
		return list, n, nil
	case 5:
		if arg > uint64(len(b)) {
			return nil, 0, errCBOR
		}
		m := make(map[any]any, arg)
		for range arg {
			k, kn, err := decodeItem(b[n:], depth+1)
			if err != nil {
				return nil, 0, err
			}
			switch k.(type) {
			case int64, string:
			default:
				return nil, 0, errCBOR
			}
			v, vn, err := decodeItem(b[n+kn:], depth+1)
			if err != nil {
				return nil, 0, err
			}
			m[k], n = v, n+kn+vn
		}
		return m, n, nil
	case 7:
		switch info {
		case 20:
			return false, n, nil
		case 21:
			return true, n, nil
		case 22, 23:
			return nil, n, nil
		}
	}
	return nil, 0, errCBOR // tags and floats are not used by WebAuthn here
}
