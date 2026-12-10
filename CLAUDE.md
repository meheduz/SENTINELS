# SENTINELS: Night Watch (RUET CSE Fest 2K27 AI Hackathon, Mission 01)

## Hard rules
- Deadline: submissions lock **10 Dec 2026, 10:00 PM BST**. Submit base URL + GitHub repo (github.com/meheduz/SENTINELS) + explanation video. No commits/redeploys after. Service must stay up until 12 Dec 10:00 PM BST.
- Target score: **95/100**.
- **Commits use the owner's own git identity. Never add Claude/AI attribution (no Co-Authored-By, no "Generated with" lines).**
- **No LLM** (owner decision, 10 Dec ~20:00): rules are compiled by the deterministic parser in parse.go. No API keys needed. Never commit keys.
- **Backend is Go only** (owner decision, 10 Dec): no Java/Python/Node in the service. Python is used only as a black-box HTTP test client in tests/.
- Run as ONE instance: all state is in memory.

## Spec sources
`../problem_set/`: Night_Watch_Problem_Statement.pdf, Night_Watch_Rule_Language.pdf, Night_Watch_Night_0.json (practice night P-03 with expected answers). The "Participant Guidelines" PDF is referenced but not in the folder.

## What the grader does
Streams many simulated nights (session_id) to `POST /decide`, one event per request, 8 s timeout. `GET /health` -> {"status":"ok"}.
Scoring: facts 18, rule engine 14, concurrency 12, out-of-order 12, Taka 12, ledger 10, idempotency 9, validation 7, isolation 6. Each response field = one check. Taka is maxed by applying the official rules exactly; never add own fraud logic.

