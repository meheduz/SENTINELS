// Night Watch core: validation, per-night state, features, rule evaluation, decision pipeline.
package main

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/text/unicode/norm"
)

// ------------------------------------------------------------------ constants

func set(xs ...string) map[string]bool {
	m := make(map[string]bool, len(xs))
	for _, x := range xs {
		m[x] = true
	}
	return m
}

var (
	EventTypes = set("ANALYST_VERDICT", "BENEFICIARY_ADD", "BILL_PAY", "CARD_TXN", "DEVICE_CHANGE",
		"LOGIN", "MFS_CASHOUT", "PASSWORD_RESET", "REMITTANCE_IN", "RULES_UPDATE",
		"SALARY_CREDIT", "SESSION_END", "SESSION_START", "SIM_SWAP", "TRANSFER")
	MoneyIn    = set("SALARY_CREDIT", "REMITTANCE_IN")
	MoneyOut   = set("TRANSFER", "MFS_CASHOUT", "CARD_TXN", "BILL_PAY")
	Segments   = set("STUDENT", "SALARIED", "BUSINESS", "ELDERLY", "EXPAT_FAMILY", "GENERAL")
	AgeBands   = set("18-25", "26-35", "36-45", "46-59", "60+")
	Rails      = set("NPSB", "BEFTN", "RTGS", "INTERNAL")
	EntryModes = set("ONLINE", "POS")
	Verdicts   = set("FRAUD", "LEGIT")
	Decisions  = set("APPROVE", "HOLD", "DECLINE")
	Reasons    = set("ACCOUNT_TAKEOVER", "MULE_ACTIVITY", "SOCIAL_ENGINEERING_SCAM", "CARD_TESTING",
		"DORMANT_REACTIVATION", "NONE")
)

func isMoney(t string) bool { return MoneyIn[t] || MoneyOut[t] }

var tsRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\+06:00$`)
var dateRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

const tsLayout = "2006-01-02T15:04:05-07:00"

type Action struct {
	Type      string `json:"type"`
	AccountID string `json:"account_id"`
}

type Resp struct {
	Decision     string         `json:"decision"`
	ReasonCodes  []string       `json:"reason_codes"`
	MatchedRules []string       `json:"matched_rules"`
	Actions      []Action       `json:"actions"`
	BalanceAfter *int64         `json:"balance_after,omitempty"`
	Facts        map[string]any `json:"facts,omitempty"`
	Explanation  string         `json:"explanation,omitempty"`
}

func ack() *Resp {
	return &Resp{Decision: "ACK", ReasonCodes: []string{"NONE"}, MatchedRules: []string{}, Actions: []Action{}}
}

type ApiError struct {
	Status int
	Code   string
}

func (e *ApiError) Error() string { return e.Code }

func missing() *ApiError { return &ApiError{400, "MISSING_FIELD"} }
func invalid() *ApiError { return &ApiError{400, "INVALID_FIELD"} }

// ------------------------------------------------------------------ JSON value helpers

// intOf: whole-number JSON value (json.Number without fraction/exponent, or int64). Booleans are not numbers.
func intOf(v any) (int64, bool) {
	switch x := v.(type) {
	case json.Number:
		s := string(x)
		if strings.ContainsAny(s, ".eE") {
			return 0, false
		}
		n, err := strconv.ParseInt(s, 10, 64)
		return n, err == nil
	case int64:
		return x, true
	case int:
		return int64(x), true
	}
	return 0, false
}

// numOf: any JSON number as float64 (for comparisons that also accept non-integer rule values).
func numOf(v any) (float64, bool) {
	switch x := v.(type) {
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case int64:
		return float64(x), true
	case int:
		return float64(x), true
	case float64:
		return x, true
	}
	return 0, false
}

func isNum(v any) bool { _, ok := numOf(v); return ok }

func posInt(v any) bool    { n, ok := intOf(v); return ok && n > 0 }
func nonnegInt(v any) bool { n, ok := intOf(v); return ok && n >= 0 }
func isStr(v any) bool     { _, ok := v.(string); return ok }
func isBool(v any) bool    { _, ok := v.(bool); return ok }
func enum(s map[string]bool) func(any) bool {
	return func(v any) bool { x, ok := v.(string); return ok && s[x] }
}

func tsOK(v any) bool {
	s, ok := v.(string)
	if !ok || !tsRe.MatchString(s) {
		return false
	}
	_, err := time.Parse(tsLayout, s)
	return err == nil
}

func dateOK(v any) bool {
	s, ok := v.(string)
	if !ok || !dateRe.MatchString(s) {
		return false
	}
	_, err := time.Parse("2006-01-02", s)
	return err == nil
}

func getPath(m map[string]any, path string) any {
	var cur any = m
	for _, p := range strings.Split(path, ".") {
		mm, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		v, ok := mm[p]
		if !ok {
			return nil
		}
		cur = v
	}
	return cur
}

// ------------------------------------------------------------------ validation

type field struct {
	name     string
	check    func(any) *ApiError // nil = ok
	nullable bool
}

func simple(f func(any) bool) func(any) *ApiError {
	return func(v any) *ApiError {
		if f(v) {
			return nil
		}
		return invalid()
	}
}

func checkBlock(v any, spec []field) *ApiError {
	obj, ok := v.(map[string]any)
	if !ok {
		return invalid()
	}
	for _, f := range spec {
		x, present := obj[f.name]
		if !present {
			return missing()
		}
		if x == nil {
			if f.nullable {
				continue
			}
			return missing()
		}
		if e := f.check(x); e != nil {
			return e
		}
	}
	return nil
}

func block(spec []field) func(any) *ApiError {
	return func(v any) *ApiError { return checkBlock(v, spec) }
}

var customerSpec = []field{
	{"id", simple(isStr), false}, {"segment", simple(enum(Segments)), false},
	{"age_band", simple(enum(AgeBands)), false}, {"account_age_days", simple(nonnegInt), false},
	{"last_active_days", simple(nonnegInt), false}, {"avg_monthly_out", simple(nonnegInt), false},
	{"home_geo", simple(isStr), false},
}
var counterpartySpec = []field{
	{"account_id", simple(isStr), false}, {"bank", simple(isStr), false}, {"name", simple(isStr), false},
	{"first_seen", simple(dateOK), true},
}
var merchantSpec = []field{{"id", simple(isStr), false}, {"category", simple(isStr), false}, {"country", simple(isStr), false}}
var beneficiarySpec = []field{{"account_id", simple(isStr), false}, {"bank", simple(isStr), false}, {"name", simple(isStr), false}}
var accountSpec = []field{{"account_id", simple(isStr), false}, {"customer_id", simple(isStr), false}, {"balance", simple(nonnegInt), false}}

func checkAccounts(v any) *ApiError {
	xs, ok := v.([]any)
	if !ok {
		return invalid()
	}
	for _, a := range xs {
		if e := checkBlock(a, accountSpec); e != nil {
			return e
		}
	}
	return nil
}

func rulesetOK(v any) bool {
	m, ok := v.(map[string]any)
	if !ok {
		return false
	}
	_, r := m["rules"].([]any)
	_, d := m["default"].(map[string]any)
	return r && d
}

var configSpec = []field{
	{"night_start", simple(tsOK), false}, {"night_end", simple(tsOK), false},
	{"hold_capacity_per_hour", simple(nonnegInt), false}, {"gap_timeout_ms", simple(posInt), false},
	{"accounts", checkAccounts, false}, {"rules", simple(rulesetOK), false},
}

var C = block(customerSpec)

var typeFields = map[string][]field{
	"ANALYST_VERDICT": {{"ref_seq", simple(posInt), false}, {"verdict", simple(enum(Verdicts)), false}},
	"BENEFICIARY_ADD": {{"customer", C, false}, {"beneficiary", block(beneficiarySpec), false}},
	"BILL_PAY": {{"customer", C, false}, {"account_id", simple(isStr), false}, {"amount", simple(posInt), false},
		{"biller_category", simple(isStr), false}},
	"CARD_TXN": {{"customer", C, false}, {"account_id", simple(isStr), false}, {"amount", simple(posInt), false},
		{"card_id", simple(isStr), false}, {"merchant", block(merchantSpec), false}, {"entry_mode", simple(enum(EntryModes)), false}},
	"DEVICE_CHANGE": {{"customer", C, false}, {"old_device_id", simple(isStr), false}, {"new_device_id", simple(isStr), false}},
	"LOGIN": {{"customer", C, false}, {"device_id", simple(isStr), false}, {"geo", simple(isStr), false},
		{"success", simple(isBool), false}},
	"MFS_CASHOUT": {{"customer", C, false}, {"account_id", simple(isStr), false}, {"amount", simple(posInt), false},
		{"agent_id", simple(isStr), false}, {"geo", simple(isStr), false}},
	"PASSWORD_RESET": {{"customer", C, false}, {"device_id", simple(isStr), false}, {"method", simple(isStr), false}},
	"REMITTANCE_IN": {{"customer", C, false}, {"account_id", simple(isStr), false}, {"amount", simple(posInt), false},
		{"source_country", simple(isStr), false}},
	"RULES_UPDATE": {{"rules", simple(rulesetOK), false}},
	"SALARY_CREDIT": {{"customer", C, false}, {"account_id", simple(isStr), false}, {"amount", simple(posInt), false},
		{"source", simple(isStr), false}},
	"SESSION_END":   {},
	"SESSION_START": {{"config", block(configSpec), false}},
	"SIM_SWAP":      {{"customer", C, false}},
	"TRANSFER": {{"customer", C, false}, {"account_id", simple(isStr), false}, {"amount", simple(posInt), false},
		{"rail", simple(enum(Rails)), false}, {"device_id", simple(isStr), false}, {"geo", simple(isStr), false},
		{"counterparty", block(counterpartySpec), false}},
}

// Validate returns the single problem of an invalid event (session checks excluded).
func Validate(v any) *ApiError {
	ev, ok := v.(map[string]any)
	if !ok {
		return &ApiError{400, "MALFORMED_JSON"}
	}
	for _, k := range []string{"session_id", "seq", "type", "ts", "received_at"} {
		if ev[k] == nil {
			return missing()
		}
	}
	t, ok := ev["type"].(string)
	if !ok {
		return invalid()
	}
	if !EventTypes[t] {
		return &ApiError{400, "UNKNOWN_TYPE"}
	}
	if !isStr(ev["session_id"]) || !posInt(ev["seq"]) {
		return invalid()
	}
	if !tsOK(ev["ts"]) || !tsOK(ev["received_at"]) {
		return invalid()
	}
	for _, f := range typeFields[t] {
		x := ev[f.name]
		if x == nil {
			return missing()
		}
		if e := f.check(x); e != nil {
			return e
		}
	}
	if t == "MFS_CASHOUT" || t == "TRANSFER" {
		if m := ev["memo"]; m != nil && !isStr(m) {
			return invalid()
		}
	}
	return nil
}

// Canonical payload identity for duplicate detection (received_at is network noise).
func Canonical(ev map[string]any) string {
	d := make(map[string]any, len(ev))
	for k, v := range ev {
		if k != "received_at" {
			d[k] = v
		}
	}
	b, _ := json.Marshal(d) // map keys are sorted
	return string(b)
}

// ------------------------------------------------------------------ events

type Event struct {
	M    map[string]any
	Type string
	Seq  int64
	TS   string
	T    time.Time
}

func NewEvent(m map[string]any) *Event {
	ts := m["ts"].(string)
	t, _ := time.Parse(tsLayout, ts)
	seq, _ := intOf(m["seq"])
	return &Event{M: m, Type: m["type"].(string), Seq: seq, TS: ts, T: t}
}

func (e *Event) Str(k string) string { s, _ := e.M[k].(string); return s }
func (e *Event) Amount() int64       { n, _ := intOf(e.M["amount"]); return n }

var keyFns = map[string]func(*Event) any{
	"account":  func(e *Event) any { return e.M["account_id"] },
	"customer": func(e *Event) any { return getPath(e.M, "customer.id") },
	"card":     func(e *Event) any { return e.M["card_id"] },
	"device":   func(e *Event) any { return e.M["device_id"] },
	"payee":    func(e *Event) any { return getPath(e.M, "counterparty.account_id") },
}

// ------------------------------------------------------------------ features

type Feature struct {
	Agg   string // count | sum | max | distinct | last | since
	Types map[string]bool
	Key   string
	Win   int // minutes; -1 = no window
	Inc   bool
	Flt   func(*Event) bool
	Field string
}

func failedLogin(e *Event) bool { b, ok := e.M["success"].(bool); return ok && !b }
func okLogin(e *Event) bool     { b, ok := e.M["success"].(bool); return ok && b }

var out4 = MoneyOut

var Features = map[string]Feature{
	"f.agents_90m":       {"distinct", set("MFS_CASHOUT"), "account", 90, true, nil, "agent_id"},
	"f.bills_20m":        {"count", set("BILL_PAY"), "account", 20, false, nil, ""},
	"f.card_30m":         {"count", set("CARD_TXN"), "card", 30, false, nil, ""},
	"f.card_cnt_5m":      {"count", set("CARD_TXN"), "card", 5, false, nil, ""},
	"f.card_count_10m":   {"count", set("CARD_TXN"), "card", 10, false, nil, ""},
	"f.card_max_120m":    {"max", set("CARD_TXN"), "card", 120, true, nil, "amount"},
	"f.card_max_30m":     {"max", set("CARD_TXN"), "card", 30, false, nil, "amount"},
	"f.card_txn_15m":     {"count", set("CARD_TXN"), "card", 15, false, nil, ""},
	"f.cash_count_60m":   {"count", set("MFS_CASHOUT"), "customer", 60, false, nil, ""},
	"f.cash_max_45m":     {"max", set("MFS_CASHOUT"), "account", 45, false, nil, "amount"},
	"f.cashouts_10m":     {"count", set("MFS_CASHOUT"), "account", 10, false, nil, ""},
	"f.cp_senders_30m":   {"distinct", set("TRANSFER"), "payee", 30, true, nil, "account_id"},
	"f.cust_amt_60m":     {"sum", set("TRANSFER", "LOGIN"), "customer", 60, false, nil, "amount"},
	"f.dev_big_60m": {"count", set("TRANSFER", "MFS_CASHOUT"), "device", 60, false,
		func(e *Event) bool { n, ok := intOf(e.M["amount"]); return ok && n >= 10000 }, ""},
	"f.dev_fail_30m":             {"count", set("LOGIN"), "device", 30, false, failedLogin, ""},
	"f.dev_people_60m":           {"distinct", set("LOGIN", "TRANSFER"), "device", 60, false, nil, "customer.id"},
	"f.devices_60m":              {"distinct", set("LOGIN"), "customer", 60, false, nil, "device_id"},
	"f.failed_25m":               {"count", set("LOGIN"), "customer", 25, false, failedLogin, ""},
	"f.last_memo":                {"last", set("TRANSFER"), "account", -1, false, nil, "memo"},
	"f.last_out_memo":            {"last", set("TRANSFER", "MFS_CASHOUT"), "account", -1, false, nil, "memo"},
	"f.last_reset_method":        {"last", set("PASSWORD_RESET"), "customer", -1, false, nil, "method"},
	"f.mins_since_device_change": {"since", set("DEVICE_CHANGE"), "customer", -1, false, nil, ""},
	"f.mins_since_fail":          {"since", set("LOGIN"), "customer", -1, false, failedLogin, ""},
	"f.mins_since_login":         {"since", set("LOGIN"), "customer", -1, false, okLogin, ""},
	"f.mins_since_out":           {"since", out4, "account", -1, false, nil, ""},
	"f.mins_since_reset":         {"since", set("PASSWORD_RESET"), "customer", -1, false, nil, ""},
	"f.mins_since_sim_swap":      {"since", set("SIM_SWAP"), "customer", -1, false, nil, ""},
	"f.new_device":               {"last", set("DEVICE_CHANGE"), "customer", -1, false, nil, "new_device_id"},
	"f.out_cnt_60m":              {"count", out4, "account", 60, false, nil, ""},
	"f.out_new_sum_90m": {"sum", set("TRANSFER"), "account", 90, false,
		func(e *Event) bool { return getPath(e.M, "counterparty.first_seen") == nil }, "amount"},
	"f.out_sum_30m_inc":   {"sum", out4, "account", 30, true, nil, "amount"},
	"f.payers_60m":        {"distinct", set("TRANSFER"), "payee", 60, false, nil, "account_id"},
	"f.senders_15m":       {"distinct", set("TRANSFER"), "payee", 15, true, nil, "account_id"},
	"f.senders_to_cp_60m": {"distinct", set("TRANSFER"), "payee", 60, true, nil, "account_id"},
	"f.small_card_10m": {"count", set("CARD_TXN"), "card", 10, false,
		func(e *Event) bool { n, ok := intOf(e.M["amount"]); return ok && n <= 100 }, ""},
	"f.tr_max_60m": {"max", set("TRANSFER"), "account", 60, false, nil, "amount"},
}

func init() {
	for _, n := range []int{20, 30, 45, 60} {
		Features[fmt.Sprintf("f.failed_logins_%dm", n)] = Feature{"count", set("LOGIN"), "customer", n, false, failedLogin, ""}
	}
	for _, n := range []int{10, 15, 20, 25, 30} {
		Features[fmt.Sprintf("f.out_count_%dm", n)] = Feature{"count", out4, "account", n, false, nil, ""}
	}
	for _, n := range []int{15, 30, 60, 90} {
		Features[fmt.Sprintf("f.out_sum_%dm", n)] = Feature{"sum", out4, "account", n, false, nil, "amount"}
	}
}

var Builtins = set("account.balance", "txn.hour", "txn.geo_is_home", "txn.amount_pct_of_monthly_avg",
	"counterparty.is_new", "counterparty.first_seen_days", "counterparty.confirmed_fraud",
	"counterparty.mins_since_beneficiary_add")

func IsKnownFact(name string) bool {
	_, f := Features[name]
	return f || Builtins[name] || strings.HasPrefix(name, "event.")
}

// valueKey identifies a JSON value with its type ("values of different types differ").
func valueKey(v any) string {
	switch x := v.(type) {
	case string:
		return "s:" + x
	case bool:
		return fmt.Sprintf("b:%v", x)
	case json.Number:
		return "n:" + string(x)
	}
	b, _ := json.Marshal(v)
	return fmt.Sprintf("%T:%s", v, b)
}

func sameKey(a, b any) bool {
	if a == nil || b == nil {
		return false
	}
	return valueKey(a) == valueKey(b)
}

func computeFeature(f Feature, ev *Event, history []*Event) any {
	kv := keyFns[f.Key](ev)
	if kv == nil {
		return nil
	}
	cands := history
	if f.Inc {
		cands = append(append([]*Event{}, history...), ev)
	}
	var matched []*Event
	for _, h := range cands {
		if !f.Types[h.Type] {
			continue
		}
		if !sameKey(keyFns[f.Key](h), kv) {
			continue
		}
		if f.Flt != nil && !f.Flt(h) {
			continue
		}
		if f.Win >= 0 {
			dt := ev.T.Sub(h.T).Seconds()
			if dt < 0 || dt > float64(f.Win*60) {
				continue
			}
		}
		matched = append(matched, h)
	}
	switch f.Agg {
	case "count":
		return int64(len(matched))
	case "sum":
		var s int64
		for _, h := range matched {
			if n, ok := intOf(h.M["amount"]); ok {
				s += n
			}
		}
		return s
	case "max":
		var best int64
		found := false
		for _, h := range matched {
			if n, ok := intOf(h.M["amount"]); ok && (!found || n > best) {
				best, found = n, true
			}
		}
		if !found {
			return nil
		}
		return best
	case "distinct":
		seen := map[string]bool{}
		for _, h := range matched {
			if v := getPath(h.M, f.Field); v != nil {
				seen[valueKey(v)] = true
			}
		}
		return int64(len(seen))
	case "last":
		if len(matched) == 0 {
			return nil
		}
		return getPath(matched[len(matched)-1].M, f.Field)
	case "since":
		if len(matched) == 0 {
			return nil
		}
		return int64(math.Floor(ev.T.Sub(matched[len(matched)-1].T).Seconds() / 60))
	}
	return nil
}

// ------------------------------------------------------------------ rule evaluation

type Then struct {
	Decision string `json:"decision"`
	Reason   string `json:"reason"`
	Freeze   bool   `json:"freeze"`
}

type Rule struct {
	ID   string `json:"id"`
	When any    `json:"when"`
	Then Then   `json:"then"`
	Stop bool   `json:"stop"`
}

func collectFacts(c any, out *[]string) {
	m, ok := c.(map[string]any)
	if !ok {
		return
	}
	if f, ok := m["fact"].(string); ok {
		*out = append(*out, f)
	}
	for _, k := range []string{"all", "any"} {
		if xs, ok := m[k].([]any); ok {
			for _, x := range xs {
				collectFacts(x, out)
			}
		}
	}
	if n, ok := m["not"]; ok {
		collectFacts(n, out)
	}
}

func sameType(a, b any) bool {
	_, ab := a.(bool)
	_, bb := b.(bool)
	if ab || bb {
		return ab && bb
	}
	if isNum(a) && isNum(b) {
		return true
	}
	_, as := a.(string)
	_, bs := b.(string)
	return as && bs
}

func valEq(a, b any) bool {
	if isNum(a) && isNum(b) {
		ai, aok := intOf(a)
		bi, bok := intOf(b)
		if aok && bok {
			return ai == bi
		}
		af, _ := numOf(a)
		bf, _ := numOf(b)
		return af == bf
	}
	return a == b
}

func nfcLower(s string) string { return strings.ToLower(norm.NFC.String(s)) }

func evalLeaf(op string, fv, val any) bool {
	if op == "is_missing" {
		return fv == nil
	}
	if fv == nil {
		return false
	}
	switch op {
	case "eq", "neq":
		if !sameType(fv, val) {
			return false
		}
		eq := valEq(fv, val)
		if op == "eq" {
			return eq
		}
		return !eq
	case "gt", "gte", "lt", "lte":
		a, aok := numOf(fv)
		b, bok := numOf(val)
		if !aok || !bok {
			return false
		}
		// exact integer comparison when both are whole numbers
		if ai, ok1 := intOf(fv); ok1 {
			if bi, ok2 := intOf(val); ok2 {
				switch op {
				case "gt":
					return ai > bi
				case "gte":
					return ai >= bi
				case "lt":
					return ai < bi
				default:
					return ai <= bi
				}
			}
		}
		switch op {
		case "gt":
			return a > b
		case "gte":
			return a >= b
		case "lt":
			return a < b
		default:
			return a <= b
		}
	case "in", "not_in":
		xs, ok := val.([]any)
		if !ok {
			return false
		}
		hit := false
		for _, x := range xs {
			if sameType(fv, x) && valEq(fv, x) {
				hit = true
				break
			}
		}
		if op == "in" {
			return hit
		}
		return !hit
	case "contains_any":
		s, ok := fv.(string)
		xs, ok2 := val.([]any)
		if !ok || !ok2 {
			return false
		}
		s = nfcLower(s)
		for _, x := range xs {
			if xs, ok := x.(string); ok && strings.Contains(s, nfcLower(xs)) {
				return true
			}
		}
		return false
	}
	return false
}

func evalCond(c any, facts map[string]any) bool {
	m, ok := c.(map[string]any)
	if !ok {
		return false
	}
	if xs, ok := m["all"]; ok {
		l, _ := xs.([]any)
		for _, x := range l {
			if !evalCond(x, facts) {
				return false
			}
		}
		return true
	}
	if xs, ok := m["any"]; ok {
		l, _ := xs.([]any)
		for _, x := range l {
			if evalCond(x, facts) {
				return true
			}
		}
		return false
	}
	if n, ok := m["not"]; ok {
		return !evalCond(n, facts)
	}
	if f, ok := m["fact"].(string); ok {
		op, _ := m["op"].(string)
		return evalLeaf(op, facts[f], m["value"])
	}
	return false
}

var severity = map[string]int{"APPROVE": 0, "HOLD": 1, "DECLINE": 2}

// ------------------------------------------------------------------ session

type Hold struct {
	Open       bool
	Account    string
	Amount     int64
	InternalTo string
}

type Stored struct {
	Status int
	Body   any
	Canon  string
}

type Session struct {
	SID         string
	Accounts    map[string]bool
	Avail       map[string]int64
	Frozen      map[string]bool
	Compiled    []Rule
	DefDecision string
	DefReason   string
	HoldCap     int64
	GapMs       int64
	History     []*Event
	BySeq       map[int64]*Event
	Responses   map[int64]Stored
	Holds       map[int64]*Hold
	HoldUsed    map[string]int64
	FraudPayees map[string]bool
	NextSeq     int64
}

func NewSession(sid string, config map[string]any) *Session {
	s := &Session{SID: sid, Accounts: map[string]bool{}, Avail: map[string]int64{}, Frozen: map[string]bool{},
		BySeq: map[int64]*Event{}, Responses: map[int64]Stored{}, Holds: map[int64]*Hold{},
		HoldUsed: map[string]int64{}, FraudPayees: map[string]bool{}, NextSeq: 1}
	for _, a := range config["accounts"].([]any) {
		am := a.(map[string]any)
		id := am["account_id"].(string)
		b, _ := intOf(am["balance"])
		s.Accounts[id] = true
		s.Avail[id] = b
	}
	s.HoldCap, _ = intOf(config["hold_capacity_per_hour"])
	s.GapMs, _ = intOf(config["gap_timeout_ms"])
	s.setDefault(config["rules"].(map[string]any))
	return s
}

func (s *Session) setDefault(rs map[string]any) {
	s.DefDecision, s.DefReason = "APPROVE", "NONE"
	if d, ok := rs["default"].(map[string]any); ok {
		if x, ok := d["decision"].(string); ok {
			s.DefDecision = x
		}
		if x, ok := d["reason"].(string); ok {
			s.DefReason = x
		}
	}
}

type rawRule struct {
	ID       string
	Priority int64
	Enabled  bool
	Text     string
}

func enabledRules(rs map[string]any) []rawRule {
	var out []rawRule
	xs, _ := rs["rules"].([]any)
	for _, x := range xs {
		m, ok := x.(map[string]any)
		if !ok {
			continue
		}
		r := rawRule{}
		r.ID, _ = m["id"].(string)
		r.Priority, _ = intOf(m["priority"])
		r.Enabled, _ = m["enabled"].(bool)
		r.Text, _ = m["text"].(string)
		if r.Enabled {
			out = append(out, r)
		}
	}
	return out
}

func (s *Session) SetRules(rs map[string]any, compiled map[string]Rule) {
	s.setDefault(rs)
	rules := enabledRules(rs)
	sort.SliceStable(rules, func(i, j int) bool {
		if rules[i].Priority != rules[j].Priority {
			return rules[i].Priority < rules[j].Priority
		}
		return rules[i].ID < rules[j].ID // byte order of UTF-8 == code-point order
	})
	s.Compiled = nil
	for _, r := range rules {
		if c, ok := compiled[r.ID]; ok {
			s.Compiled = append(s.Compiled, c)
		}
	}
}

func (s *Session) ClearRules(rs map[string]any) {
	s.setDefault(rs)
	s.Compiled = nil
}

func (s *Session) factValue(name string, ev *Event, before int64) any {
	if strings.HasPrefix(name, "event.") {
		return getPath(ev.M, name[6:])
	}
	if f, ok := Features[name]; ok {
		return computeFeature(f, ev, s.History)
	}
	out := MoneyOut[ev.Type]
	switch name {
	case "account.balance":
		if out {
			return before
		}
		return nil
	case "txn.hour":
		if out {
			h, _ := strconv.Atoi(ev.TS[11:13]) // ts is always Dhaka time (+06:00)
			return int64(h)
		}
		return nil
	case "txn.geo_is_home":
		if !out || ev.M["geo"] == nil {
			return nil
		}
		geo, ok1 := ev.M["geo"].(string)
		home, ok2 := getPath(ev.M, "customer.home_geo").(string)
		return ok1 && ok2 && geo == home
	case "txn.amount_pct_of_monthly_avg":
		if !out {
			return nil
		}
		avg, _ := intOf(getPath(ev.M, "customer.avg_monthly_out"))
		if avg < 1 {
			avg = 1
		}
		return ev.Amount() * 100 / avg
	}
	if ev.Type != "TRANSFER" {
		return nil
	}
	cp, _ := ev.M["counterparty"].(map[string]any)
	switch name {
	case "counterparty.is_new":
		return cp["first_seen"] == nil
	case "counterparty.first_seen_days":
		fs, ok := cp["first_seen"].(string)
		if !ok {
			return nil
		}
		d0, _ := time.Parse("2006-01-02", fs)
		d1, _ := time.Parse("2006-01-02", ev.TS[:10])
		return int64(math.Round(d1.Sub(d0).Hours() / 24))
	case "counterparty.confirmed_fraud":
		a, _ := cp["account_id"].(string)
		return s.FraudPayees[a]
	case "counterparty.mins_since_beneficiary_add":
		cid := getPath(ev.M, "customer.id")
		var last *Event
		for _, h := range s.History {
			if h.Type == "BENEFICIARY_ADD" && sameKey(getPath(h.M, "customer.id"), cid) &&
				sameKey(getPath(h.M, "beneficiary.account_id"), cp["account_id"]) {
				last = h
			}
		}
		if last == nil {
			return nil
		}
		return int64(math.Floor(ev.T.Sub(last.T).Seconds() / 60))
	}
	return nil
}

// Process a valid, new, in-order event that is not SESSION_START/RULES_UPDATE.
func (s *Session) Process(ev *Event) *Resp {
	if isMoney(ev.Type) {
		return s.money(ev)
	}
	if ev.Type == "ANALYST_VERDICT" {
		s.verdict(ev)
	}
	return ack()
}

func (s *Session) verdict(ev *Event) {
	ref, _ := intOf(ev.M["ref_seq"])
	v := ev.Str("verdict")
	if h, ok := s.Holds[ref]; ok && h.Open {
		h.Open = false
		if v == "FRAUD" {
			s.Avail[h.Account] += h.Amount
		} else if h.InternalTo != "" && s.Accounts[h.InternalTo] {
			s.Avail[h.InternalTo] += h.Amount
		}
	}
	if t, ok := s.BySeq[ref]; ok && v == "FRAUD" && t.Type == "TRANSFER" {
		if pa, ok := getPath(t.M, "counterparty.account_id").(string); ok {
			s.FraudPayees[pa] = true
		}
	}
}

func i64(n int64) *int64 { return &n }

func (s *Session) money(ev *Event) *Resp {
	acct := ev.Str("account_id")
	amt := ev.Amount()
	if MoneyIn[ev.Type] {
		s.Avail[acct] += amt
		return &Resp{Decision: "APPROVE", ReasonCodes: []string{"NONE"}, MatchedRules: []string{}, Actions: []Action{},
			BalanceAfter: i64(s.Avail[acct]), Facts: map[string]any{},
			Explanation: fmt.Sprintf("Credit of %d Taka; money coming in is always approved.", amt)}
	}
	if s.Frozen[acct] {
		return &Resp{Decision: "DECLINE", ReasonCodes: []string{"ACCOUNT_FROZEN"}, MatchedRules: []string{},
			Actions: []Action{}, BalanceAfter: i64(s.Avail[acct]), Facts: map[string]any{},
			Explanation: "Declined: the source account is frozen."}
	}
	before := s.Avail[acct]
	if before < amt {
		return &Resp{Decision: "DECLINE", ReasonCodes: []string{"INSUFFICIENT_FUNDS"}, MatchedRules: []string{},
			Actions: []Action{}, BalanceAfter: i64(before), Facts: map[string]any{},
			Explanation: fmt.Sprintf("Declined: available balance %d is lower than %d.", before, amt)}
	}
	// step 4: rules
	var names []string
	for _, c := range s.Compiled {
		collectFacts(c.When, &names)
	}
	facts := map[string]any{}
	var order []string
	for _, n := range names {
		if _, done := facts[n]; done || !IsKnownFact(n) {
			continue
		}
		facts[n] = s.factValue(n, ev, before)
		order = append(order, n)
	}
	var matched []Rule
	for _, c := range s.Compiled {
		if evalCond(c.When, facts) {
			matched = append(matched, c)
			if c.Stop {
				break
			}
		}
	}
	var decision string
	reasons := []string{}
	if len(matched) > 0 {
		decision = matched[0].Then.Decision
		for _, m := range matched {
			if severity[m.Then.Decision] > severity[decision] {
				decision = m.Then.Decision
			}
			r := m.Then.Reason
			if r == "" {
				r = "NONE"
			}
			if r != "NONE" && !contains(reasons, r) {
				reasons = append(reasons, r)
			}
		}
		if len(reasons) == 0 {
			reasons = []string{"NONE"}
		}
	} else {
		decision = s.DefDecision
		reasons = []string{s.DefReason}
	}
	ids := []string{}
	for _, m := range matched {
		ids = append(ids, m.ID)
	}
	// step 5: hold capacity (by the Dhaka hour of the event)
	hourKey := ev.TS[:13]
	if decision == "HOLD" {
		if s.HoldUsed[hourKey] >= s.HoldCap {
			decision, reasons = "APPROVE", []string{"HOLD_CAPACITY_EXCEEDED"}
		} else {
			s.HoldUsed[hourKey]++
		}
	}
	// step 6: freeze
	actions := []Action{}
	if decision == "DECLINE" {
		for _, m := range matched {
			if m.Then.Decision == "DECLINE" && m.Then.Freeze {
				actions = []Action{{"FREEZE", acct}}
				s.Frozen[acct] = true
				break
			}
		}
	}
	// step 7: apply
	internalTo := ""
	if ev.Type == "TRANSFER" && ev.Str("rail") == "INTERNAL" {
		internalTo, _ = getPath(ev.M, "counterparty.account_id").(string)
	}
	switch decision {
	case "APPROVE":
		s.Avail[acct] -= amt
		if internalTo != "" && s.Accounts[internalTo] {
			s.Avail[internalTo] += amt
		}
	case "HOLD":
		s.Avail[acct] -= amt
		s.Holds[ev.Seq] = &Hold{Open: true, Account: acct, Amount: amt, InternalTo: internalTo}
	}
	out := map[string]any{}
	var parts []string
	for _, n := range order {
		if strings.HasPrefix(n, "event.") {
			continue
		}
		out[n] = facts[n]
		b, _ := json.Marshal(facts[n])
		parts = append(parts, n+"="+string(b))
	}
	var expl string
	if len(ids) > 0 {
		expl = fmt.Sprintf("%s by %s (%s); facts: %s.", decision, strings.Join(ids, ", "),
			strings.Join(reasons, ", "), strings.Join(parts, ", "))
	} else {
		expl = fmt.Sprintf("%s by default (%s); no rule matched; facts: %s.", decision,
			strings.Join(reasons, ", "), strings.Join(parts, ", "))
	}
	return &Resp{Decision: decision, ReasonCodes: reasons, MatchedRules: ids, Actions: actions,
		BalanceAfter: i64(s.Avail[acct]), Facts: out, Explanation: expl}
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}
