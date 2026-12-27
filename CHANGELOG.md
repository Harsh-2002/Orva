# Changelog

Notable changes to Orva, newest first.

Orva releases are dated (`vYYYY.MM.DD`), not semver, so "breaking" is called
out explicitly rather than implied by a version bump. **Read the Breaking
section of every release between your current version and the one you are
upgrading to.**

Entries describe what changes *for an operator*. Implementation detail lives in
the commit messages. Only the current release's tag exists — older tags are
pruned with their releases — so use `git log <current-tag>..HEAD` for the
unreleased range, and the sections below as the record for everything before it.

## v2026.12.27

### Security

- Require HTTPS for dashboard OIDC sign-in, always set the Secure flag on its
  browser flow cookie, and keep post-login redirects within the dashboard or
  its MCP authorization routes.

### Upgrade notes

- If you start OIDC sign-in over plain HTTP, use the dashboard's HTTPS address
  and register that exact callback URL with the provider. Local password
  sign-in is unchanged.

### Dependencies

- Update Go and frontend dependencies and the GitHub release publishing action.

## v2026.12.18

### Added

- External OpenID Connect sign-in for the dashboard (for example Pocket ID),
  configured at runtime from Settings → Single sign-on (OIDC) or
  `orva oidc get / set / test`. Local password sign-in remains available as
  break-glass; OIDC requires a local password administrator and a `groups`
  allowlist, encrypts the client secret, enforces discovery/ID-token checks and
  revokes OIDC sessions when provider settings change.

### Changed

- Dependencies refreshed. Go modules update `jsonschema-go` to 0.4.4, Bifrost
  core to 1.20.0, and `golang.org/x/crypto`/`x/term` to 0.61.0/0.49.0 with their
  `x/text`, `x/mod` and `x/tools` transitives. The dashboard updates
  `@lucide/vue` 1.91.0, Vue Router 5.7.1, Vite 8.4.3, ESLint 10.17.0,
  jsdom 31.3.0, PostCSS 8.5.35 and `@codemirror/view` 6.44.3.

## v2026.12.16

- Buffered HTTP function invocations, execution replay, and inbound webhooks
  get a fresh write deadline when the execution response is ready. Cold
  starts and execution no longer consume that budget.
- Legacy enrolled functions show their authored source in the editor again.
  A failed source read now reports an error instead of presenting boilerplate.
- MCP operator catalogs omit inferred output schemas and use shorter
  instructions and tool descriptions; operator list results cache privately
  for 60 seconds.

### Upgrade notes

- Remove `ORVA_MANAGED_WORKLOAD_PARENT` from custom launchers. Orva derives
  `orva.workers` from the current owned budget or its `orva.daemon` leaf.
- Move `ORVA_LOG_LEVEL` and `ORVA_TRUSTED_PROXY` to `serve --log-level`
  and `--trusted-proxy`. Proxy trust is still off by default. A leftover
  variable without its explicit flag causes startup to refuse.
- The HTTP listener accepts either `ORVA_HOST` and `ORVA_PORT` or
  `orva serve --host` and `--port`. Explicit flags take precedence per setting.
  The native installer sets the service's default `ORVA_PORT`; override it
  in a systemd drop-in or `/etc/conf.d/orva`.
- Replace `ORVA_CORS_ORIGINS` with one `orva serve --cors-origin` flag per
  origin. Keep those flags in the destination service configuration so
  same-owner and portable restores keep the local policy. Startup refuses
  a stale environment value without an explicit replacement flag.
- Remove `ORVA_IMAGE` from the server's environment. Compose still accepts it
  for image selection. Health and Build info report the reference linked at
  build time, even when the image is mirrored or retagged.
- Remove `ORVA_PPROF_ADDR`; use `orva serve --pprof-port 6060` for local
  profiling. The listener binds only to `127.0.0.1`.
- Remove `ORVA_SECURE_COOKIES`. Before upgrading an HTTPS deployment, verify
  that its proxy forwards `X-Forwarded-Proto: https` so Orva keeps marking
  browser session cookies `Secure`.

- Remove `ORVA_SESSION_DAYS` from the service environment. Browser session
  lifetime is configured in **Settings → Active sessions**. Saved settings
  and existing expiration timestamps are preserved. Without a saved
  setting, new and refreshed sessions default to seven days.
- Remove `ORVA_CGROUPV2_MOUNT` from old service definitions. It no longer
  selects a cgroup. Managed serving uses its own delegated budget.
- Replace `ORVA_WRITE_TIMEOUT_SEC` with `orva serve --write-timeout` when
  upgrading. For example, use `--write-timeout=90s` for a previous value of
  `90`. The server defaults to `60s`; the repository Compose file passes
  `90s`. The flag requires a positive duration.

## v2026.12.01

### Breaking

- `orva serve` is managed-only. For existing installations, stop the old
  version and follow offline managed enrollment before starting the new
  daemon. `ORVA_SERVING_MODE` is no longer read. Fresh installs provision
  managed state on first boot and use dashboard onboarding.

### Fixed

- The Alpine/OpenRC installer delegates a cgroup-v2 budget to the service
  account before starting managed Orva.
- Managed enrollment retains egress mode and managed workers use the compiled
  firewall policy.
- Managed serving honors browser origin, proxy and session settings, and serves
  the OAuth discovery, consent, issuance and refresh endpoints used by MCP clients.
- Default uninstall preserves the host witness with retained data so a reinstall
  can still open the sealed stores. `--purge` removes both.
- Managed serving uses the normal CPU-scaled invocation limit, so the
  eight-hop function call limit is reachable without exhausting host slots.
- Docker recreation on the same boot can recover after the old cgroup path
  disappears, when the witness authenticates the old path and host mount.

### Upgrade notes

- Remove `ORVA_MANAGED_NODE_GENERATION` and `ORVA_MANAGED_PYTHON_GENERATION`
  from the service configuration. The daemon always uses recorded sealed
  runtime generations or seals a trusted installed runtime when one is missing.
- Remove `ORVA_MAX_BODY_BYTES` and `ORVA_SECCOMP_POLICY`. The managed server
  already uses a fixed HTTP body cap and runtime-specific worker seccomp with
  per-function egress syscall allowances.

## v2026.11.30

### Breaking

- The SDK no longer uses internal HTTP, and `orva chat` has been removed.
  Dashboard Chat remains available. Upgrade the server, runtime adapters and
  SDK together; an SDK-enabled function cannot start with an old adapter.
- In default serving mode, the upgrade preserves existing SDK access by
  enabling it once for existing egress functions. New functions need explicit
  SDK permission, even when egress is enabled. Upgrading does not enroll an
  instance in managed IAM.

### Changed

- Dependencies refreshed to their latest releases. The module now requires Go
  1.27.4 (which fixes a net/http `MaxBytesReader` header race); the Docker image
  and CI already track the latest 1.27 release. Go modules include Bifrost 1.16.0
  with upstream mcp-go 1.6.0 (no fork), sqlite 1.63.0 and the `golang.org/x`
  modules. The dashboard's lucide, vue, vitest and autoprefixer and its
  postcss-selector-parser, glob and minimatch overrides are current, and CI scans
  with govulncheck 1.10.0. Building from source needs Go 1.27.4 or newer.

### Added

- Managed deployments build npm and pip dependencies and compile TypeScript in
  the owned sandbox. Supported legacy deployments can enroll with their
  dependencies; portable restore rebuilds them from the retained source and
  needs access to their registries.

### Fixed

- `orva backup download` honors a positional output path, and `orva logs`
  distinguishes an existing execution with no logs from a missing execution.
- Default-mode jobs can reuse an idempotency key after the enqueue request's
  window expires, without deleting the historical job.
- Dashboard setup lets API-first operators enter an existing admin API key
  when the server requires proof of control. Fresh installs still need no key.
- Default serving reports its mode to the dashboard without an expected 404.
  Settings keeps long build identifiers visible on phones, and Schedules
  uses the same Refresh control as Jobs.
- `orva deploy` now rejects an unsupported or mismatched runtime before
  uploading, rather than claiming it changed the runtime of an existing
  function. Default-mode tarball deploys now warn when they detect a disabled
  SDK import in the configured entrypoint.
- `orva secrets set` and `delete` now work on a managed server. They previously
  called legacy routes it does not serve. They change the secret against the
  function's current revisions, refuse without retrying if it changed meanwhile,
  and leave installation explicit; `--install` installs the new configuration in
  the same command without approving permissions.
- Compare deployments in managed mode now reads retained sealed source in the
  dashboard and `orva diff`, without installing or approving either version.
- The Chat/MCP `system_vacuum` tool now reads the WAL checkpoint's busy result
  and stops before `VACUUM` when an active reader blocks it; previously it
  discarded the result and compacted a stale WAL while reporting success. A
  compaction pass is now exclusive per instance across REST, the dashboard, the
  CLI and MCP, so concurrent callers are refused rather than queued.
  The checkpoint and `VACUUM` share one connection.

- Background job retries are now conditional: only a failed job is reopened.
  A pending job is an idempotent no-op; running and succeeded jobs return
  `409 CONFLICT` (MCP reports a clear error). A persisted per-claim token stops
  a late attempt from overwriting a retried or reclaimed job, and terminal job
  events fire only after the outcome commits. Legitimate work that outlives the
  30-minute lease is protected while this process owns it; rows left by a
  restart still wait for that lease rather than replaying immediately.

- Default cron runs now claim the exact due occurrence and its configuration
  revision before dispatch, then advance `next_run_at` in that committed write.
  An edit that lands before the claim invalidates the tick's stale snapshot.
  A payload-only edit leaves a due occurrence eligible on a later tick.
  Payload-only edits, and disables
  that do not change the timetable, preserve the stored `next_run_at` instead of
  writing a stale value back; expression/timezone changes and re-enables still
  recompute a future time, and REST/MCP edit responses return the occurrence
  actually stored. SDK `crons.upsert` preserves the occurrence when it
  re-registers the same enabled timetable. Completion records only the run
  outcome; it never rewrites the schedule. Managed cron scheduling is unchanged.

- KV `incr` counters are bounded to signed 64-bit integers. A stored value
  outside that range (bare or JSON-string form) and an increment that would
  overflow on either side now return `409 KV_INCR_FAILED` and leave the value,
  TTL and timestamps untouched; `MinInt64` is stored correctly. Those cases
  previously wrapped silently, and the minimum value was persisted as invalid
  JSON (`-`). Overwrite affected keys with the intended integer; they are not
  repaired automatically.

- Managed mode now applies the egress policy to function workers; egress
  functions previously could not start. Policy changes rotate warm egress
  workers without uninstalling the function or changing its IAM state.
  The dashboard's Egress page is available to administrators.

### Managed operator parity

- The managed composition now mounts the operator surfaces the normal server
  has: executions (list, get, logs, captured request, delete, bulk delete),
  replay, traces, activity, the `/api/v1/events` stream, system health, metrics,
  storage and vacuum, API keys, OAuth connected apps, browser sessions and
  channels, and dashboard Chat. Health and `/metrics` stay unauthenticated,
  as before.
- The managed dashboard Editor lists secret names and saves secret changes
  through the managed configuration routes. Deploy uses the draft's original
  configuration revision and stops on a conflict. Builds require a separate
  **Install build** action; permissions review is separate from installation.
  Configure settings, environment, and secrets after installing the first build.
  Managed deployment does not save the description.
- Managed routes require exactly the permission the normal server requires:
  `read` for GET, `write` for other methods, `admin` for keys, channels, the AI
  assistant, backup, storage and vacuum. Deployment publication, creation,
  deletion, jobs, cron, IAM and history still require live admin authority at
  commit, so a key with only `write` is now admitted to those routes' front gate
  and refused by the service. An `admin`-only key (no `read`) is accepted on
  admin routes.
- Replay runs only through the managed pool: the acquired Factory must match the
  function's current version (`409 NOT_ACTIVE` otherwise) and supplies the
  timeout. The managed server now loads the replay-capture setting at start, so
  managed invocations store their request bodies (sensitive headers redacted);
  set `replay_capture_enabled` to `0` to stop that.
- Managed channel tokens are accepted at `/mcp` as an invoke-only catalog that
  dispatches through managed admission. Admission is not approval: an installed
  but unreviewed function still runs its handler (protected SDK operations stay
  denied until review), so bundle only functions agents should be able to run.
  The managed MCP and Chat catalog grows from 47/13 to 82/25 tools
  (all-permissions / read-only key); it adds `replay_execution`,
  `list_activity` and read-only `list_channels` and `get_channel`, and now
  includes the API-key and operator KV tools. Managed KV tools recheck their
  required read or write tier on every call. The normal catalog is unchanged
  (73/28).
- Managed MCP and Chat expose six sandbox firewall and DNS tools. Each call
  rechecks live `admin` permission. DNS edits validate the full request before
  replacing the settings together, and share validation with REST.
- Managed MCP and Chat can list, save, delete, and run saved request fixtures.
  Each call rechecks its live permission tier. `test_function_with_fixture`
  requires `invoke` and dispatches only the installed managed function. It
  does not approve permissions or change the saved preset.
- Managed Chat uses only the managed tool catalog. Model discovery and Chat
  turns do not contact providers until the instance has a compiled egress
  policy. Settings and conversation history remain available.
- Eligible managed requests queue best-effort activity rows, attributed to the
  key or session when resolved. Routine successful polling and feed requests
  are excluded, and writer pressure can drop rows.
- `invoke_function` and channel tools now return an error when the invocation
  failed before any response was written, instead of an empty `200` result.
  This applies to the normal server too.
