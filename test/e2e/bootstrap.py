"""Create an operator API key on a fresh, disposable loopback instance."""

import argparse
import hashlib
import json
import os
import secrets
from http.cookiejar import CookieJar
from pathlib import Path
from urllib.error import HTTPError
from urllib.parse import urlsplit
from urllib.request import HTTPCookieProcessor, HTTPRedirectHandler, ProxyHandler, Request, build_opener

SCRATCH_KEY_DIGEST = ".e2e-key.sha256"


def key_digest(key):
    # Equality fingerprint for a high-entropy server-minted token stored only
    # in the disposable scratch marker; never a password hash.
    return hashlib.sha256(key.encode()).hexdigest()


class NoRedirects(HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


def create_admin_key(base_url):
    base_url = base_url.rstrip("/")
    url = urlsplit(base_url)
    if (url.scheme != "http" or url.hostname not in ("127.0.0.1", "::1") or
            url.port is None or url.username or url.password or url.path or
            url.query or url.fragment):
        raise ValueError("bootstrap requires a disposable HTTP loopback listener with an explicit port")

    opener = build_opener(ProxyHandler({}), NoRedirects(), HTTPCookieProcessor(CookieJar()))

    def request(path, status, body=None):
        headers = {"Origin": base_url}
        if body is not None:
            headers["Content-Type"] = "application/json"
        try:
            req = Request(base_url + path, None if body is None else json.dumps(body).encode(), headers)
            with opener.open(req, timeout=10) as response:
                if response.status != status:
                    raise RuntimeError(f"{path}: expected HTTP {status}, got {response.status}")
                return json.load(response) if path != "/api/v1/auth/logout" else None
        except HTTPError as exc:
            raise RuntimeError(f"{path}: HTTP {exc.code}") from None

    if request("/api/v1/auth/status", 200).get("has_user") is not False:
        raise RuntimeError("bootstrap requires an unclaimed instance")
    request("/api/v1/auth/onboard", 200, {"username": "orva-e2e", "password": secrets.token_urlsafe(32)})
    try:
        key = request("/api/v1/keys", 201, {"name": "e2e-runner"}).get("key")
        if not isinstance(key, str) or not key.startswith("orva_"):
            raise RuntimeError("key creation did not return an Orva API key")
        return key
    finally:
        request("/api/v1/auth/logout", 200, {})


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("url")
    parser.add_argument("--scratch-data-dir", type=Path,
                        help="record the key digest in the owned scratch data directory")
    args = parser.parse_args()
    try:
        key = create_admin_key(args.url)
        if args.scratch_data_dir is not None:
            marker = args.scratch_data_dir / SCRATCH_KEY_DIGEST
            fd = os.open(marker, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
            with os.fdopen(fd, "w") as out:
                out.write(key_digest(key) + "\n")
        print(key)
    except (RuntimeError, ValueError, OSError) as exc:
        parser.exit(1, f"E2E onboarding failed: {exc}\n")


if __name__ == "__main__":
    main()
