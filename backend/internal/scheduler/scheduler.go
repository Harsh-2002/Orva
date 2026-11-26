// Package scheduler runs background time-based work for Orva: cron
// triggers (Phase 1), KV TTL sweeps (Phase 3), and queued background
// jobs (Phase 5). Each concern is a tick on the same goroutine so we
// don't grow goroutine sprawl as the feature set expands.
package scheduler

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Harsh-2002/Orva/backend/internal/database"
	"github.com/Harsh-2002/Orva/backend/internal/executionlogs"
	"github.com/Harsh-2002/Orva/backend/internal/firewall"
	"github.com/Harsh-2002/Orva/backend/internal/metrics"
	"github.com/Harsh-2002/Orva/backend/internal/pool"
	"github.com/Harsh-2002/Orva/backend/internal/sandbox"
	"github.com/Harsh-2002/Orva/backend/internal/sdkauth"
	"github.com/Harsh-2002/Orva/backend/internal/server/events"
	"github.com/Harsh-2002/Orva/backend/internal/trace"
	"github.com/Harsh-2002/Orva/backend/internal/workloadasync"
	"github.com/Harsh-2002/Orva/backend/internal/workloadiam"
	"github.com/Harsh-2002/Orva/internal/ids"
	"github.com/robfig/cron/v3"
)

// cronParser supports the standard 5-field expression with all the usual
// shorthands (@hourly, @daily, @weekly, @monthly, @yearly) and ranges.
// ParseCronExpr returns a Schedule the scheduler can use to compute the
// next fire time. Exposed so handlers can validate user input before
// persisting the row.
func ParseCronExpr(expr string) (cron.Schedule, error) {
	return workloadasync.ParseCronExpr(expr)
}

// NextCronRun returns the next occurrence strictly after now. It is the
// deliberate-reschedule contract for handlers and the scheduler: a valid parse
// whose Next() is zero, or not in the future, is rejected rather than stored as
// a next_run_at that would make the row permanently due.
func NextCronRun(expr string, loc *time.Location, now time.Time) (time.Time, error) {
	if loc == nil {
		loc = time.UTC
	}
	sched, err := ParseCronExpr(expr)
	if err != nil {
		return time.Time{}, err
	}
	next := sched.Next(now.In(loc)).UTC()
	if !cronNextIsValid(next, now.UTC(), nil) {
		return time.Time{}, errors.New("no future occurrence")
	}
	return next, nil
}

// cronNextIsValid also rejects a successor that does not advance past the
// occurrence a claim is consuming.
func cronNextIsValid(next, now time.Time, observed *time.Time) bool {
	return !next.IsZero() && next.After(now) && (observed == nil || next.After(*observed))
}

// loadLocationOr returns the IANA location for `name`, falling back to
// UTC for unknown / empty names. Activity-critical paths use this so a
// silently-corrupted timezone column can't crash the scheduler.
func loadLocationOr(name string) *time.Location {
	if name == "" {
		return time.UTC
	}
	loc, err := time.LoadLocation(name)
	if err != nil || loc == nil {
		return time.UTC
	}
	return loc
}

// Scheduler owns the timer goroutine. Constructed once at server boot
// and started immediately after the HTTP server is listening so cron
// fires don't compete with the prewarm path on a cold container.
type Scheduler struct {
	db      *database.Database
	pool    *pool.Manager
	dataDir string

	// hub is the in-process events broker. Optional — tests can pass
	// nil and the scheduler stays usable; webhook fanout is the only
	// consumer that cares.
	hub *events.Hub

	// Tick intervals for each loop. Cron fires due rows; KV sweeps
	// expired entries; jobs claims due jobs and dispatches them;
	// webhooks delivers queued event payloads. All have sane defaults
	// but are exported via setters for tests.
	cronInterval    time.Duration
	kvInterval      time.Duration
	jobsInterval    time.Duration
	webhookInterval time.Duration

	// Concurrency cap on background jobs so a queue spike can't starve
	// HTTP traffic. Default min(8, sandbox.max_concurrent / 4).
	jobsConcurrency    int
	webhookConcurrency int

	// Inflight prevents the same cron row from being fired twice if a
	// previous tick's invocation overruns the next tick (a 1-minute
	// schedule that takes 90s to invoke). Map of schedule_id → struct{}.
	inflight   sync.Map
	inflightWG sync.WaitGroup

	// jobsSem / webhookSem cap their respective tick concurrency.
	jobsSem    chan struct{}
	webhookSem chan struct{}

	// jobOwn protects legacy claims that this process is still executing from
	// the age-based requeue sweep. Managed jobs do not use it.
	jobOwn *jobOwnership

	// httpClient delivers webhook POSTs. 10s timeout — receivers
	// should ack quickly or fail; long blocking would tie up workers.
	// Replaced by SetEgressGuard with a policy-filtered client at boot.
	httpClient *http.Client

	// stop signals the loop to exit. Closed by Stop().
	stop     chan struct{}
	stopOnce sync.Once
	started  atomic.Bool

	// metrics is the shared metrics struct that owns per-function
	// baselines. Optional — may be nil in tests; recordExecution
	// short-circuits the outlier hook when it's missing.
	metrics      *metrics.Metrics
	sdkAuth      *sdkauth.Authenticator
	asyncIAM     *workloadasync.Service
	asyncEnabled bool
	cronIAM      *workloadasync.Service
	cronEnabled  bool

	// publishJobHook is an unexported test seam for asserting which terminal
	// outcomes actually reach the event stream.
	publishJobHook func(status string, j *database.Job, fnName, errMsg string, durationMS int64)
}

// SetMetrics wires the metrics container so cron/job-recorded executions
// feed per-function baselines and get an outlier flag back-written.
// Optional — leave unset in tests where metrics aren't relevant.
func (s *Scheduler) SetMetrics(m *metrics.Metrics) { s.metrics = m }

