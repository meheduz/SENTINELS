# SENTINELS: Night Watch rule engine

Real-time fraud rule engine for the RUET CSE Fest 2K27 AI Hackathon (Mission 01, Night Watch). Backend in Go (stdlib `net/http`, one dependency: `golang.org/x/text` for Unicode NFC).

- `GET /health` returns `{"status":"ok"}`
- `POST /decide` takes one event and returns one decision

## How it works
- **engine.go**: validation (400 codes), per-night state, ledger (available balance, holds, freezes),
  the 7-step decision pipeline, every keyword-table feature and built-in fact, and the rule evaluator
  (strict JSON types; numbers kept exact with `json.Number`).
- **compiler.go**: turns the desk's spoken English rules into exact rules with Gemini (temperature 0,
  JSON output, prompt in `prompt.txt`), checks them, and caches them per rule text. It falls back across models
  on 429s or errors, shares in-flight compiles, and keeps within the 8 s limit, timed from the request's arrival.
- **main.go**: HTTP service. It reorders events by `seq`, gives up on a missing seq after `gap_timeout_ms`,
  answers duplicates with the stored first answer, and uses one mutex per night.

State is in memory, so run exactly one instance.

## Run
```
export GEMINI_API_KEY=...        # free key from aistudio.google.com
go build -o nightwatch . && ./nightwatch      # PORT defaults to 8000
```

## Test (black-box over HTTP; Python + httpx used only as a test client)
```
pip install -r requirements-test.txt
NW_TEST_SEED=1 ./nightwatch &                 # /_seed lets tests preload hand-compiled rules
python tests/edge_cases.py
python tests/spec_nights.py
python tests/replay_night0.py ../problem_set/Night_Watch_Night_0.json --seed
python tests/replay_night0.py ../problem_set/Night_Watch_Night_0.json --url https://<deployed>   # live
GEMINI_API_KEY=... python tests/compile_phrasings.py --night0 ../problem_set/Night_Watch_Night_0.json
```
