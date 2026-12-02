"""Qualify a local Docker engine using the shipped Orva Compose settings."""

import argparse
import json
import os
from pathlib import Path
import platform
import socket
import subprocess
import sys
import tempfile
import uuid

from env import Instance, REPO_ROOT
from harness import OrvaClient


def run(*args, capture=True, **kwargs):
    return subprocess.run(args, check=True, text=True, capture_output=capture, **kwargs)


def mock_port(preferred):
    with socket.socket() as listener:
        listener.bind(("0.0.0.0", preferred))
        return listener.getsockname()[1]


def restart_fixtures(c):
    fixtures = {}
    for runtime, filename, source in (
        ("node", "handler.js", 'exports.handler = async () => ({statusCode: 200, body: "desktop-node"});'),
        ("python", "handler.py", 'def handler(event):\n    return {"statusCode": 200, "body": "desktop-python"}\n'),
    ):
        fn = c.post("/api/v1/functions", {"name": f"desktop-{runtime}", "runtime": runtime, "entrypoint": filename})
        fid = fn["id"]
        _, build = c.req("POST", f"/api/v1/functions/{fid}/deploy-inline",
                         {"code": source, "filename": filename}, expect=(202,))
        if c.install_build(fid, build) != "active":
            raise RuntimeError(f"could not install the {runtime} restart fixture")
        fixtures[fid] = f"desktop-{runtime}"
    return fixtures


def check_invocations(c, fixtures):
    for fid, expected in fixtures.items():
        _, body = c.req("POST", f"/fn/{fid}", expect=(200,))
        if body != expected:
            raise RuntimeError(f"{expected}: wrong invocation response")


def hard_limits(instance, key):
    docker = ("docker", "exec", instance.name)
    pid = int(run("docker", "inspect", "-f", "{{.State.Pid}}", instance.name).stdout)
    groups = run(*docker, "cat", f"/proc/{pid}/cgroup").stdout.splitlines()
    membership = next(line[3:] for line in groups if line.startswith("0::"))
    budget, leaf = membership.rsplit("/", 1)
    if not budget.startswith("/") or leaf != "orva.supervisor":
        raise RuntimeError("container supervisor is outside the expected managed cgroup layout")
    script = Path(REPO_ROOT) / "test/performance/cgroup_hard_limit.py"
    run("docker", "run", "--rm", "-i", "--name", f"{instance.name}-cgroup",
        "--network", f"container:{instance.name}", "--mount",
        "type=bind,source=/sys/fs/cgroup,target=/sys/fs/cgroup,readonly",
        "python:3.15-slim", "python3", "-c", script.read_text(encoding="utf-8"), "--scratch", "--key-file", "/dev/stdin",
        "--worker-cgroup", f"/sys/fs/cgroup{budget}/orva.workers",
        input=key + "\n", capture=False, timeout=300)


