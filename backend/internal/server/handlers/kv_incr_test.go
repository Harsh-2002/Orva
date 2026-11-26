package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Harsh-2002/Orva/backend/internal/database"
	"github.com/Harsh-2002/Orva/backend/internal/registry"
	"github.com/Harsh-2002/Orva/internal/ids"
)

// TestKVOperatorIncrInt64Guard pins the REST surface of the counter bounds:
// both a non-int64 stored value and a result that would overflow are
// KV_INCR_FAILED, and neither touches the stored value.
func TestKVOperatorIncrInt64Guard(t *testing.T) {
	db := newTestDB(t)
	fn := &database.Function{
		ID: ids.New(), Name: "kv-incr-guard-" + ids.New(), Runtime: "node",
		Entrypoint: "handler.js", TimeoutMS: 30000, MemoryMB: 64, CPUs: 0.5,
		EnvVars: map[string]string{}, NetworkMode: "none", Status: "active",
	}
	if err := db.InsertFunction(fn); err != nil {
		t.Fatal(err)
	}
	h := &KVOperatorHandler{DB: db, Registry: registry.New(db)}

	incr := func(t *testing.T, key string, delta int64) *httptest.ResponseRecorder {
		t.Helper()
		body, err := json.Marshal(map[string]any{"delta": delta})
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodPost, "/api/v1/functions/"+fn.ID+"/kv/"+key+"/incr", strings.NewReader(string(body)))
		r.SetPathValue("fn_id", fn.ID)
		r.SetPathValue("key", key)
		w := httptest.NewRecorder()
		h.Incr(w, r)
		return w
	}
	decodeError := func(t *testing.T, w *httptest.ResponseRecorder) (string, string) {
		t.Helper()
		var env struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
			t.Fatalf("decode error body %q: %v", w.Body.String(), err)
		}
		return env.Error.Code, env.Error.Message
	}

	for _, tc := range []struct {
		name   string
		stored string
		delta  int64
		want   string
	}{
		{"addition overflow", `9223372036854775807`, 1, "kv.incr: increment would overflow int64"},
		{"subtraction overflow", `-9223372036854775808`, -1, "kv.incr: increment would overflow int64"},
		{"bare stored out of range", `9223372036854775808`, 1, "kv.incr: existing value is not an integer"},
		{"quoted stored out of range", `"9223372036854775808"`, 1, "kv.incr: existing value is not an integer"},
		{"stored non-integer", `"abc"`, 1, "kv.incr: existing value is not an integer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key := "k-" + strings.ReplaceAll(tc.name, " ", "-")
			if err := db.KVPut(fn.ID, key, []byte(tc.stored), nil); err != nil {
				t.Fatal(err)
			}
			w := incr(t, key, tc.delta)
			if w.Code != http.StatusConflict {
				t.Fatalf("status = %d, want 409 (%s)", w.Code, w.Body.String())
			}
			code, msg := decodeError(t, w)
			if code != "KV_INCR_FAILED" || msg != tc.want {
				t.Fatalf("error = %s: %s, want KV_INCR_FAILED: %s", code, msg, tc.want)
			}
			entry, err := db.KVGet(fn.ID, key)
			if err != nil {
				t.Fatalf("rejected incr removed the key: %v", err)
			}
			if string(entry.Value) != tc.stored {
				t.Fatalf("rejected incr changed the value: %q, want %q", entry.Value, tc.stored)
			}
		})
	}

	t.Run("store failure preserves existing response", func(t *testing.T) {
		if err := db.KVPut(fn.ID, "store-failure", []byte(`1`), nil); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		r := httptest.NewRequest(http.MethodPost, "/api/v1/functions/"+fn.ID+"/kv/store-failure/incr",
			strings.NewReader(`{"delta":1}`)).WithContext(ctx)
		r.SetPathValue("fn_id", fn.ID)
		r.SetPathValue("key", "store-failure")
		w := httptest.NewRecorder()
		h.Incr(w, r)
		if w.Code != http.StatusConflict {
			t.Fatalf("status = %d, want 409 (%s)", w.Code, w.Body.String())
		}
		if code, _ := decodeError(t, w); code != "KV_INCR_FAILED" {
			t.Fatalf("error code = %s, want KV_INCR_FAILED", code)
		}
		entry, err := db.KVGet(fn.ID, "store-failure")
		if err != nil || string(entry.Value) != `1` {
			t.Fatalf("failed incr changed the value: entry=%+v err=%v", entry, err)
		}
	})

	t.Run("top boundary succeeds", func(t *testing.T) {
		if err := db.KVPut(fn.ID, "top", []byte(`9223372036854775807`), nil); err != nil {
			t.Fatal(err)
		}
		w := incr(t, "top", 0)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (%s)", w.Code, w.Body.String())
		}
		dec := json.NewDecoder(w.Body)
		dec.UseNumber()
		var body struct {
			Value json.Number `json:"value"`
		}
		if err := dec.Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body.Value.String() != "9223372036854775807" {
			t.Fatalf("value = %s, want 9223372036854775807", body.Value)
		}
	})
}
