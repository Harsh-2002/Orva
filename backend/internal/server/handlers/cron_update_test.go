package handlers

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Harsh-2002/Orva/backend/internal/database"
	"github.com/Harsh-2002/Orva/backend/internal/registry"
	"github.com/Harsh-2002/Orva/internal/ids"
)

func cronUpdateFixture(t *testing.T, named bool) (*database.Database, *database.CronSchedule, string) {
	t.Helper()
	db := newTestDB(t)
	fn := &database.Function{
		ID: ids.New(), Name: "cron-update-" + ids.New(), Runtime: "node",
		Entrypoint: "handler.js", TimeoutMS: 30000, MemoryMB: 64, CPUs: 0.5,
		EnvVars: map[string]string{}, NetworkMode: "none", Status: "active",
	}
	if err := db.InsertFunction(fn); err != nil {
		t.Fatal(err)
	}
	due := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	row := &database.CronSchedule{
		FunctionID: fn.ID, CronExpr: "@hourly", Timezone: "UTC", Enabled: true,
		Payload: `{"version":1}`, NextRunAt: &due,
	}
	if named {
		row.Name = "nightly"
	}
	if err := db.InsertCronSchedule(row); err != nil {
		t.Fatal(err)
	}
	observed, err := db.GetCronSchedule(row.ID)
	if err != nil {
		t.Fatal(err)
	}
	return db, observed, fn.ID
}

func claimedCron(t *testing.T, db *database.Database, observed *database.CronSchedule) *time.Time {
	t.Helper()
	next := observed.NextRunAt.Add(time.Hour)
	if changed, err := db.ClaimLegacyCronRun(observed, ids.New(), next); err != nil || !changed {
		t.Fatalf("claim = %v, %v", changed, err)
	}
	return &next
}

