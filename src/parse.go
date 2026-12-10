// Deterministic rule compiler: turns the desk's English (Rule Language 1.7) into compiled rules
// without any LLM. Grammar-driven: fixed outcome words, fixed boundary/negation/list phrases,
// explicit grouping words, quoted literals, digits; facts are linked by keyword-table phrases.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// ---------------------------------------------------------------- normalisation

type ptext struct {
	s      string   // lower-cased working text with placeholders
	quotes []string // ⟦i⟧ -> exact quoted text
	lists  [][]any  // ⟪i⟫ -> list values
}

var (
	reQuote  = regexp.MustCompile(`"([^"]*)"`)
	reParen  = regexp.MustCompile(`\([^()]*\)`)
	reSpaces = regexp.MustCompile(`\s+`)
	reQTok   = regexp.MustCompile(`⟦(\d+)⟧`)
	reLTok   = regexp.MustCompile(`⟪(\d+)⟫`)
	// a run of quoted values: "a", "b" and "c"
	reCounting    = regexp.MustCompile(`,?\s*(?:counting|including|with)\s+(?:this|the current)(?:\s+(?:one|transfer|payment|cash-out|event|card payment|bill payment))?(?:\s+(?:too|as well|itself|included))?\s*,?`)
	reKindOr      = regexp.MustCompile(`\b(transfers?|logins?|cash-outs?|card payments?|bill payments?)\s+or\s+(?:mfs\s+)?(transfers?|logins?|cash-outs?|card payments?|bill payments?)\b`)
	reNotCounting = regexp.MustCompile(`,?\s*(?:not counting|excluding|without counting|leaving out)\s+(?:this|the current)(?:\s+(?:one|transfer|payment|cash-out|event|card payment|bill payment))?(?:\s+(?:itself))?\s*,?`)
	reWhichIs     = regexp.MustCompile(`,?\s*which (?:is|are) (?:never|always) (?:true|false|met)`)
	reMixElem     = `(?:the number -?\d+|the string ⟦\d+⟧|⟦\d+⟧|-?\d+|true|false)`
	reMixList     = regexp.MustCompile(`\b(one of|none of)((?: these| the following| the values)?\s*:?\s*)(` + reMixElem + `(?:\s*(?:,\s*(?:and|or)?|and|or)\s*` + reMixElem + `)*)`)
	reMixSplit    = regexp.MustCompile(`\s*(?:,\s*(?:and|or)?|\band\b|\bor\b)\s*`)
	reQRun        = regexp.MustCompile(`⟦\d+⟧(?:\s*(?:,\s*(?:and|or)?|and|or)\s*⟦\d+⟧)*`)
)

var reCalendar = regexp.MustCompile(`,?\s*counted on a calendar in dhaka\b`)

func prepare(text string) *ptext {
	t := strings.NewReplacer("“", `"`, "”", `"`, "‘", "'", "’", "'", " ", " ").Replace(text)
	p := &ptext{}
	t = reQuote.ReplaceAllStringFunc(t, func(m string) string {
		p.quotes = append(p.quotes, m[1:len(m)-1])
		return fmt.Sprintf(" ⟦%d⟧ ", len(p.quotes)-1)
	})
	for reParen.MatchString(t) { // parentheticals only restate (e.g. the four kinds of outgoing payment)
		t = reParen.ReplaceAllString(t, " ")
	}
	t = strings.ToLower(t)
	// "counted on a calendar in Dhaka" only restates how counterparty.first_seen_days is
	// counted (keyword table); left in, it would become an extra undefined condition.
	t = reCalendar.ReplaceAllString(t, " ")
	rep := strings.NewReplacer(
		"usual city or district", "home city", "free text the customer wrote", "memo",
		" or more", " ormore", " or less", " orless", " or fewer", " orless", " or older", " ormore",
		" or above", " ormore", "is missing or null", "ismissingornull", "are missing or null", "ismissingornull",
		"missing or null", "ismissingornull",
		"contains any of these, ignoring case:", " containsany ", "contains any of these, ignoring case",
		" containsany ", "contains any of these ignoring case:", " containsany ",
		"don't", "do not", "doesn't", "does not", "isn't", "is not", "it's", "it is", "cash-outs", "cash-out",
		"cash outs", "cash-out", "cashouts", "cash-out", "cash out", "cash-out", "log-ins", "logins", "log-in", "login",
		"log ins", "logins", "logged in", "login", "log in", "login",
	)
	t = rep.Replace(t)
	// "transfers or logins", "transfer or MFS cash-out": one description, not two alternatives
	t = reKindOr.ReplaceAllString(t, "$1/$2")
	// asides set off by commas belong to their clause
	t = reNotCounting.ReplaceAllString(t, " notcountingcurrent ")
	t = reCounting.ReplaceAllString(t, " countingcurrent ")
	t = reWhichIs.ReplaceAllString(t, " ")
	// lists that hold numbers, booleans or typed values ("is one of 0, 1, 2"): one list token
	t = reMixList.ReplaceAllStringFunc(t, func(m string) string {
		g := reMixList.FindStringSubmatch(m)
		elems := reMixSplit.Split(strings.TrimSpace(g[3]), -1)
		allQuoted := true
		for _, e := range elems {
			if !reQTok.MatchString(e) || strings.HasPrefix(e, "the string") {
				allQuoted = false
			}
		}
		if allQuoted {
			return m // quoted-only runs are handled below
		}
		var vals []any
		for _, e := range elems {
			e = strings.TrimSpace(e)
			switch {
			case strings.HasPrefix(e, "the number "):
				vals = append(vals, json.Number(strings.TrimPrefix(e, "the number ")))
			case e == "true":
				vals = append(vals, true)
			case e == "false":
				vals = append(vals, false)
			case reQTok.MatchString(e):
				i, _ := strconv.Atoi(reQTok.FindStringSubmatch(e)[1])
				vals = append(vals, p.quotes[i])
			default:
				vals = append(vals, json.Number(e))
			}
		}
		p.lists = append(p.lists, vals)
		return fmt.Sprintf("%s%s ⟪%d⟫ ", g[1], g[2], len(p.lists)-1)
	})
	// list runs of quoted values become one list token
	t = reQRun.ReplaceAllStringFunc(t, func(m string) string {
		idx := reQTok.FindAllStringSubmatch(m, -1)
		if len(idx) < 2 {
			return m
		}
		var vals []any
		for _, x := range idx {
			i, _ := strconv.Atoi(x[1])
			vals = append(vals, p.quotes[i])
		}
		p.lists = append(p.lists, vals)
		return fmt.Sprintf(" ⟪%d⟫ ", len(p.lists)-1)
	})
	p.s = strings.TrimSpace(reSpaces.ReplaceAllString(t, " "))
	return p
}

