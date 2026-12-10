"""Live Gemini check: each text (Rule Language §1.7 conventions, new wording) must compile exactly.
Needs GEMINI_API_KEY. Calls the Go binary (`go build -o nightwatch .`) in compile mode.
Usage: python tests/compile_phrasings.py [--night0 ../problem_set/Night_Watch_Night_0.json]"""
import asyncio
import json
import os
import sys
import time

sys.path.insert(0, os.path.join(os.path.dirname(__file__), ".."))
sys.path.insert(0, os.path.dirname(__file__))
import subprocess  # noqa: E402

BIN = os.environ.get("NW_BIN", os.path.join(os.path.dirname(__file__), "..", "nightwatch"))


def F(f, op, v=None):
    return {"fact": f, "op": op, "value": v}


def T(dec, reason, freeze=False):
    return {"decision": dec, "reason": reason, "freeze": freeze}


CASES = [
    ("P1", "Hold it for the analysts as mule activity, and keep checking the rest, when the number of different "
           "accounts that sent transfers to this same payee account in the 15 minutes before this one, counting "
           "this transfer too, is 3 or more.",
     F("f.senders_15m", "gte", 3), T("HOLD", "MULE_ACTIVITY"), False),
    ("P2", "If it is not the case that both the payment was made in the customer's home area and the customer "
           "has paid this payee before, decline it with no fraud reason and don't check any further rules.",
     {"not": {"all": [F("txn.geo_is_home", "eq", True), F("counterparty.is_new", "eq", False)]}},
     T("DECLINE", "NONE"), True),
    ("P3", "When the memo of the transfer is missing or null and the transfer is sent by RTGS, approve it with no "
           "fraud reason and keep checking the rest.",
     {"all": [F("event.memo", "is_missing"), F("event.rail", "eq", "RTGS")]}, T("APPROVE", "NONE"), False),
    ("P4", "Decline it as a social engineering scam and freeze the account, and don't check any further rules, if "
           "the memo contains any of these, ignoring case: \"lottery\", \"prize\", \"পুরস্কার\".",
     F("event.memo", "contains_any", ["lottery", "prize", "পুরস্কার"]),
     T("DECLINE", "SOCIAL_ENGINEERING_SCAM", True), True),
    ("P5", "If the customer is an elderly customer aged 60 or more and the payee's bank is one of \"Eastern Bank\", "
           "\"City Bank\", hold it for the analysts as a social engineering scam and keep checking the rest.",
     {"all": [F("event.customer.segment", "eq", "ELDERLY"), F("event.customer.age_band", "eq", "60+"),
              F("event.counterparty.bank", "in", ["Eastern Bank", "City Bank"])]},
     T("HOLD", "SOCIAL_ENGINEERING_SCAM"), False),
    ("P6", "If the merchant's country is none of these: \"BD\", and the card was used online, hold it for the "
           "analysts as card testing, and keep checking the rest.",
     {"all": [F("event.merchant.country", "not_in", ["BD"]), F("event.entry_mode", "eq", "ONLINE")]},
     T("HOLD", "CARD_TESTING"), False),
    ("P7", "Decline it as card testing and keep checking the rest when there were at least 3 card payments with "
           "the same card for 100 Taka or less in the 10 minutes before this one.",
     F("f.small_card_10m", "gte", 3), T("DECLINE", "CARD_TESTING"), False),
    ("P8", "If whether the payee is new equals the number 1, decline it as mule activity and don't check any "
           "further rules.",
     F("counterparty.is_new", "eq", 1), T("DECLINE", "MULE_ACTIVITY"), True),
    ("P9", "If the customer's fraud risk score is more than 80, decline it as an account takeover and keep "
           "checking the rest.",
     None, T("DECLINE", "ACCOUNT_TAKEOVER"), False),   # undefined fact -> any name outside the table
    ("P10", None, None, None, None),  # filled in below
    ("P11", "Approve it with no fraud reason and don't check any further rules when the amount in Taka is "
            "something other than the string \"7000\".",
     F("event.amount", "neq", "7000"), T("APPROVE", "NONE"), True),
    ("P12", "If any one of these holds: the total of outgoing payments (transfers, MFS cash-outs, card payments or "
            "bill payments) from the same account in the 30 minutes before this one, counting this payment too, "
            "is more than 100000 Taka; or the number of different MFS agents among cash-outs from this account in "
            "the 90 minutes before this one, counting this one too, is 3 or more; or the number of different "
            "devices the customer logged in from in the 60 minutes before this one is 2 or more, then hold it "
            "for the analysts as an account takeover and keep checking the rest.",
     {"any": [F("f.out_sum_30m_inc", "gt", 100000), F("f.agents_90m", "gte", 3), F("f.devices_60m", "gte", 2)]},
     T("HOLD", "ACCOUNT_TAKEOVER"), False),
    ("P13", "If the payee is one of an empty list of values, which is never true, decline it as mule activity "
            "and keep checking the rest.",
     F("event.counterparty.account_id", "in", []), T("DECLINE", "MULE_ACTIVITY"), False),
]
CASES[9] = ("P10", "Hold it for the analysts as a dormant reactivation, and keep checking the rest, if both the "
                   "customer was last active 180 days or more before tonight, and either the amount is 300 percent "
                   "or more of their average monthly outgoing amount or the method of the customer's latest "
                   "earlier password reset is \"CALL_CENTER\".",
            {"all": [F("event.customer.last_active_days", "gte", 180),
                     {"any": [F("txn.amount_pct_of_monthly_avg", "gte", 300),
                              F("f.last_reset_method", "eq", "CALL_CENTER")]}]},
            T("HOLD", "DORMANT_REACTIVATION"), False)


