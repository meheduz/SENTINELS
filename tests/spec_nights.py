"""Spec checks, one micro-night per area. Rules are hand-compiled and seeded (no API key needed).
Expected values are derived from the Problem Statement / Rule Language text, not from our code."""
import asyncio
import os
import sys

sys.path.insert(0, os.path.join(os.path.dirname(__file__), ".."))
import httpx  # noqa: E402

import compiler  # noqa: E402
from app import app  # noqa: E402

FAILS = 0


def check(name, got, want):
    global FAILS
    ok = got == want
    FAILS += not ok
    print("OK  " if ok else "FAIL", name, "" if ok else f"\n     got  {got}\n     want {want}")


def cust(cid, **kw):
    d = {"id": cid, "segment": "GENERAL", "age_band": "26-35", "account_age_days": 400,
         "last_active_days": 1, "avg_monthly_out": 20000, "home_geo": "Rajshahi"}
    d.update(kw)
    return d


class Night:
    def __init__(self, client, sid, accounts, rules, cap=5, default=("APPROVE", "NONE")):
        self.c, self.sid, self.seq = client, sid, 0
        self.accounts, self.rules, self.cap = accounts, rules, cap
        self.default = {"decision": default[0], "reason": default[1]}

    def ruleset(self, rules, ver="v"):
        out = []
        for i, (rid, compiled, *rest) in enumerate(rules):
            text = f"{self.sid}/{rid}/{ver}"
            compiler.seed_cache(rid, text, dict(compiled, id=rid))
            out.append({"id": rid, "priority": rest[0] if rest else 10 * (i + 1),
                        "enabled": rest[1] if len(rest) > 1 else True, "text": text})
        return {"version": ver, "default": self.default, "rules": out}

    async def send(self, typ, ts, **kw):
        self.seq += 1
        e = {"session_id": self.sid, "seq": self.seq, "type": typ,
             "ts": f"2026-12-10T{ts}:00+06:00", "received_at": f"2026-12-10T{ts}:00+06:00"}
        e.update(kw)
        r = await self.c.post("/decide", json=e)
        return r.json()

    async def start(self):
        return await self.send("SESSION_START", "22:00", config={
            "night_start": "2026-12-10T22:00:00+06:00", "night_end": "2026-12-11T04:00:00+06:00",
            "hold_capacity_per_hour": self.cap, "gap_timeout_ms": 300,
            "accounts": [{"account_id": a, "customer_id": "C" + a[1:], "balance": b}
                         for a, b in self.accounts.items()],
            "rules": self.ruleset(self.rules)})


def R(when, dec="HOLD", reason="NONE", stop=False, freeze=False):
    return {"when": when, "then": {"decision": dec, "reason": reason, "freeze": freeze}, "stop": stop}


def F(fact, op, value=None):
    return {"fact": fact, "op": op, "value": value}


def tr(n, ts, amt, cp="X-9", acct="A-1", cid="C-1", first_seen=None, rail="NPSB", memo=None, device="D-1"):
    kw = dict(customer=cust(cid), account_id=acct, amount=amt, rail=rail, device_id=device, geo="Dhaka",
              counterparty={"account_id": cp, "bank": "B", "name": "N", "first_seen": first_seen})
    if memo is not None:
        kw["memo"] = memo
    return n.send("TRANSFER", ts, **kw)


