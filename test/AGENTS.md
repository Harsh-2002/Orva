# test/

Shell-based integration tests. They run against a **live Orva instance** — they
do not start their own server. The backend must already be running. (The
comprehensive, self-spinning suite is the Python one under `test/e2e/` — see
below; these shell scripts are the ad-hoc checks against a running instance.)

> **Verifying Orva end to end?** Read [`docs/TESTING.md`](../docs/TESTING.md) first —
> it covers which layer to reach for, what each suite's pass/fail signal and exit-code
> convention actually is, and which of these scripts are stale or destructive.

## Config

Most scripts read `BASE_URL` + `API_KEY` from the environment (the default port
is **18443**, not 8443):

```bash
export BASE_URL=http://localhost:18443
export API_KEY=orva_...
```

Most scripts **hard-require** `API_KEY` and do NOT fall back to
`~/.orva/config.yaml`. Two exceptions — `sdk-test.sh` and `tracing-test.sh` —
also accept `ORVA_ENDPOINT`/`ORVA_API_KEY` and fall back to `~/.orva/config.yaml`.
`loadtest.sh` and `ceiling.sh` are standalone (own args / hardcoded host).

## Running

```bash
# Umbrella suite — requires API_KEY set; writes run-all-results.tsv. Runs 11:
# secrets, routes, heavy-deploy, onboarding, errors, rollback, egress, auth,
# tracing, build-cache, atscale. (api-smoke / loadtest / ceiling / sdk-test are
# run individually.) NOT a CI gate — ci.yml shellchecks test/*.sh and runs only
# sdk-test.sh against its provisioned sandbox instance. Several mutate the instance they run against (atscale.sh issues
# no DELETEs at all), so point BASE_URL at a scratch instance, not one you care
# about. See docs/TESTING.md.
./test/run-all.sh

# Individual suites
./test/api-smoke.sh         # fast smoke of public REST endpoints
./test/auth-test.sh         # per-function auth_mode + rate limiting
./test/rollback-test.sh     # deploy → rollback → redeploy
./test/routes-test.sh       # custom HTTP route mapping
./test/secrets-test.sh      # secret injection into sandbox
./test/egress-test.sh       # per-function network_mode toggle (none vs egress)
./test/errors-test.sh       # error response shapes
./test/tracing-test.sh      # causal-trace propagation
./test/sdk-test.sh          # runtime SDK surface (kv.incr/cas, jobs, …)
./test/onboarding-flow.sh   # browser onboarding/auth flow via curl (no deploy/invoke)
./test/heavy-deploy-test.sh # large deploy + streaming response
./test/loadtest.sh          # multi-phase RPS benchmark (hey)
./test/atscale.sh           # multi-function deploy + isolation verification
./test/ceiling.sh <api-key> <fn-id> [base-url]  # throughput ceiling ramp
```

## Test Files

