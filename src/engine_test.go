package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func jv(t *testing.T, s string) any {
	t.Helper()
	v, err := decodeJSON([]byte(s))
	if err != nil {
		t.Fatalf("bad test JSON %q: %v", s, err)
	}
	return v
}

// Rule Language §1.4 operator semantics, including the missing / type-mismatch box.
func TestEvalLeaf(t *testing.T) {
	tests := []struct {
		name string
		op   string
		fact any
		val  string
		want bool
	}{
		{"eq int", "eq", int64(5), `5`, true},
		{"bool is not number 1", "eq", true, `1`, false},
		{"string 7000 vs number", "eq", int64(7000), `"7000"`, false},
		{"neq type mismatch is false", "neq", int64(7000), `"7000"`, false},
		{"neq missing is false", "neq", nil, `"x"`, false},
		{"case-sensitive eq", "eq", "Cash", `"cash"`, false},
		{"gte boundary", "gte", int64(60), `60`, true},
		{"gt boundary", "gt", int64(60), `60`, false},
		{"lt on string fact", "lt", "5", `10`, false},
		{"big int over 32 bits", "gt", int64(5000000000), `4999999999`, true},
		{"in", "in", "BD", `["IN","BD"]`, true},
		{"in empty", "in", "BD", `[]`, false},
		{"not_in empty", "not_in", "BD", `[]`, true},
		{"not_in missing is false", "not_in", nil, `["BD"]`, false},
		{"in wrong elem type", "in", int64(1), `["1"]`, false},
		{"contains_any case-insensitive", "contains_any", "Need LOAN now", `["loan"]`, true},
		{"contains_any bangla", "contains_any", "দ্রুত ঋণ চাই", `["ঋণ"]`, true},
		{"contains_any empty list", "contains_any", "abc", `[]`, false},
		{"contains_any empty string elem", "contains_any", "abc", `[""]`, true},
		{"contains_any non-string fact", "contains_any", int64(5), `["5"]`, false},
		{"is_missing nil", "is_missing", nil, `null`, true},
		{"is_missing empty string present", "is_missing", "", `null`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := evalLeaf(tt.op, tt.fact, jv(t, tt.val)); got != tt.want {
				t.Errorf("evalLeaf(%s, %v, %s) = %v; want %v", tt.op, tt.fact, tt.val, got, tt.want)
			}
		})
	}
}

func TestEvalCondGroups(t *testing.T) {
	facts := map[string]any{"a": int64(1)}
	tests := []struct {
		name, cond string
		want       bool
	}{
		{"empty all is true", `{"all":[]}`, true},
		{"empty any is false", `{"any":[]}`, false},
		{"not over missing leaf", `{"not":{"fact":"zz","op":"eq","value":1}}`, true},
		{"nested", `{"all":[{"fact":"a","op":"eq","value":1},{"any":[{"fact":"zz","op":"is_missing"}]}]}`, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := evalCond(jv(t, tt.cond), facts); got != tt.want {
				t.Errorf("got %v; want %v", got, tt.want)
			}
		})
	}
}

const cust = `{"id":"C-1","segment":"GENERAL","age_band":"26-35","account_age_days":1,"last_active_days":1,"avg_monthly_out":0,"home_geo":"X"}`

func bill(sid string, seq, amt int) string {
	return fmt.Sprintf(`{"session_id":%q,"seq":%d,"type":"BILL_PAY","ts":"2026-12-10T22:%02d:00+06:00",`+
		`"received_at":"2026-12-10T22:%02d:00+06:00","customer":%s,"account_id":"A-1","amount":%d,"biller_category":"GAS"}`,
		sid, seq, seq%60, seq%60, cust, amt)
}

func TestValidate(t *testing.T) {
	base := bill("S", 2, 5)
	tests := []struct {
		name, from, to, want string
	}{
		{"ok", "", "", ""},
		{"zero amount", `"amount":5`, `"amount":0`, "INVALID_FIELD"},
		{"float amount", `"amount":5`, `"amount":5.0`, "INVALID_FIELD"},
		{"bool amount", `"amount":5`, `"amount":true`, "INVALID_FIELD"},
		{"null amount", `"amount":5`, `"amount":null`, "MISSING_FIELD"},
		{"unknown type", `"BILL_PAY"`, `"NOPE"`, "UNKNOWN_TYPE"},
		{"bad ts offset", `"ts":"2026-12-10T22:02:00+06:00"`, `"ts":"2026-12-10T22:02:00Z"`, "INVALID_FIELD"},
		{"bad segment", `"GENERAL"`, `"general"`, "INVALID_FIELD"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ""
			if e := Validate(jv(t, strings.Replace(base, tt.from, tt.to, 1))); e != nil {
				got = e.Code
			}
			if got != tt.want {
				t.Errorf("got %q; want %q", got, tt.want)
			}
		})
	}
	if e := Validate(jv(t, `[1]`)); e == nil || e.Code != "MALFORMED_JSON" {
		t.Errorf("array body: got %v; want MALFORMED_JSON", e)
	}
}