- Managed REST now supports outbound webhook subscription and delivery
  management. Test and retry queue delivery records; managed mode does not
  send them. The MCP and Chat catalogs are unchanged.
- Managed REST and `orva functions purge-cache` can clear a function's
  dependency cache without touching its installed deployment.
- The managed dashboard can change the current account password with a
  same-origin session. The calling session stays signed in.
- `orva pool get/set` and the corresponding REST routes work in managed
  mode. Admin writes rotate active workers without reinstalling the function,
  changing its permissions, or giving running requests extra concurrency.
- Not yet on the managed composition: legacy secret routes, outbound webhook
  delivery, and
  the OAuth authorization server. `GET /api/v1/system/storage` reports the plain
  data directory only, not sealed artifact stores.

### Upgrade notes

- Refresh older runtime packages before managed enrollment. The current
  native and Docker packages omit known dangling packaging links that
  prevented enrollment.

- Legacy restore still returns HTTP 200, but now reports `restore_pending`.
  The next server start applies it. Do not downgrade with a pending restore.
  The previous files are retained in a private displaced-state directory,
  not as `orva.db.before-restore-*`; see the recovery runbook.

- Legacy restore now refuses WAL-mode archives, archived SQLite sidecars,
  unsafe function paths and a live rollback journal. Use an Orva backup
  archive rather than a raw SQLite copy; recover a hot journal before retrying.

- In default mode, `next_run_at` advances before dispatch, not at completion.
  A crash after the claim can consume an occurrence without a run. Downtime
  still folds missed occurrences into the next future time without replay;
  there is no exactly-once or power-loss guarantee.
- Default-mode `retry_job` and `POST /api/v1/jobs/{id}/retry` no longer reopen
  running or succeeded jobs. To run completed work again, enqueue a new job.
  Retrying an already-pending job no longer changes when it will run.
- Fresh managed startup seals each installed Node or Python rootfs and records
  it before moving to the next. Existing selections are preserved and checked
  in the sealed store. Startup refuses if no runtime is available or a selected
  generation is missing or invalid. An unsafe tree reports the path and rule;
  ownership and writable-mode refusals also suggest a permission repair.
