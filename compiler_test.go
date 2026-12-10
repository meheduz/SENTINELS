package main

import (
	"fmt"
	"testing"
)

const n0r02 = "If the customer's SIM was swapped 60 minutes ago or less, and it's a transfer to a payee they have never paid before, and on top of both of those either the amount is 50000 Taka or more or the account has already sent 1 or more outgoing payments (transfers, MFS cash-outs, card payments or bill payments) in the 10 minutes before this one, then decline it as an account takeover, freeze the account, and don't check any further rules."
const n0r02b = "Decline it as an account takeover and freeze the account when three things come together: the customer's latest SIM swap was 60 minutes ago or less, it's a transfer to a payee this customer has never paid before, and either the amount is at least 50000 Taka or this account already made at least 1 outgoing payment (a transfer, MFS cash-out, card payment or bill payment) in the 10 minutes before this one. Once that matches, don’t check any further rules."
const n0r03 = "If the customer has failed to log in 2 or more times in the 45 minutes before this event, and their SIM was swapped 60 minutes ago or less, hold it for the analysts as an account takeover, and keep checking the rest."

func TestParseOutcome(t *testing.T) {
	tests := []struct {
		name, text, dec, reason string
		freeze, stop            bool
	}{
		{"night0 R-ATO-02", n0r02, "DECLINE", "ACCOUNT_TAKEOVER", true, true},
		{"night0 R-ATO-02 reworded, curly apostrophe", n0r02b, "DECLINE", "ACCOUNT_TAKEOVER", true, true},
		{"night0 R-ATO-03", n0r03, "HOLD", "ACCOUNT_TAKEOVER", false, false},
		{"no fraud reason, approve", `When the memo is missing or null, approve it with no fraud reason and keep checking the rest.`, "APPROVE", "NONE", false, false},
		{"'holds' is not a decision", `If any one of these holds: the amount is 5 or more, then hold it for the analysts as mule activity and keep checking the rest.`, "HOLD", "MULE_ACTIVITY", false, false},
		{"outcome words inside quotes ignored", `If the memo contains any of these, ignoring case: "approve", "card testing", decline it as a social engineering scam and don't check any further rules.`, "DECLINE", "SOCIAL_ENGINEERING_SCAM", false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o := parseOutcome(tt.text)
			if o.decision != tt.dec || o.reason != tt.reason || o.freeze == nil || *o.freeze != tt.freeze ||
				o.stop == nil || *o.stop != tt.stop {
				t.Errorf("got dec=%q reason=%q freeze=%v stop=%v", o.decision, o.reason, o.freeze, o.stop)
			}
		})
	}
}

func TestLiteralMismatch(t *testing.T) {
	text := `If the memo contains any of these, ignoring case: "lottery", "পুরস্কার", decline it as a social engineering scam and keep checking the rest.`
	todo := []todoItem{{"k", rawRule{ID: "R", Text: text}}}
	good := map[string]Rule{"R": {When: jv(t, `{"fact":"event.memo","op":"contains_any","value":["lottery","পুরস্কার"]}`)}}
	bad := map[string]Rule{"R": {When: jv(t, `{"fact":"event.memo","op":"contains_any","value":["Lottery","পুরস্কার"]}`)}}
	if m := literalMismatch(good, todo); m != "" {
		t.Errorf("good compile flagged: %s", m)
	}
	if m := literalMismatch(bad, todo); m == "" {
		t.Error("case-changed literal not flagged")
	}
}

// The LLM's outcome is replaced where the parse is certain; the condition is kept.
func TestApplyOutcomes(t *testing.T) {
	todo := []todoItem{{"k", rawRule{ID: "R-ATO-02", Text: n0r02}}}
	llm := map[string]Rule{"R-ATO-02": {ID: "R-ATO-02", When: jv(t, `{"all":[]}`),
		Then: Then{"HOLD", "MULE_ACTIVITY", false}, Stop: false}}
	got := applyOutcomes(llm, todo)["R-ATO-02"]
	if got.Then != (Then{"DECLINE", "ACCOUNT_TAKEOVER", true}) || !got.Stop {
		t.Errorf("got %+v stop=%v", got.Then, got.Stop)
	}
}

func TestChooseModels(t *testing.T) {
	avail := []string{"gemini-2.5-flash-lite", "gemini-3-flash", "gemini-3-flash-image", "gemini-2.0-flash",
		"gemini-3-pro", "gemini-2.5-flash-preview-tts", "text-embedding-004"}
	got := chooseModels(avail, []string{"gemini-2.5-flash", "gemini-2.5-flash-lite", "gemini-2.0-flash"})
	want := []string{"gemini-2.5-flash-lite", "gemini-2.0-flash", "gemini-3-flash"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("got %v; want %v", got, want)
	}
}
