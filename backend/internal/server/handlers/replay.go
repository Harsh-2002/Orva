package handlers

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Harsh-2002/Orva/backend/internal/database"
	"github.com/Harsh-2002/Orva/backend/internal/executionlogs"
	"github.com/Harsh-2002/Orva/backend/internal/metrics"
	"github.com/Harsh-2002/Orva/backend/internal/pool"
	"github.com/Harsh-2002/Orva/backend/internal/proxy"
	"github.com/Harsh-2002/Orva/backend/internal/registry"
	"github.com/Harsh-2002/Orva/backend/internal/sandbox"
	"github.com/Harsh-2002/Orva/backend/internal/sdkauth"
	"github.com/Harsh-2002/Orva/backend/internal/server/handlers/respond"
	"github.com/Harsh-2002/Orva/backend/internal/trace"
	"github.com/Harsh-2002/Orva/internal/ids"
)

// ReplayHandler powers POST /api/v1/executions/{id}/replay (v0.4 A3).
//
// We re-build the same event-JSON envelope the proxy assembles for a
// fresh /fn/ invocation, then dispatch via the warm pool. The result
// table records a brand-new execution row whose replay_of column points
// at the original — chaining replays is allowed (replay of a replay).
type ReplayHandler struct {
	DB                   *database.Database
	Registry             *registry.Registry
	Pool                 *pool.Manager
	Metrics              *metrics.Metrics
	SDKAuth              *sdkauth.Authenticator
	BufferedWriteTimeout time.Duration

	// Managed requires the pool to be a managed Manager and re-checks, on the
	// acquired worker, that the Factory serving it is the current function
	// version; it takes the timeout from that Factory. A pool without managed
	// resources is refused rather than served as a legacy pool.
	Managed bool

	// PublishEvent fans the new execution out to the SSE hub so the
	// dashboard's InvocationsLog prepends the replay row without polling.
	PublishEvent func(eventType string, data any)
}

// adapterRequest mirrors the shape proxy.Forward serializes into stdin.
// Kept private so the redaction list lives entirely with proxy.go.
type adapterRequest struct {
	Method  string            `json:"method"`
	Path    string            `json:"path"`
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
}

// adapterResponse mirrors what the worker writes back.
type adapterResponse struct {
	StatusCode int               `json:"statusCode"`
	Headers    map[string]string `json:"headers"`
	Body       string            `json:"body"`
}