- Managed backups use portable v2. Download with `orva backup download`
  and use the stopped server binary's `orva managed restore --archive FILE
  --confirm` on the independently provisioned destination, not the legacy
  online restore command. Cross-host restore clears approval and unpublishes
  public exposures.
- Legacy instances remain legacy on upgrade. To opt in to managed serving,
  back up and stop the instance, run `orva managed enroll --dry-run`, then
  apply the reviewed plan explicitly. No SDK grants or standing authority
  carry over. Only current supported deployments are rebuilt; older sources
  remain offline and unsupported functions require explicit exclusion.
- The AI assistant no longer stores one-time credentials it mints. API keys,
  outbound webhook secrets and inbound webhook secrets created through Chat
  appear only in that turn's live result; stored history and later model
  requests show a placeholder (the Markdown export never includes tool
  results). Copy the value before reloading or leaving Chat. On the first boot
  after upgrading, a best-effort migration also replaces one-time credentials
  already stored in Chat history with the placeholder: the audit rows, each call's own
  tool message (a field only if it holds the credential; replaced whole if the
  result was malformed JSON and the call id matches unambiguously, otherwise left
  and counted) and exact copies of the value elsewhere in the same conversation
  (messages, thinking, later tool arguments and results including failed ones, the
  title; whole strings only, never part of a longer token). Each boot is bounded to
  10,000 rows read and 10,000 rewritten (a batch's minting-call results and their
  tool messages, at most 100 rows, are always rewritten together, so a boot may
  exceed that by those rows) and
  resumes where it stopped, so a large history can take several boots. It cannot reach logs, exports, backups or
  provider-side logs, and does not guarantee every copy is removed: rotate any API
  key or webhook secret that was ever shown in Chat.
- `orva serve` holds an exclusive data-directory lock. Legacy directories
  without a mode file still support group write access and symlinked directory
  paths. Legacy startup exits 78 (`EX_CONFIG`) before opening SQLite if it
  cannot take the lock or finds an unexpected mode, tombstone or assertion.
  Managed serving remains explicit opt-in via the durable mode record and
  retains stricter directory checks. It needs a separately provisioned witness
  and a delegated cgroup-v2 budget. Same-boot daemon restarts fence intact
  epochs or recover when the manager removes both the epoch and its recorded
  parent and recreates the service/container at the same path. Partial
  removal, absent authenticated parent identities when a group is gone,
  changed paths, and witness mismatches still exit 78. Older references
  require exact same-boot fencing until retired or a verified cold recovery.
  Native uninstall destroys
  the standard witness even if data is retained; the sealed stores then
  become unrecoverable on that host. New systemd units do not restart on 78.

### Managed queued IAM publication

- Managed REST and MCP use queued capture/publication, also shared by the
  optional in-product AI adapter.
  New output publishes inactive review-required DENY, followed by separate
  fresh Factory installation and review. Legacy filesystem mixing and
  automatic resume remain unsupported.

### Fixed

- Python SDK concurrent first use no longer reports an unavailable channel while
  another thread is initializing it. Missing/invalid channels still fail closed;
  no transport fallback or permission change is introduced.

### Managed exposure controls in the dashboard and CLI (managed mode only)

- The dashboard gains a **Routes** page and a managed **Inbound webhooks** view,
  both reachable only when `/api/v1/iam/capabilities` reports `managed: true`.
  Each lists the mapping's version and publication state, and every create,
  rebind, update, pause/resume and delete reads the mapping and its owner
  authority immediately before writing. A `409` keeps the operator's draft and
  refreshes the list instead of retrying; a `403` renders the view read-only.
  The inbound signing secret is shown once, on create, with a copy-now note.
  Non-managed servers keep their existing views unchanged.
- `orva routes` and `orva webhooks inbound` detect a managed server and send the
  exact CAS body read first. There, the owner must be the function's exact
  lowercase UUID — names are not resolved — and a `409` is never retried.
  New `orva webhooks inbound update`; `--expected-version` on `routes set`,
  `routes delete`, `webhooks inbound update` and `webhooks inbound delete`
  overrides the version token just read (deliberately failing a stale CAS),
  while the authority tokens always come from the read. `routes list` and
  `webhooks inbound list` add version and published columns on a managed server.
- These are public-exposure edits only: policy revision, authority epoch,
  artifact approval, grant sources and the current Factory are preserved.

### Internal cron controls and UI (not activated)

- Adds opt-in HTTP, compiled CLI, external-MCP/shared-AI controls and schedule
  authority/source/reason/revision UI over the existing cron service.
- **Future breaking cut-over requirement:** durable cron mutations require admin
  and exact decimal configuration/authority CAS; delete also requires explicit
  confirmation. Inspection remains read-gated. Normal router/catalog/schema
  defaults remain unchanged; restore/adoption/deleted-target retention are HOLDs.

### Internal IAM cron core (not activated)

- Adds independent opt-in leased self-cron registration, host provenance,
  standing and acquired-worker admission, revision-CAS stale-firing rejection,
  suspension and future-only admin-service resume. Normal boot/routes/catalog
  and existing jobs-only options are unchanged.
- **Future cut-over requirement:** cron management must be admin-gated, with live
  credential checks; historical cron rows quarantine. Public management controls,
  UI, restore/adoption and retained deleted-target history are still pending.

### Internal IAM jobs fixture (not activated)

- Adds opt-in provenance-scoped jobs, current standing/acquired-worker admission,
  suspension, and explicit admin resume through the Jobs UI, CLI and shared
  external-MCP/AI registry. Normal router construction and boot migration remain off.
- **Future breaking cut-over requirement:** IAM jobs enqueue/retry/resume/delete
  require admin rather than write. Existing function-origin work retains its
  original rights on retry; key expiry does not revoke accepted operator work.
  Legacy hints need review and unknown origins quarantine. No production upgrade
  procedure is enabled yet. Cron, adoption/reissue, restore and retained
  deleted-target history remain pending.

### Removed

- Removed the `orva chat` CLI command. The dashboard AI assistant and server-side
  AI/MCP interfaces are unchanged.

### Upgrade notes

- Awaited Node `trace.span` now waits for its bounded telemetry channel request
  before completing, preventing handler return from racing lease revocation.
  Submission may add latency up to the existing 30-second request deadline
  (including queue wait); wrapped values/errors are unchanged and telemetry
  failures remain swallowed. ACK confirms queueing, not durable storage. Refresh
  runtime adapters together with the server when upgrading.

### Added

- Staged metadata-only history inspection, explicit fresh-work reissue and
  audited purge through shared UI, CLI and MCP/AI adapters. Normal server routes,
  catalogs and boot schemas remain inactive pending coordinated IAM cut-over.

- Staged reusable-policy management: immutable version pins, source-aware
  Permissions components, `orva iam` commands and shared MCP/AI adapters.
  These require internal service wiring; normal servers do not expose IAM
  routes/tools or initialize IAM schemas. Existing SDK permissions remain
  unchanged until the coordinated cut-over.

- Current Node and Python adapters automatically route KV, function
  invoke/streaming, jobs, cron updates, and custom spans over an inherited
  per-worker SDK channel when the function's explicit `sdk` permission is enabled.
  These calls work in `network_mode: none`; outbound network requests from
  function code still require egress.

### Upgrade notes

- **SDK permission is now explicit.** New functions default to `sdk: false`,
  including egress functions. Enable SDK access separately for handlers using
  Orva KV, calls, jobs, cron declarations or custom spans. Existing egress
  functions are enabled once during migration; existing none-mode functions
  are not. Explicitly revoking SDK access hard-drains their workers and is
  preserved on restart. Outbound networking and public invocation auth are
  unchanged.

- **Channel-only SDK cut-over.** Refresh the server and runtime adapters
  together. SDK-enabled functions now require a compatible inherited channel;
  older adapters fail explicitly instead of falling back to HTTP. The former
  internal SDK routes, worker tokens/base URL, `ORVA_INTERNAL_API_BASE` and
  firewall control-plane exemption are removed. Public operator APIs remain
  available with their normal authentication.

### Fixed

- Closing a Node SDK stream iterator while its open request is pending now
  closes the handle when it arrives, instead of retaining it until lease end.
- Completing or failing an older deployment no longer overwrites configuration
  changes accepted while it was building, including revoked SDK permission,
  authentication settings and environment values. Changed runtime or entrypoint
  inputs invalidate the older build instead of activating it.
- Function-to-function recursion through `orva.invoke` is now bounded even when
  a function omits or forges the call-depth header. The depth is tracked by the
  host on each execution instead of being read from the caller's request, so a
  function calling itself is stopped at the maximum depth (8) with
  `507 MAX_CALL_DEPTH` rather than exhausting the warm pool.
- `DELETE /api/v1/functions/{id}` answered an empty reply for a function whose
  delete took longer than the server's write timeout (120 s by default): the
  delete finished and was logged as 200, but the connection had already been
  closed, so `orva functions delete` and the API saw a failure. It now holds the
  reply open however long the delete takes (the delete still runs detached from
  the request).
- Compare versions (dashboard) showed a misleading diff. The editor's character
  diff has a small default budget and, past it, marked the whole changed range
  as replaced, so lines identical in both versions were highlighted and a
  3,000-line file with a third of its lines edited showed 2,999 changed lines
  (unbounded, the same diff took about 15 s). It now diffs whole lines first and
  refines inside the changed lines only (about 100 ms on that file). The look now
  follows GitHub: added and removed lines carry a flat tint and a `+`/`-` marker
  column, code keeps its full contrast, and word-level marks appear only inside
  lines that were edited (before, every added line also had a second highlight
  box over its text, and removed-side marks could be green). Whitespace-only
  edits are shown by the line tint alone. In the phone-width unified view a
  removed block shows its `-` marker on its first row only.
- Compare versions kept the previous function's data when you opened another
  function's compare page from inside the dashboard: it compared with the old
  function's id ("deployment belongs to a different function"), and Rollback
  would have acted on the wrong function. The page now reloads for the function
  in the address.
- `GET /api/v1/functions/{id}/diff?format=unified` (and so `orva diff`) wrote a
  wrong new-side start in every hunk after the first, for example `+10` where
  `+17` is correct, so the output could not be applied with `patch`. The hunk
  headers now match `diff -u`.
- CLI: `orva backup` (download), `orva backup restore` (upload), `orva deploy`
  (archive upload) and `orva system vacuum` were cut off by the client's
  120-second limit, which covers the whole request including the body. A large
  backup failed part-way, a slow upload failed while the server carried on, and
  a long VACUUM reported a timeout. They now run without an overall limit
  (Ctrl-C still stops them), and a failed backup download removes its partial
  file instead of leaving something that looks like an archive.
- CLI: requests sent without a timeout (streamed invoke, `orva logs --follow`,
  `orva chat`, `orva activity`, and the commands above) did not apply the
  redirect guard that stops the API key header being sent to another host.
  A redirect to a different host now drops it on those requests too.
- `orva functions delete` no longer fails with a client timeout on a function
  with a large history. The server now removes such a function in batches and
  answers when it is finished, which can take longer than the CLI's 120-second
  request limit; the CLI reported a failure while the delete carried on. It now
  waits without a limit, says so, and treats Ctrl-C as "stop waiting" (the
  delete continues on the server; run the command again to resume or confirm).
- Deleting a function with a large history no longer stops every other
  function's writes. `DeleteFunction` removed all of a function's executions in
  one transaction on the database's only write connection, so deleting a
  function with about 2 million executions held that connection for over a
  minute and requests were rejected with `429 STORAGE_BACKPRESSURE`. It now marks
  the function `deleting` and removes executions (with their logs, requests and
  spans), KV rows, jobs and build logs in batches of 500 with a 20 ms pause, then
  deletes the row in one short transaction. Measured on a throwaway database with
  200,000 executions, 100,000 KV rows and 50,000 jobs: the old code let 1
  probe write through with a worst wait of 8.0 s; the new code let 6,838
  through with a worst wait of 46 ms, in 23 s rather than 8 s.
  Measured under load in a VM (800 requests/s on another function, a 300,000
  execution function deleted at +20 s, WAL checkpointed first, three alternating
  repeats): the old release served 615 of 800 requests/s with 600
  `STORAGE_BACKPRESSURE` rejections, a p99 of 85-94 ms and a worst of 3.1 s,
  and deleted in 18 s; the chunked delete served all 800/s with no rejections, a
  p99 of 20-21 ms and a worst of 270 ms, and took 143 s. Best-effort telemetry
  (spans and log entries) was shed during the delete (about 4,100-6,800 of
  roughly 48,000 rows); request handling and execution records were not.
  **Upgrade notes:** a function being deleted now has `status: "deleting"`;
  `PUT`, rollback and redeploy return `409 CONFLICT` for it, and cron and jobs do
  not fire. The `DELETE` call is still synchronous and still answers 200, but may
  run for minutes on a very large function (it is not cancelled when the client
  gives up; repeat it to resume, and the server resumes it at startup). The MCP
  `delete_function` tool now takes the same per-function lock as the HTTP call
  and removes the function's code and build cache, which it previously left
  behind.
- The daily execution-history purge and the 5-minute KV expiry sweep had the
  same flaw as the activity sweep: each ran as one unbounded `DELETE` on the
  database's only write connection, which also carries the execution-record
  writer. At scale a purge removes a whole day of history in one statement
  (tens of millions of rows at 1,200 requests/s), and the first purge on an
  instance with a long history is larger still, so writes stopped for the
  duration and requests were rejected with `429 STORAGE_BACKPRESSURE`. Both now
  delete in bounded batches of 500 with a 20 ms pause. Each purge batch is one
  transaction (an execution's children go with it), so the database stays
  consistent if the process stops mid-purge, and the purge now stops at
  shutdown. Measured on a 200,000-row throwaway database: the old purge held the
  writer for up to 2.8 s and let 6 writes through; the new one let 3,909
  through with a worst wait of 39 ms. It takes about twice as long end to end
  (17 s versus 9 s there), well inside the 24 h interval. The retention warning
  now reports the number of executions actually deleted; it no longer includes
  a `remaining` count, because a before/after `COUNT(*)` is wrong while writes
  continue and expensive on a large table. `DeleteFunction` on a function with
  millions of executions is still one transaction and is not changed here.
- Every 5 minutes the activity-log retention sweep deleted everything past the
  50,000-row cap in a single statement on the database's only write connection,
  which also carries the execution-record writer. At about 1,200 requests/s that
  was roughly 310,000 rows and froze the writer for 3-5 s on every sweep (11 of
  11 observed ticks); the queue then filled and requests were rejected with
  `429 STORAGE_BACKPRESSURE` while the worker pool sat idle. The sweep now
  deletes 1,000 rows at a time with a short pause and stops on shutdown, so it
  no longer blocks writes: no freeze occurred on any of 12 sweep ticks across
  two 30-minute runs. Retention behaviour is unchanged. Only 1,200 requests/s was
  measured; a lower rate leaves fewer rows to delete per sweep, so a shorter
  stall is expected but was not tested. `PurgeOldExecutions`, `DeleteFunction` and the KV sweep still run as
  single statements and can hold the writer similarly on very large tables.
- A function's stderr, including `orva.log.*` structured logs, was silently
  lost for a large share of invocations (about 28% in a 400-request test on a
  2-vCPU guest). The adapter's response and its stderr travel on separate pipes,
  so the host could read the reply before the output written ahead of it, and
  those bytes were then skipped by the next request. Adapters now write an
  end-of-record marker to stderr before each terminal frame and the host waits
  for it (bounded to 250 ms, and only when the adapter advertises it), then
  strips it. Handler output is unchanged byte for byte. This affected HTTP
  invocations as much as function-to-function, job, cron and webhook runs.

### Changed

- Dashboard: a function now opens in **View** mode (read-only code; Reset, Deploy,
  Rollback and the Settings/Env/Deps/Secrets items are hidden, and Cmd/Ctrl-S does
  nothing). **Edit** is an explicit `View | Edit` switch next to the name, mirrored
  in the address as `?mode=edit`, and `/functions/new` is always edit. Switching
  back to View with unsaved changes asks before discarding them. The pencil on the
  Functions list opens a function directly in Edit.
- Dashboard: lists are clickable where they have a destination. On the Functions
  list the whole row or card opens the function and the name is a real link (the
  pencil was the only way in); Channels and Cron schedules open their editor from
  the name or the row. Copy buttons, checkboxes and selecting an id still behave
  as before, and Cmd/Ctrl-click opens a new tab.
- Dashboard: the Compare versions layout switch (Side by side / Unified) is a
  bordered segmented control with icons instead of a lowercase caption that did
  not look clickable. It is a shared `SegmentedControl` (radio semantics, arrow
  keys) that the View/Edit switch also uses.
- Trace diagnostics now distinguish execution-level log correlation from code
  spans. Structured SDK logs from function-to-function calls, cron/jobs, and
  inbound webhooks are collected alongside HTTP logs; ordinary stderr remains
  available in invocation details. Historical missing logs are not recovered.
- The trace waterfall adds a shared time ruler, focus/zoom controls and visible
  cold-start/status labels. Zero-duration spans use markers and bars stay inside
  the selected time window. Trace navigation ignores stale responses; active
  detail views refresh to include delayed child executions.

- The Python rootfs now ships precompiled standard-library bytecode, avoiding
  repeated source compilation on its read-only runtime mount. Cold-start savings
  depend on the workload. Interpreter identity and dependency-cache keys are
  unchanged; rootfs content has a separate revision shared by Docker and native
  construction.

### Upgrade notes

- The server binary and runtime adapters must be upgraded together. Docker
  refreshes adapters on start; on bare metal re-run the installer to update
  the runtime trees and adapters. For a development binary swap with existing
  runtime trees, run the new binary's `orva setup` before starting it.
- Docker: pull the new image and recreate the container. The entrypoint now
  compares both interpreter and rootfs content revision, so existing volumes
  without a revision refresh once even when Python's version is unchanged.
  Later starts with matching identities do not recopy the runtimes. Both runtimes
  gain revision metadata; Node's runtime contents are otherwise unchanged.
- Bare metal: re-run `install.sh` to replace the rootfs alongside the binary.
  A binary-only `orva upgrade` does not install the precompiled bytecode.

## v2026.11.07

### Upgrade notes

- Dependency updates only; nothing to do on upgrade. `golang.org/x/net` moves to
  v0.62.0, Bifrost to 1.14.1, sqlite to 1.61.1, and the dashboard's lucide,
  axios, eslint, autoprefixer and postcss to their latest patch/minor releases.
- The Go vulnerability gate now carries one expiring exception, GO-2026-6911
  (`mark3labs/mcp-go` redirect SSRF). Orva does not use the affected MCP client
  code, a test enforces that, and the gate still fails on any other reachable
  finding. Details and the removal condition are in `docs/SECURITY.md`.

## v2026.11.03

### Breaking

- **The function runtimes moved to the latest stable versions: `node` is now
  Node.js 26 (current LTS) and `python` is Python 3.15.** Node.js 24 and Python
  3.14 are no longer provided. Plain code, pure-Python and pure-JavaScript
  dependencies, and packages on a stable ABI (`abi3`, N-API) keep working
  unchanged. Dependencies are installed into each function's version directory,
  so **compiled packages and native Node addons built for the old runtime do not
  load on the new one** until the function is redeployed. Importing the package
  at the top of the handler fails the worker before it is ready: both runtimes
  return `502 WORKER_CRASHED`, with the package's `ImportError` (Python) or
  `Module did not self-register` / `was compiled against a different Node.js
  version` (Node) in the execution's stderr. Requiring the package inside the
  handler instead returns `500` with that message. Python 3.15 is new, so a package that has not published a
  Python 3.15 wheel cannot be installed yet (pip runs wheel-only). On
  3 November 2026, of the 300 most-downloaded PyPI packages, 292 install
  wheel-only on 3.15 (296 on 3.14). The four that work on 3.14 but not yet on
  3.15 are PyYAML, zstandard, snowflake-connector-python and onnxruntime; the
  other four (ruff, uv, playwright, watchdog) are not wheel-installable on any
  Python version. Until the four publish, use a pure-Python alternative or pin
  the dependency.

### Upgrade notes

- After upgrading, redeploy every function that has compiled dependencies. The
  version hash now covers the runtime, so redeploying unchanged source rebuilds
  its dependencies on the new runtime; before this release an identical redeploy
  reused the old build and could not fix it. A rollback to a deployment built
  before the upgrade brings the old dependencies back. See
  `docs/OPERATIONS.md` ("some functions fail right after a runtime upgrade").
- Docker: pull the new image and recreate the container. The entrypoint moves
  the volume's runtimes to the image's on first start; no manual step.
- Bare-metal installs: re-run `install.sh`. It replaces the runtime rootfs
  together with the binary, and it applies the user-namespace probe and unit
  hardening fixes listed below. `orva upgrade` from the previous release
  replaces only the binary, so functions would stay on Node.js 24 and
  Python 3.14 until the installer runs; from this release on it refuses a
  binary-only upgrade when the installed rootfs belongs to a different release.

### Changed

- The container image no longer installs `nodejs`, `npm`, or `python3-pip` in
  the final stage. Nothing in the daemon, entrypoint, or CLI uses them: builds
  run `npm`/`pip` from inside the runtime rootfs jail. Measured on Debian 13,
  the three packages and their unique dependencies add **223 MB installed**
  (~75 MB of the published image's compressed layers).
- The Node runtime rootfs is stripped at build time. The upstream binary ships
  full symbols; removing them saves **17 MiB** per rootfs (126.9 MB → 108.7 MB)
  and was verified to still run JavaScript. JavaScript stack traces are
  unaffected; only native frame names in a core dump are lost.
- The dashboard now builds with Node 26 (current LTS) in the Dockerfile, CI and
  the release workflow, and building the server from source needs Node 26.
  Go stays on 1.27.3, already the latest stable.
- Runtime versions now come from one place in Go (`sandbox.NodeMajor` and
  `sandbox.PythonMinor`) and `TestRuntimeVersionsAgree` fails the build when the
  Dockerfile, `build-rootfs.sh`, the CI Python pin, the docs or the dashboard
  disagree with it. The Dockerfile prunes `python3.*` rather than a hard-coded
  minor version.

### Fixed

- The Python dependency install no longer pins `--platform manylinux2014_*`,
  `--python-version` or `--implementation`. pip runs on the rootfs's own
  interpreter and now detects its tags itself. The pinned tag hid every wheel
  newer than manylinux2014, so numpy, pandas, scipy, pillow, scikit-learn,
  pyarrow, torch and others failed with "no matching distribution", or an older
  release that still had a matching wheel was installed without warning. The
  new selection is a superset of the old one, and it also follows the host
  architecture.
- Container volumes never received a new runtime. The entrypoint seeded a
  volume's rootfs only when it was empty and otherwise refreshed just the
  adapters, so an image upgrade left an existing volume on its old Node and
  Python indefinitely, and interpreter security fixes never reached it. Each
  rootfs now carries a `.orva-runtime` stamp written from the real interpreter,
  and the entrypoint replaces a volume's runtime whenever the stamp differs from
  the image's (copying to a sibling directory first, so an interrupted refresh
  keeps the working one). The first start after this upgrade copies the two
  runtimes into the volume.
- Redeploying unchanged source after a runtime change now rebuilds the
  dependencies. The version hash used to cover only the source, so the build
  cache reused the old version directory and there was no way to rebuild short
  of editing the code.
- `docs/API.md` showed `"dependencies": "lodash@^4.17.21"` for `deploy-inline`.
  The field is written verbatim as the dependency file, so for `node` it must be
  a `package.json` document; the example produced an invalid `package.json`.
- `orva upgrade` refuses a binary-only upgrade on a bare-metal server when any
  installed runtime rootfs carries a different release stamp, because the
  adapter protocol moves with the binary and a mismatch makes every invocation
  time out. It checks both runtimes and finds the data directory from
  `--data-dir`, `ORVA_DATA_DIR`, the record `install.sh` writes to
  `/etc/orva/install.conf`, or the service unit. The refusal names every stale
  runtime and points at `install.sh`; `--force` still replaces only the binary.
  The container path is unaffected (no stamp; `entrypoint.sh` refreshes the
  rootfs from the image). `orva upgrade --check` applies the same test, so it no
  longer recommends running `orva upgrade` when that run would be refused.
- The generated uninstaller removes the directory that held the install record
  rather than assuming `/etc/orva`, which matters when `ORVA_INSTALL_RECORD` is
  overridden.
- Creating a channel, or replacing its function set, with a `function_ids` entry
  that does not exist now returns 400 `INVALID_FUNCTION` naming the missing id.
  A single unknown id used to return 500 `INTERNAL` because the tool-name check
  skips fewer than two ids, and with several ids the 400 carried the raw database
  text (`sql: no rows in result set`). A real database error is now a 500 instead
  of a mislabelled 400. An id listed twice now returns 400 `VALIDATION` instead
  of 500 `INTERNAL`.
- `TestErrorCatalogMatchesHandlers` fails the build when a REST handler emits an
  error code with no row in `docs/ERRORS.md`, or a row has no emitter.
- `docs/ERRORS.md` now states how a timeout or crash is reported on each invoke
  path: `TIMEOUT` / `WORKER_CRASHED` on `/fn` and custom routes, `TIMEOUT` /
  `REPLAY_FAILED` on replay, and `INVOKE_FAILED` on function-to-function and
  inbound-webhook calls. It also catalogs `REPLAY_FAILED`, which was missing.
- Frontend dependency audit is clean again after advisories landed post-release.
  `follow-redirects` moves to 1.16.2 (GHSA-mrwp-f3q8-3g9p), and `overrides` pin
  `minimatch` 11.0.3 (GHSA-g3hv-75wg-m249) and `glob` 14.0.3
  (GHSA-3g3m-2fjr-6pw4) because ESLint, editorconfig and js-beautify still
  request the vulnerable major ranges upstream. No advisory is suppressed.
- The bare-metal installer now probes unprivileged user namespaces with a
  **capability-free** nsjail and applies `setcap` only when that probe fails.
  It previously applied the file capabilities first, which makes nsjail's
  `setgroups` setup fail and silently pins a capable host to the capability
  fallback. On such hosts functions ran as the service UID with no UID
  boundary, and the unit kept a five-entry capability bounding set. Selecting
  user namespaces now also writes an empty `CapabilityBoundingSet`. The unit
  keeps `NoNewPrivileges=false` in that mode: systemd applies `ProtectSystem` as
  a read-only mount and combining it with NNP makes nsjail's own read-only bind
  fail (EPERM), which breaks deploys while invokes still succeed. Re-run the
  installer to pick this up; a drop-in that pins `ORVA_DISABLE_USERNS` is
  reported, not deleted.
- `docs/SECURITY.md` no longer claims that inside UID 0 maps to `nobody`, that
  `CapBnd` is always zero, or that `--rlimit_as max` bounds memory. The first
  two depend on the deployment mode; the third only preserves a hard limit the
  service user already had, and the shipped unit leaves it unlimited.

## v2026.10.25

### Changed

- Dependency refresh supersedes the five open Dependabot pull requests:
  Bifrost core 1.13.1, `go-selfupdate` 1.7.0, the SQLite Go driver 1.61.0,
  `golang.org/x/crypto` 0.58.0, `golang.org/x/term` 0.47.0, and patch-level
  updates across the Go module graph. `go.mod` now requires Go 1.27.3 — the
  first patch with the html/template and HTTP/2 fixes — so a 1.27.0–1.27.2
  toolchain downloads it automatically. The frontend group moves to
  Vue 3.5.44, Pinia 4.1.0, Vue Router 5.4.0, Lucide Vue 1.61.0, CodeMirror
  View 6.43.15 and Merge 6.12.3, ESLint 10.13.0, Vitest 5.0.5, jsdom 30.1.3,
  PostCSS 8.5.31, `@vitejs/plugin-vue` 6.0.10, Vite 8.3.5, markdown-it 15.0.3,
  and follow-redirects 1.16.1.

### Fixed

- The frontend dependency audit passes again with no suppressed advisories.
  Vite, markdown-it, follow-redirects, and the transitive `undici` parser are
  all on patched releases for GHSA-r825-w8mm-5pxw, GHSA-9jrq-w75r-8gcw,
  GHSA-q3jh-wrc6-jgq8, GHSA-xjj6-f33q-929c and the markdown-it quadratic-time
  advisories; `npm audit --audit-level=moderate` reports zero vulnerabilities.
- Verification now runs on Go 1.27.3. `govulncheck` reports zero reachable
  vulnerabilities, down from fourteen standard-library findings in the
  1.27.1 toolchain (html/template and HTTP/2), none of which were fixable in
  Orva's own code.

## v2026.10.08

### Changed

- Same-day re-release updates Bifrost core to 1.11.1 and the SQLite Go driver
  to 1.60.1, plus Lucide Vue, ESLint, jsdom, PostCSS, Vite, and Vitest.
  The frontend security patches and sandbox TCP forwarding fix remain included.

### Fixed

- Frontend tooling uses patched `source-map-js` and `postcss-selector-parser`
  dependencies for GHSA-68fv-2mgg-jv7q and GHSA-rj75-hqrm-r3gf. The dependency
  audit remains enforced; no advisory is suppressed.
- Sandbox egress TCP uploads no longer strand buffered bytes after a successful
  partial host-socket write. The reproducibly patched nsjail dependency retains
  unsent offsets, schedules writable wakeups, preserves read backpressure, and
  drains buffered data before forwarding guest FIN. Deterministic regression
  tests gate Docker, CI, and static release dependency builds.

### Upgrade notes

- This version was re-released after the dependency updates. `orva upgrade`
  detects same-tag rebuilds by checksum; bare-metal operators should rerun the
  server installer and accept reinstall/repair (or use `--yes`) to refresh all
  dependencies. Docker operators must pull `latest` and recreate the container.
- Use the normal installer upgrade or recreate the Docker container. Updating
  only the Orva server binary does not update nsjail; restart the service so warm
  sandbox workers use the corrected dependency. No function or credential changes
  are needed. See `docs/NSTUN_PARTIAL_WRITE.md` for the RCA and validation.

## v2026.09.25

### Added

- The dashboard editor now marks local syntax errors inline and in the gutter
  for JavaScript, TypeScript, and Python, with filename-aware JS/TS grammar.
  Valid code gets no extra status text or panel. Deployments
  check JavaScript and Python entrypoints using the shipped runtime in a
  network-disabled build jail before installing dependencies. Invalid source
  fails the build without replacing an earlier live version; TypeScript
  continues through jailed `tsc` and now requires `tsconfig.json` explicitly.
- The code editor is now named for screen readers, announces a syntax error's
  line and column without adding visible UI, and soft-wraps long lines on phones.

## v2026.09.24

### Fixed

- Warm-pool burst sizing no longer treats every steady-state request as if it
  needed a new cold start. Measured service latency and queued demand drive
  capacity; speculative cold starts are bounded to one per-pool spawn wave,
  while a resource-derived rotation spare and rate-aware early replacements
  protect hot functions from a cold gap at worker max-use retirement.
  A 30-minute isolated-VM 200/s mixed-runtime soak returned and persisted all
  360,000 calls; this is workload-specific validation, not a universal rate
  guarantee. Mixed-load fairness and optional telemetry under overload remain
  visible in the capacity guide.
- Locally generated trace IDs now retain 80 cryptographically random trailing
  bits behind a time-ordered prefix. The `tr_` + 32-hex API shape and incoming
  W3C trace propagation are unchanged; new trace-index writes have better
  locality on a large single-node SQLite database. Restored-snapshot,
  opposite-order direct-VM tests measured higher mixed-runtime throughput;
  incoming IDs and durable-record accounting remained intact.
- `orva chat` now explains when a valid invoke-only CLI key lacks access to
  the admin-only AI operator surface, and guides users to create a dedicated
  terminal key in Dashboard → API keys and log in without putting the secret
  in shell history. AI permissions were not broadened.
- Successful-execution history now avoids sorting the entire matching table
  when a bounded recent window contains enough successes, even if some recent
  executions failed. Sparse successes and rare statuses retain the original
  exact query; no SQLite index or migration changes. On a
  1.47-million-execution scratch VM, the same 50-row HTTP page improved from
  about 7.1 s to about 0.2 s with identical results. This is a history-read
  improvement, not a claimed invocation-throughput increase.
- Cgroup-v2 worker setup now stays inside Orva's own delegated service/container
  cgroup. It creates separate daemon and worker leaves, verifies writable child
  CPU/memory/PID controls, and reports `rlimit_only` when unavailable instead of
  walking into a writable host ancestor. Docker keeps its supervisor in a
  sibling container cgroup and no longer creates workers at the host root.
  `ORVA_CGROUPV2_MOUNT` values outside Orva's own cgroup now fall back to
  `rlimit_only`; remove a stale host-root override to restore automatic setup.
- Startup outlier-baseline warmup now reads a bounded, indexed recent window
  per function instead of ranking the entire execution history before the
  HTTP listener opens. Very old successes after a long failure streak no
  longer seed the fresh in-memory baseline.
- `/metrics` now exposes per-priority SQLite writer batch, connection-wait,
  statement, commit, and writer-submit-to-commit counters for diagnosing storage
  saturation without changing worker or queue ceilings.
- Grouped execution-record INSERTs now cap statement width at 850 bound values
  while preserving the 200-job transaction batch. On a local full-schema
  writer benchmark, four 50-row statements beat one 200-row statement;
  end-to-end capacity remains under validation.
- Pool latency sampling now overwrites a bounded ring instead of allocating
  and copying its full history for each warm invocation. Percentile sorting
  runs outside the pool signal lock; the reported percentile calculation is
  unchanged.
- A function without a pool override now derives its maximum worker count
  from host CPU/memory and function concurrency instead of stopping at 50.
  Explicit `max_warm` values remain upper bounds, but the former universal
  1,024-worker cap no longer constrains larger hosts; resource admission
  still applies to every spawn.
- Worker admission now reserves each worker's full `memory.max` budget. A
  recent low RSS percentile can no longer allow several workers to grow
  together beyond Orva's host worker-memory budget.

### Upgrade notes

- Existing positive `max_warm` override rows are preserved. Set an override
  to `0` through the pool-config API or MCP tool to use automatic capacity.
- Memory-heavy functions may show a lower `effective_max` after upgrade.
  Check `limiting_reason=memory_capacity`; lower `memory_mb` only if the
  function actually fits that smaller sandbox limit, or add host memory.

## v2026.09.23

### Fixed

- A fluctuating pool capacity estimate no longer kills healthy workers on
  every request release, bypassing the controller's scale-down grace period.
  Cross-function capacity reclamation also leaves workers needed by an active
  donor pool alone, reducing unnecessary sandbox restarts under mixed load.
- HTTP, inbound webhook, replay, internal SDK, and MCP invocations now reserve
  execution-record writer capacity before running user code. Cron runs check
  storage before dispatch, and queued jobs reserve capacity before claiming a
  retry attempt. Under sustained SQLite pressure, excess HTTP requests receive
  `429 STORAGE_BACKPRESSURE` with `Retry-After: 1` instead of completing with
  HTTP 200 while silently losing their execution record.
- The SQLite writer prioritizes backed-up execution rows and commits up to
  200 jobs per batch. On an isolated 2-vCPU/4-GiB VM, a mixed Node/Python
  50,000-request run at 1,000 clients returned 50,000 HTTP 200 responses
  with exactly 50,000 execution rows after drain; optional activity/capture
  records can still shed under sustained pressure.
- Adjacent final-execution and activity rows in a writer batch now use one
  SQLite multi-row INSERT, with per-row isolation fallback on a constraint error.
  This reduces writer-only allocations and statement cost; end-to-end
  throughput remains workload- and host-pressure-dependent.
- Deleting a function during an invocation no longer produces a foreign-key
  failure when its asynchronous execution record arrives later. Pending
  execution-related writes for the deleted function are discarded and counted
  separately from storage failures, and pre-parent capture/span/log rows are
  removed with the function.
- Rapid egress-rule edits no longer prune a policy file while a delayed worker
  is about to load it. Stale policy generations are pruned at daemon startup.
- The dashboard's response-time card now uses full public invoke-handler
  latency. Its previous percentile stopped before execution-record enqueue
  and understated what the server spent handling a request, especially under
  write pressure. The older `latency_ms` field remains available; the metrics
  JSON adds `response_latency_ms` for the new card.
- Sandbox SDK calls now target a local Orva interface, not any healthy Orva
  found by probing the default gateway. On hosts with another Orva instance at
  that gateway, KV/jobs/F2F calls could reach the wrong instance and fail 401;
  its per-process credentials prevented authentication there. An explicit
  `ORVA_INTERNAL_API_BASE` remains available for unusual network topologies.
- Worker capacity discovery now respects visible ancestor cgroup memory/CPU
  constraints, the effective CPU set, and host physical memory pressure.

### Changed

- Public invocation admission now sizes its pending count from detected memory
  and file-descriptor capacity instead of fixed 256-per-function/1,024-host
  counts. It reserves daemon memory before reading request bodies, including a
  conservative charge for chunked bodies, and leaves a share for other
  functions. Saturated pools still have a two-second worker wait, but a pool
  that can grow or has workers starting waits through the adapter-readiness
  budget before returning `429 INVOCATION_QUEUE_FULL`. This avoids rejecting
  cold traffic before a worker can become ready. Requests rejected before
  worker acquisition no longer enqueue replay-capture telemetry.
- Warm sandbox workers now read adapter response frames through one lifetime
  reader instead of creating a new goroutine and channel for every invoke or
  streaming chunk. The one-request-at-a-time worker contract and timeout
  cancellation remain unchanged.
- The pool controller now keeps bounded request-rate buckets and coalesces
  burst wakeups. The execution writer prepares repeated SQL once per batch,
  and HTTP execution rows carry baseline/outlier fields in their first INSERT
  instead of scheduling a follow-up UPDATE. These reduce controller and
  persistence overhead without relaxing sandbox or admission boundaries.
- HTTP and MCP invocations no longer build an unused seccomp policy per
  request. Streaming settings are cached for up to 30 seconds instead of
  causing two SQLite reads on every invocation; worker-spawn security policy
  is unchanged.

- Function execution timeouts now start when a sandbox worker is acquired;
  waiting for capacity or for a new adapter to load no longer consumes the
  handler's timeout or kills an otherwise healthy worker. Workers run at
  normal scheduler priority instead of nsjail's lowest-priority default.
  Saturated requests return `429 INVOCATION_QUEUE_FULL` with `Retry-After: 1`
  before any function code runs. Actual sandbox startup failures, including an
  unavailable egress policy, still return their specific server error rather
  than being misreported as queue saturation. Clients should retry queue
  overload with backoff and jitter.

## v2026.09.22

### Fixed

- **Installation now proves functions can start before it reports success.**
  A VM could permit the user-namespace sysctl while denying nsjail's
  `/proc/<pid>/setgroups` setup. Both the Docker and bare-metal server then
  looked healthy while every invocation crashed. Bare-metal installation now
  executes the shipped nsjail binary against the shipped Node rootfs as the
  unprivileged `orva` service user, uses the file-capability fallback only when
  that fallback also passes, and aborts when neither mode can run. Docker now
  executes the equivalent in-container probe after Compose starts.
- **Bare-metal nsjail assets are distro-independent.** The standalone binary
  is now statically linked and verified without a dynamic interpreter, then
  exercised by CI on Ubuntu, Debian, Alpine, Rocky, Fedora, and Arch. Hosts no
  longer need matching protobuf/libnl ABIs. A same-version non-interactive run
  also repairs partial installations instead of returning success without a
  service unit.
- **Sandbox caveats are visible rather than implicit.** Health and Settings now
  show the selected user-namespace mode and whether cgroup v2 limits are fully
  enforced or using the rlimit-only fallback. The CI pipeline includes unit
  coverage for normal mode, automatic fallback, explicit overrides, and both
  modes failing.

## v2026.09.04

A dependency and toolchain release; no Orva source changed.

### Changed

- **The embedded Bifrost AI gateway moves to 1.8.4** (from 1.7.13). Every API
  Orva uses is unchanged — the update is upstream provider fixes plus an opt-in
  SSRF allowlist Orva does not enable.
- **The server is built with Go 1.27** (was 1.26), which that gateway requires.
  Two upstream defaults move with it, both reachable only at the edges. A
  request carrying more than 500 header values is now refused by `net/http`
  (`DefaultMaxHeaderValueCount`, overridable via `Server.MaxHeaderValueCount`),
  where 1.26 accepted it; and `encoding/json` is compiled on the v2 engine, so
  a string holding invalid UTF-8 serializes as raw U+FFFD bytes rather than the
  escaped form. Decoded values are unchanged.
- **Dashboard dependencies updated** — Vue 3.5.42, vue-router 5.3.0, axios
  1.20.0, `@lucide/vue` 1.38.0 and four others. Route resolution, navigation
  guards and the API client's interceptor contract were checked against the new
  versions and behave identically.

### Upgrade notes

- **Building Orva from source now needs Go 1.27** (was 1.26). The embedded
  Bifrost AI gateway declares `go 1.27.0` in its own module, so the floor moves
  with it; the Dockerfile and both workflows are pinned in lock-step. Nothing
  changes if you install a released binary or run the container — each carries
  its own toolchain.


## v2026.09.01

### Added

- **A real test workbench, at `/functions/<name>/test`.** Composing a request
  used to happen in a drawer under the code editor that was 182px tall and could
  not be resized — 15px under the minimum that component declares for itself.
  Reading a failure there was not merely cramped, it was impossible: an
  eight-line Python traceback needs 174px and had 156px, at every screen size.
  Opening the headers editor on a captured request could collapse the body box
  to nothing, which is exactly what the "replay this failed invocation" deep
  link did. The workbench is a page instead: method, path, headers, body, saved
  requests as a real panel rather than a popover, and the last twenty runs so
  you can hold one against the one before it. `Copy as cURL` hands you the same
  request as a runnable command — with a placeholder in place of your API key,
  and `--data-raw`, so a body beginning with `@` is sent as text rather than
  read as a filename.

### Fixed

- **Your function's logs now appear where you are working.** `console.log` and
  `print` are rerouted to stderr by the runtimes, and `orva.log.*` is parsed
  into structured entries — and the editor showed neither. The panel that
  claimed to show them was wired to a list nothing ever wrote to, so it was
  always empty; the Suggest-fix prompt was quietly built on that same empty
  list. Both streams are now fetched and shown separately, labelled by the call
  that produced them.

- **A failed invocation returned no execution id, so its logs were
  unreachable.** `X-Orva-Execution-ID` was set only when a call succeeded. A
  timeout or a crashed sandbox answers from a different path and got no header
  — while its stderr was stored anyway. So for exactly the runs whose output you
  need, nothing could fetch it. Every invocation carries the header now.

- **The editor stops pretending to be two things.** The build drawer is gone;
  the code surface now takes the whole page. In its place is a one-line result
  strip: status, duration, one line of output or the error that explains it,
  and a link to the workbench. A response that fails now says which line
  matters — a Node traceback showed an internal
  `node:internal/process/task_queues` frame, and a successful JSON response
  showed a single `{`. A 404 no longer draws a green dot.

- **A build no longer interrupts you to say it is building.** Deploy reports
  its own progress — it becomes a spinner reading `Building`, and the strip
  shows the newest build line with a `View log` link beside it. Most builds
  finish in well under a second, and the log dialog that used to open on every
  deploy spent that whole time opening and closing again. It now appears for
  the one case that needs reading: a failure raises it with the error, and if
  you dismiss it the editor keeps a `Build failed` marker that opens it again.
  Success needs no dialog and no banner — the button shows a check reading
  `Deployed` for a moment, and the file header says which version is live.

- **The result strip drops its status chip.** `Idle` reported nothing, and
  `Response` beside a `200` said the same thing twice. The status code carries
  the tone itself: green for an answer, amber for a 4xx the handler meant to
  send, red for a 5xx it did not. A run whose response carried no timing header
  now reads `503` rather than `503 · ?ms`, which read as a measurement.

- **The docs told you the SDK was already imported. It is not.** `docs/reference.md`
  and the in-product assistant's prompt both said every function has the `orva`
  module "pre-imported". It is pre-*installed*: neither runtime adapter injects a
  global. Measured on a real sandbox, a handler that calls `orva.kv` without the
  import returns HTTP 500 — `NameError: name 'orva' is not defined` on Python,
  `ReferenceError: orva is not defined` on Node. Because that sentence was in the
  prompt the in-product assistant generates from, it did not produce a stale
  sentence; it produced code that does not run. Both now say to write
  `import orva` / `const orva = require('orva')`, and a test fails on the old
  wording.

- **The docs sent you to the wrong place for your logs.** "Logs land on the
  Activity page and on stdout" was wrong twice in one sentence: both adapters
  reroute stdout onto stderr because stdout carries the framed response, so a
  `print()` never reaches an observable stdout — and `/activity` is the API and
  MCP audit trail, not handler output. It was the one line in the reference that
  answered "where do my log lines appear". It now names the Invocations page's
  Stderr panel and the workbench's Console output.

- **Thirteen further documentation claims corrected**, each verified against the
  source rather than read: the editor's Test pane and its tablet two-pane split
  no longer exist, the `WORKER_CRASHED` hint now says the failing response
  carries the execution id you need, and `docs/TESTING.md`'s local equivalent for
  the `ui` job omitted `npm test` — which CI runs, so a frontend change checked
  only through the Makefile had run no frontend test at all.

- **`Deploy new version` is now `Deploy`.** It was the only place in the product
  that said it that way; the CLI, the API route and the MCP tool have always
  been `deploy`. Which version it created is reported where it is a measured
  fact — `v7 live` in the file header — rather than promised on a button. The
  version list also refreshes after a deploy, which it previously did on mount,
  on window focus and after a rollback, but not after the thing that changes it.

- **Every boxed control now takes the type size of its own height.** The size
  ladder was pinned for height and never for type, so bespoke CSS classes
  drifted — thirteen of them, from 10px to 12.5px, against a scale that has
  three values. That put two type sizes in one editor toolbar, three across the
  docs page, and two `h-8` buttons in the AI rail at different sizes. The rule
  is `Button.vue`'s own map — 26.6px and 30.4px take `text-xs`, 38px takes
  `text-sm` — and measuring 788 rendered controls confirmed 530 already
  followed it. Icon-only controls, controls sized by their text rather than by
  a box, and the ladder's own 22.8px "text" rung stay outside the rule, because
  for them a font size is not a proportion.

### Upgrade notes

- **If the in-product assistant wrote a function for you before this release,
  check that it imports the SDK.** The prompt it generated from claimed the
  `orva` module was already imported, so a generated handler that calls
  `orva.kv`, `orva.invoke`, `orva.jobs` or `orva.log` may be missing its
  `import orva` (Python) or `const orva = require('orva')` (Node). Such a handler
  fails at invoke time with `NameError` / `ReferenceError`, not at deploy time,
  so a function can sit deployed and broken. Adding the import is the whole fix.


## v2026.08.30

Fifteen defects closed, every one of them pre-existing and found by a single
systematic audit rather than reported from use. Two lost data, one let any
caller bypass every rate limit, one made `orva upgrade` destroy a bare-metal
server, and one left function secrets readable in the host process list. Each
fix ships with a test that fails on the code it replaces.

Nothing here asks anything of an operator except the proxy setting under
**Upgrade notes**.

### Fixed

- **Function secrets were visible in the host process list.** Decrypted
  secrets and each worker's `ORVA_INTERNAL_TOKEN` were passed to nsjail as
  `--env KEY=VALUE` command-line arguments. `/proc/<pid>/cmdline` is
  world-readable, and the shipped compose file runs with `pid: host`, so every
  value was readable by any local user for as long as the call ran — and the
  full argument list was written to the debug log as well. Values now travel in
  the sandbox process's environment and the command line carries only the
  variable name. `/proc/<pid>/environ` is readable only by the user Orva runs
  as, and by root. Nothing changes inside the sandbox: a function sees exactly
  the same variables it did before.

- **Four dashboard pages showed, or acted on, the function you were looking at
  before.** Every view is cached in a `<keep-alive>`, and a cached view is not
  unmounted — it stays alive with a live `useRoute()`, so it kept reacting to
  navigations that belonged to another page. The editor wiped an unsaved code
  buffer as soon as you opened any page without a function in its URL (Docs,
  Firewall, the function list), and it still answered the global Cmd/Ctrl-S
  deploy shortcut from a function's KV or Deployments page, so that keystroke
  deployed the last-edited function with nothing on screen to say so. Inbound
  webhooks kept the first function's id for the rest of the session, aiming
  create, delete and test at the wrong function. Deployments listed the previous
  function's builds, with Rollback and Compare acting on them. Trace diagnostics
  rendered the previously-opened trace when you clicked a second one. Each view
  is now scoped by a route prop, which Vue leaves frozen while the view is
  cached: it reloads when *its own* URL changes and at no other time. An unsaved
  editor buffer now survives every trip away and back to the same function, and
  is replaced only when you deliberately open a different one.

- **A failed function list read "No functions deployed yet".** `/functions`
  swallowed the error and fell through to the first-run empty state, telling an
  operator their instance was empty when the request had simply failed. It now
  shows the same load-failure banner, with the server's message and a Retry, that
  the jobs, cron, webhooks, activity and API-key lists already used.
- **Documentation that shipped code which does not run.** Six examples were
  wrong, in the four places a function author actually reads: the canonical
  reference (and its three embedded copies), the dashboard's Docs page, the
  editor's Handler reference modal, and the prompt the in-product assistant
  generates code from. The cron API example named its request field with a UUID
  instead of `cron_expr`, so the documented `curl` always returned 400. The
  Python `jobs.enqueue` example used a UUID as a variable name and was a literal
  `SyntaxError`. The function-to-function and jobs examples indexed
  `event.body` as if the platform had parsed it — Python raised and returned
  500, Node silently sent an empty payload, which is worse. `event.body` has
  always been the raw request body as a string, and every one of these now says
  so and parses it. `docs/RUNTIMES.md` also promised `event.rawPath` and
  `event.httpMethod` aliases that neither adapter has ever provided; the promise
  is gone rather than the aliases added, because the event shape is a contract.
  Two MCP tool schemas claimed job and schedule ids arrive prefixed `job_` /
  `cron_`; both are bare UUIDv7s, and that description ships to every connected
  agent.
- **Concurrent builds wrote into each other's logs.** The build queue runs one
  worker per CPU and they all shared a single builder, each setting its log
  writer on that shared object and clearing it in a defer. So a build streamed
  its `pip`/`npm` output into another deployment's log, and the first build to
  finish cleared the writer out from under every build still running, which
  simply lost the rest. It is a data race, not only a mix-up — the race
  detector reports it. Each job now builds through its own copy.

- **The UUIDv7 id migration left `functions.active_deployment_id` dangling.**
  That column holds a deployment id but was added by `ALTER` with no foreign
  key, so the migration's automatic child discovery could not see it and it was
  missing from the hand-maintained list of unreferenced columns. Deployment ids
  were rewritten and the pointer was not, leaving it aimed at an id that no
  longer existed. The existing backfill could never repair it, because it only
  fills the column when it is empty.

- **Three installer papercuts.** `install.sh --help` printed its own `curl`
  one-liner with the URL missing, because `--help` exits before that URL is
  derived. The "already at this version, nothing to do" check could never be
  true: it compared `orva --version`'s output, `orva vX.Y.Z`, against `vX.Y.Z`.
  And `install-cli.ps1`'s "checksum entry missing" error deleted the checksums
  file immediately before quoting its first five lines, so the one diagnostic
  that would tell you what went wrong was always blank.

- **On Alpine, a successful `orva backup restore` left the server down
  permanently.** `orva backup restore` exits 70 on purpose so its supervisor
  restarts the process against the restored files, and the shipped systemd unit
  carries `RestartForceExitStatus=70` for exactly that. The OpenRC init script
  had no equivalent: it ran under `start-stop-daemon`, which never respawns
  anything. A restore that worked perfectly therefore ended with the server
  exited and nothing to bring it back — the same outage the systemd fix closed,
  still open on every Alpine bare-metal install. The unit now runs under
  `supervisor="supervise-daemon"`. OpenRC has no per-exit-status restart
  filter, so this respawns on any unexpected exit — a superset of
  `Restart=on-failure` that covers exit 70.

- **One header defeated every rate limit Orva has.** `X-Forwarded-For` (then
  `X-Real-IP`) decided the client identity that the per-function
  `rate_limit_per_min` cap and the unauthenticated login brute-force throttle
  bucket on, and it was trusted whether or not a proxy was in front of Orva.
  Any caller could send a different value per request and get a fresh bucket
  every time, so both limits were advisory. Both now key on the TCP peer
  address unless the operator opts in with `ORVA_TRUSTED_PROXY` — the same flag
  that already governed the OAuth dynamic-registration limiter, the only
  limiter it had ever reached. All three now resolve the caller through one
  function (`urlhint.ClientIP`) so they cannot drift apart again. When the flag
  is on, the rightmost `X-Forwarded-For` entry wins rather than the leftmost,
  and every `X-Forwarded-For` header line is read rather than the first: a
  proxy appends the peer it saw — as a new entry, or as a whole new header
  line — so anything before it is still what the client chose to send.

- **`orva upgrade` replaced a bare-metal server with the CLI, and the host
  never came back.** The Linux server binary registers every client subcommand
  so an operator can work from the server box — `upgrade` included. It always
  resolved the slim CLI asset `orva-cli-<os>-<arch>`, and `executablePath()`
  deliberately follows symlinks, so `/usr/local/bin/orva -> /opt/orva/bin/orva`
  meant the *server* binary was overwritten with a build that has no `serve`
  subcommand; systemd then failed to start it, on a box whose only remaining
  Orva binary could not run a server. It was not even a rare accident: the
  running server's checksum never matched the CLI asset's, so `orva upgrade`
  reported an upgrade as available on every single run, indefinitely. A server
  build now fetches the server asset `orva-<os>-<arch>` and verifies its
  SHA-256 under that name. Server assets are published for linux only, so a
  server build on any other platform now fails loudly instead of quietly
  settling for the CLI asset. `orva upgrade` still replaces the binary and
  nothing else, and now says so: restart the service afterwards, or re-run
  `install.sh` when the adapters, rootfs or service unit also need refreshing.

- **`--port` was silently ignored by the bare-metal installer, which then
  printed a URL nothing listened on.** The flag was parsed and used only by the
  Docker path (as the host side of the `PORT:8443` map). Neither the systemd
  unit nor the OpenRC script passed `ORVA_PORT`, so `install.sh --bare-metal
  --port 9000` produced a server on 8443 and a closing summary reading
  `http://<host>:9000`. Both units now export `ORVA_PORT`, so the flag does what
  it says and the summary is true.

- **Deleting a function permanently orphaned its traces and structured logs.**
  `DELETE /api/v1/functions/{id}` removed the function and cascaded to its
  `executions` rows, but three tables keyed by `execution_id` carry no foreign
  key — `execution_requests` (captured replay envelopes), `user_spans`
  (`orva.trace.span()`) and `execution_log_entries` (`orva.log.*`). The cascade
  could not reach them, and once the parent `executions` row was gone nothing
  could ever join them back, so every function ever deleted left unreachable
  rows behind forever — in the two fastest-growing tables on the instance.
  Deletion now removes those children first, in one transaction, off the same
  shared list retention uses. On first boot after upgrading, a batched one-shot
  sweep reclaims rows already stranded by earlier deletions. The sweep resumes
  across boots on a very large database and logs `reclaimed orphaned execution
  rows` when it removes anything; a database with nothing to reclaim pays one
  pass and never scans again.

- **Backup dropped every dotfile under `functions/`, so restored versions
  reported as garbage-collected.** The archive walk skipped any dot-prefixed
  entry, which was aimed at the `current` symlink — already excluded a few lines
  above by a symlink check. What it actually excluded was file content: the
  `.orva-ready` marker that tells Orva a version finished building, plus any
  `.env`, `.npmrc` or `.python-version` the author deployed (`orva deploy` packs
  hidden *files*; it only skips hidden *directories*). Without the marker,
  rollback and version diff return HTTP 410 `VERSION_GCD` for code sitting on
  disk, `details.available_hashes` comes back empty, and the version GC skips
  the function entirely — so `versions_to_keep` silently stops applying and old
  versions accumulate forever. A version directory is now captured whole;
  dot-prefixed litter beside one is still skipped.

  **Restore repairs archives already taken.** Every existing backup is missing
  these markers, so fixing only the archive side would have left them
  unrestorable. Restore now recreates `.orva-ready` for any version directory
  that arrives with content and no marker, writing the directory's own name,
  which is exactly what the builder writes. A half-finished build is never
  mistaken for a stripped one: the builder writes the marker into
  `versions/<hash>.tmp.<rand>/` and only then renames it into place, so a
  crashed build is a `.tmp.` directory and never a bare-hash one. Empty
  directories and `.tmp.` scratch are left alone.

- **The dashboard offered a container image tag that does not exist.** Settings
  → Build info showed `ghcr.io/harsh-2002/orva:<version>` with a copy button,
  but Orva publishes exactly one image tag, `:latest`; every per-version tag
  404s on `docker pull`, and a bare-metal install has no image at all.
  `/api/v1/system/health` now reports the image the deployment actually runs
  from — the published image stamps it, the shipped compose file passes through
  whatever it pulled — and reports it empty otherwise, where the dashboard hides
  the row. If you script on that field, it is now empty on bare-metal and
  self-built deployments; `version` remains the build identity.

- **The Docker image shipped an incomplete `orva` SDK.** The image's rootfs
  stage copied `orva.js` in under the name `index.js` and hand-wrote its own
  `package.json` claiming version `0.2.0` — five SDK releases stale — while
  omitting `orva.d.ts` and Python's `py.typed` entirely. The bare-metal
  installer never had this problem: `orva setup` installs the SDK from the
  binary's embedded copy, under the real filenames. Docker deployments now get
  the same files. Nothing an operator does changes; on the next container start
  the entrypoint replaces the SDK directory in a persistent volume, which also
  clears the stale `index.js` an older image left there.

### Upgrade notes

- **Re-take any backup you are keeping as a restore point.** Restoring an old
  archive with this build gives you working versions again — the markers are
  recreated on the way in — but a user dotfile such as `.env` was never written
  to that archive and cannot be recovered from it. Only a fresh backup contains
  them.
- To repair a data directory in place without a restore cycle, see
  "rollback fails with `VERSION_GCD`" in `docs/OPERATIONS.md`.
- **If a reverse proxy fronts your instance, set `ORVA_TRUSTED_PROXY=true`.**
  Orva no longer trusts `X-Forwarded-For` / `X-Real-IP` by default (see Fixed,
  above). Without the flag every rate limiter keys on the TCP peer — which
  behind a proxy is the proxy — so all of your clients share a single bucket:
  a function with `rate_limit_per_min: 60` starts returning 429 at 60 req/min
  *in total* rather than per caller. There is no data migration. The first
  request carrying either header while the flag is off logs one warning naming
  the variable, so a missed upgrade is greppable rather than silent.

  Set it only when the proxy is genuinely in front of every request, and keep
  Orva off the open network (`ORVA_HOST=127.0.0.1`, or a firewall): the flag
  asserts that the peer is always your proxy.
- **Bare-metal hosts: re-run `install.sh` to pick up the fixed service unit.**
  It rewrites the unit on an upgrade, which is what installs the OpenRC
  `supervise-daemon` supervisor (Alpine) — without it an `orva backup restore`
  there still leaves the host down. The rewrite also drops any `Environment=`
  you hand-added, and the unit now sets `ORVA_PORT` explicitly: if your server
  listens on anything other than 8443, pass `--port <n>` (or `ORVA_PORT=<n>`)
  to the reinstall, or it moves back to 8443.
- **Bare-metal hosts running `orva upgrade`:** it now replaces the server with
  the server binary rather than the CLI, but it still only replaces the binary.
  Restart the service after it runs, and prefer re-running `install.sh` when
  the runtime adapters, rootfs or the unit also need refreshing.

## v2026.08.28

A dashboard consistency pass: one picker everywhere, one size ladder, and a new
browser suite that measures controls against each other rather than against a
standard. Nothing here asks anything of an operator — no migration, no
configuration change, no re-issued credentials.

### Changed

- **One control, drawn one way, everywhere.** The dashboard had reached nine
  corner radii, `Refresh` at three heights with three icon sizes across six
  views, `Cancel` as a ghost button on seven screens and a secondary button on
  five, and `Copy secret` rendered four different ways in four places. Each of
  those was individually defensible and the set was not. Radii are down to four
  values from nine, every control sits on the size ladder, and a label that
  appears in two views is now the same control in both.

- **Every picker is the dashboard's own control, not the phone's.** Seventeen
  fields were still native `<select>`s, which hand a phone its operating-system
  wheel — several of them sitting beside a control that opened a panel instead,
  so two fields in the same form behaved differently. All of them are now one
  picker: a type-ahead box once a list runs long (which the timezone and
  template lists needed), grouped headings where the list had them, and a bottom
  sheet on a phone rather than a dropdown too small to hit.

- **Dialogs are sheets on a phone.** A modal used to be the desktop dialog with
  its margins turned down: a bordered, fully rounded card floating against the
  top of the screen, which is the one presentation a phone has no idiom for. It
  now rises from the bottom edge with a grab handle, where the thumb already is,
  and every overlay in the product behaves the same way.

### Fixed

- **Filter strips no longer drag the page sideways.** Swiping a horizontal strip
  that had reached its end pulled the whole page with it, so the layout slid
  diagonally and settled back. The strips stop at their ends now, and the page
  itself does not pan.

- **Buttons no longer flicker when tapped.** The colour transition on 117
  controls also animated three gradient properties, which some mobile browsers
  repaint in full rather than interpolate.

- **The mobile drawer draws one line, not two.** Its header rule sat a few
  pixels below the top bar's, and a vertical edge crossed both.

- **Expandable sections look expandable.** Five of them had four different
  affordances, and two — the egress policy detail and a trace's structured
  attributes — had none at all and read as plain text. All five now carry the
  same chevron.

- **Smaller things that were visibly inconsistent.** Two fields in the same form
  had different fills; button labels and page headings were split between
  sentence case and Title Case; one cron form mixed two label styles; the
  invocations search box was squeezed to three characters by the filter chips
  beside it on a phone; the DNS search-domain field clipped its own placeholder;
  and the docs Copy button was a lone unlabelled square on a phone.

### Verified

- **A new `consistency` browser suite makes this stick.** Every other check in
  the suite measures a control against a standard, which is how the drift above
  survived 2520 passing assertions: `Function` at 26.6px passed, `STATUS` at
  26.6px passed, and that one was 10px uppercase beside the other at 11.4px
  sentence-case was invisible to both. The new suite asserts three relational
  facts instead — controls sharing a row agree on height, label size, case and
  radius; a label that appears in two views is drawn the same way in both; and
  the radius and icon-size populations stay inside a declared set. It found real
  drift on its first run, and each of its three checks has been shown to fail on
  a defect before being trusted to pass.

- **2668 checks, zero failures**, across 19 routes x 7 viewports x both themes,
  run against the embedded binary rather than the dev server — Vite serves
  source and the binary serves a bundle with different CSS ordering. `go vet`
  clean, 25 Go packages green, 53 frontend unit tests green.

- **Looked at, not only measured.** Every fix above the test suites could not
  see — a squeezed search box, two fields with different fills, a disclosure
  with no affordance — was found by reading screenshots of the running product.

## v2026.08.27

The dashboard's second theme, and a mobile pass that gives its controls their
proportions back. One change for contributors: the built dashboard is no longer
committed to the repository.

### Added

- **The dashboard has a day theme, and the theme is now your choice.** It
  follows your operating system by default and remembers an explicit choice per
  browser; the control is in Settings, under Appearance. Both palettes are warm
  neutrals at the same hue, so switching changes the lightness of the interface
  and nothing else about its temperature. The code editor stays dark in both,
  the way a terminal does, and sits on a mat in day so it reads as an instrument
  rather than a hole in the page.

  Nothing to do on upgrade. An instance that has never had a theme chosen
  follows the operating system, which for most operators means it looks exactly
  as it did.

### Changed

- **The built dashboard is no longer committed.** This affects contributors,
  not operators: nothing about installing or running Orva changes, and every
  published binary is built exactly as before. If you build from source,
  `make build` now builds the dashboard for you when it is missing, so you need
  **Node 24** as well as Go. A fresh clone to a working binary takes about 15
  seconds. The two supported ways to get Orva are unchanged: take a release
  binary, or build both halves yourself.

  `backend/internal/server/ui_dist/` was tracked, and it was dead weight: the
  release workflow, the Dockerfile and CI each rebuilt the UI and overwrote it,
  so the committed copy reached no shipped binary. All it did was let a local
  `make build` serve a stale dashboard that looked correct.

### Fixed

- **Placeholder text is legible again.** In nine views the placeholder was the
  muted text token faded further with alpha, which put it at 3.09:1 against the
  field at its worst, under the 4.5:1 floor. It is the token's own value now:
  8.49:1 at night, 5.79:1 by day. This one was real before the day theme
  existed, on every Orva ever shipped.

  Not fixed, and not new: form-control borders are 1.70:1 against the night
  canvas and 1.89:1 against the day one, both under WCAG 1.4.11's 3:1 floor for
  a component boundary. Raising that token redraws the grid of the whole
  interface, so it is a design decision to take deliberately rather than a
  contrast patch to slip into a release.

- **Controls have one size, everywhere.** On a phone the 44px touch floor was
  being met by inflating each control's box, so every tier collapsed into the
  same slab: measured on a 360px screen, 439 of 602 visible controls were
  exactly 44px tall, and a filter chip was the same size as a primary button.
  On a desktop the opposite had happened -- the interface had drifted to more
  than twenty different button heights, six different squares for the same
  icon-only action, and around forty controls with no height at all that drew
  themselves as small as their text.

  Everything now sits on one ladder, with a rung for each kind of control and a
  matching set for touch. Labels that sat pinned to the top of an oversized box
  are centred, the checkboxes on API Keys are square rather than 13px wide by
  44px tall, and the trace pages no longer read a size larger than the rest of
  the dashboard.

- **Four screens that read as broken on a phone.** The conversations sheet in
  Chat dims the page behind it, instead of leaving it fully lit and looking
  interactive while it was not. The chat composer has a visible surface and its
  send button no longer sits faded at rest. The starter prompts are pills you
  can see, not plain text. The Jobs filter strip gets the full width, so the
  next filter is no longer sliced in half by the button beside it. Six page
  headers that could collide with their own action button now wrap.

- **The function test panel is usable on a phone.** It is drawn as a dense
  desktop instrument, and on a touch device only its inputs were being enlarged
  -- leaving a full-size method selector beside labels less than half its size,
  in rows that no longer lined up. The panel now scales as a whole on touch, and
  it gets enough height that you can see the response without scrolling past the
  request you just sent. The desktop layout is unchanged.

### Verified

- **Measured in a real browser, on the embedded binary rather than the dev
  server** (Vite serves source; the binary serves a Rollup bundle with
  different CSS ordering, and cascade order is what a second `:root` block
  depends on). 2440 checks across 19 routes x 7 viewports x both themes on a
  populated instance, 1290 more against a near-empty one so empty states are
  covered, plus every placeholder, focus indicator and touch target measured
  separately. Zero failures.
- **The control ladder is measured, not asserted.** A new browser suite renders
  every control at both pointer types and names any that drifts off a rung,
  because a control's real height is padding plus a line box plus whatever a
  scoped rule did, and none of that is visible from the source.
- **The regressions the day theme would have introduced were caught before
  release**, so they are absent from Fixed above: no operator ever saw them.
  The browser suite could not see two of them either, until its contrast probe
  was taught to read the `oklab()` that Tailwind v4 compiles every alpha into,
  and its touch-target probe was taught to measure the target rather than the
  ink.

## v2026.08.26

One security fix, and a documentation correction large enough to matter on its
own. Nothing here asks anything of an operator: no migration, no configuration
change, no re-issued credentials.

### Fixed

- **Redeploying a function now invalidates a leaked SDK credential.** The
  `ORVA_INTERNAL_TOKEN` your function's code holds was derived from the
  function's ID alone, so it was identical across deploys: if a compromised
  dependency copied it, removing that dependency and redeploying re-issued the
  same token, and only restarting Orva cleared it. The documented remediation
  therefore looked like it worked and did not.

  Each credential now also names the worker process it was issued to, and dies
  when that process does. Redeploying retires a function's warm workers, so it
  is a real remediation. Credentials still expire on restart, and on ordinary
  worker recycling (idle timeout, use limit).

  Nothing to do on upgrade: credentials are minted at spawn and every worker is
  replaced when you restart into the new version.

- **The documentation now matches the code.** An audit compared every document
  against the source and found 181 defects, 81 of them factually wrong. The
  ones you were most likely to hit:

  - The handler contract described `event.body` as parsed JSON. It has always
    been a raw string, so both headline examples in the reference were broken —
    the Python one returned HTTP 500, the Node one silently answered the wrong
    thing. Corrected, and the examples were executed rather than read.
  - The in-product AI assistant was prompted with an API that partly does not
    exist (`event.path_params`, an `x-orva-base64` response flag,
    `jobs.enqueue(delay_seconds=…)`, `auth_mode: "public"`), so it generated
    handlers that could not run.
  - `RUNTIMES.md` said dependency installs run on the host. They run inside
    nsjail.
  - The recovery procedure for a lost admin key deleted your accounts and
    recovered nothing.
  - The backup procedure omitted `.master.key`, without which restored secrets
    are undecryptable ciphertext.
  - `docker compose up -d` could not work from the downloaded compose file, and
    the README never mentioned Compose publishes on port 3000.

  Documentation is now part of a change rather than a follow-up: `CONTRACT.md`
  §6a requires docs to move in the same commit as the code, with a table of
  what to update for what.

### Verified

Beyond CI's gate (`test/e2e/run.py` with `ORVA_REQUIRE_SANDBOX=1` on amd64 and
arm64, the server and CLI installers, native systemd, docker smoke, CodeQL):

