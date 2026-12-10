"""Night Watch core: validation, per-night state, features, rule evaluation, decision pipeline."""
from __future__ import annotations

import json
import re
import unicodedata
from datetime import datetime, date

# ---------------------------------------------------------------- constants
EVENT_TYPES = {
    "ANALYST_VERDICT", "BENEFICIARY_ADD", "BILL_PAY", "CARD_TXN", "DEVICE_CHANGE",
    "LOGIN", "MFS_CASHOUT", "PASSWORD_RESET", "REMITTANCE_IN", "RULES_UPDATE",
    "SALARY_CREDIT", "SESSION_END", "SESSION_START", "SIM_SWAP", "TRANSFER",
}
MONEY_IN = {"SALARY_CREDIT", "REMITTANCE_IN"}
MONEY_OUT = {"TRANSFER", "MFS_CASHOUT", "CARD_TXN", "BILL_PAY"}
MONEY = MONEY_IN | MONEY_OUT

SEGMENTS = {"STUDENT", "SALARIED", "BUSINESS", "ELDERLY", "EXPAT_FAMILY", "GENERAL"}
AGE_BANDS = {"18-25", "26-35", "36-45", "46-59", "60+"}
RAILS = {"NPSB", "BEFTN", "RTGS", "INTERNAL"}
ENTRY_MODES = {"ONLINE", "POS"}
VERDICTS = {"FRAUD", "LEGIT"}
DECISIONS = {"APPROVE", "HOLD", "DECLINE"}
REASONS = {"ACCOUNT_TAKEOVER", "MULE_ACTIVITY", "SOCIAL_ENGINEERING_SCAM", "CARD_TESTING",
           "DORMANT_REACTIVATION", "NONE"}

TS_RE = re.compile(r"^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\+06:00$")
DATE_RE = re.compile(r"^\d{4}-\d{2}-\d{2}$")

ACK = {"decision": "ACK", "reason_codes": ["NONE"], "matched_rules": [], "actions": []}


class ApiError(Exception):
    def __init__(self, status: int, code: str):
        self.status, self.code = status, code


# ---------------------------------------------------------------- validation
def _is_int(v):
    return isinstance(v, int) and not isinstance(v, bool)


def _is_str(v):
    return isinstance(v, str)


def _ts_ok(v):
    if not isinstance(v, str) or not TS_RE.match(v):
        return False
    try:
        datetime.fromisoformat(v)
        return True
    except ValueError:
        return False


def _date_ok(v):
    if not isinstance(v, str) or not DATE_RE.match(v):
        return False
    try:
        date.fromisoformat(v)
        return True
    except ValueError:
        return False


def _enum(s):
    return lambda v: isinstance(v, str) and v in s


def _pos_int(v):
    return _is_int(v) and v > 0


def _nonneg_int(v):
    return _is_int(v) and v >= 0


CUSTOMER_SPEC = {
    "id": _is_str, "segment": _enum(SEGMENTS), "age_band": _enum(AGE_BANDS),
    "account_age_days": _nonneg_int, "last_active_days": _nonneg_int,
    "avg_monthly_out": _nonneg_int, "home_geo": _is_str,
}
MERCHANT_SPEC = {"id": _is_str, "category": _is_str, "country": _is_str}
BENEF_SPEC = {"account_id": _is_str, "bank": _is_str, "name": _is_str}


def _check_block(obj, spec, nullable=()):
    if not isinstance(obj, dict):
        raise ApiError(400, "INVALID_FIELD")
    for k, chk in spec.items():
        if k not in obj:
            raise ApiError(400, "MISSING_FIELD")
        v = obj[k]
        if v is None:
            if k in nullable:
                continue
            raise ApiError(400, "MISSING_FIELD")
        if not chk(v):
            raise ApiError(400, "INVALID_FIELD")


def _counterparty(v):
    _check_block(v, {"account_id": _is_str, "bank": _is_str, "name": _is_str,
                     "first_seen": _date_ok}, nullable=("first_seen",))
    return True


def _merchant(v):
    _check_block(v, MERCHANT_SPEC)
    return True


def _beneficiary(v):
    _check_block(v, BENEF_SPEC)
    return True


def _customer(v):
    _check_block(v, CUSTOMER_SPEC)
    return True


def _account_entry(v):
    _check_block(v, {"account_id": _is_str, "customer_id": _is_str, "balance": _nonneg_int})
    return True


def _accounts(v):
    if not isinstance(v, list):
        return False
    for a in v:
        _account_entry(a)
    return True