// SetSDKAuth registers cron and job executions while their worker is active,
// allowing every runtime SDK endpoint to verify execution ownership.
func (s *Scheduler) SetSDKAuth(a *sdkauth.Authenticator) { s.sdkAuth = a }

// SetEgressGuard puts webhook delivery behind the operator's egress policy.
// Call before Start — the delivery loop reads httpClient from its own
// goroutines, and this is the only writer.
//
// Deliveries are the daemon's own outbound traffic, so they used to be filtered
// by the host-wide nftables output chain. The NSTUN policy that replaced it is
// per-sandbox, and handlers.validateWebhookURL still (correctly) accepts
// private-range URLs on the assumption that egress is where the decision is
// made — so without this a blocked address is reachable via a webhook.
//
// Delivery is the scheduler's only daemon-side egress: cron fires and job runs
// reach the network from inside their sandbox, where the same policy is already
// loaded as an nsjail --config.
func (s *Scheduler) SetEgressGuard(g firewall.Guard) {
	s.httpClient = firewall.NewHTTPClient(g, firewall.SubsystemWebhook, 10*time.Second)
}

// New constructs a Scheduler. Wire by passing the running database +
// pool manager from server.New. hub may be nil — the scheduler still
// works, only the webhook fanout consumer misses out on cron/job
// signals (which is fine for tests).
func New(db *database.Database, pm *pool.Manager, dataDir string, hub *events.Hub, opts ...Option) *Scheduler {
	jobsConc := 8
	webhookConc := 4
	s := &Scheduler{
		db:                 db,
		pool:               pm,
		dataDir:            dataDir,
		hub:                hub,
		cronInterval:       30 * time.Second,
		kvInterval:         5 * time.Minute,
		jobsInterval:       5 * time.Second,
		webhookInterval:    5 * time.Second,
		jobsConcurrency:    jobsConc,
		webhookConcurrency: webhookConc,
		jobsSem:            make(chan struct{}, jobsConc),
		webhookSem:         make(chan struct{}, webhookConc),
		jobOwn:             newJobOwnership(),
		httpClient:         &http.Client{Timeout: 10 * time.Second},
		stop:               make(chan struct{}),
	}
	for _, o := range opts {
		o(s)
	}
	return s
}

// publishCron emits a cron-related Hub event when a hub is wired. Used
// by the webhook fanout to translate cron failures into user-visible
// notifications. Safe to call with hub=nil (tests).
func (s *Scheduler) publishCron(status string, row *database.CronSchedule, fnName, errMsg string) {
	if s.hub == nil {
		return
	}
	s.hub.Publish("cron", map[string]any{
		"status":        status,
		"schedule_id":   row.ID,
		"function_id":   row.FunctionID,
		"function_name": fnName,
		"cron_expr":     row.CronExpr,
		"error_message": errMsg,
	})
}

// publishJob emits a job-related Hub event. Only called for terminal
// outcomes (success or final failure) — intermediate retries don't
// fire so receivers don't get spammed during backoff.
func (s *Scheduler) publishJob(status string, j *database.Job, fnName, errMsg string, durationMS int64) {
	if s.publishJobHook != nil {
		s.publishJobHook(status, j, fnName, errMsg, durationMS)
		return
	}
	if s.hub == nil {
		return
	}
	s.hub.Publish("job", map[string]any{
		"status":        status,
		"job_id":        j.ID,
		"function_id":   j.FunctionID,
		"function_name": fnName,
		"attempts":      j.Attempts,
		"max_attempts":  j.MaxAttempts,
		"duration_ms":   durationMS,
		"last_error":    errMsg,
	})
}

// Start kicks off the timer loops. Returns immediately. ctx cancellation
// drains in-flight invocations before the goroutine exits.
func (s *Scheduler) Start(ctx context.Context) {
	if !s.started.CompareAndSwap(false, true) {
		return
	}
	// Recompute next_run_at on boot so a long downtime doesn't leave
	// thousands of "missed" rows pretending they're due. Best-effort —
	// any errors are logged and the row simply won't fire until its
	// recomputed time.
	s.recomputeNextRunOnBoot()

	// Reclaim jobs and webhook deliveries abandoned in 'running'. Claiming
	// flips a row out of 'pending' and only 'pending' is ever re-claimed, so
	// anything in flight when the process died stayed stuck forever: never
	// retried despite max_attempts, never marked failed, invisible in failed
	// lists. Stop() logs that it gives up on in-flight work, so this is the
	// normal shutdown path, not just crashes.
	s.requeueStuck()

	go s.cronLoop(ctx)
	go s.stuckSweepLoop(ctx)
	go s.kvSweepLoop(ctx)
	go s.jobsLoop(ctx)
	go s.webhookLoop(ctx)
	go s.activitySweepLoop(ctx)
	go s.oauthSweepLoop(ctx)
	slog.Info("scheduler started",
		"cron_interval_s", int(s.cronInterval.Seconds()),
		"kv_sweep_interval_s", int(s.kvInterval.Seconds()),
		"jobs_interval_s", int(s.jobsInterval.Seconds()),
		"jobs_concurrency", s.jobsConcurrency,
		"webhook_interval_s", int(s.webhookInterval.Seconds()),
		"webhook_concurrency", s.webhookConcurrency)
}

// Stop drains in-flight invocations and signals the loop to exit. Safe
// to call multiple times.
func (s *Scheduler) Stop(timeout time.Duration) {
	s.stopOnce.Do(func() { close(s.stop) })
	done := make(chan struct{})
	go func() { s.inflightWG.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(timeout):
		slog.Warn("scheduler shutdown timeout — some cron invocations may still be running")
	}
}