- **Every regression test was run against the unfixed code and shown to fail
  first.** For the credential fix that meant three separate proofs: removing
  the reaper hook leaves a credential valid five seconds after its worker died,
  removing the release from the spawn error path leaves one valid for a worker
  that never started, and removing the nonce check fails four `sdkauth` cases.
- **The reaper path was exercised locally** against a real spawned-and-killed
  worker, rather than relying on the sandbox E2E alone.
- **`go test -race`** on `sdkauth`, `pool`, `sandbox` and `server`.

Not run: `test/atscale.sh` and the migration rehearsal. Neither is implicated —
no pool sizing, scheduler or migration behaviour changed — but CONTRACT §6 lists
them as beyond CI, so their absence is stated rather than implied.

## v2026.08.25

Three things in this release need an operator's attention rather than just a
read: `crons.upsert` is now handler-scoped (**Breaking**, below), an API key you
revoked through the AI assistant may still be live until you restart, and if you
copied `ORVA_SECURE_COOKIES=true` out of the old `docker-compose.yml` onto a
plain-HTTP instance, remove it.

### Breaking

- **`crons.upsert()` must be called from inside your handler.** It now requires
  a live execution of the function it is scheduling, and returns
  `403 SDK_SCOPE_VIOLATION` otherwise. Calling it at module scope — outside the
  handler function, where it ran once per cold start — no longer works, and
  neither does calling it after your handler has returned without awaiting it.
  The documented form, `await orva.crons.upsert(...)` inside the handler, is
  unaffected.

  **Why:** a schedule is the one thing an SDK credential can create that
  outlives the credential. Every other use of a leaked `ORVA_INTERNAL_TOKEN`
  stops working when Orva restarts, because the signing key is random per
  process; a cron row does not, and cron-fired invocations do not consult the
  function's `auth_mode`. Requiring a live execution means a copy of the token
  taken off the box cannot plant one.

  **Upgrade:** if a deploy starts logging `SDK_SCOPE_VIOLATION`, move the
  `crons.upsert` call inside your handler and `await` it. Registration is
  idempotent by `(function, name)`, so calling it on every invocation is fine —
  and is what the documentation already shows.