// ---------------------------------------------------------------- outcome removal

var outcomeStrip = []*regexp.Regexp{
	regexp.MustCompile(`\bonce (?:that|this|it|the rule) matches,?`),
	regexp.MustCompile(`\b(?:and )?(?:then )?do not check any (?:further|more|other) rules\b`),
	regexp.MustCompile(`\b(?:and )?(?:then )?keep checking the rest(?: of the rules)?\b`),
	regexp.MustCompile(`\b(?:and )?(?:also )?freeze the account\b`),
	regexp.MustCompile(`\b(?:as|with|for)\s+(?:an?\s+)?(?:account takeover|mule activity|social engineering scam|card testing|dormant reactivation)\b`),
	regexp.MustCompile(`\bwith no fraud reason\b`),
	regexp.MustCompile(`\b(?:then\s+)?(?:approve|hold|decline)\b(?:\s+(?:it|this(?: one| payment| transfer| event)?|the (?:payment|transfer|event|cash-out)))?(?:\s+for (?:the )?analysts?(?: to (?:review|look at|check))?)?`),
}

var (
	reLeadGlue  = regexp.MustCompile(`^(?:and|also|then|if|when|whenever|where|but|so|,|;|:)\b\s*`)
	reTrailGlue = regexp.MustCompile(`\s*(?:\band\b|\bthen\b|\bif\b|\bwhen\b|,|;|:|\.)$`)
	reCommaRuns = regexp.MustCompile(`\s*,\s*(?:,\s*)+`)
	reAndComma  = regexp.MustCompile(`,\s*(?:and\s*)?,`)
)

func conditionText(s string) string {
	for _, re := range outcomeStrip {
		s = re.ReplaceAllString(s, " , ")
	}
	s = strings.ReplaceAll(s, ".", " , ")
	s = reSpaces.ReplaceAllString(s, " ")
	for i := 0; i < 6; i++ {
		s = reCommaRuns.ReplaceAllString(s, ", ")
		s = reAndComma.ReplaceAllString(s, ",")
	}
	return cleanItem(s)
}

func cleanItem(s string) string {
	s = strings.TrimSpace(s)
	for {
		o := s
		s = strings.TrimSpace(reLeadGlue.ReplaceAllString(s, ""))
		s = strings.TrimSpace(reTrailGlue.ReplaceAllString(s, ""))
		s = strings.Trim(s, " ,;:")
		if s == o {
			return s
		}
	}
}

// ---------------------------------------------------------------- grouping