func (s *Scheduler) recomputeNextRunOnBoot() {
	if s.cronEnabled || s.asyncEnabled {
		return
	}
	rows, err := s.db.ListAllCronSchedules()
	if err != nil {
		slog.Warn("scheduler: list schedules at boot failed", "err", err)
		return
	}
	now := time.Now().UTC()
	for _, r := range rows {
		if !r.Enabled {
			continue
		}
		// Compute next-run in the schedule's own timezone so a row with
		// timezone="Asia/Kolkata" + "0 9 * * *" fires at 9 AM IST every
		// day, regardless of orvad's process timezone.
		loc := loadLocationOr(r.Timezone)
		next, err := NextCronRun(r.CronExpr, loc, now)
		if err != nil {
			slog.Warn("scheduler: no future cron run at boot", "id", r.ID, "expr", r.CronExpr, "err", err)
			continue
		}
		// Only update when the row had no next_run_at OR it's in the past.
		// The write is fenced to the exact occurrence and config revision
		// this pass observed: an edit or a scheduler claim that landed in
		// between must win, not be overwritten by a stale boot computation.
		if r.NextRunAt == nil || r.NextRunAt.Before(now) {
			changed, err := s.db.FixupLegacyCronNextRun(r, next)
			if err != nil {
				slog.Warn("scheduler: persist next_run_at on boot failed", "id", r.ID, "err", err)
			} else if !changed {
				slog.Debug("scheduler: boot next_run_at fixup skipped; row changed", "id", r.ID)
			}
		}
	}
}

func (s *Scheduler) cronLoop(ctx context.Context) {
	t := time.NewTicker(s.cronInterval)
	defer t.Stop()

	// Fire once on boot too so a freshly-deployed schedule with
	// next_run_at in the past doesn't wait a full interval.
	s.cronTick(ctx)

	for {
		select {
		case <-ctx.Done():
			return
		case <-s.stop:
			return
		case <-t.C:
			s.cronTick(ctx)
		}
	}
}

func (s *Scheduler) cronTick(ctx context.Context) {
	if s.cronEnabled {
		s.asyncCronTick(ctx)
		return
	}
	if s.asyncEnabled {
		return
	} // Cron is not qualified in the staged async slice.
	due, err := s.db.DueCronSchedules(time.Now().UTC(), 50)
	if err != nil {
		slog.Warn("scheduler: query due schedules failed", "err", err)
		return
	}
	for _, row := range due {
		// Skip if a previous tick is still firing this exact row.
		if _, busy := s.inflight.LoadOrStore(row.ID, struct{}{}); busy {
			continue
		}
		s.inflightWG.Add(1)
		go func(r *database.CronSchedule) {
			defer s.inflightWG.Done()
			defer s.inflight.Delete(r.ID)
			s.fireCron(ctx, r)
		}(row)
	}
}

