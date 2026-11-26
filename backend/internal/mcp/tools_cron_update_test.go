package mcp

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/Harsh-2002/Orva/backend/internal/database"
	"github.com/Harsh-2002/Orva/internal/ids"
)

func mcpCronFixture(t *testing.T) (*database.Database, *database.CronSchedule, *time.Time) {
	t.Helper()
	db, err := database.New(filepath.Join(t.TempDir(), "mcp-cron.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Migrate(); err != nil {
		t.Fatal(err)
	}
	fn := &database.Function{
		ID: ids.New(), Name: "mcp-cron-" + ids.New(), Runtime: "node",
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
	if err := db.InsertCronSchedule(row); err != nil {
		t.Fatal(err)
	}
	observed, err := db.GetCronSchedule(row.ID)
	if err != nil {
		t.Fatal(err)
	}
	claimedNext := observed.NextRunAt.Add(time.Hour)
	if changed, err := db.ClaimLegacyCronRun(observed, ids.New(), claimedNext); err != nil || !changed {
		t.Fatalf("claim = %v, %v", changed, err)
	}
	return db, observed, &claimedNext
}

func TestMCPCronStalePayloadEditPreservesClaimedNext(t *testing.T) {
	db, observed, claimedNext := mcpCronFixture(t)

	stale := *observed
	stale.Payload = `{"version":2}`
	updated, err := applyCronUpdate(db, &stale, UpdateCronInput{Payload: map[string]any{"version": 2}})
	if err != nil {
		t.Fatal(err)
	}
	if updated.NextRunAt == nil || !updated.NextRunAt.Equal(*claimedNext) {
		t.Fatalf("response next = %v, want %v", updated.NextRunAt, claimedNext)
	}
	after, err := db.GetCronSchedule(observed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.NextRunAt == nil || !after.NextRunAt.Equal(*claimedNext) {
		t.Fatalf("MCP payload edit re-armed next_run_at: %v", after.NextRunAt)
	}
	if after.Payload != `{"version":2}` {
		t.Fatalf("MCP payload = %q", after.Payload)
	}

	// A deliberate expression change still replaces the schedule with a future
	// next rather than preserving the old occurrence.
	rescheduled, err := applyCronUpdate(db, after, UpdateCronInput{CronExpr: "*/10 * * * *"})
	if err != nil {
		t.Fatal(err)
	}
	if rescheduled.NextRunAt == nil || !rescheduled.NextRunAt.After(time.Now().UTC()) {
		t.Fatalf("reschedule next = %v", rescheduled.NextRunAt)
	}
	if rescheduled.NextRunAt.Equal(*claimedNext) {
		t.Fatalf("reschedule preserved the claimed occurrence: %v", rescheduled.NextRunAt)
	}
}

func TestMCPCronStaleDisablePreservesClaimedNext(t *testing.T) {
	db, observed, claimedNext := mcpCronFixture(t)

	stale := *observed
	disabled := false
	stale.Enabled = disabled
	updated, err := applyCronUpdate(db, &stale, UpdateCronInput{Enabled: &disabled})
	if err != nil {
		t.Fatal(err)
	}
	if updated.NextRunAt == nil || !updated.NextRunAt.Equal(*claimedNext) {
		t.Fatalf("disable response next = %v, want %v", updated.NextRunAt, claimedNext)
	}
	after, err := db.GetCronSchedule(observed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Enabled || after.NextRunAt == nil || !after.NextRunAt.Equal(*claimedNext) {
		t.Fatalf("MCP disable changed enabled/next: enabled=%v next=%v", after.Enabled, after.NextRunAt)
	}
}