var (
	reNot   = regexp.MustCompile(`^(?:it is not the case that|it is not true that)\s+`)
	reAll   = regexp.MustCompile(`^(?:both|all of these(?: conditions)?(?: are met| hold| are true)?|all of the following|(?:two|three|four|five|six|\d+) things(?: come together| hold| are true| happen| are met)?)\s*:?\s*`)
	reAny   = regexp.MustCompile(`^(?:either|any one of these(?: conditions)?(?: holds| is true)?|any of these|any one of the following|at least one of these)\s*:?\s*`)
	reGlueX = regexp.MustCompile(`^(?:(?:this|it|the rule|this rule)?\s*(?:applies|matches|holds|fires|is triggered|kicks in) (?:when|if|whenever)|(?:do|apply) (?:this|that|so) (?:when|if)|in case|provided that|as long as|whenever|and|also|plus|in addition|on top of (?:both of )?(?:those|that|this|these|them)|on top of all (?:of )?(?:those|that)|that|where|if|when)\b\s*,?\s*`)
	reAndSp = regexp.MustCompile(`\s*(?:;|,\s*and\s+|,\s*also\s+|\s+and\s+|,)\s*`)
	reOrSp  = regexp.MustCompile(`\s*(?:;|,\s*or\s+|\s+or\s+|,)\s*`)
	reMidX  = regexp.MustCompile(`(?:^|[\s,])(either|it is not the case that)\s`)
)

func stripGlue(s string) string {
	s = cleanItem(s)
	for {
		o := s
		s = cleanItem(reGlueX.ReplaceAllString(s, ""))
		if s == o {
			return s
		}
	}
}

func splitBy(re *regexp.Regexp, s string) []string {
	var out []string
	for _, x := range re.Split(s, -1) {
		if x = stripGlue(x); x != "" {
			out = append(out, x)
		}
	}
	return out
}

// splitAnd splits an and-list; a nested "either ..." or "it is not the case that ..." runs to the end.
func splitAnd(s string) []string {
	if loc := reMidX.FindStringSubmatchIndex(s); loc != nil && loc[2] > 0 {
		left, right := s[:loc[2]], s[loc[2]:]
		return append(splitBy(reAndSp, left), stripGlue(right))
	}
	return splitBy(reAndSp, s)
}

func splitOr(s string) []string {
	if loc := reMidX.FindStringSubmatchIndex(s); loc != nil && loc[2] > 0 && s[loc[2]:loc[3]] != "either" {
		left, right := s[:loc[2]], s[loc[2]:]
		return append(splitBy(reOrSp, left), stripGlue(right))
	}
	return splitBy(reOrSp, s)
}

func group(kind string, kids []any) any {
	if len(kids) == 1 {
		return kids[0]
	}
	var flat []any // all-in-all / any-in-any is the same condition: flatten
	for _, k := range kids {
		if m, ok := k.(map[string]any); ok && len(m) == 1 {
			if inner, ok := m[kind].([]any); ok && len(inner) > 0 {
				flat = append(flat, inner...)
				continue
			}
		}
		flat = append(flat, k)
	}
	kids = flat
	return map[string]any{kind: kids}
}

func (p *ptext) parseCond(s string, depth int) any {
	s = stripGlue(s)
	if depth > 6 {
		return p.leaf(s)
	}
	if m := reNot.FindString(s); m != "" {
		return map[string]any{"not": p.parseCond(s[len(m):], depth+1)}
	}
	if emptyGroup(s) != nil {
		return emptyGroup(s)
	}
	if m := reAll.FindString(s); m != "" {
		return group("all", p.kids(splitAnd(s[len(m):]), depth))
	}
	if m := reAny.FindString(s); m != "" {
		return group("any", p.kids(splitOr(s[len(m):]), depth))
	}
	if parts := splitAnd(s); len(parts) > 1 {
		return group("all", p.kids(parts, depth))
	}
	if parts := splitOr(s); len(parts) > 1 {
		return group("any", p.kids(parts, depth))
	}
	return p.leaf(s)
}

func (p *ptext) kids(parts []string, depth int) []any {
	out := []any{}
	var prev map[string]any
	for _, x := range parts {
		c := p.parseCond(x, depth+1)
		// "sent by NPSB or BEFTN": a bare value inherits the fact of its sibling
		if m, ok := c.(map[string]any); ok && prev != nil {
			if f, _ := m["fact"].(string); strings.HasPrefix(f, "undefined.") {
				if v := enumValue(fmt.Sprint(prev["fact"]), x); v != nil {
					c = map[string]any{"fact": prev["fact"], "op": prev["op"], "value": v}
				}
			}
		}
		if m, ok := c.(map[string]any); ok {
			if _, isLeaf := m["fact"]; isLeaf {
				prev = m
			}
		}
		out = append(out, c)
	}
	return out
}

func emptyGroup(s string) any {
	if strings.Contains(s, "empty list of conditions") || strings.Contains(s, "empty group") {
		if strings.Contains(s, "always true") || strings.HasPrefix(s, "all") {
			return map[string]any{"all": []any{}}
		}
		return map[string]any{"any": []any{}}
	}
	return nil
}

// ---------------------------------------------------------------- leaves

