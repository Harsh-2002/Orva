#!/usr/bin/env python3
"""Run against a disposable loopback instance with ORVA_WRITE_TIMEOUT_SEC=1."""
import hashlib
import hmac
import json
import os
import socket
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
import uuid

from harness import OrvaClient, check, summary

SOURCE = """
const wait = ms => new Promise(resolve => setTimeout(resolve, ms));
Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0, 1600);

async function* stream() {
  await wait(1400);
  yield "first ";
  await wait(1400);
  yield "second";
}

exports.handler = async event => {
  if (event.headers["x-orva-trigger"] === "inbound_webhook") {
    await wait(event.body === "timeout" ? 10000 : 1400);
    return "signed webhook";
  }
  switch (event.path) {
    case "/work":
      await wait(1400);
      return "finished";
    case "/timeout":
      await wait(10000);
      return "unexpected";
    case "/stream":
      return stream();
    case "/large":
      return "x".repeat(16 * 1024 * 1024);
    default:
      return "ready";
  }
};
"""


def exercise(c, origin, fid):
    base = f"/fn/{fid}"
    start = time.monotonic()
    with urllib.request.urlopen(c.base + base + "/work", timeout=15) as resp:
        check("first invocation acquired a cold worker", resp.headers.get("X-Orva-Cold-Start") == "true")
        check("cold worker returned a complete buffered response", resp.read() == b"finished")
    check("cold invocation outlasted the one-second listener timeout", time.monotonic() - start > 2)

    status, error = c.req("GET", base + "/timeout", expect=(504,))
    check("function timeout returned the complete HTTP 504 envelope",
          status == 504 and error["error"]["code"] == "TIMEOUT")
    with urllib.request.urlopen(c.base + base + "/stream", timeout=15) as resp:
        first = resp.read(6)
        first_at = time.monotonic()
        second = resp.read()
        check("stream continued across the listener timeout and between chunks",
              resp.status == 200 and resp.headers.get("X-Orva-Ttfb-Ms") is not None
              and first == b"first " and second == b"second"
              and time.monotonic() - first_at > 1)

    with socket.socket() as conn:
        conn.setsockopt(socket.SOL_SOCKET, socket.SO_RCVBUF, 4096)
        conn.settimeout(5)
        conn.connect((origin.hostname, origin.port))
        conn.sendall(f"GET {base}/large HTTP/1.1\r\nHost: {origin.netloc}\r\nConnection: close\r\n\r\n".encode())
        deadline = time.monotonic() + 8
        timed_out = False
        while time.monotonic() < deadline:
            executions = c.get(f"/api/v1/executions?function_id={fid}&limit=10")["executions"]
            timed_out = any("write response:" in row["error_message"]
                            and ("timeout" in row["error_message"] or "deadline exceeded" in row["error_message"])
                            for row in executions)
            if timed_out:
                break
            time.sleep(0.1)
        check("buffered write timed out while the client was still connected and not reading", timed_out)
    status, body = c.req("GET", base)
    check("a subsequent invocation still returned normally", status == 200 and body == "ready")


def request(c, path, body=None, headers=None):
    req = urllib.request.Request(c.base + path, data=body, headers={**c._headers(), **(headers or {})})
    try:
        resp = urllib.request.urlopen(req, timeout=15)
    except urllib.error.HTTPError as exc:
        resp = exc
    with resp:
        return resp.status, resp.headers, resp.read()


def exercise_triggers(c, fid):
    for route, expected_status, expected_body in (
        ("/work", 200, b"finished"),
        ("/timeout", 504, None),
    ):
        _, headers, _ = request(c, f"/fn/{fid}{route}")
        original = headers["X-Orva-Execution-ID"]
        if not original:
            raise AssertionError("original execution ID missing")
        execution = f"/api/v1/executions/{original}"
        deadline = time.monotonic() + 5
        while any(c.req("GET", path, expect=(200, 404))[0] == 404
                  for path in (execution, execution + "/request")):
            if time.monotonic() >= deadline:
                raise AssertionError("original request was not captured")
            time.sleep(0.1)
        status, replayed, body = request(c, execution + "/replay", b"{}")
        check(f"replay {route} returned its full HTTP {expected_status} response",
              status == expected_status and (body == expected_body if expected_body is not None
                                              else json.loads(body)["error"]["code"] == "TIMEOUT"),
              f"HTTP {status}; body={body[:120]!r}" if status != expected_status else f"HTTP {status}")
        if expected_status == 200:
            check("replay response identified the original execution", replayed["X-Orva-Replay-Of"] == original)

    c.review_permissions(fid)
    created = c.post(f"/api/v1/functions/{fid}/inbound-webhooks", {
        "name": "deadline", "signature_format": "hmac_sha256_hex",
        **c.exposure_revision("inbound", fid),
    })
    for data, expected_status in ((b"work", 200), (b"timeout", 502)):
        signature = hmac.new(created["secret"].encode(), data, hashlib.sha256).hexdigest()
        status, _, body = request(c, created["trigger_url"], data, {"X-Orva-Signature": signature})
        check(f"signed webhook returned its full HTTP {expected_status} response",
              status == expected_status and (body == b"signed webhook" if status == 200
                                              else json.loads(body)["error"]["code"] == "INVOKE_FAILED"))


def main():
    c = OrvaClient()
    origin = urllib.parse.urlparse(c.base)
    if (os.environ.get("ORVA_WRITE_DEADLINE_TEST") != "disposable"
            or not c.key or origin.scheme != "http"
            or origin.hostname != "127.0.0.1" or not origin.port):
        raise SystemExit("Set ORVA_WRITE_DEADLINE_TEST=disposable, ORVA_URL (loopback HTTP), and ORVA_API_KEY.")
    fn = c.post("/api/v1/functions", {
        "name": "write-deadline-" + uuid.uuid4().hex[:10], "runtime": "node",
        "entrypoint": "handler.js",
    })
    base = f"/api/v1/functions/{fn['id']}"
    try:
        dep = c.req("POST", base + "/deploy-inline",
                    {"code": SOURCE, "filename": "handler.js"}, expect=(202,))[1]
        if c.install_build(fn["id"], dep) != "active":
            raise AssertionError("scratch function did not become active")
        c.configure_function(fn["id"], timeout_ms=5000, memory_mb=256)
        exercise(c, origin, fn["id"])
        exercise_triggers(c, fn["id"])
    finally:
        c.delete(base)
    return summary()


if __name__ == "__main__":
    sys.exit(main())
