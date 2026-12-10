package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// testdata/rules.json: every rule text we have (Night 0 + 13 phrasings following Rule Language 1.7) with its
// exact expected compilation. when == null means "reads a fact the keyword table does not define".
func TestParseCorpus(t *testing.T) {
	raw, err := os.ReadFile("testdata/rules.json")
	if err != nil {
		t.Fatal(err)
	}
	v, _ := decodeJSON(raw)
	for _, x := range v.([]any) {
		c := x.(map[string]any)
		id, text := c["id"].(string), c["text"].(string)
		t.Run(id, func(t *testing.T) {
			got, err := ParseRule(id, text)
			if err != nil {
				t.Fatalf("error: %v", err)
			}
			th := c["then"].(map[string]any)
			wantThen := Then{th["decision"].(string), th["reason"].(string), th["freeze"].(bool)}
			if got.Then != wantThen || got.Stop != c["stop"].(bool) {
				t.Errorf("outcome got %+v stop=%v; want %+v stop=%v", got.Then, got.Stop, wantThen, c["stop"])
			}
			gw, _ := json.Marshal(markUndefined(got.When))
			if c["when"] == nil {
				var facts []string
				collectFacts(got.When, &facts)
				if len(facts) != 1 || IsKnownFact(facts[0]) {
					t.Errorf("want one undefined fact; got %s", gw)
				}
				return
			}
			ww, _ := json.Marshal(c["when"])
			if string(gw) != string(ww) {
				t.Errorf("\n got  %s\n want %s\n text %s", gw, ww, strings.TrimSpace(text))
			}
		})
	}
}

func markUndefined(c any) any {
	switch x := c.(type) {
	case map[string]any:
		out := map[string]any{}
		for k, v := range x {
			if f, ok := v.(string); ok && k == "fact" && !IsKnownFact(f) {
				v = "UNDEFINED"
			}
			out[k] = markUndefined(v)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, v := range x {
			out[i] = markUndefined(v)
		}
		return out
	}
	return c
}