def qualify(args, cli):
    if os.environ.get("DOCKER_HOST"):
        raise RuntimeError("unset DOCKER_HOST and select the local engine with DOCKER_CONTEXT")
    if run("docker", "info", "--format", "{{.OSType}}").stdout.strip() != "linux":
        raise RuntimeError("the selected engine must run Linux containers")
    context = run("docker", "context", "show").stdout.strip()
    endpoint = run("docker", "context", "inspect", context, "--format", "{{.Endpoints.docker.Host}}").stdout.strip()
    if not endpoint.startswith(("unix://", "npipe://")):
        raise RuntimeError("the selected engine must use a local socket or named pipe")
    print(f"Client: {platform.platform()} ({platform.machine()}); Docker context: {context}", flush=True)
    run("docker", "version", capture=False)
    run("docker", "compose", "version", capture=False)
    run("docker", "image", "inspect", args.image, "--format",
        "{{.Id}} {{.Os}}/{{.Architecture}} {{index .Config.Labels \"org.opencontainers.image.revision\"}}",
        capture=False)

    project = "orva-desktop-" + uuid.uuid4().hex[:12]
    instance = Instance(name=project, image=args.image)
    config = json.loads(run("docker", "compose", "-f", str(Path(REPO_ROOT) / "docker-compose.yml"),
                            "config", "--format", "json").stdout)
    service = config["services"]["orva"]
    service.pop("build")
    service.update(image=args.image, pull_policy="never", container_name=project, restart="no")
    service["ports"] = [{"target": 8443, "host_ip": "127.0.0.1", "protocol": "tcp"}]
    for name, volume in config["volumes"].items():
        volume["name"] = f"{project}-{name}"
    for name, network in config["networks"].items():
        network["name"] = f"{project}-{name}"

    with tempfile.TemporaryDirectory(prefix=project) as scratch:
        config_path = Path(scratch) / "compose.json"
        config_path.write_text(json.dumps(config), encoding="utf-8")
        compose = ("docker", "compose", "--project-name", project, "-f", str(config_path))

        def wait_for_listener():
            port = int(run(*compose, "port", "orva", "8443").stdout.strip().removeprefix("127.0.0.1:"))
            instance.base_url = f"http://127.0.0.1:{port}"
            instance.wait_healthy(timeout=180)

        try:
            run(*compose, "up", "-d", "--no-build", capture=False, timeout=180)
            wait_for_listener()
            key = instance.admin_key()
            mock_host = args.mock_host
            if not mock_host:
                if sys.platform.startswith("linux"):
                    mock_host = run("docker", "inspect", "-f",
                                    "{{range .NetworkSettings.Networks}}{{.Gateway}}{{end}}", project).stdout.strip()
                else:
                    mock_host = "host.docker.internal"
            env = dict(os.environ, ORVA_API_KEY=key, ORVA_BIN=str(cli), ORVA_CONFIG=str(Path(scratch) / "cli.yaml"),
                       ORVA_E2E_CONTAINER=project, ORVA_E2E_DESKTOP="1", ORVA_REQUIRE_SANDBOX="1", PYTHONUTF8="1",
                       MOCK_HOST=mock_host, MOCK_PORT=str(mock_port(args.mock_port)))
            suite = subprocess.run(
                [sys.executable, str(Path(__file__).with_name("run.py")), "--url", instance.base_url,
                 "--control-plane-url", instance.control_plane_url()], env=env, timeout=2700)
            if suite.returncode:
                logs = run("docker", "logs", "--tail", "2000", project, timeout=15)
                for line in (logs.stdout + logs.stderr).splitlines():
                    if '"msg":"pool worker spawn failed"' in line:
                        print(line, flush=True)
            c = OrvaClient(instance.base_url, key)
            fixtures = restart_fixtures(c)
            check_invocations(c, fixtures)
            run(*compose, "restart", "orva", capture=False, timeout=90)
            wait_for_listener()
            check_invocations(OrvaClient(instance.base_url, key), fixtures)
            print("Node and Python fixtures survived container restart.", flush=True)
            hard_limits(instance, key)
            return suite.returncode
        finally:
            try:
                subprocess.run(["docker", "rm", "-f", f"{project}-cgroup"], capture_output=True, timeout=30)
            finally:
                run(*compose, "down", "--volumes", capture=False, timeout=90)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--image", required=True, help="locally available Orva server image")
    parser.add_argument("--cli", required=True, type=Path, help="native Orva CLI built from the same source")
    parser.add_argument("--mock-host", help="client address reachable from the container for mock AI tests")
    parser.add_argument("--mock-port", type=int, default=0, help="mock provider port (default: choose a free port)")
    args = parser.parse_args()
    cli = args.cli.resolve()
    if not cli.is_file():
        parser.error("--cli must point to an existing executable")
    try:
        return qualify(args, cli)
    except subprocess.CalledProcessError as exc:
        print(f"Desktop qualification command failed (exit {exc.returncode}): {exc.stderr or ''}", file=sys.stderr)
        return 1
    except (RuntimeError, ValueError, subprocess.TimeoutExpired, OSError, StopIteration) as exc:
        print(f"Desktop qualification failed: {exc}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