| File | What it covers |
|---|---|
| `api-smoke.sh` | Fast smoke of public REST endpoints: system health/metrics, auth/status, functions CRUD, deploy-inline, invoke, deployments, keys, routes — status-family checks, not deep coverage |
| `legacy-restore-restart.py` | Scratch-only native restore acceptance. Starts its own loopback daemon and data directory; checks HTTP 200 pending, exit 70, the unswapped database before restart, and the restored rows and displaced database afterward. Run with `--binary /path/to/orva`; use `--data-parent` for a scratch filesystem with stable identities. Optional `--rootfs` takes pre-provisioned Node/Python rootfs trees and requires real invocations that verify restored secrets. No power-loss claim. |
| `vacuum-contention.py` | Starts its own native loopback daemon and scratch database. A pinned WAL reader must get REST `409 CHECKPOINT_BUSY`; after release, vacuum must succeed. The public scrape must report both checkpoint results, WAL length and filesystem headroom. Run with `--binary /path/to/orva`. |
| `backend/internal/backup/snapshot_pool_ab_test.go` | Opt-in scratch backup A/B using disposable databases. Run `ORVA_RUN_SNAPSHOT_POOL_AB=scratch ORVA_SNAPSHOT_POOL_AB_ROWS=100000 go test -v -count=1 ./backend/internal/backup -run '^TestSnapshotPoolAB$'` in a disposable environment. Writer/reader/reader/writer order; reports copy time, KV stalls and end-of-copy WAL size; validates history, committed WAL visibility and snapshot integrity. Not a serving change or a production benchmark. |
| `managed-enrollment.py` | Offline disposable-VM acceptance. Requires `ORVA_ENROLL_VM_TEST=disposable-vm`, `ORVA_ENROLL_BINARY` (candidate), `ORVA_ENROLL_LEGACY_BINARY` (previous release), `ORVA_ENROLL_BUDGET`, `ORVA_ENROLL_DATA`, real nsjail, and pre-staged Node/Python rootfs trees with current adapters. Seeds with the previous binary, verifies the candidate refuses to serve unenrolled data, checks dry-run/exclusion, enrolls, then checks managed invocations and empty policy. Add `ORVA_PORTABLE_VM_TEST=disposable-vm` for two-witness portable restore and same-Owner replay. Set `ORVA_APPROVED_REGISTRIES=1` only in a VM restricted to DNS and the approved npm/PyPI registry IPv4s on TCP 443; this also exercises enrollment, managed deployment, and restore for npm, pip and TypeScript. Never point it at an existing instance. |
| `managed-enroll-kill.sh` | Disposable-VM only: runs `TestManagedEnrollProcessKill` (the six process-kill cases in `backend/cmd/orva`). Usage `OUT SRC`; env `ORVA_ENROLL_ROOTFS_TAR` (required, a Node runtime that can build — `code_sealed` runs a real build), `ORVA_ENROLL_NSJAIL` (defaults to `nsjail` on PATH), optional `ORVA_ENROLL_NSJAIL_LIBS` (guest `LD_LIBRARY_PATH`), `ORVA_ENROLL_VM_IMAGE` (default `ubuntu:26.04`, must already be pulled), `ORVA_ENROLL_BUDGET` (guest cgroup root). Builds the test binary, boots a `--no-net` `msb` VM, mounts cgroup2 with `+cpu +memory +pids`, runs under `env -i`, copies the log back, removes the VM and verifies its absence. Nonzero when a case fails. |
| `nstun-https.py` | Disposable-VM-only NSTUN HTTPS PUT/GET byte equality/DELETE with verified TLS, 1 KiB through 4 MiB, sequential and eight-client traffic; source CI runs it on its scratch runner. Requires `--scratch`, root/nsjail, Python and OpenSSL; creates only its own in-memory sink and temporary certificate. |
| `auth-test.sh` | Per-function `auth_mode` (none / platform_key / signed HMAC), `rate_limit_per_min` (429 + Retry-After), invalid auth_mode → 400 VALIDATION |
| `rollback-test.sh` | Version history, rollback endpoint, redeploy after rollback |
| `routes-test.sh` | Custom route registration, path-matching, method filtering |
| `secrets-test.sh` | Secret set/get, injection as env vars inside the sandbox |
| `egress-test.sh` | Per-function `network_mode` toggle (none = blocked, egress = allowed) end-to-end; runs unconditionally (no auto-skip) |
| `errors-test.sh` | 4xx/5xx shapes, SLUG codes, user-visible error messages |
| `tracing-test.sh` | Causal-trace propagation across HTTP / cron / jobs / F2F |
| `sdk-test.sh` | Runtime SDK surface — kv.incr/cas, kv.list cursor, jobs idempotency, etc. (Node + Python handlers); uses `ORVA_ENDPOINT`/`ORVA_API_KEY` or `~/.orva/config.yaml` |
| `loadtest.sh` | Multi-phase load test with `hey` (`-n`/`-c`): hello, mixed Node/Python, CPU, slow (500ms), error phases |
| `atscale.sh` | Multi-function deploy + isolation: deploy 20 mixed fns, idle-RAM baseline, hammer 5 with `hey` asserting cross-fn isolation + autoscaler scale counts; TSV to stdout |
| `ceiling.sh` | Sustained-load ramp (120s/step after a 60s warmup) to find the real throughput ceiling; emits CSV (rps/p50/p95/p99/err/mem). Positional args: `<api-key> <fn-id> [base-url]` |
| `onboarding-flow.sh` | Auth/session onboarding flow via curl: onboard → session cookie → /auth/me. Onboarding is unauthenticated only while the instance is unused; against one that has operator-minted keys or deployed functions, set `API_KEY` to an admin key → refresh (token rotation) → logout → SQLite persistence. No deploy/invoke/KV |
| `heavy-deploy-test.sh` | Large deploy + streaming chunked response validation |
| `migration-rehearsal.sh` | Upgrade rehearsal for the UUIDv7 id migration. **Self-contained** — boots the real binary against a scratch data dir it seeds itself, so unlike the rest of this directory it needs no running instance, no `API_KEY`, no nsjail and no Docker. It does call `make build`, which builds the dashboard when `ui_dist/` is empty, so it needs Node 26 on a fresh clone. Asserts ids move, `functions/<id>/` follows, `current` still resolves, and the source survives a GC tick (the window in which a broken migration deletes it). `test/migration-rehearsal/` holds its Go fixture builder. |

## Subdirectories

