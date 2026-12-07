package mailparse

import (
	"fmt"
	"io"
	"strings"
	"unicode/utf8"
)

// The standard library has no charset tables, so the common single-byte
// Western charsets are implemented here. Text in any other charset is kept as
// valid UTF-8 where possible and flagged; the original bytes are always kept.

// windows-1252 differs from ISO-8859-1 only in 0x80-0x9F.
var cp1252 = [32]rune{
	'€', 0xFFFD, '‚', 'ƒ', '„', '…', '†', '‡', 'ˆ', '‰', 'Š', '‹', 'Œ', 0xFFFD, 'Ž', 0xFFFD,
	0xFFFD, '‘', '’', '“', '”', '•', '–', '—', '˜', '™', 'š', '›', 'œ', 0xFFFD, 'ž', 'Ÿ',
}

// ISO-8859-15 differs from ISO-8859-1 in eight positions.
var latin9 = map[byte]rune{0xA4: '€', 0xA6: 'Š', 0xA8: 'š', 0xB4: 'Ž', 0xB8: 'ž', 0xBC: 'Œ', 0xBD: 'œ', 0xBE: 'Ÿ'}

func normCharset(cs string) string {
	return strings.Trim(strings.ToLower(strings.TrimSpace(cs)), `"'`)
}

// toUTF8 converts b from charset to UTF-8. It always returns usable text; the
// error reports when the conversion was lossy or the charset is unsupported.
func toUTF8(b []byte, charset string) (string, error) {
	switch normCharset(charset) {
	case "", "us-ascii", "ascii", "utf-8", "utf8", "unicode-1-1-utf-8", "ansi_x3.4-1968":
		if utf8.Valid(b) {
			return clean(string(b)), nil
		}
		return clean(string(b)), fmt.Errorf("text is not valid %s; invalid bytes replaced", orDefault(charset, "UTF-8"))
	case "iso-8859-1", "iso8859-1", "iso_8859-1", "latin1", "latin-1", "l1", "windows-28591", "cp819":
		return single(b, func(c byte) rune { return rune(c) }), nil
	case "windows-1252", "cp1252", "x-cp1252", "cp-1252":
		return single(b, func(c byte) rune {
			if c >= 0x80 && c < 0xA0 {
				return cp1252[c-0x80]
			}
			return rune(c)
		}), nil
	case "iso-8859-15", "iso8859-15", "iso_8859-15", "latin-9", "latin9", "l9":
		return single(b, func(c byte) rune {
			if r, ok := latin9[c]; ok {
				return r
			}
			return rune(c)
		}), nil
	}
	if utf8.Valid(b) {
		return clean(string(b)), nil
	}
	return clean(string(b)), fmt.Errorf("charset %q is not supported for display; original bytes are kept", charset)
}

func single(b []byte, m func(byte) rune) string {
	var sb strings.Builder
	sb.Grow(len(b))
	for _, c := range b {
		if c == 0 {
			continue
		}
		sb.WriteRune(m(c))
	}
	return sb.String()
}

// clean makes s safe for a PostgreSQL text column: valid UTF-8 without NUL.
func clean(s string) string {
	s = strings.ToValidUTF8(s, "�")
	if strings.IndexByte(s, 0) >= 0 {
		s = strings.ReplaceAll(s, "\x00", "")
	}
	return s
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// charsetReader lets mime.WordDecoder decode encoded words in our charsets.
func charsetReader(charset string, input io.Reader) (io.Reader, error) {
	b, err := io.ReadAll(input)
	if err != nil {
		return nil, err
	}
	s, err := toUTF8(b, charset)
	if err != nil {
		return nil, err
	}
	return strings.NewReader(s), nil
}
