# SENTINELS: Night Watch rule engine

Real-time fraud rule engine for the RUET CSE Fest 2K27 AI Hackathon (Mission 01, Night Watch). Backend in Go (stdlib `net/http`, one dependency: `golang.org/x/text` for Unicode NFC). No LLM and no external API calls: rules are compiled by a deterministic parser.

- `GET /health` returns `{"status":"ok"}`
- `POST /decide` takes one event and returns one decision

## How it works
- **src/engine.go**: validation (400 codes), per-night state, ledger (available balance, holds, freezes),
  the 7-step decision pipeline, every keyword-table feature and built-in fact, and the rule evaluator
  (strict JSON types; numbers kept exact with `json.Number`).
- **src/parse.go, src/compiler.go**: deterministic rule compiler. It follows the Rule Language 1.7 conventions:
  fixed outcome words, fixed boundary/negation/list phrases, explicit grouping words, quoted literals and digits.
  Each clause is linked to its keyword-table entry by the phrase plus the window in minutes; anything the table
  does not define reads as a missing fact, as the spec requires. Compiled rules are cached by text.
- **src/main.go**: HTTP service. It reorders events by `seq`, gives up on a missing seq after `gap_timeout_ms`,
  answers duplicates with the stored first answer, and uses one mutex per night.

State is in memory, so run exactly one instance.

## Run
```
go build -o nightwatch ./src && ./nightwatch      # PORT defaults to 8000
```

## Test
`go test -race ./...`: engine, operators, validation, concurrency, and the rule parser on `src/testdata/rules.json` (Night 0 + 13 phrasings) and `src/testdata/heldout.json` (15 texts written blind).

For the black-box tests, install the test-only client dependency first:
```
python3 -m venv .venv
.venv/bin/pip install -r requirements-test.txt
```

The service itself is Go-only; Python is used only by these HTTP test clients.

Black-box over HTTP (Python + httpx used only as a test client):
```
pip install -r requirements-test.txt
NW_TEST_SEED=1 ./nightwatch &                 # /_seed lets tests preload hand-compiled rules
python tests/edge_cases.py
python tests/spec_nights.py
python tests/replay_night0.py ../problem_set/Night_Watch_Night_0.json --seed
python tests/replay_night0.py ../problem_set/Night_Watch_Night_0.json --url https://<deployed>   # live
```