// fireCron dispatches a single cron row's payload to its function and
// records the result. The whole call uses an isolated context so the
// caller's context (which may be the long-lived server context) doesn't
// hold the worker pinned beyond the function's own timeout.
func (s *Scheduler) fireCron(parent context.Context, row *database.CronSchedule) {
	s.fireCronManaged(parent, row, nil, nil)
}
func (s *Scheduler) fireCronManaged(parent context.Context, row *database.CronSchedule, managed *database.AsyncCron, admission *workloadiam.AsyncAdmission) {
	ranAt := time.Now().UTC()
	persist := func(status, msg string) {
		if managed != nil {
			_ = s.db.FinishAsyncCron(context.Background(), managed, ranAt, status, msg)
		}
	}
	deny := func(err error) {
		if managed != nil && (workloadasync.IsDenied(err) || admission.Context().Err() != nil) {
			_ = s.db.SuspendAsyncCron(context.Background(), managed, "revoked")
		}
	}

	// Compute next_run_at first so an Acquire failure still moves the row
	// forward. Without this, a permanently-broken function would keep
	// matching the "due" query every tick and saturate the goroutine.
	var nextAt time.Time
	var claimToken string
	var scheduleErr string
	if managed != nil {
		// Claim already advanced the exact revision; never write legacy results.
		if row.NextRunAt == nil {
			return
		}
		nextAt = *row.NextRunAt
	} else if next, err := NextCronRun(row.CronExpr, loadLocationOr(row.Timezone), ranAt); err == nil {
		nextAt = next
		if !cronNextIsValid(nextAt, ranAt, row.NextRunAt) {
			nextAt = ranAt.Add(time.Hour)
			scheduleErr = "invalid cron_expr: next occurrence does not advance"
		}
	} else {
		// Bad or unfireable expression — back off an hour and surface the error.
		nextAt = ranAt.Add(time.Hour)
		scheduleErr = "invalid cron_expr: " + err.Error()
	}
	if managed == nil {
		// Advance the exact occurrence before any dispatch work. A conflicting
		// observation (edit, disable, or a newer claim) drops this occurrence
		// rather than firing a stale payload or overwriting the newer state.
		claimToken = s.claimLegacyCron(row, nextAt)
		if claimToken == "" {
			return
		}
		if scheduleErr != "" {
			if s.finishLegacyCron(row.ID, claimToken, ranAt, "failed", scheduleErr) {
				s.publishCron("failed", row, "", scheduleErr)
			}
			return
		}
	}

	// Look up the function — confirms it still exists (cron rows are FK'd
	// with ON DELETE CASCADE so this should always succeed) and gives us
	// the timeout for the dispatch context.
	fn, err := s.db.GetFunction(row.FunctionID)
	if err != nil {
		if managed != nil {
			if errors.Is(err, sql.ErrNoRows) {
				_ = s.db.SuspendAsyncCron(context.Background(), managed, "target_missing")
			} else {
				deny(err)
			}
			return
		}
		errMsg := "function lookup: " + err.Error()
		if s.finishLegacyCron(row.ID, claimToken, ranAt, "failed", errMsg) {
			s.publishCron("failed", row, "", errMsg)
		}
		return
	}
	if fn.Status == database.FunctionStatusDeleting {
		if managed != nil {
			_ = s.db.SuspendAsyncCron(context.Background(), managed, "target_missing")
			return
		}
		// Do not refill a pool the delete just drained.
		errMsg := "function is being deleted"
		if s.finishLegacyCron(row.ID, claimToken, ranAt, "failed", errMsg) {
			s.publishCron("failed", row, "", errMsg)
		}
		return
	}
	timeout := time.Duration(fn.TimeoutMS) * time.Millisecond
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	reserveCtx, cancelReserve := context.WithTimeout(parent, 5*time.Second)
	executionLease, reserveErr := s.db.ReserveExecution(reserveCtx)
	cancelReserve()
	if reserveErr != nil {
		if managed != nil {
			deny(reserveErr)
			return
		}
		errMsg := "execution storage backpressure: " + reserveErr.Error()
		if s.finishLegacyCron(row.ID, claimToken, ranAt, "failed", errMsg) {
			s.publishCron("failed", row, fn.Name, errMsg)
		}
		return
	}
	defer executionLease.Cancel()

	acq, err := s.pool.Acquire(parent, row.FunctionID)
	if err != nil {
		if managed != nil {
			deny(err)
			return
		}
		errMsg := "pool acquire: " + err.Error()
		if s.finishLegacyCron(row.ID, claimToken, ranAt, "failed", errMsg) {
			s.publishCron("failed", row, fn.Name, errMsg)
		}
		return
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	var reqErr error
	defer func() { s.pool.Release(acq, reqErr) }()
	if managed != nil {
		if err := s.cronIAM.AdmitCron(parent, managed, admission, func() workloadiam.TargetState { return s.pool.TargetState(row.FunctionID, acq.Worker) }, ranAt); err != nil {
			deny(err)
			return
		}
		if facts, ok := acq.ManagedResources(); ok && facts.Timeout > 0 {
			cancel()
			ctx, cancel = context.WithTimeout(parent, facts.Timeout)
			defer cancel()
		}
	}

	// Build the synthetic event. Cron payloads land at POST / so the
	// handler signature is identical to a public invocation; we add a
	// header so user code can branch on origin.
	execID := ids.New()
	// Cron is always a root span — fresh trace.
	traceID := trace.NewTraceID()
	spanID := trace.NewSpanID()
	body := row.Payload
	if body == "" {
		body = "{}"
	}
	event := map[string]any{
		"method": "POST",
		"path":   "/",
		"headers": map[string]string{
			"content-type":        "application/json",
			"x-orva-trigger":      "cron",
			"x-orva-cron-id":      row.ID,
			"x-orva-execution-id": execID,
			"x-orva-function-id":  fn.ID,
			"x-orva-trace-id":     traceID,
			"x-orva-span-id":      spanID,
		},
		"body": body,
	}
	eventJSON, _ := json.Marshal(event)

	releaseExecution := s.sdkAuth.BindExecution(execID, fn.ID, traceID, spanID, ranAt, 0)
	defer releaseExecution()
	ctx = sandbox.WithExecution(ctx, sandbox.NewExecInfo(ctx, execID, traceID, spanID, 0, ranAt))
	respJSON, stderr, err := acq.Worker.Dispatch(ctx, eventJSON)
	if err != nil {
		reqErr = err
		errMsg := err.Error()
		if errors.Is(err, context.DeadlineExceeded) {
			errMsg = "function timed out"
		}
		s.recordExecution(executionLease, execID, fn.ID, "error", 0, ranAt, stderr, errMsg, traceID, spanID, "", "cron", "")
		if managed != nil {
			persist("failed", errMsg)
			deny(err)
			s.publishCron("failed", row, fn.Name, errMsg)
		} else if s.finishLegacyCron(row.ID, claimToken, ranAt, "failed", errMsg) {
			s.publishCron("failed", row, fn.Name, errMsg)
		}
		return
	}

	// Inspect the response status so a 5xx returned by user code is
	// recorded as a cron failure (matching HTTP invoke semantics).
	var resp struct {
		StatusCode int `json:"statusCode"`
	}
	_ = json.Unmarshal(respJSON, &resp)
	statusCode := resp.StatusCode
	if statusCode == 0 {
		statusCode = 200
	}

	if statusCode >= 500 {
		errMsg := "function returned " + http3xxLabel(statusCode)
		s.recordExecution(executionLease, execID, fn.ID, "error", statusCode, ranAt, stderr, errMsg, traceID, spanID, "", "cron", "")
		if managed != nil {
			persist("failed", errMsg)
			s.publishCron("failed", row, fn.Name, errMsg)
		} else if s.finishLegacyCron(row.ID, claimToken, ranAt, "failed", errMsg) {
			s.publishCron("failed", row, fn.Name, errMsg)
		}
		return
	}

	s.recordExecution(executionLease, execID, fn.ID, "success", statusCode, ranAt, stderr, "", traceID, spanID, "", "cron", "")
	if managed != nil {
		persist("ok", "")
		deny(nil)
	} else {
		s.finishLegacyCron(row.ID, claimToken, ranAt, "ok", "")
	}
}

// claimLegacyCron advances one observed occurrence before dispatch. An empty
// token means the claim conflicted or failed; the caller must not run user
// code and must not write an outcome for an occurrence it never owned.
func (s *Scheduler) claimLegacyCron(row *database.CronSchedule, nextAt time.Time) string {
	token := ids.New()
	ok, err := s.db.ClaimLegacyCronRun(row, token, nextAt)
	if err != nil {
		slog.Warn("scheduler: cron claim failed", "id", row.ID, "err", err)
		return ""
	}
	if !ok {
		slog.Info("scheduler: cron occurrence changed before claim; skipping", "id", row.ID)
		return ""
	}
	return token
}

// finishLegacyCron records status/outcome only for the active claim. It
// returns whether the write matched, so a failure event is never emitted for
// an outcome that was not persisted.
func (s *Scheduler) finishLegacyCron(id, token string, ranAt time.Time, status, errMsg string) bool {
	changed, err := s.db.FinishLegacyCronRun(id, token, ranAt, status, errMsg)
	if err != nil {
		slog.Error("scheduler: cron completion failed", "id", id, "err", err)
		return false
	}
	if !changed {
		slog.Warn("scheduler: cron completion did not match the active claim", "id", id)
		return false
	}
	return true
}

// recordExecution mirrors what handlers/invoke.go does for HTTP-triggered
// runs. The Activity tab + Dashboard recent-invocations list both read
// from the executions table so cron-fired runs need to land there too.
// trigger is the cause (cron / job / etc); traceID/spanID/parentSpanID
// link the row into a causal chain. parentFnID is empty for cron roots
// and set to the enqueuing function for jobs.
func (s *Scheduler) recordExecution(lease *database.ExecutionLease, execID, fnID, status string, statusCode int, startedAt time.Time, stderr []byte, errMsg, traceID, spanID, parentSpanID, trigger, parentFnID string) {
	durationMS := time.Since(startedAt).Milliseconds()
	stderr = executionlogs.Process(s.db, stderr, fnID, execID, traceID, spanID)
	exec := &database.Execution{
		ID:               execID,
		FunctionID:       fnID,
		Status:           status,
		ColdStart:        false, // best-effort; cron ignores cold-start signal
		TraceID:          traceID,
		SpanID:           spanID,
		ParentSpanID:     parentSpanID,
		Trigger:          trigger,
		ParentFunctionID: parentFnID,
		StartedAt:        startedAt,
	}
	s.db.AsyncInsertExecutionFinal(exec, durationMS, statusCode, errMsg, 0, lease)
	if s.metrics != nil {
		// Feed the invocation counters too, not just the baselines. Only the
		// HTTP paths did this, so orva_invocations_total, the cold/warm
		// counters and the dashboard's p50/p95/p99 all excluded cron, jobs,
		// F2F and inbound webhooks entirely -- an instance whose workload is
		// cron-driven reported zero invocations while its executions table
		// filled up.
		s.metrics.RecordInvocation(false)
		s.metrics.RecordDuration(time.Duration(durationMS) * time.Millisecond)
		s.metrics.Baselines.FinalizeExecution(s.db, execID, fnID, status, false, durationMS)
	}
	if len(stderr) > 0 {
		s.db.AsyncInsertExecutionLog(&database.ExecutionLog{
			ExecutionID: execID,
			FunctionID:  fnID,
			Stderr:      string(stderr),
		})
	}
}

// ── KV TTL sweep ─────────────────────────────────────────────────────

func (s *Scheduler) kvSweepLoop(ctx context.Context) {
	t := time.NewTicker(s.kvInterval)
	defer t.Stop()

	// One sweep on boot so a recently-restarted server doesn't keep
	// hours-old expired rows around for the full first interval.
	s.kvSweepOnce(ctx)

	for {
		select {
		case <-ctx.Done():
			return
		case <-s.stop:
			return
		case <-t.C:
			s.kvSweepOnce(ctx)
		}
	}
}

func (s *Scheduler) kvSweepOnce(ctx context.Context) {
	deleted, err := s.db.KVSweepExpired(ctx)
	if err != nil && ctx.Err() != nil {
		return // shutting down mid-sweep
	}
	if err != nil {
		slog.Warn("kv: sweep failed", "err", err)
		return
	}
	if deleted > 0 {
		slog.Debug("kv: sweep removed expired keys", "deleted", deleted)
	}
}

// activitySweepLoop trims the activity_log table every 5 minutes
// against the configured retention window AND row cap. Activity is
// observability data, not audit; aggressive rotation keeps the table
// tiny so queries stay fast on long-lived deployments.
func (s *Scheduler) activitySweepLoop(ctx context.Context) {
	t := time.NewTicker(5 * time.Minute)
	defer t.Stop()

	// Boot sweep so a long downtime doesn't leave stale rows around.
	s.activitySweepOnce(ctx)

	for {
		select {
		case <-ctx.Done():
			return
		case <-s.stop:
			return
		case <-t.C:
			s.activitySweepOnce(ctx)
		}
	}
}

func (s *Scheduler) activitySweepOnce(ctx context.Context) {
	deleted, err := s.db.SweepActivity(ctx)
	if err != nil && ctx.Err() != nil {
		return // shutting down mid-sweep; the next boot sweep finishes the job
	}
	if err != nil {
		slog.Warn("activity: sweep failed", "err", err)
		return
	}
	if deleted > 0 {
		slog.Debug("activity: sweep removed rows", "deleted", deleted)
	}
}

// ── OAuth sweep ──────────────────────────────────────────────────────
//
// Removes long-expired authorization codes (10-min TTL + 1-hour grace)
// and stale access/refresh token rows (24-hour grace past expiry).
// Same 5-minute cadence as the activity sweep — neither is hot-path.

func (s *Scheduler) oauthSweepLoop(ctx context.Context) {
	t := time.NewTicker(5 * time.Minute)
	defer t.Stop()

	s.oauthSweepOnce()

	for {
		select {
		case <-ctx.Done():
			return
		case <-s.stop:
			return
		case <-t.C:
			s.oauthSweepOnce()
		}
	}
}

func (s *Scheduler) oauthSweepOnce() {
	if codes, err := s.db.SweepExpiredOAuthCodes(); err != nil {
		slog.Warn("oauth: code sweep failed", "err", err)
	} else if codes > 0 {
		slog.Debug("oauth: sweep removed expired codes", "deleted", codes)
	}
	if tokens, err := s.db.SweepExpiredOAuthTokens(); err != nil {
		slog.Warn("oauth: token sweep failed", "err", err)
	} else if tokens > 0 {
		slog.Debug("oauth: sweep removed expired tokens", "deleted", tokens)
	}
}

// ── Jobs queue ───────────────────────────────────────────────────────

func (s *Scheduler) jobsLoop(ctx context.Context) {
	t := time.NewTicker(s.jobsInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.stop:
			return
		case <-t.C:
			s.jobsTick(ctx)
		}
	}
}