### Upgrade notes

- **Restart Orva after upgrading if you have ever revoked an API key through
  the AI assistant or an MCP client.** Those revocations deleted the key but
  left it in the authentication cache, so it may still be working on the REST
  API right now. A restart clears the cache; the fix below stops it recurring.
  Keys revoked from the dashboard or `orva keys revoke` were never affected.

- **If you copied `ORVA_SECURE_COOKIES=true` from the old `docker-compose.yml`
  into your own compose file, and you reach Orva over plain HTTP, remove it.**
  It is why signing in from a LAN address bounces you back to the login screen.
  The shipped compose file no longer sets it.

- Nothing else to do. No migration, no configuration change, no re-issued
  credentials.

### Added

- **Schedules a function declared for itself are marked in the dashboard.**
  The Schedules page now shows an **SDK** badge on any schedule created through
  `crons.upsert()`, with the declared name in its tooltip. The dashboard has no
  name field, so a named schedule is one the function's own code registered —
  which is what makes an entry you did not expect visible as one. The `name` is
  also now returned by the cron API, where it had been stored but never read
  back.

- **A function may declare at most 25 schedules for itself.** Upsert is keyed
  by name, so distinct names multiplied without bound and nothing rejected
  `* * * * *`. Schedules you create in the dashboard are not capped.

