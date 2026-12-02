package proxy

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"errors"
	"github.com/Harsh-2002/Orva/backend/internal/database"
	"github.com/Harsh-2002/Orva/backend/internal/executionlogs"
	"github.com/Harsh-2002/Orva/backend/internal/pool"
	"github.com/Harsh-2002/Orva/backend/internal/sandbox"
	"github.com/Harsh-2002/Orva/backend/internal/sdkauth"
	"github.com/Harsh-2002/Orva/backend/internal/trace"
)

// redactHeaders names the HTTP headers whose values must not be persisted
// in the captured-request row that powers the dashboard's Replay button
// (v0.4 A3). Lookup is case-insensitive — the keys here are lower-case
// and callers MUST normalise the inbound header name before checking.
//
// Anything that smells like an authentication credential lives here:
// platform-issued bearer tokens, browser cookies, the operator-issued
// Orva API key, the function-scoped credential used by the SDK, and
// HTTP/1.1's proxy auth. If a future header carries credentials, add
// it to this map — there is no allow-list fallback.
var redactHeaders = map[string]bool{
	"authorization":         true,
	"cookie":                true,
	"x-orva-api-key":        true,
	"x-orva-internal-token": true,
	"proxy-authorization":   true,
	// Signed invocation (auth_mode "signed"): the HMAC is a bearer proof for its
	// timestamp window, so it is never persisted, and the timestamp it pairs
	// with goes with it.
	"x-orva-signature": true,
	"x-orva-timestamp": true,
}

const redactedValue = "[REDACTED]"

// sessionCookieName is Orva's dashboard session cookie (handlers/auth.go).
const sessionCookieName = "session_token"

// SanitizeForwardedHeaders flattens an inbound http.Header into the map the
// adapter contract expects, with Orva's own credentials removed. EVERY path
// that hands an inbound HTTP request to sandboxed code must go through this:
// /fn/ and custom routes via Forward, inbound webhooks via the webhook
// trigger handler. A second, hand-rolled flattener is how the webhook path
// came to leak the operator's session cookie into user code.
//
// This set is deliberately NOT redactHeaders above. That one governs what
// replay capture refuses to persist; this one governs what enters the
// sandbox, and the two differ on purpose — a third-party Authorization
// belongs to the function, but must never be persisted in a captured
// request. A future credential header belongs in both.
// ErrBodyTooLarge is returned when the inbound request body exceeds the
// configured cap. Callers map it to 413; the invoke error mapper keys on it
// via errors.Is.
var ErrBodyTooLarge = errors.New("request body too large")
var ErrInvocationVersionChanged = errors.New("managed function changed during request admission")

func SanitizeForwardedHeaders(h http.Header) map[string]string {
	out := make(map[string]string, len(h))
	for k, vs := range h {
		switch {
		case strings.EqualFold(k, "X-Orva-API-Key"),
			strings.EqualFold(k, "X-Orva-Internal-Token"),
			strings.EqualFold(k, "Proxy-Authorization"):
			// Orva-issued credentials. Never user data, never forwarded.
			continue

		case strings.EqualFold(k, "Cookie"):
			// Strip per value, never on a pre-joined string: stripSessionCookie
			// splits on ";", so joining "mine=1" and "session_token=x" with
			// ", " first yields a single crumb named "mine" and the session
			// cookie survives the strip.
			var kept []string
			for _, v := range vs {
				if c := stripSessionCookie(v); c != "" {
					kept = append(kept, c)
				}
			}
			if len(kept) > 0 {
				out["cookie"] = strings.Join(kept, "; ")
			}

		case strings.EqualFold(k, "Authorization"):
			// A third-party bearer belongs to the function — handlers are told
			// to verify JWTs themselves. An Orva-issued one does not: every
			// Orva credential is "orva_"-prefixed, and platform_key invoke
			// accepts this header, so forwarding it would hand a management
			// key to the sandbox it just authorized.
			if v := strings.Join(vs, ", "); !isOrvaCredential(v) {
				out["authorization"] = v
			}

		case strings.HasPrefix(strings.ToLower(k), "x-orva-"):
			// The x-orva- namespace is the server talking to its own
			// adapter, never the caller. Forward is about to set the ones
			// that matter, but it does not set all of them, and the two it
			// leaves alone were both load-bearing:
			//
			//   x-orva-trigger    — orva.webhook.parse(event).verified is
			//     defined as trigger === "inbound_webhook", and the docs
			//     tell handlers to gate on it. A caller who set the header
			//     on a direct /fn/ request passed that check with no HMAC
			//     ever being computed. The shipped cron template branches
			//     on trigger === "cron" to delete KV rows.
			//
			//   x-orva-call-depth — seeds ORVA_CALL_DEPTH, which the SDK
			//     forwards on nested invokes and the F2F endpoint trusts.
			//     A negative value defeated the recursion cap outright.
			//
			// Dropping the whole namespace rather than a denylist of two:
			// the next header added here would otherwise inherit the bug.
			continue

		default:
			// RFC 9110 §5.2: repeated field lines are equivalent to one
			// comma-joined value.
			out[strings.ToLower(k)] = strings.Join(vs, ", ")
		}
	}
	return out
}

