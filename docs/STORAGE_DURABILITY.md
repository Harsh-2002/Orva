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

Each writer connection sets an automatic checkpoint threshold of 10,000
pages and a 64 MiB retained journal size limit. The size limit applies when
SQLite resets the WAL; it does not prevent growth while a reader pins it.

An orderly drain checks application shutdown. A process kill checks abrupt
termination while the OS and its cache stay alive. Neither qualifies power
loss. Restore promotion uses its own recovery records and file syncs; that
protocol does not change SQLite's normal write acknowledgement.

See the [backup and restore runbook](OPERATIONS.md#backup-and-restore) for
recovery procedures and the [capacity evidence](CAPACITY.md) for the limits
of performance measurements.

## Matched pilot: `NORMAL` versus `FULL`

On 2026-11-27, a legacy-mode build from integration commit `087fa7e7` ran
on a disposable 2-vCPU, 4-GiB Linux amd64 VM with loop-backed ext4, real
nsjail and `rlimit_only` worker controls. Two scratch builds verified the
writer's sync setting at startup; the reader settings were identical.
Runs used fresh databases in `NORMAL`, `FULL`, `FULL`, `NORMAL` order.
Each run warmed up and then measured three batches of 1,200 requests with
32 closed-loop clients and concurrent dashboard execution-list reads.
Node and Python each incremented their own KV counter per invocation.

| Writer sync | Measured successes | Median batch throughput (range) | Median batch HTTP p99 (range) |
|---|---:|---:|---:|
| `NORMAL` | 7,200 | 817/s (537–1,170/s) | 126 ms (51–344 ms) |
| `FULL` | 7,200 | 31/s (29–34/s) | 2,768 ms (2,509–2,975 ms) |

Every measured success matched a committed execution row after draining
the writer; both counters matched after every batch. The pilot observed
no critical writer failures, timeouts, or activity/telemetry drops.
These are medians of six batch measurements per mode, not pooled
latency percentiles. The throughput difference on this VM is large, but
the loop-backed filesystem and virtualization stack are part of the result.
This pilot measured neither host power-loss recovery nor sustained load
on populated histories, enforced cgroups, managed mode or Docker. It does
not establish a production throughput penalty or justify changing the
default.

## Snapshot pool experiment

The public backup path still uses the singleton writer connection.
In a scratch Linux amd64 VM (2 vCPU, 4 GiB, loop-backed ext4),
`TestSnapshotPoolAB` compared `VACUUM INTO` through that connection with
the existing read-only WAL pool. Each size used fresh copies in
writer/reader/reader/writer order and a single KV counter client.

| History | Longest observed KV call, writer | Longest observed KV call, reader | WAL at end of reader trials |
|---|---:|---:|---:|
| 100,000 rows | 433–559 ms | 5–6 ms | 0.8–0.9 MiB |
| 500,000 rows | 2.10–3.01 s | 26–37 ms | 4.7–4.8 MiB |
| 1,000,000 rows | 3.36–4.37 s | 19–21 ms | 7.7–9.9 MiB |

At 1 million rows, writer snapshots took 3.36–4.37 s and reader snapshots
3.97–5.08 s. Both pools produced standalone databases that passed
integrity checks, contained every seeded history row, and included a
known commit still in the source WAL. WAL sizes are end-of-trial
observations, not peak usage. The reader let the counter writer progress
during the copy at the cost of WAL growth; it is not a no-cost change.
This test does not include HTTP/SDK load, archive streaming, code/key
capture, concurrent backup requests, or checkpoint recovery after the
reader releases its snapshot. It does not qualify a serving cutover.

### Dedicated connection under HTTP and SDK traffic

A separate overlay-only experiment alternated the existing writer path with
a dedicated `mode=ro` live-WAL connection on the same class of scratch VM.
Each arm started with 1 million seeded execution rows and ran three batches
of 6,000 Node/Python invocations, with 32 closed-loop clients and dashboard
reads. The timed backup window includes archive streaming, not just the
SQLite copy.

| Snapshot connection | Successful / offered | Median batch HTTP p99 during backup | Median backup duration | Peak WAL across batches |
|---|---:|---:|---:|---:|
| Writer | 35,930 / 36,000 | 669 ms | 14.48 s | 40.4 MiB |
| Dedicated reader | 36,000 / 36,000 | 219 ms | 14.90 s | 120.0 MiB |

All four arms passed. The writer had 70 queue-full responses; the test
matched both successes and queue rejections to their exact execution IDs
and stored statuses. KV totals matched successful invocations. Both paths
produced valid archives with the seeded history and the known WAL-only
commit. All explicit truncate checkpoints after the backup and workload
finished returned busy=0 and left a zero-length WAL.

The dedicated connection reduced tail latency here, but peak WAL was
about three times larger. This does not establish safe disk headroom for
larger or busier instances. The experiment used legacy mode, synthetic
history, and `rlimit_only` worker controls; it did not qualify managed
restore, Docker, or power loss. The serving path is unchanged.

## Trace history query experiment

`BenchmarkTraceHistoryReads` compared the current summary and detail
queries with a scratch index on `(trace_id, julianday(normalized_start), id)`.
It ran paired trials on loop-backed ext4 in a 2 vCPU, 4 GiB disposable VM
with synthetic executions and user spans. All ten cases at each history
size returned identical rows.

| Executions | Default page, current → candidate | Function filter, current → candidate |
|---:|---:|---:|
| 100,000 | 0.99 → 0.94 s | 1.06 → 1.02 s |
| 500,000 | 5.14 → 4.78 s | 5.72 → 5.42 s |
| 1,000,000 | 12.19 → 10.13 s | 15.09 → 11.64 s |

At 1 million rows the baseline took roughly 12.2 s for both a 1-row and
a 200-row page. The list aggregates history before applying the page
limit. The candidate still took over 10 s for the default page and added
62 MiB (5.6%) to the database. The function-filter result also reversed an
earlier tmpfs regression. The experiment did not measure index maintenance
under writes or concurrent dashboard traffic. Keep the existing indexes
and ordered trace IDs. Future list optimization needs to reduce the
history scanned while preserving trace-wide aggregates, root selection,
filters, and cursor order.

## SQLite sizing under cgroup memory limits

A scratch Go overlay exercised the real database methods in a Linux amd64
4-vCPU VM with loop-ext4, no swap, and kernel cgroup limits of 512 MiB and
1 GiB. The 430 MiB synthetic database held 500,000 executions, 250,000
activity records, and 125,000 user spans. The budgeted policy changed
page-cache size, mmap size, and temp storage from memory to disk. Both
policies used four reader connections and WAL `NORMAL`.

| Test | Memory cap | Current defaults | Budgeted candidate |
|---|---:|---|---|
| Mixed reads, peak cgroup memory | 512 MiB | 400 MiB | 327 MiB |
| Mixed reads, operations/second | 512 MiB | 128–150 | 105–125 |
| Mixed reads, peak cgroup memory | 1 GiB | 401–402 MiB | 401–402 MiB |
| Four concurrent trace reads, peak anonymous memory | 512 MiB | 464 MiB | 193 MiB |
| Four concurrent trace reads, p99 | 512 MiB | 11.3 s | 12.7 s |
| Four concurrent trace reads, peak anonymous memory | 1 GiB | 465 MiB | 261 MiB |

All twenty arms completed without an OOM kill. During 512 MiB trace
stress both policies reached the cgroup limit, but the kernel counted
15,077 limit events for the baseline and 998 for the candidate. These
events indicate pressure or reclaim, not failed requests. The separate
`GOMEMLIMIT` arms did not establish a consistent performance improvement,
and a Go heap limit does not bound SQLite's allocations outside that heap.

This overlay comparison did not include HTTP traffic or sandbox workers,
and did not test reader counts above four.

A follow-up at 512 MiB changed only `temp_store` from `MEMORY` to `FILE`
while keeping the reader count, cache, and mmap settings fixed, verified
through effective settings on both pools. In four alternating runs with
four concurrent trace readers, both arms reached the cgroup limit with no
OOM kills or query failures. Peak anonymous memory fell from 465 to
446 MiB; p99 increased from 10.1–10.2 s to 11.5–11.9 s. Disk-backed temp
storage alone did not reproduce the combined policy's memory reduction.
Retain the current defaults. A future candidate should isolate cache and
mmap changes and measure them under real service traffic and disk pressure.