var (
	reWindow    = regexp.MustCompile(`(?:in|over|during|within|for) the (?:last |past |previous )?(\d+) minutes(?: (?:before|preceding|prior to|leading up to) (?:this|the current|the)(?: one| event| payment| transfer| cash-out| card payment| bill payment| login)?)?`)
	reWindow2   = regexp.MustCompile(`(?:in|over|during) the (\d+)-minute (?:window|period)(?: before (?:this|the current)(?: one| event| payment| transfer)?)?`)
	reSmall     = regexp.MustCompile(`(?:for|of|worth|each (?:of|for)|with an amount of|whose amount (?:is|was)|with amounts? of|that (?:were|was) for)\s+(?:only\s+)?100(?: taka)? orless`)
	reBig       = regexp.MustCompile(`(?:for|of|worth|whose amount (?:is|was)|with an amount of|with amounts? of|that (?:were|was) for)\s+(?:at least 10000|10000(?: taka)? ormore)(?: taka)?`)
	reNum       = `(-?\d+)`
	reCmpPre    = regexp.MustCompile(`\b(at least|no more than|no fewer than|more than|less than|fewer than|greater than)\s+` + reNum)
	reCmpPost   = regexp.MustCompile(reNum + `\s+(?:taka\s+|minutes?\s+|percent\s+|%\s+|days?\s+|times?\s+|hours?\s+|[a-z\-]+\s+){0,3}?(ormore|orless)\b`)
	reNeq       = regexp.MustCompile(`\b(?:is|are|was|were)?\s*(?:not equal to|something other than|anything other than|different from)\s+(the number -?\d+|the string ⟦\d+⟧|⟦\d+⟧|true|false|null|-?\d+|[a-z0-9_+\-]+)`)
	reEqVal     = regexp.MustCompile(`\b(?:equals|is equal to|equal to|is exactly|is|are|was|were|of|by|to)\s+(the number -?\d+|the string ⟦\d+⟧|⟦\d+⟧|true|false|null)\b`)
	reEqNum     = regexp.MustCompile(`\b(?:equals|is equal to|equal to|is exactly|is|are|was|were|exactly)\s+(-?\d+)\b`)
	reList      = regexp.MustCompile(`\b(?:is |are |was |were )?(one of|none of|containsany)\s*(?:these|the following|the values)?\s*:?\s*(⟪\d+⟫|⟦\d+⟧)`)
	reEmptyIn   = regexp.MustCompile(`\b(one of|none of|containsany)\s+an empty list`)
	reAge       = regexp.MustCompile(`(?:aged|age band(?: is)?|age group(?: is)?|in the age band|between the ages of|ages?)\s*(?:of\s+)?(\d+)\s*(?:-|to|and)\s*(\d+)`)
	reAgeBefore = regexp.MustCompile(`\b(?:(\d+)\s*-\s*(\d+)|(60\s*\+))\s+age (?:band|group|bracket)`)
	reAge60     = regexp.MustCompile(`(?:aged|age band(?: is)?|age)\s*(?:of\s+)?60\s*(?:\+|ormore|years? ormore|years old ormore)`)
)

func (p *ptext) literal(tok string) any {
	tok = strings.TrimSpace(tok)
	switch {
	case strings.HasPrefix(tok, "the number "):
		return json.Number(strings.TrimPrefix(tok, "the number "))
	case strings.HasPrefix(tok, "the string "):
		return p.literal(strings.TrimPrefix(tok, "the string "))
	case tok == "true":
		return true
	case tok == "false":
		return false
	case tok == "null":
		return nil
	}
	if m := reQTok.FindStringSubmatch(tok); m != nil {
		i, _ := strconv.Atoi(m[1])
		return p.quotes[i]
	}
	if m := reLTok.FindStringSubmatch(tok); m != nil {
		i, _ := strconv.Atoi(m[1])
		return p.lists[i]
	}
	if _, err := strconv.ParseInt(tok, 10, 64); err == nil {
		return json.Number(tok)
	}
	return tok
}

func leafOf(fact, op string, v any) map[string]any {
	return map[string]any{"fact": fact, "op": op, "value": v}
}

