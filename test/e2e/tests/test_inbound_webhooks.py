#!/usr/bin/env python3
"""Managed inbound webhook publication and revision-checked CRUD."""
import sys

from harness import OrvaClient, section, check, summary

FN_NAME = "e2e-iwh-fn"
WH_NAME = "e2e-iwh-trigger"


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
    wid = None
    try:
        section("setup function")
        fbody = {"name": FN_NAME, "runtime": "node", "entrypoint": "handler.js"}
        fc, fn = c.req("POST", "/api/v1/functions", fbody, expect=range(200, 599))
        check("create function -> 2xx", 200 <= fc < 300, f"status {fc}: {str(fn)[:160]}")
        fid = (fn or {}).get("id") if isinstance(fn, dict) else None
        check("function has id", bool(fid))
        if not fid:
            return summary()
        _, build = c.req("POST", f"/api/v1/functions/{fid}/deploy-inline", {
            "filename": "handler.js",
            "code": "exports.handler = () => ({statusCode: 200, body: 'managed webhook'});",
        }, expect=(202,))
        active = c.install_build(fid, build) == "active"
        check("webhook owner installed", active)
        if not active:
            return summary()
        c.review_permissions(fid)

        section("create inbound trigger")
        base = f"/api/v1/functions/{fid}/inbound-webhooks"
        cbody = {"name": WH_NAME, "signature_format": "hmac_sha256_hex",
                 **c.exposure_revision("inbound", fid)}
        cc, created = c.req("POST", f"/api/v1/functions/{fid}/inbound-webhooks",
                            cbody, expect=range(200, 599))
        check("create -> 201", cc == 201, f"status {cc}")
        wh = (created or {}).get("inbound_webhook") if isinstance(created, dict) else None
        wid = (wh or {}).get("id")
        check("response has inbound_webhook with id", bool(wid))
        check("name matches", isinstance(wh, dict) and wh.get("name") == WH_NAME)
        check("signature_format echoed", isinstance(wh, dict)
              and wh.get("signature_format") == "hmac_sha256_hex")
        # Domain-specific: plaintext secret is returned exactly once on create,
        # and the default header is stamped for the chosen format.
        check("plaintext secret returned once", bool((created or {}).get("secret")))
        check("trigger_url points at /webhook/<id>",
              isinstance(created, dict)
              and created.get("trigger_url") == f"/webhook/{wid}")
        check("default header for hmac_sha256_hex",
              isinstance(wh, dict) and wh.get("signature_header") == "X-Orva-Signature")
        check("active defaults true", isinstance(wh, dict) and wh.get("active") is True)

        section("get + list")
        if wid:
            gc, got = c.req("GET", f"/api/v1/functions/{fid}/inbound-webhooks/{wid}",
                            expect=range(200, 599))
            check("get by id -> 200", gc == 200, f"status {gc}")
            fetched = (got or {}).get("inbound_webhook") or {}
            check("get returns same id and publication state",
                  fetched.get("id") == wid and got.get("published") is True)
            # Domain-specific: plaintext secret must NEVER come back after create;
            # only the preview is exposed.
            check("get hides plaintext secret",
                  not fetched.get("secret") and not (got or {}).get("secret"))
            check("get exposes secret_preview",
                  bool(fetched.get("secret_preview")))
        lc, lst = c.req("GET", f"/api/v1/functions/{fid}/inbound-webhooks",
                        expect=range(200, 599))
        check("list -> 200", lc == 200, f"status {lc}")
        rows = (lst or {}).get("inbound_webhooks") if isinstance(lst, dict) else None
        check("trigger appears in list",
              any(w.get("id") == wid for w in (rows or [])))

        section("update")
        if wid:
            uc, upd = c.req("PUT", f"/api/v1/functions/{fid}/inbound-webhooks/{wid}",
                            {"name": WH_NAME + "-renamed", "active": False,
                             **c.exposure_revision("inbound", fid, wid)},
                            expect=range(200, 599))
            check("update -> 200", uc == 200, f"status {uc}")
            check("name updated", isinstance(upd, dict)
                  and upd.get("name") == WH_NAME + "-renamed")
            check("active toggled off", isinstance(upd, dict) and upd.get("active") is False)

        section("validation")
        # Unknown signature_format is rejected (closed enum).
        revision = c.exposure_revision("inbound", fid)
        bc, _ = c.req("POST", base,
                      {"name": "e2e-iwh-bad", "signature_format": "not-a-format", **revision},
                      expect=range(200, 599))
        check("bad signature_format rejected (4xx)", 400 <= bc < 500, f"status {bc}")
        # Missing name is rejected.
        nc, _ = c.req("POST", base, {"signature_format": "hmac_sha256_hex", **revision},
                      expect=range(200, 599))
        check("missing name rejected (4xx)", 400 <= nc < 500, f"status {nc}")

        section("delete")
        if wid:
            dc, _ = c.req("DELETE", f"/api/v1/functions/{fid}/inbound-webhooks/{wid}",
                          {"confirm": True, **c.exposure_revision("inbound", fid, wid)},
                          expect=range(200, 599))
            check("delete -> 2xx", dc in (200, 204), f"status {dc}")
            read_status, after = c.req("GET", f"{base}/{wid}", expect=range(200, 599))
            check("deleted trigger inspection is unavailable",
                  read_status == 503 and (after or {}).get("error", {}).get("code") == "IAM_UNAVAILABLE")
            check("deleted trigger is absent from the collection", not any(
                row.get("id") == wid for row in c.get(base).get("inbound_webhooks") or []))
            wid = None
    finally:
        cleanup(c)
    return summary()


if __name__ == "__main__":
    sys.exit(main())