// isOrvaCredential reports whether an Authorization value carries an
// Orva-issued credential, bare or as a bearer token.
func isOrvaCredential(v string) bool {
	v = strings.TrimSpace(v)
	if f := strings.Fields(v); len(f) == 2 && strings.EqualFold(f[0], "Bearer") {
		return strings.HasPrefix(f[1], "orva_")
	}
	return strings.HasPrefix(v, "orva_")
}

// stripSessionCookie removes Orva's session cookie from a Cookie header value
// while preserving every other cookie, so a function that sets its own cookies
// still receives them.
func stripSessionCookie(v string) string {
	var kept []string
	for _, p := range strings.Split(v, ";") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		name, _, _ := strings.Cut(p, "=")
		if strings.EqualFold(strings.TrimSpace(name), sessionCookieName) {
			continue
		}
		kept = append(kept, p)
	}
	return strings.Join(kept, "; ")
}

// captureCache holds the cached value of replay_capture_enabled +
// replay_capture_max_bytes. The proxy reads system_config exactly once at
// package level and refreshes it on a long timer, trading a small window
// of staleness (≤ captureRefreshEvery) for zero per-invoke DB hits on the
// hot path. An operator who flips the toggle from the Settings page sees
// the change apply within one refresh cycle.
type captureCache struct {
	enabled  atomic.Bool
	maxBytes atomic.Int64
	loaded   atomic.Bool
}

var capCache captureCache

const captureRefreshEvery = 30 * time.Second
const streamingRefreshEvery = 30 * time.Second

// LoadCaptureConfig seeds the cached replay-capture settings from the
// database and starts a background refresher. Idempotent — safe to call
// from server.New regardless of whether tests already wired a different
// proxy. Tests that don't call this fall through to "disabled" since the
// loaded flag stays false.
func LoadCaptureConfig(db *database.Database) {
	if db == nil {
		return
	}
	refresh := func() {
		enabled := db.GetSystemConfigInt("replay_capture_enabled", 1) == 1
		maxBytes := int64(db.GetSystemConfigInt("replay_capture_max_bytes", 1<<20))
		capCache.enabled.Store(enabled)
		capCache.maxBytes.Store(maxBytes)
		capCache.loaded.Store(true)
	}
	refresh()
	go func() {
		t := time.NewTicker(captureRefreshEvery)
		defer t.Stop()
		for range t.C {
			refresh()
		}
	}()
}

// captureSettings returns the cached toggle + cap. Returns (false, 0)
// when LoadCaptureConfig was never called (tests, unit benchmarks);
// callers fall back to "no capture".
func captureSettings() (bool, int64) {
	if !capCache.loaded.Load() {
		return false, 0
	}
	return capCache.enabled.Load(), capCache.maxBytes.Load()
}