func (p *ptext) leaf(s string) any {
	s = stripGlue(s)
	ctx := &factCtx{}
	if m := reWindow.FindStringSubmatch(s); m != nil {
		ctx.win, _ = strconv.Atoi(m[1])
		s = strings.Replace(s, m[0], " ", 1)
	} else if m := reWindow2.FindStringSubmatch(s); m != nil {
		ctx.win, _ = strconv.Atoi(m[1])
		s = strings.Replace(s, m[0], " ", 1)
	}
	if loc := reSmall.FindString(s); loc != "" {
		ctx.small = true
		s = strings.Replace(s, loc, " ", 1)
	}
	if loc := reBig.FindString(s); loc != "" {
		ctx.big = true
		s = strings.Replace(s, loc, " ", 1)
	}
	s = reSpaces.ReplaceAllString(s, " ")
	// age band said in plain words ("aged 60 or more" is "60+", not a comparison)
	if age := ageBand(s); age != "" {
		a := leafOf("event.customer.age_band", "eq", age)
		// "an elderly customer aged 60 or more": the segment is a second, separate condition
		if seg := enumValue("event.customer.segment", strings.Replace(s, "customer", " ", -1)); seg != nil &&
			(strings.Contains(s, "elderly") || strings.Contains(s, "student") || strings.Contains(s, "salaried") ||
				strings.Contains(s, "expat") || strings.Contains(s, "segment")) {
			return map[string]any{"all": []any{leafOf("event.customer.segment", "eq", seg), a}}
		}
		return a
	}
	op, val, rest := "", any(nil), s
	bareNeq := false
	switch {
	case strings.Contains(s, "ismissingornull"):
		op, rest = "is_missing", strings.Replace(s, "ismissingornull", " ", 1)
	case reEmptyIn.MatchString(s):
		m := reEmptyIn.FindStringSubmatch(s)
		op = map[string]string{"one of": "in", "none of": "not_in", "containsany": "contains_any"}[m[1]]
		val, rest = []any{}, s[:strings.Index(s, m[0])]
	case reList.MatchString(s):
		m := reList.FindStringSubmatch(s)
		op = map[string]string{"one of": "in", "none of": "not_in", "containsany": "contains_any"}[m[1]]
		val = p.literal(m[2])
		if q, ok := val.(string); ok { // single element list
			val = []any{q}
		}
		rest = strings.Replace(s, m[0], " ", 1)
	case reNeq.MatchString(s):
		m := reNeq.FindStringSubmatch(s)
		op, val, rest = "neq", p.literal(m[1]), strings.Replace(s, m[0], " ", 1)
		// A bare word ("something other than RTGS") names a published enum value (§1.7):
		// resolved to the enum below, never compared as raw lowercased text.
		bareNeq = !strings.HasPrefix(m[1], "the ") && !strings.HasPrefix(m[1], "⟦") && m[1] != "true" && m[1] != "false" && m[1] != "null"
	case reCmpPre.MatchString(s) || reCmpPost.MatchString(s):
		if m := reCmpPre.FindStringSubmatch(s); m != nil {
			op = map[string]string{"at least": "gte", "no fewer than": "gte", "no more than": "lte", "more than": "gt",
				"greater than": "gt", "less than": "lt", "fewer than": "lt"}[m[1]]
			val, rest = json.Number(m[2]), strings.Replace(s, m[0], " ", 1)
		} else {
			m := reCmpPost.FindStringSubmatch(s)
			op = map[string]string{"ormore": "gte", "orless": "lte"}[m[2]]
			val, rest = json.Number(m[1]), strings.Replace(s, m[0], " ", 1)
		}
	case reEqVal.MatchString(s):
		m := reEqVal.FindStringSubmatch(s)
		op, val, rest = "eq", p.literal(m[1]), strings.Replace(s, m[0], " ", 1)
	case reEqNum.MatchString(s):
		m := reEqNum.FindStringSubmatch(s)
		op, val, rest = "eq", p.literal(m[1]), strings.Replace(s, m[0], " ", 1)
	case reQTok.MatchString(s):
		m := reQTok.FindString(s)
		op, val, rest = "eq", p.literal(m), strings.Replace(s, m, " ", 1)
	}
	ctx.text = " " + reSpaces.ReplaceAllString(rest, " ") + " "
	ctx.full = " " + s + " "
	_, ctx.strVal = val.(string)
	fact, implied := resolveFact(ctx)
	if op == "" {
		if implied == nil {
			return leafOf(fact, "eq", true) // unresolvable: an undefined fact reads as missing
		}
		if _, isStr := implied.(string); isStr && strings.Contains(ctx.full, " not ") {
			return leafOf(fact, "neq", implied) // "is not sent by RTGS"
		}
		return leafOf(fact, "eq", implied)
	}
	if bareNeq {
		if e, ok := implied.(string); ok {
			val = e
		}
	}
	return leafOf(fact, op, val)
}

// ---------------------------------------------------------------- fact linking (keyword table)

type factCtx struct {
	text, full string // text without the value phrase / whole leaf
	win        int
	small, big bool
	strVal     bool
}

func (c *factCtx) has(ws ...string) bool {
	for _, w := range ws {
		if strings.Contains(c.full, w) {
			return true
		}
	}
	return false
}

func undefined(why string) (string, any) { return "undefined." + why, nil }

func inSet(n int, xs ...int) bool {
	for _, x := range xs {
		if n == x {
			return true
		}
	}
	return false
}

