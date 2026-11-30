# Function runtimes

Orva ships two runtimes, both with the same handler protocol. Inside
the sandbox your function file is at `/code/<entrypoint>` (default
`handler.js` for Node, `handler.py` for Python). The Orva-provided
adapter wraps your handler and speaks a JSON frame protocol over
stdin/stdout to the parent `orvad` process.

| runtime  | base image       | entrypoint default | dependency file    |
|----------|------------------|--------------------|--------------------|
| `node`   | node:26-slim     | `handler.js`       | `package.json`     |
| `python` | python:3.15-slim | `handler.py`       | `requirements.txt` |

The dashboard editor marks likely syntax issues after typing pauses. These are
local hints, not a complete compiler or a guarantee that a function will run.
On phones, long code lines soft-wrap in the editor; desktop keeps horizontal
code scrolling. Screen readers receive the first marked error's line and column.
Every deployment path checks a JavaScript (`.js`, `.mjs`, `.cjs`) or Python
(`.py`) entrypoint with the matching shipped runtime inside a network-disabled
build jail, before dependency installation. A syntax failure appears in the
deployment log and leaves an earlier live version serving. TypeScript is
checked by the existing jailed `tsc` project build. The author code is not
executed by these checks; import, dependency, and runtime failures can still
surface later.

## The `event` object

When a request arrives, the adapter calls your handler with a
single argument:

```json
{
  "method": "POST",
  "path": "/health",
  "headers": {
    "content-type": "application/json",
    "x-orva-execution-id": "019df200-7b00-7e00-9c00-aab1cd2e3f41",
    "x-orva-function-id": "019df200-7b00-7e00-9c00-aab1cd2e3f40",
    ...
  },
  "body": "<raw request body as string>",
  "query": {"q": "search"}          // Node only — see below
}
```

- `path` is everything after `/fn/<id>` (or the matched custom route
  prefix). For a request to `POST /fn/xyz/health`, `event.path === "/health"`.
- `body` is the raw request body, always a string, whatever the
  `Content-Type`. Parse it yourself — the platform never does.
- `query` is present **only on Node**, where the adapter parses it out of
  `path` (last value wins on repeats). Python handlers get no `query` key and
  should split `event["path"]` on `?` themselves.
- Headers are normalized to lowercase keys.

Those five keys are the whole event — there are no `rawPath` / `httpMethod`
aliases. What makes AWS-Lambda-style code run unchanged is the calling
convention, not the key names: the Node adapter accepts several handler
shapes besides the default: `handler(event, context)` (Lambda) and
`handler(req, res)` (Vercel/Express). The Python adapter accepts a plain
`handler(event)` and also speaks WSGI and ASGI, so Flask and FastAPI apps run
unmodified.

## TypeScript

For opt-in **author-side** JS/TS prebundling to a clean JavaScript upload,
see [Author-side prebundling](PREBUNDLING.md). This is not platform bundling;
the existing server-side TypeScript path below remains unchanged.

TypeScript is a first-class deploy path on the `node` runtime — there is no
separate TS runtime. Include a `tsconfig.json` and declare `typescript` in your
`package.json` dependencies or devDependencies, and the build runs
`tsc --project tsconfig.json` after the install step.
An entrypoint ending in `.ts` without `tsconfig.json` now
fails deployment instead of publishing source Node cannot execute.

`compilerOptions.outDir` decides where the output lands (default `dist`, and
`"."` means "beside the sources"). It must stay inside your code directory: a
traversing or absolute `outDir` is refused and the build falls back to `dist`.

The file you authored stays in `entrypoint`; the compiled file the worker
actually loads is recorded separately in `run_entrypoint`. You never set
`run_entrypoint` yourself — deploy and rollback both derive it.

The bundled `orva` SDK is **not** on `tsc`'s module path. It lives at
`/opt/orva/node_modules/orva/`, and TypeScript only walks `node_modules`
upward from your sources under `/code`, so `import { kv } from 'orva'` fails
the build with `TS2307: Cannot find module 'orva'`. Point `paths` at the
declarations the runtime ships:

```json
{ "compilerOptions": { "module": "commonjs", "baseUrl": ".",
  "paths": { "orva": ["/opt/orva/node_modules/orva/orva.d.ts"] } } }
```

Keep `module: commonjs`. `tsc` then emits `require('orva')`, which the adapter
resolves at runtime; an ESM emit leaves a bare `import`, and the adapter patches
only Node's CommonJS resolver.