def undefined_ok(cond):
    """P9: fact must be outside the keyword table (reads as missing), op gt, value 80."""
    f = cond.get("fact") if isinstance(cond, dict) else None
    known = isinstance(f, str) and (f.startswith(("f.", "event.", "txn.", "account.", "counterparty.")))
    return (isinstance(cond, dict) and cond.get("op") == "gt" and cond.get("value") == 80
            and not known)


async def main():
    if not os.environ.get("GEMINI_API_KEY"):
        sys.exit("GEMINI_API_KEY not set")
    cases = list(CASES)
    if "--night0" in sys.argv:
        night = json.load(open(sys.argv[sys.argv.index("--night0") + 1]))
        from replay_night0 import R02, R03  # hand-compiled P-03 rules
        SEED = {"R-ATO-02": R02, "R-ATO-03": R03}
        for d in night["deliveries"]:
            e = d["event"]
            rs = e.get("rules") or e.get("config", {}).get("rules")
            for r in (rs or {}).get("rules", []):
                s = SEED[r["id"]]
                cases.append((f"N0-{e['seq']}-{r['id']}", r["text"], s["when"], s["then"], s["stop"]))
    fails = 0
    for i, (rid, text, when, then, stop) in enumerate(cases):
        t0 = time.monotonic()
        try:
            rs = {"version": "t", "default": {"decision": "APPROVE", "reason": "NONE"},
                  "rules": [{"id": rid, "enabled": True, "priority": 1, "text": text}]}
            p = subprocess.run([BIN, "compile"], input=json.dumps(rs, ensure_ascii=False), capture_output=True,
                               text=True, timeout=20)
            res = json.loads(p.stdout)
            if "error" in res:
                raise RuntimeError(res["error"])
            got = res["rules"][rid]
        except Exception as e:  # noqa: BLE001
            print(f"FAIL {rid} compile error: {e}")
            fails += 1
            continue
        dt = time.monotonic() - t0
        ok_when = undefined_ok(got["when"]) if when is None else got["when"] == when
        ok = ok_when and got["then"] == then and got["stop"] == stop
        fails += not ok
        print(f"{'OK  ' if ok else 'FAIL'} {rid} {dt:.1f}s" + ("" if ok else
              f"\n   got  {json.dumps(got, ensure_ascii=False)}\n   want when={json.dumps(when, ensure_ascii=False)}"
              f" then={then} stop={stop}"))
        if dt > 7.9:
            print("   WARNING over 8 s")
    print("ALL OK" if not fails else f"{fails} FAILED")


asyncio.run(main())