// Proxy executes function code via warm pool workers and writes the response.
//
// Capture vs. streaming (v0.4 A3 + C1 interaction): the request capture
// machinery only persists the *inbound* request body for the dashboard's
// Replay button. It deliberately does not buffer the response — streaming
// handlers can emit gigabytes of chunks over a long-lived connection, and
// turning that into a SQLite blob would defeat the streaming UX. Replay
// re-invokes the function fresh anyway, so capture-of-request is enough
// to reconstruct any execution. This keeps streaming + capture mutually
// compatible by construction.
type Proxy struct {
	// Sandbox is the legacy host-wide concurrency limiter. Retained for API
	// compatibility with server.go; the real ceiling now lives inside the
	// pool manager (which also owns a reference to this limiter).
	Sandbox *sandbox.Limiter

	// Pool is the warm worker manager. When non-nil, Forward uses warm
	// workers; when nil (tests), falls back to the legacy one-shot path.
	Pool *pool.Manager

	// DB is used to persist the captured request envelope for replay
	// (v0.4 A3). Optional: when nil, capture is skipped silently. Tests
	// without a DB wired up keep working unchanged.
	DB             *database.Database
	SDKAuth        *sdkauth.Authenticator
	streamMu       sync.Mutex
	streamSettings atomic.Pointer[streamSettings]

	Config ProxyConfig
}

type streamSettings struct {
	enabled          int
	keepaliveSeconds int
	expiresAt        time.Time
}

// streamingConfig avoids two SQLite reads on every invocation. A stale value
// remains usable while one caller refreshes it; the first load is synchronous.
func (p *Proxy) streamingConfig() (int, int) {
	if p.DB == nil {
		return 1, 15
	}
	current := p.streamSettings.Load()
	if current != nil && time.Now().Before(current.expiresAt) {
		return current.enabled, current.keepaliveSeconds
	}
	if current != nil && !p.streamMu.TryLock() {
		return current.enabled, current.keepaliveSeconds
	}
	if current == nil {
		p.streamMu.Lock()
	}
	defer p.streamMu.Unlock()
	current = p.streamSettings.Load()
	if current == nil || !time.Now().Before(current.expiresAt) {
		current = &streamSettings{
			enabled:          p.DB.GetSystemConfigInt("streaming_enabled", 1),
			keepaliveSeconds: p.DB.GetSystemConfigInt("stream_keepalive_seconds", 15),
			expiresAt:        time.Now().Add(streamingRefreshEvery),
		}
		p.streamSettings.Store(current)
	}
	return current.enabled, current.keepaliveSeconds
}

// streamMaxFallback is the wall-clock cap for a streaming response when
// the database lookup for stream_max_seconds is unavailable. Matches the
// migrations.go default so behaviour is consistent with operators who
// haven't customised the row.
const streamMaxFallback = 300 * time.Second

// ProxyConfig holds sandbox paths needed for execution.
type ProxyConfig struct {
	NsjailBin            string
	RootfsDir            string
	MaxBodyBytes         int64
	BufferedWriteTimeout time.Duration
}

func (p *Proxy) SetBufferedWriteDeadline(w http.ResponseWriter) {
	if timeout := p.Config.BufferedWriteTimeout; timeout > 0 {
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(timeout))
	}
}

// finalizeStderr separates structured log lines (those starting with
// __ORVA_LOG_JSON__) from the raw stderr blob. The structured lines are
// queued into execution_log_entries via the async writer; the returned
// []byte is the original blob with those lines stripped so they don't
// double-render in the dashboard. Safe to call with nil DB or empty
// stderr — falls through with the input unchanged.
func (p *Proxy) finalizeStderr(r *http.Request, fnID, execID string, raw []byte) []byte {
	if p.DB == nil || len(raw) == 0 {
		return raw
	}
	tID := trace.TraceID(r.Context())
	sID := trace.SpanID(r.Context())
	return executionlogs.Process(p.DB, raw, fnID, execID, tID, sID)
}

