import apiClient, { fnClient } from './client'

// Health check
export const getHealth = () => apiClient.get('/system/health')

// Functions
export const listFunctions = (params) => apiClient.get('/functions', { params })

export const getFunction = (nameOrId) => apiClient.get(`/functions/${nameOrId}`)

export const getFunctionSource = (fnId) => apiClient.get(`/functions/${fnId}/source`)

export const deleteFunction = (id) => apiClient.delete(`/functions/${id}`)

// Custom routes — operator-defined URL → function mappings (e.g.
// /webhooks/stripe → fn xyz). Backend stores upsert-style, so setRoute
// silently overwrites a path that already exists. The Editor's Routes
// section runs a client-side collision check before calling this so
// the operator confirms before remapping.
export const listRoutes = () => apiClient.get('/routes')
export const setRoute = (path, functionId, methods = '*') =>
  apiClient.post('/routes', { path, function_id: functionId, methods })
export const deleteRoute = (path) =>
  apiClient.delete('/routes', { params: { path } })

// Deploy: create function + deploy code inline.
// data: { name, runtime, code, entrypoint? }
export const deployFunction = async (data) => {
  // Step 1: Create function if it doesn't exist.
  let fnId
  try {
    const createResp = await apiClient.post('/functions', {
      name: data.name,
      runtime: data.runtime,
    })
    fnId = createResp.data.id
  } catch (err) {
    // If function already exists (409), look it up.
    if (err.response && err.response.status === 409) {
      const listResp = await apiClient.get('/functions')
      const fn = (listResp.data.functions || []).find(f => f.name === data.name)
      if (fn) {
        fnId = fn.id
      } else {
        throw err
      }
    } else {
      throw err
    }
  }

  // Step 2: Deploy code inline.
  return apiClient.post(`/functions/${fnId}/deploy-inline`, {
    code: data.code || data.file,
    filename: data.entrypoint,
  })
}

// Deploy inline for existing function (used by Editor).
export const deployInline = (fnId, code, filename) =>
  apiClient.post(`/functions/${fnId}/deploy-inline`, { code, filename })

// Invoke function by ID. URL uses short form: /fn/{id} not /fn/fn_{id}.
export const invokeFunction = (fnId, payload) =>
  fnClient.post(`/${fnId.replace(/^fn_/, '')}`, payload, { responseType: 'text' })

// invokeFunctionFull is the v0.4 B3 richer-invoke entry point used by the
// Postman-style Test pane. Supports any HTTP method, sub-paths beneath
// /fn/<id>, custom headers, and a raw body string. Response is returned
// as text — callers parse JSON themselves so non-JSON responses (HTML,
// CSV, etc.) round-trip cleanly. Unlike `invokeFunction`, this hits
// fnClient.request directly so non-POST verbs are honoured.
export const invokeFunctionFull = (fnId, { method = 'POST', path = '/', headers = {}, body = '' } = {}) => {
  const shortId = fnId.replace(/^fn_/, '')
  let url = `/${shortId}`
  if (path && path !== '/') {
    url += path.startsWith('/') ? path : `/${path}`
  }
  const cfg = {
    url,
    method,
    headers: { ...headers },
    responseType: 'text',
    transformRequest: [(data) => data],  // pass body through unchanged
  }
  // Only attach a body for verbs that conventionally carry one; axios
  // otherwise sets Content-Length: 0 on GET/HEAD which some servers refuse.
  const m = (method || 'POST').toUpperCase()
  if (body && m !== 'GET' && m !== 'HEAD') {
    cfg.data = body
  }
  return fnClient.request(cfg)
}

// Invoke function by name (resolves to ID first).
export const invokeFunctionByName = async (name, payload) => {
  const listResp = await apiClient.get('/functions')
  const fn = (listResp.data.functions || []).find(f => f.name === name)
  if (!fn) throw new Error(`Function "${name}" not found`)
  return fnClient.post(`/${fn.id.replace(/^fn_/, '')}`, payload, { responseType: 'text' })
}

// Executions (invocations in Orva-fx terminology)
export const listInvocations = (params) => apiClient.get('/executions', { params })

export const getInvocation = (id) => apiClient.get(`/executions/${id}`)

// `quiet404` is for the workbench's poll, which asks repeatedly while the
// execution row is still being written and treats the 404 as "not yet".
export const getInvocationLogs = (id, { quiet404 = false } = {}) =>
  apiClient.get(`/executions/${id}/logs`, quiet404 ? { quietStatuses: [404] } : undefined)

