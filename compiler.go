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

func compileBatch(todo []todoItem, deadline time.Time) (map[string]Rule, error) {
	items := make([]map[string]string, len(todo))
	for i, t := range todo {
		items[i] = map[string]string{"id": t.r.ID, "text": t.r.Text}
	}
	b, _ := json.Marshal(items)
	prompt := "Compile these rules:\n" + string(b)
	var last error
	for attempt := 0; time.Until(deadline) > 300*time.Millisecond; attempt++ {
		model := models[attempt%len(models)]
		to := time.Until(deadline) - 100*time.Millisecond
		if to < 500*time.Millisecond {
			to = 500 * time.Millisecond
		}
		out, err := callGemini(model, prompt, to)
		if err == nil {
			var got map[string]Rule
			got, err = checkCompiled(out, todo)
			if err == nil {
				cacheMu.Lock()
				for _, t := range todo {
					cache[t.key] = got[t.r.ID]
				}
				cacheMu.Unlock()
				return got, nil
			}
		}
		last = err
		log.Printf("compile attempt %d (%s) failed: %v", attempt+1, model, err)
		// 429/5xx/bad output: go straight to the next model; pause briefly after a full cycle
		if (attempt+1)%len(models) == 0 {
			time.Sleep(300 * time.Millisecond)
		}
	}
	return nil, fmt.Errorf("compile failed: %v", last)
}

func callGemini(model, prompt string, timeout time.Duration) (any, error) {
	gen := map[string]any{"temperature": 0, "responseMimeType": "application/json"}
	if strings.HasPrefix(model, "gemini-2.5") {
		tb := 128
		if strings.Contains(model, "flash") {
			tb = 0
		}
		gen["thinkingConfig"] = map[string]any{"thinkingBudget": tb}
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
		return nil, fmt.Errorf("%s HTTP %d", model, resp.StatusCode)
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
