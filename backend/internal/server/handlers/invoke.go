package handlers

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/Harsh-2002/Orva/backend/internal/database"
	"github.com/Harsh-2002/Orva/backend/internal/metrics"
	"github.com/Harsh-2002/Orva/backend/internal/proxy"
	"github.com/Harsh-2002/Orva/backend/internal/registry"
	"github.com/Harsh-2002/Orva/backend/internal/sandbox"
	"github.com/Harsh-2002/Orva/backend/internal/secrets"
	"github.com/Harsh-2002/Orva/backend/internal/server/handlers/respond"
	"github.com/Harsh-2002/Orva/backend/internal/trace"
	"github.com/Harsh-2002/Orva/internal/ids"
)

// InvokeHandler handles function invocation requests.
type InvokeHandler struct {
	Registry *registry.Registry
	Proxy    *proxy.Proxy
	DB       *database.Database
	Metrics  *metrics.Metrics
	Secrets  *secrets.Manager
	DataDir  string

	// PublishEvent is fired after every invocation so the SSE event hub can
	// stream execution rows to live UI clients (Dashboard recent invocations
	// + InvocationsLog). Best-effort; non-blocking. Wired in server.New from
	// events.Hub.Publish.
	PublishEvent func(eventType string, data any)

	// rateLimiter is initialized lazily on first request so existing tests
	// that build the handler with zero-value fields keep working. Keyed by
	// (fn_id, client_ip).
	rateLimiterOnce sync.Once
	rateLimiter     *rateLimiter
}

// ServeHTTP is the hot path for function invocation. It accepts two path
// shapes:
//   - /fn/{id}/... — direct invoke (id is the short form without "fn_" prefix)
//   - any custom route previously registered via /api/v1/routes that maps
//     a user-chosen path (e.g. /webhooks/stripe) to a function_id
func (h *InvokeHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.serveHTTP(w, r, false)
}

// ServeManagedHTTP never consults the legacy custom-route table.
func (h *InvokeHandler) ServeManagedHTTP(w http.ResponseWriter, r *http.Request) {
	h.serveHTTP(w, r, true)
}

