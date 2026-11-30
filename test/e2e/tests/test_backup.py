#!/usr/bin/env python3
"""Backup download and pre-promotion rejection of an archive with no database.

Routes (from router.go):
  GET  /api/v1/backup   -> BackupHandler.Download  (gzip tar of orva.db + functions/)
  POST /api/v1/restore  -> BackupHandler.Restore   (invalid input only)
"""
import io
import json
import sys
import tarfile
import urllib.error
import urllib.request

from harness import OrvaClient, section, check, summary


def _raw_get(c, path, timeout=120):
    """Fetch raw bytes (the backup body is binary gzip, not JSON, so we bypass
    the harness's JSON-decoding req() and read the wire bytes directly)."""
    r = urllib.request.Request(c.base + path, method="GET", headers=c._headers())
    try:
        with urllib.request.urlopen(r, timeout=timeout) as resp:
            return resp.status, resp.read(), dict(resp.getheaders())
    except urllib.error.HTTPError as e:
        return e.code, e.read(), dict(e.headers)


def _restore_without_database(c):
    with io.BytesIO() as buf:
        with tarfile.open(fileobj=buf, mode="w:gz") as archive:
            data = b"not a SQLite database"
            member = tarfile.TarInfo("orva.db-wal")
            member.size = len(data)
            archive.addfile(member, io.BytesIO(data))
        raw = buf.getvalue()
    boundary = "orva-e2e-invalid-restore"
    body = (
        f'--{boundary}\r\nContent-Disposition: form-data; name="archive"; filename="invalid.tar.gz"\r\n'
        "Content-Type: application/gzip\r\n\r\n"
    ).encode() + raw + f"\r\n--{boundary}--\r\n".encode()
    headers = dict(c._headers())
    headers["Content-Type"] = f"multipart/form-data; boundary={boundary}"
    req = urllib.request.Request(c.base + "/api/v1/restore?confirm=1",
                                 method="POST", data=body, headers=headers)
    try:
        with urllib.request.urlopen(req, timeout=30) as resp:
            return resp.status, {}
    except urllib.error.HTTPError as err:
        return err.code, json.load(err).get("error", {})


def main():
    c = OrvaClient()
    if not c.key:
        print("ORVA_API_KEY not set", file=sys.stderr)
        return 2

    # Nothing to create/clean up — backup is a read-only snapshot endpoint.
    try:
        section("backup download (GET /api/v1/backup)")
        code, raw, hdrs = _raw_get(c, "/api/v1/backup")
        check("GET backup -> 200", code == 200, f"status {code}: {raw[:160]!r}")
        check("backup body non-empty", bool(raw) and len(raw) > 0, f"len={len(raw or b'')}")
        # The handler writes a gzip stream; assert the gzip magic so we know we
        # got a real snapshot and not an error page that happened to be 200.
        check("body is gzip (magic 0x1f8b)",
              isinstance(raw, (bytes, bytearray)) and raw[:2] == b"\x1f\x8b",
              f"first bytes {bytes(raw[:4])!r}")
        # A real snapshot bundles orva.db + the functions/ tree; even an empty
        # instance's gzip-tar is well over a few hundred bytes.
        check("backup is a plausible snapshot size (>512B)", len(raw or b"") > 512,
              f"len={len(raw or b'')}")

        ctype = (hdrs.get("Content-Type") or hdrs.get("content-type") or "").lower()
        check("Content-Type is application/gzip", "gzip" in ctype, f"ctype={ctype!r}")
        cdisp = hdrs.get("Content-Disposition") or hdrs.get("content-disposition") or ""
        check("Content-Disposition attachment present", "attachment" in cdisp.lower(), f"cdisp={cdisp!r}")
        check("download filename looks like a backup", "orva-backup-" in cdisp and ".tar.gz" in cdisp,
              f"cdisp={cdisp!r}")

        section("backup is repeatable")
        code2, raw2, _ = _raw_get(c, "/api/v1/backup")
        check("second GET backup -> 200", code2 == 200, f"status {code2}")
        check("second backup also non-empty gzip",
              bool(raw2) and isinstance(raw2, (bytes, bytearray)) and raw2[:2] == b"\x1f\x8b",
              f"len={len(raw2 or b'')}")

        section("method validation")
        # Only GET is registered for /api/v1/backup (POST belongs to /restore),
        # so POST is refused — 405 (method not allowed) or 404 (no route);
        # either proves it isn't accepted.
        pc = c.status("POST", "/api/v1/backup", {})
        check("POST /api/v1/backup refused (404/405)", pc in (404, 405), f"status {pc}")

        section("auth required")
        # Backup is admin-gated by middleware_auth.go; an anonymous client must
        # not be able to pull a full DB snapshot.
        anon = OrvaClient(api_key="")
        ac = anon.status("GET", "/api/v1/backup")
        check("unauthenticated backup rejected (401/403)", ac in (401, 403), f"status {ac}")

        section("restore archive preflight")
        status, error = _restore_without_database(c)
        check("archived sidecar rejected before SQLite inspection",
              status == 400 and error.get("code") == "BAD_ARCHIVE"
              and "unexpected SQLite sidecar" in error.get("message", ""),
              f"status={status}, error={error}")
        code, _, _ = _raw_get(c, "/api/v1/backup")
        check("backup remains available after rejected restore", code == 200, f"status {code}")
    finally:
        pass
    return summary()


if __name__ == "__main__":
    sys.exit(main())