// v0.4 A3: captured request envelope for the Replay button. Returns 404
// when capture was disabled at the time the original ran (or for legacy
// rows from before this feature shipped). The handler shape is
// { execution_id, method, path, headers (object), body (string),
//   truncated, captured_at }.
export const getExecutionRequest = (id) =>
  apiClient.get(`/executions/${id}/request`)

// Replay re-runs the captured request against the function's current
// code. Returns the worker's response body verbatim; the new execution
// id arrives in the X-Orva-Execution-ID response header so the
// dashboard can swap the open drawer to the replayed row.
export const replayExecution = (id) =>
  apiClient.post(`/executions/${id}/replay`, null, { responseType: 'text' })

// Live Activity feed — historical companion to the SSE event stream.
// params: source, actor_id, since (unix-millis), until, status_min, q,
// limit (default 200, max 1000), cursor (ts millis from prior page).
export const listActivity = (params) => apiClient.get('/activity', { params })

// Per-function KV inspector. Same axios apiClient + same error shape as
// the rest of the surface. Keys can contain ":" / "/" so we always
// encode them; both fnId-as-id (fn_xxx) and fnId-as-name work.
export const kvList = (fnId, params) =>
  apiClient.get(`/functions/${encodeURIComponent(fnId)}/kv`, { params })

export const kvGet = (fnId, key) =>
  apiClient.get(`/functions/${encodeURIComponent(fnId)}/kv/${encodeURIComponent(key)}`)

export const kvPut = (fnId, key, body) =>
  apiClient.put(`/functions/${encodeURIComponent(fnId)}/kv/${encodeURIComponent(key)}`, body)

export const kvDelete = (fnId, key) =>
  apiClient.delete(`/functions/${encodeURIComponent(fnId)}/kv/${encodeURIComponent(key)}`)

// ── Saved request fixtures (v0.4 B3) ────────────────────────────────
//
// Per-function Postman-style presets the editor's Test pane reuses and
// the test_function_with_fixture MCP tool consumes. Backend stores
// {method, path, headers, body} per (function_id, name); UNIQUE on the
// composite key means PUT-by-name is a safe upsert.
export const listFixtures = (fnId) =>
  apiClient.get(`/functions/${encodeURIComponent(fnId)}/fixtures`)

export const getFixture = (fnId, name) =>
  apiClient.get(`/functions/${encodeURIComponent(fnId)}/fixtures/${encodeURIComponent(name)}`)

export const createFixture = (fnId, body) =>
  apiClient.post(`/functions/${encodeURIComponent(fnId)}/fixtures`, body)

export const updateFixture = (fnId, name, body) =>
  apiClient.put(`/functions/${encodeURIComponent(fnId)}/fixtures/${encodeURIComponent(name)}`, body)

export const deleteFixture = (fnId, name) =>
  apiClient.delete(`/functions/${encodeURIComponent(fnId)}/fixtures/${encodeURIComponent(name)}`)

// API Keys
export const listApiKeys = () => apiClient.get('/keys')

export const createApiKey = (data) => apiClient.post('/keys', data)

export const deleteApiKey = (id) => apiClient.delete(`/keys/${id}`)

// Connected applications (OAuth grants — claude.ai, ChatGPT, etc.)
export const listConnectedApps = () => apiClient.get('/oauth/connected-apps')

export const revokeConnectedApp = (id) => apiClient.delete(`/oauth/connected-apps/${id}`)
// Retires the application itself, not one grant. Registration is open (RFC 7591
// dynamic client registration), so a revoked grant can be requested again; this
// is how an operator says the application is finished.
export const removeOAuthApplication = (clientId) => apiClient.delete(`/oauth/clients/${clientId}`)

// Active sessions (operator's own browser logins)
export const listSessions = () => apiClient.get('/auth/sessions')
export const getSessionLifetime = () => apiClient.get('/auth/session-lifetime', { sessionOnly: true })
export const setSessionLifetime = (days) => apiClient.put('/auth/session-lifetime', { days }, { sessionOnly: true })
// OIDC sign-in provider settings (admin-only, never returns the secret).
export const getOIDCSettings = () => apiClient.get('/settings/oidc', { sessionOnly: true })
export const setOIDCSettings = (settings) => apiClient.put('/settings/oidc', settings, { sessionOnly: true })
export const testOIDCDiscovery = (issuer) => {
  const value = typeof issuer === 'string' ? issuer.trim() : ''
  const body = value ? { issuer: value } : {}
  return apiClient.post('/settings/oidc/test', body, { sessionOnly: true })
}

