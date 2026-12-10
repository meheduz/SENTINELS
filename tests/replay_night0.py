"""Replay a Night file (e.g. Night_Watch_Night_0.json) against the app in-process and diff responses.

Usage: python tests/replay_night0.py path/to/Night_Watch_Night_0.json [--seed] [--url https://host]
--url replays against a deployed service (session_id is suffixed so reruns do not collide).
--seed preloads the documented compilation of the P-03 rules so no Gemini key is needed.
"""
import asyncio
import json
import os
import sys

sys.path.insert(0, os.path.join(os.path.dirname(__file__), ".."))
import httpx  # noqa: E402

import compiler  # noqa: E402
from app import app  # noqa: E402

R02 = {"id": "R-ATO-02", "when": {"all": [
    {"fact": "f.mins_since_sim_swap", "op": "lte", "value": 60},
    {"fact": "counterparty.is_new", "op": "eq", "value": True},
    {"any": [{"fact": "event.amount", "op": "gte", "value": 50000},
             {"fact": "f.out_count_10m", "op": "gte", "value": 1}]}]},
    "then": {"decision": "DECLINE", "reason": "ACCOUNT_TAKEOVER", "freeze": True}, "stop": True}
R03 = {"id": "R-ATO-03", "when": {"all": [
    {"fact": "f.failed_logins_45m", "op": "gte", "value": 2},
    {"fact": "f.mins_since_sim_swap", "op": "lte", "value": 60}]},
    "then": {"decision": "HOLD", "reason": "ACCOUNT_TAKEOVER", "freeze": False}, "stop": False}


def seed(night):
    for d in night["deliveries"]:
        ev = d["event"]
        rs = ev.get("rules") or (ev.get("config") or {}).get("rules")
        if rs:
            for r in rs["rules"]:
                compiler.seed_cache(r["id"], r["text"], {"R-ATO-02": R02, "R-ATO-03": R03}[r["id"]])


async def main(path, do_seed, url=None):
    night = json.load(open(path))
    if do_seed:
        seed(night)
    if url:
        import time
        suffix = f"-{int(time.time())}"
        for d in night["deliveries"]:
            d["event"]["session_id"] += suffix
        client = httpx.AsyncClient(base_url=url, timeout=10)
    else:
        client = httpx.AsyncClient(transport=httpx.ASGITransport(app=app), base_url="http://t")
    ok = True
    async with client as c:
        dels = night["deliveries"]
        i = 0
        while i < len(dels):
            d = dels[i]
            if d["wave"] == "ooo":
                group = [x for x in dels[i:] if x["wave"] == "ooo" and x.get("block") == d.get("block")]
                group = group[::-1]
                rs = await asyncio.gather(*[c.post("/decide", json=x["event"]) for x in group])
                pairs = list(zip(group, rs))
                i += len(group)
            else:
                pairs = [(d, await c.post("/decide", json=d["event"]))]
                i += 1
            for exp, r in pairs:
                got = r.json()
                eb = {k: v for k, v in exp["body"].items() if k != "explanation"}
                gb = {k: v for k, v in got.items() if k != "explanation" and k in eb}
                good = r.status_code == exp["status"] and gb == eb
                ok &= good
                print(("OK  " if good else "FAIL"), exp["event"]["seq"], r.status_code, json.dumps(gb))
                if not good:
                    print("     expected", exp["status"], json.dumps(eb))
    print("ALL OK" if ok else "MISMATCHES")


if __name__ == "__main__":
    url = sys.argv[sys.argv.index("--url") + 1] if "--url" in sys.argv else None
    asyncio.run(main(sys.argv[1], "--seed" in sys.argv, url))
