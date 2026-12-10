// Rule compiler: deterministic (parse.go), no LLM and no network. Compiled rules are cached by text.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
)

var (
	budget  = 7 * time.Second // kept for the request-deadline plumbing; compiling takes microseconds
	cacheMu sync.Mutex
	cache   = map[string]Rule{} // rule text -> compiled (the id does not change the meaning)
)

// SeedCache preloads a compiled rule (tests only, via /_seed when NW_TEST_SEED=1).
func SeedCache(id, text string, r Rule) {
	cacheMu.Lock()
	cache[text] = r
	cacheMu.Unlock()
}

// CompileRules returns {rule_id: compiled} for the enabled rules, or an error (-> 422).
func CompileRules(rs map[string]any, _ time.Time) (map[string]Rule, error) {
	result := map[string]Rule{}
	for _, r := range enabledRules(rs) {
		cacheMu.Lock()
		c, ok := cache[r.Text]
		cacheMu.Unlock()
		if !ok {
			var err error
			if c, err = ParseRule(r.ID, r.Text); err != nil {
				return nil, err
			}
			cacheMu.Lock()
			cache[r.Text] = c
			cacheMu.Unlock()
		}
		c.ID = r.ID
		result[r.ID] = c
	}
	return result, nil
}

// ---------------------------------------------------------------- outcome (fixed words, Rule Language 1.7)

var (
	quotedRe   = regexp.MustCompile(`["\x{201C}\x{201D}]([^"\x{201C}\x{201D}]*)["\x{201C}\x{201D}]`)
	decisionRe = regexp.MustCompile(`(?i)\b(approve|hold|decline)\b`)
	reasonWord = map[string]string{
		"account takeover": "ACCOUNT_TAKEOVER", "mule activity": "MULE_ACTIVITY",
		"social engineering scam": "SOCIAL_ENGINEERING_SCAM", "card testing": "CARD_TESTING",
		"dormant reactivation": "DORMANT_REACTIVATION", "no fraud reason": "NONE",
	}
)

type outcome struct {
	decision, reason string // "" = not determined
	freeze, stop     *bool
}

func boolp(b bool) *bool { return &b }

func parseOutcome(text string) outcome {
	t := quotedRe.ReplaceAllString(text, " ") // quoted values never carry outcome words
	t = strings.NewReplacer("\u2019", "'", "\u2018", "'").Replace(strings.ToLower(t))
	var o outcome
	decs := map[string]bool{}
	for _, m := range decisionRe.FindAllStringSubmatch(t, -1) {
		decs[strings.ToUpper(m[1])] = true
	}
	if len(decs) == 1 {
		for d := range decs {
			o.decision = d
		}
	}
	found := ""
	n := 0
	for w, code := range reasonWord {
		if strings.Contains(t, w) {
			found, n = code, n+1
		}
	}
	if n == 1 {
		o.reason = found
	}
	o.freeze = boolp(strings.Contains(t, "freeze the account"))
	stopW := strings.Contains(t, "don't check any further rules") || strings.Contains(t, "do not check any further rules")
	contW := strings.Contains(t, "keep checking the rest")
	if stopW != contW {
		o.stop = boolp(stopW)
	}
	return o
}

var ops = set("eq", "neq", "gt", "gte", "lt", "lte", "in", "not_in", "contains_any", "is_missing")

func validCond(c any, depth int) bool {
	m, ok := c.(map[string]any)
	if !ok || depth > 8 {
		return false
	}
	for _, k := range []string{"all", "any"} {
		if v, ok := m[k]; ok {
			xs, ok := v.([]any)
			if !ok {
				return false
			}
			for _, x := range xs {
				if !validCond(x, depth+1) {
					return false
				}
			}
			return true
		}
	}
	if n, ok := m["not"]; ok {
		return validCond(n, depth+1)
	}
	_, f := m["fact"].(string)
	op, _ := m["op"].(string)
	return f && ops[op]
}

// decodeJSON parses one JSON value keeping numbers exact (json.Number); trailing data is an error.
func decodeJSON(b []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("trailing data")
	}
	return v, nil
}

var _ = errors.New
var _ = bytes.NewReader
var _ = io.EOF
var _ = strings.Contains
var _ = regexp.MustCompile
var _ = json.Marshal

func envOr(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}
