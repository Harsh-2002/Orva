package handlers

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Harsh-2002/Orva/backend/internal/database"
	"github.com/Harsh-2002/Orva/internal/ids"
)

const idempotencyTestFn = "job-idempotency-api-fn"

func enqueueIdempotencyFixture(t *testing.T) (*database.Database, string) {
	t.Helper()
	db := newTestDB(t)
	fn := &database.Function{
		ID: ids.New(), Name: idempotencyTestFn, Runtime: "node", Entrypoint: "handler.js",
		TimeoutMS: 30000, MemoryMB: 64, CPUs: 0.5, EnvVars: map[string]string{},
		NetworkMode: "none", Status: "active",
	}
	if err := db.InsertFunction(fn); err != nil {
		t.Fatal(err)
	}
	return db, fn.ID
}

func postEnqueue(t *testing.T, h *JobsHandler, body string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/jobs", strings.NewReader(body))
	rec := httptest.NewRecorder()
	h.Enqueue(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("enqueue = %d, want 201: %s", rec.Code, rec.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode enqueue: %v (%s)", err, rec.Body.String())
	}
	return rec, got
}

func decodeJobPayload(t *testing.T, body map[string]any) string {
	t.Helper()
	raw, ok := body["payload"].(string)
	if !ok {
		t.Fatalf("payload is not a base64 string: %v", body["payload"])
	}
	decoded, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		t.Fatalf("decode payload: %v", err)
	}
	return string(decoded)
}

func ageJob(t *testing.T, db *database.Database, id string, createdAt time.Time) {
	t.Helper()
	if _, err := db.WriteDB().Exec(`UPDATE jobs SET created_at=? WHERE id=?`, createdAt, id); err != nil {
		t.Fatal(err)
	}
}

// The REST enqueue result keeps its existing shape on both outcomes: a fresh
// row is 201 without replayed, a dedupe is 201 with the stored row, replayed
// true and the X-Idempotency-Replayed header. The request window is echoed
// only when the caller set one.
func TestEnqueueIdempotentReplayShape(t *testing.T) {
	db, fnID := enqueueIdempotencyFixture(t)
	h := &JobsHandler{DB: db}

	freshBody := fmt.Sprintf(`{"function_id":%q,"payload":{"n":1},"idempotency_key":"api-shape"}`, fnID)
	rec, fresh := postEnqueue(t, h, freshBody)
	if got := rec.Header().Get("X-Idempotency-Replayed"); got != "" {
		t.Fatalf("fresh enqueue set replay header %q", got)
	}
	if _, present := fresh["replayed"]; present {
		t.Fatalf("fresh enqueue exposed replayed: %v", fresh)
	}
	if fresh["id"] == "" || fresh["status"] != "pending" || fresh["function_id"] != fnID {
		t.Fatalf("fresh enqueue shape: %v", fresh)
	}
	if fresh["idempotency_key"] != "api-shape" {
		t.Fatalf("fresh enqueue key = %v", fresh["idempotency_key"])
	}
	if _, present := fresh["idempotency_window_seconds"]; present {
		t.Fatalf("omitted window appeared in fresh response: %v", fresh)
	}
	if payload := decodeJobPayload(t, fresh); payload != `{"n":1}` {
		t.Fatalf("fresh payload = %s", payload)
	}
	freshID := fresh["id"].(string)

	replayBody := fmt.Sprintf(`{"function_id":%q,"payload":{"n":2},"idempotency_key":"api-shape"}`, fnID)
	rec, replay := postEnqueue(t, h, replayBody)
	if got := rec.Header().Get("X-Idempotency-Replayed"); got != "true" {
		t.Fatalf("replay header = %q, want true", got)
	}
	if replay["replayed"] != true {
		t.Fatalf("replay body not flagged: %v", replay)
	}
	if replay["id"] != freshID {
		t.Fatalf("replay id = %v, want %s", replay["id"], freshID)
	}
	if replay["status"] != "pending" || replay["function_id"] != fnID {
		t.Fatalf("replay shape: %v", replay)
	}
	if payload := decodeJobPayload(t, replay); payload != `{"n":1}` {
		t.Fatalf("replay mirrored request payload instead of stored row: %s", payload)
	}
	if n := countHandlerJobs(t, db, fnID); n != 1 {
		t.Fatalf("replay stored %d rows", n)
	}
}