// New creates a new Proxy.
func New() *Proxy {
	return &Proxy{}
}

// request is the JSON structure piped to the adapter's stdin.
type request struct {
	Method  string            `json:"method"`
	Path    string            `json:"path"`
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
}

// Result is returned from Forward so the caller can record stderr
// regardless of whether the adapter succeeded or the sandbox itself failed.
type Result struct {
	StatusCode   int
	ResponseSize int
	Stdout       []byte // kept for API compat; pool path leaves this empty
	Stderr       []byte
	TimedOut     bool
	Wrote        bool // whether we already wrote an HTTP response to w
	ColdStart    bool // true iff the Acquire spawned a fresh worker
}

// Forward serializes the HTTP request, acquires a warm worker from the
// pool, dispatches the request frame, and writes the response back on
// success. On failure it returns an error and does NOT write to w — the
// caller is responsible for emitting a JSON error envelope.
func (p *Proxy) Forward(
	w http.ResponseWriter,
	r *http.Request,
	codeDir string,
	language sandbox.Language,
	fnID, execID string,
	timeoutMS int64,
	cpus float64,
	stripPrefix string, // strip this from r.URL.Path before passing to the function
	coldStart bool, // ignored; populated from pool Acquire result
	startTime time.Time,
	authorizedVersion int,
) (*Result, error) {
	_ = codeDir
	_ = cpus
	_ = coldStart
	if p.Pool != nil {
		release, err := p.Pool.ReserveIngress(fnID, r.ContentLength, p.Config.MaxBodyBytes)
		if err != nil {
			return &Result{}, fmt.Errorf("ingress admission: %w", err)
		}
		defer release()
	}
	releaseExecution := p.SDKAuth.BindExecution(
		execID, fnID, trace.TraceID(r.Context()), trace.SpanID(r.Context()), startTime, 0,
	)
	defer releaseExecution()

	// Serialize the HTTP request into JSON for the adapter.
	//
	// Check the read error. MaxBytesReader is installed by the body-size
	// middleware, but that middleware's cheap up-front rejection only fires
	// when Content-Length is PRESENT -- a chunked upload has none, so an
	// over-limit chunked POST reached here, was truncated at the cap, and
	// was handed to the function as a short body with a 200. Silent
	// truncation of a request body is worse than a 413.
	body, bodyErr := io.ReadAll(r.Body)
	if bodyErr != nil {
		var mbe *http.MaxBytesError
		if errors.As(bodyErr, &mbe) {
			return nil, fmt.Errorf("request body exceeds the configured cap of %d bytes: %w",
				mbe.Limit, ErrBodyTooLarge)
		}
		return nil, fmt.Errorf("read request body: %w", bodyErr)
	}

	// Compute the path the function sees.
	path := r.URL.Path
	if stripPrefix != "" && strings.HasPrefix(path, stripPrefix) {
		path = strings.TrimPrefix(path, stripPrefix)
		if !strings.HasPrefix(path, "/") {
			path = "/" + path
		}
	} else {
		// Direct /fn/{id} invocation. Strip the /fn/<id> prefix so the
		// function sees the sub-path (or "/" for the root). With UUIDv7
		// IDs, the URL form and the DB form are identical.
		prefix := "/fn/" + fnID
		if strings.HasPrefix(path, prefix) {
			path = strings.TrimPrefix(path, prefix)
			if path == "" {
				path = "/"
			}
		}
	}
	// Preserve the query string. r.URL.Path excludes it by Go's URL
	// parsing convention; the raw query lives in r.URL.RawQuery and was
	// previously dropped on the floor before reaching the worker. The
	// adapter (Node + Python) parses the query out of event.path, so
	// re-attaching it here is enough to make req.query / event.query
	// available to handler code.
	if r.URL.RawQuery != "" {
		path = path + "?" + r.URL.RawQuery
	}

	headers := SanitizeForwardedHeaders(r.Header)
	headers["x-orva-function-id"] = fnID
	headers["x-orva-execution-id"] = execID
	headers["x-orva-timeout-ms"] = strconv.FormatInt(timeoutMS, 10)
	// v0.5 trace context. The function's adapter reads these (or the
	// equivalent ORVA_TRACE_ID / ORVA_SPAN_ID env vars) and forwards them
	// on F2F invokes / job enqueues so causal chains stay linked.
	if tID := trace.TraceID(r.Context()); tID != "" {
		headers["x-orva-trace-id"] = tID
	}
	if sID := trace.SpanID(r.Context()); sID != "" {
		headers["x-orva-span-id"] = sID
	}
	// v0.4 C1: streaming feature flag. Operator-tunable via system_config;
	// when off the adapters treat generators as buffered single-frame
	// responses (back-compat fallback). Default on.
	streamingOn, streamKeepaliveS := p.streamingConfig()
	headers["x-orva-streaming-enabled"] = strconv.Itoa(streamingOn)
	headers["x-orva-stream-keepalive-seconds"] = strconv.Itoa(streamKeepaliveS)

	// v0.4 A3: capture the inbound request for the dashboard's Replay
	// button. We piggy-back on the body bytes already in memory and on
	// the cached toggle so the hot path pays at most a small JSON marshal
	// + a non-blocking channel send.
	//
	// Cache-staleness tradeoff: replay_capture_enabled is read from
	// system_config every captureRefreshEvery (30s). Operators flipping
	// the toggle from the Settings page see it apply within one cycle —
	// vs. a SELECT-per-invoke that would cost ~50µs at p99. The cap is
	// likewise cached so the operator can shrink the maximum body size
	// without redeploying.
	reqJSON, _ := json.Marshal(request{
		Method:  r.Method,
		Path:    path,
		Headers: headers,
		Body:    string(body),
	})

	timeout := time.Duration(timeoutMS) * time.Millisecond
	if timeout <= 0 {
		timeout = 30 * time.Second
	}

	if p.Pool == nil {
		// Tests and tooling without a pool wired up: fail fast with a clear
		// message. The serve path always wires the pool.
		return &Result{}, fmt.Errorf("pool manager not configured")
	}

	acq, err := p.Pool.Acquire(r.Context(), fnID)
	if err != nil {
		return &Result{}, fmt.Errorf("pool acquire: %w", err)
	}
	var reqErr error
	defer func() { p.Pool.Release(acq, reqErr) }()
	if !p.Pool.AcceptsManagedVersion(acq, authorizedVersion) {
		return &Result{}, ErrInvocationVersionChanged
	}
	if facts, managed := acq.ManagedResources(); managed {
		timeout = facts.Timeout
		headers["x-orva-timeout-ms"] = strconv.FormatInt(timeout.Milliseconds(), 10)
		reqJSON, _ = json.Marshal(request{
			Method: r.Method, Path: path, Headers: headers, Body: string(body),
		})
	}
	// A rejected request never reached a sandbox and must not consume a
	// best-effort replay-capture write under overload.
	if p.DB != nil {
		if enabled, maxBytes := captureSettings(); enabled {
			p.captureRequest(fnID, execID, r.Method, path, r.Header, body, maxBytes)
		}
	}
	// Queue admission has its own short budget. The function's configured
	// timeout starts only once a sandbox is actually ready to execute it.
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	ctx = sandbox.WithExecution(ctx, sandbox.NewExecInfo(
		ctx, execID, trace.TraceID(r.Context()), trace.SpanID(r.Context()), 0, startTime))
	// reqErr is the error we pass back to Release — determines whether the
	// worker gets returned to the pool or killed.
	dres, err := acq.Worker.DispatchEx(ctx, reqJSON)
	var stderr []byte
	if dres != nil {
		stderr = p.finalizeStderr(r, fnID, execID, dres.Stderr())
	}
	result := &Result{Stderr: stderr, ColdStart: acq.ColdStart}
	if err != nil {
		reqErr = err
		if ctx.Err() == context.DeadlineExceeded {
			result.TimedOut = true
			// Wrap so the central error mapper can detect this via
			// errors.Is and emit 504 TIMEOUT instead of 503 SANDBOX_ERROR.
			return result, fmt.Errorf("function timed out after %s: %w", timeout, context.DeadlineExceeded)
		}
		return result, fmt.Errorf("dispatch: %w", err)
	}

	coldStartStr := "false"
	if acq.ColdStart {
		coldStartStr = "true"
	}
	CopyFunctionResponseHeaders(w, dres.Headers)
	w.Header().Set("X-Orva-Execution-ID", execID)
	w.Header().Set("X-Orva-Cold-Start", coldStartStr)

	sc := dres.StatusCode
	if sc == 0 {
		sc = 200
	}

	if !dres.Streaming {
		// Historical single-write path — preserves byte-for-byte parity
		// with pre-C1 behaviour for non-streaming handlers. The duration
		// header is the full wall-clock from request entry to body emit,
		// which on a buffered handler equals total response time.
		w.Header().Set("X-Orva-Duration-MS", strconv.FormatInt(time.Since(startTime).Milliseconds(), 10))
		p.SetBufferedWriteDeadline(w)
		w.WriteHeader(sc)
		// Check the write error. Discarding it recorded the execution as a
		// success when the client got nothing -- a broken pipe mid-body is
		// exactly the case where the executions row should not say 200.
		n, werr := w.Write([]byte(dres.Body))
		result.StatusCode = sc
		result.ResponseSize = n
		result.Wrote = true
		if werr != nil {
			return result, fmt.Errorf("write response: %w", werr)
		}
		return result, nil
	}

	// ── Streaming path (v0.4 C1) ─────────────────────────────────────
	//
	// Wire shape: adapter sent {"type":"response_start", ...}; we now loop
	// reading {"type":"chunk", ...} frames until a terminal
	// {"type":"response_end"} arrives. Each chunk is written + flushed so
	// the HTTP client sees TTFB = time-to-first-yield.
	//
	// Backpressure: the adapter blocks on its stdout write when this side
	// stops reading (kernel pipe buffer fills). The kernel pipe buffer
	// gives us ~64KiB of headroom before the handler's yield blocks —
	// good enough that a slow consumer slows the handler instead of OOM.
	//
	// HTTP/2 caveat: Flusher is not guaranteed on every ResponseWriter.
	// Standard library serves HTTP/1.1 keep-alive connections through a
	// chunked-transfer writer that DOES implement http.Flusher; HTTP/2
	// streams behave similarly via http2.responseWriter. If for some
	// reason the wrapped writer doesn't implement Flusher (custom
	// middleware, unusual TLS termination), we still write — the data
	// just gets buffered until the stream closes. We log nothing here
	// because the path runs per-request.

	// v0.4 polish: echo the streaming-config knobs as RESPONSE headers so
	// operators inspecting the wire (curl -v, load balancers, tcpdump) can
	// tell at a glance whether a given response was delivered as a stream
	// and what keepalive cadence was in effect. We reuse the values already
	// computed above for the request-side hint to the adapter.
	w.Header().Set("x-orva-streaming-enabled", strconv.Itoa(streamingOn))
	w.Header().Set("x-orva-stream-keepalive-seconds", strconv.Itoa(streamKeepaliveS))

	// v0.4 polish: rename Duration→Ttfb on streaming responses.
	//
	// On a streaming response, response headers are flushed at the moment
	// the FIRST chunk arrives — before the stream is finished. So a
	// "duration" header written here can only ever measure time-to-first-
	// byte, not total wall-clock. Naming it X-Orva-Duration-Ms is
	// misleading: a 30s stream would advertise "duration: 4ms".
	//
	// Picked Option B: rename the header to X-Orva-Ttfb-Ms so the wire
	// label matches what's measured. Total streaming duration is recorded
	// on the executions row by Forward's caller (server/invoke.go) and is
	// available via the executions REST/UI surfaces. Non-streaming
	// responses keep X-Orva-Duration-Ms unchanged for back-compat.
	w.Header().Set("X-Orva-Ttfb-Ms", strconv.FormatInt(time.Since(startTime).Milliseconds(), 10))

	flusher, _ := w.(http.Flusher)

	// Clear the server's write deadline for the streaming path, as the SSE
	// handler, the AI chat handler and the build-log handler all already do.
	// Without it a stream is severed at the default 60s WriteTimeout and the
	// worker is killed as a "client disconnect" -- while stream_max_seconds
	// defaults to 300 and is the cap the operator is told governs this. A
	// two-minute stream died at sixty seconds regardless of configuration.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})

	w.WriteHeader(sc)
	if flusher != nil {
		flusher.Flush() // push headers immediately so TTFB is measurable
	}

	// Hard cap — operator-tunable via system_config.stream_max_seconds.
	// This is a wall-clock fence: even if the handler keeps yielding, we
	// close the connection and let the pool reap the worker. Without this
	// a runaway generator could hold a worker for the entire lease.
	streamCap := streamMaxFallback
	if p.DB != nil {
		if secs := p.DB.GetSystemConfigInt("stream_max_seconds", 300); secs > 0 {
			streamCap = time.Duration(secs) * time.Second
		}
	}
	streamCtx, streamCancel := context.WithTimeout(r.Context(), streamCap)
	defer streamCancel()

	totalBytes := 0
	for {
		kind, data, err := dres.NextFrame(streamCtx)
		if err != nil {
			reqErr = err
			result.StatusCode = sc
			result.ResponseSize = totalBytes
			// Headers + status already flew. Nothing useful to write
			// back — return the error so the caller can record the
			// execution row as failed but DO NOT try to emit a JSON
			// envelope (Wrote=true tells invoke.go we're done).
			result.Wrote = true
			result.Stderr = p.finalizeStderr(r, fnID, execID, dres.Stderr())
			return result, fmt.Errorf("stream: %w", err)
		}
		if kind == "end" {
			break
		}
		// kind == "chunk"
		if len(data) == 0 {
			// Heartbeat — nothing to push to the wire. Flushing without
			// data is a no-op for HTTP/1.1 chunked, but we still flush to
			// be safe against intermediate buffering.
			if flusher != nil {
				flusher.Flush()
			}
			continue
		}
		n, werr := w.Write(data)
		totalBytes += n
		if werr != nil {
			// Client disconnected. Cancel the parent ctx so the worker's
			// next stdin/stdout op unblocks and the pool reaps it. We
			// return the disconnect as the request error so Release
			// kills the worker (mid-stream is unrecoverable).
			reqErr = werr
			streamCancel()
			result.StatusCode = sc
			result.ResponseSize = totalBytes
			result.Wrote = true
			result.Stderr = p.finalizeStderr(r, fnID, execID, dres.Stderr())
			return result, fmt.Errorf("stream write: %w", werr)
		}
		if flusher != nil {
			flusher.Flush()
		}
	}

	result.StatusCode = sc
	result.ResponseSize = totalBytes
	result.Wrote = true
	result.Stderr = p.finalizeStderr(r, fnID, execID, dres.Stderr())
	return result, nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…(truncated)"
}