- **You can remove a connected application, not just revoke its grant.**
  Settings → Connected applications gains a **Remove** control beside Revoke.
  Revoke ends the current connection; the application can reconnect on its own,
  because Orva accepts dynamic client registration. Remove retires the
  registration itself — its grants stop working at once (including on `/mcp`,
  where they previously kept working until the access token expired), its
  pending authorization codes are discarded, and it cannot connect again
  without you approving it on the consent screen.

  The plumbing for this was already in place and unreachable: the column, the
  read path and three checks in the authorization flow all existed, and nothing
  ever set the flag.

### Changed

- **Rolling back promotes an existing deployment instead of appending a new
  one.** The version history used to grow by one row every time you rolled
  back, so after a rollback the newest version was not the one serving and
  there was no way to tell which one was. The deployment list now marks the
  live version and rollback simply moves that marker; the row count does not
  change. Editing a function still creates a new version, as before.

- **Deployment version numbers are gapless from 1.** They used to be taken from
  `functions.version`, which is a mutation counter that the dashboard bumps
  twice per deploy (once for the settings PUT, once for the build), so a brand
  new function's first deploy was `v2` and its history read v3, v5, v7. Numbers
  now come from the deployment sequence itself. **Existing deployment rows keep
  the numbers they were given** — the sequence continues from the highest one
  already recorded, so no history is renumbered.

