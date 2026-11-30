#!/usr/bin/env python3
"""
test_chat.py — end-to-end scenarios for the AI agentic loop, driven entirely by
the mock LLM (no real provider key). Exercises the full chain:
  chat -> model tool_call -> (approval) -> in-process dispatch -> result -> final answer.

Run:  ORVA_API_KEY=$(sudo cat /var/lib/orva/.admin-key) python3 test/ai/test_chat.py
(or set ORVA_URL/ORVA_API_KEY for any instance).
"""
import json
import sys

from harness import (
    OrvaClient, start_mock, configure_mock_provider, remove_mock_provider,
    section, check, summary, events_of, has_event, first_tool_call,
)

# A distinctive provider key so a substring search for it in any chat output is
# unambiguous (unlike the default "test").
LEAK_SENTINEL = "sk-e2e-SENTINEL-do-not-leak-7c1f9a2b"

TEST_FN = "e2e-mock-fn"


def cleanup_fn(c):
    # Tolerant cleanup. REST GET/DELETE accept a function id or a name; we
    # still delete by the id from the list so a later function that reuses the
    # name cannot be the one this module removes.
    try:
        lst = c.get("/api/v1/functions") or {}
        for fn in lst.get("functions", []):
            if fn.get("name") == TEST_FN:
                c.req("DELETE", f"/api/v1/functions/{fn['id']}", expect=(200, 204, 404))
    except Exception:
        pass


def main():
    c = OrvaClient()
    if not c.key:
        print("ORVA_API_KEY not set", file=sys.stderr)
        return 2
    start_mock()
    configure_mock_provider(c, approval="all_writes")
    cleanup_fn(c)
    try:
        fid = c.post("/api/v1/functions", {"name": TEST_FN, "runtime": "node"})["id"]
        fixtures = f"/api/v1/functions/{fid}/fixtures"
        # ── 1. read tool auto-runs, no approval ──────────────────────────
        section("read tool auto-runs (list_iam_policies)")
        frames, conv = c.chat('CALL list_iam_policies {"request":{}}')
        check("conversation created", bool(conv))
        check("message_start emitted", has_event(frames, "message_start"))
        tc = first_tool_call(frames)
        check("tool_call is list_iam_policies", bool(tc) and tc.get("name") == "list_iam_policies", str(tc))
        check("read tool did NOT require approval", bool(tc) and tc.get("requires_approval") is False)
        results = events_of(frames, "tool_result")
        check("tool_result succeeded", any(r.get("status") == "succeeded" for r in results), str(results))
        check("final answer streamed", has_event(frames, "delta"))
        check("done emitted", has_event(frames, "done"))
        check("did NOT pause for approval", not has_event(frames, "awaiting_approval"))

        # ── 2. write tool pauses for approval, then approve runs it ───────
        section("write tool requires approval, then approve (save_fixture)")
        args = json.dumps({"function_id": fid, "name": "approved", "method": "GET"})
        frames, conv = c.chat("CALL save_fixture " + args)
        tc = first_tool_call(frames)
        check("tool_call is save_fixture", bool(tc) and tc.get("name") == "save_fixture", str(tc))
        check("write tool requires approval", bool(tc) and tc.get("requires_approval") is True)
        check("stream paused (awaiting_approval)", has_event(frames, "awaiting_approval"))
        check("did NOT auto-run before approval", not events_of(frames, "tool_result"))
        row_id = tc.get("id") if tc else None
        check("tool_call has a row id to approve", bool(row_id))

        if row_id:
            rframes = c.approve(row_id)
            rresults = events_of(rframes, "tool_result")
            check("after approve: tool_result present", bool(rresults), str(rframes)[:200])
            check("after approve: succeeded", any(r.get("status") == "succeeded" for r in rresults), str(rresults))
            check("after approve: final answer + done", has_event(rframes, "delta") and has_event(rframes, "done"))
            saved = c.get(fixtures).get("fixtures") or []
            check("approved fixture was persisted", any(f.get("name") == "approved" for f in saved))

        # ── 3. reject path: tool does NOT run ─────────────────────────────
        section("rejected write does not persist a fixture")
        frames, conv = c.chat("CALL save_fixture " + json.dumps({"function_id": fid, "name": "rejected"}))
        tc = first_tool_call(frames)
        check("tool_call requires approval", bool(tc) and tc.get("requires_approval") is True)
        row_id = tc.get("id") if tc else None
        if row_id:
            rframes = c.reject(row_id)
            rresults = events_of(rframes, "tool_result")
            check("reject recorded as rejected", any(r.get("status") == "rejected" for r in rresults), str(rresults))
            check("rejected fixture was not persisted", c.status("GET", fixtures + "/rejected") == 404)

        # ── 4. provider API key never leaks through the chat path ─────────
        section("provider key is not exposed via chat SSE or conversation detail")
        # Re-point the same provider (upsert by provider+label) at a sentinel key.
        configure_mock_provider(c, approval="all_writes", api_key=LEAK_SENTINEL)
        frames, lconv = c.chat('CALL list_iam_policies {"request":{}}')
        check("key absent from chat SSE frames", LEAK_SENTINEL not in json.dumps(frames),
              "sentinel leaked into the chat stream")
        if lconv:
            d = c.get(f"/api/v1/ai/conversations/{lconv}") or {}
            check("key absent from conversation detail", LEAK_SENTINEL not in json.dumps(d),
                  "sentinel leaked into persisted conversation")
        provs = c.get("/api/v1/ai/providers") or {}
        check("key absent from providers list", LEAK_SENTINEL not in json.dumps(provs))

    finally:
        cleanup_fn(c)
        remove_mock_provider(c)
    return summary()


if __name__ == "__main__":
    sys.exit(main())