func (h *InvokeHandler) serveHTTP(w http.ResponseWriter, r *http.Request, managed bool) {
	responseStart := time.Now()
	defer func() {
		if h.Metrics != nil {
			h.Metrics.RecordResponseDuration(time.Since(responseStart))
		}
	}()
	reqID := r.Header.Get("X-Request-ID")

	var fnID string
	// Prefix we should strip from the incoming request path before handing
	// it to the sandboxed function. For /fn/{id} this is handled inside
	// proxy.Forward; for custom routes we compute the strip here based on
	// whether the match was exact or a `/prefix/*` match.
	var stripPrefix string

	// A direct /fn/ call never consults the custom-route table. A "/*" route
	// prefix-matches every path, so letting routes win here would let anyone
	// who can write a route redirect the whole instance's /fn/ traffic into a
	// function of their choosing — including requests aimed at functions with
	// a stricter auth_mode, since auth is checked against the resolved id.
	if strings.HasPrefix(r.URL.Path, "/fn/") {
		fnID = extractFnID(r.URL.Path)
	} else {
		var route *database.Route
		var matched string
		var err error
		if managed {
			route, matched, err = h.DB.MatchManagedRoute(r.Context(), r.URL.Path)
			if err != nil {
				respond.Error(w, http.StatusServiceUnavailable, "UNAVAILABLE", "Managed route lookup unavailable", reqID)
				return
			}
		} else {
			route, matched, err = h.DB.MatchRoute(r.URL.Path)
		}
		if err == nil && route != nil {
			if route.Methods != "*" && route.Methods != "" {
				allowed := false
				for _, m := range strings.Split(route.Methods, ",") {
					if strings.EqualFold(strings.TrimSpace(m), r.Method) {
						allowed = true
						break
					}
				}
				if !allowed {
					respond.Error(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED",
						"method not allowed for this route", reqID)
					return
				}
			}
			fnID = route.FunctionID
			stripPrefix = matched
		}
	}

	// Neither a /fn/ path nor a registered custom route.
	if fnID == "" {
		respond.Error(w, http.StatusNotFound, "NOT_FOUND", "no function for this path", reqID)
		return
	}

	// Registry lookup.
	fn, err := h.Registry.Get(fnID)
	if err != nil {
		respond.Error(w, http.StatusNotFound, "NOT_FOUND", "function not found", reqID)
		return
	}

	// Status gate:
	// - "active": proceed normally.
	// - "building" AND a prior code directory exists: serve with the old
	//   code (zero-downtime redeploy). This is the Heroku/Vercel model.
	// - "building" with no prior code, or any other non-active status:
	//   respond 503 with Retry-After so clients can poll.
	if fn.Status != "active" {
		if fn.Status == "building" && hasPriorCode(h.DataDir, fn.ID) {
			// Fall through — the warm pool still has workers bound to the
			// old code dir. Fresh deploys won't hit this branch because
			// there's no prior code yet.
		} else {
			status := http.StatusConflict
			code := "NOT_ACTIVE"
			msg := fmt.Sprintf("function status is %q, must be active", fn.Status)
			if fn.Status == "building" {
				status = http.StatusServiceUnavailable
				code = "BUILDING"
				msg = "deployment in progress"
				w.Header().Set("Retry-After", "5")
			}
			respond.Error(w, status, code, msg, reqID)
			return
		}
	}

	// Per-function auth gate. auth_mode='none' (default) is a no-op and
	// keeps the public-by-default contract; 'platform_key' and 'signed' are
	// opt-in. authorizeInvoke writes the error response itself on failure.
	if code := h.authorizeInvoke(w, r, fn); code != "" {
		return
	}

	// Per-function rate limit. perMin == 0 short-circuits inside Allow.
	if fn.RateLimitPerMin > 0 {
		h.rateLimiterOnce.Do(func() { h.rateLimiter = newRateLimiter() })
		if !h.rateLimiter.Allow(fn.ID, clientIP(r), fn.RateLimitPerMin) {
			w.Header().Set("Retry-After", "60")
			respond.Error(w, http.StatusTooManyRequests, "RATE_LIMITED",
				fmt.Sprintf("rate limit exceeded (%d req/min per IP)", fn.RateLimitPerMin), reqID)
			return
		}
	}
	// Completion capacity is reserved before the sandbox can run. Once user
	// code has side effects, a full SQLite writer queue cannot safely turn
	// that invocation into a retryable error or silently lose its record.
	executionLease, admitted := reserveExecution(w, r, h.DB, reqID)
	if !admitted {
		return
	}
	defer executionLease.Cancel()

	// Generate execution ID — UUIDv7 so executions sort by creation
	// time naturally (the highest-volume table benefits most from
	// time-clustered B-tree inserts).
	execID := ids.New()

	// Set here rather than on the success path alone: a timeout or a crashed
	// sandbox answers from this handler, and its stderr is stored too, so the
	// caller needs the id to fetch the logs for exactly the runs that failed.
	w.Header().Set("X-Orva-Execution-ID", execID)

	// HTTP-rooted span. Trace ID was set by requestIDMiddleware; we add
	// the span ID for this execution and stamp the trigger label.
	traceID := trace.TraceID(r.Context())
	parentSpan := trace.ParentSpanID(r.Context()) // empty for true HTTP roots; non-empty if an external W3C parent was honored
	spanID := trace.NewSpanID()
	traceCtx := trace.WithSpanID(r.Context(), spanID)
	traceCtx = trace.WithTrigger(traceCtx, "http")
	r = r.WithContext(traceCtx)

	// Track active requests.
	h.Metrics.ActiveRequests.Add(1)
	defer h.Metrics.ActiveRequests.Add(-1)

	start := time.Now()

	// Set context timeout from function config.
	timeoutMS := fn.TimeoutMS
	if timeoutMS <= 0 {
		timeoutMS = 30000
	}

	// Resolve the code directory for this function.
	// The deploy handler stores code at DataDir/functions/<fn_id>/code/
	codeDir := h.DataDir + "/functions/" + fn.ID + "/code"

	// Determine language.
	lang := sandbox.Language(fn.Runtime)

	// No env is built here: a warm worker's environment is fixed at spawn, so
	// pool.buildEnv merges env_vars + decrypted secrets there. Decrypting them
	// per request only to discard them was pure cost on the hot path.

	// Clear the server deadline before waiting for a worker. An expired
	// deadline cannot be extended when the function is ready to reply.
	if h.Proxy.Config.BufferedWriteTimeout > 0 {
		_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
	}
	result, err := h.Proxy.Forward(
		w, r, codeDir, lang,
		fnID, execID, timeoutMS,
		fn.CPUs,
		stripPrefix,
		true, start, fn.Version,
	)

	duration := time.Since(start)
	h.Metrics.RecordDuration(duration)
	if result != nil {
		h.Metrics.RecordInvocation(result.ColdStart)
	} else {
		h.Metrics.RecordInvocation(true)
	}

	if err != nil {
		errMsg := err.Error()
		if len(errMsg) > 1024 {
			errMsg = errMsg[:1024] + "…(truncated)"
		}
		statusCode := 0
		if result != nil {
			statusCode = result.StatusCode
		}
		coldStart := result != nil && result.ColdStart
		exec := &database.Execution{
			ID: execID, FunctionID: fn.ID, Status: "error", ColdStart: coldStart,
			TraceID: traceID, SpanID: spanID, ParentSpanID: parentSpan, Trigger: "http",
			StartedAt: start,
		}
		h.observeExecutionBaseline(exec, duration.Milliseconds())
		h.DB.AsyncInsertExecutionFinal(exec, duration.Milliseconds(), statusCode, errMsg, 0, executionLease)
		if result != nil && len(result.Stderr) > 0 {
			h.DB.AsyncInsertExecutionLog(&database.ExecutionLog{
				ExecutionID: execID,
				FunctionID:  fn.ID,
				Stderr:      string(result.Stderr),
			})
		}
		h.publishExecution(execID, fn, "error", statusCode, duration.Milliseconds(), 0, coldStart)

		// Map the failure to an HTTP status via the central error taxonomy.
		// proxy.Forward only writes to w on success — so on error we always
		// emit our own envelope.
		if result == nil || !result.Wrote {
			status, opts := invokeError(err, fn, reqID)
			// Override message with the truncated err string for ops parity.
			if opts.Message == "" || opts.Code == "SANDBOX_ERROR" {
				opts.Message = errMsg
			}
			h.Proxy.SetBufferedWriteDeadline(w)
			respond.ErrorWithDetail(w, status, opts)
		}
		return
	}

	execStatus := "success"
	if result.StatusCode >= 500 {
		execStatus = "error"
	}
	exec := &database.Execution{
		ID: execID, FunctionID: fn.ID, Status: execStatus, ColdStart: result.ColdStart,
		TraceID: traceID, SpanID: spanID, ParentSpanID: parentSpan, Trigger: "http",
		StartedAt: start,
	}
	h.observeExecutionBaseline(exec, duration.Milliseconds())
	h.DB.AsyncInsertExecutionFinal(exec, duration.Milliseconds(), result.StatusCode, "", result.ResponseSize, executionLease)
	// Persist stderr after the execution row so the FK constraint is satisfied.
	if len(result.Stderr) > 0 {
		h.DB.AsyncInsertExecutionLog(&database.ExecutionLog{
			ExecutionID: execID,
			FunctionID:  fn.ID,
			Stderr:      string(result.Stderr),
		})
	}
	h.publishExecution(execID, fn, execStatus, result.StatusCode, duration.Milliseconds(), result.ResponseSize, result.ColdStart)
}

