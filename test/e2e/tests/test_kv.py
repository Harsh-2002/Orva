#!/usr/bin/env python3
"""Per-function KV store via the operator REST surface
(/api/v1/functions/{fn_id}/kv). No sandbox needed — these handlers hit the
DB directly. Lifecycle: create fn -> put key -> get -> list -> validation ->
delete -> confirm gone -> cleanup fn."""
import sys
import urllib.parse

from harness import OrvaClient, section, check, summary

FN_NAME = "e2e-kv-fn"
KEY = "e2e-kv-key"
KEY2 = "e2e-kv-key2"


def cleanup(c):
    lst = c.get("/api/v1/functions") or {}
    for f in (lst.get("functions") or []):
        if f.get("name") == FN_NAME:
            c.req("DELETE", f"/api/v1/functions/{f['id']}", expect=(200, 204, 404))


def main():
    c = OrvaClient()
    if not c.key:
        print("ORVA_API_KEY not set", file=sys.stderr)
        return 2
    cleanup(c)
    fid = None
    try:
        section("setup function")
        body = {"name": FN_NAME, "description": "kv host", "runtime": "node",
                "entrypoint": "handler.js", "timeout_ms": 30000, "memory_mb": 128,
                "cpus": 1, "network_mode": "none", "auth_mode": "none"}
        code, created = c.req("POST", "/api/v1/functions", body, expect=range(200, 599))
        check("create fn -> 2xx", 200 <= code < 300, f"status {code}: {str(created)[:160]}")
        fid = (created or {}).get("id") if isinstance(created, dict) else None
        check("created fn has id", bool(fid))
        if not fid:
            return summary()

        base = f"/api/v1/functions/{fid}/kv"

        section("put key")
        # Value is any JSON; envelope is {"value": <json>, "ttl_seconds": <int>}.
        pc, put = c.req("PUT", f"{base}/{KEY}",
                        {"value": {"hits": 1, "name": "alpha"}, "ttl_seconds": 0},
                        expect=range(200, 599))
        check("put -> 200", pc == 200, f"status {pc}: {str(put)[:160]}")
        check("put status ok", isinstance(put, dict) and put.get("status") == "ok")
        check("put echoes key", isinstance(put, dict) and put.get("key") == KEY)

        # Second key so list has >1 entry and prefix filtering is exercisable.
        pc2, _ = c.req("PUT", f"{base}/{KEY2}", {"value": [1, 2, 3]}, expect=range(200, 599))
        check("put 2nd key -> 200", pc2 == 200, f"status {pc2}")

        section("get key")
        gc, got = c.req("GET", f"{base}/{KEY}", expect=range(200, 599))
        check("get -> 200", gc == 200, f"status {gc}")
        check("get found=true", isinstance(got, dict) and got.get("found") is True)
        check("get returns same key", isinstance(got, dict) and got.get("key") == KEY)
        check("get round-trips value",
              isinstance(got, dict) and got.get("value") == {"hits": 1, "name": "alpha"},
              str(got)[:160])

        section("list keys")
        lc, lst = c.req("GET", base, expect=range(200, 599))
        check("list -> 200", lc == 200, f"status {lc}")
        entries = (lst or {}).get("entries") if isinstance(lst, dict) else None
        keys = {e.get("key") for e in (entries or [])}
        check("list contains both keys", {KEY, KEY2} <= keys, str(sorted(keys))[:160])
        check("list reports total", isinstance(lst, dict) and isinstance(lst.get("total"), int))
        # Each entry carries a computed size_bytes — domain-specific assertion.
        e1 = next((e for e in (entries or []) if e.get("key") == KEY), None)
        check("entry has size_bytes > 0", bool(e1) and isinstance(e1.get("size_bytes"), int) and e1["size_bytes"] > 0)

        section("ttl semantics")
        ttl_key = "e2e-ttl"
        tc, _ = c.req("PUT", f"{base}/{ttl_key}", {"value": 1, "ttl_seconds": 3600}, expect=range(200, 599))
        check("positive ttl accepted", tc == 200, f"status {tc}")
        _, ttl_first = c.req("GET", f"{base}/{ttl_key}", expect=range(200, 599))
        first_expiry = (ttl_first or {}).get("expires_at")
        oc, _ = c.req("PUT", f"{base}/{ttl_key}", {"value": 2}, expect=range(200, 599))
        _, ttl_preserved = c.req("GET", f"{base}/{ttl_key}", expect=range(200, 599))
        check("omitted ttl preserves expiry", oc == 200 and first_expiry and
              ttl_preserved.get("expires_at") == first_expiry, str(ttl_preserved)[:160])
        zc, _ = c.req("PUT", f"{base}/{ttl_key}", {"value": 3, "ttl_seconds": 0}, expect=range(200, 599))
        _, ttl_cleared = c.req("GET", f"{base}/{ttl_key}", expect=range(200, 599))
        check("explicit zero clears expiry", zc == 200 and ttl_cleared.get("expires_at") is None,
              str(ttl_cleared)[:160])
        negc, _ = c.req("PUT", f"{base}/{ttl_key}", {"value": 4, "ttl_seconds": -1}, expect=range(200, 599))
        check("negative ttl rejected", negc == 400, f"status {negc}")

        section("documented boundaries")
        key_256 = "k" * 256
        key_257 = "k" * 257
        kc, _ = c.req("PUT", f"{base}/{urllib.parse.quote(key_256)}", {"value": None}, expect=range(200, 599))
        check("256-character key accepted", kc == 200, f"status {kc}")
        koc, _ = c.req("PUT", f"{base}/{urllib.parse.quote(key_257)}", {"value": None}, expect=range(200, 599))
        check("257-character key rejected", koc == 400, f"status {koc}")
        exact_value = "v" * (64 * 1024 - 2)
        ec, _ = c.req("PUT", f"{base}/exact-64k", {"value": exact_value}, expect=range(200, 599))
        check("64 KiB JSON value accepted", ec == 200, f"status {ec}")
        oc, _ = c.req("PUT", f"{base}/over-64k", {"value": exact_value + "x"}, expect=range(200, 599))
        check("value over 64 KiB rejected", oc == 413, f"status {oc}")

        section("counter boundaries")
        max_key = "e2e-counter-max"
        min_key = "e2e-counter-min"
        quoted_key = "e2e-counter-quoted"
        int64_max = 2 ** 63 - 1
        int64_min = -(2 ** 63)

        # A missing key is created at the delta, including the int64 minimum.
        bc, created_min = c.req("POST", f"{base}/{min_key}/incr", {"delta": int64_min}, expect=range(200, 599))
        check("incr creates missing key at int64 min", bc == 200 and created_min.get("value") == int64_min,
              str(created_min)[:160])
        _, stored_min = c.req("GET", f"{base}/{min_key}", expect=range(200, 599))
        check("int64 min round-trips", stored_min.get("value") == int64_min, str(stored_min)[:160])

        # Max + 1 is refused without touching value or TTL.
        pc, _ = c.req("PUT", f"{base}/{max_key}", {"value": int64_max, "ttl_seconds": 3600}, expect=range(200, 599))
        _, before = c.req("GET", f"{base}/{max_key}", expect=range(200, 599))
        oc, oerr = c.req("POST", f"{base}/{max_key}/incr", {"delta": 1}, expect=range(200, 599))
        check("incr above int64 max -> 409", oc == 409, f"status {oc}: {str(oerr)[:160]}")
        check("overflow error code is KV_INCR_FAILED",
              isinstance(oerr, dict) and (oerr.get("error") or {}).get("code") == "KV_INCR_FAILED",
              str(oerr)[:160])
        _, after = c.req("GET", f"{base}/{max_key}", expect=range(200, 599))
        check("overflow leaves value and TTL unchanged",
              after.get("value") == int64_max and after.get("expires_at") == before.get("expires_at"),
              str(after)[:160])

        # Min - 1 is refused the same way.
        nc, nerr = c.req("POST", f"{base}/{min_key}/incr", {"delta": -1}, expect=range(200, 599))
        check("incr below int64 min -> 409", nc == 409, f"status {nc}: {str(nerr)[:160]}")
        _, min_after = c.req("GET", f"{base}/{min_key}", expect=range(200, 599))
        check("negative overflow leaves value unchanged", min_after.get("value") == int64_min,
              str(min_after)[:160])

        # A stored value outside int64 is not a counter, whether bare or quoted.
        qc, _ = c.req("PUT", f"{base}/{quoted_key}", {"value": str(int64_max + 1)}, expect=range(200, 599))
        ic, ierr = c.req("POST", f"{base}/{quoted_key}/incr", {"delta": 1}, expect=range(200, 599))
        check("incr on out-of-range stored value -> 409",
              qc == 200 and ic == 409 and isinstance(ierr, dict)
              and (ierr.get("error") or {}).get("code") == "KV_INCR_FAILED",
              f"status {ic}: {str(ierr)[:160]}")
        _, quoted_after = c.req("GET", f"{base}/{quoted_key}", expect=range(200, 599))
        check("out-of-range stored value is unchanged", quoted_after.get("value") == str(int64_max + 1),
              str(quoted_after)[:160])

        section("validation")
        # Missing required `value` field -> 400 VALIDATION.
        vc, _ = c.req("PUT", f"{base}/{KEY}", {"ttl_seconds": 5}, expect=range(200, 599))
        check("put without value rejected (4xx)", 400 <= vc < 500, f"status {vc}")
        # KV on an unknown function id -> 404 NOT_FOUND.
        nc, _ = c.req("GET", "/api/v1/functions/00000000-0000-0000-0000-000000000000/kv",
                      expect=range(200, 599))
        check("kv on unknown fn -> 404", nc == 404, f"status {nc}")

        section("delete key")
        dc, deleted = c.req("DELETE", f"{base}/{KEY}", expect=range(200, 599))
        check("delete -> 200", dc == 200, f"status {dc}")
        check("delete status deleted", isinstance(deleted, dict) and deleted.get("status") == "deleted")
        # Idempotent: deleting again still succeeds.
        dc2, _ = c.req("DELETE", f"{base}/{KEY}", expect=range(200, 599))
        check("delete is idempotent (200)", dc2 == 200, f"status {dc2}")

        section("confirm gone")
        gc2, gone = c.req("GET", f"{base}/{KEY}", expect=range(200, 599))
        check("get after delete -> 404", gc2 == 404, f"status {gc2}")
        check("get after delete found=false", isinstance(gone, dict) and gone.get("found") is False)
        # Surviving key still present.
        lc2, lst2 = c.req("GET", base, expect=range(200, 599))
        keys2 = {e.get("key") for e in ((lst2 or {}).get("entries") or [])}
        check("deleted key absent from list", KEY not in keys2)
        check("other key survives", KEY2 in keys2, str(sorted(keys2))[:160])
    finally:
        cleanup(c)
    return summary()


if __name__ == "__main__":
    sys.exit(main())