func (s *Scheduler) jobsTick(parent context.Context) {
	if s.asyncEnabled {
		s.asyncJobsTick(parent)
		return
	}
	// Don't claim more than the semaphore can run at once. Otherwise
	// claimed-but-blocked jobs sit at status='running' while their
	// goroutines wait, which inflates the in-flight metric and makes
	// retries harder to reason about.
	free := cap(s.jobsSem) - len(s.jobsSem)
	if free <= 0 {
		return
	}
	// Claiming increments attempts. Reserve completion capacity first so
	// storage pressure cannot consume a retry without running user code.
	leases := make([]*database.ExecutionLease, 0, free)
	for range free {
		reserveCtx, cancel := context.WithTimeout(parent, 50*time.Millisecond)
		lease, err := s.db.ReserveExecution(reserveCtx)
		cancel()
		if err != nil {
			break
		}
		leases = append(leases, lease)
	}
	if len(leases) == 0 {
		return
	}
	jobs, err := s.jobOwn.claim(func() ([]*database.Job, error) {
		return s.db.ClaimDueJobs(time.Now().UTC(), len(leases))
	})
	if err != nil {
		for _, lease := range leases {
			lease.Cancel()
		}
		slog.Warn("jobs: claim failed", "err", err)
		return
	}
	for i := len(jobs); i < len(leases); i++ {
		leases[i].Cancel()
	}
	for i, job := range jobs {
		s.jobsSem <- struct{}{}
		s.inflightWG.Add(1)
		go func(j *database.Job, lease *database.ExecutionLease) {
			defer s.inflightWG.Done()
			defer func() { <-s.jobsSem }()
			defer s.jobOwn.release(j)
			s.runJob(parent, j, lease)
		}(job, leases[i])
	}
}

