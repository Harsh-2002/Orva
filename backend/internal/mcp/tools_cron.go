package mcp

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/Harsh-2002/Orva/backend/internal/database"
	"github.com/Harsh-2002/Orva/backend/internal/scheduler"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// CronView is the agent-friendly projection of a database.CronSchedule.
// Times are RFC3339 strings, payload is a parsed object so the agent
// doesn't have to JSON.parse a string-of-JSON.
type CronView struct {
	ID           string `json:"id"`
	FunctionID   string `json:"function_id"`
	FunctionName string `json:"function_name,omitempty"`
	// Name is set when the function declared this schedule for itself via
	// crons.upsert; the dashboard cannot set one. Present so an agent asked
	// "did anything schedule itself here that I did not create?" can answer
	// it -- the same question the dashboard's SDK badge answers.
	Name       string `json:"name,omitempty"`
	CronExpr   string `json:"cron_expr"`
	Enabled    bool   `json:"enabled"`
	LastRunAt  string `json:"last_run_at,omitempty"`
	NextRunAt  string `json:"next_run_at,omitempty"`
	LastStatus string `json:"last_status,omitempty"`
	LastError  string `json:"last_error,omitempty"`
	// Payload is the JSON object delivered as the invoke body when the
	// schedule fires. Declared as map[string]any (rather than `any`) so
	// the SDK emits a JSON Schema {type: "object"} that strict Zod v4
	// validators in MCP clients accept — `any` would emit `true`, the
	// JSON-Schema-spec shorthand for "any value", which Zod rejects as
	// a non-object schema and crashes tools/list parsing.
	Payload   map[string]any `json:"payload"`
	CreatedAt string         `json:"created_at"`
}

func toCronView(s *database.CronSchedule, fnName string) CronView {
	v := CronView{
		ID:           s.ID,
		FunctionID:   s.FunctionID,
		FunctionName: fnName,
		Name:         s.Name,
		CronExpr:     s.CronExpr,
		Enabled:      s.Enabled,
		LastStatus:   s.LastStatus,
		LastError:    s.LastError,
		CreatedAt:    s.CreatedAt.UTC().Format(time.RFC3339),
	}
	if s.LastRunAt != nil {
		v.LastRunAt = s.LastRunAt.UTC().Format(time.RFC3339)
	}
	if s.NextRunAt != nil {
		v.NextRunAt = s.NextRunAt.UTC().Format(time.RFC3339)
	}
	// Decode the JSON payload so the agent sees structure, not "{}".
	// We constrain to map[string]any (object) for schema compatibility;
	// non-object payloads (arrays, primitives) get wrapped under "value"
	// so the agent can still inspect them.
	v.Payload = map[string]any{}
	if s.Payload != "" {
		var asObj map[string]any
		if err := json.Unmarshal([]byte(s.Payload), &asObj); err == nil {
			v.Payload = asObj
		} else {
			var asAny any
			if err := json.Unmarshal([]byte(s.Payload), &asAny); err == nil {
				v.Payload = map[string]any{"value": asAny}
			} else {
				v.Payload = map[string]any{"raw": s.Payload}
			}
		}
	}
	return v
}

type ListCronInput struct {
	FunctionID string `json:"function_id,omitempty" jsonschema:"optional — function id or name; if omitted lists all schedules across functions"`
}
type ListCronOutput struct {
	Schedules []CronView `json:"schedules"`
}

type CreateCronInput struct {
	FunctionID string         `json:"function_id" jsonschema:"function id (UUID) or name"`
	CronExpr   string         `json:"cron_expr"   jsonschema:"5-field cron expression. Supports @daily / @hourly / @weekly / @monthly / @yearly shorthands"`
	Enabled    *bool          `json:"enabled,omitempty"  jsonschema:"defaults to true"`
	Payload    map[string]any `json:"payload,omitempty"  jsonschema:"JSON object delivered as the invoke body when the schedule fires; default {}"`
}