## Handler shape — Node.js

```js
exports.handler = async (event) => {
  const path   = event.path || '/';
  const method = event.method;

  if (method === 'GET' && path === '/health') {
    return { ok: true, ts: Date.now() };
  }

  if (method === 'POST' && path === '/echo') {
    const body = JSON.parse(event.body || '{}');
    return { you_sent: body };
  }

  return { error: 'Not Found' };
};
```

Whatever you `return` is JSON-serialized as the response body. HTTP
status code is **200** unless you throw. To return a non-200, throw
or use the AWS-shape return:

```js
return {
  statusCode: 404,
  headers: { 'Content-Type': 'application/json' },
  body: JSON.stringify({ error: 'Not Found' }),
};
```

## Handler shape — Python

```python
def handler(req):
    method = req.get('method')
    path   = req.get('path') or '/'

    if method == 'GET' and path == '/health':
        return {'ok': True}

    if method == 'POST' and path == '/echo':
        import json
        body = json.loads(req.get('body') or '{}')
        return {'you_sent': body}

    return {'error': 'Not Found'}
```

The adapter looks for a top-level `handler` callable. Async (`async def`)
is supported on the python runtime (Python 3.15); the adapter awaits if needed.

## Dependencies

Include a `package.json` (Node) or `requirements.txt` (Python) in
your deploy and Orva runs `npm install` / `pip install` during the
build phase. **The installer runs inside nsjail**, not on the host — a
dependency's install scripts are third-party code and are treated as such. The
installed packages
land in the version directory and are visible at `/code/node_modules`
or `/code/<package>/` inside the sandbox.

Managed mode uses the same installers and per-function cache. Installers
require a compiled egress policy even when the function itself runs with
`network_mode: none`; without one, the build fails closed. The TypeScript
compiler runs without network after dependency installation. Managed builds
fence the build's processes before verifying and sealing the complete output.
`entrypoint` remains the authored TypeScript path and `run_entrypoint` names
the compiled JavaScript the worker loads.

```bash
# Node
echo '{"dependencies":{"lodash":"^4.17.21"}}' > package.json

# Python
echo "requests==2.31.0" > requirements.txt
```

Pip uses `--only-binary=:all:` so wheels are required (no compilation
during the build). For native deps that don't ship wheels, prebuild
them and include the `.whl` in the deploy. Pip runs on the runtime's own
interpreter and picks wheels for its Python version, glibc and architecture; a
package with no wheel for the current Python fails the build with pip's
"no matching distribution". A new Python release can briefly lack wheels for
some compiled packages. As of the 3.15 move these are PyYAML, zstandard,
snowflake-connector-python and onnxruntime: 292 of the 300 most-downloaded PyPI
packages install wheel-only on 3.15 (296 on 3.14). If a function needs one of them before upstream
publishes, use a pure-Python or already-supported alternative — `ruamel.yaml`
for PyYAML, `pyzstd` for zstandard — or pin the dependency to a version that
ships the wheel.

**Dependencies belong to the runtime they were built for.** They are installed
into the version directory, so compiled Python packages and Node native addons
built for one runtime version do not load on the next. The version hash covers
the runtime as well as the source: redeploying unchanged source after the
runtime changes rebuilds the dependencies instead of reusing the old directory.
Packages that are pure Python or pure JavaScript, or that use a stable ABI
(`abi3`, N-API), keep working across a runtime upgrade.

## SDK operations and network mode

An independent internal cron core fixture requires explicit `WithCronIAM` in both
SDK host and scheduler. `crons.upsert` registration needs the actual live leased
self caller, scoped own-cron grant and self cron acceptance. Host firing instead
uses standing authority and fresh acquired-target admission, not a fabricated SDK
lease. Regrant cannot resume suspended schedules; shared-service admin resume
selects the next future firing only. No normal-serving activation or public
management controls are implied.

The explicit IAM jobs fixture additionally requires caller `jobs.enqueue` and
target `job` acceptance, supplied by the host rather than SDK arguments. A later
attempt can suspend under current rights; regrant does not replay suspended work.
Only an admin's explicit resume revalidates the original provenance. This is an
internal constructor opt-in, not normal serving activation or a cron/restore claim.

