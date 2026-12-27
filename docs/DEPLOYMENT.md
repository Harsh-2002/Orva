# Production deployment notes

## Managed serving

The daemon provisions fresh data under the layout lock and requires an
exclusive, verified sealed Owner and matching database for existing data.
Startup refuses old layouts without opening their database. Use the
separate [offline enrollment procedure](OPERATIONS.md#offline-legacy-enrollment)
to convert an existing instance. For managed [portable restore](OPERATIONS.md#managed-mode-portable-recovery),
independently provision the destination witness, rootfs trees, adapters and
delegated cgroup. Do not clone the witness or mount the source's sealed stores. Keep the
first listener private during operator onboarding.

For a fresh managed instance, install the trusted Node and Python rootfs
trees before the first managed listener start. Startup seals the trees for
languages without a recorded generation; installing
new rootfs files later does not replace an existing selection.

Prepare an owned cgroup-v2 service/container budget with CPU, memory and PID
delegation. Orva derives the workload parent as the budget's `orva.workers`
child, including when the launcher already entered its `orva.daemon` leaf.
Systemd can use
the regular `orva.service` with `Delegate=yes`; no persistent slice is needed.
When the manager removes the entire old subtree, the daemon can recover under
the replacement at the same absolute path. If a launcher keeps the original
subtree, restart in its `orva.daemon` leaf with an explicit workload-parent
path and the daemon fences the exact old epochs. Never start a managed daemon
at the host cgroup root.

For a supervised container setup, keep `/var/lib/orva-host/witness` on a
separate, private volume (dedicated name `orva-host-witness`) outside the data
volume and backups. A restart can recover intact epochs at their original
path or prove that Docker removed the old workload parent and epoch group.
A replacement container may use a different cgroup path if the recorded
epoch binds the full host cgroup mount and the daemon can verify removal in
that same mount. Older epoch records without this mount identity require their
original path for same-boot recovery. Keep the host cgroup namespace and both
volumes across recreation. Cold recovery requires a different kernel boot
and stable witness and store identities.

Managed custom routes do not carry public exposure across restore. To re-expose
a retained mapping, use fresh inspection and the managed REST CAS upsert after
the restore; do not use the legacy route writer.

Complete any pending legacy restore with the previous version before
enrollment. Stop automatic restart loops on exit 78 before inspecting
recovery state.
See [fresh provisioning and shutdown](OPERATIONS.md#fresh-managed-provisioning).
See [the opt-in recovery contract](../backend/internal/workloadrecovery/README.md).

The installer retains the data directory and host witness on default uninstall.
Use `--purge` to remove both when decommissioning the instance.

> Orva is in active development and the maintainers don't recommend it
> for production-critical workloads yet. The notes below are for
> operators running it in homelabs, side projects, internal tools,
> staging environments — places where a few hours of downtime is
> acceptable while bugs get sorted out.

## Sizing

Treat **2 CPU + 4 GB RAM** as a reference test size, not a promise of a
particular request rate or function count. A 30-minute isolated-VM test at
200 offered requests/s across one Node and one Python function returned and
persisted all 360,000 calls without writer loss or cgroup OOM. A separate
50,000-request burst at 1,000 clients returned every call but shed optional
telemetry, so its peak rate is not a sustainable-capacity guarantee. The
useful worker count depends on each function's memory footprint, execution
time, storage working set, and burst pattern; see [CAPACITY.md](CAPACITY.md)
for the measured runs and their limits. Watch `orva system metrics` on your
own workload before deciding how much headroom to reserve.

For bare-metal upgrades, use the installer so the server binary, runtime
rootfs, adapters, and SDK files stay in step. If deliberately swapping only
the binary for a development build against existing rootfs trees, run that
new binary's `orva setup --skip-nsjail --data-dir /var/lib/orva` before
starting it. An old adapter without the server's readiness handshake can
make every invocation wait for a worker and return HTTP 429 even though the
server reports a healthy sandbox runtime.

Builds now use the shipped runtime inside the build jail to reject invalid
JavaScript and Python entrypoints before installing dependencies. A TypeScript
entrypoint requires `tsconfig.json` and still compiles with `tsc`. Read the
deployment log for the file and line when a syntax check fails; the previous
live version remains in service. An unavailable jail or runtime fails the
build rather than silently bypassing the check.

## Runtime selection

The shipped `docker-compose.yml` uses Docker's default container
runtime (`runc`) — the right choice for homelab and trusted-code
use. To run Orva under a stricter, hypervisor-class runtime (Kata
Containers with Cloud Hypervisor underneath), add one line to the
`orva` service in your local `docker-compose.yml`:

```yaml
services:
  orva:
    runtime: kata-clh   # or: kata    (QEMU hypervisor)
    # ...rest unchanged
```

Then recreate:

```bash
docker compose down && docker compose up -d
docker inspect orva --format 'runtime={{.HostConfig.Runtime}}'
# → runtime=kata-clh
```

Prerequisites (Kata installed + the runtime registered in
`/etc/docker/daemon.json`) and the measured perf cost (~75–80 %
throughput tax, ~14 s slower container-start for QEMU vs CLH) are in
[`docs/KATA.md`](KATA.md). Kata-CLH is the recommended Kata path when
you want hypervisor-class isolation around Orva.

## TLS

orvad **does not terminate TLS itself.** Run a reverse proxy in front:
caddy, nginx, traefik, cloudflared. The browser's clipboard API
silently fails on plain HTTP from non-localhost — the dashboard
becomes partially broken.

Use HTTPS for remote dashboard setup, especially when an
[API-first instance requires an admin API key](OPERATIONS.md#symptom-containers-wont-start-auth-flicker-redirected-to-onboarding).

Configure the proxy to forward the actual scheme (the nginx example below
does). Orva uses `X-Forwarded-Proto: https` to mark session cookies `Secure`
and to resolve the dashboard and OAuth origin.

Caddy example:

```caddy
orva.example.com {
  reverse_proxy localhost:8443 {
    flush_interval -1   # required so SSE streams aren't buffered
  }
}
```

nginx example:

```nginx
server {
  listen 443 ssl http2;
  server_name orva.example.com;
  ssl_certificate     /etc/letsencrypt/live/orva.example.com/fullchain.pem;
  ssl_certificate_key /etc/letsencrypt/live/orva.example.com/privkey.pem;

  location / {
    proxy_pass http://127.0.0.1:8443;
    proxy_set_header Host $host;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    proxy_set_header X-Forwarded-Proto $scheme;
    proxy_buffering off;
    proxy_read_timeout 600s;
    chunked_transfer_encoding off;
  }
}
```

Critical bits: **buffering off** for SSE streams (`/api/v1/events` and
`/api/v1/deployments/*/stream`).

## Backups

Everything Orva persists lives under `/var/lib/orva/`. Two strategies:

### Volume-level (simplest)

Stop orvad → snapshot/copy the data dir → restart.

```bash
systemctl stop orva
tar -czf orva-backup-$(date +%F).tar.gz /var/lib/orva
systemctl start orva
```

A few seconds of downtime per backup. Restore by extracting back into
`/var/lib/orva/` before `systemctl start`.

### SQLite hot backup

The DB is in WAL mode — safe to back up while orvad is running, as
long as you use SQLite's online backup API (not a raw file copy).

```bash
sqlite3 /var/lib/orva/orva.db ".backup /backup/orva-$(date +%F).db"
```

This grabs a consistent snapshot of just the database. The version
archive at `/var/lib/orva/functions/<id>/versions/` and the rootfs
trees at `/var/lib/orva/rootfs/` need a separate `tar` while orvad is
either stopped or guaranteed not to be deploying / GC'ing.

### What you actually need

| path | importance | grows |
|---|---|---|
| `/var/lib/orva/orva.db` (+ `-wal`, `-shm`) | **critical** — users, functions, secrets, executions | slowly |
| `/var/lib/orva/.admin-key` | recovery key — the only persisted plaintext copy | static |
| `/var/lib/orva/.master.key` | **critical** — the AES-256-GCM key every function secret is encrypted with | static |
| `/var/lib/orva/functions/*/versions/<hash>/` | rollback targets | bounded by `versions_to_keep` |
| `/var/lib/orva/functions/*/current` (symlink) | active version pointer | static |
| `/var/lib/orva/rootfs/` | ~600 MB of language base images | managed by the image or installer, not for local edits. The Docker entrypoint seeds an empty volume and replaces a runtime when its interpreter stamp (`.orva-runtime`) or content revision (`.orva-rootfs-revision`) differs; re-running `install.sh` replaces the rootfs on bare metal |

Rootfs packaging omits the dynamic `/etc/mtab` link and known alternatives
that point to absent man pages. Managed enrollment still validates the
installed tree and refuses unexpected dangling links. Refresh older runtime
packages before enrollment; do not edit the sealed store.

**A backup of the database and version archives alone is not sufficient.**
Secrets are stored encrypted; `.master.key` is the only copy of the key that
decrypts them, and it lives beside the database rather than inside it. Restore
without it and every secret is unrecoverable ciphertext — the functions come
back and then fail at runtime on a missing credential. Back up `.master.key`
and `.admin-key` together with `orva.db`, and treat them with the same care as
the database itself.

The rootfs trees are the one thing you can safely omit: the Docker entrypoint
copies them out of the image when the volume is empty, and `scripts/install.sh`
downloads them for a bare-metal install. Neither rebuilds them on an existing
install that has lost them — re-run the installer, or recreate the container.

## Log rotation

Orvad writes to stdout. Three sources:

1. **HTTP request logs** — one line per request via `slog`, always JSON.
   The format is fixed; there is no knob to change it.
2. **Function execution logs** — stored in SQLite (`execution_logs`
   table), not on disk.
3. **Build logs** — same, in `build_logs`.

Execution history is pruned automatically: `system_config.execution_retention_days`
(default 30; `0` disables it) is first applied one hour after startup, then every 24 hours, removing
old `executions` rows together with their logs, captured requests, structured log
entries and user spans. See [CONFIG.md](CONFIG.md).

Build logs **are** covered: the same sweep removes `build_logs` for terminal
deployments past the cutoff, along with finished `jobs`, `webhook_deliveries`
and expired `sessions`. None of that needed a cron job before this was true,
and none needs one now.

If you are catching up an instance that ran for a long time before this
existed, a one-off compaction reclaims the space the sweep has since freed:

```bash
docker exec orva sqlite3 /var/lib/orva/orva.db "VACUUM;"
```

Prefer `POST /api/v1/system/vacuum` (or the dashboard's Compact database
button) over raw sqlite3 — it checkpoints the WAL first and reports a busy
checkpoint instead of silently compacting a stale file.

Docker stdout logs rotate via the daemon's `log-driver` config (the
shipped `docker-compose.yml` sets `max-size: 10m, max-file: 5`).

## Upgrades

A changed interpreter stamp or content revision replaces the Docker volume's
runtime rootfs on start. Missing content revisions refresh once; matching
identities leave the runtime alone. A content-only revision (such as precompiled
Python stdlib bytecode) does not change interpreter identity or dependency-cache
keys. An interpreter upgrade may require redeploying functions with compiled
dependencies — see `OPERATIONS.md`, "some functions fail right after a runtime
upgrade". On bare metal, re-run `install.sh` to replace the rootfs; upgrading
only the binary does not update runtime contents.

Dependency corrections ship with the release. When upgrading for a sandbox
networking fix, use the normal installer (bare metal) or pull and recreate the
container (Docker), not just a replacement Orva server binary. The installer
refreshes nsjail and restarts Orva; recreated workers then use the new dependency.
See [the NSTUN partial-write RCA](NSTUN_PARTIAL_WRITE.md) for verification and rollback.

### Docker

The repository Compose file preserves its 90-second HTTP write timeout with
`command: ["/usr/local/bin/orva", "serve", "--write-timeout=90s"]`. Use this
command override with an image that supports the flag. An image started
without the flag uses the server default of 60 seconds.

Use the published port mapping to change the host address or port, for
example `127.0.0.1:8080:8443`. Keep the default container listener for a
published port: a daemon bound to loopback inside the container cannot accept
the forwarded traffic. If you change the container listener via `ORVA_PORT`
or `--port`, update the container side of the mapping and the health check
together.

```bash
# With the shipped compose (recommended — it carries all the sandbox flags):
docker compose pull && docker compose up -d

# Or with plain docker run, re-passing the full flag set and the same volume:
docker pull ghcr.io/harsh-2002/orva:latest
docker stop orva && docker rm orva
docker run -d --name orva -p 8443:8443 \
  --pid host --cgroupns host \
  --cap-add SYS_ADMIN \
  --security-opt seccomp=unconfined \
  --security-opt apparmor=unconfined \
  --security-opt systempaths=unconfined \
  --device /dev/net/tun \
  -v orva-data:/var/lib/orva \
  -v /sys/fs/cgroup:/sys/fs/cgroup:rw \
  ghcr.io/harsh-2002/orva:latest
```

`--pid host` + `--cgroupns host` are required on the runc runtime: nsjail
enrolls each sandbox PID in the host cgroup hierarchy, and omitting them
makes every invocation fail with `Launching child process failed`.
The entrypoint moves its known `tini` supervisor and short-lived CLI helper
into `orva.supervisor`; the daemon creates `orva.daemon` and `orva.workers` as
sibling leaves beneath its own container cgroup. That leaves the parent empty
so cgroup-v2 domain controllers can be enabled, while Docker's CPU/memory
budget still contains the sandboxes. No worker group is created at the host
cgroup root. Docker health checks and `docker exec` continue to work from the
supervisor leaf. Check system health:
`sandbox.resource_limits=cgroup_v2` means the child controls were verified;
`rlimit_only` means hard per-function CPU/memory/PID caps are unavailable on
this host and should be fixed before treating them as a security boundary.

The DB schema migrations are idempotent additive ALTERs, so running a newer
image on an older volume is safe — with one carve-out. The **UUIDv7 id
migration** rewrites every storage id and renames `<dataDir>/functions/<id>/`
to match, in a boot step that is fatal on failure by design. It is idempotent
and resumable, and your code is never at risk, but it is one-way: **back up
before upgrading across it.** See [Upgrading across the UUIDv7 id
migration](OPERATIONS.md#upgrading-across-the-uuidv7-id-migration).
**Downgrade is not safe.**

### Bare metal

```bash
sudo systemctl stop orva
curl -fsSL https://github.com/Harsh-2002/Orva/releases/latest/download/install.sh | sudo sh
sudo systemctl start orva
```

The installer is idempotent — same data dir is preserved. Re-running it also
rewrites the service unit, which is how a unit predating
`RestartForceExitStatus=70` picks that up. Without it, `orva backup restore`
exits 70 to force a restart and systemd's `Restart=on-failure` leaves the
service down instead. Verify with
`systemctl cat orva | grep RestartForceExitStatus`. On Alpine/OpenRC the same
restore needs `supervisor="supervise-daemon"` in `/etc/init.d/orva`
(`start-stop-daemon` never respawns); verify with
`grep supervise-daemon /etc/init.d/orva`.

OpenRC must mount unified cgroup v2 with CPU, memory and PID controllers
available to `openrc.orva`. The installer delegates a child budget there,
keeps the supervisor in a separate leaf, and uses `setpriv` to drop the
daemon to the service account before Orva starts.

To preserve a custom HTTP write timeout on upgrade, add `--write-timeout` to
the server invocation. For systemd, use a drop-in that clears `ExecStart=`
and restates the existing command with the flag appended. On OpenRC, set
`orva_write_timeout=90s` (or your configured duration) in `/etc/conf.d/orva`;
the installed service passes it as `--write-timeout`.

The bare-metal installer sets the service's default `ORVA_PORT` from
`--port` or the install-time `ORVA_PORT`. To change the native listener after
installing, set both variables in a systemd drop-in (`systemctl edit orva`):

```ini
[Service]
Environment=ORVA_HOST=127.0.0.1
Environment=ORVA_PORT=8080
```

Then run `systemctl restart orva`. For OpenRC, put `ORVA_HOST=127.0.0.1`
and `ORVA_PORT=8080` on separate lines in `/etc/conf.d/orva`, then run
`rc-service orva restart`. If your service command includes `--host` or
`--port`, each explicit flag overrides its variable.

New systemd units also set `RestartPreventExitStatus=78`. An exit 78 is a
[startup configuration refusal](OPERATIONS.md#serving-startup-exits-78), not a
crash to restart. Re-run the installer to refresh older units. OpenRC's
`supervise-daemon` has no per-status filter, and the unit's `respawn_max=0`
means unlimited respawns, so it retries a refusal every `respawn_delay`
seconds until you stop the service (`rc-service orva stop`). Docker restart policy behavior is unchanged.

### Downtime

Image swap: ~5 seconds (orvad shuts down cleanly within `TimeoutStopSec=30s`,
new image starts in ~2 seconds, healthcheck passes within 15 s).

In-flight invocations during the swap: their HTTP connection drops.
Retry logic at the caller (or the SDK) handles it.

## Reverse proxy considerations

Configure browser origins in the destination's startup command. Repeat
`--cors-origin=https://dashboard.example` for each allowed origin; remove
`ORVA_CORS_ORIGINS` when upgrading. For Docker Compose, append the flags to
the `command` array after `serve` and keep any existing listener or timeout
flags. For systemd, append them to the `ExecStart` command in a drop-in.
On OpenRC, set `orva_cors_origins` in `/etc/conf.d/orva` to a quoted,
newline-separated list, for example:

```sh
orva_cors_origins='https://dashboard.example
https://ops.example'
```

Same-owner and portable restores do not import the source's startup policy.
Keep the intended flags on the destination service before starting it.

Append `--log-level=debug` or `--trusted-proxy` to the service command where
needed. On OpenRC use `orva_log_level=debug` or `orva_trusted_proxy=true` in
`/etc/conf.d/orva`. Remove `ORVA_LOG_LEVEL` and `ORVA_TRUSTED_PROXY` after
moving their values to the new settings.

- **Body size**: increase the proxy's body limit if you'll deploy
  large tarballs. Default Orva cap is 6 MB for invoke bodies (an
  over-limit body now returns `413 PAYLOAD_TOO_LARGE`, including chunked
  uploads that carry no `Content-Length`); the
  deploy endpoint accepts up to 50 MB, a compile-time constant
  (`builder.DefaultMaxCodeSize`) with no config key.
- **Read timeout**: must exceed the longest function `timeout_ms`. SSE
  streams need a long read timeout (≥ 5 min recommended).
- **`X-Forwarded-For`**: Orva **ignores** this header (and `X-Real-IP`)
  unless you pass `orva serve --trusted-proxy`. Left off, every rate limiter —
  per-function `rate_limit_per_min`, the login brute-force throttle, and the
  OAuth dynamic-registration limiter that is the only abuse control on the
  unauthenticated `POST /register` — keys on your proxy's own address, so
  every client behind it shares one bucket. **Set it whenever a proxy fronts
  Orva**, and **not before**: trusting a client-settable value means a caller
  can have no rate limit at all simply by varying it. When on, Orva reads the
  **rightmost** entry, which is the one your proxy appended
  (`$proxy_add_x_forwarded_for` in the nginx example above; Caddy and Traefik
  append by default). Anything further left was sent by the client. Also make
  sure Orva is reachable *only* through the proxy — `orva serve --host=127.0.0.1`, or
  a firewall — because the flag is an assertion that the peer always is the
  proxy. Make sure that proxy is the one writing `X-Forwarded-For`: a config
  that sets only `X-Real-IP` and passes the client's `X-Forwarded-For` through
  untouched leaves the bucket client-chosen even with the flag on.
- **`X-Forwarded-Proto`**: forward the original scheme so Orva marks HTTPS
  session cookies `Secure` and derives an `https://` OIDC callback URL. The
  OIDC login and callback reject requests reported as plain HTTP.
- **OIDC callback URL**: dashboard OIDC sign-in derives its callback from the
  request `Host` and `X-Forwarded-Proto` (`/api/v1/auth/oidc/callback`). Preserve
  the public `Host` header at the proxy and register the exact URL copied from
  Settings → Single sign-on (OIDC) or `orva oidc get` in the identity provider.
  A rewritten host or missing forwarded scheme produces a mismatched redirect URI.
- **HTTP/2**: helps with the dashboard's parallel API calls. SSE works
  over both HTTP/1.1 and HTTP/2.
- **WebSockets**: not used by Orva. SSE-only.

## Multi-host

Not supported. Orva is single-host by design. Two patterns to scale:

- **Vertical**: more memory can support more warm sandboxes, while more CPU
  can help CPU-bound functions and cold starts. Orva also has a host-wide
  execution limiter (default `max(200, NumCPU × 64)`), but worker admission
  can become constrained earlier by detected memory, file-descriptor, and
  CPU envelopes. Measure your own workload before sizing.
- **Stamp out copies**: run multiple independent Orva instances,
  shard functions across them at the LB layer (deterministic hash on
  function name → host). Each instance has its own SQLite, its own
  data dir. No state sharing.

If you genuinely need clustered serverless, this isn't the platform.

## Monitoring

Three integration points:

1. **`GET /api/v1/system/metrics`** — Prometheus text format. Scrape
   from your existing Prometheus.
2. **`GET /api/v1/system/health`** — health probe for load balancers.
   `200` + `{"status":"healthy", …}` when up; `503` +
   `{"status":"degraded"}` when the database ping fails. Match on
   `healthy`, not `ok`.
3. **Structured logs** — orvad only ever emits JSON, so ship stdout
   straight to your aggregator (Loki, Elasticsearch, Datadog, whatever).

The dashboard's live metrics tiles + invocation log are an alternative
to Prometheus for small deployments.

## Security checklist before exposing publicly

- [ ] HTTPS terminator in front (caddy / nginx / traefik / cloudflared)
- [ ] `network_mode: none` is the default — verify your functions
      stayed on it (operator can opt into `egress` per-function for outbound HTTPS)
- [ ] Egress policy reviewed on the Egress controls page. Note that it also filters
      orvad's own outbound calls, so enabling a broad RFC1918 rule
      (`10.0.0.0/8` and friends) blocks internal package mirrors, LAN-hosted AI
      providers, and internal webhook targets too — block a narrower CIDR
      instead. `status.enforced` must be `true`; if it is `false`, egress
      functions will not spawn at all
      ([`SECURITY.md`](SECURITY.md#sandbox-egress-policy))
- [ ] Bootstrap admin key rotated — issue a new key via the dashboard
      and delete the bootstrap one (or move `.admin-key` out-of-band)
- [ ] API keys for clients have only the permissions they need
      (`invoke` only is enough for end-users; reserve `admin` for ops)
- [ ] Backup automation in place (see Backups above)
- [ ] Disk growth monitored — `versions_to_keep` × deps size × num
      functions can chew through GBs
- [ ] [`docs/SECURITY.md`](SECURITY.md) read end-to-end so you understand
      what's protected and what isn't

## When something breaks

See [`docs/OPERATIONS.md`](OPERATIONS.md) for the runbook.

## SDK channel cut-over

Upgrade the server and installed runtime adapters/SDK together. SDK-enabled
functions require the `orva-sdk-proto:1` adapter capability and inherited worker
channel; an incompatible adapter is an actionable spawn failure, not a reason
to enable outbound networking. Use the normal installer/setup procedure above
to refresh adapters. Existing SDK permission grants survive the upgrade.

The SDK HTTP route families, worker credentials/base URL and
`ORVA_INTERNAL_API_BASE` override are removed. Private-network block rules no
longer carry an Orva HTTP exception. Do not restore a network exemption to fix
an SDK error: check the function's `sdk` permission and installed adapter first.
Public HTTP invocation and operator APIs retain their existing authentication.
## Internal configuration qualification is not a deployment switch

Do not activate `workloadconfig`, its explicit schemas, optional management
adapters or managed pool construction on a normal deployment. Its sealed
Node/Python scratch acceptance covers environment/settings/secret publication,
deny-first invalidation and separate new-Factory review, not all writers,
boot/restore/recovery or production cut-over. There is no feature flag or
automatic migration for this increment. See `docs/OPERATIONS.md` and
`backend/internal/workloadconfig/README.md`.