export const revokeSession = (prefix) => apiClient.delete(`/auth/sessions/${prefix}`)

// Agent channels (function bundles exposed as MCP tools)
export const listChannels = () => apiClient.get('/channels')

export const createChannel = (data) => apiClient.post('/channels', data)

export const getChannel = (id) => apiClient.get(`/channels/${id}`)

export const updateChannel = (id, data) => apiClient.patch(`/channels/${id}`, data)

export const setChannelFunctions = (id, data) => apiClient.put(`/channels/${id}/functions`, data)

export const rotateChannel = (id) => apiClient.post(`/channels/${id}/rotate`)

export const deleteChannel = (id) => apiClient.delete(`/channels/${id}`)

// Runtimes
export const listRuntimes = () => apiClient.get('/runtimes')

// Syscalls
export const listSyscalls = () => apiClient.get('/syscalls')

// Metrics (returns Prometheus text format)
export const getMetrics = () => apiClient.get('/system/metrics', { responseType: 'text' })

// Structured metrics for the dashboard. Same data as /system/metrics but
// pre-shaped so we don't parse Prometheus text in the browser.
export const getMetricsJSON = () => apiClient.get('/system/metrics.json')

// Deployments (async build pipeline).
export const getDeployment = (id) => apiClient.get(`/deployments/${id}`)
export const getDeploymentLogs = (id, fromSeq = 0, limit = 200) =>
  apiClient.get(`/deployments/${id}/logs`, { params: { from: fromSeq, limit } })
export const listDeployments = (fnId, limit = 50) =>
  apiClient.get(`/functions/${fnId}/deployments`, { params: { limit } })

// compareDeployments returns a side-by-side diff between two past
// successful deployments of one function. `format=json` (default —
// dashboard) ships raw before/after blobs so @codemirror/merge can
// compute its own hunks; `format=unified` returns text/x-diff bytes for
// the CLI. Caller maps VERSION_GCD (410) into the empty-state UI.
export const compareDeployments = (fnId, fromId, toId, format = 'json') =>
  apiClient.get(`/functions/${encodeURIComponent(fnId)}/diff`, {
    params: { from: fromId, to: toId, format },
    responseType: format === 'unified' ? 'text' : 'json',
  })

// SSE — returns a native EventSource. Caller is responsible for `.close()`.
// We can't use the axios client for SSE; the browser's EventSource sends
// the session cookie automatically (same-origin), and API-key auth is not
// supported for SSE today. UI uses session auth in the dashboard anyway.
export const streamDeployment = (id) =>
  new EventSource(`/api/v1/deployments/${id}/stream`)

// rollbackFunction posts to the Round-G rollback endpoint. Body must
// include either deployment_id (preferred — disambiguates same-hash
// deploys) or code_hash. Returns the new (synthetic, source=rollback)
// deployment record.
export const rollbackFunction = (id, body) =>
  apiClient.post(`/functions/${id}/rollback`, body)

// --- Stubs for features not yet in backend ---
export const getFunctionVersions = () => Promise.resolve({ data: [] })
export const rollbackFunctionVersion = (id, body) => apiClient.post(`/functions/${id}/rollback`, body)
export const deleteFunctionVersion = () => Promise.resolve({ data: {} })
export const listSecrets = () => Promise.resolve({ data: [] })
export const upsertSecret = () => Promise.resolve({ data: {} })
export const deleteSecret = () => Promise.resolve({ data: {} })

// ── Cron schedules (Phase 1) ────────────────────────────────────────
//
// The CronJobs.vue UI was built around a {function_name, cron, enabled}
// shape; the backend uses {function_id, cron_expr, enabled, payload}.
// These shims translate so neither side has to know about the other.

// Lookup function by friendly name. Used internally by the cron shims
// to resolve the UI's `function_name` arg into a function_id for the
// backend route. Throws if the function doesn't exist.
const _resolveFnId = async (functionName) => {
  const listResp = await apiClient.get('/functions')
  const fn = (listResp.data.functions || []).find(f => f.name === functionName)
  if (!fn) throw new Error(`Function "${functionName}" not found`)
  return fn.id
}