## Code map (Go, all source in src/; go.mod at root; build: go build -o nightwatch ./src)
- `engine.go`: validation (400 codes), Session state (avail balances, holds, freezes, hold capacity per Dhaka hour, confirmed-fraud payees), Features table, built-in facts, condition evaluator (strict types, json.Number exact ints, missing => false except is_missing), 7-step money pipeline.
- `parse.go`: deterministic §1.7 rule compiler (placeholders for quotes/lists, outcome words, all/any/not grouping, keyword-signature fact resolution; unknown phrase -> undefined.* fact that reads as missing).
- `compiler.go`: compile cache keyed by text, outcome parsing, condition validation, JSON decode with exact ints. `./nightwatch compile < ruleset.json` = CLI compile.
- `main.go`: net/http; per-night mutex; reorder buffer by seq; gap timer gives up a missing seq; late copy -> 409 STALE_SEQ; duplicate -> stored first response (payload compared ignoring received_at) else 409 PAYLOAD_MISMATCH. RULES_UPDATE compile starts on arrival. `POST /_seed` only when NW_TEST_SEED=1.
- `go test -race ./...`: table-driven operator/validation tests, 4-night x 30-request rush, gap/stale (ECC golang-testing skill).
- Black-box tests (need a running server, `NW_URL` default http://127.0.0.1:8000, server started with NW_TEST_SEED=1): `tests/edge_cases.py`, `tests/spec_nights.py`, `tests/replay_night0.py <night.json> [--seed] [--url URL]`.
- Deploy: Dockerfile (golang:1.26 build -> distroless), render.yaml uses runtime docker.

## Assumptions the spec does NOT settle (flagged, not changed)
Checked against the full PDFs (text in ../problem_set/Night_Watch_Complete_Problem_Set.txt) on 10 Dec.
- **Multiple matched rules -> one decision.** Spec never says. We take the most severe (DECLINE > HOLD > APPROVE). Hint in favour: step 6 says "final decision is DECLINE and *any* matched DECLINE rule has freeze", so a final decision is formed from several matched rules. Alternative reading: first matched rule's decision. Affects rule engine + Taka whenever two rules with different decisions both match.
- **reason_codes with several matches.** Spec: "From the matched rules ... Order matters." We emit distinct non-NONE reasons of *all* matched rules (incl. APPROVE rules) in evaluation order, ["NONE"] if none. Unsettled: whether NONE is kept alongside others, duplicates kept, reasons of rules whose decision lost included.
- **Gap timer start.** We wait gap_timeout_ms from when the night first got stuck on a missing seq; each newly missing seq restarts the wait. Spec only says "never wait forever".
- **FRAUD verdict on a not-yet-processed / given-up transfer** marks no payee (we only know the payee of processed events). Spec: "whatever you decided" - silent on never-processed.
- **`type` present but not a string** -> INVALID_FIELD (could be UNKNOWN_TYPE).
- **Timestamps** must be exactly `YYYY-MM-DDTHH:MM:SS+06:00`; any other offset -> INVALID_FIELD.
- **Settled by spec (verified, no longer assumptions):** no match -> default decision + [default.reason]; facts = every built-in + f.* read by enabled rules, null when missing, no event.*, unknown names may be omitted; hold capacity keyed by Dhaka hour of event ts.

## Status (updated 10 Dec ~21:05 BST)
- [x] Rollback point: tag `rollback-2050` (d4e5557, verified live).
- [x] Final audit 21:23: code-review found a parser panic on placeholder chars (⟦n⟧) that could kill the process via RULES_UPDATE; fixed (recover -> 422). Other review findings were out of spec (§1.7 fixes boundary and outcome wording) or spec-unsettled engine choices: not changed. Live verified (health, no seed, nosniff, Night 0, 15-night stress 0 diffs). LIVE = tag verified-2123. FROZEN.
- [x] Read-only audit 21:26: no confirmed grader-relevant bug. Malformed bodies/configs/rulesets (25 cases) -> 400/422, no panic, no 500. Noted, not changed: (a) an invalid (400) event counts as lost, so the next event waits gap_timeout (1.5 s, < 8 s; answers unchanged); (b) 5+ consecutive lost seqs would exceed the 8 s request limit (spec gives no such case); (c) nights are kept in memory until restart (needed for duplicate replies; grader nights are a bounded set). verified-2123 stays LIVE and FROZEN.
- [x] Spec-driven §1.7 audit 21:33: CONFIRMED BUG fixed: "is something other than RTGS" / "is not equal to NPSB" (bare enum words, both §1.7 neq forms) compiled to neq "rtgs" (raw lowercase) -> matched every transfer. Reproduced live (RTGS transfer DECLINED), fixed (0518bdf), live now APPROVE. All other §1.7 conventions (6 boundary forms, -5, missing or null, the number/the string, null, none of these, empty list/group, elderly, aged 60 or more, three things/any one of these/both..either/not, all outcome forms) compile correctly. LIVE = tag verified-2133 (rollback: verified-2123, rollback-2130). FROZEN.
- [x] 5-agent audit 21:40: state machine, ledger, validation/security: 0 bugs. Parser agent 33/38: CONFIRMED BUG fixed (3c96de5): "counted on a calendar in Dhaka" (first_seen_days wording from keyword table) added an undefined conjunct -> rule never matched; live before APPROVE, after HOLD. Not fixed: verdict/"event is a login" wordings (rules run only on money events: no grader impact); "is missing or null" value null (ignored by spec). LIVE = tag verified-2140 (rollback: verified-2133, rollback-2139). FROZEN.
- [x] Edge pass (21:10): edge_test.go covers rule order/reasons, missing facts with neq/not/lists, quoted punctuation/Unicode, big ints, split sentences, disabled rules, buffered RULES_UPDATE, concurrent dupes, PAYLOAD_MISMATCH, STALE_SEQ, INTERNAL+holds+freeze+capacity, isolation. All passed; no production change. Live = tag verified-2102. FROZEN.
- [x] stress_test.go: 12 random nights (holds, freezes, capacity, verdicts, INTERNAL, mid-night RULES_UPDATE) give identical answers in-order vs shuffled concurrent waves with duplicates; ledger never negative; race detector clean.
- [x] Load: local 8 nights x waves of 30 -> p99 13 ms; LIVE 6 nights x waves of 30 -> 198 requests, p99 430 ms, 0 errors. (Local 3x load hits macOS somaxconn=128: test-machine limit.)
- [x] Parser blind sets: blind3 (grouping forms) 10/10 first run; fuzz5 (added by another editor) 14/15 -> fixed "in the 18-25 age band" word order -> 15/15.
- [x] Gemini removed (rate limits: every model 429 after ~5 compiles). Deterministic compiler: 16/16 corpus texts + 15/15 + 20/20 blind-written texts (fixed 2/15 and 4/20 blind misses: "X or Y" event kinds, "not sent by"); Night 0 replay passes WITHOUT seeding. Risk: unseen desk wordings can still misparse; unknown phrases read as missing facts (never 422 unless no outcome words).
- [x] Backend rewritten in Go; all black-box tests (edge_cases, spec_nights, replay Night 0 --seed) pass against the Go binary. Missing key -> instant 422 + default decisions (verified).
- [x] deps installed (.venv), edge_cases + replay_night0 --seed pass.
- [x] engine.py re-checked line by line vs spec: every feature row (window, key, +cur, empty value), built-ins, facts output, pipeline order, hold capacity, verdicts incl. INTERNAL, freeze, error codes. No discrepancies found. New `tests/spec_nights.py` (one night per area) passes.
- [x] Timing fix: RULES_UPDATE compile starts on arrival with an arrival-based deadline (buffer wait + compile < 8 s); (Gemini-era; now compile is local and instant).
- [x] Deployed: https://sentinels-b7a4.onrender.com (Render, Docker, Free, Singapore). /health 200 over HTTPS; live Night 0 replay ALL OK. Final audit 21:20 passed all 16 checks; FROZEN.