### Fixed

- **Requests to the internal SDK endpoints are now authenticated by the gate.**
  Everything under `/api/v1/_kv/` and `/api/v1/_internal/` authenticates with
  the process-signed worker credential rather than an API key, and the
  middleware discarded the verification error and called the handler anyway.
  Every route behind those prefixes checked the credential again for itself, so
  nothing was reachable without one — but that made it a convention each
  handler had to remember rather than a property of the gate, and the next
  route added would have been open. Every existing caller is unaffected: the
  status, code and message of the rejection are unchanged, and the SDKs always
  send the credential. (The rejection is now emitted by the gate rather than a
  handler, so it no longer echoes an `X-Request-ID` you supplied.)

- **Revoking an API key from the AI assistant or an MCP client now actually
  revokes it.** The dashboard and CLI evicted the key from the authentication
  cache; the MCP tool deleted the database row and stopped there. Because
  `/mcp` and `/fn/` read credentials straight from the database, the key
  stopped working on exactly the surface it was revoked from — while it kept
  full access to the REST API, including minting new keys, reading secrets and
  downloading a backup, until the server restarted. The revocation looked
  confirmed and was not. **If you have revoked a key through the AI sidebar or
  an MCP client, restart Orva** — that key may still be live. Keys revoked from
  the dashboard or `orva keys revoke` were never affected.

- **Logging out, revoking a device, refreshing a session, and changing your
  password now take effect at once.** All four deleted the session row but left
  the session in the authentication cache, so the cookie kept working for up to
  30 seconds afterwards — with no permission check, meaning full operator
  access on every API route. For a password change that is the entire window
  the change exists to close. (A request already mid-flight through the
  authentication check when you revoke can still finish and re-cache; that
  window is now bounded by the 30-second re-check below rather than by a
  restart.)

- **A cached API key is now re-checked against the database at least every 30
  seconds.** The cache had no expiry, so anything that revoked a key without
  evicting it stayed stale until the process restarted. Sessions were already
  re-checked on this interval; keys now match. This is the backstop, not the
  fix — every revocation path evicts directly.

- **`docker compose up -d` no longer locks you out of the dashboard on a LAN
  address.** The shipped `docker-compose.yml` set `ORVA_SECURE_COOKIES=true`
  while publishing plain HTTP on port 3000. A browser will not store a `Secure`
  cookie over `http://` on anything but `localhost`, so signing in from
  `http://<your-lan-ip>:3000` appeared to succeed and then bounced straight back
  to the login screen. The setting predates Orva learning to detect the scheme
  on its own and is now left unset: put a TLS proxy in front and the `Secure`
  flag is applied automatically. **If you copied that line into your own compose
  file and reach Orva over plain HTTP, remove it.**

- **Session cookies keep the `Secure` flag behind a proxy chain that appends to
  `X-Forwarded-Proto`.** Orva compared the whole header against `https`, but a
  chain that appends rather than replaces sends a list — `https, http` — and
  Orva read that as plaintext. Such an instance dropped `Secure` from its
  session cookie and advertised its OAuth issuer and MCP `invoke_url` as
  `http://` over a TLS connection, which strict OAuth clients reject. The
  leftmost entry, which is the scheme the client actually spoke, is now the one
  that counts. Affects HAProxy `add-header`, Envoy, and ingress controllers with
  append semantics; plain nginx and Caddy replace the header and were never hit.

- **Logging out clears the cookie with the attributes it was set with.** The
  clearing cookie was written out as its own copy of the same eight-line
  literal and had drifted from the three that set it, carrying neither `Secure`
  nor `SameSite`. All four now go through one place.

- **A `tsconfig.json` can no longer point a build outside its own directory.**
  `compilerOptions.outDir` was taken verbatim from the uploaded tarball and
  joined onto the function's version directory, so a value like `../../..`
  walked the lookup out of the function's tree — and the path it selected was
  stored as the file the sandbox executes. The build now refuses a traversing
  or absolute `outDir` and falls back to `dist`, and both the build and
  build-cache paths resolve entrypoints through a directory handle that cannot
  be escaped. Rollback likewise refuses a version identifier that is not a
  content hash. (The handle also closes the symlink spelling of the same
  escape; archive extraction already refused link entries, so that half is
  depth rather than a hole that was open.)

