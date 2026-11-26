# Storage acknowledgements and recovery

Orva uses one authoritative SQLite database in WAL mode. The serving
writer currently uses `synchronous=NORMAL`. The acknowledgement point
depends on the operation:

| Operation | What success means | What it does not mean |
|---|---|---|
| Function invocation over HTTP | The function's response reached the caller. Orva reserves space for the final execution record before dispatch and submits that record asynchronously. | The final execution row, request capture, spans, and logs are already committed. Neither the response nor the execution ID is an acknowledgement of their persistence. |
| Successful KV mutation or new job enqueue | The corresponding SQLite write has committed before its API or SDK response. A replayed enqueue identifies a prior job rather than inserting a new one. | Survival of a host power loss under `NORMAL`, or exactly-once execution of a job. |
| Legacy restore HTTP `restore_pending` | The candidate and pending intent were synced; Orva will attempt recovery during the next startup. | The new database, keys and code have replaced the live set. Look for `legacy restore applied` with the restore ID. |

A missing or timed-out response does not establish that the operation did
not happen. A worker can commit a counter increment before the response is
lost. A retried job can likewise repeat side effects if the previous attempt
ran but its outcome was not persisted. Design retried work to be idempotent
where possible.

## What WAL sync changes

In WAL mode, [SQLite `NORMAL`](https://sqlite.org/pragma.html#pragma_synchronous)
can acknowledge committed transactions without
syncing the WAL on each commit. Recent committed writes may be lost if the
host loses its filesystem cache. `FULL` adds a WAL sync on each commit;
its power-loss guarantee still depends on the filesystem and backing device
honoring sync. It does not wait for work that is still queued in Orva, and
it does not make external function effects part of the transaction.

An orderly drain checks application shutdown. A process kill checks abrupt
termination while the OS and its cache stay alive. Neither qualifies power
loss. Restore promotion uses its own recovery records and file syncs; that
protocol does not change SQLite's normal write acknowledgement.

See the [backup and restore runbook](OPERATIONS.md#backup-and-restore) for
recovery procedures and the [capacity evidence](CAPACITY.md) for the limits
of performance measurements.
