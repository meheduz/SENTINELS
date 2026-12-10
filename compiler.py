"""Turns the desk's spoken English rules into compiled JSON rules using Gemini (free tier)."""
from __future__ import annotations

import asyncio
import hashlib
import json
import os
import time

import httpx

from engine import FEATURES, BUILTINS, EVENT_FIELDS, DECISIONS, REASONS

GEMINI_KEY = os.environ.get("GEMINI_API_KEY", "")
MODELS = [m.strip() for m in os.environ.get(
    "GEMINI_MODELS", "gemini-2.5-flash,gemini-2.5-flash-lite,gemini-2.0-flash").split(",") if m.strip()]
BUDGET_S = float(os.environ.get("COMPILE_BUDGET_S", "7.2"))

_cache: dict[str, dict] = {}

FEATURE_DOC = """
FEATURES (history of this night; "window W" = events whose ts is in [t-W, t]; "+cur" = current event also counts; "0 if none" unless "missing if none"):
f.agents_90m: distinct agent_id among MFS cash-outs of same account, 90 min, +cur
f.bills_20m: count bill payments same account, 20 min
f.card_30m / f.card_cnt_5m / f.card_count_10m / f.card_txn_15m: count card payments same card, 30/5/10/15 min
f.card_max_120m: largest amount of card payments same card, 120 min, +cur, missing if none
f.card_max_30m: largest amount card payments same card, 30 min, missing if none
f.cash_count_60m: count MFS cash-outs same CUSTOMER, 60 min
f.cash_max_45m: largest amount MFS cash-outs same account, 45 min, missing if none
f.cashouts_10m: count MFS cash-outs same account, 10 min
f.cp_senders_30m: distinct sending accounts among transfers to same payee account, 30 min, +cur
f.cust_amt_60m: sum of amount over transfers or logins of same customer, 60 min
f.dev_big_60m: count transfers or MFS cash-outs from same device with amount >= 10000, 60 min
f.dev_fail_30m: count failed logins on same device, 30 min
f.dev_people_60m: distinct customers among logins or transfers on same device, 60 min
f.devices_60m: distinct devices among logins of same customer, 60 min
f.failed_25m: count failed logins same customer, 25 min
f.failed_logins_{20,30,45,60}m: count failed logins same customer in N min (only these N)
f.last_memo: memo of latest earlier transfer of same account
f.last_out_memo: memo of latest earlier transfer or MFS cash-out of same account
f.last_reset_method: method of latest earlier password reset of same customer
f.mins_since_device_change / f.mins_since_fail (failed login) / f.mins_since_login (successful login) / f.mins_since_out (latest outgoing payment, same account) / f.mins_since_reset (password reset) / f.mins_since_sim_swap: whole minutes since latest earlier such event of the same customer (account for out)
f.new_device: new_device_id of latest earlier device change of same customer
f.out_cnt_60m: count outgoing payments (transfers, MFS cash-outs, card payments, bill payments) same account, 60 min
f.out_count_{10,15,20,25,30}m: same, N min (only these N)
f.out_new_sum_90m: sum amount of transfers of same account to never-paid-before payees (first_seen null), 90 min
f.out_sum_30m_inc: sum amount of outgoing payments same account, 30 min, +cur
f.out_sum_{15,30,60,90}m: sum amount of outgoing payments same account, N min (only these N)
f.payers_60m: distinct sending accounts among transfers to same payee, 60 min
f.senders_15m: distinct sending accounts among transfers to same payee, 15 min, +cur
f.senders_to_cp_60m: distinct sending accounts among transfers to same payee, 60 min, +cur
f.small_card_10m: count card payments same card with amount <= 100, 10 min
f.tr_max_60m: largest amount of transfers same account, 60 min, missing if none

BUILT-IN FACTS:
account.balance: what the customer could still spend just before this event (available balance)
txn.hour: Dhaka clock hour 0-23 of the event
txn.geo_is_home: boolean, event geo equals customer's home geo
txn.amount_pct_of_monthly_avg: amount as percent of average monthly outgoing
counterparty.is_new: boolean, payee never paid before (first_seen null)
counterparty.first_seen_days: days since customer first paid this payee
counterparty.confirmed_fraud: boolean, analysts confirmed this payee as fraudster
counterparty.mins_since_beneficiary_add: minutes since customer last added this payee as beneficiary

EVENT FIELDS: """ + ", ".join(sorted(EVENT_FIELDS)) + """
event.type values: LOGIN, DEVICE_CHANGE, SIM_SWAP, PASSWORD_RESET, BENEFICIARY_ADD, TRANSFER, MFS_CASHOUT (MFS cash-out), CARD_TXN (card payment), BILL_PAY (bill payment), SALARY_CREDIT, REMITTANCE_IN, ANALYST_VERDICT.
Enums: rail NPSB|BEFTN|RTGS|INTERNAL; segment STUDENT|SALARIED|BUSINESS|ELDERLY|EXPAT_FAMILY|GENERAL; age_band 18-25|26-35|36-45|46-59|60+; entry_mode ONLINE|POS; verdict FRAUD|LEGIT.
"""

