#!/usr/bin/env python3
"""Scratch-only proof of real memory, CPU, and PID cgroup enforcement.

Run inside a disposable delegated Linux VM/container, never against an operator
instance. The explicit --scratch flag is required. The script creates and
deletes its own functions. The memory case intentionally
crashes a sandbox; all cases require a kernel counter change, not just an HTTP
status that could come from an unrelated sandbox or protocol failure.
"""

import argparse
import json
import pathlib
import time
import urllib.error
import urllib.request
import uuid


def request(base, key, method, path, payload=None):
    data = None if payload is None else json.dumps(payload).encode()
    req = urllib.request.Request(
        base + path,
        data=data,
        method=method,
        headers={"Authorization": "Bearer " + key, "Content-Type": "application/json"},
    )
    try:
        with urllib.request.urlopen(req, timeout=40) as resp:
            raw = resp.read()
            try:
                return resp.status, json.loads(raw or b"{}")
            except json.JSONDecodeError:
                return resp.status, {"body": raw.decode(errors="replace")}
    except urllib.error.HTTPError as exc:
        try:
            body = json.loads(exc.read() or b"{}")
        except json.JSONDecodeError:
            body = {}
        return exc.code, body


def counter(path, name):
    return int(dict(line.split() for line in path.read_text().splitlines()).get(name, "0"))


def probe_counter(worker_dir, kind, stat_file, stat_name):
    total = 0
    for child in worker_dir.rglob("NSJAIL.*"):
        try:
            if not (child / "cgroup.procs").read_text().strip():
                continue
            if kind == "memory" and (child / "memory.max").read_text().strip() != str(120 << 20):
                continue
            if kind == "cpu" and (child / "cpu.max").read_text().split()[0] != "250000":
                continue
            if kind == "pids" and (child / "pids.max").read_text().strip() != "32":
                continue
            total += counter(child / stat_file, stat_name)
        except (FileNotFoundError, ProcessLookupError):
            # A worker may retire while we inspect its cgroup.
            continue
    return total


def check(args, key, worker_dir, kind, memory_mb, cpus, handler, stat_file,
          stat_name, expected_status, runtime="node"):
    name = "cgroup-hard-limit-" + kind + "-" + uuid.uuid4().hex[:8]
    entrypoint = "handler.py" if runtime == "python" else "handler.js"
    code, created = request(args.endpoint, key, "POST", "/api/v1/functions", {
        "name": name, "runtime": runtime, "entrypoint": entrypoint,
    })
    if code not in (200, 201) or not created.get("id"):
        raise RuntimeError(f"{kind}: create failed: HTTP {code} {created}")
    fid = created["id"]
    try:
        code, deployed = request(args.endpoint, key, "POST", f"/api/v1/functions/{fid}/deploy-inline",
                                 {"code": handler, "filename": entrypoint})
        if code not in (200, 202):
            raise RuntimeError(f"{kind}: deploy failed: HTTP {code} {deployed}")
        deployment_id = deployed.get("deployment_id")
        if not deployment_id:
            raise RuntimeError(f"{kind}: deploy did not return a deployment ID")
        deadline = time.monotonic() + 60
        while time.monotonic() < deadline:
            code, build = request(args.endpoint, key, "GET", f"/api/v1/deployments/{deployment_id}")
            if code == 200 and build.get("status") == "succeeded":
                break
            if code == 200 and build.get("status") == "failed":
                raise RuntimeError(f"{kind}: build failed: {build.get('error_message')}")
            time.sleep(0.5)
        else:
            raise RuntimeError(f"{kind}: build timed out")
        code, installed = request(args.endpoint, key, "POST", f"/api/v1/deployments/{deployment_id}/install")
        if code != 200:
            raise RuntimeError(f"{kind}: install failed: HTTP {code} {installed}")

        base = f"/api/v1/functions/{fid}"
        _, function = request(args.endpoint, key, "GET", base)
        config = base + "/configuration"
        _, state = request(args.endpoint, key, "GET", config)
        settings = {field: function[field] for field in (
            "sdk", "max_concurrency", "concurrency_policy", "rate_limit_per_min",
        )}
        settings.update(timeout_ms=30000, memory_mb=memory_mb, cpus=cpus, network_mode="none", auth_mode="none")
        code, result = request(args.endpoint, key, "PUT", config + "/settings", {
            "expected": state["expected"], "current_artifact": state["current_artifact"],
            "settings": settings, "environment": {},
        })
        if code != 200:
            raise RuntimeError(f"{kind}: configure failed: HTTP {code} {result}")
        _, state = request(args.endpoint, key, "GET", config)
        code, result = request(args.endpoint, key, "POST", config + "/install", {"expected": state["expected"]})
        if code != 200:
            raise RuntimeError(f"{kind}: install configuration failed: HTTP {code} {result}")

        before = probe_counter(worker_dir, kind, stat_file, stat_name)
        # The parent retains hierarchical OOM events after the jailed leaf exits.
        if kind == "memory":
            oom_before = counter(worker_dir / "memory.events", "oom_kill")
        code, response = request(args.endpoint, key, "POST", f"/fn/{fid}", {})
        if kind == "memory" and code == 502:
            stat_name = "oom_kill"
            before = oom_before
            read_counter = lambda: counter(worker_dir / "memory.events", "oom_kill")
        else:
            read_counter = lambda: probe_counter(worker_dir, kind, stat_file, stat_name)
        deadline = time.monotonic() + 5
        after = read_counter()
        while after == before and time.monotonic() < deadline:
            time.sleep(0.05)
            after = read_counter()
        resident_cap_hit = kind == "memory" and code == 200 and response == 512
        if (code != expected_status and not resident_cap_hit) or after <= before:
            raise RuntimeError(f"{kind}: hard cap not proved: HTTP {code}, "
                               f"{stat_name} {before}->{after}, body={response}")
        if kind == "pids" and int(response.get("failed", 0)) < 1:
            raise RuntimeError(f"pids: kernel recorded exhaustion but handler did not: {response}")
        return {"result": "pass", "check": kind, "http_status": code,
                "counter": stat_name, "before": before, "after": after}
    finally:
        # Let accepted completion writes drain before the function FK is gone.
        time.sleep(1)
        request(args.endpoint, key, "DELETE", f"/api/v1/functions/{fid}")