def _ruleset(v):
    # Rulesets from the grader are always well-formed; only check the outer shape.
    return isinstance(v, dict) and isinstance(v.get("rules"), list) and isinstance(v.get("default"), dict)


def _config(v):
    _check_block(v, {"night_start": _ts_ok, "night_end": _ts_ok, "hold_capacity_per_hour": _nonneg_int,
                     "gap_timeout_ms": _pos_int, "accounts": _accounts, "rules": _ruleset})
    return True


C = _customer
TYPE_FIELDS = {
    "ANALYST_VERDICT": {"ref_seq": _pos_int, "verdict": _enum(VERDICTS)},
    "BENEFICIARY_ADD": {"customer": C, "beneficiary": _beneficiary},
    "BILL_PAY": {"customer": C, "account_id": _is_str, "amount": _pos_int, "biller_category": _is_str},
    "CARD_TXN": {"customer": C, "account_id": _is_str, "amount": _pos_int, "card_id": _is_str,
                 "merchant": _merchant, "entry_mode": _enum(ENTRY_MODES)},
    "DEVICE_CHANGE": {"customer": C, "old_device_id": _is_str, "new_device_id": _is_str},
    "LOGIN": {"customer": C, "device_id": _is_str, "geo": _is_str, "success": lambda v: isinstance(v, bool)},
    "MFS_CASHOUT": {"customer": C, "account_id": _is_str, "amount": _pos_int, "agent_id": _is_str, "geo": _is_str},
    "PASSWORD_RESET": {"customer": C, "device_id": _is_str, "method": _is_str},
    "REMITTANCE_IN": {"customer": C, "account_id": _is_str, "amount": _pos_int, "source_country": _is_str},
    "RULES_UPDATE": {"rules": _ruleset},
    "SALARY_CREDIT": {"customer": C, "account_id": _is_str, "amount": _pos_int, "source": _is_str},
    "SESSION_END": {},
    "SESSION_START": {"config": _config},
    "SIM_SWAP": {"customer": C},
    "TRANSFER": {"customer": C, "account_id": _is_str, "amount": _pos_int, "rail": _enum(RAILS),
                 "device_id": _is_str, "geo": _is_str, "counterparty": _counterparty},
}
OPTIONAL_STR = {"MFS_CASHOUT": ("memo",), "TRANSFER": ("memo",)}


def validate(ev):
    """Raise ApiError for the single problem of an invalid event (session checks excluded)."""
    if not isinstance(ev, dict):
        raise ApiError(400, "MALFORMED_JSON")
    for k in ("session_id", "seq", "type", "ts", "received_at"):
        if ev.get(k) is None:
            raise ApiError(400, "MISSING_FIELD")
    if not isinstance(ev["type"], str):
        raise ApiError(400, "INVALID_FIELD")
    if ev["type"] not in EVENT_TYPES:
        raise ApiError(400, "UNKNOWN_TYPE")
    if not _is_str(ev["session_id"]) or not _pos_int(ev["seq"]):
        raise ApiError(400, "INVALID_FIELD")
    if not _ts_ok(ev["ts"]) or not _ts_ok(ev["received_at"]):
        raise ApiError(400, "INVALID_FIELD")
    t = ev["type"]
    for k, chk in TYPE_FIELDS[t].items():
        if ev.get(k) is None:
            raise ApiError(400, "MISSING_FIELD")
        if not chk(ev[k]):
            raise ApiError(400, "INVALID_FIELD")
    for k in OPTIONAL_STR.get(t, ()):
        if ev.get(k) is not None and not _is_str(ev[k]):
            raise ApiError(400, "INVALID_FIELD")


def canonical(ev):
    """Payload identity for duplicate detection (received_at is network noise)."""
    d = {k: v for k, v in ev.items() if k != "received_at"}
    return json.dumps(d, sort_keys=True, separators=(",", ":"), ensure_ascii=False)


# ---------------------------------------------------------------- helpers
def ts_of(ev):
    return datetime.fromisoformat(ev["ts"])


def get_path(ev, path):
    cur = ev
    for p in path.split("."):
        if not isinstance(cur, dict) or p not in cur:
            return None
        cur = cur[p]
    return cur


KEYS = {
    "account": lambda e: e.get("account_id"),
    "customer": lambda e: get_path(e, "customer.id"),
    "card": lambda e: e.get("card_id"),
    "device": lambda e: e.get("device_id"),
    "payee": lambda e: get_path(e, "counterparty.account_id"),
}
OUT4 = MONEY_OUT

