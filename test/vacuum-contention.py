#!/usr/bin/env python3
"""Check the real REST vacuum path against a reader on an owned scratch daemon."""

import argparse
from contextlib import closing
import json
import os
from pathlib import Path
import socket
import sqlite3
import subprocess
import tempfile
import time
import urllib.error
import urllib.request

from importlib import util

spec = util.spec_from_file_location("legacy_restore_restart", Path(__file__).with_name("legacy-restore-restart.py"))
fixture = util.module_from_spec(spec)
spec.loader.exec_module(fixture)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", required=True, type=Path)
    args = parser.parse_args()
    binary = args.binary.resolve(strict=True)
    with tempfile.TemporaryDirectory(prefix="orva-vacuum-") as temp:
        root = Path(temp)
        with socket.socket() as sock:
            sock.bind(("127.0.0.1", 0))
            port = sock.getsockname()[1]
        base = f"http://127.0.0.1:{port}"
        env = {**os.environ, "ORVA_DATA_DIR": temp, "ORVA_HOST": "127.0.0.1",
               "ORVA_SERVING_MODE": "legacy", "ORVA_PPROF_ADDR": ""}
        proc = subprocess.Popen([binary, "serve", "--port", str(port)], env=env,
                                stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL,
                                stderr=subprocess.DEVNULL)
        try:
            key = fixture.wait_for_daemon(proc, base, root)
            db_uri = (root / "orva.db").as_uri() + "?mode=ro"
            with closing(sqlite3.connect(db_uri, uri=True)) as db:
                db.execute("BEGIN")
                db.execute("SELECT count(*) FROM functions").fetchone()
                fixture.new_function(base, key, "vacuum-after-read-snapshot")
                started = time.monotonic()
                try:
                    fixture.request(base, key, "POST", "/api/v1/system/vacuum")
                except urllib.error.HTTPError as err:
                    code = json.load(err)["error"]["code"]
                    assert (err.code, code) == (409, "CHECKPOINT_BUSY"), (err.code, code)
                else:
                    raise AssertionError("vacuum did not refuse the pinned reader")
                print(f"PASS: pinned reader produced CHECKPOINT_BUSY after {time.monotonic() - started:.2f}s")
            status, raw = fixture.request(base, key, "POST", "/api/v1/system/vacuum")
            assert status == 200 and "freed_bytes" in json.loads(raw)
            print("PASS: vacuum succeeds after releasing the reader")
            with urllib.request.urlopen(base + "/metrics", timeout=30) as response:
                samples = dict(line.split(maxsplit=1) for line in response.read().decode().splitlines()
                               if line.startswith("orva_sqlite_"))
            assert samples['orva_sqlite_vacuum_checkpoint_total{result="busy"}'] == "1"
            assert samples['orva_sqlite_vacuum_checkpoint_total{result="success"}'] == "1"
            assert samples['orva_sqlite_vacuum_checkpoint_total{result="error"}'] == "0"
            assert float(samples["orva_sqlite_vacuum_checkpoint_seconds_total"]) > 0
            assert int(samples["orva_sqlite_wal_bytes"]) > 0
            assert int(samples["orva_sqlite_filesystem_available_bytes"]) > 0
            print("PASS: public scrape reports both checkpoint results, WAL length and disk headroom")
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