type UpdateCronInput struct {
	ID       string         `json:"id"        jsonschema:"schedule id (UUIDv7, unprefixed)"`
	CronExpr string         `json:"cron_expr,omitempty" jsonschema:"new cron expression; omit to keep"`
	Enabled  *bool          `json:"enabled,omitempty"   jsonschema:"new enabled flag; omit to keep"`
	Payload  map[string]any `json:"payload,omitempty"   jsonschema:"new payload; omit to keep"`
}

type DeleteCronInput struct {
	ID      string `json:"id"`
	Confirm bool   `json:"confirm" jsonschema:"must be true to actually delete"`
}

type CronOpOutput struct {
	ID string `json:"id"`
}

func registerCronTools(rc *regCtx) {
	deps := rc.deps
	rc.group = "cron"
	if deps.CronEnabled {
		registerIAMCronTools(rc)
		return
	}

	regAddTool(rc, permRead,
		&mcpsdk.Tool{
			Name:        "list_cron_schedules",
			Title:       "List Cron Schedules",
			Description: "List cron schedules. Pass function_id to filter by function (id or name); omit to list every schedule. Times are RFC3339; last_status is 'ok' / 'failed' / empty.",
			Annotations: &mcpsdk.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: ptrFalse()},
		},
		func(_ context.Context, _ *mcpsdk.CallToolRequest, in ListCronInput) (*mcpsdk.CallToolResult, ListCronOutput, error) {
			out := ListCronOutput{Schedules: []CronView{}}
			if strings.TrimSpace(in.FunctionID) != "" {
				fn, err := resolveFunction(deps, in.FunctionID)
				if err != nil {
					return nil, out, err
				}
				rows, err := deps.DB.ListCronSchedulesForFunction(fn.ID)
				if err != nil {
					return nil, out, err
				}
				for _, r := range rows {
					out.Schedules = append(out.Schedules, toCronView(r, fn.Name))
				}
				return nil, out, nil
			}
			rows, err := deps.DB.ListAllCronSchedulesWithFunction()
			if err != nil {
				return nil, out, err
			}
			for _, r := range rows {
				out.Schedules = append(out.Schedules, toCronView(r.CronSchedule, r.FunctionName))
			}
			return nil, out, nil
		},
		withOutputSchema(),
	)

	regAddTool(rc, permWrite,
		&mcpsdk.Tool{
			Name:        "create_cron_schedule",
			Title:       "Create Cron Schedule",
			Description: "Schedule a function to fire on a cron expression. Returns the new schedule with next_run_at filled in. The schedule is stored centrally; the orvad scheduler picks it up on its next 30s tick.",
			Annotations: &mcpsdk.ToolAnnotations{IdempotentHint: false, OpenWorldHint: ptrFalse()},
		},
		func(_ context.Context, _ *mcpsdk.CallToolRequest, in CreateCronInput) (*mcpsdk.CallToolResult, CronView, error) {
			expr := strings.TrimSpace(in.CronExpr)
			if expr == "" {
				return nil, CronView{}, errors.New("cron_expr is required")
			}
			if _, err := scheduler.ParseCronExpr(expr); err != nil {
				return nil, CronView{}, errors.New("invalid cron_expr: " + err.Error())
			}
			fn, err := resolveFunction(deps, in.FunctionID)
			if err != nil {
				return nil, CronView{}, err
			}
			enabled := true
			if in.Enabled != nil {
				enabled = *in.Enabled
			}
			payload := "{}"
			if in.Payload != nil {
				b, err := json.Marshal(in.Payload)
				if err != nil {
					return nil, CronView{}, errors.New("payload must be JSON-serializable")
				}
				payload = string(b)
			}
			row := &database.CronSchedule{
				FunctionID: fn.ID,
				CronExpr:   expr,
				Enabled:    enabled,
				Payload:    payload,
			}
			next, err := scheduler.NextCronRun(expr, time.UTC, time.Now())
			if err != nil {
				return nil, CronView{}, errors.New("cron_expr has no future occurrence: " + err.Error())
			}
			row.NextRunAt = &next
			if err := deps.DB.InsertCronSchedule(row); err != nil {
				return nil, CronView{}, err
			}
			return nil, toCronView(row, fn.Name), nil
		},
		withOutputSchema(),
	)

	regAddTool(rc, permWrite,
		&mcpsdk.Tool{
			Name:        "update_cron_schedule",
			Title:       "Update Cron Schedule",
			Description: "Edit an existing cron schedule. Any of cron_expr / enabled / payload may be supplied; omitted fields keep their previous values. A payload-only edit or disable preserves the stored next_run_at; an expression change and re-enabling recompute a future time.",
			Annotations: &mcpsdk.ToolAnnotations{IdempotentHint: true, OpenWorldHint: ptrFalse()},
		},
		func(_ context.Context, _ *mcpsdk.CallToolRequest, in UpdateCronInput) (*mcpsdk.CallToolResult, CronView, error) {
			row, err := deps.DB.GetCronSchedule(in.ID)
			if err != nil {
				return nil, CronView{}, errors.New("schedule not found")
			}
			row, err = applyCronUpdate(deps.DB, row, in)
			if err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return nil, CronView{}, errors.New("schedule not found")
				}
				return nil, CronView{}, err
			}
			fnName := ""
			if fn, err := deps.DB.GetFunction(row.FunctionID); err == nil {
				fnName = fn.Name
			}
			return nil, toCronView(row, fnName), nil
		},
		withOutputSchema(),
	)

	regAddTool(rc, permWrite,
		&mcpsdk.Tool{
			Name:        "delete_cron_schedule",
			Title:       "Delete Cron Schedule",
			Description: "Permanently remove a cron schedule by id; the targeted function itself stays untouched and remains invokable. Pass confirm=true to acknowledge the removal. If the operator wants to pause the schedule temporarily rather than delete it, prefer update_cron_schedule with enabled=false — that preserves the cron expression and payload for later resume.",
			Annotations: &mcpsdk.ToolAnnotations{DestructiveHint: ptrTrue(), OpenWorldHint: ptrFalse()},
		},
		func(_ context.Context, _ *mcpsdk.CallToolRequest, in DeleteCronInput) (*mcpsdk.CallToolResult, CronOpOutput, error) {
			if !in.Confirm {
				return nil, CronOpOutput{}, errors.New("delete refused: pass confirm=true")
			}
			if _, err := deps.DB.GetCronSchedule(in.ID); err != nil {
				return nil, CronOpOutput{}, errors.New("schedule not found")
			}
			if err := deps.DB.DeleteCronSchedule(in.ID); err != nil {
				return nil, CronOpOutput{}, err
			}
			return nil, CronOpOutput{ID: in.ID}, nil
		},
		withOutputSchema(),
	)
}