// Augment a backend cron row with the UI's expected aliases so the
// existing template (which references cron_expression and function_name)
// keeps rendering without changes.
const _decorateSchedule = (row) => ({
  ...row,
  // UI uses cron_expression; backend uses cron_expr.
  cron_expression: row.cron_expr,
  // function_name is already filled in by the ListAll join; keep it as-is.
})

export const listCronSchedules = async () => {
  const res = await apiClient.get('/cron')
  if (!Array.isArray(res.data.schedules)) throw new Error('Invalid schedule response')
  const schedules = res.data.schedules.map(_decorateSchedule)
  return { data: { ...res.data, schedules } }
}

export const getCronSchedule = async (id) => {
  // No standalone GET-by-id endpoint; pull from the list.
  const list = await listCronSchedules()
  const found = list.data.schedules.find(s => s.id === id)
  return { data: found || null }
}

// createCronSchedule(functionName, {cron, timezone?, enabled, payload?})
export const createCronSchedule = async (functionName, body) => {
  const fnId = await _resolveFnId(functionName)
  const payload = {
    cron_expr: body.cron,
    timezone: body.timezone || browserTimezone(),
    enabled: body.enabled !== false,
    payload: body.payload ?? {},
  }
  const res = await apiClient.post(`/functions/${fnId}/cron`, payload)
  return { data: _decorateSchedule(res.data) }
}

// updateCronSchedule(scheduleId, {function_id, cron?, timezone?, enabled?, payload?})
// function_id is required so the route matches.
export const updateCronSchedule = async (scheduleId, body) => {
  const fnId = body.function_id
  if (!fnId) throw new Error('updateCronSchedule: function_id is required')
  const payload = {}
  if (body.cron !== undefined)     payload.cron_expr = body.cron
  if (body.timezone !== undefined) payload.timezone  = body.timezone
  if (body.enabled !== undefined)  payload.enabled   = body.enabled
  if (body.payload !== undefined)  payload.payload   = body.payload
  if (body.expected_config_revision !== undefined) payload.expected_config_revision = body.expected_config_revision
  if (body.expected_authority_generation !== undefined) payload.expected_authority_generation = body.expected_authority_generation
  const res = await apiClient.put(`/functions/${fnId}/cron/${scheduleId}`, payload)
  return { data: _decorateSchedule(res.data) }
}

// browserTimezone returns the user's IANA name (e.g. "Asia/Kolkata") so
// new schedules default to the operator's local zone instead of the
// orvad process timezone (typically UTC in containers).
export const browserTimezone = () => {
  try {
    return Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC'
  } catch {
    return 'UTC'
  }
}

// deleteCronSchedule(scheduleId, functionId) — both required because the
// backend route is /functions/{fn}/cron/{id}. CronJobs.vue currently
// passes (function_name) only; the view will be updated to pass both.
export const deleteCronSchedule = async (scheduleId, functionId, expectations = {}) => {
  if (!functionId) throw new Error('deleteCronSchedule: functionId is required')
  return apiClient.delete(`/functions/${functionId}/cron/${scheduleId}`, { params: expectations.expected_config_revision ? { ...expectations, confirm: true } : {} })
}
export const resumeCronSchedule = (id, owner, expectations) => apiClient.post(`/functions/${owner}/cron/${id}/resume`, expectations)

// ── Jobs queue (Phase 5) ────────────────────────────────────────────

// Lists jobs with optional filters: status ('pending'|'running'|...) and
// function_id. Default limit=50.
export const listJobs = (params = {}) =>
  apiClient.get('/jobs', { params })

export const getJob = (id) => apiClient.get(`/jobs/${id}`)

export const enqueueJob = (body) => apiClient.post('/jobs', body)

export const retryJob = (id) => apiClient.post(`/jobs/${id}/retry`)
export const resumeJob = (id) => apiClient.post(`/jobs/${encodeURIComponent(id)}/resume`)

export const deleteJob = (id) => apiClient.delete(`/jobs/${id}`)

// ── Backup / Restore (v0.4) ─────────────────────────────────────────
//
// Backup downloads are intentionally NOT routed through axios. The server
// streams a gzip tarball with a Content-Disposition: attachment header;
// browsers handle that natively when given a top-level navigation, so the
// dashboard just calls `window.location.assign('/api/v1/backup')` instead
// of allocating a Blob the size of the data dir in JS heap.
//
// The download URL is exported for callers that need to build their own
// link (e.g. CLI doc copy buttons or future Settings card variants).
export const backupDownloadURL = () => '/api/v1/backup'

