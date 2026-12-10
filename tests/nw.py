"""Shared test helpers: tests talk to a running Night Watch server over HTTP.
NW_URL (default http://127.0.0.1:8000). Seeding needs the server started with NW_TEST_SEED=1."""
import os

import httpx

URL = os.environ.get("NW_URL", "http://127.0.0.1:8000")


def client():
    return httpx.AsyncClient(base_url=URL, timeout=10)


def seed_cache(rule_id, text, compiled):
    r = httpx.post(URL + "/_seed", json={"id": rule_id, "text": text, "compiled": compiled}, timeout=10)
    r.raise_for_status()
