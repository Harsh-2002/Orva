#!/usr/bin/env python3
"""Exercise accepted-but-not-applied legacy restore against an owned daemon."""

import argparse
from contextlib import closing
import json
import os
from pathlib import Path
import shutil
import socket
import sqlite3
import subprocess
import tempfile
import time
import urllib.error
import urllib.request
import uuid


def request(base, key, method, path, body=None, content_type="application/json"):
    req = urllib.request.Request(base + path, method=method, data=body)
    req.add_header("X-Orva-API-Key", key)
    if body is not None:
        req.add_header("Content-Type", content_type)
    with urllib.request.urlopen(req, timeout=30) as res:
        return res.status, res.read()


def wait_for_daemon(proc, base, root):
    key_path = root / ".admin-key"
    for _ in range(120):
        if proc.poll() is not None:
            raise RuntimeError(f"daemon exited before readiness: {proc.returncode}")
        try:
            key = key_path.read_text().strip()
            if key and request(base, key, "GET", "/api/v1/functions")[0] == 200:
                return key
        except (FileNotFoundError, urllib.error.URLError):
            pass
        time.sleep(0.25)
    raise TimeoutError("daemon did not become ready")


def new_function(base, key, name, runtime="node"):
    filename = "handler.py" if runtime == "python" else "handler.js"
    status, raw = request(base, key, "POST", "/api/v1/functions", json.dumps({
        "name": name, "runtime": runtime, "entrypoint": filename, "auth_mode": "none",
    }).encode())
    assert status == 201
    return json.loads(raw)["id"]


def deploy_fixture(base, key, runtime):
    fn = new_function(base, key, f"restore-{runtime}", runtime)
    request(base, key, "POST", f"/api/v1/functions/{fn}/secrets",
            b'{"key":"RESTORE_FIXTURE","value":"before"}')
    if runtime == "python":
        filename = "handler.py"
        code = """import os
def handler(event):
    return {"statusCode": 200, "body": "ok" if os.environ.get("RESTORE_FIXTURE") == "before" else "bad"}
"""
    else:
        filename = "handler.js"
        code = """exports.handler = () => ({
  statusCode: 200, body: process.env.RESTORE_FIXTURE === 'before' ? 'ok' : 'bad'
});
"""
    status, raw = request(base, key, "POST", f"/api/v1/functions/{fn}/deploy-inline",
                          json.dumps({"filename": filename, "code": code}).encode())
    if status == 202:
        deployment = json.loads(raw)["deployment_id"]
        for _ in range(120):
            _, raw = request(base, key, "GET", f"/api/v1/deployments/{deployment}")
            state = json.loads(raw)["status"]
            if state in ("deployed", "succeeded"):
                return fn
            if state in ("failed", "cancelled"):
                raise RuntimeError(f"{runtime} fixture deployment {state}")
            time.sleep(0.25)
        raise TimeoutError(f"{runtime} fixture deployment did not finish")
    assert status == 200
    return fn


def check_fixture(base, key, fn):
    status, body = request(base, key, "GET", f"/fn/{fn}")
    assert status == 200 and body == b"ok", "restored code or secret did not match"


def submit(base, key, archive):
    boundary = "orva-restore-" + uuid.uuid4().hex
    body = (
        f"--{boundary}\r\n"
        'Content-Disposition: form-data; name="archive"; filename="snapshot.tar.gz"\r\n'
        "Content-Type: application/gzip\r\n\r\n"
    ).encode() + archive + f"\r\n--{boundary}--\r\n".encode()
    try:
        status, raw = request(base, key, "POST", "/api/v1/restore?confirm=1", body,
                              f"multipart/form-data; boundary={boundary}")
    except urllib.error.HTTPError as err:
        detail = json.load(err).get("error", {})
        raise RuntimeError(f"restore rejected ({err.code}): {detail}") from None
    assert status == 200
    return json.loads(raw)


