"""Night Watch HTTP service: GET /health, POST /decide."""
from __future__ import annotations

import asyncio
import json
import logging
import time

from fastapi import FastAPI, Request
from fastapi.responses import JSONResponse

import compiler
from engine import ACK, MONEY, ApiError, Session, canonical, validate

log = logging.getLogger("nightwatch")
logging.basicConfig(level=logging.INFO)

app = FastAPI()
SESSIONS: dict[str, "Night"] = {}
CREATE_LOCK = asyncio.Lock()


class Night:
    def __init__(self, sess: Session):
        self.s = sess
        self.lock = asyncio.Lock()
        self.buffer: dict[int, tuple[str, asyncio.Future, dict]] = {}
        self.timer: asyncio.Task | None = None
        self.timer_for: int | None = None
        self.gap = sess.config["gap_timeout_ms"] / 1000.0
        self.compiles: dict[int, asyncio.Task] = {}   # seq -> compile started at arrival


def err(status, code):
    return JSONResponse(status_code=status, content={"error": code})


def out(status, body):
    return JSONResponse(status_code=status, content=body)


@app.get("/health")
async def health():
    return {"status": "ok"}


async def _process(night: Night, ev: dict):
    """Process the next in-order event. Caller holds night.lock. Returns (status, body)."""
    s = night.s
    t = ev["type"]
    status = 200
    if t == "RULES_UPDATE":
        try:
            task = night.compiles.pop(ev["seq"], None)
            compiled = await (task if task is not None else compiler.compile_rules(ev["rules"]))
            s.set_rules(ev["rules"], compiled)
            body = dict(ACK)
        except Exception as e:  # noqa: BLE001
            log.warning("RULES_UPDATE compile failed in %s: %s", s.sid, e)
            status, body = 422, {"error": "COMPILATION_FAILED"}
    elif t == "SESSION_START":
        body = dict(ACK)  # duplicate SESSION_START with new seq: nothing to do
    else:
        body = s.process(ev)
    s.responses[ev["seq"]] = (status, body, canonical(ev))
    s.history.append(ev)
    s.by_seq[ev["seq"]] = ev
    s.next_seq = ev["seq"] + 1
    return status, body


async def _drain(night: Night):
    s = night.s
    while s.next_seq in night.buffer:
        canon, fut, ev = night.buffer.pop(s.next_seq)
        try:
            res = await _process(night, ev)
        except Exception as e:  # noqa: BLE001
            log.exception("processing failed: %s", e)
            res = (200, dict(ACK))
            s.next_seq = ev["seq"] + 1
        if not fut.done():
            fut.set_result(res)
    _arm_timer(night)


def _arm_timer(night: Night):
    s = night.s
    if not night.buffer:
        if night.timer and not night.timer.done():
            night.timer.cancel()
        night.timer = None
        night.timer_for = None
        return
    if night.timer_for == s.next_seq and night.timer and not night.timer.done():
        return
    if night.timer and not night.timer.done():
        night.timer.cancel()
    night.timer_for = s.next_seq
    night.timer = asyncio.create_task(_gap_timer(night, s.next_seq))


async def _gap_timer(night: Night, target: int):
    try:
        await asyncio.sleep(night.gap)
    except asyncio.CancelledError:
        return
    async with night.lock:
        s = night.s
        if s.next_seq == target and target not in night.buffer and night.buffer:
            log.info("%s: giving up on seq %d", s.sid, target)
            s.given_up.add(target)
            s.next_seq = target + 1
            night.timer = None
            night.timer_for = None
            await _drain(night)


async def _start(ev: dict):
    sid = ev["session_id"]
    async with CREATE_LOCK:
        night = SESSIONS.get(sid)
        if night is None:
            night = Night(Session(sid, ev["config"]))
            SESSIONS[sid] = night
            fresh = True
        else:
            fresh = False
    async with night.lock:
        s = night.s
        if ev["seq"] in s.responses:
            st, body, canon = s.responses[ev["seq"]]
            if canon != canonical(ev):
                return err(409, "PAYLOAD_MISMATCH")
            return out(st, body)
        if not fresh:
            return err(409, "STALE_SEQ") if ev["seq"] < s.next_seq else out(200, dict(ACK))
        rules = ev["config"]["rules"]
        status, body = 200, dict(ACK)
        try:
            compiled = await compiler.compile_rules(rules, time.monotonic() + compiler.BUDGET_S)
            s.set_rules(rules, compiled)
        except Exception as e:  # noqa: BLE001
            log.warning("SESSION_START compile failed in %s: %s", sid, e)
            s.clear_rules(rules)
            status, body = 422, {"error": "COMPILATION_FAILED"}
        s.responses[ev["seq"]] = (status, body, canonical(ev))
        s.history.append(ev)
        s.by_seq[ev["seq"]] = ev
        s.next_seq = ev["seq"] + 1
        await _drain(night)
        return out(status, body)


@app.post("/decide")
async def decide(request: Request):
    arrived = time.monotonic()
    raw = await request.body()
    try:
        ev = json.loads(raw)
    except Exception:  # noqa: BLE001
        return err(400, "MALFORMED_JSON")
    try:
        validate(ev)
    except ApiError as e:
        return err(e.status, e.code)
    if ev["type"] == "SESSION_START":
        return await _start(ev)
    night = SESSIONS.get(ev["session_id"])
    if night is None:
        return err(400, "UNKNOWN_SESSION")
    s = night.s
    if ev["type"] in MONEY and ev["account_id"] not in s.accounts:
        return err(400, "UNKNOWN_ACCOUNT")
    if (ev["type"] == "TRANSFER" and ev.get("rail") == "INTERNAL"
            and ev["counterparty"]["account_id"] not in s.accounts):
        return err(400, "UNKNOWN_ACCOUNT")
    seq = ev["seq"]
    canon = canonical(ev)
    async with night.lock:
        if seq in s.responses:
            st, body, c0 = s.responses[seq]
            if c0 != canon:
                return err(409, "PAYLOAD_MISMATCH")
            return out(st, body)
        if seq in night.buffer:
            c0, fut, _ = night.buffer[seq]
            if c0 != canon:
                return err(409, "PAYLOAD_MISMATCH")
        elif seq < s.next_seq:
            return err(409, "STALE_SEQ")
        if ev["type"] == "RULES_UPDATE" and seq not in night.compiles and seq not in night.buffer:
            # start compiling at arrival so buffer wait + compile stays inside the 8 s limit
            night.compiles[seq] = asyncio.create_task(
                compiler.compile_rules(ev["rules"], arrived + compiler.BUDGET_S))
        if seq in night.buffer:
            pass
        elif seq == s.next_seq:
            fut = asyncio.get_running_loop().create_future()
            night.buffer[seq] = (canon, fut, ev)
            await _drain(night)
        else:
            fut = asyncio.get_running_loop().create_future()
            night.buffer[seq] = (canon, fut, ev)
            _arm_timer(night)
    try:
        st, body = await asyncio.wait_for(asyncio.shield(fut), timeout=max(0.1, arrived + 7.6 - time.monotonic()))
    except asyncio.TimeoutError:
        return err(409, "STALE_SEQ")
    return out(st, body)
