package mcp

import (
	"encoding/json"
	"errors"
	"math"
	"testing"

	"github.com/Harsh-2002/Orva/backend/internal/database"
	"github.com/Harsh-2002/Orva/backend/internal/registry"
	"github.com/Harsh-2002/Orva/internal/ids"
)

// TestAgentKVIncrInt64Guard keeps the Chat/MCP counter semantics: overflow is
// a tool error, a rejected increment leaves the row unchanged, and managed
// admission is still decided before any numeric evaluation.
func TestAgentKVIncrInt64Guard(t *testing.T) {
	db := newStatelessDatabase(t)
	fn := &database.Function{
		ID: ids.New(), Name: "kv-incr-mcp-" + ids.New(), Runtime: "node",
		Entrypoint: "handler.js", Status: "active",
	}
	if err := db.InsertFunction(fn); err != nil {
		t.Fatal(err)
	}
	if err := db.KVPut(fn.ID, "counter", []byte(`9223372036854775807`), nil); err != nil {
		t.Fatal(err)
	}
	deps := Deps{DB: db, Registry: registry.New(db)}
	reg := BuildAgentRegistry(deps, permSet{permRead: true, permWrite: true})
	args := json.RawMessage(`{"function_id":"` + fn.Name + `","key":"counter","delta":1}`)

	out, err := reg.Dispatch(t.Context(), "kv_incr", args)
	if !errors.Is(err, database.ErrKVIncrOverflow) {
		t.Fatalf("overflow dispatch: out=%+v err=%v, want ErrKVIncrOverflow", out, err)
	}
	entry, err := db.KVGet(fn.ID, "counter")
	if err != nil || string(entry.Value) != `9223372036854775807` {
		t.Fatalf("rejected incr changed the counter: entry=%+v err=%v", entry, err)
	}

	if err := db.KVPut(fn.ID, "counter", []byte(`9223372036854775806`), nil); err != nil {
		t.Fatal(err)
	}
	out, err = reg.Dispatch(t.Context(), "kv_incr", json.RawMessage(`{"function_id":"`+fn.Name+`","key":"counter","delta":1}`))
	if got, ok := out.(KVIncrOutput); err != nil || !ok || got.Value != math.MaxInt64 {
		t.Fatalf("boundary incr: out=%+v err=%v", out, err)
	}

	managed := BuildAgentRegistry(Deps{ManagedServer: true, DB: db, Registry: registry.New(db)}, permSet{permRead: true, permWrite: true})
	if _, err := managed.Dispatch(t.Context(), "kv_incr", args); !errors.Is(err, database.ErrOperatorDenied) {
		t.Fatalf("managed dispatch without operator authority: err=%v, want ErrOperatorDenied", err)
	}
}
