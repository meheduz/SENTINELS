package main

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"strings"
	"testing"
)

type gleaf struct{ text, want string }

func genLeaves(r *rand.Rand) gleaf {
	n := []int{0, 1, 5, 499, 500, 501, 9007199254740993, -5, 100000}[r.Intn(9)]
	cmp := [][3]string{{"at least %d Taka", "gte", ""}, {"%d Taka or more", "gte", ""}, {"%d Taka or less", "lte", ""},
		{"no more than %d Taka", "lte", ""}, {"more than %d Taka", "gt", ""}, {"less than %d Taka", "lt", ""}, {"not equal to %d Taka", "neq", ""}}[r.Intn(7)]
	rails := []string{"NPSB", "BEFTN", "RTGS"}
	segs := [][2]string{{"elderly", "ELDERLY"}, {"student", "STUDENT"}, {"salaried", "SALARIED"}, {"business", "BUSINESS"}}
	qs := []string{"Cash", "বিকাশ", "O'Brien & Sons, Ltd.", "50% off; today!", "GROCERY", "a\"b"}
	q := qs[r.Intn(len(qs)-1)]
	qj := jq(q)
	switch r.Intn(9) {
	case 0, 1:
		return gleaf{"the amount is " + fmt.Sprintf(cmp[0], n), fmt.Sprintf(`{"fact":"event.amount","op":%q,"value":%d}`, cmp[1], n)}
	case 2:
		rl := rails[r.Intn(3)]
		return gleaf{"the transfer is sent by " + rl, fmt.Sprintf(`{"fact":"event.rail","op":"eq","value":%q}`, rl)}
	case 3:
		rl := rails[r.Intn(3)]
		return gleaf{[]string{"the transfer is sent by something other than ", "the transfer is not sent by "}[r.Intn(2)] + rl, fmt.Sprintf(`{"fact":"event.rail","op":"neq","value":%q}`, rl)}
	case 4:
		s := segs[r.Intn(4)]
		return gleaf{"the customer's segment is " + s[0], fmt.Sprintf(`{"fact":"event.customer.segment","op":"eq","value":%q}`, s[1])}
	case 5:
		return gleaf{"the memo is missing or null", `{"fact":"event.memo","op":"is_missing","value":null}`}
	case 6:
		return gleaf{"the payee's name is " + string(qj), fmt.Sprintf(`{"fact":"event.counterparty.name","op":"eq","value":%s}`, qj)}
	case 7:
		q2 := qs[r.Intn(len(qs)-1)]
		q2j := jq(q2)
		return gleaf{"the memo contains any of these, ignoring case: " + string(qj) + ", " + string(q2j), fmt.Sprintf(`{"fact":"event.memo","op":"contains_any","value":[%s,%s]}`, qj, q2j)}
	default:
		d := r.Intn(30)
		return gleaf{fmt.Sprintf("this customer first paid this payee %d days ago or less, counted on a calendar in Dhaka", d), fmt.Sprintf(`{"fact":"counterparty.first_seen_days","op":"lte","value":%d}`, d)}
	}
}

func jq(s string) []byte {
	var b strings.Builder
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	e.Encode(s)
	return []byte(strings.TrimSpace(b.String()))
}

func TestGeneratedRules10k(t *testing.T) {
	r := rand.New(rand.NewSource(20261210))
	outs := [][3]string{{"decline it as mule activity", "DECLINE", "MULE_ACTIVITY"}, {"hold it for the analysts as an account takeover", "HOLD", "ACCOUNT_TAKEOVER"},
		{"approve it with no fraud reason", "APPROVE", "NONE"}, {"decline it as card testing", "DECLINE", "CARD_TESTING"}, {"hold it as a social engineering scam", "HOLD", "SOCIAL_ENGINEERING_SCAM"}, {"decline it as a dormant reactivation", "DECLINE", "DORMANT_REACTIVATION"}}
	bad := 0
	for i := 0; i < 10000; i++ {
		var cond, want string
		a, b := genLeaves(r), genLeaves(r)
		for b.want == a.want {
			b = genLeaves(r)
		}
		switch r.Intn(5) {
		case 0:
			cond, want = a.text, a.want
		case 1:
			cond, want = "both "+a.text+" and "+b.text, `{"all":[`+a.want+`,`+b.want+`]}`
		case 2:
			cond, want = "either "+a.text+" or "+b.text, `{"any":[`+a.want+`,`+b.want+`]}`
		case 3:
			cond, want = "it is not the case that both "+a.text+" and "+b.text, `{"not":{"all":[`+a.want+`,`+b.want+`]}}`
		default:
			c := genLeaves(r)
			for c.want == a.want || c.want == b.want {
				c = genLeaves(r)
			}
			cond, want = "three things: "+a.text+", "+b.text+", and "+c.text, `{"all":[`+a.want+`,`+b.want+`,`+c.want+`]}`
		}
		o := outs[r.Intn(len(outs))]
		fr, stop := r.Intn(4) == 0 && o[1] == "DECLINE", r.Intn(2) == 0
		out := o[0]
		if fr {
			out += ", and freeze the account"
		}
		if stop {
			out += ", and don't check any further rules"
		} else {
			out += ", and keep checking the rest"
		}
		var text string
		if r.Intn(2) == 0 {
			text = "If " + cond + ", " + out + "."
		} else {
			text = strings.ToUpper(out[:1]) + out[1:] + " if " + cond + "."
		}
		rule, err := ParseRule("G", text)
		got, _ := marshalNoEsc(rule.When)
		w, _ := decodeJSON([]byte(want))
		wb, _ := marshalNoEsc(w)
		if err != nil || string(got) != string(wb) || rule.Then.Decision != o[1] || rule.Then.Reason != o[2] || rule.Stop != stop || rule.Then.Freeze != fr {
			bad++
			if bad <= 12 {
				t.Errorf("#%d %s\n got  %s %+v stop=%v %v\n want %s %s/%s stop=%v frz=%v", i, text, got, rule.Then, rule.Stop, err, wb, o[1], o[2], stop, fr)
			}
		}
	}
	t.Logf("mismatches %d / 10000", bad)
}

func marshalNoEsc(v any) ([]byte, error) {
	var b strings.Builder
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	err := e.Encode(v)
	return []byte(strings.TrimSpace(b.String())), err
}