With the function's `sdk` permission enabled, current runtime adapters carry `kv`, `invoke`/`invokeStream`, `jobs`, `crons`,
and `trace.span` calls over a private inherited per-worker socket channel. New functions default to `sdk: false`, independently of outbound networking. The
host derives the function ID from the channel, not SDK arguments. SDK calls require the channel; there is no HTTP fallback. SDK-enabled
functions fail with an actionable error if the installed adapter is incompatible;
refresh adapters with the server during upgrades.

KV is usable at module scope because it is scoped to the worker function; a
module-scope read can become stale. `invoke`, `invokeStream`, `jobs.enqueue`,
`crons.upsert`, and `trace.span` require an active handler dispatch and its
per-dispatch lease. Invoke depth is capped at 8. Each channel allows at most 8
open streams, with chunks of at most 256 KiB; cancellation/lease end closes stream state. Frames are at
most 4 MiB, with 32 in-flight calls and bounded pending replies. KV list replies
paginate at about 2 MiB; batches are capped at 100 operations and return
`413 RESULT_TOO_LARGE` if their result exceeds 3 MiB. None of these SDK operations
requires outbound networking on current adapters. Function-authored outbound
HTTP requests still require `network_mode: egress`.

`kv.incr` uses signed 64-bit integers on the host. An invalid stored counter
or an overflowing result fails with status 409 and leaves the entry unchanged.
In Node and TypeScript, keep deltas and results in JavaScript's safe integer
range for exact round trips; the SDK still uses `Number` for both.

A dispatch whose cancellation is observed before lease publication/submission
does not send a request or invalidate its healthy worker. Cancellation after
submission begins still retires the worker; the pre-submission check is not
atomic with cancellation racing the subsequent wire write.

## Trace and log correlation

In the explicit staged IAM composition, emission additionally requires a live
original execution, an execution-only `spans.emit` / `own_execution` grant and a
current-artifact observer. Optional admission may shed rather than queue;
accepted telemetry is not retroactively removed by revoke. No trace-read grant
or normal-serving activation is implied.

Both SDKs expose `trace.span` and `log`. Custom code spans are direct children
of the containing execution, even when code-span calls are nested. SDK logs
carry the execution's span ID, not a currently active custom-span ID. The trace
viewer therefore labels code-span log selection as execution-scoped.

Await Node `trace.span`: it waits for telemetry channel ACK/failure, bounded by
the existing 30-second request deadline including queue wait, before returning
the wrapped value or rethrowing the original error. Telemetry failures are
swallowed; recorded duration covers only the wrapped function. ACK means queued,
not durably stored. This keeps the dispatch lease alive through span submission.

Structured SDK logs are extracted from worker stderr for HTTP, F2F, cron/jobs,
and inbound-webhook invocations. Ordinary stderr and malformed structured
records remain in invocation logs. Structured telemetry is best-effort, not an
audit log. See [Tracing](TRACING.md) for propagation and storage semantics.

## Environment variables

Two sources, merged at spawn time:

1. **Function `env_vars`** — set via `PUT /api/v1/functions/{id}` or
   the dashboard's Editor → Environment variables panel.
2. **Function secrets** — encrypted at rest, set via
   `POST /api/v1/functions/{id}/secrets`. Same env-var contract; the
   only difference is that secret values are AES-256-GCM encrypted in
   the SQLite row.

Both arrive at your handler as `process.env` (Node) or `os.environ`
(Python). Plus a few Orva-provided vars:

| var | what |
|---|---|
| `ORVA_FUNCTION_ID`  | the function's ID (`019df200-7b00-7e00-9c00-aab1cd2e3f40`) |
| `ORVA_FUNCTION_NAME`| the function's name |
| `ORVA_MEMORY_MB`    | the function's declared memory limit |
| `ORVA_TIMEOUT_MS`   | the function's configured timeout — also surfaced as `getRemainingTimeInMillis()` / `get_remaining_time_in_millis()` on the context argument, and as `ctx.timeoutMs` |
| `ORVA_ENTRYPOINT`   | the file the worker **loads**. For a compiled runtime that is the build output (`dist/handler.js`), not the file you authored (`handler.ts`) — see `run_entrypoint` in the TypeScript section. Omitted when the function has no explicit entrypoint |
| `ORVA_EXECUTION_ID` | this invocation's ID — useful for log correlation |

The first five are **spawn-scoped**: a warm worker's environment is fixed when
it is created, so they cannot vary per request. `ORVA_EXECUTION_ID`,
`ORVA_TRACE_ID` and `ORVA_SPAN_ID` are genuinely per-request and are refreshed
by the adapter from the `x-orva-*` request headers on every invocation.