// Replay handles POST /api/v1/executions/{id}/replay.
//
// 404 — no captured request for that execution (capture was disabled at
//
//	the time, or the row was purged).
//
// 410 — the captured body was truncated; replay would be inaccurate, so
//
//	we refuse rather than silently corrupt downstream state.
//
// 502 — worker dispatch failed.
// 504 — the function timed out during the replay.
//
// On success the response carries the replayed body verbatim (the same
// shape the F2F handler returns) plus a JSON metadata header set so the
// frontend can open a fresh drawer for the new execution row.
func (h *ReplayHandler) Replay(w http.ResponseWriter, r *http.Request) {
	reqID := r.Header.Get("X-Request-ID")

	origID := extractReplayExecID(r.URL.Path)
	if origID == "" {
		respond.Error(w, http.StatusBadRequest, "INVALID_REQUEST",
			"missing execution ID", reqID)
		return
	}

	captured, err := h.DB.GetExecutionRequest(origID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			respond.Error(w, http.StatusNotFound, "NOT_FOUND",
				"no captured request for this execution (capture may have been disabled)", reqID)
			return
		}
		respond.Error(w, http.StatusInternalServerError, "INTERNAL",
			"failed to load captured request: "+err.Error(), reqID)
		return
	}
	if captured.Truncated {
		respond.Error(w, http.StatusGone, "REQUEST_TRUNCATED",
			"captured request body was truncated at the configured cap; replay is refused because it would not match the original", reqID)
		return
	}

	// Find the original execution to learn its function_id. The function
	// the operator wants to replay against is always the one that ran
	// originally — we don't accept a function_id override on this path.
	origExec, err := h.DB.GetExecution(origID)
	if err != nil {
		respond.Error(w, http.StatusNotFound, "NOT_FOUND",
			"original execution not found", reqID)
		return
	}

	fn, err := h.Registry.Get(origExec.FunctionID)
	if err != nil {
		respond.Error(w, http.StatusNotFound, "FUNCTION_GONE",
			"function for this execution no longer exists", reqID)
		return
	}
	if fn.Status != "active" {
		respond.Error(w, http.StatusServiceUnavailable, "NOT_ACTIVE",
			"function is not active (status="+fn.Status+")", reqID)
		return
	}
	executionLease, admitted := reserveExecution(w, r, h.DB, reqID)
	if !admitted {
		return
	}
	defer executionLease.Cancel()

	// Generate the new execution ID up-front so the captured event-JSON
	// carries the new id (function code that logs `execution_id` shows
	// the right one).
	newExecID := ids.New()

	// Rebuild the headers map from the stored JSON. Sensitive headers
	// landed as the literal string "[REDACTED]" — those flow through to
	// the function unchanged. Operators that need to replay with a fresh
	// credential can do so by re-issuing the original request manually.
	rebuiltHeaders := map[string]string{}
	if captured.HeadersJSON != "" {
		_ = json.Unmarshal([]byte(captured.HeadersJSON), &rebuiltHeaders)
	}
	// Stamp the standard Orva-internal headers the proxy normally adds.
	// Replay creates a fresh root trace — we don't reuse the original
	// trace_id because operators expect to debug the replay independently
	// (and the original trace is preserved for comparison).
	traceID := trace.NewTraceID()
	spanID := trace.NewSpanID()
	rebuiltHeaders["x-orva-function-id"] = fn.ID
	rebuiltHeaders["x-orva-execution-id"] = newExecID
	rebuiltHeaders["x-orva-trigger"] = "replay"
	rebuiltHeaders["x-orva-timeout-ms"] = strconv.FormatInt(fn.TimeoutMS, 10)
	rebuiltHeaders["x-orva-trace-id"] = traceID
	rebuiltHeaders["x-orva-span-id"] = spanID

	timeout := time.Duration(fn.TimeoutMS) * time.Millisecond
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	if h.Pool == nil {
		respond.Error(w, http.StatusServiceUnavailable, "POOL_ERROR",
			"pool manager not configured", reqID)
		return
	}

	if h.Metrics != nil {
		h.Metrics.ActiveRequests.Add(1)
		defer h.Metrics.ActiveRequests.Add(-1)
	}

	start := time.Now()
	w = respond.BufferWriteDeadline(w, h.BufferedWriteTimeout)
	acq, err := h.Pool.Acquire(r.Context(), fn.ID)
	if err != nil {
		// Use the shared taxonomy rather than flattening everything to a
		// bare 503 POOL_ERROR. invokeError distinguishes FUNCTION_BUSY (with
		// Retry-After), MEMORY_EXHAUSTED, EGRESS_POLICY_UNAVAILABLE and
		// TIMEOUT; without it an SDK retrying on this path cannot tell a
		// concurrency cap it should back off from from a host OOM it should
		// not, and the error codes documented in docs/ERRORS.md only ever
		// appeared on one of the five invoke entrypoints.
		status, opts := invokeError(err, fn, reqID)
		respond.ErrorWithDetail(w, status, opts)
		return
	}
	var reqErr error
	defer func() { h.Pool.Release(acq, reqErr) }()
	if h.Managed {
		facts, managed := acq.ManagedResources()
		if !managed {
			respond.Error(w, http.StatusServiceUnavailable, "UNAVAILABLE",
				"managed replay requires a managed worker pool", reqID)
			return
		}
		if !h.Pool.AcceptsManagedVersion(acq, fn.Version) {
			status, opts := invokeError(proxy.ErrInvocationVersionChanged, fn, reqID)
			respond.ErrorWithDetail(w, status, opts)
			return
		}
		timeout = facts.Timeout
		rebuiltHeaders["x-orva-timeout-ms"] = strconv.FormatInt(timeout.Milliseconds(), 10)
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()

	event := adapterRequest{
		Method:  captured.Method,
		Path:    captured.Path,
		Headers: rebuiltHeaders,
		Body:    string(captured.Body),
	}
	eventJSON, _ := json.Marshal(event)

	releaseExecution := h.SDKAuth.BindExecution(newExecID, fn.ID, traceID, spanID, start, 0)
	defer releaseExecution()
	ctx = sandbox.WithExecution(ctx, sandbox.NewExecInfo(ctx, newExecID, traceID, spanID, 0, start))
	respJSON, stderr, err := acq.Worker.Dispatch(ctx, eventJSON)
	duration := time.Since(start)
	stderr = executionlogs.Process(h.DB, stderr, fn.ID, newExecID, traceID, spanID)
	if h.Metrics != nil {
		h.Metrics.RecordDuration(duration)
		h.Metrics.RecordInvocation(acq.ColdStart)
	}

	if err != nil {
		reqErr = err
		errMsg := err.Error()
		if len(errMsg) > 1024 {
			errMsg = errMsg[:1024] + "…(truncated)"
		}
		h.DB.AsyncInsertExecutionFinalReplay(
			&database.Execution{
				ID:         newExecID,
				FunctionID: fn.ID,
				Status:     "error",
				ColdStart:  acq.ColdStart,
				TraceID:    traceID,
				SpanID:     spanID,
				Trigger:    "replay",
				StartedAt:  start,
			},
			duration.Milliseconds(), 0, errMsg, 0, origID, executionLease,
		)
		if h.Metrics != nil {
			h.Metrics.Baselines.FinalizeExecution(h.DB, newExecID, fn.ID, "error", acq.ColdStart, duration.Milliseconds())
		}
		if len(stderr) > 0 {
			h.DB.AsyncInsertExecutionLog(&database.ExecutionLog{
				ExecutionID: newExecID,
				FunctionID:  fn.ID,
				Stderr:      string(stderr),
			})
		}
		h.publishExecution(newExecID, fn, "error", 0, duration.Milliseconds(), 0, acq.ColdStart, origID)

		status := http.StatusBadGateway
		code := "REPLAY_FAILED"
		if errors.Is(err, context.DeadlineExceeded) {
			status = http.StatusGatewayTimeout
			code = "TIMEOUT"
		}
		respond.Error(w, status, code, errMsg, reqID)
		return
	}

	var resp adapterResponse
	if err := json.Unmarshal(respJSON, &resp); err != nil {
		reqErr = err
		h.DB.AsyncInsertExecutionFinalReplay(
			&database.Execution{
				ID: newExecID, FunctionID: fn.ID, Status: "error",
				ColdStart: acq.ColdStart, TraceID: traceID, SpanID: spanID,
				Trigger: "replay", StartedAt: start,
			},
			duration.Milliseconds(), http.StatusBadGateway,
			"adapter returned invalid response: "+err.Error(), 0, origID, executionLease,
		)
		respond.Error(w, http.StatusBadGateway, "INVALID_RESPONSE",
			"adapter returned invalid response: "+err.Error(), reqID)
		return
	}

	sc := resp.StatusCode
	if sc == 0 {
		sc = 200
	}
	execStatus := "success"
	if sc >= 500 {
		execStatus = "error"
	}
	h.DB.AsyncInsertExecutionFinalReplay(
		&database.Execution{
			ID:         newExecID,
			FunctionID: fn.ID,
			Status:     execStatus,
			ColdStart:  acq.ColdStart,
			TraceID:    traceID,
			SpanID:     spanID,
			Trigger:    "replay",
			StartedAt:  start,
		},
		duration.Milliseconds(), sc, "", len(resp.Body), origID, executionLease,
	)
	if h.Metrics != nil {
		h.Metrics.Baselines.FinalizeExecution(h.DB, newExecID, fn.ID, execStatus, acq.ColdStart, duration.Milliseconds())
	}
	if len(stderr) > 0 {
		h.DB.AsyncInsertExecutionLog(&database.ExecutionLog{
			ExecutionID: newExecID,
			FunctionID:  fn.ID,
			Stderr:      string(stderr),
		})
	}
	h.publishExecution(newExecID, fn, execStatus, sc, duration.Milliseconds(), len(resp.Body), acq.ColdStart, origID)

	// Pass the worker's headers through verbatim so a JSON function
	// stays JSON, plus an Orva-prefixed metadata pair so the dashboard
	// can swap the open drawer to the new execution without polling.
	proxy.CopyFunctionResponseHeaders(w, resp.Headers)
	w.Header().Set("X-Orva-Execution-ID", newExecID)
	w.Header().Set("X-Orva-Replay-Of", origID)
	w.Header().Set("X-Orva-Duration-MS", strconv.FormatInt(duration.Milliseconds(), 10))
	w.WriteHeader(sc)
	_, _ = w.Write([]byte(resp.Body))
}

func (h *ReplayHandler) publishExecution(id string, fn *database.Function, status string, statusCode int, durationMS int64, responseSize int, coldStart bool, replayOf string) {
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
		"replay_of":     replayOf,
	})
}

// extractReplayExecID parses /api/v1/executions/{id}/replay.
func extractReplayExecID(path string) string {
	const prefix = "/api/v1/executions/"
	const suffix = "/replay"
	if !strings.HasPrefix(path, prefix) || !strings.HasSuffix(path, suffix) {
		return ""
	}
	mid := strings.TrimPrefix(path, prefix)
	mid = strings.TrimSuffix(mid, suffix)
	if mid == "" || strings.Contains(mid, "/") {
		return ""
	}
	return mid
}