// resolveFact returns the keyword and, for a leaf said without an operator, the value it implies.
func resolveFact(c *factCtx) (string, any) {
	w := c.win
	counting := c.has(" countingcurrent", "counting this", "including this", "this one too", "this one included", "this payment too",
		"this transfer too", "this cash-out too", "current one", "current event", "as well as this", "plus this")
	since := w == 0 && c.has(" since ", " ago", "minutes have passed", "minutes passed", "minutes had passed", "minutes elapsed")
	isMax := c.has("largest", "biggest", "maximum", "highest")
	isSum := c.has("total", " sum", "worth", "combined", "add up", "added up", "amounts of", "taka sent", "amount sent", "together")
	distinct := c.has("different", "distinct", "unique")
	four := c.has("outgoing") || (c.has("transfer") && c.has("cash-out") && c.has("card") && c.has("bill"))

	// --- history features (most specific first)
	if c.has("sim") {
		return "f.mins_since_sim_swap", nil
	}
	if c.has("password", " reset") {
		if c.strVal || c.has("method", " how ") {
			if c.has("latest", "last", "previous", "earlier", "most recent", "prior") {
				return "f.last_reset_method", nil
			}
			return "event.method", nil
		}
		return "f.mins_since_reset", nil
	}
	if c.has("device change", "changed device", "changed their device", "changed devices", "moved the account",
		"switched device", "changed phone", "changed their phone", "device was changed", "new device") {
		if c.strVal || c.has("new device id", "which device", "device id") {
			return "f.new_device", nil
		}
		if !c.has("device change", "changed", "moved", "switched") && c.strVal {
			return "event.new_device_id", nil
		}
		return "f.mins_since_device_change", nil
	}
	if c.has("transfer") && c.has("login") && isSum {
		if w == 60 {
			return "f.cust_amt_60m", nil
		}
		return undefined("cust_amt_window")
	}
	if c.has("agent") && distinct {
		if w == 90 {
			return "f.agents_90m", nil
		}
		return undefined("agents_window")
	}
	if c.has("device") && c.has("different customers", "different people", "distinct customers", "different users",
		"customers used", "people used", "different persons", "distinct people") {
		if w == 60 {
			return "f.dev_people_60m", nil
		}
		return undefined("dev_people_window")
	}
	if c.has("login") {
		failed := c.has("fail", "unsuccessful", "wrong password", "did not work")
		switch {
		case distinct && c.has("device"):
			if w == 60 {
				return "f.devices_60m", nil
			}
			return undefined("devices_window")
		case failed && c.has("device") && !c.has("customer"):
			if w == 30 {
				return "f.dev_fail_30m", nil
			}
			return undefined("dev_fail_window")
		case failed && w > 0:
			if w == 25 {
				return "f.failed_25m", nil
			}
			if inSet(w, 20, 30, 45, 60) {
				return fmt.Sprintf("f.failed_logins_%dm", w), nil
			}
			return undefined("failed_window")
		case failed:
			return "f.mins_since_fail", nil
		case w == 0:
			return "f.mins_since_login", nil
		}
		return undefined("login_window")
	}
	if c.has("device") && c.big {
		if w == 60 {
			return "f.dev_big_60m", nil
		}
		return undefined("dev_big_window")
	}
	if distinct && c.has("account", "sender", "customer", "people") && c.has("payee", "recipient", "receiving", "counterparty", "same account") {
		switch {
		case w == 15:
			return "f.senders_15m", nil
		case w == 30:
			return "f.cp_senders_30m", nil
		case w == 60 && counting:
			return "f.senders_to_cp_60m", nil
		case w == 60:
			return "f.payers_60m", nil
		}
		return undefined("senders_window")
	}
	if c.has("memo", "note", "message") && c.has("latest", "last", "previous", "earlier", "most recent", "prior") {
		if c.has("cash-out") {
			return "f.last_out_memo", nil
		}
		return "f.last_memo", nil
	}
	if four && (w > 0 || since || c.has("last outgoing", "latest outgoing", "previous outgoing")) {
		switch {
		case since || (w == 0 && c.has("minutes")):
			return "f.mins_since_out", nil
		case isSum && counting:
			if w == 30 {
				return "f.out_sum_30m_inc", nil
			}
			return undefined("out_sum_inc_window")
		case isSum:
			if inSet(w, 15, 30, 60, 90) {
				return fmt.Sprintf("f.out_sum_%dm", w), nil
			}
			return undefined("out_sum_window")
		case inSet(w, 10, 15, 20, 25, 30):
			return fmt.Sprintf("f.out_count_%dm", w), nil
		case w == 60:
			return "f.out_cnt_60m", nil
		}
		return undefined("out_window")
	}
	if c.has("bill") && w > 0 {
		if w == 20 {
			return "f.bills_20m", nil
		}
		return undefined("bills_window")
	}
	if c.has("card") && (w > 0 || c.small) && !c.has("merchant") {
		switch {
		case isMax && w == 120:
			return "f.card_max_120m", nil
		case isMax && w == 30:
			return "f.card_max_30m", nil
		case isMax:
			return undefined("card_max_window")
		case c.small && w == 10:
			return "f.small_card_10m", nil
		case c.small:
			return undefined("small_card_window")
		case w == 5:
			return "f.card_cnt_5m", nil
		case w == 10:
			return "f.card_count_10m", nil
		case w == 15:
			return "f.card_txn_15m", nil
		case w == 30:
			return "f.card_30m", nil
		}
		return undefined("card_window")
	}
	if c.has("cash-out", "mfs") && w > 0 {
		switch {
		case isMax && w == 45:
			return "f.cash_max_45m", nil
		case isMax:
			return undefined("cash_max_window")
		case c.has("customer") && w == 60:
			return "f.cash_count_60m", nil
		case w == 10:
			return "f.cashouts_10m", nil
		case w == 60:
			return "f.cash_count_60m", nil
		}
		return undefined("cash_window")
	}
	if c.has("transfer") && w > 0 {
		switch {
		case isMax && w == 60:
			return "f.tr_max_60m", nil
		case isSum && c.has("never paid", "new payee", "never sent", "not paid before", "first time") && w == 90:
			return "f.out_new_sum_90m", nil
		}
		return undefined("transfer_window")
	}
	if w > 0 {
		return undefined("window") // a count over a window the table does not have
	}

	// --- built-in facts
	if c.has("beneficiar", "saved this payee", "saved the payee", "added this payee", "added the payee", "saved as a payee") {
		if since || c.has("minutes") {
			return "counterparty.mins_since_beneficiary_add", nil
		}
	}
	if c.has("confirmed", "fraudster") {
		return "counterparty.confirmed_fraud", !c.has(" not ", "never been", "hasn't", "has not")
	}
	if c.has("first paid", "first sent", "first transferred", "first paying", "first payment to") && c.has("day") {
		return "counterparty.first_seen_days", nil
	}
	if c.has("never paid", "never sent", "never transferred", "not paid before", "new payee", "payee is new",
		"payee they have never", "first time paying", "paid before", "paid this payee", "paid them before",
		"sent money to this payee before", "payee is not new", "whether the payee is new", "payee is a new") {
		neg := c.has("never", "new payee", "payee is new", "is a new", "first time", "whether the payee is new")
		if c.has("payee is not new") {
			neg = false
		}
		return "counterparty.is_new", neg
	}
	if c.has("percent", "%") {
		if c.has("average", "monthly") {
			return "txn.amount_pct_of_monthly_avg", nil
		}
		return undefined("percent_of_other") // the table only defines a percentage of the monthly average
	}
	if c.has("could still spend", "available balance", "balance", "can still spend") {
		return "account.balance", nil
	}
	if c.has("hour", "o'clock") {
		return "txn.hour", nil
	}
	if c.has("home") && !c.strVal {
		return "txn.geo_is_home", !c.has("outside", "away from", " not ", "other than")
	}

	// --- event fields
	switch {
	case c.has("rail", "sent by", "sent over", "sent via", "sent through", "by npsb", "by beftn", "by rtgs", " npsb", " beftn", " rtgs", "internal transfer", "internally"):
		return "event.rail", enumValue("event.rail", c.full)
	case c.has("segment", "elderly", "student", "salaried", "business customer", "expat", "general customer"):
		return "event.customer.segment", enumValue("event.customer.segment", c.full)
	case c.has("age band", "age group"):
		return "event.customer.age_band", nil
	case c.has("account age", "account was opened", "account has been open", "opened", "account is", "been a customer", "been with the bank", "days old", "old is the account", "age of the account", "account's age") && c.has("day"):
		return "event.customer.account_age_days", nil
	case c.has("last active", "inactive", "active", "dormant"):
		return "event.customer.last_active_days", nil
	case c.has("average monthly", "monthly average", "average outgoing", "monthly outgoing"):
		return "event.customer.avg_monthly_out", nil
	case c.has("home") && c.strVal:
		return "event.customer.home_geo", nil
	case c.has("merchant"):
		switch {
		case c.has("category", "sells", "kind of", "type of"):
			return "event.merchant.category", nil
		case c.has("country"):
			return "event.merchant.country", nil
		}
		return "event.merchant.id", nil
	case c.has("online", "point of sale", " pos", "in person", "entry mode", "card was present", "in a shop", "in store"):
		return "event.entry_mode", enumValue("event.entry_mode", c.full)
	case c.has("biller", "bill category", "kind of bill", "type of bill", "bill is for", "bill type"):
		return "event.biller_category", nil
	case c.has("agent"):
		return "event.agent_id", nil
	case c.has("payee", "counterparty", "recipient", "receiving account"):
		switch {
		case c.has("bank"):
			return "event.counterparty.bank", nil
		case c.has("name", "called"):
			return "event.counterparty.name", nil
		case c.has("first seen", "first_seen", "date"):
			return "event.counterparty.first_seen", nil
		}
		return "event.counterparty.account_id", nil
	case c.has("beneficiar"):
		switch {
		case c.has("bank"):
			return "event.beneficiary.bank", nil
		case c.has("name"):
			return "event.beneficiary.name", nil
		}
		return "event.beneficiary.account_id", nil
	case c.has("source country", "came from", "remittance", "sent from", "from abroad", "country"):
		return "event.source_country", nil
	case c.has("salary", "employer", "paid by", "source"):
		return "event.source", nil
	case c.has("old device", "previous device"):
		return "event.old_device_id", nil
	case c.has("device"):
		return "event.device_id", nil
	case c.has("card"):
		return "event.card_id", nil
	case c.has("memo", "note", "message", "reference"):
		return "event.memo", nil
	case c.has("method"):
		return "event.method", nil
	case c.has("verdict"):
		return "event.verdict", nil
	case c.has("geo", "city", "district", "place", "location", "made in", "made from", "where", "area"):
		return "event.geo", nil
	case c.has("account id", "own account", "customer's account", "account number"):
		return "event.account_id", nil
	case c.has("customer id", "customer is", "customer's id"):
		return "event.customer.id", nil
	case c.has("amount", "taka", "value", "size"):
		return "event.amount", nil
	case c.has("event type", "type of event", "kind of event", "event is", "it is a", "it is an", "this is a"):
		return "event.type", enumValue("event.type", c.full)
	}
	return undefined(strings.Join(strings.Fields(c.text), "_"))
}