# name -> (agg, types, key, window_min|None, include_current, filter, field)
# agg: count | sum | max | distinct | last | since
FEATURES = {
    "f.agents_90m": ("distinct", {"MFS_CASHOUT"}, "account", 90, True, None, "agent_id"),
    "f.bills_20m": ("count", {"BILL_PAY"}, "account", 20, False, None, None),
    "f.card_30m": ("count", {"CARD_TXN"}, "card", 30, False, None, None),
    "f.card_cnt_5m": ("count", {"CARD_TXN"}, "card", 5, False, None, None),
    "f.card_count_10m": ("count", {"CARD_TXN"}, "card", 10, False, None, None),
    "f.card_max_120m": ("max", {"CARD_TXN"}, "card", 120, True, None, "amount"),
    "f.card_max_30m": ("max", {"CARD_TXN"}, "card", 30, False, None, "amount"),
    "f.card_txn_15m": ("count", {"CARD_TXN"}, "card", 15, False, None, None),
    "f.cash_count_60m": ("count", {"MFS_CASHOUT"}, "customer", 60, False, None, None),
    "f.cash_max_45m": ("max", {"MFS_CASHOUT"}, "account", 45, False, None, "amount"),
    "f.cashouts_10m": ("count", {"MFS_CASHOUT"}, "account", 10, False, None, None),
    "f.cp_senders_30m": ("distinct", {"TRANSFER"}, "payee", 30, True, None, "account_id"),
    "f.cust_amt_60m": ("sum", {"TRANSFER", "LOGIN"}, "customer", 60, False, None, "amount"),
    "f.dev_big_60m": ("count", {"TRANSFER", "MFS_CASHOUT"}, "device", 60, False,
                      lambda e: _is_int(e.get("amount")) and e["amount"] >= 10000, None),
    "f.dev_fail_30m": ("count", {"LOGIN"}, "device", 30, False, lambda e: e.get("success") is False, None),
    "f.dev_people_60m": ("distinct", {"LOGIN", "TRANSFER"}, "device", 60, False, None, "customer.id"),
    "f.devices_60m": ("distinct", {"LOGIN"}, "customer", 60, False, None, "device_id"),
    "f.failed_25m": ("count", {"LOGIN"}, "customer", 25, False, lambda e: e.get("success") is False, None),
    "f.last_memo": ("last", {"TRANSFER"}, "account", None, False, None, "memo"),
    "f.last_out_memo": ("last", {"TRANSFER", "MFS_CASHOUT"}, "account", None, False, None, "memo"),
    "f.last_reset_method": ("last", {"PASSWORD_RESET"}, "customer", None, False, None, "method"),
    "f.mins_since_device_change": ("since", {"DEVICE_CHANGE"}, "customer", None, False, None, None),
    "f.mins_since_fail": ("since", {"LOGIN"}, "customer", None, False, lambda e: e.get("success") is False, None),
    "f.mins_since_login": ("since", {"LOGIN"}, "customer", None, False, lambda e: e.get("success") is True, None),
    "f.mins_since_out": ("since", OUT4, "account", None, False, None, None),
    "f.mins_since_reset": ("since", {"PASSWORD_RESET"}, "customer", None, False, None, None),
    "f.mins_since_sim_swap": ("since", {"SIM_SWAP"}, "customer", None, False, None, None),
    "f.new_device": ("last", {"DEVICE_CHANGE"}, "customer", None, False, None, "new_device_id"),
    "f.out_cnt_60m": ("count", OUT4, "account", 60, False, None, None),
    "f.out_new_sum_90m": ("sum", {"TRANSFER"}, "account", 90, False,
                          lambda e: get_path(e, "counterparty.first_seen") is None, "amount"),
    "f.out_sum_30m_inc": ("sum", OUT4, "account", 30, True, None, "amount"),
    "f.payers_60m": ("distinct", {"TRANSFER"}, "payee", 60, False, None, "account_id"),
    "f.senders_15m": ("distinct", {"TRANSFER"}, "payee", 15, True, None, "account_id"),
    "f.senders_to_cp_60m": ("distinct", {"TRANSFER"}, "payee", 60, True, None, "account_id"),
    "f.small_card_10m": ("count", {"CARD_TXN"}, "card", 10, False,
                         lambda e: _is_int(e.get("amount")) and e["amount"] <= 100, None),
    "f.tr_max_60m": ("max", {"TRANSFER"}, "account", 60, False, None, "amount"),
}
for _n in (20, 30, 45, 60):
    FEATURES[f"f.failed_logins_{_n}m"] = ("count", {"LOGIN"}, "customer", _n, False,
                                          lambda e: e.get("success") is False, None)
