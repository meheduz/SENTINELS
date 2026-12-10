"""Edge-case checks: lost event + gap timeout, late copy, duplicates, rush on one account, validation."""
import asyncio
import os
import sys

sys.path.insert(0, os.path.join(os.path.dirname(__file__), ".."))
import httpx  # noqa: E402

from app import app  # noqa: E402

CUST = {"id": "C-1", "segment": "GENERAL", "age_band": "26-35", "account_age_days": 100,
        "last_active_days": 1, "avg_monthly_out": 1000, "home_geo": "Rajshahi"}


def ev(seq, typ, minute, **kw):
    ts = f"2026-12-10T22:{minute:02d}:00+06:00"
    d = {"session_id": "E-1", "seq": seq, "type": typ, "ts": ts, "received_at": ts}
    d.update(kw)
    return d


def bill(seq, minute, amt):
    return ev(seq, "BILL_PAY", minute, customer=CUST, account_id="A-1", amount=amt, biller_category="GAS")


async def main():
    fails = 0

    def check(name, cond):
        nonlocal fails
        print("OK  " if cond else "FAIL", name)
        fails += not cond

    async with httpx.AsyncClient(transport=httpx.ASGITransport(app=app), base_url="http://t") as c:
        start = ev(1, "SESSION_START", 0, config={
            "night_start": "2026-12-10T22:00:00+06:00", "night_end": "2026-12-11T04:00:00+06:00",
            "hold_capacity_per_hour": 1, "gap_timeout_ms": 300,
            "accounts": [{"account_id": "A-1", "customer_id": "C-1", "balance": 1000}],
            "rules": {"version": "x", "default": {"decision": "APPROVE", "reason": "NONE"}, "rules": []}})
        r = await c.post("/decide", json=start)
        check("start ack", r.status_code == 200)
        # validation
        r = await c.post("/decide", content=b"not json")
        check("malformed", r.status_code == 400 and r.json()["error"] == "MALFORMED_JSON")
        bad = bill(2, 1, 0)
        r = await c.post("/decide", json=bad)
        check("invalid amount", r.json().get("error") == "INVALID_FIELD")
        x = bill(2, 1, 10); del x["biller_category"]
        r = await c.post("/decide", json=x)
        check("missing field", r.json().get("error") == "MISSING_FIELD")
        x = bill(2, 1, 10); x["session_id"] = "nope"
        r = await c.post("/decide", json=x)
        check("unknown session", r.json().get("error") == "UNKNOWN_SESSION")
        x = bill(2, 1, 10); x["account_id"] = "A-9"
        r = await c.post("/decide", json=x)
        check("unknown account", r.json().get("error") == "UNKNOWN_ACCOUNT")
        # rush: 30 concurrent bills of 100 on balance 1000 -> exactly 10 approved
        rush = [bill(2 + i, 2, 100) for i in range(30)]
        rs = await asyncio.gather(*[c.post("/decide", json=e) for e in reversed(rush)])
        dec = [r.json()["decision"] for r in rs]
        check("rush approves exactly 10", dec.count("APPROVE") == 10 and dec.count("DECLINE") == 20)
        # duplicate returns same answer
        r = await c.post("/decide", json=rush[0])
        check("duplicate same", r.json()["decision"] == "APPROVE")
        y = dict(rush[0]); y["amount"] = 5
        r = await c.post("/decide", json=y)
        check("payload mismatch", r.status_code == 409 and r.json()["error"] == "PAYLOAD_MISMATCH")
        # lost seq 32: seq 33 waits gap then proceeds; late 32 is stale
        r = await c.post("/decide", json=ev(33, "SIM_SWAP", 5, customer=CUST))
        check("gap give-up", r.status_code == 200)
        r = await c.post("/decide", json=bill(32, 4, 1))
        check("late copy stale", r.status_code == 409 and r.json()["error"] == "STALE_SEQ")
    print("ALL OK" if not fails else f"{fails} FAILED")


asyncio.run(main())