// enumValue maps plain words to a published enum value for fact f, or nil.
func enumValue(f, s string) any {
	s = " " + s + " "
	pick := func(m [][2]string) any {
		for _, kv := range m {
			if strings.Contains(s, kv[0]) {
				return kv[1]
			}
		}
		return nil
	}
	switch f {
	case "event.rail":
		return pick([][2]string{{"npsb", "NPSB"}, {"beftn", "BEFTN"}, {"rtgs", "RTGS"}, {"internal", "INTERNAL"}})
	case "event.customer.segment":
		return pick([][2]string{{"elderly", "ELDERLY"}, {"student", "STUDENT"}, {"salaried", "SALARIED"},
			{"business", "BUSINESS"}, {"expat", "EXPAT_FAMILY"}, {"general", "GENERAL"}})
	case "event.entry_mode":
		return pick([][2]string{{"online", "ONLINE"}, {"point of sale", "POS"}, {" pos", "POS"}, {"in person", "POS"},
			{"in a shop", "POS"}, {"in store", "POS"}, {"card was present", "POS"}})
	case "event.type":
		return pick([][2]string{{"mfs cash-out", "MFS_CASHOUT"}, {"cash-out", "MFS_CASHOUT"}, {"card payment", "CARD_TXN"},
			{"bill payment", "BILL_PAY"}, {"transfer", "TRANSFER"}})
	case "event.verdict":
		return pick([][2]string{{"fraud", "FRAUD"}, {"legit", "LEGIT"}})
	}
	return nil
}

