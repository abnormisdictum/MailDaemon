package mailparse

import (
	"bytes"
	"strings"
	"testing"
	"unicode/utf8"
)

const complexMsg = "Return-Path: <a@example.com>\r\n" +
	"Received: from x by y;\r\n\tMon, 7 Dec 2026 10:00:00 +0100\r\n" +
	"Received: from z by x; Mon, 7 Dec 2026 09:59:00 +0100\r\n" +
	"From: =?iso-8859-1?q?Bj=F6rn?= <bjorn@example.se>\r\n" +
	"To: Anna <anna@example.com>, \"Doe, John\" <john@example.com>\r\n" +
	"Subject: =?utf-8?b?SMOkbHNuaW5nYXI=?= fr\xe5n mig\r\n" +
	"Date: Mon, 7 Dec 2026 10:00:00 +0100\r\n" +
	"Message-ID: <abc@example.se>\r\n" +
	"X-Custom: one\r\n" +
	"X-Custom: two\r\n" +
	"MIME-Version: 1.0\r\n" +
	"Content-Type: multipart/mixed; boundary=\"outer\"\r\n" +
	"\r\n" +
	"This is a preamble.\r\n" +
	"--outer\r\n" +
	"Content-Type: multipart/alternative; boundary=inner\r\n" +
	"\r\n" +
	"--inner\r\n" +
	"Content-Type: text/plain; charset=windows-1252\r\n" +
	"Content-Transfer-Encoding: quoted-printable\r\n" +
	"\r\n" +
	"Hej =E5=E4=F6 =80 soft=\r\n" +
	"break\r\n" +
	"--inner\r\n" +
	"Content-Type: text/html; charset=utf-8\r\n" +
	"\r\n" +
	"<p>Hej <b>v\xc3\xa4rlden</b></p>\r\n" +
	"--inner--\r\n" +
	"--outer\r\n" +
	"Content-Type: application/pdf; name=\"=?utf-8?q?r=C3=A4kning.pdf?=\"\r\n" +
	"Content-Disposition: attachment; filename*=utf-8''r%C3%A4kning.pdf\r\n" +
	"Content-Transfer-Encoding: base64\r\n" +
	"\r\n" +
	"JVBERi0xLjQK\r\n" +
	"--outer\r\n" +
	"Content-Type: message/rfc822\r\n" +
	"\r\n" +
	"Subject: forwarded\r\n" +
	"\r\n" +
	"inner body\r\n" +
	"--outer--\r\n" +
	"epilogue text\r\n"

func TestComplexMessage(t *testing.T) {
	m := Parse([]byte(complexMsg))

	if m.Subject != "Hälsningar fr�n mig" {
		t.Errorf("subject %q", m.Subject)
	}
	if len(m.Addresses) != 3 || m.Addresses[0].Name != "Björn" || m.Addresses[2].Name != "Doe, John" {
		t.Errorf("addresses %+v", m.Addresses)
	}
	if m.Date == nil || m.Date.Hour() != 9 {
		t.Errorf("date %v", m.Date)
	}
	// Every header kept, in order, duplicates included, raw bytes exact.
	h := m.Root.Headers
	if len(h) != 12 || h[1].Name != "Received" || h[8].Value != "one" || h[9].Value != "two" {
		t.Fatalf("headers %+v", h)
	}
	if string(h[1].Raw) != "Received: from x by y;\r\n\tMon, 7 Dec 2026 10:00:00 +0100\r\n" {
		t.Errorf("raw folded header %q", h[1].Raw)
	}
	var joined []byte
	for _, f := range h {
		joined = append(joined, f.Raw...)
	}
	if !bytes.HasPrefix([]byte(complexMsg), joined) {
		t.Error("concatenated raw headers must reproduce the header section exactly")
	}

	root := m.Root
	if string(root.Preamble) != "This is a preamble." || string(root.Epilogue) != "epilogue text\r\n" {
		t.Errorf("preamble %q epilogue %q", root.Preamble, root.Epilogue)
	}
	if len(root.Children) != 3 {
		t.Fatalf("children %d", len(root.Children))
	}
	alt := root.Children[0]
	if alt.Path != "1" || len(alt.Children) != 2 || alt.Children[0].Path != "1.1" {
		t.Fatalf("alternative %+v", alt)
	}
	if got := alt.Children[0].Text; got != "Hej åäö € softbreak" {
		t.Errorf("qp/cp1252 text %q", got)
	}
	pdf := root.Children[1]
	if pdf.Filename != "räkning.pdf" || string(pdf.Content) != "%PDF-1.4\n" || pdf.Params["name"] != "räkning.pdf" {
		t.Errorf("attachment %q %q %q", pdf.Filename, pdf.Content, pdf.Params["name"])
	}
	fwd := root.Children[2]
	if len(fwd.Children) != 1 || fwd.Children[0].Headers[0].Value != "forwarded" {
		t.Errorf("nested message %+v", fwd)
	}
	if !strings.HasPrefix(m.TextBody, "Hej åäö") || !m.HasAttachments {
		t.Errorf("text body %q, attachments %v", m.TextBody, m.HasAttachments)
	}
	// Offsets point into the raw message.
	if string(m.Raw[pdf.BodyStart:pdf.RawEnd]) != "JVBERi0xLjQK" {
		t.Errorf("offsets %q", m.Raw[pdf.BodyStart:pdf.RawEnd])
	}
}

