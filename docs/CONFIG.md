# Configuration

Orva uses `serve` flags and environment variables for startup configuration
and stores runtime settings in SQLite. The installer and Docker Compose
supply the standard paths. There is no server config file.

Every variable below has an observable runtime effect. A knob that an
operator can set with no consequence is worse than no knob at all, so
names that stopped doing anything are deleted rather than deprecated.

---

## Environment variables

### Common server settings

| env | default | what |
|-----|---------|------|
| `ORVA_HOST` | `0.0.0.0` | HTTP bind address. An explicit `serve --host` takes precedence. |
| `ORVA_PORT` | `8443` | HTTP listen port. An explicit `serve --port` takes precedence. |
| `ORVA_DATA_DIR` | `~/.orva` (dev) / `/var/lib/orva` (installed service or Docker) | Root for SQLite DB, function code, and rootfs trees. The standard Docker entrypoint seeds runtimes at `/var/lib/orva/rootfs`; change the host volume or bind mount source and keep its container destination `/var/lib/orva`. |

### Advanced settings

| env | default | what |
|-----|---------|------|
| `ORVA_DISABLE_USERNS` | installer-selected; `0` in Docker (direct runtime input) | `0` keeps nsjail's preferred user namespace; `1` uses its file-capability fallback when the host blocks user-namespace setup. The bare-metal installer execution-tests the selected mode as the `orva` service user. Set only `0` or `1`: an explicit choice is verified and fails installation if it cannot run. |

### Host storage and delegation

| env | default | what |
|-----|---------|------|
| `ORVA_MANAGED_WITNESS_PATH` | `/etc/orva/host-witness/witness` (native); `/var/lib/orva-host/witness` (Docker entrypoint) | Absolute path to the pre-provisioned, private host witness. No creation or rotation at serving startup. |
| `ORVA_MANAGED_BACKUP_DIR` | unset | Additional existing absolute backup root to exclude from witness placement, in addition to `ORVA_DATA_DIR`. Keep all other backup tooling away from the witness too. |

Managed serving uses the recorded sealed runtime generation or seals an installed
trusted rootfs before listening. At least one language must have a generation.

These are host inputs shared by multiple entry points. The installer,
`serve`, and offline commands need the same data directory. Build and worker
launches use the namespace mode that the installer verified for the host.
Setup, serving, and recovery need consistent witness placement and backup
exclusions. The standard installers provide those paths and choose the
namespace mode automatically.

Orva derives `orva.workers` from its current, owned cgroup-v2 budget. When
launched in the budget's `orva.daemon` leaf, Orva uses the existing sibling
`orva.workers`. It verifies ownership and delegation before opening the
managed instance. This applies to startup and offline recovery.

---

## What's hardcoded (not configurable)

These values are intentionally fixed — they are correct for every
deployment and exposing them as knobs would only create confusion:

| what | value |
|------|-------|
| HTTP read timeout | 30 s |
| nsjail binary | `/usr/local/bin/nsjail` |
| Rootfs dir | `${ORVA_DATA_DIR}/rootfs` (derived) |
| DB path | `${ORVA_DATA_DIR}/managed/orva.db` (derived) |
| New-function timeout | `30000` ms — change per function, see below |
| New-function memory | `64` MB — change per function, see below |
| Default function CPUs | `0.5` |
| Deploy tarball cap | 50 MB |
| HTTP body cap | 6 MiB; upload endpoints use their own limits |
| Worker seccomp | Runtime profile with additional socket syscalls for `network_mode: egress` |
| Log format | `json` |
| Max concurrent invocations | `cpu_count × 64` (min 200) |
| Max processes per sandbox | 32 (`--cgroup_pids_max`) |