// redactCapturedHeaders lower-cases the inbound headers and replaces every
// credential in redactHeaders with "[REDACTED]".
func redactCapturedHeaders(hdr http.Header) map[string]string {
	redacted := make(map[string]string, len(hdr))
	for k, v := range hdr {
		if len(v) == 0 {
			continue
		}
		lower := strings.ToLower(k)
		if redactHeaders[lower] {
			redacted[lower] = redactedValue
			continue
		}
		redacted[lower] = v[0]
	}
	return redacted
}

// captureRequest builds the captured-request envelope for the dashboard's
// Replay button (v0.4 A3) and queues it via the async writer. Sensitive
// header values (see redactHeaders) are replaced with "[REDACTED]" before
// the JSON serialise — the on-disk row never contains a credential.
//
// Bodies larger than maxBytes are cut to maxBytes with truncated=1 so
// the replay handler can refuse them (replay would be inaccurate).
//
// The function never returns an error — capture is best-effort and any
// failure must not affect the in-flight invocation.
func (p *Proxy) captureRequest(fnID, execID, method, path string, hdr http.Header, body []byte, maxBytes int64) {
	if maxBytes <= 0 {
		maxBytes = 1 << 20 // 1MiB safety floor
	}

	headersJSON, err := json.Marshal(redactCapturedHeaders(hdr))
	if err != nil {
		// JSON of a string-string map can only fail on memory pressure;
		// give up rather than corrupt the row.
		return
	}

	truncated := false
	captured := body
	if int64(len(body)) > maxBytes {
		captured = body[:maxBytes]
		truncated = true
	}

	// Copy the slice — body's backing array is owned by the request and
	// we're handing this off to a different goroutine (the async writer).
	bodyCopy := make([]byte, len(captured))
	copy(bodyCopy, captured)

	p.DB.AsyncInsertExecutionRequest(&database.ExecutionRequest{
		ExecutionID: execID,
		FunctionID:  fnID,
		Method:      method,
		Path:        path,
		HeadersJSON: string(headersJSON),
		Body:        bodyCopy,
		Truncated:   truncated,
		CapturedAt:  time.Now().UnixMilli(),
	})
}