// Every derived string must be storable in a PostgreSQL text column.
func assertClean(t *testing.T, label, s string) {
	t.Helper()
	if !utf8.ValidString(s) || strings.ContainsRune(s, 0) {
		t.Errorf("%s is not clean UTF-8: %q", label, s)
	}
}

func walk(p *Part, f func(*Part)) {
	f(p)
	for _, c := range p.Children {
		walk(c, f)
	}
}

func TestMalformedNeverFails(t *testing.T) {
	cases := map[string]string{
		"empty":            "",
		"no blank line":    "Subject: x\r\nthis is not a header\r\nmore",
		"body only":        "just some text\n",
		"bare LF":          "Subject: lf\nContent-Type: text/plain\n\nbody\n",
		"NUL and 8bit":     "Subject: a\x00b\xff\xfe\r\nX-Bin: \x80\x81\r\n\r\n\x00\xff",
		"bad content type": "Content-Type: ;;;garbage\r\n\r\nbody",
		"no boundary":      "Content-Type: multipart/mixed\r\n\r\nbody",
		"unclosed":         "Content-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\nContent-Type: text/plain\r\n\r\npart one",
		"bad base64":       "Content-Transfer-Encoding: base64\r\n\r\n!!!SGVsbG8=*** ===",
		"bad qp":           "Content-Transfer-Encoding: quoted-printable\r\n\r\n=ZZ=4 =",
		"unknown cte":      "Content-Transfer-Encoding: x-uuencode\r\n\r\nbegin 644 f",
		"bad charset":      "Content-Type: text/plain; charset=koi8-r\r\n\r\n\xf0\xd2\xc9",
		"bad date":         "Date: yesterday-ish\r\nFrom: not an address <<<\r\n\r\n",
		"bad word":         "Subject: =?x-unknown?q?abc?=\r\n\r\n",
		"mbox":             "From someone Mon Dec 7 10:00:00 2026\r\nSubject: mbox\r\n\r\nbody",
		"deep":             strings.Repeat("Content-Type: message/rfc822\r\n\r\n", 60) + "end",
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			m := Parse([]byte(raw))
			if m.Root == nil {
				t.Fatal("no root")
			}
			assertClean(t, "subject", m.Subject)
			assertClean(t, "text", m.TextBody)
			walk(m.Root, func(p *Part) {
				assertClean(t, "text", p.Text)
				assertClean(t, "filename", p.Filename)
				for _, h := range p.Headers {
					assertClean(t, "header name", h.Name)
					assertClean(t, "header value", h.Value)
				}
				for k, v := range p.Params {
					assertClean(t, "param", k+v)
				}
				for _, e := range p.Errors {
					assertClean(t, "error", e)
				}
				if p.RawStart < 0 || p.RawEnd > len(raw) || p.BodyStart < p.RawStart || p.BodyStart > p.RawEnd {
					t.Errorf("offsets out of range: %d %d %d", p.RawStart, p.BodyStart, p.RawEnd)
				}
			})
			for _, a := range m.Addresses {
				assertClean(t, "address", a.Name+a.Address)
			}
		})
	}
}

func TestHeaderBytesPreserved(t *testing.T) {
	raw := "Subject: caf\xe9\r\nX-Weird:   spaced   \r\n\r\n"
	m := Parse([]byte(raw))
	if string(m.Root.Headers[0].Raw) != "Subject: caf\xe9\r\n" {
		t.Errorf("raw header bytes changed: %q", m.Root.Headers[0].Raw)
	}
	if m.Root.Headers[1].Value != "spaced" {
		t.Errorf("value %q", m.Root.Headers[1].Value)
	}
}

func TestHTMLOnly(t *testing.T) {
	m := Parse([]byte("Content-Type: text/html\r\n\r\n<html><head><style>x{}</style></head><body><p>Hello&nbsp;there</p><ul><li>one</li></ul></body></html>"))
	if !strings.Contains(m.TextBody, "Hello there") || !strings.Contains(m.TextBody, "• one") || strings.Contains(m.TextBody, "x{}") {
		t.Errorf("html text %q", m.TextBody)
	}
}

func FuzzParse(f *testing.F) {
	f.Add([]byte(complexMsg))
	f.Add([]byte("Content-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\n\r\n--b--"))
	f.Fuzz(func(t *testing.T, raw []byte) {
		m := Parse(raw)
		walk(m.Root, func(p *Part) {
			if p.RawStart < 0 || p.RawEnd > len(raw) || p.BodyStart > p.RawEnd {
				t.Fatalf("offsets out of range")
			}
			for _, h := range p.Headers {
				if !utf8.ValidString(h.Value) || strings.ContainsRune(h.Value, 0) {
					t.Fatalf("unclean header")
				}
			}
		})
	})
}