func post(t *testing.T, srv *httptest.Server, body string) (int, map[string]any) {
	t.Helper()
	r, err := http.Post(srv.URL+"/decide", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	var m map[string]any
	_ = json.NewDecoder(r.Body).Decode(&m)
	return r.StatusCode, m
}

func newServer() *httptest.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /decide", handleDecide)
	return httptest.NewServer(mux)
}

func start(sid string, balance, gapMs int) string {
	return fmt.Sprintf(`{"session_id":%q,"seq":1,"type":"SESSION_START","ts":"2026-12-10T22:00:00+06:00",`+
		`"received_at":"2026-12-10T22:00:00+06:00","config":{"night_start":"2026-12-10T22:00:00+06:00",`+
		`"night_end":"2026-12-11T04:00:00+06:00","hold_capacity_per_hour":1,"gap_timeout_ms":%d,`+
		`"accounts":[{"account_id":"A-1","customer_id":"C-1","balance":%d}],`+
		`"rules":{"version":"v","default":{"decision":"APPROVE","reason":"NONE"},"rules":[]}}}`, sid, gapMs, balance)
}

// Rush hour: 30 concurrent, shuffled debits on one account must approve exactly balance/amount.
// Run with -race to check the per-night locking.
func TestRushConcurrency(t *testing.T) {
	srv := newServer()
	defer srv.Close()
	for n := 0; n < 4; n++ { // several nights at once (isolation)
		sid := fmt.Sprintf("RUSH-%d", n)
		if st, _ := post(t, srv, start(sid, 1000, 1500)); st != 200 {
			t.Fatalf("start %s: %d", sid, st)
		}
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	approved := map[string]int{}
	for n := 0; n < 4; n++ {
		for i := 31; i >= 2; i-- {
			wg.Add(1)
			go func(sid string, seq int) {
				defer wg.Done()
				_, m := post(t, srv, bill(sid, seq, 100))
				if m["decision"] == "APPROVE" {
					mu.Lock()
					approved[sid]++
					mu.Unlock()
				}
			}(fmt.Sprintf("RUSH-%d", n), i)
		}
	}
	wg.Wait()
	for n := 0; n < 4; n++ {
		sid := fmt.Sprintf("RUSH-%d", n)
		if approved[sid] != 10 {
			t.Errorf("%s approved %d; want 10", sid, approved[sid])
		}
	}
	// duplicate returns the stored first answer; changed payload is a mismatch
	_, a := post(t, srv, bill("RUSH-0", 2, 100))
	_, b := post(t, srv, bill("RUSH-0", 2, 100))
	if a["decision"] != b["decision"] || a["balance_after"] != b["balance_after"] {
		t.Errorf("duplicate differs: %v vs %v", a, b)
	}
	if st, m := post(t, srv, bill("RUSH-0", 2, 99)); st != 409 || m["error"] != "PAYLOAD_MISMATCH" {
		t.Errorf("mismatch: %d %v", st, m)
	}
}

// A lost seq is given up after the gap timeout; its late copy is STALE_SEQ.
func TestGapAndStale(t *testing.T) {
	srv := newServer()
	defer srv.Close()
	post(t, srv, start("GAP", 1000, 200))
	if st, m := post(t, srv, bill("GAP", 3, 10)); st != 200 || m["balance_after"] != float64(990) {
		t.Fatalf("seq 3 after gap: %d %v", st, m)
	}
	if st, m := post(t, srv, bill("GAP", 2, 10)); st != 409 || m["error"] != "STALE_SEQ" {
		t.Errorf("late copy: %d %v", st, m)
	}
}

func TestOversizedBodyRejected(t *testing.T) {
	srv := newServer()
	defer srv.Close()
	big := `{"session_id":"` + strings.Repeat("a", maxBody+10) + `"}`
	if st, m := post(t, srv, big); st != 400 || m["error"] != "MALFORMED_JSON" {
		t.Errorf("oversized body: %d %v", st, m)
	}
}