func (s *Scheduler) runJob(parent context.Context, j *database.Job, lease *database.ExecutionLease) {
	s.runJobMode(parent, j, lease, nil, nil)
}

func (s *Scheduler) runJobMode(parent context.Context, j *database.Job, lease *database.ExecutionLease, managed *database.AsyncJob, admission *workloadiam.AsyncAdmission) {
	defer lease.Cancel()
	startedAt := time.Now()

	// finalize handles the dual concerns of (a) persisting the
	// outcome to the jobs table (which decides whether to retry or
	// terminate) and (b) firing a Hub event ONLY when the outcome is
	// terminal — so cross-process subscribers (the webhook fanout)
	// see one event per job, not one per attempt.
	finalize := func(fnName, errMsg string, success bool) {
		durationMS := time.Since(startedAt).Milliseconds()
		if managed != nil {
			// Managed completion remains the existing unfenced path. Extending
			// the legacy claim token to it is a separate review item.
			if success {
				_ = s.db.MarkJobSuccess(j.ID)
				s.publishJob("succeeded", j, fnName, "", durationMS)
				return
			}
			_ = s.db.MarkJobFailure(j.ID, errMsg, j.Attempts, j.MaxAttempts)
			if admission.Context().Err() != nil {
				_ = s.db.SuspendAsyncJob(context.Background(), managed, "revoked")
			}
			// MarkJobFailure transitions to "failed" only when attempts
			// have run out; otherwise it leaves the row in pending for
			// the next tick. Mirror that decision here so we don't fire
			// during retries.
			if j.Attempts >= j.MaxAttempts {
				s.publishJob("failed", j, fnName, errMsg, durationMS)
			}
			return
		}
		s.finalizeLegacyJob(j, fnName, errMsg, success, durationMS)
	}

	fn, err := s.db.GetFunction(j.FunctionID)
	if err != nil {
		if managed != nil {
			if errors.Is(err, sql.ErrNoRows) {
				_ = s.db.SuspendAsyncJob(context.Background(), managed, "target_missing")
			} else if admission.Context().Err() != nil {
				_ = s.db.SuspendAsyncJob(context.Background(), managed, "revoked")
			} else {
				_ = s.db.DeferAsyncJob(parent, managed)
			}
			return
		}
		// No fn name to report (the row's gone) — webhook receivers
		// still get the function_id.
		finalize("", "function lookup: "+err.Error(), false)
		return
	}
	if fn.Status == database.FunctionStatusDeleting {
		if managed != nil {
			_ = s.db.SuspendAsyncJob(parent, managed, "target_missing")
			return
		}
		finalize(fn.Name, "function is being deleted", false)
		return
	}
	timeout := time.Duration(fn.TimeoutMS) * time.Millisecond
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	acq, err := s.pool.Acquire(parent, j.FunctionID)
	if err != nil {
		if managed != nil {
			if admission.Context().Err() != nil {
				_ = s.db.SuspendAsyncJob(context.Background(), managed, "revoked")
			} else {
				_ = s.db.DeferAsyncJob(parent, managed)
			}
			return
		}
		finalize(fn.Name, "pool acquire: "+err.Error(), false)
		return
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	var reqErr error
	defer func() { s.pool.Release(acq, reqErr) }()
	if managed != nil {
		err := s.asyncIAM.AdmitJob(parent, managed, admission, func() workloadiam.TargetState { return s.pool.TargetState(j.FunctionID, acq.Worker) })
		if err != nil {
			if workloadasync.IsDenied(err) {
				_ = s.db.SuspendAsyncJob(context.Background(), managed, "policy_denied")
			} else {
				_ = s.db.DeferAsyncJob(context.Background(), managed)
			}
			return
		}
		j.Attempts = managed.Attempts
		if facts, ok := acq.ManagedResources(); ok && facts.Timeout > 0 {
			cancel()
			ctx, cancel = context.WithTimeout(parent, facts.Timeout)
			defer cancel()
		}
	}

	body := string(j.Payload)
	if body == "" {
		body = "{}"
	}

	// v0.5 trace propagation. The job row carries the trace_id and
	// parent_span_id of whatever enqueued it. If they're empty (job
	// enqueued from outside any function — e.g. dashboard, external
	// API), this becomes a fresh root trace.
	traceID := j.TraceID
	if traceID == "" {
		traceID = trace.NewTraceID()
	}
	spanID := trace.NewSpanID()
	execID := ids.New()

	event := map[string]any{
		"method": "POST",
		"path":   "/",
		"headers": map[string]string{
			"content-type":        "application/json",
			"x-orva-trigger":      "job",
			"x-orva-job-id":       j.ID,
			"x-orva-function-id":  fn.ID,
			"x-orva-attempt":      strconv.Itoa(j.Attempts),
			"x-orva-execution-id": execID,
			"x-orva-trace-id":     traceID,
			"x-orva-span-id":      spanID,
		},
		"body": body,
	}
	eventJSON, _ := json.Marshal(event)

	releaseExecution := s.sdkAuth.BindExecution(execID, fn.ID, traceID, spanID, startedAt, 0)
	defer releaseExecution()
	ctx = sandbox.WithExecution(ctx, sandbox.NewExecInfo(ctx, execID, traceID, spanID, 0, startedAt))
	respJSON, stderr, err := acq.Worker.Dispatch(ctx, eventJSON)
	if err != nil {
		reqErr = err
		s.recordExecution(lease, execID, fn.ID, "error", 0, startedAt, stderr, err.Error(),
			traceID, spanID, j.ParentSpanID, "job", j.EnqueuedByFunctionID)
		finalize(fn.Name, err.Error(), false)
		return
	}

	// 5xx counts as a failure for retry purposes.
	var resp struct {
		StatusCode int `json:"statusCode"`
	}
	_ = json.Unmarshal(respJSON, &resp)
	if resp.StatusCode >= 500 {
		s.recordExecution(lease, execID, fn.ID, "error", resp.StatusCode, startedAt, stderr,
			"function returned 5xx", traceID, spanID, j.ParentSpanID, "job",
			j.EnqueuedByFunctionID)
		finalize(fn.Name, "function returned 5xx", false)
		return
	}
	statusCode := resp.StatusCode
	if statusCode == 0 {
		statusCode = 200
	}
	s.recordExecution(lease, execID, fn.ID, "success", statusCode, startedAt, stderr, "",
		traceID, spanID, j.ParentSpanID, "job", j.EnqueuedByFunctionID)
	finalize(fn.Name, "", true)
}

// finalizeLegacyJob publishes a terminal job event only after the fenced
// completion write actually changed the row. Retries, stale attempts, and
// database failures must not announce an outcome that was never committed.
func (s *Scheduler) finalizeLegacyJob(j *database.Job, fnName, errMsg string, success bool, durationMS int64) {
	status, err := s.completeLegacyJob(j, errMsg, success)
	if err != nil || status == "" {
		return
	}
	s.publishJob(status, j, fnName, errMsg, durationMS)
}

// completeLegacyJob returns the terminal status to announce, or "" when the
// row was left pending/untouched.
func (s *Scheduler) completeLegacyJob(j *database.Job, errMsg string, success bool) (string, error) {
	if success {
		changed, err := s.db.MarkLegacyJobSuccess(j.ID, j.ClaimToken)
		if err != nil {
			slog.Error("jobs: success completion failed", "job", j.ID, "err", err)
			return "", err
		}
		if !changed {
			slog.Warn("jobs: success completion did not match the active claim", "job", j.ID)
			return "", nil
		}
		return "succeeded", nil
	}
	terminal, changed, err := s.db.MarkLegacyJobFailure(j.ID, j.ClaimToken, errMsg, j.Attempts, j.MaxAttempts)
	if err != nil {
		slog.Error("jobs: failure completion failed", "job", j.ID, "err", err)
		return "", err
	}
	if !changed {
		slog.Warn("jobs: failure completion did not match the active claim", "job", j.ID)
		return "", nil
	}
	if terminal {
		return "failed", nil
	}
	return "", nil
}

// ── Webhook delivery worker ──────────────────────────────────────────

func (s *Scheduler) webhookLoop(ctx context.Context) {
	t := time.NewTicker(s.webhookInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.stop:
			return
		case <-t.C:
			s.webhookTick(ctx)
		}
	}
}