// reserveExecution protects an execution's final row before an HTTP
// entrypoint can dispatch user code. The bounded wait is separate from the
// configured function timeout, which begins only after worker acquisition.
func reserveExecution(w http.ResponseWriter, r *http.Request, db *database.Database, reqID string) (*database.ExecutionLease, bool) {
	reserveCtx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	lease, err := db.ReserveExecution(reserveCtx)
	if err != nil {
		respond.ErrorWithDetail(w, http.StatusTooManyRequests, respond.ErrorOpts{
			Code: "STORAGE_BACKPRESSURE", Message: "execution storage is catching up",
			RequestID: reqID, RetryAfterS: 1,
			Hint: "back off briefly and retry; no function code ran",
		})
		return nil, false
	}
	return lease, true
}

func (h *InvokeHandler) observeExecutionBaseline(exec *database.Execution, durationMS int64) {
	if h.Metrics == nil || h.Metrics.Baselines == nil {
		return
	}
	isOutlier, p95 := h.Metrics.Baselines.ObserveExecution(exec.FunctionID, exec.Status, exec.ColdStart, durationMS)
	exec.IsOutlier = isOutlier
	if p95 > 0 {
		exec.BaselineP95MS = &p95
	}
}

// publishExecution fires an `event: execution` to the SSE hub so the live
// UI panels (Dashboard recent invocations, InvocationsLog) prepend the
// new row without polling. The payload mirrors the Execution shape the
// list endpoint already returns.
func (h *InvokeHandler) publishExecution(id string, fn *database.Function, status string, statusCode int, durationMS int64, responseSize int, coldStart bool) {
	if h.PublishEvent == nil {
		return
	}
	now := time.Now().UTC()
	h.PublishEvent("execution", map[string]any{
		"id":            id,
		"function_id":   fn.ID,
		"function_name": fn.Name,
		"status":        status,
		"status_code":   statusCode,
		"duration_ms":   durationMS,
		"response_size": responseSize,
		"cold_start":    coldStart,
		"started_at":    now.Format(time.RFC3339Nano),
		"finished_at":   now.Format(time.RFC3339Nano),
	})
}

// hasPriorCode returns true if the function has a built, active code version
// from a previous successful deploy. Used during a redeploy-after-failure so
// live traffic keeps hitting the last-good version instead of 503ing while the
// new build runs.
//
// The active version is the `current` symlink → versions/<hash>. os.Stat
// follows the symlink, so this is true iff a built version is live. (The
// pre-versioning layout used a flat `code/` dir; that path no longer exists,
// so the old `.../code` check was dead — this branch always fell through to a
// 503 even when a prior version was available to serve.)
func hasPriorCode(dataDir, fnID string) bool {
	if dataDir == "" {
		return false
	}
	st, err := os.Stat(dataDir + "/functions/" + fnID + "/current")
	return err == nil && st.IsDir()
}

// extractFnID pulls the function ID from paths like /fn/{id} or
// /fn/{id}/sub/path. With UUIDv7 IDs, the URL form and the DB form are
// identical — no prefix-stripping or re-adding.
func extractFnID(path string) string {
	const prefix = "/fn/"
	if !strings.HasPrefix(path, prefix) {
		return ""
	}
	remainder := strings.TrimPrefix(path, prefix)
	if idx := strings.Index(remainder, "/"); idx >= 0 {
		return remainder[:idx]
	}
	return remainder
}
