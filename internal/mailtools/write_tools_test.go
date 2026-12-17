package mailtools

import (
	"strings"
	"testing"
	"time"

	"github.com/abnormisdictum/maildaemon/internal/store"
)

func original() *store.MessageDetail {
	d := &store.MessageDetail{MessageID: "<a@x>", References: "<r@x>", TextBody: "Can you pay?\nThanks",
		Addresses: []store.AddressRow{
			{Field: "to", Name: "Pat", Address: "pat@x.test"}, {Field: "to", Address: "kim@x.test"},
			{Field: "cc", Address: "lee@x.test"}, {Field: "cc", Address: "PAT@x.test"}}}
	d.Subject, d.FromName, d.FromAddress = "Invoice", "Anna", "anna@shop.example"
	d.SortDate = time.Date(2020, 12, 1, 10, 0, 0, 0, time.UTC)
	return d
}

func TestReplyGoesToTheSenderOnly(t *testing.T) {
	r := ReplyDraft(original(), "pat@x.test", "Yes.", false, time.UTC)
	if len(r.To) != 1 || r.To[0].Address != "anna@shop.example" || len(r.Cc) != 0 {
		t.Fatalf("recipients: %v %v", r.To, r.Cc)
	}
	if r.Subject != "Re: Invoice" || r.InReplyTo != "<a@x>" || r.References != "<r@x> <a@x>" {
		t.Fatalf("headers: %q %q %q", r.Subject, r.InReplyTo, r.References)
	}
	if !strings.HasPrefix(r.Body, "Yes.\n\nOn 2020-12-01 10:00, Anna <anna@shop.example> wrote:\n> Can you pay?\n> Thanks") {
		t.Fatalf("body: %q", r.Body)
	}
}

func TestReplyAllLeavesOutTheOwnAddressAndRepeats(t *testing.T) {
	r := ReplyDraft(original(), "pat@x.test", "Yes.", true, time.UTC)
	if len(r.To) != 2 || r.To[0].Address != "anna@shop.example" || r.To[1].Address != "kim@x.test" {
		t.Fatalf("to: %v", r.To)
	}
	if len(r.Cc) != 1 || r.Cc[0].Address != "lee@x.test" {
		t.Fatalf("cc: %v", r.Cc)
	}
}

func TestReplyUsesReplyToAndKeepsAnExistingRe(t *testing.T) {
	d := original()
	d.Subject = "RE: Invoice"
	d.Addresses = append(d.Addresses, store.AddressRow{Field: "reply-to", Address: "accounts@shop.example"})
	r := ReplyDraft(d, "pat@x.test", "Yes.", false, time.UTC)
	if len(r.To) != 1 || r.To[0].Address != "accounts@shop.example" || r.Subject != "RE: Invoice" {
		t.Fatalf("reply-to: %v %q", r.To, r.Subject)
	}
}

func TestCleanIDs(t *testing.T) {
	if got, err := cleanIDs([]string{" a ", "a", "", "b"}); err != nil || len(got) != 2 {
		t.Fatalf("ids: %v %v", got, err)
	}
	if _, err := cleanIDs(nil); err == nil {
		t.Fatal("no ids must be refused")
	}
	many := make([]string, maxChange+1)
	for i := range many {
		many[i] = string(rune('a'+i%26)) + string(rune('A'+i/26))
	}
	if _, err := cleanIDs(many); err == nil {
		t.Fatal("too many ids must be refused")
	}
}