SYSTEM = """You compile a bank risk desk's spoken English fraud rules into exact JSON. Output ONLY JSON.

Output: {"rules":[{"id":..., "when": condition, "then":{"decision":"APPROVE|HOLD|DECLINE","reason":"ACCOUNT_TAKEOVER|MULE_ACTIVITY|SOCIAL_ENGINEERING_SCAM|CARD_TESTING|DORMANT_REACTIVATION|NONE","freeze":bool}, "stop":bool}]}
condition = {"fact":keyword,"op":op,"value":v} | {"all":[...]} | {"any":[...]} | {"not":condition}
ops: eq, neq, gt, gte, lt, lte, in, not_in, contains_any, is_missing (value null).

Conventions (follow EXACTLY):
- "X or more"/"at least X" = gte; "X or less"/"no more than X" = lte; "more than X" = gt; "less than X" = lt.
- "is not equal to"/"is something other than" = neq. "it is not the case that ..." = not over that whole group. "is missing or null" = is_missing.
- "is one of" = in; "is none of" = not_in (lists keep every element, in order, even one element). "contains any of these, ignoring case" = contains_any.
- Quoted text values are copied exactly (case, spaces, Bangla). Plain-word enums map to the enum value ("sent by RTGS" -> event.rail eq "RTGS"; "elderly customers" -> event.customer.segment eq "ELDERLY"; "aged 60 or more" -> event.customer.age_band eq "60+").
- Types: booleans true/false; null is null. If the text names a different type ("the number 1", "the string \\"7000\\"") use that JSON type literally (1, "7000").
- Numbers exactly as written (integers).
- "both A and B" / "all of these" / "three things" = all; "either A or B" / "any one of these" = any. An empty list said as "never true"/"always true" -> empty in/all/any accordingly.
- "it's a transfer to a payee they have never paid before" is ONLY counterparty.is_new eq true (see example). Use event.type eq "..." only when the text states the event type as its own condition.
- Decision words: approve/hold/decline. Reason: "as an account takeover" etc; "with no fraud reason" = NONE. "freeze the account" -> freeze true, else false. "don't check any further rules" -> stop true; "keep checking the rest" -> stop false.
- Pick the ONE keyword whose definition fits (window minutes, key: same account vs same customer vs same card vs same device vs same payee, whether the current event counts, outgoing payments = the four kinds). If the text describes something with NO matching keyword (e.g. a risk score, or a window not listed), use the fact name "undefined.<short_name>" (it will read as missing). Never invent f.* names.
- Say nothing extra: include every stated condition, add nothing.

Reference example. Text: "If the customer's SIM was swapped 60 minutes ago or less, and it's a transfer to a payee they have never paid before, and on top of both of those either the amount is 50000 Taka or more or the account has already sent 1 or more outgoing payments (transfers, MFS cash-outs, card payments or bill payments) in the 10 minutes before this one, then decline it as an account takeover, freeze the account, and don't check any further rules."
Compiled: {"id":"R-ATO-02","when":{"all":[{"fact":"f.mins_since_sim_swap","op":"lte","value":60},{"fact":"counterparty.is_new","op":"eq","value":true},{"any":[{"fact":"event.amount","op":"gte","value":50000},{"fact":"f.out_count_10m","op":"gte","value":1}]}]},"then":{"decision":"DECLINE","reason":"ACCOUNT_TAKEOVER","freeze":true},"stop":true}
Text: "If the customer has failed to log in 2 or more times in the 45 minutes before this event, and their SIM was swapped 60 minutes ago or less, hold it for the analysts as an account takeover, and keep checking the rest."
Compiled: {"id":"R-ATO-03","when":{"all":[{"fact":"f.failed_logins_45m","op":"gte","value":2},{"fact":"f.mins_since_sim_swap","op":"lte","value":60}]},"then":{"decision":"HOLD","reason":"ACCOUNT_TAKEOVER","freeze":false},"stop":false}
""" + FEATURE_DOC

OPS = {"eq", "neq", "gt", "gte", "lt", "lte", "in", "not_in", "contains_any", "is_missing"}