func (s *Scheduler) webhookTick(parent context.Context) {
	free := cap(s.webhookSem) - len(s.webhookSem)
	if free <= 0 {
		return
	}
	deliveries, err := s.db.ClaimDueDeliveries(time.Now().UTC(), free)
	if err != nil {
		slog.Warn("webhook: claim due deliveries failed", "err", err)
		return
	}
	for _, d := range deliveries {
		select {
		case s.webhookSem <- struct{}{}:
		default:
			continue
		}
		s.inflightWG.Add(1)
		go func(d *database.WebhookDelivery) {
			defer s.inflightWG.Done()
			defer func() { <-s.webhookSem }()
			s.deliverWebhook(parent, d)
		}(d)
	}
}

// deliverWebhook signs the payload, POSTs to the subscriber, and
// records the outcome. Mirrors the Stripe-style signature verifiable
// by the receiver with HMAC-SHA256 over "<ts>.<body>".
func (s *Scheduler) deliverWebhook(parent context.Context, d *database.WebhookDelivery) {
	started := time.Now()
	sub, err := s.db.GetEventSubscription(d.SubscriptionID)
	if err != nil {
		// Subscription was deleted between claim and delivery (the
		// CASCADE delete should have removed the row, but the FK
		// race-with-claim is possible). Mark permanently failed so
		// we don't retry into thin air.
		_ = s.db.MarkDeliveryFailure(d.ID, "subscription deleted: "+err.Error(),
			d.MaxAttempts, d.MaxAttempts, 0)
		s.publishWebhookActivity(d, nil, 0, started, "subscription deleted")
		return
	}

	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()

	ts := strconv.FormatInt(time.Now().Unix(), 10)
	mac := hmac.New(sha256.New, []byte(sub.Secret))
	mac.Write([]byte(ts))
	mac.Write([]byte("."))
	mac.Write(d.Payload)
	signature := "sha256=" + hex.EncodeToString(mac.Sum(nil))

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, sub.URL, bytes.NewReader(d.Payload))
	if err != nil {
		s.handleDeliveryFailure(d, sub, "build request: "+err.Error(), 0)
		s.publishWebhookActivity(d, sub, 0, started, "build request failed")
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Orva-Webhook/1.0")
	req.Header.Set("X-Orva-Event", d.EventName)
	req.Header.Set("X-Orva-Delivery-Id", d.ID)
	req.Header.Set("X-Orva-Timestamp", ts)
	req.Header.Set("X-Orva-Signature", signature)

	resp, err := s.httpClient.Do(req)
	if err != nil {
		// A policy refusal is not a flaky receiver: say so on the delivery row
		// and in the log, or the operator debugs the subscriber URL for an hour
		// before finding their own blocklist rule. Retries still happen — the
		// policy is editable, so the next attempt may legitimately succeed.
		if errors.Is(err, firewall.ErrBlockedByEgressPolicy) {
			slog.Warn("webhook: delivery refused by the egress policy",
				"delivery", d.ID, "subscription", sub.ID, "url", sub.URL, "err", err)
			s.handleDeliveryFailure(d, sub, "blocked by egress policy: "+err.Error(), 0)
			s.publishWebhookActivity(d, sub, 0, started, "blocked by egress policy")
			return
		}
		s.handleDeliveryFailure(d, sub, "transport: "+err.Error(), 0)
		s.publishWebhookActivity(d, sub, 0, started, "transport error")
		return
	}
	_, _ = io.Copy(io.Discard, resp.Body) // drain so connection can be reused
	_ = resp.Body.Close()

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		_ = s.db.MarkDeliverySuccess(d.ID, resp.StatusCode)
		_ = s.db.MarkSubscriptionResult(sub.ID, "ok", "")
		s.publishWebhookActivity(d, sub, resp.StatusCode, started, "")
		return
	}
	s.handleDeliveryFailure(d, sub,
		fmt.Sprintf("HTTP %d from receiver", resp.StatusCode), resp.StatusCode)
	s.publishWebhookActivity(d, sub, resp.StatusCode, started,
		fmt.Sprintf("HTTP %d", resp.StatusCode))
}