- `e2e/` — comprehensive programmatic **Python (stdlib-only)** E2E suite; spins its own fresh isolated Docker container via `cd test/e2e && python3 run.py`. Covers the full server API + CLI + AI assistant and is the source-of-truth "does everything still work as spec'd" suite. See `test/e2e/AGENTS.md`.
- `browser/` — real-browser UI suite (Playwright over system Chrome): overflow and clipping, touch targets, the control size ladder, cross-view control consistency, accessibility, and multi-step journeys. Needs a running instance; see `test/browser/AGENTS.md`.
- `container/` — end-to-end against a **real container on a throwaway Docker network**, with the privileges nsjail actually needs. Builds the image, brings the instance up, runs the API/sandbox and browser suites, and removes everything on exit. Unlike the rest of this directory it needs no running instance. See `test/container/AGENTS.md`.
- `cli/` — CLI-only harnesses: build matrix, install-cli, upgrade round-trip, command-tree golden diff.
- `install/` — server-install e2e (privileged systemd-in-docker across distros + Kata flow).
- `kata-bench/` — benchmarks runc vs kata vs kata-clh (cold-start + ceiling ramp); includes `aggregate.py` + `extended-functional.sh`.
- `performance/` — stdlib-only, explicit-scratch invocation-admission load harness; deploys and cleans up only its own functions, covering 100-client Node/Python, mixed traffic, CPU work, and overload. It waits for active invocation handlers and writer bytes across all three lanes (including in-flight/retry batches) to drain and reports critical failures, total best-effort drops, activity-specific drops, and unexpected deleted-function writes before deleting its functions, so cleanup cannot masquerade as a load-path failure. `cgroup_hard_limit.py` is a disposable-delegated-VM/container proof: it requires worker-subtree `oom_kill`, jailed-child `nr_throttled`, and jailed-child `pids.events:max` deltas for memory, CPU, and PID checks. `performance/loadgen/` is a separate Go binary for direct-VM closed-loop or scheduled open-loop load; it only calls supplied URLs, bounds client concurrency, and emits JSON with per-status and per-URL latency. With `-observe-url`, it samples writer queue/byte peaks, enforces a full in-flight-byte drain, and reports counter deltas including batch attempts and critical submit-to-commit time; `-require-cgroup-v2` fails before load on an unenforced scratch guest. Build with `CGO_ENABLED=0` for minimal client VMs. It does not itself prove execution-row reconciliation.
- `performance/sqlite_index_ab.py` — scratch-only backup-copy A/B for execution-index, writer-cache, or trace-ID-locality hypotheses. It opens the source DB read-only and changes only a temporary candidate copy or its probe-generated rows. With `--driver-test-binary`, the opt-in `database.TestExecutionWriterSnapshotProbe` uses Orva's real writer/driver and verifies row counts plus disk-I/O deltas. `--candidate-ordered-trace` isolates the new-ID write shape; `--skip-read-profile` avoids full-history reads only when no index is changed. `--evict-copy-cache` requests file-scoped cache eviction for both disposable copies, but is advisory. Always run `--identical-control` and reverse copy order: an unchanged control flipped by over 10× from guest page-cache residency. No short copy-based result proves real HTTP capacity. CI-discovered unit tests cover refusal and source/copy safety.
- `capacity_ramp.py` — scratch-only open-loop ramp/overload/recovery rig and 5 s-window recovery series against a cgroup-enforced disposable instance (needs `loadgen`, `taskset`); deploys and removes only `cap-*` functions. See `docs/CAPACITY.md` (2026-11-15) for the rig and what the numbers do and do not show.
- `fixtures/` — reusable function handler sources (`node-*/handler.js`, `python-*/handler.py`) deployed by the suites.

## Notes

- Installer checks can target the previous published release or working-tree
  managed artifacts. Managed checks use dashboard onboarding and explicitly
  install successful builds. Reinstall verifies that the original operator
  key still lists the pre-uninstall functions.

- Tests are additive and idempotent where possible — they create resources with unique names and clean up after themselves.
- **Enrollment process-kill coverage has two layers.** `servingmode.TestEnrollmentPublicationProcessKill` runs in `make test` and kills a real process at every publication boundary (`intent` … `mode_staged`); `cmd/orva.TestManagedEnrollProcessKill` covers artifact production and needs a disposable VM, because owner capture precedes every boundary after `intent`. `test/managed-enroll-kill.sh` runs that second layer. Two harness facts, both learned by failing in a VM: each case needs its **own** budget cgroup (a killed case leaves controller-enabled children, and cgroup v2 then refuses a new process there with `printf: I/O error` on `cgroup.procs`), and the fixture's witness directory and data directory must be **created at exactly 0700** — a setgid temp area makes them 2700, which `ProvisionOwnerWitness` and `builder.NewOutputOwner` reject after an earlier boundary has already passed. `TestManagedEnrollWitnessPlacement` pins both on every host; details in `docs/TESTING.md` §3.6.
- `egress-test.sh` asserts the per-function `network_mode` toggle. Isolation is per-sandbox: nsjail's NSTUN userspace stack applies the compiled egress policy inside each worker. No host firewall is involved, and `--use_pasta` is long gone — an `egress` function needs only nsjail and `/dev/net/tun`.
- `heavy-deploy-test.sh` logs are saved to `heavy-deploy-stream.log` for inspection after the run.