// Expiry is enforced through the REST path with the request-defined window:
// short windows release promptly, long windows keep deduping, and the
// omitted window still defaults to 24h.
func TestEnqueueIdempotencyWindowRelease(t *testing.T) {
	db, fnID := enqueueIdempotencyFixture(t)
	h := &JobsHandler{DB: db}

	enqueue := func(body string) (map[string]any, string) {
		t.Helper()
		rec, got := postEnqueue(t, h, body)
		return got, rec.Header().Get("X-Idempotency-Replayed")
	}
	body := func(key string, window int, n int) string {
		windowField := ""
		if window != 0 {
			windowField = fmt.Sprintf(`,"idempotency_window_seconds":%d`, window)
		}
		return fmt.Sprintf(`{"function_id":%q,"payload":{"n":%d},"idempotency_key":%q%s}`, fnID, n, key, windowField)
	}

	// Short window: a row two minutes old is outside 60s and is released.
	short, _ := enqueue(body("api-short", 60, 1))
	shortID := short["id"].(string)
	ageJob(t, db, shortID, time.Now().UTC().Add(-2*time.Minute))
	shortNew, header := enqueue(body("api-short", 60, 2))
	if header != "" || shortNew["replayed"] == true {
		t.Fatalf("expired short window replayed: header=%q body=%v", header, shortNew)
	}
	if shortNew["id"] == shortID {
		t.Fatal("expired short window reused the old job id")
	}
	if payload := decodeJobPayload(t, shortNew); payload != `{"n":2}` {
		t.Fatalf("short-window replacement payload = %s", payload)
	}
	old, err := db.GetJob(shortID)
	if err != nil {
		t.Fatal(err)
	}
	if string(old.Payload) != `{"n":1}` || old.Status != "pending" {
		t.Fatalf("short-window historical row changed: %+v", old)
	}

	// Long window: 48h is inside 7d, so it replays rather than erroring.
	long, _ := enqueue(body("api-long", 7*24*3600, 1))
	longID := long["id"].(string)
	ageJob(t, db, longID, time.Now().UTC().Add(-48*time.Hour))
	longReplay, header := enqueue(body("api-long", 7*24*3600, 2))
	if header != "true" || longReplay["replayed"] != true || longReplay["id"] != longID {
		t.Fatalf("7d window at 48h did not replay: header=%q body=%v", header, longReplay)
	}

	// Omitted window: 23h replays, 25h expires and inserts a new row.
	def, _ := enqueue(body("api-default", 0, 1))
	defID := def["id"].(string)
	ageJob(t, db, defID, time.Now().UTC().Add(-23*time.Hour))
	defReplay, header := enqueue(body("api-default", 0, 2))
	if header != "true" || defReplay["replayed"] != true || defReplay["id"] != defID {
		t.Fatalf("default window at 23h did not replay: header=%q body=%v", header, defReplay)
	}
	if _, present := defReplay["idempotency_window_seconds"]; present {
		t.Fatalf("replay invented a window field: %v", defReplay)
	}
	ageJob(t, db, defID, time.Now().UTC().Add(-25*time.Hour))
	defNew, header := enqueue(body("api-default", 0, 3))
	if header != "" || defNew["replayed"] == true {
		t.Fatalf("default window at 25h replayed: header=%q body=%v", header, defNew)
	}
	if defNew["id"] == defID {
		t.Fatal("default window at 25h reused the old job id")
	}
	if _, present := defNew["idempotency_window_seconds"]; present {
		t.Fatalf("omitted window appeared in fresh response: %v", defNew)
	}

	if n := countHandlerJobs(t, db, fnID); n != 5 {
		t.Fatalf("stored %d rows, want 5", n)
	}
}

func countHandlerJobs(t *testing.T, db *database.Database, fnID string) int {
	t.Helper()
	var n int
	if err := db.ReadDB().QueryRow(`SELECT count(*) FROM jobs WHERE function_id=?`, fnID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
