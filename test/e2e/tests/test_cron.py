#!/usr/bin/env python3
"""Create, list, edit and delete a managed cron schedule using exact revisions."""
import sys
from urllib.parse import urlencode

from harness import OrvaClient, section, check, summary

FN_NAME = "e2e-cron-fn"


def _find_fn_id(c):
    lst = c.get("/api/v1/functions") or {}
    for f in (lst.get("functions") or []):
        if f.get("name") == FN_NAME:
            return f.get("id")
    return None


def cleanup(c):
    fid = _find_fn_id(c)
    if fid:
        c.req("DELETE", f"/api/v1/functions/{fid}", expect=(200, 204, 404))


def expected(schedule):
    return {"expected_config_revision": schedule["config_revision"],
            "expected_authority_generation": schedule["authority_generation"]}


def main():
    c = OrvaClient()
    if not c.key:
        print("ORVA_API_KEY not set", file=sys.stderr)
        return 2
    cleanup(c)
    fid = None
    sid = None
    try:
        section("setup function")
        body = {"name": FN_NAME, "runtime": "node", "entrypoint": "handler.js"}
        fc, fn = c.req("POST", "/api/v1/functions", body, expect=range(200, 599))
        check("function create -> 2xx", 200 <= fc < 300, f"status {fc}: {str(fn)[:160]}")
        fid = (fn or {}).get("id") if isinstance(fn, dict) else None
        check("function has id", bool(fid))
        if not fid:
            return summary()
        _, build = c.req("POST", f"/api/v1/functions/{fid}/deploy-inline", {
            "filename": "handler.js",
            "code": "exports.handler = () => ({statusCode: 200, body: 'cron'});",
        }, expect=(202,))
        active = c.install_build(fid, build) == "active"
        check("cron owner installed", active)
        if not active:
            return summary()
        c.review_permissions(fid)

        section("create schedule")
        sched_body = {"cron_expr": "*/5 * * * *", "enabled": True,
                      "payload": {"source": "e2e-cron"}}
        sc, sched = c.req("POST", f"/api/v1/functions/{fid}/cron", sched_body, expect=range(200, 599))
        check("create -> 201", sc == 201, f"status {sc}: {str(sched)[:160]}")
        sid = (sched or {}).get("id") if isinstance(sched, dict) else None
        check("schedule has id", bool(sid))
        check("cron_expr echoed", isinstance(sched, dict) and sched.get("cron_expr") == "*/5 * * * *")
        check("enabled is true", isinstance(sched, dict) and sched.get("enabled") is True)
        check("function_id matches", isinstance(sched, dict) and sched.get("function_id") == fid)
        check("computed next_run_at present", isinstance(sched, dict) and bool(sched.get("next_run_at")),
              str(sched)[:160])

        section("list (per-function + global)")
        lst = c.get(f"/api/v1/functions/{fid}/cron") or {}
        rows = lst.get("schedules") or []
        check("appears in per-function list", any(s.get("id") == sid for s in rows))
        match = next((s for s in rows if s.get("id") == sid), None)
        check("listed row has next_run_at", bool(match) and bool(match.get("next_run_at")))

        gall = c.get("/api/v1/cron") or {}
        check("appears in global /cron list",
              any(s.get("id") == sid for s in (gall.get("schedules") or [])))

        section("update (toggle enabled + change expr)")
        current = match or sched
        if sid:
            uc, upd = c.req("PUT", f"/api/v1/functions/{fid}/cron/{sid}",
                            {"enabled": False, "cron_expr": "0 */2 * * *", **expected(current)},
                            expect=range(200, 599))
            check("update -> 200", uc == 200, f"status {uc}: {str(upd)[:160]}")
            check("enabled toggled off", isinstance(upd, dict) and upd.get("enabled") is False)
            check("cron_expr updated", isinstance(upd, dict) and upd.get("cron_expr") == "0 */2 * * *")
            if uc == 200:
                old = expected(current)
                current = upd
                stale = c.status("PUT", f"/api/v1/functions/{fid}/cron/{sid}",
                                 {"cron_expr": "*/5 * * * *", **old})
                check("old revisions cannot reschedule", stale == 409, f"status {stale}")

        section("validation")
        bad = {"cron_expr": "not a valid cron", "enabled": True}
        bc, _ = c.req("POST", f"/api/v1/functions/{fid}/cron", bad, expect=range(200, 599))
        check("invalid cron_expr rejected (4xx)", 400 <= bc < 500, f"status {bc}")

        empty = {"cron_expr": "", "enabled": True}
        ec, _ = c.req("POST", f"/api/v1/functions/{fid}/cron", empty, expect=range(200, 599))
        check("empty cron_expr rejected (4xx)", 400 <= ec < 500, f"status {ec}")

        section("delete")
        if sid:
            delete_url = f"/api/v1/functions/{fid}/cron/{sid}?" + urlencode(
                {"confirm": "true", **expected(current)})
            dc, _ = c.req("DELETE", delete_url, expect=range(200, 599))
            check("delete -> 2xx", dc in (200, 204), f"status {dc}")
            after = c.get(f"/api/v1/functions/{fid}/cron") or {}
            check("gone after delete",
                  not any(s.get("id") == sid for s in (after.get("schedules") or [])))
            # Deleting again resolves nothing -> 404.
            check("re-delete -> 404",
                   c.status("DELETE", delete_url) == 404)
            sid = None
    finally:
        cleanup(c)
    return summary()


if __name__ == "__main__":
    sys.exit(main())
