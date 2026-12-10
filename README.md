# SENTINELS: Night Watch rule engine

Real-time fraud rule engine for the RUET CSE Fest 2K27 AI Hackathon (Mission 01, Night Watch).

- `GET /health` returns `{"status":"ok"}`
- `POST /decide` takes one event and returns one decision

## How it works
- **engine.py**: validation (400 codes), per-night state, ledger (available balance, holds, freezes),
  the 7-step decision pipeline, every keyword-table feature and built-in fact, and the rule evaluator.
- **compiler.py**: turns the desk's spoken English rules into exact JSON rules with Gemini
  (temperature 0, JSON output), checks them against the keyword table, and caches them per rule text.
- **app.py**: FastAPI service. It reorders events by `seq`, gives up on a missing seq after
  `gap_timeout_ms`, answers duplicates with the stored first answer, and uses one lock per night.

The service must run as a single process (`--workers 1`) because state is kept in memory.

## Run
```
pip install -r requirements.txt
export GEMINI_API_KEY=...        # free key from aistudio.google.com
uvicorn app:app --port 8000 --workers 1
```

## Test
```
python tests/replay_night0.py Night_Watch_Night_0.json --seed
python tests/edge_cases.py
```