// CopyFunctionResponseHeaders relays a function's response headers and then
// applies the isolation guards. Every entrypoint that returns function output
// to a client (invocation, replay) must use it, so none can serve a handler's
// bytes without the sandbox CSP and nosniff.
func CopyFunctionResponseHeaders(w http.ResponseWriter, headers map[string]string) {
	for k, v := range headers {
		if hopByHopResponseHeader(k) {
			// The adapter copies every header off its fetch Response, so an
			// idiomatic proxy handler forwards content-length (compressed)
			// and content-encoding: gzip alongside a body Go has already
			// decoded. Go honours the explicit length and truncates.
			continue
		}
		w.Header().Set(k, v)
	}
	applyFunctionResponseGuards(w)
}

// hopByHopResponseHeader reports whether a header the adapter handed back
// describes ITS transfer rather than ours, and so must not be relayed.
func hopByHopResponseHeader(k string) bool {
	switch strings.ToLower(strings.TrimSpace(k)) {
	case "content-length", "content-encoding", "transfer-encoding",
		"connection", "keep-alive", "proxy-authenticate",
		"proxy-authorization", "te", "trailer", "upgrade":
		return true
	}
	return false
}

// applyFunctionResponseGuards stops function output from acting as the
// dashboard.
//
// Function responses share an origin with /web and /api, the session cookie
// is Path=/ with SameSite=Lax, and auth_mode defaults to "none" -- so a
// public function that reflects any part of its input is same-origin XSS:
// script in that response could drive /api/v1/keys with the operator's
// cookie attached.
//
// The control is the ORIGIN, not the content. `sandbox` without
// allow-same-origin puts the document in an opaque origin, so its script
// cannot read or issue credentialed same-origin requests to the control
// plane. Scripts and forms are explicitly allowed, because functions
// legitimately serve interactive pages: Orva ships a guestbook template that
// posts a form and runs an inline character counter, and the first version
// of this policy -- default-src 'none' with a bare `sandbox` -- made every
// such page inert.
//
// allow-scripts WITHOUT allow-same-origin is the safe pairing. Granting both
// together would let the document remove its own sandbox.
//
// Applied after the adapter's own headers and unconditionally, so a handler
// cannot opt itself out.
func applyFunctionResponseGuards(w http.ResponseWriter) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy",
		"sandbox allow-scripts allow-forms allow-popups allow-downloads; "+
			"frame-ancestors 'none'; base-uri 'none'")
}