def main():
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("--endpoint", default="http://127.0.0.1:8443")
    ap.add_argument("--key-file", default="/var/lib/orva/.admin-key")
    ap.add_argument("--worker-cgroup", required=True,
                    help="Orva-owned orva.workers cgroup path in a disposable VM/container")
    ap.add_argument("--scratch", action="store_true",
                    help="confirm that this is a disposable instance")
    ap.add_argument("--checks", nargs="+", choices=("memory", "cpu", "pids"),
                    default=("memory", "cpu", "pids"),
                    help="specific hard-limit proofs to run (default: all)")
    args = ap.parse_args()
    if not args.scratch:
        raise SystemExit("refusing to mutate an instance without --scratch")
    key = pathlib.Path(args.key_file).read_text().strip()
    worker_dir = pathlib.Path(args.worker_cgroup)
    if worker_dir.name != "orva.workers" or not (worker_dir / "memory.events").is_file():
        raise SystemExit("worker cgroup must be an existing Orva-owned orva.workers group")
    health_status, health = request(args.endpoint, key, "GET", "/api/v1/system/health")
    if health_status != 200 or health.get("sandbox", {}).get("resource_limits") != "cgroup_v2":
        raise SystemExit("Orva does not report cgroup-v2 resource enforcement")

    if "memory" in args.checks:
        handler = """exports.handler = async () => {
  const held = [];
  for (let i = 0; i < 512; i++) held.push(Buffer.alloc(1024 * 1024, 0xff));
  return {statusCode: 200, body: String(held.length)};
};"""
        print(json.dumps(check(args, key, worker_dir, "memory", 80, 1, handler,
                               "memory.events", "max", 502)))
    if "cpu" in args.checks:
        handler = """exports.handler = async () => {
  const start = process.cpuUsage();
  let sum = 0;
  for (;;) {
    for (let i = 1; i <= 100000; i++) sum += Math.sqrt(i);
    const {user, system} = process.cpuUsage(start);
    if (user + system >= 750000) break;
  }
  return {statusCode: 200, body: String(sum)};
};"""
        print(json.dumps(check(args, key, worker_dir, "cpu", 256, 0.25, handler,
                               "cpu.stat", "nr_throttled", 200)))
    if "pids" in args.checks:
        handler = """import ctypes
import errno
import json
import os
import platform
import time

def handler(event):
    libc = ctypes.CDLL(None, use_errno=True)
    clone_nr = {'x86_64': 56, 'aarch64': 220}.get(platform.machine())
    if clone_nr is None:
        raise RuntimeError('PID probe supports only Linux x86_64 and aarch64')
    children = []
    errors = {}
    try:
        for _ in range(64):
            # clone(SIGCHLD): fork-like task, no exec or extra pipes.
            pid = libc.syscall(clone_nr, 17, 0, 0, 0, 0)
            if pid == 0:
                time.sleep(3)
                os._exit(0)
            if pid < 0:
                name = errno.errorcode.get(ctypes.get_errno(), 'UNKNOWN')
                errors[name] = errors.get(name, 0) + 1
            else:
                children.append(pid)
        return {'statusCode': 200,
                'body': json.dumps({'failed': sum(errors.values()), 'errors': errors})}
    finally:
        for pid in children:
            os.waitpid(pid, 0)
"""
        print(json.dumps(check(args, key, worker_dir, "pids", 256, 1, handler,
                               "pids.events", "max", 200, runtime="python")))


if __name__ == "__main__":
    main()