// ---------------------------------------------------------------- entry point

// ParseRule compiles one rule text deterministically. A text the parser cannot
// handle (e.g. one containing its own placeholder characters) is a compile error,
// never a panic: RULES_UPDATE compiles run in their own goroutine.
func ParseRule(id, text string) (r Rule, err error) {
	defer func() {
		if p := recover(); p != nil {
			r, err = Rule{}, fmt.Errorf("rule %s: cannot parse text", id)
		}
	}()
	return parseRule(id, text)
}

func parseRule(id, text string) (Rule, error) {
	o := parseOutcome(text)
	if o.decision == "" || o.reason == "" {
		return Rule{}, fmt.Errorf("rule %s: outcome not found", id)
	}
	p := prepare(text)
	cs := conditionText(p.s)
	var when any = map[string]any{"all": []any{}}
	if cs != "" {
		when = p.parseCond(cs, 0)
	}
	if !validCond(when, 0) {
		return Rule{}, errors.New("rule " + id + ": bad condition")
	}
	r := Rule{ID: id, When: when, Then: Then{o.decision, o.reason, o.freeze != nil && *o.freeze && o.decision == "DECLINE"}}
	if o.stop != nil {
		r.Stop = *o.stop
	}
	return r, nil
}

func ageBand(s string) string {
	if strings.Contains(s, "one of") || strings.Contains(s, "none of") {
		return ""
	}
	if reAge60.MatchString(s) {
		return "60+"
	}
	if m := reAge.FindStringSubmatch(s); m != nil {
		return m[1] + "-" + m[2]
	}
	// band first: "in the 18-25 age band", "the 60+ age group"
	if m := reAgeBefore.FindStringSubmatch(s); m != nil {
		if m[3] != "" {
			return "60+"
		}
		return m[1] + "-" + m[2]
	}
	return ""
}