Timeout and memory are **per-function**, not per-instance: the values above
are only what a function gets when it is created without an explicit one.
Change them through [managed function configuration](API.md#managed-configuration-publication).
Install the new generation explicitly; review separately to restore SDK authority.

There is deliberately no instance-wide override for these — one existed as
`ORVA_DEFAULT_TIMEOUT_MS` / `ORVA_DEFAULT_MEMORY_MB` and was removed because
nothing read it, so setting it silently did nothing.

---

## HTTP listener

The server listens on `0.0.0.0:8443` by default. To bind it to loopback on a
different port, use `orva serve --host=127.0.0.1 --port=8080`. `--host`
accepts an IP address or resolvable hostname; IPv6 addresses are unbracketed.
`--port` must be between 1 and 65535. In Docker, prefer adjusting the published
host address and port while leaving the container listener at its default.

The same loopback setup can use `ORVA_HOST=127.0.0.1 ORVA_PORT=8080 orva serve`.
For each setting, the order is explicit flag, nonempty environment variable,
then default. An invalid effective setting refuses startup. At install time,
the Linux installer's `--port` (or `ORVA_PORT`) sets the native service's
default listen port or the published host port for Docker. See
[deployment](DEPLOYMENT.md#bare-metal) for native service overrides.

## Startup logging and proxy trust

`orva serve --log-level` accepts `debug`, `info` (default), `warn`, or `error`.
It applies before Orva opens the instance database.

`orva serve --trusted-proxy` is off by default. Enable it only when the
listener is reachable exclusively through a proxy you control. It uses the
rightmost `X-Forwarded-For` address, or `X-Real-IP` as a fallback, for the
invoke, sign-in, and OAuth registration rate limits. See
[reverse proxy configuration](DEPLOYMENT.md#reverse-proxy-considerations).
The flag does not control HTTPS detection.

Both settings are startup flags; restores leave them in the destination
service command. Migrate `ORVA_LOG_LEVEL` and `ORVA_TRUSTED_PROXY` to the
matching flags. A leftover variable without its explicit flag refuses startup.

## Browser origins

Repeat `orva serve --cors-origin=https://dashboard.example` for each allowed
browser origin. Supply the origin exactly as the browser sends it, without
credentials, paths, queries, or fragments. The default is `*`; if supplied
explicitly, `*` must be the only entry.

For an explicit allow-list, REST sends `Vary: Origin` and echoes only listed
origins in `Access-Control-Allow-Origin`. MCP rejects an unlisted origin with
HTTP 403 before authentication. Requests without `Origin` still reach MCP
authentication.

The policy is read from the destination's startup arguments before either
surface accepts requests. Restoring a database cannot replace it. If
`ORVA_CORS_ORIGINS` is still set, startup refuses unless `--cors-origin` is
explicit; migrate the list to repeated flags and remove the variable.

## HTTP write timeout

Use `orva serve --write-timeout=90s` to override the `60s` default. The value
must be a positive duration. For buffered `/fn/` and custom-route results,
execution replay, and inbound webhook execution responses, the deadline starts
when the response is ready. Queueing, cold starts, and function execution have
separate limits. Function streaming uses `stream_max_seconds` (default 300).
MCP channel calls and backup downloads retain the listener's request-wide
write deadline; account separately for any client and reverse-proxy timeouts.

The repository Compose file retains its `90s` timeout:

```yaml
command: ["/usr/local/bin/orva", "serve", "--write-timeout=90s"]
```

## HTTPS and cookies

Orva does not terminate TLS. Run a reverse proxy (nginx, Caddy, Traefik) in
front; it sets the `Secure` flag on session cookies by itself once it can see
either TLS or an `X-Forwarded-Proto: https` from the proxy.

Caddy, Traefik and cloudflared send that header without being asked. **nginx
does not** — a bare `proxy_pass` forwards no `X-Forwarded-*` at all, so you must
add `proxy_set_header X-Forwarded-Proto $scheme;` yourself. The example in
[DEPLOYMENT.md](DEPLOYMENT.md) includes it.

On plain HTTP, session cookies omit `Secure` so local sign-in works. Use HTTPS
and forward the actual scheme for remote dashboard access.

---

## Runtime-tunable: browser session lifetime

Set the lifetime in **Settings → Active sessions**. Orva stores it in
`system_config` as `browser_session_days` and uses it for new and refreshed
browser sessions without a restart. Existing sessions keep their expiration.
The default is seven days when no lifetime has been saved. `ORVA_SESSION_DAYS`
is no longer read. If you previously configured the lifetime only through that
variable, set the desired value in Settings.

## Runtime-tunable: OIDC sign-in

External OpenID Connect sign-in (for providers such as Pocket ID) is configured
at runtime in **Settings → Single sign-on (OIDC)** or with
`orva oidc get / set / test`. There are no `ORVA_*` environment variables or
`serve` flags for it; settings live in SQLite and apply without a restart. The
client secret is encrypted with the instance `.master.key` and is write-only.

The provider must be an HTTPS issuer whose discovery document matches the
configured issuer exactly. Saving provider settings requires a client secret
(or a previously stored secret). Enabling additionally requires `issuer`,
`client_id`, an existing usable local password administrator, and a non-empty
`allowed_groups` allowlist checked against the ID token `groups` claim. Scopes
must include `openid` and, when groups are configured, `groups`; the default is
`openid profile email groups`. The local administrator password remains
break-glass.

The callback URL is
`<public-origin>/api/v1/auth/oidc/callback` and is shown in the UI and by
`orva oidc get`. Register that exact URL in the identity provider. Orva derives
the origin from the request `Host` and trusted `X-Forwarded-Proto`, so a reverse
proxy must preserve the public host and forward the scheme (see
[DEPLOYMENT.md](DEPLOYMENT.md#reverse-proxy-considerations)). Signing out of the
Orva dashboard does not end the identity-provider session.

## Runtime-tunable: pool config (per-function)

Edited via `PUT /api/v1/pool/config` — no restart needed.

| field | default | what |
|-------|---------|------|
| `min_warm` | 1 | Idle workers floor — pool never shrinks below this |
| `max_warm` | 0 (automatic) | Optional warm-pool ceiling. `0` derives the maximum from host CPU/memory and function concurrency; a positive value can only lower it. |
| `idle_ttl_seconds` | 600 | No-demand interval before an opted-in pool scales to zero |
| `scale_to_zero` | `false` | `true` = pool can drain to 0 (cold-start on next request) |

Pool Controller v2 chooses capacity automatically from 60-second arrival
rate × service p95, 6-second arrival rate × (service p95 + spawn p95), and
immediate busy + queued pressure, with a 70% internal utilization target.
`target_concurrency` was removed; stale requests receive `400 VALIDATION`
with migration guidance.

Admission is global across functions: the host CPU quota supplies eight
I/O-overlap worker slots per CPU, weighted by each function's declared `cpus`,
and memory uses cgroup v2 headroom plus per-worker reservations.
The fixed idle-worker channel is bounded by the maximum workers the host
could admit at the 16-MiB minimum reservation, so an enormous configured
`max_warm` cannot allocate an enormous channel. Existing positive pool
overrides are preserved on upgrade; set `max_warm` to `0` to return one to
automatic capacity.

`scale_to_zero=true` owns `min_warm=0`. Turning it off restores a minimum of
at least one. Sending both fields with an incompatible pair is rejected.

```bash
curl -X PUT -H "X-Orva-API-Key: $KEY" -H 'Content-Type: application/json' \
  http://localhost:8443/api/v1/pool/config \
  -d '{"function_id":"019df200-7b00-7e00-9c00-aab1cd2e3f40","min_warm":2,"max_warm":32,"idle_ttl_seconds":600}'
```

---

## Runtime-tunable: data retention

Every invocation writes an `executions` row plus its logs, and — when replay
capture is enabled — the captured request. Those are trimmed on a schedule so
the database does not grow without bound.

| Setting (`system_config` key) | Default | Meaning |
|---|---|---|
| `execution_retention_days` | `30` | Delete finished rows older than this many days. **`0` disables purging entirely** (keep everything). |

The sweep covers executions and their children (logs, captured requests,
structured log entries, user spans) **and**, past the same cutoff:
`jobs`, `webhook_deliveries` and `build_logs`. Only **terminal** rows are
removed — a pending or running job is left alone regardless of age, so
nothing is swept out from under the scheduler. Expired `sessions` are removed
on every pass regardless of the window.

Deployment **rows** are deliberately kept: they are the rollback audit trail
the dashboard lists, and `build_logs` is where the volume actually is.
On-disk version pruning is the version GC's job (`versions_to_keep`), not
this setting's.

The first purge is deliberately delayed by an hour after startup, then runs
every 24 hours. The delay exists so that an operator upgrading into a build
that has this enabled can see the setting (it is seeded in `system_config`) and
the startup log line, and change it, before anything is deleted — deleted rows
are the one thing a rollback cannot restore. The setting is re-read
on each pass, so changing it takes effect without restarting the server.

This is deliberately **not** an environment variable: it is operational state an
operator may want to change on a running instance, in the same category as the
DNS resolvers and the egress blocklist, and an env var would require a restart
to change.

> Earlier builds shipped an `ORVA_LOG_RETENTION_DAYS` environment variable and
> documented that old logs were "pruned on startup". Nothing read that variable
> and no purge ever ran, so history accumulated forever. The variable is gone
> and the behaviour it promised is now real.

---

## Runtime-tunable: build cache

Dependency installs run inside an nsjail build jail whose `/tmp` is thrown away
after every build. To stop each deploy re-downloading every dependency, Orva
keeps npm's and pip's caches in a **per-function** directory at
`<data-dir>/build-cache/<function-id>/{npm,pip}`, mounted at `/tmp/cache` in the
build jail.

The cache is per-function on purpose and must not be made shared: npm keeps the
packument in the same URL-keyed cache as the tarball behind an unkeyed
corruption checksum, pip's HTTP cache has no content verification at all, and
`npm install` runs whatever postinstall script a package ships. A shared cache
would let one function's bad dependency poison every later build of every other
function.

| Setting (`system_config` key) | Default | Meaning |
|---|---|---|
| `build_cache_max_age_days` | `14` | Delete a function's build cache once it has gone this many days without a build. **`0` disables the age sweep** (the size cap still applies). |
| `build_cache_max_mb` | `2048` | Total size ceiling across all functions. Over it, Orva evicts **whole per-function caches**, least-recently-used first — never individual files, which would leave a cache internally inconsistent. **`0` disables the size cap.** |

Both bounds are enforced by the same background pass that prunes old version
directories (`gc_interval_seconds`, default 300 s), and both settings are re-read
on every pass, so changing them takes effect without restarting the server. A
cache is also dropped when its function is deleted, and when free disk falls
below `min_free_disk_mb` — a rebuildable cache is never the reason a deploy
fails for want of space.

To drop one function's cache by hand — the clean recovery from a build that
installed a bad package. The cache holds the downloads; the installed copy stays
in the function's version directory until that version is pruned, so a purge
alone does not rebuild an existing version:

```bash
orva functions purge-cache greeter

curl -X DELETE -H "X-Orva-API-Key: $KEY" \
  http://localhost:8443/api/v1/functions/greeter/build-cache
```

The next deploy that builds a new version refetches its dependencies and is
slower once.

## Build identity

The server binary exposes link-time metadata at `GET /api/v1/system/health` and in **Settings → Build info**.

| Field | Source | Example |
|---|---|---|
| `version`    | git tag (release) or `git describe` (dev)       | `v2026.05.15` |
| `commit`     | short git SHA at build time                     | `1be3399` |
| `build_time` | wall-clock RFC3339 UTC at link time             | `2026-05-15T14:20:34Z` |
| `image`      | Docker build argument `IMAGE_REF`, linked into the binary | `ghcr.io/harsh-2002/orva:latest`; empty for native and unstamped builds |

Override at build time:

```bash
make build VERSION=v2026.05.15 \
           COMMIT=$(git rev-parse --short HEAD) \
           BUILD_TIME=$(date -u +%Y-%m-%dT%H:%M:%SZ)
```

Container images carry the same identity as OCI labels (`org.opencontainers.image.{version,revision,created}`) so `docker inspect` agrees with the running server's `/api/v1/system/health` response. Unstamped binaries report `"dev"` / `"unknown"` — an intentional signal that the build chain wasn't wired through.

Orva publishes one image tag, `:latest`. The `image` field identifies the reference supplied at build time; it is unchanged when that build is retagged or mirrored. The shipped Compose file uses `ORVA_IMAGE` only to select the image to run.
