package mailtools

import (
	"strings"
	"testing"
)

const sample = "Hello Pat,\n\nThanks for the call.\n\nThe bank rang today about the loan.\nThey need your ID.\n\nBest,\nAnna\n\nP.S. Dinner is at 7.\n\nThe bank closes at five.\n"

func TestExcerptsAroundAMatch(t *testing.T) {
	got, more := Excerpts(sample, []string{"bank"}, 1, 5)
	if more != 0 || len(got) != 2 {
		t.Fatalf("excerpts: %q more %d", got, more)
	}
	// One line before and after, empty lines not counted.
	want := "Thanks for the call.\nThe bank rang today about the loan.\nThey need your ID."
	if got[0] != want {
		t.Fatalf("first excerpt:\n%q\nwant\n%q", got[0], want)
	}
	if !strings.HasPrefix(got[1], "P.S. Dinner is at 7.\nThe bank closes at five.") {
		t.Fatalf("second excerpt: %q", got[1])
	}
}

func TestExcerptsMergeCloseMatchesAndIgnoreCase(t *testing.T) {
	got, _ := Excerpts("one\nBANK a\nBank b\nthree\nfour\nfive\nsix\nseven", []string{"bank"}, 1, 5)
	if len(got) != 1 || got[0] != "one\nBANK a\nBank b\nthree" {
		t.Fatalf("merged: %q", got)
	}
}

func TestExcerptsLimitCountAndSayHowManyAreLeft(t *testing.T) {
	text := strings.Repeat("bank\nx\nx\nx\nx\nx\nx\n", 5)
	got, more := Excerpts(text, []string{"bank"}, 1, 2)
	if len(got) != 2 || more != 3 {
		t.Fatalf("limit: %d excerpts, %d more", len(got), more)
	}
}

func TestExcerptsShortenLongLinesAroundTheMatch(t *testing.T) {
	line := strings.Repeat("a ", 400) + "bank" + strings.Repeat(" b", 400)
	got, _ := Excerpts(line, []string{"bank"}, 0, 1)
	if len(got) != 1 || !strings.Contains(got[0], "bank") || !strings.HasPrefix(got[0], "…") || !strings.HasSuffix(got[0], "…") || len([]rune(got[0])) > lineChars+2 {
		t.Fatalf("long line: %q", got)
	}
}

func TestExcerptsNothingFound(t *testing.T) {
	if got, more := Excerpts(sample, []string{"zebra"}, 2, 3); got != nil || more != 0 {
		t.Fatalf("no match: %q %d", got, more)
	}
	if got, _ := Excerpts(sample, nil, 2, 3); got != nil {
		t.Fatalf("no words: %q", got)
	}
}