async def features(c):
    # rule reads several features; it never matches (gt huge), so we only look at facts
    big = 10 ** 12
    facts = ["f.out_count_10m", "f.out_sum_30m_inc", "f.senders_15m", "f.payers_60m",
             "f.mins_since_out", "f.tr_max_60m", "f.out_new_sum_90m", "f.last_memo",
             "f.card_max_120m", "f.agents_90m", "f.failed_logins_20m", "f.mins_since_sim_swap"]
    n = Night(c, "F", {"A-1": 10 ** 6, "A-2": 10 ** 6},
              [("R1", R({"any": [F(f, "gt", big) for f in facts]}))])
    await n.start()
    await tr(n, "22:00", 100, memo="first")                       # seq2
    await n.send("LOGIN", "22:05", customer=cust("C-1"), device_id="D-1", geo="Dhaka", success=False)
    await tr(n, "22:10", 300, cp="X-9", acct="A-2", cid="C-2", first_seen="2026-01-01")  # other sender
    await n.send("SIM_SWAP", "22:12", customer=cust("C-1"))
    r = await tr(n, "22:20", 500, cp="X-9")                       # t=22:20
    f = r["facts"]
    check("out_count_10m: 22:10 is A-2, 22:00 outside [22:10,22:20]", f["f.out_count_10m"], 0)
    check("out_sum_30m_inc counts current (100+500)", f["f.out_sum_30m_inc"], 600)
    check("senders_15m +cur: A-2 at 22:10 and A-1 now", f["f.senders_15m"], 2)
    check("payers_60m excludes current: A-1@22:00, A-2@22:10", f["f.payers_60m"], 2)
    check("mins_since_out", f["f.mins_since_out"], 20)
    check("tr_max_60m excludes current", f["f.tr_max_60m"], 100)
    check("out_new_sum_90m only first_seen null", f["f.out_new_sum_90m"], 100)
    check("last_memo", f["f.last_memo"], "first")
    check("card_max_120m missing on transfer (no card_id)", f["f.card_max_120m"], None)
    check("agents_90m: transfer has no agent key? key is account -> 0", f["f.agents_90m"], 0)
    check("failed_logins_20m: 22:05 is 15 min before", f["f.failed_logins_20m"], 1)
    check("mins_since_sim_swap", f["f.mins_since_sim_swap"], 8)
    r = await tr(n, "22:30", 1)                                    # window edge: 22:20 is exactly 10 min
    check("out_count_10m includes both ends", r["facts"]["f.out_count_10m"], 1)
    check("last_memo missing when latest transfer had no memo", r["facts"]["f.last_memo"], None)


async def facts_output(c):
    n = Night(c, "FO", {"A-1": 10 ** 6}, [
        ("R1", R({"all": [F("event.amount", "gt", 0), F("counterparty.first_seen_days", "gte", 0),
                          F("risk.score", "gt", 1)]})),
        ("R2", R(F("f.bills_20m", "gt", 0)), 20, False)])  # disabled
    await n.start()
    r = await tr(n, "22:01", 50)
    check("facts: null for missing, no event.*, no disabled, unknown omitted",
          r["facts"], {"counterparty.first_seen_days": None})
    r = await n.send("SALARY_CREDIT", "22:02", customer=cust("C-1"), account_id="A-1", amount=5, source="Co")
    check("money in: APPROVE NONE no rules", (r["decision"], r["reason_codes"], r["matched_rules"]),
          ("APPROVE", ["NONE"], []))
    r = await n.send("CARD_TXN", "22:03", customer=cust("C-1"), account_id="A-1", amount=7, card_id="K",
                     merchant={"id": "M", "category": "GROCERY", "country": "BD"}, entry_mode="POS")
    check("transfer-only built-in missing on card", r["facts"], {"counterparty.first_seen_days": None})


async def strict_types(c):
    n = Night(c, "TY", {"A-1": 10 ** 6}, [
        ("R1", R(F("counterparty.is_new", "eq", 1), "DECLINE")),
        ("R2", R({"not": F("event.memo", "neq", "x")}, "HOLD", "MULE_ACTIVITY")),
        ("R3", R(F("event.memo", "contains_any", ["ঋণ", "LOAN"]), "HOLD", "SOCIAL_ENGINEERING_SCAM")),
        ("R4", R(F("event.memo", "is_missing"), "APPROVE", "NONE"))])
    await n.start()
    r = await tr(n, "22:01", 10)
    check("is_new eq number 1 never matches; not(neq missing)=true; is_missing",
          (r["decision"], r["matched_rules"], r["reason_codes"]), ("HOLD", ["R2", "R4"], ["MULE_ACTIVITY"]))
    r = await tr(n, "22:02", 10, memo="Need loan fast")
    check("contains_any ignores case", r["matched_rules"], ["R3"])