// applyCronUpdate applies an edit to an already-loaded row. A payload-only edit
// or disable preserves the database's current next_run_at; expression changes
// and re-enables deliberately recompute a future occurrence.
func applyCronUpdate(db *database.Database, row *database.CronSchedule, in UpdateCronInput) (*database.CronSchedule, error) {
	exprChanged := false
	if expr := strings.TrimSpace(in.CronExpr); expr != "" && expr != row.CronExpr {
		if _, err := scheduler.ParseCronExpr(expr); err != nil {
			return nil, errors.New("invalid cron_expr: " + err.Error())
		}
		row.CronExpr = expr
		exprChanged = true
	}
	wasEnabled := row.Enabled
	if in.Enabled != nil {
		row.Enabled = *in.Enabled
	}
	if in.Payload != nil {
		b, err := json.Marshal(in.Payload)
		if err != nil {
			return nil, errors.New("payload must be JSON-serializable")
		}
		row.Payload = string(b)
	}
	reschedule := exprChanged || (row.Enabled && !wasEnabled)
	if reschedule {
		next, err := scheduler.NextCronRun(row.CronExpr, time.UTC, time.Now())
		if err != nil {
			return nil, errors.New("cron_expr has no future occurrence: " + err.Error())
		}
		row.NextRunAt = &next
	}
	var stored *time.Time
	var err error
	if reschedule {
		stored, err = db.UpdateCronSchedule(row)
	} else {
		stored, err = db.UpdateCronSchedulePreservingNext(row)
	}
	if err != nil {
		return nil, err
	}
	row.NextRunAt = stored
	return row, nil
}
