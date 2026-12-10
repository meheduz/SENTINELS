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

## Code map (Go, ported 1:1 from the verified Python version)
- `engine.go`: validation (400 codes), Session state (avail balances, holds, freezes, hold capacity per Dhaka hour, confirmed-fraud payees), Features table, built-in facts, condition evaluator (strict types, json.Number exact ints, missing => false except is_missing), 7-step money pipeline.
- `compiler.go`: Gemini prompt (`prompt.txt`, embedded) -> JSON rules, validated, cached by (id,text); in-flight dedupe; model rotation on 429/errors; arrival-based deadline. Hybrid (ECC regex-vs-llm skill): the outcome (decision/reason/freeze/stop, fixed words per §1.7) is parsed deterministically and overrides the LLM where certain; every quoted literal in a text must appear in its compiled condition, else the next model is tried (a literal-doubtful compile is still used over a 422 if time runs out). Model rotation is discovered at startup from the API's model list (gemini-2.5-flash returned 404 on the live deploy, 10 Dec); a 404 model is dropped. 401/403 fail fast; 429/5xx/timeouts rotate models (ECC cost-aware-llm-pipeline). Failure -> 422 COMPILATION_FAILED. `./nightwatch compile < ruleset.json` = CLI compile for tests.
- `main.go`: net/http; per-night mutex; reorder buffer by seq; gap timer gives up a missing seq; late copy -> 409 STALE_SEQ; duplicate -> stored first response (payload compared ignoring received_at) else 409 PAYLOAD_MISMATCH. RULES_UPDATE compile starts on arrival. `POST /_seed` only when NW_TEST_SEED=1.
- `go test -race ./...`: table-driven operator/validation tests, 4-night x 30-request rush, gap/stale (ECC golang-testing skill).
- Black-box tests (need a running server, `NW_URL` default http://127.0.0.1:8000, server started with NW_TEST_SEED=1): `tests/edge_cases.py`, `tests/spec_nights.py`, `tests/replay_night0.py <night.json> [--seed] [--url URL]`; `tests/compile_phrasings.py` (needs key; calls the binary).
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
- [x] Edge pass (21:10): edge2_test.go covers rule order/reasons, missing facts with neq/not/lists, quoted punctuation/Unicode, big ints, split sentences, disabled rules, buffered RULES_UPDATE, concurrent dupes, PAYLOAD_MISMATCH, STALE_SEQ, INTERNAL+holds+freeze+capacity, isolation. All passed; no production change. Live = tag verified-2102. FROZEN.
- [x] stress_test.go: 12 random nights (holds, freezes, capacity, verdicts, INTERNAL, mid-night RULES_UPDATE) give identical answers in-order vs shuffled concurrent waves with duplicates; ledger never negative; race detector clean.
- [x] Load: local 8 nights x waves of 30 -> p99 13 ms; LIVE 6 nights x waves of 30 -> 198 requests, p99 430 ms, 0 errors. (Local 3x load hits macOS somaxconn=128: test-machine limit.)
- [x] Parser blind sets: blind3 (grouping forms) 10/10 first run; fuzz5 (added by another editor) 14/15 -> fixed "in the 18-25 age band" word order -> 15/15.
- [x] Gemini removed (rate limits: every model 429 after ~5 compiles). Deterministic compiler: 16/16 corpus texts + 15/15 + 20/20 blind-written texts (fixed 2/15 and 4/20 blind misses: "X or Y" event kinds, "not sent by"); Night 0 replay passes WITHOUT seeding. Risk: unseen desk wordings can still misparse; unknown phrases read as missing facts (never 422 unless no outcome words).
- [x] Backend rewritten in Go; all black-box tests (edge_cases, spec_nights, replay Night 0 --seed) pass against the Go binary. Missing key -> instant 422 + default decisions (verified).
- [x] deps installed (.venv), edge_cases + replay_night0 --seed pass.
- [x] engine.py re-checked line by line vs spec: every feature row (window, key, +cur, empty value), built-ins, facts output, pipeline order, hold capacity, verdicts incl. INTERNAL, freeze, error codes. No discrepancies found. New `tests/spec_nights.py` (one night per area) passes.
- [x] Timing fix: RULES_UPDATE compile starts on arrival with an arrival-based deadline (buffer wait + compile < 8 s); concurrent identical compiles share one Gemini call; 429/errors rotate models immediately.
- [ ] **Live Gemini test NOT run: GEMINI_API_KEY was not visible to the agent's shell.** Run `go build -o nightwatch . && GEMINI_API_KEY=... .venv/bin/python tests/compile_phrasings.py --night0 ../problem_set/Night_Watch_Night_0.json` (13 new §1.7 phrasings + Night 0 texts) and fix the prompt for any FAIL.
- [x] Deployed: https://sentinels-b7a4.onrender.com (Render, Docker, Free, Singapore, GEMINI_API_KEY set). /health 200 over HTTPS; Night 0 replay against live URL with real Gemini: ALL OK.
- [ ] (old) Deploy (render.yaml docker runtime, 1 instance, set GEMINI_API_KEY in dashboard). Without the key every ruleset -> 422.
- [ ] `curl https://<url>/health`; `.venv/bin/python tests/replay_night0.py ../problem_set/Night_Watch_Night_0.json --url https://<url>` (live, uses real Gemini).