Because the first five are baked in at spawn, changing `timeout_ms`,
`memory_mb`, `cpus`, `env_vars` or `entrypoint` drains the idle workers so
the next spawn picks up the new value.

`entrypoint` used to be the exception: it did not trigger the drain, so the
PUT returned 200 while every warm worker kept serving the old handler
indefinitely. It now behaves like the rest. (It is also validated as a
contained relative path on write — it names a file inside the function's own
code directory, and is read back by `GET /functions/{id}/source`.)

## Filesystem inside the sandbox

```
/                  rootfs (debian-slim with the runtime)
├── code/          bind-mount of versions/<hash>/, READ-ONLY
│   ├── handler.js (or .py) — your code
│   ├── node_modules/ or installed pkgs
│   ├── main.js / main.py — Orva's adapter wrapper (calls your handler)
│   └── .orva-ready
├── tmp/           tmpfs, private to this spawn (writable)
├── usr/, lib/, etc.   from the runtime rootfs
```

Functions can write freely to `/tmp` (it's wiped when the worker exits).
**Cannot** write to `/code` — the bind mount is read-only by design.

## Resource limits

Set via `PUT /api/v1/functions/{id}` (or onboard with `memory_mb` and
`cpus`). Defaults: 64 MB memory, 0.5 CPUs. Both can be overridden at
deploy time.

- Memory cap is **1.5×** the declared `memory_mb` at the cgroup level.
  The 0.5× headroom lets the kernel reclaim via PSI pressure before
  OOM-killing.
- CPU is enforced as bandwidth (`cpu.max`), not affinity — so the
  scheduler can load-balance freely.
- `pids.max` defaults to 32 per spawn. Fork-bombing fails with `EAGAIN`.

## Cold starts vs warm hits

The first invocation after deploy or after a long idle period
spawns a fresh worker. Subsequent invocations land on idle workers from the
pool (~2–15 ms). Measured on a 2-vCPU host with `test/coldstart/coldstart.py`
(trivial handler → a real module graph):

| runtime | trivial | real (40 modules + deps) |
|---|---|---|
| node | ~30–39 ms | ~95–120 ms (module loading dominates) |
| python | ~90 ms | ~96 ms (interpreter start dominates) |

The Python rootfs ships precompiled stdlib bytecode for that number; without it
the adapter took ~460 ms, nearly all of it recompiling stdlib modules the
read-only rootfs could not cache.

Per-function pool sizing uses 60-second stable demand, 6-second burst demand,
queue pressure, service p95, and cold-start p95. You tune only the policy
floor/ceiling via
`PUT /api/v1/pool/config`:

```json
{
  "function_id": "019df200-7b00-7e00-9c00-aab1cd2e3f40",
  "min_warm": 2,
  "max_warm": 32,
  "idle_ttl_seconds": 600,
  "scale_to_zero": false
}
```

See [`docs/CONFIG.md`](CONFIG.md) for everything tunable.

## Deploy checklist

```bash
# 1. Create the function
curl -X POST -H "X-Orva-API-Key: $KEY" -H 'content-type: application/json' \
  http://localhost:8443/api/v1/functions \
  -d '{"name":"my-fn","runtime":"node","memory_mb":128,"cpus":1}'

# 2. Deploy code (inline)
curl -X POST -H "X-Orva-API-Key: $KEY" -H 'content-type: application/json' \
  http://localhost:8443/api/v1/functions/019df200-7b00-7e00-9c00-aab1cd2e3f40/deploy-inline \
  -d '{"code":"module.exports = async () => ({hello:\"world\"});"}'

# 3. Invoke
curl -X POST -H "X-Orva-API-Key: $KEY" \
  http://localhost:8443/fn/xyz \
  -d '{}'
# → {"hello":"world"}
```

For deploys with deps, include `dependencies` (a string with the file
contents):

```bash
curl -X POST -H "X-Orva-API-Key: $KEY" -H 'content-type: application/json' \
  http://localhost:8443/api/v1/functions/019df200-7b00-7e00-9c00-aab1cd2e3f40/deploy-inline \
  -d '{
    "code": "import requests\ndef handler(req): return {\"v\": requests.__version__}",
    "filename": "handler.py",
    "dependencies": "requests==2.31.0\n"
  }'
```