def read_function_offline(root, fn_id):
    with tempfile.TemporaryDirectory(prefix="orva-restore-inspect-") as inspect:
        copy = Path(inspect)
        for name in ("orva.db", "orva.db-wal", "orva.db-shm", "orva.db-journal"):
            if (root / name).is_file():
                shutil.copyfile(root / name, copy / name)
        with closing(sqlite3.connect(copy / "orva.db")) as db:
            return db.execute("SELECT id FROM functions WHERE id=?", (fn_id,)).fetchone()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", required=True, type=Path)
    parser.add_argument("--data-parent", type=Path,
                        help="scratch parent on a single filesystem with stable file identities")
    parser.add_argument("--rootfs", type=Path,
                        help="copy pre-provisioned Node/Python rootfs to the scratch instance and require real invocations")
    args = parser.parse_args()
    binary = args.binary.resolve(strict=True)
    with tempfile.TemporaryDirectory(prefix="orva-restore-restart-", dir=args.data_parent) as temp:
        root = Path(temp)
        if args.rootfs:
            shutil.copytree(args.rootfs, root / "rootfs", symlinks=True)
        with socket.socket() as sock:
            sock.bind(("127.0.0.1", 0))
            port = sock.getsockname()[1]
        base = f"http://127.0.0.1:{port}"
        env = {**os.environ, "ORVA_DATA_DIR": temp, "ORVA_HOST": "127.0.0.1",
               "ORVA_SERVING_MODE": "legacy", "ORVA_PPROF_ADDR": ""}

        def serve():
            return subprocess.Popen([binary, "serve", "--port", str(port)], env=env,
                                    stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL,
                                    stderr=subprocess.DEVNULL)

        proc = serve()
        try:
            key = wait_for_daemon(proc, base, root)
            wanted = new_function(base, key, "from-snapshot")
            fixtures = [deploy_fixture(base, key, runtime) for runtime in ("node", "python")] if args.rootfs else []
            for fn in fixtures:
                check_fixture(base, key, fn)
            _, archive = request(base, key, "GET", "/api/v1/backup")
            displaced = new_function(base, key, "after-snapshot")
            for fn in fixtures:
                request(base, key, "POST", f"/api/v1/functions/{fn}/secrets",
                        b'{"key":"RESTORE_FIXTURE","value":"after"}')
            accepted = submit(base, key, archive)
            assert accepted["status"] == "restore_pending", accepted.get("status")
            restore_id = accepted["restore_id"]
            assert str(uuid.UUID(restore_id)) == restore_id
            assert proc.wait(timeout=30) == 70

            intent = root / ".orva-legacy-restore-intent"
            assert intent.is_file(), "daemon exited without a pending restore"
            # No server or SQLite writer is active here. The acknowledged upload
            # has not replaced the old database, including its latest write.
            assert read_function_offline(root, displaced)

            proc = serve()
            key = wait_for_daemon(proc, base, root)
            assert request(base, key, "GET", f"/api/v1/functions/{wanted}")[0] == 200
            try:
                request(base, key, "GET", f"/api/v1/functions/{displaced}")
            except urllib.error.HTTPError as err:
                assert err.code == 404
            else:
                raise AssertionError("row created after the snapshot survived restore")
            assert not intent.exists(), "restore is not complete after startup"
            bundle = root / f".orva-legacy-restore-rollback-{restore_id}"
            assert read_function_offline(bundle, displaced)
            assert (bundle / "restore.json").is_file()
            for fn in fixtures:
                check_fixture(base, key, fn)
            if fixtures:
                print("PASS: the restored Node and Python functions decrypted their archived secrets")
            print("PASS: upload accepted, exit 70, old database unchanged until restart, restored database served")
        finally:
            if proc.poll() is None:
                proc.terminate()
                try:
                    proc.wait(timeout=30)
                except subprocess.TimeoutExpired:
                    proc.kill()
                    proc.wait()


if __name__ == "__main__":
    main()