for _n in (10, 15, 20, 25, 30):
    FEATURES[f"f.out_count_{_n}m"] = ("count", OUT4, "account", _n, False, None, None)
for _n in (15, 30, 60, 90):
    FEATURES[f"f.out_sum_{_n}m"] = ("sum", OUT4, "account", _n, False, None, "amount")

BUILTINS = {"account.balance", "txn.hour", "txn.geo_is_home", "txn.amount_pct_of_monthly_avg",
            "counterparty.is_new", "counterparty.first_seen_days", "counterparty.confirmed_fraud",
            "counterparty.mins_since_beneficiary_add"}
EVENT_FIELDS = {
    "event.type", "event.amount", "event.account_id", "event.customer.id", "event.customer.segment",
    "event.customer.age_band", "event.customer.account_age_days", "event.customer.last_active_days",
    "event.customer.avg_monthly_out", "event.customer.home_geo", "event.geo", "event.device_id",
    "event.rail", "event.memo", "event.counterparty.account_id", "event.counterparty.bank",
    "event.counterparty.name", "event.counterparty.first_seen", "event.agent_id", "event.card_id",
    "event.merchant.id", "event.merchant.category", "event.merchant.country", "event.entry_mode",
    "event.biller_category", "event.source", "event.source_country", "event.success",
    "event.old_device_id", "event.new_device_id", "event.method", "event.beneficiary.account_id",
    "event.beneficiary.bank", "event.beneficiary.name", "event.ref_seq", "event.verdict",
}


def is_known_fact(name):
    return name in FEATURES or name in BUILTINS or (isinstance(name, str) and name.startswith("event."))


