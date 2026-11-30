#!/usr/bin/env python3
"""Managed route publication: inspect, bind, invoke, rebind and remove."""
import sys
from urllib.parse import urlencode

from harness import OrvaClient, section, check, summary

FN_NAME = "e2e-route-fn"
ROUTE_PATH = "/e2e-route-xyz"
ROUTE_PREFIX = "/e2e-route-prefix/*"


def _routes(c):
    lst = c.get("/api/v1/routes") or {}
    return lst.get("routes") or []

def inspection(c, path, fid):
    query = urlencode({"kind": "route", "key": path, "function_id": fid})
    state = c.get("/api/v1/exposures?" + query)
    return {key: state[key] for key in ("version", "expected")}


def cleanup(c):
    # Remove the mapping-target function (resolve id by name).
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
        section("setup: create mapping-target function")
        body = {"name": FN_NAME, "runtime": "node", "entrypoint": "handler.js"}
        code, created = c.req("POST", "/api/v1/functions", body, expect=range(200, 599))
        check("function create -> 2xx", 200 <= code < 300, f"status {code}: {str(created)[:160]}")
        fid = (created or {}).get("id") if isinstance(created, dict) else None
        check("function has id", bool(fid))
        if not fid:
            return summary()
        dep = c.req("POST", f"/api/v1/functions/{fid}/deploy-inline", {
            "filename": "handler.js",
            "code": "exports.handler = () => ({statusCode: 200, body: 'managed route'});",
        }, expect=(202,))[1]
        active = c.install_build(fid, dep) == "active"
        check("route target installed", active)
        if not active:
            return summary()
        permissions = f"/api/v1/functions/{fid}/permissions"
        host = c.get(permissions)["host"]
        expected = {k: host[k] for k in ("revision", "current_artifact", "approved_artifact")}
        c.post(permissions + "/review", {"expected": expected})

        section("create route (upsert)")
        first = inspection(c, ROUTE_PATH, fid)
        rc, rbody = c.req("POST", "/api/v1/routes",
                          {"path": ROUTE_PATH, "function_id": fid, "methods": "GET,POST", **first},
                          expect=range(200, 599))
        check("upsert route -> 201", rc == 201, f"status {rc}: {str(rbody)[:160]}")
        check("upsert echoes status saved", isinstance(rbody, dict) and rbody.get("status") == "saved",
              str(rbody)[:160])
        check("upsert echoes path", isinstance(rbody, dict) and rbody.get("path") == ROUTE_PATH)
        check("published route invokes installed function",
              c.req("GET", ROUTE_PATH, expect=range(200, 599)) == (200, "managed route"))

        section("list shows route")
        rows = _routes(c)
        mine = next((r for r in rows if r.get("path") == ROUTE_PATH), None)
        check("route appears in list", mine is not None)
        check("route maps to our function", isinstance(mine, dict) and mine.get("function_id") == fid,
              str(mine)[:160])
        check("route preserves methods", isinstance(mine, dict) and mine.get("methods") == "GET,POST",
              str(mine)[:160])

        section("update methods with fresh inspection")
        stale = c.status("POST", "/api/v1/routes",
                         {"path": ROUTE_PATH, "function_id": fid, "methods": "PUT", **first})
        check("stale route version rejected", stale == 409, f"status {stale}")
        uc, _ = c.req("POST", "/api/v1/routes",
                      {"path": ROUTE_PATH, "function_id": fid, "methods": "PUT",
                       **inspection(c, ROUTE_PATH, fid)},
                      expect=range(200, 599))
        check("re-upsert same path -> 201", uc == 201, f"status {uc}")
        mine2 = next((r for r in _routes(c) if r.get("path") == ROUTE_PATH), None)
        check("methods updated, not duplicated",
              isinstance(mine2, dict) and mine2.get("methods") == "PUT", str(mine2)[:160])
        check("path not duplicated in list",
              sum(1 for r in _routes(c) if r.get("path") == ROUTE_PATH) == 1)

        section("prefix wildcard route")
        pc, _ = c.req("POST", "/api/v1/routes",
                      {"path": ROUTE_PREFIX, "function_id": fid, **inspection(c, ROUTE_PREFIX, fid)},
                      expect=range(200, 599))
        check("wildcard prefix route -> 201", pc == 201, f"status {pc}")
        check("wildcard route appears",
              any(r.get("path") == ROUTE_PREFIX for r in _routes(c)))

        section("validation")
        valid_cas = inspection(c, ROUTE_PATH, fid)
        # Path missing leading slash.
        bc1, _ = c.req("POST", "/api/v1/routes",
                       {"path": "no-leading-slash", "function_id": fid, **valid_cas}, expect=range(200, 599))
        check("path without leading / rejected (4xx)", 400 <= bc1 < 500, f"status {bc1}")
        # Reserved prefix.
        bc2, _ = c.req("POST", "/api/v1/routes",
                       {"path": "/api/hijack", "function_id": fid, **valid_cas}, expect=range(200, 599))
        check("reserved /api/ prefix rejected (4xx)", 400 <= bc2 < 500, f"status {bc2}")
        # Wildcard not at end.
        bc3, _ = c.req("POST", "/api/v1/routes",
                       {"path": "/bad/*/middle", "function_id": fid, **valid_cas}, expect=range(200, 599))
        check("misplaced wildcard rejected (4xx)", 400 <= bc3 < 500, f"status {bc3}")
        # Missing function_id.
        bc4, _ = c.req("POST", "/api/v1/routes",
                       {"path": "/e2e-route-nofn", **valid_cas}, expect=range(200, 599))
        check("missing function_id rejected (4xx)", 400 <= bc4 < 500, f"status {bc4}")
        # A well-formed CAS cannot bind a nonexistent owner.
        missing = "01900000-0000-7000-8000-000000000001"
        bc5, _ = c.req("POST", "/api/v1/routes",
                       {"path": "/e2e-route-ghost", "function_id": missing, "version": "0",
                        "expected": {missing: {"policy_revision": "1", "authority_epoch": "1"}}},
                       expect=range(200, 599))
        check("nonexistent owner -> 503", bc5 == 503, f"status {bc5}")
        # Delete without path query param.
        dbc, _ = c.req("DELETE", "/api/v1/routes", expect=range(200, 599))
        check("delete without path param rejected (4xx)", 400 <= dbc < 500, f"status {dbc}")

        section("delete route")
        dc, dbody = c.req("DELETE", "/api/v1/routes?" + urlencode({"path": ROUTE_PATH}),
                          {"confirm": True, **inspection(c, ROUTE_PATH, fid)}, expect=range(200, 599))
        check("delete route -> 200", dc == 200, f"status {dc}")
        check("delete echoes status deleted",
              isinstance(dbody, dict) and dbody.get("status") == "deleted", str(dbody)[:160])
        check("route gone from list after delete",
              not any(r.get("path") == ROUTE_PATH for r in _routes(c)))

        section("delete wildcard route")
        wc, _ = c.req("DELETE", "/api/v1/routes?" + urlencode({"path": ROUTE_PREFIX}),
                      {"confirm": True, **inspection(c, ROUTE_PREFIX, fid)}, expect=range(200, 599))
        check("delete wildcard route -> 200", wc == 200, f"status {wc}")
        check("wildcard route gone from list",
              not any(r.get("path") == ROUTE_PREFIX for r in _routes(c)))
    finally:
        cleanup(c)
    return summary()


if __name__ == "__main__":
    sys.exit(main())