async def hold_capacity(c):
    n = Night(c, "HC", {"A-1": 10 ** 6}, [("R1", R(F("event.amount", "gte", 1), "HOLD", "MULE_ACTIVITY"))], cap=2)
    await n.start()
    out = [await tr(n, ts, 10) for ts in ("22:10", "22:20", "22:59")]
    check("cap 2: third hold in 22h -> APPROVE HOLD_CAPACITY_EXCEEDED",
          [(o["decision"], o["reason_codes"], o["matched_rules"]) for o in out],
          [("HOLD", ["MULE_ACTIVITY"], ["R1"])] * 2 + [("APPROVE", ["HOLD_CAPACITY_EXCEEDED"], ["R1"])])
    await n.send("ANALYST_VERDICT", "23:00", ref_seq=2, verdict="LEGIT")
    o = await tr(n, "23:00", 10)
    check("new Dhaka hour refills capacity", o["decision"], "HOLD")
    check("balance: 2 held + 1 approved + 1 held", o["balance_after"], 10 ** 6 - 40)


async def verdicts_internal(c):
    n = Night(c, "VI", {"A-1": 1000, "A-2": 0}, [
        ("R1", R(F("event.amount", "gte", 100), "HOLD", "MULE_ACTIVITY")),
        ("R2", R(F("counterparty.confirmed_fraud", "eq", True), "DECLINE", "MULE_ACTIVITY", stop=True), 5)])
    await n.start()
    r = await tr(n, "22:01", 50, cp="A-2", rail="INTERNAL")               # seq2 approve
    check("approved INTERNAL debits sender", r["balance_after"], 950)
    r = await n.send("CARD_TXN", "22:02", customer=cust("C-2"), account_id="A-2", amount=50, card_id="K2",
                     merchant={"id": "M", "category": "G", "country": "BD"}, entry_mode="POS")
    check("approved INTERNAL credited receiver immediately", r["balance_after"], 0)
    await tr(n, "22:03", 200, cp="A-2", rail="INTERNAL")                  # seq4 hold
    await tr(n, "22:04", 300, cp="A-2", rail="INTERNAL")                  # seq5 hold
    await n.send("ANALYST_VERDICT", "22:05", ref_seq=4, verdict="LEGIT")  # A-2 +200
    await n.send("ANALYST_VERDICT", "22:06", ref_seq=5, verdict="FRAUD")  # A-1 +300, A-2 confirmed fraud
    await n.send("ANALYST_VERDICT", "22:07", ref_seq=5, verdict="LEGIT")  # already resolved: nothing
    r = await n.send("CARD_TXN", "22:08", customer=cust("C-2"), account_id="A-2", amount=200, card_id="K2",
                     merchant={"id": "M", "category": "G", "country": "BD"}, entry_mode="POS")
    check("LEGIT on held INTERNAL credits receiver; later verdict no effect", (r["decision"], r["balance_after"]),
          ("HOLD", 0))
    r = await tr(n, "22:09", 10, cp="A-2", rail="INTERNAL")
    check("FRAUD released + payee confirmed fraud", (r["decision"], r["matched_rules"], r["balance_after"],
                                                     r["facts"]["counterparty.confirmed_fraud"]),
          ("DECLINE", ["R2"], 750, True))
    await n.send("ANALYST_VERDICT", "22:10", ref_seq=2, verdict="FRAUD")  # approved transfer to X? -> payee A-2 anyway