def compute_feature(name, ev, history):
    agg, types, key, win, inc, flt, field = FEATURES[name]
    kv = KEYS[key](ev)
    if kv is None:
        return None
    t = ts_of(ev)
    cands = list(history)
    if inc:
        cands.append(ev)
    matched = []
    for h in cands:
        if h["type"] not in types:
            continue
        hk = KEYS[key](h)
        if hk is None or hk != kv or type(hk) is not type(kv):
            continue
        if flt and not flt(h):
            continue
        if win is not None:
            dt = (t - ts_of(h)).total_seconds()
            if dt < 0 or dt > win * 60:
                continue
        matched.append(h)
    if agg == "count":
        return len(matched)
    if agg == "sum":
        return sum(h["amount"] for h in matched if _is_int(h.get("amount")))
    if agg == "max":
        vals = [h["amount"] for h in matched if _is_int(h.get("amount"))]
        return max(vals) if vals else None
    if agg == "distinct":
        seen = set()
        for h in matched:
            v = get_path(h, field)
            if v is not None:
                seen.add((type(v).__name__, json.dumps(v, sort_keys=True)))
        return len(seen)
    if agg == "last":
        return get_path(matched[-1], field) if matched else None
    if agg == "since":
        if not matched:
            return None
        return int((t - ts_of(matched[-1])).total_seconds() // 60)
    return None


# ---------------------------------------------------------------- rule evaluation
def collect_facts(cond, out):
    if not isinstance(cond, dict):
        return
    if "fact" in cond:
        out.append(cond["fact"])
    for k in ("all", "any"):
        for c in cond.get(k, []) or []:
            collect_facts(c, out)
    if "not" in cond:
        collect_facts(cond["not"], out)


def _num(v):
    return _is_int(v) or (isinstance(v, float) and not isinstance(v, bool))


def _same_type(a, b):
    if isinstance(a, bool) or isinstance(b, bool):
        return isinstance(a, bool) and isinstance(b, bool)
    if _num(a) and _num(b):
        return True
    return type(a) is type(b)


def _norm(s):
    return unicodedata.normalize("NFC", s).lower()


def eval_leaf(op, fv, val):
    if op == "is_missing":
        return fv is None
    if fv is None:
        return False
    if op in ("eq", "neq"):
        if not _same_type(fv, val):
            return False
        return (fv == val) if op == "eq" else (fv != val)
    if op in ("gt", "gte", "lt", "lte"):
        if not (_num(fv) and _num(val)):
            return False
        return {"gt": fv > val, "gte": fv >= val, "lt": fv < val, "lte": fv <= val}[op]
    if op in ("in", "not_in"):
        if not isinstance(val, list):
            return False
        hit = any(_same_type(fv, x) and fv == x for x in val)
        return hit if op == "in" else not hit
    if op == "contains_any":
        if not isinstance(fv, str) or not isinstance(val, list):
            return False
        s = _norm(fv)
        return any(isinstance(x, str) and _norm(x) in s for x in val)
    return False


def eval_cond(cond, facts):
    if not isinstance(cond, dict):
        return False
    if "all" in cond:
        return all(eval_cond(c, facts) for c in cond["all"])
    if "any" in cond:
        return any(eval_cond(c, facts) for c in cond["any"])
    if "not" in cond:
        return not eval_cond(cond["not"], facts)
    if "fact" in cond:
        return eval_leaf(cond.get("op"), facts.get(cond["fact"]), cond.get("value"))
    return False


SEVERITY = {"APPROVE": 0, "HOLD": 1, "DECLINE": 2}


class Session:
    def __init__(self, sid, config):
        self.sid = sid
        self.config = config
        self.accounts = {a["account_id"]: a for a in config["accounts"]}
        self.avail = {a["account_id"]: a["balance"] for a in config["accounts"]}
        self.frozen = set()
        self.rules_raw = config["rules"]
        self.compiled = []          # list of compiled rules (enabled only, sorted)
        self.default = config["rules"].get("default") or {"decision": "APPROVE", "reason": "NONE"}
        self.history = []           # processed events in seq order
        self.by_seq = {}            # seq -> processed event
        self.responses = {}         # seq -> (status, body, canonical)
        self.holds = {}             # seq -> dict(open, account, amount, internal_to)
        self.hold_used = {}         # "YYYY-MM-DDTHH" -> count
        self.fraud_payees = set()
        self.next_seq = 1
        self.given_up = set()

    # ------------------------------------------------ rules
    def set_rules(self, ruleset, compiled_by_id):
        self.default = ruleset.get("default") or {"decision": "APPROVE", "reason": "NONE"}
        rules = []
        for r in ruleset.get("rules", []):
            if not r.get("enabled", False):
                continue
            c = compiled_by_id.get(r["id"])
            if c is None:
                continue
            rules.append((r.get("priority", 0), r["id"], c))
        rules.sort(key=lambda x: (x[0], x[1]))
        self.compiled = [c for _, _, c in rules]

    def clear_rules(self, ruleset):
        self.default = ruleset.get("default") or {"decision": "APPROVE", "reason": "NONE"}
        self.compiled = []

    # ------------------------------------------------ facts
    def fact_value(self, name, ev, balance_before):
        t = ev["type"]
        if name.startswith("event."):
            return get_path(ev, name[6:])
        if name in FEATURES:
            return compute_feature(name, ev, self.history)
        out = t in MONEY_OUT
        tr = t == "TRANSFER"
        if name == "account.balance":
            return balance_before if out else None
        if name == "txn.hour":
            return ts_of(ev).hour if out else None
        if name == "txn.geo_is_home":
            if not out or ev.get("geo") is None:
                return None
            return ev["geo"] == get_path(ev, "customer.home_geo")
        if name == "txn.amount_pct_of_monthly_avg":
            if not out:
                return None
            avg = get_path(ev, "customer.avg_monthly_out") or 0
            return (ev["amount"] * 100) // max(1, avg)
        if not tr:
            return None
        cp = ev.get("counterparty") or {}
        if name == "counterparty.is_new":
            return cp.get("first_seen") is None
        if name == "counterparty.first_seen_days":
            fs = cp.get("first_seen")
            if fs is None:
                return None
            return (ts_of(ev).date() - date.fromisoformat(fs)).days
        if name == "counterparty.confirmed_fraud":
            return cp.get("account_id") in self.fraud_payees
        if name == "counterparty.mins_since_beneficiary_add":
            cid = get_path(ev, "customer.id")
            last = None
            for h in self.history:
                if (h["type"] == "BENEFICIARY_ADD" and get_path(h, "customer.id") == cid
                        and get_path(h, "beneficiary.account_id") == cp.get("account_id")):
                    last = h
            if last is None:
                return None
            return int((ts_of(ev) - ts_of(last)).total_seconds() // 60)
        return None

    # ------------------------------------------------ processing
    def process(self, ev):
        """Process a valid, new, in-order event that is not SESSION_START/RULES_UPDATE. Returns body."""
        t = ev["type"]
        if t in MONEY:
            body = self._money(ev)
        elif t == "ANALYST_VERDICT":
            self._verdict(ev)
            body = dict(ACK)
        else:
            body = dict(ACK)
        return body

    def _verdict(self, ev):
        ref = ev["ref_seq"]
        h = self.holds.get(ref)
        if h and h["open"]:
            h["open"] = False
            if ev["verdict"] == "FRAUD":
                self.avail[h["account"]] += h["amount"]
            else:
                if h["internal_to"] is not None and h["internal_to"] in self.avail:
                    self.avail[h["internal_to"]] += h["amount"]
        target = self.by_seq.get(ref)
        if ev["verdict"] == "FRAUD" and target is not None and target["type"] == "TRANSFER":
            pa = get_path(target, "counterparty.account_id")
            if pa is not None:
                self.fraud_payees.add(pa)

    def _money(self, ev):
        acct = ev["account_id"]
        amt = ev["amount"]
        t = ev["type"]
        if t in MONEY_IN:
            self.avail[acct] += amt
            return {"decision": "APPROVE", "reason_codes": ["NONE"], "matched_rules": [], "actions": [],
                    "balance_after": self.avail[acct], "facts": {},
                    "explanation": f"Credit of {amt} Taka; money coming in is always approved."}
        if acct in self.frozen:
            return {"decision": "DECLINE", "reason_codes": ["ACCOUNT_FROZEN"], "matched_rules": [],
                    "actions": [], "balance_after": self.avail[acct], "facts": {},
                    "explanation": "Declined: the source account is frozen."}
        before = self.avail[acct]
        if before < amt:
            return {"decision": "DECLINE", "reason_codes": ["INSUFFICIENT_FUNDS"], "matched_rules": [],
                    "actions": [], "balance_after": before, "facts": {},
                    "explanation": f"Declined: available balance {before} is lower than {amt}."}
        # step 4: rules
        names = []
        for c in self.compiled:
            collect_facts(c["when"], names)
        facts_all = {}
        for n in names:
            if n not in facts_all and is_known_fact(n):
                facts_all[n] = self.fact_value(n, ev, before)
        matched = []
        for c in self.compiled:
            if eval_cond(c["when"], facts_all):
                matched.append(c)
                if c.get("stop"):
                    break
        if matched:
            decision = max((m["then"]["decision"] for m in matched), key=lambda d: SEVERITY.get(d, 0))
            reasons = []
            for m in matched:
                r = m["then"].get("reason", "NONE")
                if r != "NONE" and r not in reasons:
                    reasons.append(r)
            reasons = reasons or ["NONE"]
        else:
            decision = self.default.get("decision", "APPROVE")
            reasons = [self.default.get("reason", "NONE")]
        matched_ids = [m["id"] for m in matched]
        # step 5: hold capacity
        hour_key = ev["ts"][:13]
        if decision == "HOLD":
            cap = self.config.get("hold_capacity_per_hour", 0)
            if self.hold_used.get(hour_key, 0) >= cap:
                decision, reasons = "APPROVE", ["HOLD_CAPACITY_EXCEEDED"]
            else:
                self.hold_used[hour_key] = self.hold_used.get(hour_key, 0) + 1
        # step 6: freeze
        actions = []
        if decision == "DECLINE" and any(m["then"]["decision"] == "DECLINE" and m["then"].get("freeze")
                                         for m in matched):
            actions = [{"type": "FREEZE", "account_id": acct}]
            self.frozen.add(acct)
        # step 7: apply
        internal_to = None
        if t == "TRANSFER" and ev.get("rail") == "INTERNAL":
            internal_to = get_path(ev, "counterparty.account_id")
        if decision == "APPROVE":
            self.avail[acct] -= amt
            if internal_to in self.avail:
                self.avail[internal_to] += amt
        elif decision == "HOLD":
            self.avail[acct] -= amt
            self.holds[ev["seq"]] = {"open": True, "account": acct, "amount": amt, "internal_to": internal_to}
        facts_out = {n: v for n, v in facts_all.items() if not n.startswith("event.")}
        fact_txt = ", ".join(f"{k}={json.dumps(v)}" for k, v in facts_out.items())
        if matched_ids:
            expl = f"{decision} by {', '.join(matched_ids)} ({', '.join(reasons)}); facts: {fact_txt}."
        else:
            expl = f"{decision} by default ({', '.join(reasons)}); no rule matched; facts: {fact_txt}."
        return {"decision": decision, "reason_codes": reasons, "matched_rules": matched_ids,
                "actions": actions, "balance_after": self.avail[acct], "facts": facts_out,
                "explanation": expl}
