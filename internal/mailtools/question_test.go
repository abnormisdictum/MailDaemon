package mailtools

import (
	"testing"
	"time"
)

func TestParseQuestion(t *testing.T) {
	loc := time.FixedZone("CET", 3600)
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, loc) // a Wednesday
	cases := []struct {
		q                   string
		after, before, from string
		to, rest            string
		broad               bool
	}{
		{"How many invoices from Telia did I get in November?", "2026-11-01", "2026-12-01", "telia", "", "how many invoices did i get ?", true},
		{"Hur många fakturor fick jag i år?", "2026-01-01", "2027-01-01", "", "", "hur många fakturor fick jag ?", true},
		{"what did anna write last week", "2026-11-30", "2026-12-07", "", "", "what did anna write", true},
		{"mail from anna@example.com yesterday", "2026-12-08", "2026-12-09", "anna@example.com", "", "mail", true},
		{"summarize the last 3 days", "2026-12-07", "2026-12-10", "", "", "summarize", true},
		{"invoices 2025", "2025-01-01", "2026-01-01", "", "", "invoices", true},
		{"the 2000 kr refund", "", "", "", "", "the 2000 kr refund", false},
		{"what did I send to bo in march 2025", "2025-03-01", "2025-04-01", "", "bo", "what did i", true},
		{"what did I send in may", "2026-05-01", "2026-06-01", "", "", "what did i send", true},
		{"may I see the quote", "", "", "", "", "may i see the quote", false},
		{"messages sent to bo@example.com", "", "", "", "bo@example.com", "messages", true},
		{"emails from the bank", "", "", "", "", "emails from the bank", false},
		{"on 2026-11-03", "2026-11-03", "2026-11-04", "", "", "on", true},
		{"news this month", "2026-12-01", "2027-01-01", "", "", "news", true},
	}
	for _, c := range cases {
		got := ParseQuestion(c.q, now)
		f := got.Filter
		if f.After != c.after || f.Before != c.before || f.From != c.from || f.To != c.to || got.Rest != c.rest || got.Broad != c.broad {
			t.Errorf("%q: got after=%q before=%q from=%q to=%q rest=%q broad=%v", c.q, f.After, f.Before, f.From, f.To, got.Rest, got.Broad)
		}
	}
}

func TestStem(t *testing.T) {
	for in, want := range map[string]string{"invoices": "invoic", "fakturor": "faktur", "orders": "order", "policies": "polic",
		"mail": "mail", "bus": "bus", "kvittona": "kvittona", "räkningar": "räkning"} {
		if got := Stem(in); got != want {
			t.Errorf("Stem(%q) = %q, want %q", in, got, want)
		}
	}
}
