// Turns the desk's spoken English rules into compiled rules using the free Gemini API.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed prompt.txt
var systemPrompt string

var (
	geminiKey = os.Getenv("GEMINI_API_KEY")
	models    = splitModels(envOr("GEMINI_MODELS", "gemini-2.5-flash,gemini-2.5-flash-lite,gemini-2.0-flash"))
	budget    = time.Duration(envFloat("COMPILE_BUDGET_S", 7.2) * float64(time.Second))
	httpc     = &http.Client{}

	cacheMu  sync.Mutex
	cache    = map[string]Rule{}
	inflight = map[string]*job{}
)

type job struct {
	done chan struct{}
	res  map[string]Rule
	err  error
}

func envOr(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

func envFloat(k string, d float64) float64 {
	if f, err := strconv.ParseFloat(os.Getenv(k), 64); err == nil {
		return f
	}
	return d
}

func splitModels(s string) []string {
	var out []string
	for _, m := range strings.Split(s, ",") {
		if m = strings.TrimSpace(m); m != "" {
			out = append(out, m)
		}
	}
	return out
}

func ruleKey(id, text string) string {
	h := sha256.Sum256([]byte(id + "\x00" + text))
	return hex.EncodeToString(h[:])
}

// SeedCache preloads a compiled rule (tests only, via /_seed when NW_TEST_SEED=1).
func SeedCache(id, text string, r Rule) {
	r.ID = id
	cacheMu.Lock()
	cache[ruleKey(id, text)] = r
	cacheMu.Unlock()
}

type todoItem struct {
	key string
	r   rawRule
}

// CompileRules returns {rule_id: compiled}. deadline counts from the request's arrival, so time
// spent waiting in the reorder buffer is included in the 8 s limit.
func CompileRules(rs map[string]any, deadline time.Time) (map[string]Rule, error) {
	rules := enabledRules(rs)
	result := map[string]Rule{}
	var todo []todoItem
	cacheMu.Lock()
	for _, r := range rules {
		k := ruleKey(r.ID, r.Text)
		if c, ok := cache[k]; ok {
			result[r.ID] = c
		} else {
			todo = append(todo, todoItem{k, r})
		}
	}
	if len(todo) == 0 {
		cacheMu.Unlock()
		return result, nil
	}
	if geminiKey == "" {
		cacheMu.Unlock()
		return nil, errors.New("GEMINI_API_KEY not set")
	}
	keys := make([]string, len(todo))
	for i, t := range todo {
		keys[i] = t.key
	}
	sort.Strings(keys)
	bkey := strings.Join(keys, "|")
	j, ok := inflight[bkey]
	if !ok {
		j = &job{done: make(chan struct{})}
		inflight[bkey] = j
		go func() {
			j.res, j.err = compileBatch(todo, deadline)
			cacheMu.Lock()
			delete(inflight, bkey)
			cacheMu.Unlock()
			close(j.done)
		}()
	}
	cacheMu.Unlock()
	select {
	case <-j.done:
	case <-time.After(time.Until(deadline) + 200*time.Millisecond):
		return nil, errors.New("compile timed out")
	}
	if j.err != nil {
		return nil, j.err
	}
	for k, v := range j.res {
		result[k] = v
	}
	return result, nil
}

// errPermanent marks failures no other model can fix (bad key, bad request).
type errPermanent struct{ error }

func compileBatch(todo []todoItem, deadline time.Time) (map[string]Rule, error) {
	items := make([]map[string]string, len(todo))
	for i, t := range todo {
		items[i] = map[string]string{"id": t.r.ID, "text": t.r.Text}
	}
	b, _ := json.Marshal(items)
	prompt := "Compile these rules:\n" + string(b)
	var last error
	var fallback map[string]Rule // well-formed but failed the quoted-literal check
	for attempt := 0; time.Until(deadline) > 300*time.Millisecond; attempt++ {
		rot := rotation()
		model := rot[attempt%len(rot)]
		to := time.Until(deadline) - 100*time.Millisecond
		if to < 500*time.Millisecond {
			to = 500 * time.Millisecond
		}
		out, err := callGemini(model, prompt, to)
		if err == nil {
			var got map[string]Rule
			got, err = checkCompiled(out, todo)
			if err == nil {
				got = applyOutcomes(got, todo)
				if bad := literalMismatch(got, todo); bad != "" {
					err = fmt.Errorf("quoted literal check failed: %s", bad)
					if fallback == nil {
						fallback = got
					}
				} else {
					storeCache(got, todo)
					return got, nil
				}
			}
		}
		last = err
		log.Printf("compile attempt %d (%s) failed: %v", attempt+1, model, err)
		var perm errPermanent
		if errors.As(err, &perm) {
			break // no model will succeed: fail fast
		}
		// transient (429/5xx/timeout/bad output): go straight to the next model
		if (attempt+1)%len(models) == 0 {
			time.Sleep(300 * time.Millisecond)
		}
	}
	if fallback != nil {
		// better than a 422: a well-formed rule whose only doubt is a quoted literal
		log.Printf("using compile that failed the literal check (no better answer in time)")
		storeCache(fallback, todo)
		return fallback, nil
	}
	return nil, fmt.Errorf("compile failed: %w", last)
}

func storeCache(got map[string]Rule, todo []todoItem) {
	cacheMu.Lock()
	defer cacheMu.Unlock()
	for _, t := range todo {
		cache[t.key] = got[t.r.ID]
	}
}

// ---------------------------------------------------------------- deterministic checks
// Rule Language 1.7: the outcome is always said with fixed words, and open text values are always
// in double quotes, copied exactly. Those parts are parsed here without the LLM.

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

// applyOutcomes overrides the LLM's outcome with the deterministic parse wherever that parse is certain.
func applyOutcomes(got map[string]Rule, todo []todoItem) map[string]Rule {
	out := make(map[string]Rule, len(got))
	for id, r := range got {
		out[id] = r
	}
	for _, t := range todo {
		r := out[t.r.ID]
		o := parseOutcome(t.r.Text)
		before := r
		if o.decision != "" {
			r.Then.Decision = o.decision
		}
		if o.reason != "" {
			r.Then.Reason = o.reason
		}
		if o.freeze != nil {
			r.Then.Freeze = *o.freeze
		}
		r.Then.Freeze = r.Then.Freeze && r.Then.Decision == "DECLINE"
		if o.stop != nil {
			r.Stop = *o.stop
		}
		if r.Then != before.Then || r.Stop != before.Stop {
			log.Printf("rule %s: outcome corrected by parser: %+v stop=%v -> %+v stop=%v",
				t.r.ID, before.Then, before.Stop, r.Then, r.Stop)
		}
		out[t.r.ID] = r
	}
	return out
}

func collectStrings(c any, out map[string]bool) {
	switch x := c.(type) {
	case map[string]any:
		for k, v := range x {
			if k == "fact" || k == "op" {
				continue
			}
			collectStrings(v, out)
		}
	case []any:
		for _, v := range x {
			collectStrings(v, out)
		}
	case string:
		out[x] = true
	}
}

// literalMismatch returns a description of the first quoted value in a text that is not a string value of
// its compiled condition ("" if all are present).
func literalMismatch(got map[string]Rule, todo []todoItem) string {
	for _, t := range todo {
		vals := map[string]bool{}
		collectStrings(got[t.r.ID].When, vals)
		for _, m := range quotedRe.FindAllStringSubmatch(t.r.Text, -1) {
			if !vals[m[1]] {
				return fmt.Sprintf("%s: %q", t.r.ID, m[1])
			}
		}
	}
	return ""
}

func callGemini(model, prompt string, timeout time.Duration) (any, error) {
	gen := map[string]any{"temperature": 0, "responseMimeType": "application/json"}
	if strings.HasPrefix(model, "gemini-2.5") {
		tb := 128
		if strings.Contains(model, "flash") {
			tb = 0
		}
		gen["thinkingConfig"] = map[string]any{"thinkingBudget": tb}
	} else if strings.HasPrefix(model, "gemini-3") {
		gen["thinkingConfig"] = map[string]any{"thinkingLevel": "low"} // keep latency inside 8 s
	}
	body, _ := json.Marshal(map[string]any{
		"systemInstruction": map[string]any{"parts": []any{map[string]any{"text": systemPrompt}}},
		"contents":          []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": prompt}}}},
		"generationConfig":  gen,
	})
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	url := "https://generativelanguage.googleapis.com/v1beta/models/" + model + ":generateContent"
	req, _ := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-goog-api-key", geminiKey)
	resp, err := httpc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		err := fmt.Errorf("%s HTTP %d", model, resp.StatusCode)
		if resp.StatusCode == 404 {
			dropModel(model) // retired or unknown model: never try it again
		}
		if resp.StatusCode == 401 || resp.StatusCode == 403 { // bad or unauthorised key: no model can succeed
			return nil, errPermanent{err}
		}
		return nil, err
	}
	var data struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text string `json:"text"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, err
	}
	if len(data.Candidates) == 0 || len(data.Candidates[0].Content.Parts) == 0 {
		return nil, errors.New("empty response")
	}
	return decodeJSON([]byte(data.Candidates[0].Content.Parts[0].Text))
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

func checkCompiled(out any, todo []todoItem) (map[string]Rule, error) {
	m, _ := out.(map[string]any)
	items, ok := m["rules"].([]any)
	if !ok {
		return nil, errors.New("no rules list")
	}
	by := map[string]Rule{}
	for _, it := range items {
		r, _ := it.(map[string]any)
		id, _ := r["id"].(string)
		then, _ := r["then"].(map[string]any)
		dec, _ := then["decision"].(string)
		rea, _ := then["reason"].(string)
		if !Decisions[dec] || !Reasons[rea] {
			return nil, fmt.Errorf("bad outcome %s", id)
		}
		if !validCond(r["when"], 0) {
			return nil, fmt.Errorf("bad condition %s", id)
		}
		fz, _ := then["freeze"].(bool)
		st, _ := r["stop"].(bool)
		by[id] = Rule{ID: id, When: r["when"], Then: Then{dec, rea, fz && dec == "DECLINE"}, Stop: st}
	}
	for _, t := range todo {
		if _, ok := by[t.r.ID]; !ok {
			return nil, fmt.Errorf("missing %s", t.r.ID)
		}
	}
	return by, nil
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

// ---------------------------------------------------------------- model rotation
// Free-tier model names change (gemini-2.5-flash was retired by Dec 2026): the rotation is built from
// the models the API actually lists, preferring GEMINI_MODELS order, and a model answering 404 is dropped.

var (
	rotMu  sync.Mutex
	rotCur []string
)

func rotation() []string {
	rotMu.Lock()
	defer rotMu.Unlock()
	if len(rotCur) == 0 {
		return models
	}
	return rotCur
}

func dropModel(m string) {
	rotMu.Lock()
	defer rotMu.Unlock()
	base := rotCur
	if len(base) == 0 {
		base = models
	}
	var keep []string
	for _, x := range base {
		if x != m {
			keep = append(keep, x)
		}
	}
	if len(keep) > 0 {
		rotCur = keep
		log.Printf("model %s dropped; rotation now %v", m, keep)
	}
}

// chooseModels orders available model ids: configured ones first (in GEMINI_MODELS order), then other
// plain text "flash" models, newest name first. Pure function for testing.
func chooseModels(available []string, preferred []string) []string {
	avail := map[string]bool{}
	for _, a := range available {
		avail[a] = true
	}
	var out []string
	seen := map[string]bool{}
	for _, p := range preferred {
		if avail[p] && !seen[p] {
			out, seen[p] = append(out, p), true
		}
	}
	var extra []string
	for _, a := range available {
		l := strings.ToLower(a)
		if seen[a] || !strings.HasPrefix(l, "gemini-") || !strings.Contains(l, "flash") {
			continue
		}
		skip := false
		for _, bad := range []string{"image", "tts", "live", "audio", "embedding", "thinking", "exp", "8b"} {
			if strings.Contains(l, bad) {
				skip = true
			}
		}
		if !skip {
			extra = append(extra, a)
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(extra)))
	out = append(out, extra...)
	if len(out) > 4 {
		out = out[:4]
	}
	return out
}

// DiscoverModels lists the models the key can use and sets the rotation. Best effort: on any failure the
// configured list stays in use.
func DiscoverModels() {
	if geminiKey == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET",
		"https://generativelanguage.googleapis.com/v1beta/models?pageSize=1000", nil)
	req.Header.Set("x-goog-api-key", geminiKey)
	resp, err := httpc.Do(req)
	if err != nil {
		log.Printf("model discovery failed: %v", err)
		return
	}
	defer resp.Body.Close()
	var data struct {
		Models []struct {
			Name    string   `json:"name"`
			Methods []string `json:"supportedGenerationMethods"`
		} `json:"models"`
	}
	if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&data) != nil {
		log.Printf("model discovery failed: HTTP %d", resp.StatusCode)
		return
	}
	var avail []string
	for _, m := range data.Models {
		for _, g := range m.Methods {
			if g == "generateContent" {
				avail = append(avail, strings.TrimPrefix(m.Name, "models/"))
				break
			}
		}
	}
	got := chooseModels(avail, models)
	if len(got) == 0 {
		log.Printf("model discovery: no usable flash model among %d; keeping %v", len(avail), models)
		return
	}
	rotMu.Lock()
	rotCur = got
	rotMu.Unlock()
	log.Printf("model rotation: %v", got)
}