async def freeze(c):
    n = Night(c, "FZ", {"A-1": 1000}, [
        ("R1", R(F("event.amount", "gte", 500), "DECLINE", "ACCOUNT_TAKEOVER", freeze=True)),
        ("R2", R(F("event.amount", "gte", 100), "HOLD", "MULE_ACTIVITY"))])
    await n.start()
    r = await tr(n, "22:01", 2000)
    check("insufficient funds before rules", (r["decision"], r["reason_codes"], r["matched_rules"], r["actions"]),
          ("DECLINE", ["INSUFFICIENT_FUNDS"], [], []))
    r = await tr(n, "22:02", 600)
    check("decline+freeze; reasons in order", (r["decision"], r["reason_codes"], r["matched_rules"], r["actions"]),
          ("DECLINE", ["ACCOUNT_TAKEOVER", "MULE_ACTIVITY"], ["R1", "R2"],
           [{"type": "FREEZE", "account_id": "A-1"}]))
    r = await n.send("REMITTANCE_IN", "22:03", customer=cust("C-1"), account_id="A-1", amount=5,
                     source_country="AE")
    check("money in still credited when frozen", (r["decision"], r["balance_after"]), ("APPROVE", 1005))
    r = await tr(n, "22:04", 2000)
    check("frozen beats insufficient funds", r["reason_codes"], ["ACCOUNT_FROZEN"])


async def errors(c):
    n = Night(c, "ER", {"A-1": 1000}, [])
    await n.start()
    base = {"session_id": "ER", "seq": 2, "type": "BILL_PAY", "ts": "2026-12-10T22:01:00+06:00",
            "received_at": "2026-12-10T22:01:00+06:00", "customer": cust("C-1"), "account_id": "A-1",
            "amount": 5, "biller_category": "GAS"}

    async def code(mut):
        e = dict(base)
        mut(e)
        r = await c.post("/decide", json=e)
        return r.status_code, r.json().get("error")
    check("array body -> MALFORMED_JSON", (await c.post("/decide", json=[1])).json(), {"error": "MALFORMED_JSON"})
    check("null field -> MISSING_FIELD", await code(lambda e: e.update(amount=None)), (400, "MISSING_FIELD"))
    check("float amount -> INVALID_FIELD", await code(lambda e: e.update(amount=5.5)), (400, "INVALID_FIELD"))
    check("bool amount -> INVALID_FIELD", await code(lambda e: e.update(amount=True)), (400, "INVALID_FIELD"))
    check("bad ts -> INVALID_FIELD", await code(lambda e: e.update(ts="2026-12-10 22:01")), (400, "INVALID_FIELD"))
    check("unknown type", await code(lambda e: e.update(type="FOO")), (400, "UNKNOWN_TYPE"))
    check("unknown rail", await code(lambda e: e.update(type="TRANSFER", rail="SWIFT", device_id="D", geo="G",
                                                        counterparty={"account_id": "X", "bank": "b", "name": "n",
                                                                      "first_seen": None})), (400, "INVALID_FIELD"))
    check("INTERNAL to unknown A-", await code(lambda e: e.update(type="TRANSFER", rail="INTERNAL", device_id="D",
                                                                  geo="G", counterparty={"account_id": "A-77",
                                                                  "bank": "b", "name": "n", "first_seen": None})),
          (400, "UNKNOWN_ACCOUNT"))
    check("first_seen key absent -> MISSING_FIELD", await code(lambda e: e.update(
        type="TRANSFER", rail="NPSB", device_id="D", geo="G", counterparty={"account_id": "X", "bank": "b",
                                                                          "name": "n"})), (400, "MISSING_FIELD"))
    check("memo null allowed", (await c.post("/decide", json=dict(base, type="MFS_CASHOUT", agent_id="G",
                                                                    geo="G", memo=None))).status_code, 200)


async def main():
    async with httpx.AsyncClient(transport=httpx.ASGITransport(app=app), base_url="http://t") as c:
        for t in (features, facts_output, strict_types, hold_capacity, verdicts_internal, freeze, errors):
            print(f"--- {t.__name__}")
            await t(c)
    print("ALL OK" if not FAILS else f"{FAILS} FAILED")


asyncio.run(main())
