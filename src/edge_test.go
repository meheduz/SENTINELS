package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// Hidden-test edge cases. Expected values come from the Problem Statement / Rule Language text.

type nightT struct {
	t   *testing.T
	url string
	sid string
}

func ts2(m int) string { return fmt.Sprintf("2026-12-10T%02d:%02d:00+06:00", 22+m/60, m%60) }

func (n *nightT) env(seq, m int, typ string) string {
	return fmt.Sprintf(`"session_id":%q,"seq":%d,"type":%q,"ts":%q,"received_at":%q`, n.sid, seq, typ, ts2(m), ts2(m))
}

func (n *nightT) send(body string) (int, map[string]any) {
	st, m := 0, map[string]any{}
	res := rawPost(n.t, n.url, body)
	i := strings.IndexByte(res, ' ')
	fmt.Sscan(res[:i], &st)
	_ = json.Unmarshal([]byte(res[i+1:]), &m)
	return st, m
}

func rulesJSON(def string, rules ...[4]string) string { // id, priority, enabled, text
	var rs []string
	for _, r := range rules {
		rs = append(rs, fmt.Sprintf(`{"id":%q,"priority":%s,"enabled":%s,"text":%q}`, r[0], r[1], r[2], r[3]))
	}
	return fmt.Sprintf(`{"version":"v","default":{"decision":%q,"reason":"NONE"},"rules":[%s]}`, def, strings.Join(rs, ","))
}

func (n *nightT) start(cap int, accts string, rules string) {
	st, m := n.send(fmt.Sprintf(`{%s,"config":{"night_start":%q,"night_end":"2026-12-11T04:00:00+06:00","hold_capacity_per_hour":%d,"gap_timeout_ms":300,"accounts":[%s],"rules":%s}}`,
		n.env(1, 0, "SESSION_START"), ts2(0), cap, accts, rules))
	if st != 200 {
		n.t.Fatalf("start %s: %d %v", n.sid, st, m)
	}
}

func cu(id string, extra string) string {
	return fmt.Sprintf(`{"id":%q,"segment":"GENERAL","age_band":"26-35","account_age_days":400,"last_active_days":1,"avg_monthly_out":10000,"home_geo":"Rajshahi"%s}`, id, extra)
}

func (n *nightT) transfer(seq, m int, acct, cid string, amt int, rail, cp string, memo string) string {
	mm := ""
	if memo != "" {
		mm = fmt.Sprintf(`,"memo":%q`, memo)
	}
	return fmt.Sprintf(`{%s,"customer":%s,"account_id":%q,"amount":%d,"rail":%q,"device_id":"D","geo":"Dhaka","counterparty":{"account_id":%q,"bank":"B","name":"N","first_seen":null}%s}`,
		n.env(seq, m, "TRANSFER"), cu(cid, ""), acct, amt, rail, cp, mm)
}

func acc(id, cid string, bal int) string {
	return fmt.Sprintf(`{"account_id":%q,"customer_id":%q,"balance":%d}`, id, cid, bal)
}