// ── Storage / VACUUM (v0.4) ─────────────────────────────────────────
//
// Settings page reads the breakdown via getStorage() and triggers a
// VACUUM via runVacuum(). VACUUM holds an exclusive lock on the live
// DB; the handler serializes via TryLock and 409s if another caller is
// already in flight.
export const getStorage = () => apiClient.get('/system/storage')
export const runVacuum = () => apiClient.post('/system/vacuum')

// uploadRestore POSTs the tarball as multipart/form-data with field name
// `archive`. ?confirm=1 is mandatory — the backend rejects requests
// without it as a guard against accidental clobber. A successful response
// confirms acceptance, not application ({"status":"restore_pending","next":"restart"}).
export const uploadRestore = (file) => {
  const fd = new FormData()
  fd.append('archive', file)
  return apiClient.post('/restore?confirm=1', fd, {
    headers: { 'Content-Type': 'multipart/form-data' },
    // Restore archives can be large. Bump the timeout above axios's
    // default 60s — extracting + validating multi-GB DBs takes longer.
    timeout: 10 * 60 * 1000,
  })
}

// ── Tracing (v0.5) ──────────────────────────────────────────────────
// A trace is the set of executions sharing a trace_id. The list returns
// trace-wide summaries and an opaque stable cursor; getTrace expands one
// trace into its complete causal tree with waterfall offsets.

export const getTrace = (traceID) => apiClient.get(`/traces/${traceID}`)

export const listTraces = (params = {}) => apiClient.get('/traces', { params })

// Per-function rolling baseline (P95/P99/mean over the last N samples).
//
// Currently UNUSED: no view imports this. The chip it was written for was
// never built, and the "P95 / anomalies" figures the trace waterfall shows
// come from the trace payload, not from here. Kept because the route exists
// server-side (GET /api/v1/functions/{id}/baseline) and this is its
// binding -- but it drives nothing today.
export const getFunctionBaseline = (idOrName) =>
  apiClient.get(`/functions/${idOrName}/baseline`)

// ── Webhook subscriptions (Phase v0.3) ──────────────────────────────

export const listWebhooks = () => apiClient.get('/webhooks')
export const createWebhook = (body) => apiClient.post('/webhooks', body)
export const getWebhook = (id) => apiClient.get(`/webhooks/${id}`)
export const updateWebhook = (id, body) => apiClient.put(`/webhooks/${id}`, body)
export const deleteWebhook = (id) => apiClient.delete(`/webhooks/${id}`)
export const testWebhook = (id) => apiClient.post(`/webhooks/${id}/test`)
export const listWebhookDeliveries = (id) => apiClient.get(`/webhooks/${id}/deliveries`)
export const retryWebhookDelivery = (id) => apiClient.post(`/webhooks/deliveries/${id}/retry`)

// ── Inbound webhook triggers (v0.4 C2a) ─────────────────────────────
//
// Each row maps a trigger URL (/webhook/<id>) to a function. Authentication
// is the HMAC signature on the request body — set up the trigger in Orva,
// configure the upstream service (GitHub, Stripe, Slack, your own backend)
// with the same secret, and the function fires on every signed POST.

export const listInboundWebhooks = (fnId) =>
  apiClient.get(`/functions/${encodeURIComponent(fnId)}/inbound-webhooks`)

export const createInboundWebhook = (fnId, body) =>
  apiClient.post(`/functions/${encodeURIComponent(fnId)}/inbound-webhooks`, body)

export const getInboundWebhook = (fnId, id) =>
  apiClient.get(`/functions/${encodeURIComponent(fnId)}/inbound-webhooks/${id}`)

export const updateInboundWebhook = (fnId, id, body) =>
  apiClient.put(`/functions/${encodeURIComponent(fnId)}/inbound-webhooks/${id}`, body)

// Ask the server for the headers that make `body` verify against this trigger.
// It signs with the stored secret -- the operator is never asked to paste back
// a secret Orva already has, and every signature format works, not just the two
// a browser can compute. The secret itself is never returned.
export const signInboundWebhook = (fnIdOrName, id, body) =>
  apiClient.post(`/functions/${fnIdOrName}/inbound-webhooks/${id}/sign`, { body })

export const deleteInboundWebhook = (fnId, id) =>
  apiClient.delete(`/functions/${encodeURIComponent(fnId)}/inbound-webhooks/${id}`)