- **Rolling back a TypeScript function no longer breaks it.** `entrypoint`
  carried two meanings: the file you wrote, and — after a successful `tsc` —
  the compiler's output. The editor served compiled JavaScript instead of your
  source, and re-deploying failed with `entrypoint not found: dist/handler.js`.
  The authored file and the build output are now separate; the build pipeline
  never overwrites the file you wrote.

  Rolling back onto a deployment recorded *before* this change returned a
  working `200` but pointed the sandbox at the `.ts` source, which Node cannot
  execute — every invocation of the rolled-back version failed with
  `WORKER_CRASHED`. The file a version runs is now derived from what that
  version has on disk rather than from what its snapshot remembers, so this is
  correct for deployments made before and after the change. Existing rows are
  migrated on boot; no action needed.

- **The mobile navigation drawer can be closed again.** The drawer's backdrop
  and the top bar were on the same stacking level, so the backdrop covered the
  close button: with the menu open, tapping the X did nothing and the only way
  out was tapping the dimmed area.

- Accessibility and touch-target fixes: the "Log out" button and the Settings
  "Docs" link both fell below the 4.5:1 AA contrast floor, one editor syntax
  colour missed it, and the function-name control in the invocations table was
  below the 44 px touch floor on tablets.

- **A list that fails to load no longer claims you have nothing.** Jobs,
  scheduled jobs, API keys, webhooks and activity each caught a failed request,
  logged it to the browser console and then rendered their empty state, so a
  server error and an empty account looked identical -- "No API keys yet" was
  shown as fact when the request had simply failed. Each now shows what could
  not be loaded, the reason, and a Retry.

- **Editing a KV value no longer changes its type.** The inspect drawer showed a
  normalised rendering of the stored value but wrote back whatever was in the
  box, so opening the string `"123"`, changing nothing and pressing Save stored
  the number `123`; `"true"` became a boolean and a JSON-encoded string became an
  object. The drawer now shows the value exactly as stored.

- **Testing an inbound webhook no longer asks for the secret**, and works for
  every signature format. The dashboard used to ask the operator to paste back
  the plaintext secret -- one Orva already holds -- then sign in the browser,
  which could only produce 2 of the 5 formats and refused Stripe, Slack and
  base64 outright. Signing now happens on the server.

- **Cron schedule failures are reported.** Pausing, resuming or deleting a
  schedule failed silently: the request errored, the row stayed as it was, and
  nothing was shown.

- **nsjail's own warnings no longer appear in your function's stderr.** Every
  cold start prepended two lines about the sandbox running as UID 0 with
  "root-level access to files" to the invocation's logs, and fed them to the
  dashboard's suggest-a-fix prompt as if the handler had written them. nsjail
  errors are still kept -- they diagnose a failed spawn.

- **Creating a channel with a name that is taken returns `409`, not `500`.** A
  name collision is a client error; reporting it as an internal failure told
  operators the server had broken and told retry logic the request was worth
  repeating. Every other create already returned `409`.

- The function-name control in the KV browser was below the 44 px touch floor.

- The firewall page's **"Apply now" is now "Refresh policy"**. Adding, editing or
  deleting a rule already compiles and publishes a new policy generation; the
  button re-resolves hostname rules to current IPs. Calling it "Apply" implied
  blocks sat inert until it was pressed.

### Verified

Beyond CI's gate (`test/e2e/run.py` with `ORVA_REQUIRE_SANDBOX=1` on amd64 and
arm64, the server and CLI installers, native systemd, docker smoke, CodeQL):

- **Every regression test in this release was run against the unfixed code and
  shown to fail first.** That is not a formality here — five tests written for
  these fixes passed against the code they were meant to pin, and were rebuilt
  until they failed: a traversal at the wrong depth, an escape planted one
  directory off, a cache TTL that still passed with the timeout set to eleven
  years, a route table every handler already rejected, and two session
  revocation paths that could be neutered with the suite staying green. Two
  tests that legitimately pass both ways are labelled in-file as controls.
- **`go test -race`** on `server`, `handlers`, `database` and `mcp` after each
  change, locally.
- **The migration surface is untouched.** Nothing in this release adds,
  alters or reads a migration; the OAuth work reuses columns that already
  exist on every installed instance.

Not run for this release: `test/atscale.sh` and the migration rehearsal. Neither
is implicated — no pool, scheduler-capacity or migration behaviour changed — but
CONTRACT §6 lists them as beyond CI, so their absence is stated rather than
implied.

## v2026.08.21

### Breaking

- **`POST /api/v1/channels` now requires the `admin` permission** (was `write`).
  A channel token is a long-lived bearer credential whose tools bypass the
  target function's `auth_mode`, so a `write`-scoped key could mint itself a
  credential that outranked it — for example a CI key deliberately scoped
  without `invoke` could create a channel over a payments function and call it
  unsigned. Automation that creates channels with a non-admin key will now get
  `403`.

- **All of `/api/v1/firewall` now requires the `admin` permission** (was
  `read`/`write`), *including reads*. Egress blocklists and the DNS every
  sandbox resolves through are instance-wide security state; a deploy-scoped
  key could previously repoint every sandbox's resolver. Automation touching
  firewall endpoints with a non-admin key will now get `403`.

- **`orva backup restore` exits `70` instead of `0`.** Exiting 0 told systemd's
  `Restart=on-failure` the job had finished, so a *successful* restore left the
  service down on bare metal. The installer's unit now carries
  `RestartForceExitStatus=70`. **A systemd unit created before this release
  needs that line**, or re-run `install.sh`:

  ```bash
  systemctl cat orva | grep RestartForceExitStatus   # verify
  ```

- **`orva init` has been removed.** It wrote an `orva.yaml` that nothing read
  and pointed at a `--config` flag that does not exist. Configuration has
  always been environment variables only (`docs/CONFIG.md`).

- **Function responses now carry a `Content-Security-Policy`.** Function output
  shares an origin with the dashboard and the API, so a public function
  reflecting its input was same-origin XSS against `/api/v1/*`. Output now runs
  in an *opaque* origin: scripts and forms still work, but `document.cookie`,
  `localStorage` and `sessionStorage` are unavailable. **HTML functions holding
  state in the browser must move it server-side** (the KV store).

- **Inbound `x-orva-*` request headers are stripped.** They are the server's
  channel to its own adapter, and two were forgeable: `x-orva-trigger` defines
  `orva.webhook.parse(event).verified`, so a caller could pass an HMAC check
  that never ran, and a negative `x-orva-call-depth` disabled the
  function-to-function recursion cap. If your handler read an `x-orva-*` header
  that the *caller* set, it will no longer see it.

- **Onboarding an instance that is already in use requires an admin key.**
  `POST /api/v1/auth/onboard` is exempt from the auth middleware and returns a
  session cookie that bypasses the permission model, and `CreateUser` is only
  ever called from there — so an operator who works exclusively through API
  keys never onboarded, and the endpoint stayed open to anyone who could reach
  the port. A virgin instance still onboards from the browser with no
  credentials; one with operator-minted keys or deployed functions now needs an
  `admin` key.

### Upgrade notes

- **Back up before upgrading.** This release contains the UUIDv7 id migration,
  which rewrites every storage id *and* renames `<dataDir>/functions/<id>/` to
  match. It is idempotent, resumable, and fatal-on-failure by design, but it is
  one-way: there is no down migration and the ids are freshly generated, not
  derived. See
  [Upgrading across the UUIDv7 id migration](docs/OPERATIONS.md#upgrading-across-the-uuidv7-id-migration).

- Rehearse it if you want certainty: `bash test/migration-rehearsal.sh` boots
  the real binary against a seeded legacy data dir and asserts that ids move,
  directories follow, and source survives a GC tick. It needs neither nsjail
  nor Docker.

### Fixed — data loss and availability

- The UUIDv7 migration rewrote `functions.id` but nothing renamed the matching
  directory on disk. Every path is built from the database id, so a
  *successful* migration left every function unable to spawn — and the build GC
  then removed the trees as orphans, minutes after a boot that reported
  success. A second bug (a missing FK child table) was the only thing
  preventing this by aborting the migration first.
- The async writer dropped data two ways: one failing statement rolled back its
  whole batch, taking up to 49 unrelated execution records with it; and any
  stall on the single write connection — `VACUUM` runs on it — discarded
  batches outright. Batches are now retried, and a failed batch is re-applied
  per-job under savepoints.
- Shutdown could panic with `send on closed channel` when a cron or handler
  outlived the drain, turning a clean exit into what a supervisor reads as a
  crash loop.
- Jobs and webhook deliveries abandoned in `running` were never reclaimed:
  never retried despite `max_attempts`, never marked failed, invisible in
  failed lists. Deployments abandoned mid-build were likewise stuck forever.
- Retry backoff overflowed at 63 attempts and turned a failing job into a hot
  loop, spawning a sandbox every scheduler tick.
- nsjail cgroups leaked on every worker kill. Beyond disk, every spawn scans
  that directory, so the leak eventually broke memory sampling and left the
  autoscaler permanently over-reserving. Reclaimed at reap time, on every GC
  tick, and at startup — measured on a load run, 224 spawns previously left
  82 directories behind.

### Fixed — security

- A `read`+`write` key could read the plaintext bootstrap admin key by pointing
  a function's `entrypoint` at `../../../.admin-key` and calling
  `GET /functions/{id}/source`. `entrypoint` is now validated on write and
  contained on read.
- The DNS `search` field accepted newlines, which injected a `nameserver` line
  ahead of the real ones in every sandbox's `resolv.conf`.
- Revoking an API key through MCP or the AI assistant did not evict it from the
  auth cache, so it kept working against `/api/v1/*` until the process
  restarted — while the tool reported success.
- An OAuth client's registered scope was a default, not a ceiling: a client
  registered `scope="read"` could request and be issued `admin`.
- The OAuth dynamic-registration rate limiter — the only abuse control on the
  unauthenticated `POST /register` — keyed on a client-settable
  `X-Forwarded-For`. It now trusts that header only under the new
  `ORVA_TRUSTED_PROXY`.
- Session cookies now set `Secure` automatically when the request arrived over
  TLS or carried `X-Forwarded-Proto: https`. `ORVA_SECURE_COOKIES` remains as a
  force-on override.
- Session expiry was stored in local time and compared against UTC, so the
  effective lifetime was wrong by the server's offset (a configured 24h expired
  after 17h under `TZ=America/Los_Angeles`).
- Deploy archives no longer carry symlinks: `orva deploy` dereferences them
  while packing, and the builder refuses link entries outright.

### Fixed — correctness

- Execution time filters compared timestamps as text against a
  differently-formatted stored value, so "Last 1 hour" returned nothing at all
  and `orva executions prune` over-deleted by up to a day at the boundary.
- `GET /api/v1/functions/{id}` now resolves names as well as ids. It was the
  only function endpoint that did not, and the dashboard addresses functions by
  name while listing 20 at a time — so any function outside the newest twenty
  reported "Function not found".
- Cron, jobs, function-to-function and inbound-webhook invocations never
  reached the invocation counters, so an instance running entirely on cron
  reported zero invocations.
- The documented error taxonomy (`FUNCTION_BUSY`, `MEMORY_EXHAUSTED`,
  `EGRESS_POLICY_UNAVAILABLE`, `TIMEOUT`) applied on one invoke path of five;
  the rest flattened everything to a bare `503 POOL_ERROR`.
- Streaming responses were severed at the 60s write deadline regardless of
  `stream_max_seconds`.
- An over-limit **chunked** request body was silently truncated and handed to
  the function with a `200`; it now returns `413`.
- `orva deploy` aborted on any source tree containing a symlink.
- The CLI config was mode `0600` only when it did not already exist, so
  `orva login` could write an API key into a world-readable file; and
  `orva backup download` wrote its archive — which contains the secrets master
  key — mode `0644`.
- The API key was forwarded across cross-host redirects.
- `orva login --api-key -` reads the key from stdin, so it need not appear in
  `ps` or shell history.

### Fixed — dashboard

- Added a permission selector to API key creation. Every dashboard-minted key
  was previously full admin, regardless of what the operator intended.
- Inbound webhooks can be paused and resumed; channels can have their function
  set edited. Both were supported server-side with no way to reach them.
- The AI model menu accepts a typed model id when the provider's listing fails,
  instead of leaving Send permanently disabled with no explanation.
- Failed fetches no longer render as empty state: the Firewall page showed "No
  egress policy is compiled" — a security alarm — on any transient error, and
  an expired session left every list silently blank rather than prompting a
  sign-in.

### Verified

Beyond CI's gate (`test/e2e/run.py` with `ORVA_REQUIRE_SANDBOX=1` on amd64 and
arm64, six server installers, six CLI installers, native systemd, docker
smoke, `-race`, govulncheck):

- **The id migration was rehearsed against the real binary**
  (`test/migration-rehearsal.sh`): a seeded legacy data dir, three boots, and a
  GC tick waited out — ids moved, directories followed, `current` resolved,
  source survived, and the migration did not re-run once its marker was set.
- **`test/atscale.sh` was run against a live instance** with nsjail and both
  runtime rootfs trees: 20 functions deployed, 5 hammered concurrently.
  nsjail process count matched the pool exactly (32 vs 32) and every pool
  stayed within its `effective_max`. Throughput figures from that run are a
  smoke test, not a benchmark — the host was shared.

## v2026.08.05

Superseded; its release and tag have been pruned. The summary below is the record.