func TestRESTCronStalePayloadEditPreservesClaimedNext(t *testing.T) {
	db, observed, _ := cronUpdateFixture(t, false)
	claimedNext := claimedCron(t, db, observed)

	stale := *observed
	stale.Payload = `{"version":2}`
	if err := persistCronUpdate(db, &stale, false); err != nil {
		t.Fatal(err)
	}
	if stale.NextRunAt == nil || !stale.NextRunAt.Equal(*claimedNext) {
		t.Fatalf("response next = %v, want stored %v", stale.NextRunAt, claimedNext)
	}
	after, err := db.GetCronSchedule(observed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.NextRunAt == nil || !after.NextRunAt.Equal(*claimedNext) {
		t.Fatalf("payload-only edit re-armed next_run_at: %v", after.NextRunAt)
	}
	if after.Payload != `{"version":2}` {
		t.Fatalf("payload edit lost: %q", after.Payload)
	}

	// The HTTP path loads its own row; a payload-only request must still keep
	// the claimed occurrence and return that actual stored value.
	h := &CronHandler{DB: db, Registry: registry.New(db)}
	body, _ := json.Marshal(map[string]any{"payload": map[string]any{"version": 3}})
	r := httptest.NewRequest(http.MethodPut, "/", bytes.NewReader(body))
	r.SetPathValue("fn_id", observed.FunctionID)
	r.SetPathValue("id", observed.ID)
	w := httptest.NewRecorder()
	h.Update(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("update status = %d body=%s", w.Code, w.Body.String())
	}
	var response database.CronSchedule
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.NextRunAt == nil || !response.NextRunAt.Equal(*claimedNext) {
		t.Fatalf("HTTP response next = %v, want %v", response.NextRunAt, claimedNext)
	}
	after, err = db.GetCronSchedule(observed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.NextRunAt == nil || !after.NextRunAt.Equal(*claimedNext) || after.Payload != `{"version":3}` {
		t.Fatalf("HTTP payload edit state = next %v payload %q", after.NextRunAt, after.Payload)
	}
}

func TestRESTCronStaleDisablePreservesClaimedNext(t *testing.T) {
	db, observed, _ := cronUpdateFixture(t, false)
	claimedNext := claimedCron(t, db, observed)

	stale := *observed
	stale.Enabled = false
	if err := persistCronUpdate(db, &stale, false); err != nil {
		t.Fatal(err)
	}
	if stale.NextRunAt == nil || !stale.NextRunAt.Equal(*claimedNext) {
		t.Fatalf("disable response next = %v, want %v", stale.NextRunAt, claimedNext)
	}
	after, err := db.GetCronSchedule(observed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Enabled || after.NextRunAt == nil || !after.NextRunAt.Equal(*claimedNext) {
		t.Fatalf("disable changed enabled/next: enabled=%v next=%v", after.Enabled, after.NextRunAt)
	}
}

func TestRESTCronRescheduleAfterClaimWritesFuture(t *testing.T) {
	db, observed, _ := cronUpdateFixture(t, false)
	claimedNext := claimedCron(t, db, observed)
	next := time.Now().UTC().Add(15 * time.Minute).Truncate(time.Second)
	stale := *observed
	stale.CronExpr = "*/15 * * * *"
	stale.NextRunAt = &next
	if err := persistCronUpdate(db, &stale, true); err != nil {
		t.Fatal(err)
	}
	if stale.NextRunAt == nil || !stale.NextRunAt.Equal(next) {
		t.Fatalf("reschedule response next = %v, want %v", stale.NextRunAt, next)
	}
	after, err := db.GetCronSchedule(observed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.NextRunAt == nil || !after.NextRunAt.Equal(next) || after.NextRunAt.Equal(*claimedNext) {
		t.Fatalf("reschedule next = %v, want %v", after.NextRunAt, next)
	}
}

func TestSDKUpsertSameTimetablePreservesClaimedNext(t *testing.T) {
	db, observed, fnID := cronUpdateFixture(t, true)
	claimedNext := claimedCron(t, db, observed)

	result, serr := UpsertCron(db, fnID, &UpsertCronRequest{
		Name: "nightly", Schedule: "@hourly", Timezone: "UTC",
		Payload: map[string]any{"version": 2},
	})
	if serr != nil {
		t.Fatalf("upsert: %v", serr)
	}
	if result["id"] != observed.ID {
		t.Fatalf("upsert id = %v, want %s", result["id"], observed.ID)
	}
	after, err := db.GetCronSchedule(observed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.NextRunAt == nil || !after.NextRunAt.Equal(*claimedNext) {
		t.Fatalf("same-timetable SDK upsert re-armed next_run_at: %v", after.NextRunAt)
	}
	if after.Payload != `{"version":2}` {
		t.Fatalf("SDK payload = %q", after.Payload)
	}
}

func TestSDKUpsertDisablePreservesClaimedNext(t *testing.T) {
	db, observed, fnID := cronUpdateFixture(t, true)
	claimedNext := claimedCron(t, db, observed)
	disabled := false
	if _, serr := UpsertCron(db, fnID, &UpsertCronRequest{
		Name: "nightly", Schedule: "@hourly", Timezone: "UTC",
		Enabled: &disabled, Payload: map[string]any{"version": 2},
	}); serr != nil {
		t.Fatalf("upsert: %v", serr)
	}
	after, err := db.GetCronSchedule(observed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Enabled || after.NextRunAt == nil || !after.NextRunAt.Equal(*claimedNext) {
		t.Fatalf("SDK disable changed enabled/next: enabled=%v next=%v", after.Enabled, after.NextRunAt)
	}
}

func TestSDKUpsertTimetableChangeWritesFuture(t *testing.T) {
	db, observed, fnID := cronUpdateFixture(t, true)
	claimedNext := claimedCron(t, db, observed)

	if _, serr := UpsertCron(db, fnID, &UpsertCronRequest{
		Name: "nightly", Schedule: "@daily", Timezone: "UTC",
		Payload: map[string]any{"version": 2},
	}); serr != nil {
		t.Fatalf("upsert: %v", serr)
	}
	after, err := db.GetCronSchedule(observed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.CronExpr != "@daily" {
		t.Fatalf("SDK schedule = %q", after.CronExpr)
	}
	if after.NextRunAt == nil || !after.NextRunAt.After(time.Now().UTC()) {
		t.Fatalf("SDK reschedule next = %v", after.NextRunAt)
	}
	if after.NextRunAt.Equal(*claimedNext) {
		t.Fatalf("SDK reschedule preserved the claimed occurrence: %v", after.NextRunAt)
	}
}
