# Orva E2E suite

Comprehensive, programmatic end-to-end tests for the whole Orva platform —
server API, CLI, and the AI assistant — run against a freshly-built, isolated
Docker container. No real AI provider key needed (a mock LLM drives the agentic
loop). See **[CLAUDE.md](./CLAUDE.md)** for the full technical guide.

## Quickstart

```bash
cd test/e2e
python3 run.py                 # build fresh image → isolated container → run all → CHECKLIST.md → teardown
python3 run.py --rebuild       # rebuild the image first (after code changes)
python3 run.py --keep          # leave the container running for debugging
python3 run.py --filter ai     # run only matching modules

# Against a separately started, unclaimed scratch instance (skip Docker):
ORVA_API_KEY=$(python3 bootstrap.py http://127.0.0.1:8443)
export ORVA_API_KEY
python3 run.py --url http://127.0.0.1:8443

# Make real nsjail deploy/invoke mandatory (used by GitHub Actions):
ORVA_REQUIRE_SANDBOX=1 python3 run.py --url http://127.0.0.1:8443
```

Requirements: `docker`, `python3`, and `build/orva` (`make build`) for CLI tests.
The Docker runner onboards automatically. For an already claimed scratch
instance, supply its test key via `ORVA_API_KEY`; the bootstrap helper will
not onboard it again.

Results land in the local, gitignored **`CHECKLIST.md`** (regenerated every run;
CI publishes the result in its job summary). Adding a scenario:
copy a `tests/test_*.py`, use the `harness` helpers, clean up after yourself —
`run.py` auto-discovers it. The suite is meant to grow on every change.
