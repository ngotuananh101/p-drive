# Proxy chunk intake domain contract

Status: phase A of plan Task 3 (durable handoff and worker). This slice adds
`services/uploads/chunk_intake.go` and its DB-free test. It adds **no** HTTP
route, migration, database access, spool change, worker, job, queue, lease, or
transaction code.

## Purpose

`chunk_intake.go` pins the identity of one browser-to-pDrive proxy intake and
defines the pure rules for manifest completeness, status, expiry, and chunk
retention. The spool (`CHUNK_SPOOL.md`) stages exact chunks; this domain decides
whether an intake is complete and whether its chunks may ever be reclaimed.
Callers still validate ownership and the live reservation under the connection
lock when they persist the snapshot and receive each chunk.

## Snapshot

`NewChunkIntakeSnapshot(reservation, spoolToken, startedAt)` copies the pinned
identity: reservation ID, owning user, connection, provider, file name, parent
ID/ref, destination ref, declared size, opaque spool token, and expiry. The
parent pointer is copied, so later reservation mutation cannot redirect the
intake.

- The reservation must be a proxy reservation with a valid file name, a
  non-negative size, and a well-formed 128-bit spool token (`ValidUploadID`).
- `startedAt` is the reservation creation time. Expiry is `startedAt + 24h`
  (`ChunkIntakeTTL`), independent of the shorter reservation/part-URL window.
- A zero-byte file is a valid snapshot with zero chunks.

## Manifest

`VerifyChunkManifest(sizeBytes, entries)` checks the committed local chunks:

- `sizeBytes == 0` is complete exactly when there are no entries.
- Otherwise the manifest must contain every index `0..ChunkCount(size)-1`
  exactly once, each with the exact `ChunkLength(size, index)`. Order does not
  matter.
- Missing, duplicate, out-of-range, resized, or negative entries are rejected.
- The count is checked before allocating an index table, so an absurd pinned
  size fails without a huge allocation.

This function does not list or stat the spool. The caller builds entries from
published chunks (`StagedChunk.Index`, `StagedChunk.Length`); `Stage` has
already verified each chunk's digest.

## Status

| Status | Terminal | Cancellable | Expires | Retains chunks |
| --- | --- | --- | --- | --- |
| `receiving` | no | yes | after 24h | until expiry |
| `queued` | no | yes | never | always |
| `transferring` | no | no | never | always |
| `verified` | yes | no | never | handled; may reclaim |
| `cancelled` | yes | no | never | handled; may reclaim |
| `failed` | yes | no | never | handled; may reclaim |
| `unconfirmed` | no | no | never | always, pending reconciliation |

- `unconfirmed` is deliberately not terminal: an ambiguous provider outcome
  stays visible for reconciliation and is never automatically re-sent.
- `cancelled` is only reachable before a provider write claim; once a write can
  be in flight, cancellation must not promise remote deletion.
- `ChunkIntake.Expired(now)` only expires `receiving` intake at or after its
  pinned deadline. Queued, transferring, verified, unconfirmed, and terminal
  intake never expire by the intake clock.
- `ChunkIntake.RetainsChunks(now)` is true for receiving intake before expiry and
  unconditionally true for queued, transferring, and unconfirmed intake. Only
  terminal intake that has been handled may release chunks. Unknown statuses
  fail closed and retain chunks.

## Non-goals in this phase

Persistence, status transitions, claim/lease acquisition, queue dispatch,
provider I/O, cleanup commands, and the exact handoff key belong to later
slices. Until those exist, nothing here is mounted or scheduled.
