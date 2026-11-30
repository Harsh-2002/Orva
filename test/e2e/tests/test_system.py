#!/usr/bin/env python3
"""System endpoints: health, metrics, runtimes, storage."""
import sys
import urllib.request

from harness import OrvaClient, section, check, summary


def main():
    c = OrvaClient()
    if not c.key:
        print("ORVA_API_KEY not set", file=sys.stderr)
        return 2

    section("health")
    h = c.get("/api/v1/system/health")
    check("status healthy", isinstance(h, dict) and h.get("status") == "healthy", str(h)[:160])
    check("has version", bool(h.get("version")))
    check("database ok", (h.get("database") or {}).get("status") == "ok")

    section("metrics")
    check("metrics (prometheus) -> 200", c.status("GET", "/api/v1/system/metrics") == 200)
    check("metrics.json -> 200", c.status("GET", "/api/v1/system/metrics.json") == 200)
    with urllib.request.urlopen(c.base + "/metrics", timeout=30) as response:
        samples = dict(line.split(maxsplit=1) for line in response.read().decode().splitlines()
                       if line.startswith(("orva_sqlite_", "orva_kv_commit_")))
    names = ("max_open_connections", "open_connections", "in_use_connections",
             "idle_connections", "waits_total", "wait_seconds_total")
    expected = {f'orva_sqlite_pool_{name}{{pool="{pool}"}}'
                for name in names for pool in ("read", "write")}
    check("public scrape exposes both SQLite connection pools",
          {name for name in samples if name.startswith("orva_sqlite_pool_")} == expected)
    check("writer connection limit is one", samples.get('orva_sqlite_pool_max_open_connections{pool="write"}') == "1")
    check("public scrape exposes WAL length", int(samples.get("orva_sqlite_wal_bytes", "-1")) >= 0)
    check("public scrape exposes database filesystem headroom",
          int(samples.get("orva_sqlite_filesystem_available_bytes", "-1")) >= 0)
    check("public scrape exposes explicit checkpoint results",
          all(int(samples.get(f'orva_sqlite_vacuum_checkpoint_total{{result="{result}"}}', "-1")) >= 0
              for result in ("success", "busy", "error")))
    commit_samples = {f'orva_kv_commit_{metric}{{operation="{op}"}}'
                      for metric in ("attempts_total", "errors_total", "seconds_total")
                      for op in ("incr", "cas", "batch")}
    check("public scrape exposes all explicit KV commit samples",
          {name for name in samples if name.startswith("orva_kv_commit_")} == commit_samples)

    section("runtimes")
    rt = c.get("/api/v1/runtimes")
    runtimes = rt.get("runtimes") if isinstance(rt, dict) else rt
    check("runtimes listed", bool(runtimes), str(rt)[:160])

    section("storage (admin)")
    check("storage -> 200", c.status("GET", "/api/v1/system/storage") == 200)

    return summary()


if __name__ == "__main__":
    sys.exit(main())
