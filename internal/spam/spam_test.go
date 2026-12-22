package spam

import (
	"math"
	"strings"
	"testing"

	"github.com/abnormisdictum/maildaemon/internal/store"
)

func good() *store.SpamMessage {
	return &store.SpamMessage{AccountEmail: "pat@x.test", Recipients: []string{"pat@x.test"}, MessageID: "<1@a.example>", HasDate: true,
		FromName: "Anna Berg", FromAddress: "anna@a.example", Subject: "Lunch on Friday?", Text: "Hi Pat, shall we have lunch on Friday at noon? Anna",
		Headers: []store.HeaderRow{{Name: "Authentication-Results", Value: "mx.x.test; spf=pass; dkim=pass; dmarc=pass"}}}
}

// score is the verdict of the signs alone, as for a user whose filter
// learned nothing yet.
func score(m *store.SpamMessage) Verdict {
	v := Verdict{}
	v.add(start, "")
	for _, s := range signs(m) {
		v.add(s.Weight, s.Text)
	}
	return v
}

func TestSignsAloneCatchObviousSpamOnly(t *testing.T) {
	if v := score(good()); v.Score > 15 || len(v.Reasons) != 0 {
		t.Fatalf("an ordinary message scores %+v", v)
	}
	for name, change := range map[string]func(m *store.SpamMessage){
		"provider": func(m *store.SpamMessage) {
			m.Headers = append(m.Headers, store.HeaderRow{Name: "X-Spam-Flag", Value: "YES"})
		},
		"phishing": func(m *store.SpamMessage) {
			m.Headers[0].Value = "mx.x.test; spf=fail; dmarc=fail"
			m.FromName = "service@bank.example"
			m.HTML = `<a href="http://192.0.2.7/login">www.bank.example</a>`
		},
		"program": func(m *store.SpamMessage) {
			m.Files = []string{"invoice.pdf.exe"}
			m.Headers[0].Value = "x; dmarc=fail"
		},
	} {
		m := good()
		change(m)
		if v := score(m); v.Score < 90 || len(v.Reasons) == 0 {
			t.Errorf("%s: %+v", name, v)
		}
	}
	// A forwarded or mailing-list message breaks the checks and is still no spam.
	m := good()
	m.Headers = []store.HeaderRow{{Name: "Authentication-Results", Value: "x; spf=fail; dkim=fail; dmarc=fail"}, {Name: "Reply-To", Value: "list@lists.example"}}
	m.Recipients = []string{"list@lists.example"}
	if v := score(m); v.Score >= 90 {
		t.Errorf("a mailing list scores %+v", v)
	}
	// A header that says "clean" is worth nothing: the sender may have written it.
	m = good()
	m.Files = []string{"a.exe"}
	before := score(m).Score
	m.Headers = append(m.Headers, store.HeaderRow{Name: "X-Spam-Flag", Value: "NO"}, store.HeaderRow{Name: "X-Spam-Status", Value: "No, score=-9"})
	if score(m).Score != before {
		t.Error("a claim to be clean changed the score")
	}
}

func TestSigns(t *testing.T) {
	for _, c := range []struct {
		name  string
		check func(*store.SpamMessage) Sign
		set   func(*store.SpamMessage)
		want  bool
	}{
		{"mixed letters", mixedAlphabets, func(m *store.SpamMessage) { m.Subject = "Your P\u0430yPal account" }, true},
		{"Russian and English words", mixedAlphabets, func(m *store.SpamMessage) { m.Subject = "Привет from Oslo" }, false},
		{"invisible", hiddenCharacters, func(m *store.SpamMessage) { m.Subject = "Vi\u200bagra" }, true},
		{"shouting", shouting, func(m *store.SpamMessage) { m.Subject = "YOU HAVE WON" }, true},
		{"an acronym", shouting, func(m *store.SpamMessage) { m.Subject = "RE: NATO" }, false},
		{"honest link", linkLies, func(m *store.SpamMessage) { m.HTML = `<a href="https://www.shop.example/x">shop.example/x</a>` }, false},
		{"words as link", linkLies, func(m *store.SpamMessage) { m.HTML = `<a href="https://t.example/x">Read more</a>` }, false},
		{"lying link", linkLies, func(m *store.SpamMessage) {
			m.HTML = `<a class=b href="https://evil.example/x"><b>shop.example</b></a>`
		}, true},
		{"user in link", linkToNumber, func(m *store.SpamMessage) { m.Text = "see http://bank.example@192.0.2.1:80/" }, true},
		{"own name as address", nameHidesAddress, func(m *store.SpamMessage) { m.FromName = "anna@a.example" }, false},
	} {
		m := good()
		c.set(m)
		if got := c.check(m).Weight > 0; got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}

func TestBayesLearnsWords(t *testing.T) {
	counts := map[string]store.TokenCount{}
	learn := func(text string, times, spam, good int) {
		for _, w := range Tokens(&store.SpamMessage{Text: text}) {
			c := counts[w]
			counts[w] = store.TokenCount{Spam: c.Spam + spam*times, Good: c.Good + good*times}
		}
	}
	learn("cheap pills casino bonus winner claim now", 15, 1, 0)
	learn("meeting project invoice lunch report claim", 15, 0, 1)
	n := store.SpamLearned{Spam: 15, Good: 15}
	ask := func(text string) float64 {
		p, ok := bayes(Tokens(&store.SpamMessage{Text: text}), counts, n)
		if !ok || math.IsNaN(p) {
			t.Fatalf("%q: %v %v", text, p, ok)
		}
		return p
	}
	if p := ask("casino bonus for cheap pills"); p < 0.95 {
		t.Errorf("spam words: %v", p)
	}
	if p := ask("the project report before the meeting"); p > 0.05 {
		t.Errorf("good words: %v", p)
	}
	if p := ask("never seen before"); p != 0.5 {
		t.Errorf("unknown words: %v", p)
	}
	if _, ok := bayes(nil, counts, store.SpamLearned{Spam: 9, Good: 500}); ok {
		t.Error("nine spam messages are too few to judge words")
	}
}

func TestTokens(t *testing.T) {
	m := good()
	m.Text = "Köp nu! 12345 https://user@Shop.Example.co.uk:8080/x " + strings.Repeat("a", 60)
	m.Files = []string{"rechnung.PDF"}
	got := strings.Join(Tokens(m), " ")
	for _, want := range []string{"from:anna@a.example", "site:a.example", "link:example.co.uk", "file:pdf", "name:berg", "subject:lunch", "word:köp"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %s in %s", want, got)
		}
	}
	if strings.Contains(got, "12345") || strings.Contains(got, "aaaa") {
		t.Errorf("numbers and codes are no words: %s", got)
	}
	var long strings.Builder
	for i := 0; i < 5000; i++ {
		long.WriteString("w" + strings.Repeat("x", i%20) + string(rune('a'+i%26)) + string(rune('a'+i/26%26)) + " ")
	}
	m.Text = long.String()
	if n := len(Tokens(m)); n > maxTokens {
		t.Errorf("%d tokens", n)
	}
}
