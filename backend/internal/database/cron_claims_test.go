package database

import (
	"testing"
	"time"
)

func legacyCronClaimFixture(t *testing.T) (*Database, *CronSchedule) {
	t.Helper()
	db := newTestDB(t)
	fn := insertTestFunction(t, db, "cron-claim")
	due := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	row := &CronSchedule{
		FunctionID: fn.ID, CronExpr: "@hourly", Timezone: "UTC", Enabled: true,
		Payload: `{"version":1}`, NextRunAt: &due,
	}
	if err := db.InsertCronSchedule(row); err != nil {
		t.Fatal(err)
	}
	observed, err := db.GetCronSchedule(row.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !observed.ObservedNextRunAtSet || observed.LegacyConfigRevision != 1 {
		t.Fatalf("observation = %q set=%v rev=%d", observed.ObservedNextRunAt, observed.ObservedNextRunAtSet, observed.LegacyConfigRevision)
	}
	return db, observed
}

func TestLegacyCronClaimMatchesExactOccurrenceAndAdvancesOnce(t *testing.T) {
	db, observed := legacyCronClaimFixture(t)
	next := observed.NextRunAt.Add(time.Hour)

	changed, err := db.ClaimLegacyCronRun(observed, "claim-1", next)
	if err != nil || !changed {
		t.Fatalf("first claim = %v, %v", changed, err)
	}
	after, err := db.GetCronSchedule(observed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.NextRunAt == nil || !after.NextRunAt.Equal(next) {
		t.Fatalf("next_run_at = %v, want %v", after.NextRunAt, next)
	}
	if after.LastRunAt != nil || after.LastStatus != "" {
		t.Fatalf("claim wrote completion state: last=%v status=%q", after.LastRunAt, after.LastStatus)
	}
	if after.Payload != observed.Payload || after.LegacyConfigRevision != observed.LegacyConfigRevision {
		t.Fatalf("claim changed configuration: payload=%q rev=%d", after.Payload, after.LegacyConfigRevision)
	}
	var token string
	if err := db.read.QueryRow(`SELECT legacy_claim_token FROM cron_schedules WHERE id=?`, observed.ID).Scan(&token); err != nil {
		t.Fatal(err)
	}
	if token != "claim-1" {
		t.Fatalf("claim token = %q", token)
	}

	// Replaying the same observed row must not consume the next occurrence.
	changed, err = db.ClaimLegacyCronRun(observed, "claim-2", next.Add(time.Hour))
	if err != nil || changed {
		t.Fatalf("replayed claim = %v, %v", changed, err)
	}
}

func TestLegacyCronClaimFencedByPayloadEditAtSameDueInstant(t *testing.T) {
	db, observed := legacyCronClaimFixture(t)

	edited := *observed
	edited.Payload = `{"version":2}`
	if _, err := db.UpdateCronSchedulePreservingNext(&edited); err != nil {
		t.Fatal(err)
	}
	if changed, err := db.ClaimLegacyCronRun(observed, "stale", observed.NextRunAt.Add(time.Hour)); err != nil || changed {
		t.Fatalf("stale claim after payload edit = %v, %v", changed, err)
	}
	after, err := db.GetCronSchedule(observed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Payload != `{"version":2}` || after.LegacyConfigRevision != 2 {
		t.Fatalf("edit was lost: payload=%q rev=%d", after.Payload, after.LegacyConfigRevision)
	}
	if after.LastStatus != "" || after.LastRunAt != nil {
		t.Fatalf("stale claim recorded a run: status=%q last=%v", after.LastStatus, after.LastRunAt)
	}
	if changed, err := db.ClaimLegacyCronRun(after, "fresh", after.NextRunAt.Add(time.Hour)); err != nil || !changed {
		t.Fatalf("claim after fresh observation = %v, %v", changed, err)
	}
}

func TestLegacyCronClaimFencedByDisable(t *testing.T) {
	db, observed := legacyCronClaimFixture(t)
	edited := *observed
	edited.Enabled = false
	if _, err := db.UpdateCronSchedulePreservingNext(&edited); err != nil {
		t.Fatal(err)
	}
	if changed, err := db.ClaimLegacyCronRun(observed, "stale", observed.NextRunAt.Add(time.Hour)); err != nil || changed {
		t.Fatalf("stale claim after disable = %v, %v", changed, err)
	}
	due, err := db.DueCronSchedules(time.Now().UTC(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(due) != 0 {
		t.Fatalf("disabled row still due: %d", len(due))
	}
}

func TestLegacyCronClaimFencedBySDKUpsert(t *testing.T) {
	db := newTestDB(t)
	fn := insertTestFunction(t, db, "cron-sdk-claim")
	due := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	row := &CronSchedule{
		FunctionID: fn.ID, Name: "nightly", CronExpr: "@hourly", Timezone: "UTC",
		Enabled: true, Payload: `{"version":1}`, NextRunAt: &due,
	}
	id, err := db.UpsertCronScheduleByName(row)
	if err != nil {
		t.Fatal(err)
	}
	observed, err := db.GetCronSchedule(id)
	if err != nil {
		t.Fatal(err)
	}

	// An SDK re-declaration that only changes the payload keeps the same due
	// instant, so the occurrence alone cannot fence the stale read.
	updated := *observed
	updated.Payload = `{"version":2}`
	if _, err := db.UpsertCronScheduleByName(&updated); err != nil {
		t.Fatal(err)
	}
	if changed, err := db.ClaimLegacyCronRun(observed, "stale", observed.NextRunAt.Add(time.Hour)); err != nil || changed {
		t.Fatalf("stale claim after SDK upsert = %v, %v", changed, err)
	}
	fresh, err := db.GetCronSchedule(id)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.LegacyConfigRevision != observed.LegacyConfigRevision+1 {
		t.Fatalf("SDK upsert revision = %d, want %d", fresh.LegacyConfigRevision, observed.LegacyConfigRevision+1)
	}
	if changed, err := db.ClaimLegacyCronRun(fresh, "fresh", fresh.NextRunAt.Add(time.Hour)); err != nil || !changed {
		t.Fatalf("claim after fresh SDK row = %v, %v", changed, err)
	}
}

func TestLegacyCronClaimRefusesFutureOccurrence(t *testing.T) {
	db := newTestDB(t)
	fn := insertTestFunction(t, db, "cron-claim-future")
	future := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	row := &CronSchedule{
		FunctionID: fn.ID, CronExpr: "@hourly", Timezone: "UTC", Enabled: true,
		Payload: "{}", NextRunAt: &future,
	}
	if err := db.InsertCronSchedule(row); err != nil {
		t.Fatal(err)
	}
	observed, err := db.GetCronSchedule(row.ID)
	if err != nil {
		t.Fatal(err)
	}
	if changed, err := db.ClaimLegacyCronRun(observed, "claim-future", future.Add(time.Hour)); err != nil || changed {
		t.Fatalf("future claim = %v, %v", changed, err)
	}
	after, err := db.GetCronSchedule(row.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.NextRunAt == nil || !after.NextRunAt.Equal(future) {
		t.Fatalf("future claim moved next_run_at to %v", after.NextRunAt)
	}
}

func TestLegacyCronCompletionIsClaimFencedAndStatusOnly(t *testing.T) {
	db, observed := legacyCronClaimFixture(t)
	firstNext := observed.NextRunAt.Add(time.Hour)
	if changed, err := db.ClaimLegacyCronRun(observed, "claim-1", firstNext); err != nil || !changed {
		t.Fatalf("claim = %v, %v", changed, err)
	}
	ranAt := time.Now().UTC().Truncate(time.Second)
	if changed, err := db.FinishLegacyCronRun(observed.ID, "claim-1", ranAt, "ok", ""); err != nil || !changed {
		t.Fatalf("finish = %v, %v", changed, err)
	}
	after, err := db.GetCronSchedule(observed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.LastStatus != "ok" || after.LastRunAt == nil || !after.LastRunAt.Equal(ranAt) {
		t.Fatalf("completion = status %q last %v", after.LastStatus, after.LastRunAt)
	}
	if after.NextRunAt == nil || !after.NextRunAt.Equal(firstNext) {
		t.Fatalf("completion moved next_run_at to %v, want %v", after.NextRunAt, firstNext)
	}
	if after.Payload != observed.Payload || after.LegacyConfigRevision != observed.LegacyConfigRevision {
		t.Fatalf("completion changed configuration: payload=%q rev=%d", after.Payload, after.LegacyConfigRevision)
	}

	// A duplicate completion for the same claim is refused and cannot rewrite
	// the recorded outcome.
	if changed, err := db.FinishLegacyCronRun(observed.ID, "claim-1", ranAt.Add(time.Minute), "failed", "late"); err != nil || changed {
		t.Fatalf("duplicate finish = %v, %v", changed, err)
	}
	// A later claim owns the next completion. The previous claim's token must
	// not be able to overwrite it. Move the occurrence into the due window
	// without touching the config revision to model a later tick.
	past := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	if _, err := db.write.Exec(`UPDATE cron_schedules SET next_run_at=? WHERE id=?`, past, observed.ID); err != nil {
		t.Fatal(err)
	}
	after, err = db.GetCronSchedule(observed.ID)
	if err != nil {
		t.Fatal(err)
	}
	secondNext := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	if changed, err := db.ClaimLegacyCronRun(after, "claim-2", secondNext); err != nil || !changed {
		t.Fatalf("second claim = %v, %v", changed, err)
	}
	if changed, err := db.FinishLegacyCronRun(observed.ID, "claim-1", ranAt.Add(2*time.Minute), "failed", "stale"); err != nil || changed {
		t.Fatalf("stale finish during a newer claim = %v, %v", changed, err)
	}
	current, err := db.GetCronSchedule(observed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if current.LastStatus != "ok" || current.NextRunAt == nil || !current.NextRunAt.Equal(secondNext) {
		t.Fatalf("stale finish changed row: status=%q next=%v", current.LastStatus, current.NextRunAt)
	}
	if changed, err := db.FinishLegacyCronRun(observed.ID, "claim-2", ranAt.Add(3*time.Minute), "failed", "boom"); err != nil || !changed {
		t.Fatalf("current finish = %v, %v", changed, err)
	}
}

func TestLegacyCronCompletionLeavesConcurrentEditIntact(t *testing.T) {
	db, observed := legacyCronClaimFixture(t)
	claimedNext := observed.NextRunAt.Add(time.Hour)
	if changed, err := db.ClaimLegacyCronRun(observed, "claim-edit", claimedNext); err != nil || !changed {
		t.Fatalf("claim = %v, %v", changed, err)
	}
	afterClaim, err := db.GetCronSchedule(observed.ID)
	if err != nil {
		t.Fatal(err)
	}
	edited := *afterClaim
	edited.Payload = `{"edited":true}`
	edited.CronExpr = "*/5 * * * *"
	rescheduledNext := claimedNext.Add(5 * time.Minute)
	edited.NextRunAt = &rescheduledNext
	if _, err := db.UpdateCronSchedule(&edited); err != nil {
		t.Fatal(err)
	}
	if changed, err := db.FinishLegacyCronRun(observed.ID, "claim-edit", time.Now().UTC(), "ok", ""); err != nil || !changed {
		t.Fatalf("finish after edit = %v, %v", changed, err)
	}
	final, err := db.GetCronSchedule(observed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if final.Payload != `{"edited":true}` || final.CronExpr != "*/5 * * * *" {
		t.Fatalf("completion reverted the edit: payload=%q expr=%q", final.Payload, final.CronExpr)
	}
	if final.NextRunAt == nil || !final.NextRunAt.Equal(rescheduledNext) {
		t.Fatalf("completion moved the rescheduled next_run_at to %v", final.NextRunAt)
	}
	if final.LastStatus != "ok" {
		t.Fatalf("completion status = %q", final.LastStatus)
	}
}

func TestLegacyCronStalePreservingEditCannotRearmClaimedOccurrence(t *testing.T) {
	db, observed := legacyCronClaimFixture(t)
	claimedNext := observed.NextRunAt.Add(time.Hour)
	if changed, err := db.ClaimLegacyCronRun(observed, "claim-edit", claimedNext); err != nil || !changed {
		t.Fatalf("claim = %v, %v", changed, err)
	}

	t.Run("payload-only", func(t *testing.T) {
		stale := *observed
		stale.Payload = `{"version":2}`
		stored, err := db.UpdateCronSchedulePreservingNext(&stale)
		if err != nil {
			t.Fatal(err)
		}
		if stored == nil || !stored.Equal(claimedNext) {
			t.Fatalf("preserve edit returned %v, want %v", stored, claimedNext)
		}
		after, err := db.GetCronSchedule(observed.ID)
		if err != nil {
			t.Fatal(err)
		}
		if after.NextRunAt == nil || !after.NextRunAt.Equal(claimedNext) {
			t.Fatalf("preserve edit re-armed next_run_at: %v", after.NextRunAt)
		}
		if after.Payload != `{"version":2}` {
			t.Fatalf("preserve edit lost payload: %q", after.Payload)
		}
	})

	t.Run("disable", func(t *testing.T) {
		db, observed := legacyCronClaimFixture(t)
		claimedNext := observed.NextRunAt.Add(time.Hour)
		if changed, err := db.ClaimLegacyCronRun(observed, "claim-disable", claimedNext); err != nil || !changed {
			t.Fatalf("claim = %v, %v", changed, err)
		}
		stale := *observed
		stale.Enabled = false
		stored, err := db.UpdateCronSchedulePreservingNext(&stale)
		if err != nil {
			t.Fatal(err)
		}
		if stored == nil || !stored.Equal(claimedNext) {
			t.Fatalf("disable returned %v, want %v", stored, claimedNext)
		}
		after, err := db.GetCronSchedule(observed.ID)
		if err != nil {
			t.Fatal(err)
		}
		if after.Enabled || after.NextRunAt == nil || !after.NextRunAt.Equal(claimedNext) {
			t.Fatalf("disable changed enabled/next: enabled=%v next=%v", after.Enabled, after.NextRunAt)
		}
	})
}

func TestLegacyCronRescheduleAfterClaimUsesDeliberateFuture(t *testing.T) {
	db, observed := legacyCronClaimFixture(t)
	claimedNext := observed.NextRunAt.Add(time.Hour)
	if changed, err := db.ClaimLegacyCronRun(observed, "claim-reschedule", claimedNext); err != nil || !changed {
		t.Fatalf("claim = %v, %v", changed, err)
	}
	stale := *observed
	stale.CronExpr = "*/5 * * * *"
	next := time.Now().UTC().Add(5 * time.Minute).Truncate(time.Second)
	stale.NextRunAt = &next
	stored, err := db.UpdateCronSchedule(&stale)
	if err != nil {
		t.Fatal(err)
	}
	if stored == nil || !stored.Equal(next) {
		t.Fatalf("reschedule stored %v, want %v", stored, next)
	}
	after, err := db.GetCronSchedule(observed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.CronExpr != "*/5 * * * *" || after.NextRunAt == nil || !after.NextRunAt.Equal(next) {
		t.Fatalf("reschedule = expr %q next %v", after.CronExpr, after.NextRunAt)
	}
}

func upsertLegacyCronFixture(t *testing.T) (*Database, *CronSchedule, string) {
	t.Helper()
	db := newTestDB(t)
	fn := insertTestFunction(t, db, "cron-upsert-claim")
	due := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	row := &CronSchedule{
		FunctionID: fn.ID, Name: "nightly", CronExpr: "@hourly", Timezone: "UTC",
		Enabled: true, Payload: `{"version":1}`, NextRunAt: &due,
	}
	id, err := db.UpsertCronScheduleByName(row)
	if err != nil {
		t.Fatal(err)
	}
	observed, err := db.GetCronSchedule(id)
	if err != nil {
		t.Fatal(err)
	}
	return db, observed, fn.ID
}

func TestLegacyCronSDKUpsertSameTimetablePreservesClaimedNext(t *testing.T) {
	db, observed, fnID := upsertLegacyCronFixture(t)
	claimedNext := observed.NextRunAt.Add(time.Hour)
	if changed, err := db.ClaimLegacyCronRun(observed, "claim-upsert", claimedNext); err != nil || !changed {
		t.Fatalf("claim = %v, %v", changed, err)
	}

	// The caller supplies a stale next_run_at, as the SDK handler would if it
	// computed before the claim. Re-registering the same enabled timetable must
	// preserve the claimed occurrence.
	updated := &CronSchedule{
		FunctionID: fnID, Name: "nightly", CronExpr: "@hourly", Timezone: "UTC",
		Enabled: true, Payload: `{"version":2}`, NextRunAt: observed.NextRunAt,
	}
	if _, err := db.UpsertCronScheduleByName(updated); err != nil {
		t.Fatal(err)
	}
	after, err := db.GetCronSchedule(observed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.NextRunAt == nil || !after.NextRunAt.Equal(claimedNext) {
		t.Fatalf("same-timetable upsert re-armed next_run_at: %v", after.NextRunAt)
	}
	if after.Payload != `{"version":2}` {
		t.Fatalf("same-timetable upsert lost payload: %q", after.Payload)
	}
	if after.LegacyConfigRevision != observed.LegacyConfigRevision+1 {
		t.Fatalf("upsert revision = %d, want %d", after.LegacyConfigRevision, observed.LegacyConfigRevision+1)
	}
}

func TestLegacyCronSDKUpsertTimetableChangeUsesDeliberateFuture(t *testing.T) {
	db, observed, fnID := upsertLegacyCronFixture(t)
	claimedNext := observed.NextRunAt.Add(time.Hour)
	if changed, err := db.ClaimLegacyCronRun(observed, "claim-upsert-change", claimedNext); err != nil || !changed {
		t.Fatalf("claim = %v, %v", changed, err)
	}
	next := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Second)
	updated := &CronSchedule{
		FunctionID: fnID, Name: "nightly", CronExpr: "@daily", Timezone: "UTC",
		Enabled: true, Payload: `{"version":2}`, NextRunAt: &next,
	}
	if _, err := db.UpsertCronScheduleByName(updated); err != nil {
		t.Fatal(err)
	}
	after, err := db.GetCronSchedule(observed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.CronExpr != "@daily" || after.NextRunAt == nil || !after.NextRunAt.Equal(next) {
		t.Fatalf("changed timetable = expr %q next %v", after.CronExpr, after.NextRunAt)
	}
}

func TestLegacyCronSDKReenableUsesDeliberateFuture(t *testing.T) {
	db, observed, fnID := upsertLegacyCronFixture(t)
	disabled := *observed
	disabled.Enabled = false
	if _, err := db.UpsertCronScheduleByName(&disabled); err != nil {
		t.Fatal(err)
	}
	next := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Second)
	enabled := &CronSchedule{
		FunctionID: fnID, Name: "nightly", CronExpr: "@hourly", Timezone: "UTC",
		Enabled: true, Payload: `{"version":2}`, NextRunAt: &next,
	}
	if _, err := db.UpsertCronScheduleByName(enabled); err != nil {
		t.Fatal(err)
	}
	after, err := db.GetCronSchedule(observed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !after.Enabled || after.NextRunAt == nil || !after.NextRunAt.Equal(next) {
		t.Fatalf("re-enable = enabled %v next %v", after.Enabled, after.NextRunAt)
	}
}

func TestLegacyCronBootFixupDropsWhenObservedStateChanged(t *testing.T) {
	db, observed := legacyCronClaimFixture(t)

	// A payload edit after the boot list keeps the same due instant but bumps
	// the revision, so the stale boot computation must not overwrite it.
	edited := *observed
	edited.Payload = `{"version":2}`
	if _, err := db.UpdateCronSchedulePreservingNext(&edited); err != nil {
		t.Fatal(err)
	}
	future := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	if changed, err := db.FixupLegacyCronNextRun(observed, future); err != nil || changed {
		t.Fatalf("stale boot fixup = %v, %v", changed, err)
	}
	after, err := db.GetCronSchedule(observed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.NextRunAt == nil || !after.NextRunAt.Equal(*observed.NextRunAt) {
		t.Fatalf("stale boot fixup moved next_run_at to %v", after.NextRunAt)
	}
	if after.Payload != `{"version":2}` {
		t.Fatalf("stale boot fixup reverted payload to %q", after.Payload)
	}

	// A fresh observation applies, and a replay of it is refused.
	if changed, err := db.FixupLegacyCronNextRun(after, future); err != nil || !changed {
		t.Fatalf("fresh boot fixup = %v, %v", changed, err)
	}
	fixed, err := db.GetCronSchedule(observed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if fixed.NextRunAt == nil || !fixed.NextRunAt.Equal(future) {
		t.Fatalf("boot fixup next_run_at = %v", fixed.NextRunAt)
	}
	if changed, err := db.FixupLegacyCronNextRun(after, future.Add(time.Hour)); err != nil || changed {
		t.Fatalf("replayed boot fixup = %v, %v", changed, err)
	}
}

func TestLegacyCronBootFixupFillsOnlyMissingNextRun(t *testing.T) {
	db := newTestDB(t)
	fn := insertTestFunction(t, db, "cron-boot-nil")
	row := &CronSchedule{
		FunctionID: fn.ID, CronExpr: "@hourly", Timezone: "UTC",
		Enabled: true, Payload: "{}",
	}
	if err := db.InsertCronSchedule(row); err != nil {
		t.Fatal(err)
	}
	observed, err := db.GetCronSchedule(row.ID)
	if err != nil {
		t.Fatal(err)
	}
	if observed.ObservedNextRunAtSet {
		t.Fatal("fixture unexpectedly has next_run_at")
	}
	next := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	if changed, err := db.FixupLegacyCronNextRun(observed, next); err != nil || !changed {
		t.Fatalf("nil boot fixup = %v, %v", changed, err)
	}
	if changed, err := db.FixupLegacyCronNextRun(observed, next.Add(time.Hour)); err != nil || changed {
		t.Fatalf("replayed nil boot fixup = %v, %v", changed, err)
	}
}

func TestLegacyCronClaimPreservesAlternateStoredDatetimeSpelling(t *testing.T) {
	db := newTestDB(t)
	fn := insertTestFunction(t, db, "cron-raw-time")
	due := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	row := &CronSchedule{
		FunctionID: fn.ID, CronExpr: "@hourly", Timezone: "UTC",
		Enabled: true, Payload: "{}", NextRunAt: &due,
	}
	if err := db.InsertCronSchedule(row); err != nil {
		t.Fatal(err)
	}
	// Simulate a row written by an older driver in a different but valid
	// spelling. The claim must match what is actually stored, not a
	// re-serialization of the decoded time.
	const raw = "2020-01-02T03:04:05Z"
	if _, err := db.write.Exec(`UPDATE cron_schedules SET next_run_at=? WHERE id=?`, raw, row.ID); err != nil {
		t.Fatal(err)
	}
	observed, err := db.GetCronSchedule(row.ID)
	if err != nil {
		t.Fatal(err)
	}
	if observed.ObservedNextRunAt != raw {
		t.Fatalf("observed raw next = %q, want %q", observed.ObservedNextRunAt, raw)
	}
	next := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	if changed, err := db.ClaimLegacyCronRun(observed, "claim-raw", next); err != nil || !changed {
		t.Fatalf("claim on alternate spelling = %v, %v", changed, err)
	}
}

func TestLegacyCronClaimAndCompletionFailClosedWhenStoreIsUnavailable(t *testing.T) {
	db, observed := legacyCronClaimFixture(t)
	next := observed.NextRunAt.Add(time.Hour)
	if changed, err := db.ClaimLegacyCronRun(observed, "claim-then-close", next); err != nil || !changed {
		t.Fatalf("claim before close = %v, %v", changed, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if changed, err := db.FinishLegacyCronRun(observed.ID, "claim-then-close", time.Now().UTC(), "failed", "store closed"); err == nil || changed {
		t.Fatalf("completion on closed database = %v, %v", changed, err)
	}

	closed, closedRow := legacyCronClaimFixture(t)
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	if changed, err := closed.ClaimLegacyCronRun(closedRow, "claim-closed", closedRow.NextRunAt.Add(time.Hour)); err == nil || changed {
		t.Fatalf("claim on closed database = %v, %v", changed, err)
	}
}