// handleDeliveryFailure records the failure on both the delivery row
// (which decides retry vs terminate) and the subscription row (so the
// dashboard's "last status" lights up red on persistent failures).
func (s *Scheduler) handleDeliveryFailure(d *database.WebhookDelivery, sub *database.EventSubscription, errMsg string, respStatus int) {
	_ = s.db.MarkDeliveryFailure(d.ID, errMsg, d.Attempts, d.MaxAttempts, respStatus)
	if d.Attempts >= d.MaxAttempts {
		_ = s.db.MarkSubscriptionResult(sub.ID, "failed", errMsg)
	}
}

// publishWebhookActivity persists a row in activity_log AND fans an
// activity event on the SSE hub so the live dashboard sees outbound
// webhook attempts in the same feed as inbound API calls. errLabel is
// the short summary appended to a non-2xx attempt; pass "" for success.
func (s *Scheduler) publishWebhookActivity(d *database.WebhookDelivery, sub *database.EventSubscription, status int, started time.Time, errLabel string) {
	subID, subName, subURL := d.SubscriptionID, "", ""
	if sub != nil {
		subName = sub.Name
		subURL = sub.URL
	}
	summary := d.EventName + " → " + subName
	if errLabel != "" {
		summary += " (" + errLabel + ")"
	}
	if status == 0 {
		// Carry "0" for transport errors so the UI can render a
		// neutral "—" instead of "0 OK".
		status = 0
	}
	row := database.ActivityRow{
		TS:         time.Now().UnixMilli(),
		Source:     "webhook",
		ActorType:  "webhook",
		ActorID:    subID,
		ActorLabel: subName,
		Method:     "deliver",
		Path:       subURL,
		Status:     status,
		DurationMS: time.Since(started).Milliseconds(),
		Summary:    summary,
		RequestID:  d.ID,
	}
	s.db.InsertActivity(row)
	if s.hub != nil {
		s.hub.Publish(events.TypeActivity, row)
	}
}

// http3xxLabel renders an HTTP status as a short string for log lines.
// (Misnamed historically; covers any code.)
func http3xxLabel(code int) string {
	switch {
	case code >= 500:
		return "5xx"
	case code >= 400:
		return "4xx"
	default:
		return "ok"
	}
}

// requeueStuck reclaims abandoned work. Best-effort: a failure here must
// not stop the scheduler from starting.
func (s *Scheduler) requeueStuck() {
	jobs, deliveries, err := s.requeueStuckAt(time.Now())
	if err != nil {
		slog.Warn("requeue stuck work failed", "err", err)
		return
	}
	if jobs > 0 || deliveries > 0 {
		slog.Info("requeued abandoned work",
			"jobs", jobs, "webhook_deliveries", deliveries)
	}
}

func (s *Scheduler) requeueStuckAt(now time.Time) (int64, int64, error) {
	return s.jobOwn.requeue(func(protected []string) (int64, int64, error) {
		return s.db.RequeueStuckExcept(now, protected)
	})
}

// stuckSweepLoop repeats the boot reconcile periodically, so a worker lost
// while the process stays up (a panic in a handler goroutine, a sandbox
// killed by the OOM killer) is also recovered rather than waiting for the
// next restart.
func (s *Scheduler) stuckSweepLoop(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.requeueStuck()
		}
	}
}
