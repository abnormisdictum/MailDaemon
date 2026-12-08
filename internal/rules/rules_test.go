package rules

import (
	"strings"
	"testing"
	"time"

	"github.com/abnormisdictum/maildaemon/internal/actions"
	"github.com/abnormisdictum/maildaemon/internal/store"
)

func rule(matchAll bool, conds []Condition, acts ...actions.Action) *Rule {
	r := &Rule{Conds: conds, Acts: acts}
	r.Name, r.MatchAll, r.Enabled = "Test", matchAll, true
	return r
}

var msg = store.RuleMessage{ID: "m1", AccountID: "a1", MailboxID: "inbox", Subject: "Invoice 42 for December",
	FromName: "Billing", FromAddress: "billing@shop.example", Body: "Please pay 500 SEK by Friday.",
	To: []string{"Pat <pat@acme.test>"}, HasAttachments: true, Tags: []string{"bills"}, Size: 30 * 1024, Date: time.Now()}

func TestMatching(t *testing.T) {
	cases := []struct {
		name string
		r    *Rule
		want bool
	}{
		{"from contains", rule(true, []Condition{{"from", "contains", "SHOP.example"}}), true},
		{"from ends with", rule(true, []Condition{{"from", "ends_with", "@shop.example"}}), true},
		{"subject not contains", rule(true, []Condition{{"subject", "not_contains", "invoice"}}), false},
		{"to", rule(true, []Condition{{"to", "contains", "pat@acme"}}), true},
		{"any finds body", rule(true, []Condition{{"any", "contains", "500 sek"}}), true},
		{"all needs every", rule(true, []Condition{{"from", "contains", "shop"}, {"subject", "contains", "receipt"}}), false},
		{"any needs one", rule(false, []Condition{{"from", "contains", "nobody"}, {"subject", "contains", "invoice"}}), true},
		{"attachment", rule(true, []Condition{{"has_attachment", "is", "true"}}), true},
		{"tag", rule(true, []Condition{{"tag", "is", "bills"}}), true},
		{"tag not", rule(true, []Condition{{"tag", "is_not", "bills"}}), false},
		{"folder", rule(true, []Condition{{"folder", "is", "inbox"}}), true},
		{"size", rule(true, []Condition{{"size_kb", "greater", "20"}}), true},
		{"importance", rule(true, []Condition{{"importance", "is", "1"}}), false},
	}
	for _, c := range cases {
		if got := c.r.Matches(&msg); got != c.want {
			t.Errorf("%s: got %v", c.name, got)
		}
	}
	other := rule(true, []Condition{{"from", "contains", "shop"}})
	other.AccountID = "a2"
	if other.Matches(&msg) {
		t.Error("rule for another account matched")
	}
}

func TestValidation(t *testing.T) {
	good := rule(true, []Condition{{"from", "contains", " news "}}, actions.Action{Type: "tag", Tags: []string{" News  Letters "}})
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	if good.Conds[0].Value != "news" || good.Acts[0].Tags[0] != "news letters" || !strings.Contains(string(good.Conditions), `"news"`) {
		t.Errorf("not normalized: %+v %+v", good.Conds, good.Acts)
	}
	bad := map[string]*Rule{
		"no conditions":  rule(true, nil, actions.Action{Type: "seen"}),
		"no actions":     rule(true, []Condition{{"from", "contains", "x"}}),
		"unknown field":  rule(true, []Condition{{"evil", "contains", "x"}}, actions.Action{Type: "seen"}),
		"bad op":         rule(true, []Condition{{"tag", "contains", "x"}}, actions.Action{Type: "seen"}),
		"empty value":    rule(true, []Condition{{"subject", "contains", " "}}, actions.Action{Type: "seen"}),
		"bad bool":       rule(true, []Condition{{"starred", "is", "yes"}}, actions.Action{Type: "seen"}),
		"bad action":     rule(true, []Condition{{"from", "contains", "x"}}, actions.Action{Type: "explode"}),
		"bad importance": rule(true, []Condition{{"from", "contains", "x"}}, actions.Action{Type: "importance", Importance: 5}),
		"move nowhere":   rule(true, []Condition{{"from", "contains", "x"}}, actions.Action{Type: "move"}),
		"bad tag":        rule(true, []Condition{{"from", "contains", "x"}}, actions.Action{Type: "tag", Tags: []string{"<script>"}}),
	}
	for name, r := range bad {
		if err := r.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	r := rule(false, []Condition{{"from", "contains", "shop"}, {"folder", "is", "f1"}},
		actions.Action{Type: "move", MailboxID: "f2"}, actions.Action{Type: "delete", FromServer: true})
	d := r.Describe(func(id string) string { return map[string]string{"f1": "Work / Inbox", "f2": "Work / Bills"}[id] })
	if !strings.Contains(d, "“Work / Inbox”") || !strings.Contains(d, " or ") || !strings.Contains(d, "move to “Work / Bills”") ||
		!strings.Contains(d, "mail server") {
		t.Errorf("description: %s", d)
	}
}
