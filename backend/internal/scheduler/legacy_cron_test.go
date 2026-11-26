package scheduler

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Harsh-2002/Orva/backend/internal/database"
	"github.com/Harsh-2002/Orva/backend/internal/pool"
	"github.com/Harsh-2002/Orva/backend/internal/registry"
	"github.com/Harsh-2002/Orva/backend/internal/sandbox"
)

func insertLegacyCron(t *testing.T, db *database.Database, fnID, expr string, enabled bool) *database.CronSchedule {
	t.Helper()
	due := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	row := &database.CronSchedule{
		FunctionID: fnID, CronExpr: expr, Timezone: "UTC", Enabled: enabled,
		Payload: `{"version":1}`, NextRunAt: &due,
	}
	if err := db.InsertCronSchedule(row); err != nil {
		t.Fatal(err)
	}
	observed, err := db.GetCronSchedule(row.ID)
	if err != nil {
		t.Fatal(err)
	}
	return observed
}

func TestLegacyCronNoFutureExpressionBacksOffInsteadOfStoringZero(t *testing.T) {
	db, s, fnID := legacySchedulerFixture(t)
	observed := insertLegacyCron(t, db, fnID, "0 0 31 2 *", true)
	ranBefore := time.Now().UTC()
	s.fireCron(t.Context(), observed)

	after, err := db.GetCronSchedule(observed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.LastStatus != "failed" || !strings.Contains(after.LastError, "no future occurrence") {
		t.Fatalf("no-future outcome = status %q err %q", after.LastStatus, after.LastError)
	}
	if after.NextRunAt == nil || after.NextRunAt.IsZero() || after.NextRunAt.Before(ranBefore.Add(50*time.Minute)) {
		t.Fatalf("no-future backoff stored next=%v", after.NextRunAt)
	}
}

func TestCronNextIsValidRequiresAdvancingFuture(t *testing.T) {
	now := time.Now().UTC()
	observed := now.Add(-time.Minute)
	futureObserved := now.Add(time.Minute)
	for name, tc := range map[string]struct {
		next     time.Time
		observed *time.Time
		want     bool
	}{
		"future":                 {now.Add(time.Minute), &observed, true},
		"zero":                   {time.Time{}, nil, false},
		"equal now":              {now, nil, false},
		"before now":             {now.Add(-time.Second), nil, false},
		"equal observed":         {observed, &observed, false},
		"before observed":        {observed.Add(-time.Second), &observed, false},
		"behind future observed": {now.Add(30 * time.Second), &futureObserved, false},
		"after observed only":    {now.Add(time.Minute), &observed, true},
	} {
		t.Run(name, func(t *testing.T) {
			if got := cronNextIsValid(tc.next, now, tc.observed); got != tc.want {
				t.Fatalf("valid = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestNextCronRunRejectsExpressionWithoutFutureOccurrence(t *testing.T) {
	now := time.Now().UTC()
	if _, err := NextCronRun("0 0 31 2 *", time.UTC, now); err == nil {
		t.Fatal("accepted an expression with no future occurrence")
	}
	next, err := NextCronRun("@hourly", time.UTC, now)
	if err != nil || !next.After(now) {
		t.Fatalf("hourly next = %v, %v", next, err)
	}
}

func TestLegacyCronFireDropsObservationInvalidatedByPayloadEdit(t *testing.T) {
	db, s, fnID := legacySchedulerFixture(t)
	observed := insertLegacyCron(t, db, fnID, "not a cron", true)

	edited := *observed
	edited.Payload = `{"version":2}`
	if _, err := db.UpdateCronSchedulePreservingNext(&edited); err != nil {
		t.Fatal(err)
	}

	// The observed row still identifies the old occurrence and revision. Its
	// claim must miss, so the stale payload is not dispatched and no outcome
	// is recorded for an occurrence this run never owned.
	s.fireCron(t.Context(), observed)

	after, err := db.GetCronSchedule(observed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.LastStatus != "" || after.LastRunAt != nil {
		t.Fatalf("stale fire recorded status=%q last=%v", after.LastStatus, after.LastRunAt)
	}
	if after.NextRunAt == nil || !after.NextRunAt.Equal(*observed.NextRunAt) {
		t.Fatalf("stale fire moved next_run_at to %v", after.NextRunAt)
	}
	if after.Payload != `{"version":2}` {
		t.Fatalf("stale fire reverted payload to %q", after.Payload)
	}
}

func TestLegacyCronFireDropsObservationInvalidatedByDisable(t *testing.T) {
	db, s, fnID := legacySchedulerFixture(t)
	observed := insertLegacyCron(t, db, fnID, "not a cron", true)

	edited := *observed
	edited.Enabled = false
	if _, err := db.UpdateCronSchedulePreservingNext(&edited); err != nil {
		t.Fatal(err)
	}
	s.fireCron(t.Context(), observed)

	after, err := db.GetCronSchedule(observed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.LastStatus != "" || after.LastRunAt != nil {
		t.Fatalf("disabled row recorded status=%q last=%v", after.LastStatus, after.LastRunAt)
	}
	if after.Enabled {
		t.Fatal("stale fire re-enabled the row")
	}
}

func TestLegacyCronBadExpressionClaimsBeforeBackoff(t *testing.T) {
	db, s, fnID := legacySchedulerFixture(t)
	observed := insertLegacyCron(t, db, fnID, "not a cron", true)
	ranBefore := time.Now().UTC()
	s.fireCron(t.Context(), observed)

	after, err := db.GetCronSchedule(observed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.LastStatus != "failed" || after.LastRunAt == nil || !strings.Contains(after.LastError, "invalid cron_expr") {
		t.Fatalf("bad expr outcome = status %q err %q last %v", after.LastStatus, after.LastError, after.LastRunAt)
	}
	if after.NextRunAt == nil || after.NextRunAt.Before(ranBefore.Add(50*time.Minute)) {
		t.Fatalf("bad expr backoff next_run_at = %v, want about an hour ahead", after.NextRunAt)
	}
	if after.LegacyConfigRevision != observed.LegacyConfigRevision {
		t.Fatalf("scheduler claim changed config revision to %d", after.LegacyConfigRevision)
	}
}

func TestLegacyCronClaimsBeforeAcquireFailureAdvancesOccurrence(t *testing.T) {
	db, _, fnID := legacySchedulerFixture(t)
	observed := insertLegacyCron(t, db, fnID, "@hourly", true)
	pm := pool.NewManager(pool.ManagerConfig{},
		pool.SandboxTemplate{NsjailBin: "/absent", RootfsDir: "/absent", DataDir: t.TempDir()},
		db, registry.New(db), sandbox.NewLimiter(1))
	t.Cleanup(func() { _ = pm.Shutdown(context.Background()) })
	s := New(db, pm, t.TempDir(), nil)

	s.fireCron(t.Context(), observed)

	after, err := db.GetCronSchedule(observed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.LastStatus != "failed" || !strings.Contains(after.LastError, "pool acquire") {
		t.Fatalf("acquire failure outcome = status %q err %q", after.LastStatus, after.LastError)
	}
	if after.NextRunAt == nil || !after.NextRunAt.After(time.Now().UTC()) {
		t.Fatalf("claim did not advance next_run_at before dispatch: %v", after.NextRunAt)
	}
}

func TestLegacyCronTickUsesObservedOccurrence(t *testing.T) {
	db, s, fnID := legacySchedulerFixture(t)
	observed := insertLegacyCron(t, db, fnID, "not a cron", true)
	s.cronTick(t.Context())
	s.inflightWG.Wait()

	after, err := db.GetCronSchedule(observed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.LastStatus != "failed" || after.LastRunAt == nil {
		t.Fatalf("tick outcome = status %q last %v", after.LastStatus, after.LastRunAt)
	}
	if after.NextRunAt == nil || !after.NextRunAt.After(time.Now().UTC()) {
		t.Fatalf("tick did not claim/advance: %v", after.NextRunAt)
	}
}

func TestLegacyCronClaimedOccurrenceIsNotReplayedAfterRestart(t *testing.T) {
	db, _, fnID := legacySchedulerFixture(t)
	observed := insertLegacyCron(t, db, fnID, "@hourly", true)
	next := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	if changed, err := db.ClaimLegacyCronRun(observed, "claim-restart", next); err != nil || !changed {
		t.Fatalf("claim = %v, %v", changed, err)
	}

	restarted := New(db, nil, t.TempDir(), nil)
	due, err := restarted.db.DueCronSchedules(time.Now().UTC(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(due) != 0 {
		t.Fatalf("claimed occurrence replayed after restart: %d due", len(due))
	}
}

func TestManagedCronModeLeavesLegacyRowsUntouched(t *testing.T) {
	db, _, fnID := legacySchedulerFixture(t)
	observed := insertLegacyCron(t, db, fnID, "not a cron", true)
	s := New(db, nil, t.TempDir(), nil, WithCronIAM(nil))
	s.cronTick(t.Context())
	s.inflightWG.Wait()

	after, err := db.GetCronSchedule(observed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.LastStatus != "" || after.LastRunAt != nil {
		t.Fatalf("managed-mode tick ran a legacy row: status=%q last=%v", after.LastStatus, after.LastRunAt)
	}
	if after.NextRunAt == nil || !after.NextRunAt.Equal(*observed.NextRunAt) {
		t.Fatalf("managed-mode tick moved a legacy row to %v", after.NextRunAt)
	}
}