func eqJSON(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

func expect(t *testing.T, name string, got, want any) {
	t.Helper()
	if !eqJSON(got, want) {
		t.Errorf("%s:\n got  %v\n want %v", name, got, want)
	}
}

func TestEdgeMultipleRules(t *testing.T) {
	srv := newServer()
	defer srv.Close()
	n := &nightT{t, srv.URL, "EM"}
	n.start(5, acc("A-1", "C-1", 100000), rulesJSON("APPROVE",
		[4]string{"R-B", "20", "true", "If the amount is at least 100 Taka, decline it as mule activity and keep checking the rest."},
		[4]string{"R-A", "20", "true", "If the amount is at least 100 Taka, hold it for the analysts as an account takeover and keep checking the rest."},
		[4]string{"R-C", "10", "true", "If the amount is at least 100 Taka, approve it with no fraud reason and keep checking the rest."},
		[4]string{"R-D", "30", "true", "If the amount is at least 100 Taka, hold it for the analysts as mule activity and don't check any further rules."},
		[4]string{"R-E", "40", "true", "If the amount is at least 100 Taka, decline it as card testing and keep checking the rest."},
		[4]string{"R-OFF", "1", "false", "If the number of bill payments from this account in the 20 minutes before this one is 0 or more, decline it as card testing and don't check any further rules."},
	))
	_, m := n.send(n.transfer(2, 1, "A-1", "C-1", 500, "NPSB", "X-1", ""))
	// evaluation order: priority, then id code points: R-C(10), R-A(20), R-B(20), R-D(30, stop); R-E never evaluated
	expect(t, "matched order", m["matched_rules"], []string{"R-C", "R-A", "R-B", "R-D"})
	expect(t, "reasons: distinct non-NONE in order", m["reason_codes"], []string{"ACCOUNT_TAKEOVER", "MULE_ACTIVITY"})
	expect(t, "most severe decision", m["decision"], "DECLINE")
	expect(t, "disabled rule's facts not echoed", m["facts"], map[string]any{})
}

func TestEdgeMissingFacts(t *testing.T) {
	srv := newServer()
	defer srv.Close()
	n := &nightT{t, srv.URL, "MF"}
	n.start(5, acc("A-1", "C-1", 100000), rulesJSON("APPROVE",
		[4]string{"N1", "1", "true", `If the memo is not equal to "x", decline it as mule activity and keep checking the rest.`},
		[4]string{"N2", "2", "true", `If it is not the case that the memo is not equal to "x", hold it for the analysts as card testing and keep checking the rest.`},
		[4]string{"N3", "3", "true", `If the memo is none of these: "x", decline it as account takeover and keep checking the rest.`},
		[4]string{"N4", "4", "true", `If it is not the case that either the memo is one of "a", "b" or the merchant's country is "BD", approve it with no fraud reason and keep checking the rest.`},
		[4]string{"N5", "5", "true", `If the customer's fraud risk score is less than 1000, decline it as mule activity and freeze the account, and keep checking the rest.`},
	))
	_, m := n.send(n.transfer(2, 1, "A-1", "C-1", 500, "NPSB", "X-1", ""))
	// memo absent: neq/not_in are false; not(...) of a false leaf is true; undefined fact never matches
	expect(t, "matched", m["matched_rules"], []string{"N2", "N4"})
	expect(t, "decision", m["decision"], "HOLD")
	expect(t, "facts: undefined omitted, event.* not echoed", m["facts"], map[string]any{})
}

func TestEdgeQuotedAndNumbers(t *testing.T) {
	cases := []struct{ text, wantWhen string }{
		{`If the memo contains any of these, ignoring case: "Cash, now!", "বিকাশ (bKash)", "50% off; today", decline it as a social engineering scam and keep checking the rest.`,
			`{"fact":"event.memo","op":"contains_any","value":["Cash, now!","বিকাশ (bKash)","50% off; today"]}`},
		{`If the amount is more than 0 Taka and the customer's account was opened at least -5 days before tonight, hold it for the analysts as mule activity and keep checking the rest.`,
			`{"all":[{"fact":"event.amount","op":"gt","value":0},{"fact":"event.customer.account_age_days","op":"gte","value":-5}]}`},
		{`If the amount is at least 9007199254740993 Taka, decline it as mule activity and keep checking the rest.`,
			`{"fact":"event.amount","op":"gte","value":9007199254740993}`},
		{`If the payee's name is "O'Brien & Sons, Ltd.", decline it as mule activity and keep checking the rest.`,
			`{"fact":"event.counterparty.name","op":"eq","value":"O'Brien & Sons, Ltd."}`},
		{`Hold it for the analysts as mule activity. The rule matches when the amount is at least 700 Taka. Keep checking the rest.`,
			`{"fact":"event.amount","op":"gte","value":700}`},
	}
	for i, c := range cases {
		r, err := ParseRule(fmt.Sprint("Q", i), c.text)
		if err != nil {
			t.Errorf("Q%d: %v", i, err)
			continue
		}
		var want any
		want, _ = decodeJSON([]byte(c.wantWhen))
		got, _ := json.Marshal(r.When)
		w, _ := json.Marshal(want)
		if string(got) != string(w) {
			t.Errorf("Q%d:\n got  %s\n want %s", i, got, w)
		}
	}
	// large integers compare exactly (no float rounding)
	if !evalLeaf("gte", int64(9007199254740993), json.Number("9007199254740993")) ||
		evalLeaf("gt", int64(9007199254740993), json.Number("9007199254740993")) {
		t.Error("large integer comparison not exact")
	}
}

// A RULES_UPDATE that arrives after the event that follows it must still apply to that event.
func TestEdgeBufferedRulesUpdate(t *testing.T) {
	srv := newServer()
	defer srv.Close()
	n := &nightT{t, srv.URL, "BR"}
	n.start(5, acc("A-1", "C-1", 100000), rulesJSON("APPROVE"))
	upd := fmt.Sprintf(`{%s,"rules":%s}`, n.env(2, 1, "RULES_UPDATE"), rulesJSON("APPROVE",
		[4]string{"R1", "1", "true", "If the amount is at least 100 Taka, decline it as mule activity and keep checking the rest."}))
	var wg sync.WaitGroup
	var m3 map[string]any
	wg.Add(1)
	go func() { defer wg.Done(); _, m3 = n.send(n.transfer(3, 2, "A-1", "C-1", 500, "NPSB", "X", "")) }()
	time.Sleep(50 * time.Millisecond)
	n.send(upd)
	wg.Wait()
	expect(t, "event after buffered update uses new rules", m3["decision"], "DECLINE")
}

func TestEdgeDuplicatesAndGaps(t *testing.T) {
	srv := newServer()
	defer srv.Close()
	n := &nightT{t, srv.URL, "DG"}
	n.start(5, acc("A-1", "C-1", 1000), rulesJSON("APPROVE"))
	a := n.transfer(2, 1, "A-1", "C-1", 100, "NPSB", "X", "")
	// same seq concurrently: exactly one effect, identical answers
	var wg sync.WaitGroup
	res := make([]string, 10)
	for i := range res {
		wg.Add(1)
		go func(i int) { defer wg.Done(); res[i] = rawPost(t, srv.URL, a) }(i)
	}
	wg.Wait()
	for _, r := range res {
		if r != res[0] {
			t.Fatalf("concurrent duplicates differ: %s vs %s", r, res[0])
		}
	}
	_, m := n.send(n.transfer(3, 2, "A-1", "C-1", 1, "NPSB", "X", ""))
	expect(t, "debited once", m["balance_after"], 899.0)
	// different payload, same seq; received_at alone may differ
	st, e := n.send(n.transfer(2, 1, "A-1", "C-1", 101, "NPSB", "X", ""))
	expect(t, "payload mismatch", []any{st, e["error"]}, []any{409.0, "PAYLOAD_MISMATCH"})
	b := strings.Replace(a, `"received_at":"`+ts2(1)+`"`, `"received_at":"`+ts2(3)+`"`, 1)
	st, _ = n.send(b)
	expect(t, "received_at ignored for duplicates", st, 200)
	// buffered (future) seq with different payload
	go n.send(n.transfer(6, 5, "A-1", "C-1", 1, "NPSB", "X", ""))
	time.Sleep(30 * time.Millisecond)
	st, e = n.send(n.transfer(6, 5, "A-1", "C-1", 2, "NPSB", "X", ""))
	expect(t, "buffered payload mismatch", []any{st, e["error"]}, []any{409.0, "PAYLOAD_MISMATCH"})
	// seqs 4,5 lost: 6 is processed after the gap timeouts, late 4 is stale
	time.Sleep(900 * time.Millisecond)
	st, e = n.send(n.transfer(4, 3, "A-1", "C-1", 1, "NPSB", "X", ""))
	expect(t, "late copy stale", []any{st, e["error"]}, []any{409.0, "STALE_SEQ"})
}

func TestEdgeLedgerInteractions(t *testing.T) {
	srv := newServer()
	defer srv.Close()
	n := &nightT{t, srv.URL, "LI"}
	n.start(1, acc("A-1", "C-1", 1000)+","+acc("A-2", "C-2", 0), rulesJSON("APPROVE",
		[4]string{"H", "1", "true", "If the amount is at least 500 Taka, hold it for the analysts as mule activity and keep checking the rest."},
		[4]string{"F", "2", "true", "If the amount is at least 900 Taka, decline it as mule activity, freeze the account, and keep checking the rest."}))
	_, m := n.send(n.transfer(2, 1, "A-1", "C-1", 600, "INTERNAL", "A-2", ""))
	expect(t, "held internal reserves", []any{m["decision"], m["balance_after"]}, []any{"HOLD", 400.0})
	_, m = n.send(n.transfer(3, 2, "A-1", "C-1", 500, "NPSB", "X", ""))
	expect(t, "hold reserve counts for funds", m["reason_codes"], []string{"INSUFFICIENT_FUNDS"})
	_, m = n.send(n.transfer(4, 3, "A-2", "C-2", 1, "NPSB", "X", ""))
	expect(t, "held internal not yet credited", m["reason_codes"], []string{"INSUFFICIENT_FUNDS"})
	n.send(fmt.Sprintf(`{%s,"ref_seq":2,"verdict":"LEGIT"}`, n.env(5, 4, "ANALYST_VERDICT")))
	_, m = n.send(n.transfer(6, 5, "A-2", "C-2", 600, "NPSB", "X", ""))
	expect(t, "LEGIT credits receiver; capacity used so HOLD->APPROVE", []any{m["decision"], m["reason_codes"], m["balance_after"]},
		[]any{"APPROVE", []string{"HOLD_CAPACITY_EXCEEDED"}, 0.0})
	n.send(fmt.Sprintf(`{%s,"customer":%s,"account_id":"A-1","amount":5000,"source":"Co"}`, n.env(7, 6, "SALARY_CREDIT"), cu("C-1", "")))
	_, m = n.send(n.transfer(8, 7, "A-1", "C-1", 950, "NPSB", "X", ""))
	expect(t, "decline+freeze", []any{m["decision"], m["actions"]}, []any{"DECLINE", []map[string]string{{"type": "FREEZE", "account_id": "A-1"}}})
	_, m = n.send(fmt.Sprintf(`{%s,"customer":%s,"account_id":"A-1","amount":5,"source_country":"AE"}`, n.env(9, 8, "REMITTANCE_IN"), cu("C-1", "")))
	expect(t, "credit into frozen account", []any{m["decision"], m["balance_after"]}, []any{"APPROVE", 5405.0})
	_, m = n.send(n.transfer(10, 9, "A-1", "C-1", 1, "INTERNAL", "A-2", ""))
	expect(t, "frozen declines first", m["reason_codes"], []string{"ACCOUNT_FROZEN"})
}

func TestEdgeSessionIsolation(t *testing.T) {
	srv := newServer()
	defer srv.Close()
	a := &nightT{t, srv.URL, "ISO-A"}
	b := &nightT{t, srv.URL, "ISO-B"}
	a.start(5, acc("A-1", "C-1", 1000), rulesJSON("APPROVE"))
	b.start(5, acc("A-1", "C-1", 50), rulesJSON("APPROVE"))
	_, m := a.send(a.transfer(2, 1, "A-1", "C-1", 300, "NPSB", "X", ""))
	expect(t, "night A", m["balance_after"], 700.0)
	_, m = b.send(b.transfer(2, 1, "A-1", "C-1", 30, "NPSB", "X", ""))
	expect(t, "night B unaffected by A", m["balance_after"], 20.0)
}

// Rule text containing the parser's placeholder characters must not panic (a
// RULES_UPDATE compile runs in an unrecovered goroutine; a panic would kill the process).
func TestEdgePlaceholderCharsNoPanic(t *testing.T) {
	for _, s := range []string{"Decline it as mule activity if the memo is ⟦3⟧.", "Decline it as mule activity if the memo is one of ⟪9⟫."} {
		if _, err := ParseRule("P", s); err == nil {
			t.Logf("%q compiled without error (acceptable)", s)
		}
	}
	if _, err := CompileRules(map[string]any{"version": "v", "default": map[string]any{"decision": "APPROVE", "reason": "NONE"},
		"rules": []any{map[string]any{"id": "P", "priority": json.Number("1"), "enabled": true, "text": "Decline it as mule activity if the memo is ⟦3⟧."}}}, time.Now().Add(time.Second)); err == nil {
		t.Log("ruleset compiled (acceptable); no panic is what matters")
	}
}

// §1.7: neq is said "is not equal to" / "is something other than"; enum values may be
// said in plain words. The value must be the enum, not the raw lowercased word.
func TestEdgeEnumNeqWording(t *testing.T) {
	o := ", decline it as mule activity and keep checking the rest."
	cases := map[string]string{
		"If the transfer is sent by something other than RTGS":      `{"fact":"event.rail","op":"neq","value":"RTGS"}`,
		"If the rail is not equal to NPSB":                          `{"fact":"event.rail","op":"neq","value":"NPSB"}`,
		"If the transfer is not sent by RTGS":                       `{"fact":"event.rail","op":"neq","value":"RTGS"}`,
		"If the customer's segment is something other than elderly": `{"fact":"event.customer.segment","op":"neq","value":"ELDERLY"}`,
		`If the payee's name is not equal to "RTGS Traders"`:        `{"fact":"event.counterparty.name","op":"neq","value":"RTGS Traders"}`,
		"If the amount is not equal to 500 Taka":                    `{"fact":"event.amount","op":"neq","value":500}`,
	}
	for s, want := range cases {
		r, err := ParseRule("X", s+o)
		got, _ := json.Marshal(r.When)
		if err != nil || string(got) != want {
			t.Errorf("%s:\n got  %s %v\n want %s", s, got, err, want)
		}
	}
}

// counterparty.first_seen_days is described as "how many days ago, counted on a calendar in
// Dhaka, the customer first paid this payee"; the calendar phrase must not add a condition.
func TestEdgeFirstSeenDaysCalendar(t *testing.T) {
	o := ", hold it for the analysts as mule activity and keep checking the rest."
	want := `{"fact":"counterparty.first_seen_days","op":"lte","value":2}`
	for _, s := range []string{
		"If this customer first paid this payee 2 days ago or less, counted on a calendar in Dhaka",
		"If the customer first paid this payee no more than 2 days ago, counted on a calendar in Dhaka",
		"If, counted on a calendar in Dhaka, the customer first paid this payee 2 days ago or less",
	} {
		r, err := ParseRule("X", s+o)
		got, _ := json.Marshal(r.When)
		if err != nil || string(got) != want {
			t.Errorf("%s:\n got  %s %v\n want %s", s, got, err, want)
		}
	}
}

// Keyword-table descriptions used as wording: home_geo "the customer's usual city or district",
// memo "free text the customer wrote on a transfer or MFS cash-out".
func TestEdgeKeywordDescriptions(t *testing.T) {
	o := ", decline it as mule activity and keep checking the rest."
	cases := map[string]string{
		`If the customer's usual city or district is "Dhaka"`: `{"fact":"event.customer.home_geo","op":"eq","value":"Dhaka"}`,
		`If the free text the customer wrote on the transfer contains any of these, ignoring case: "loan", "gift"`: `{"fact":"event.memo","op":"contains_any","value":["loan","gift"]}`,
	}
	for s, want := range cases {
		r, err := ParseRule("X", s+o)
		got, _ := json.Marshal(r.When)
		if err != nil || string(got) != want {
			t.Errorf("%s:\n got  %s %v\n want %s", s, got, err, want)
		}
	}
}