def _valid_cond(c, depth=0):
    if not isinstance(c, dict) or depth > 8:
        return False
    if "all" in c:
        return isinstance(c["all"], list) and all(_valid_cond(x, depth + 1) for x in c["all"])
    if "any" in c:
        return isinstance(c["any"], list) and all(_valid_cond(x, depth + 1) for x in c["any"])
    if "not" in c:
        return _valid_cond(c["not"], depth + 1)
    return isinstance(c.get("fact"), str) and c.get("op") in OPS


def _check(out, rules):
    by_id = {}
    items = out.get("rules") if isinstance(out, dict) else None
    if not isinstance(items, list):
        raise ValueError("no rules list")
    for r in items:
        rid = r.get("id")
        then = r.get("then") or {}
        if then.get("decision") not in DECISIONS or then.get("reason") not in REASONS:
            raise ValueError(f"bad outcome {rid}")
        if not _valid_cond(r.get("when")):
            raise ValueError(f"bad condition {rid}")
        by_id[rid] = {"id": rid, "when": r["when"],
                      "then": {"decision": then["decision"], "reason": then["reason"],
                               "freeze": bool(then.get("freeze")) and then["decision"] == "DECLINE"},
                      "stop": bool(r.get("stop"))}
    for r in rules:
        if r["id"] not in by_id:
            raise ValueError(f"missing {r['id']}")
    return by_id


async def _call(client, model, prompt, timeout):
    url = f"https://generativelanguage.googleapis.com/v1beta/models/{model}:generateContent"
    gen = {"temperature": 0, "responseMimeType": "application/json"}
    if model.startswith("gemini-2.5"):
        gen["thinkingConfig"] = {"thinkingBudget": 0 if "flash" in model else 128}
    body = {"systemInstruction": {"parts": [{"text": SYSTEM}]},
            "contents": [{"role": "user", "parts": [{"text": prompt}]}],
            "generationConfig": gen}
    r = await client.post(url, params={"key": GEMINI_KEY}, json=body, timeout=timeout)
    if r.status_code != 200:
        raise RuntimeError(f"{model} HTTP {r.status_code}")
    data = r.json()
    txt = data["candidates"][0]["content"]["parts"][0]["text"]
    return json.loads(txt)


_inflight: dict[str, asyncio.Task] = {}


async def compile_rules(ruleset, deadline: float | None = None) -> dict:
    """Return {rule_id: compiled_rule}. Raises on failure.

    deadline: time.monotonic() value by which we must give up (counts from the request's
    arrival, so time spent waiting in the reorder buffer is included)."""
    rules = [r for r in ruleset.get("rules", []) if r.get("enabled", False)]
    if not rules:
        return {}
    todo, result = [], {}
    for r in rules:
        k = hashlib.sha256((r["id"] + "\x00" + r["text"]).encode()).hexdigest()
        if k in _cache:
            result[r["id"]] = _cache[k]
        else:
            todo.append((k, r))
    if not todo:
        return result
    if not GEMINI_KEY:
        raise RuntimeError("GEMINI_API_KEY not set")
    if deadline is None:
        deadline = time.monotonic() + BUDGET_S
    bkey = "|".join(sorted(k for k, _ in todo))
    task = _inflight.get(bkey)
    if task is None or task.done():
        task = asyncio.create_task(_compile_batch(todo, deadline))
        _inflight[bkey] = task
        task.add_done_callback(lambda _t, b=bkey: _inflight.pop(b, None) if _inflight.get(b) is _t else None)
    got = await asyncio.wait_for(asyncio.shield(task), timeout=max(0.1, deadline - time.monotonic() + 0.2))
    result.update(got)
    return result


async def _compile_batch(todo, deadline) -> dict:
    prompt = "Compile these rules:\n" + json.dumps(
        [{"id": r["id"], "text": r["text"]} for _, r in todo], ensure_ascii=False)
    last = None
    result = {}
    async with httpx.AsyncClient() as client:
        attempt = 0
        while time.monotonic() < deadline - 0.3:
            model = MODELS[attempt % len(MODELS)]
            attempt += 1
            try:
                out = await _call(client, model, prompt, max(0.5, deadline - time.monotonic() - 0.1))
                got = _check(out, [r for _, r in todo])
                for k, r in todo:
                    _cache[k] = got[r["id"]]
                    result[r["id"]] = got[r["id"]]
                return result
            except Exception as e:  # noqa: BLE001
                last = e
                # 429/5xx: move straight to the next model; brief pause only after a full cycle
                if attempt % len(MODELS) == 0:
                    await asyncio.sleep(0.3)
    raise RuntimeError(f"compile failed: {last}")


def seed_cache(rule_id, text, compiled):
    _cache[hashlib.sha256((rule_id + "\x00" + text).encode()).hexdigest()] = compiled
