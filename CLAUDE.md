# SENTINELS: Night Watch (RUET CSE Fest 2K27 AI Hackathon, Mission 01)

## Hard rules
- Deadline: submissions lock **10 Dec 2026, 10:00 PM BST**. Submit base URL + GitHub repo (github.com/meheduz/SENTINELS) + explanation video. No commits/redeploys after. Service must stay up until 12 Dec 10:00 PM BST.
- Target score: **95/100**.
- **Commits use the owner's own git identity. Never add Claude/AI attribution (no Co-Authored-By, no "Generated with" lines).**
- Rule translation uses the **free Gemini API** (env `GEMINI_API_KEY`, optional `GEMINI_MODELS`). Never commit keys.
- Run as ONE process (`--workers 1`): all state is in memory.

## Spec sources
`../problem_set/`: Night_Watch_Problem_Statement.pdf, Night_Watch_Rule_Language.pdf, Night_Watch_Night_0.json (practice night P-03 with expected answers). The "Participant Guidelines" PDF is referenced but not in the folder.

## What the grader does
Streams many simulated nights (session_id) to `POST /decide`, one event per request, 8 s timeout. `GET /health` -> {"status":"ok"}.
Scoring: facts 18, rule engine 14, concurrency 12, out-of-order 12, Taka 12, ledger 10, idempotency 9, validation 7, isolation 6. Each response field = one check. Taka is maxed by applying the official rules exactly; never add own fraud logic.

## Code map
- `engine.py`: validation (400 codes), Session state (avail balances, holds, freezes, hold capacity per Dhaka hour, confirmed-fraud payees), FEATURES table (all keyword-table features), built-in facts, condition evaluator (strict types, missing => false except is_missing), 7-step money pipeline.
- `compiler.py`: Gemini prompt (keyword table + desk conventions + P-03 example) -> JSON rules, validated, cached by (id,text). Failure -> 422 COMPILATION_FAILED.
- `app.py`: FastAPI; per-night asyncio lock; reorder buffer by seq; gap timer (config.gap_timeout_ms) gives up a missing seq; late copy -> 409 STALE_SEQ; duplicate -> stored first response (payload compared ignoring received_at) else 409 PAYLOAD_MISMATCH.
- `tests/replay_night0.py <night.json> [--seed] [--url URL]`; `tests/edge_cases.py`; `tests/spec_nights.py`; `tests/compile_phrasings.py` (needs key).

## Assumptions the spec does NOT settle (flagged, not changed)
Checked against the full PDFs (text in ../problem_set/Night_Watch_Complete_Problem_Set.txt) on 10 Dec.
- **Multiple matched rules -> one decision.** Spec never says. We take the most severe (DECLINE > HOLD > APPROVE). Hint in favour: step 6 says "final decision is DECLINE and *any* matched DECLINE rule has freeze", so a final decision is formed from several matched rules. Alternative reading: first matched rule's decision. Affects rule engine + Taka whenever two rules with different decisions both match.
- **reason_codes with several matches.** Spec: "From the matched rules ... Order matters." We emit distinct non-NONE reasons of *all* matched rules (incl. APPROVE rules) in evaluation order, ["NONE"] if none. Unsettled: whether NONE is kept alongside others, duplicates kept, reasons of rules whose decision lost included.
- **Gap timer start.** We wait gap_timeout_ms from when the night first got stuck on a missing seq; each newly missing seq restarts the wait. Spec only says "never wait forever".
- **FRAUD verdict on a not-yet-processed / given-up transfer** marks no payee (we only know the payee of processed events). Spec: "whatever you decided" - silent on never-processed.
- **`type` present but not a string** -> INVALID_FIELD (could be UNKNOWN_TYPE).
- **Timestamps** must be exactly `YYYY-MM-DDTHH:MM:SS+06:00`; any other offset -> INVALID_FIELD.
- **Settled by spec (verified, no longer assumptions):** no match -> default decision + [default.reason]; facts = every built-in + f.* read by enabled rules, null when missing, no event.*, unknown names may be omitted; hold capacity keyed by Dhaka hour of event ts.

## Status (updated 10 Dec ~19:40 BST)
- [x] deps installed (.venv), edge_cases + replay_night0 --seed pass.
- [x] engine.py re-checked line by line vs spec: every feature row (window, key, +cur, empty value), built-ins, facts output, pipeline order, hold capacity, verdicts incl. INTERNAL, freeze, error codes. No discrepancies found. New `tests/spec_nights.py` (one night per area) passes.
- [x] Timing fix: RULES_UPDATE compile starts on arrival with an arrival-based deadline (buffer wait + compile < 8 s); concurrent identical compiles share one Gemini call; 429/errors rotate models immediately.
- [ ] **Live Gemini test NOT run: GEMINI_API_KEY was not visible to the agent's shell.** Run `GEMINI_API_KEY=... .venv/bin/python tests/compile_phrasings.py --night0 ../problem_set/Night_Watch_Night_0.json` (13 new §1.7 phrasings + Night 0 texts) and fix the prompt for any FAIL.
- [ ] Deploy (render.yaml, 1 worker, set GEMINI_API_KEY in dashboard). Without the key every ruleset -> 422.
- [ ] `curl https://<url>/health`; `.venv/bin/python tests/replay_night0.py ../problem_set/Night_Watch_Night_0.json --url https://<url>` (live, uses real Gemini).
