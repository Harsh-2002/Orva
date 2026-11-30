#!/usr/bin/env python3
"""Author-built artifacts through the existing deploy/source/diff/rollback paths.

Uses only committed bundles; never installs or executes a bundler on the server.
Sandbox failure is a failure (including ORVA_REQUIRE_SANDBOX=1), never a skip.
"""
from pathlib import Path
import sys
import time
import uuid

from harness import OrvaClient, check, section, summary

FIXTURE = Path(__file__).resolve().parents[2] / "fixtures" / "node-prebundle"
UNBUNDLED = b"exports.handler = async () => ({statusCode: 202, body: 'unbundled-B'});\n"


def upload(c, fid, files):
    _, submitted = c.deploy_archive(fid, files)
    dep_id = submitted["deployment_id"]
    status = c.install_build(fid, submitted, timeout=90)
    assert status == "active", f"deployment {dep_id} did not activate: {status}"
    deployment = c.get(f"/api/v1/deployments/{dep_id}")
    check("specific deployment succeeded", deployment["id"] == dep_id
          and deployment["status"] == "succeeded")
    return deployment


def source_matches(c, fid, code):
    source = c.get(f"/api/v1/functions/{fid}/source")
    check("source is the uploaded JavaScript bytes", source.get("code", "").encode() == code)
    fn = c.get(f"/api/v1/functions/{fid}")
    check("entrypoint remains dist/handler.js", fn.get("entrypoint") == "dist/handler.js")


def invoke_bundle(c, fid, language, name):
    status, body = c.req("POST", f"/fn/{fid}", {"name": name}, expect=range(100, 600))
    expected = {"revision": "bundle-A", "language": language,
                "message": "Hello " + name.rsplit("/", 1)[-1], "saved": name}
    check(f"{language} exact HTTP status and body, builtin and SDK roundtrip",
          status == 201 and body == expected, f"{status}: {body}")
    value = c.get(f"/api/v1/functions/{fid}/kv/prebundle:last")
    check("operator observes SDK KV write", value.get("value") == name, str(value))


def history(c, fid):
    rows = c.get(f"/api/v1/functions/{fid}/deployments")["deployments"]
    return sorted((row["id"], row["version"], row["code_hash"]) for row in rows)


def drain(c):
    deadline = time.monotonic() + 15
    while time.monotonic() < deadline:
        active = c.get("/api/v1/system/metrics.json")["active_requests"]
        writer = c.get("/api/v1/system/health")["writer"]
        if active == 0 and all(writer[k] == 0 for k in (
                "critical_queue_bytes", "activity_queue_bytes", "telemetry_queue_bytes")):
            return True
        time.sleep(0.1)
    return False


def main():
    c = OrvaClient()
    if not c.key:
        print("ORVA_API_KEY not set", file=sys.stderr)
        return 2
    owned = []
    try:
        section("prebundled static JS and TS, no runtime dependency manifest")
        fn = c.post("/api/v1/functions", {
            "name": "e2e-prebundle-" + uuid.uuid4().hex[:12], "runtime": "node",
            "entrypoint": "dist/handler.js",
        })
        fid = fn["id"]
        owned.append(fid)
        bundles = {}
        deployments = {}
        for language in ("js", "ts"):
            root = FIXTURE / language / "upload"
            files = {p.relative_to(root).as_posix(): p.read_bytes()
                     for p in root.rglob("*") if p.is_file()}
            assert set(files) == {"dist/handler.js", "dist/handler.js.map"}, files.keys()
            bundles[language] = files["dist/handler.js"]
            deployments[language] = upload(c, fid, files)
            if language == "js":
                c.configure_function(fid, sdk=True, network_mode="egress", memory_mb=128, timeout_ms=10000)
                c.review_permissions(fid, allow=[{
                    "actions": ["kv.get", "kv.put"], "context": "execution",
                    "resource": {"own_kv": {"key": "prebundle:last"}},
                }])
            else:
                c.review_permissions(fid)
            source_matches(c, fid, bundles[language])
            invoke_bundle(c, fid, language, "authors/Ada")
            invoke_bundle(c, fid, language, "authors/Grace")

        section("diff exposes uploaded bundles, not original TypeScript")
        diff = c.get(f"/api/v1/functions/{fid}/diff?from={deployments['js']['id']}"
                     f"&to={deployments['ts']['id']}&format=json")
        files = diff.get("files", [])
        check("diff contains only the uploaded entrypoint", len(files) == 1
              and files[0].get("path") == "dist/handler.js", str(files)[:200])
        if files:
            check("diff before/after are exact bundle bytes",
                  files[0].get("before", "").encode() == bundles["js"]
                  and files[0].get("after", "").encode() == bundles["ts"])

        section("bundle A -> unbundled B -> rollback A -> rollback B")
        b = upload(c, fid, {"dist/handler.js": UNBUNDLED})
        source_matches(c, fid, UNBUNDLED)
        status, body = c.req("GET", f"/fn/{fid}", expect=range(100, 600))
        check("unbundled B exact response", (status, body) == (202, "unbundled-B"))
        before = history(c, fid)
        check("three distinct versions retained", len(before) == 3
              and len({row[2] for row in before}) == 3)
        for label, deployment, code in (("A", deployments["ts"], bundles["ts"]),
                                         ("B", b, UNBUNDLED)):
            c.post(f"/api/v1/functions/{fid}/rollback", {"deployment_id": deployment["id"]})
            check(f"rollback {label} requires explicit installation",
                  c.status("GET", f"/fn/{fid}") == 409)
            c.req("POST", f"/api/v1/deployments/{deployment['id']}/install", expect=(200,))
            source_matches(c, fid, code)
            live = c.get(f"/api/v1/functions/{fid}")
            check(f"rollback {label} selects original code hash",
                  live.get("code_hash") == deployment["code_hash"])
            if label == "A":
                c.review_permissions(fid)
                invoke_bundle(c, fid, "ts", "authors/Linus")
            else:
                status, body = c.req("GET", f"/fn/{fid}", expect=range(100, 600))
                check("rollback B exact response", (status, body) == (202, "unbundled-B"))
            check("rollback preserves version ids, numbers and hashes", history(c, fid) == before)
    except Exception as exc:
        check("prebundle journey completed", False, str(exc))
    finally:
        try:
            check("accepted invocation writes drain before cleanup", drain(c))
        except Exception as exc:
            check("writer drain observed", False, str(exc))
        for fid in owned:
            try:
                status, _ = c.req("DELETE", f"/api/v1/functions/{fid}", expect=(200, 204, 404))
                check("owned function cleaned up", status in (200, 204, 404))
            except Exception as exc:
                check("owned function cleanup", False, str(exc))
    return summary()


if __name__ == "__main__":
    sys.exit(main())
