package tagger

import "testing"

func TestParseLabel(t *testing.T) {
	l, err := ParseLabel("Sure!\n```json\n{\"tags\": [\"Invoice\", \"shop\", \"bills\", \"extra\"], \"importance\": 1}\n```")
	if err != nil || len(l.Tags) != 3 || l.Tags[0] != "invoice" || l.Importance != 1 {
		t.Fatalf("%+v %v", l, err)
	}
	l, _ = ParseLabel(`{"tags": ["<bad>"], "importance": 7}`)
	if len(l.Tags) != 0 || l.Importance != 0 {
		t.Fatalf("unsafe label kept: %+v", l)
	}
	if _, err := ParseLabel("no json here"); err == nil {
		t.Fatal("no error without JSON")
	}
}
