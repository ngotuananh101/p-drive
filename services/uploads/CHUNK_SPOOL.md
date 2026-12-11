# Private chunk spool contract

Status: first slice of plan Task 2. `services/uploads/chunk_spool.go` implements
the local staging primitive; `chunk_spool_test.go` covers it without a database,
HTTP server, provider, network, or installed dependency. **This slice does not
add a route, migration, handler, worker, job, schedule, or cleanup command.**

## Responsibility

The spool receives exact chunks of one proxy upload, verifies each chunk, and
publishes it in private local storage. It knows only an opaque upload token and a
declared total size. It does **not** know ownership, destination, provider,
credentials, upload status, or expiry: the caller must validate those before
calling `Stage`, and must pass the pinned declared size.

The spool is not a cache for provider objects and must never delete or mutate a
cloud object. It stores only local intake bytes.

## API

| API | Contract |
| --- | --- |
| `NewChunkSpool(root)` | Opens an already-created private root. Deployment must create the root and make its parent entry durable; the spool never creates the root or its ancestors. The root must be a real app-owned directory with mode `0700`, off the public tree, shared by web and worker. |
| `Close()` | Releases the root directory handle. |
| `NewUploadID()` | Returns a 128-bit opaque token: 32 lowercase hex characters, safe as one path component. Generate it with the reservation; never derive it from a user, connection, file name, or provider reference. |
| `ValidUploadID(id)` | Accepts exactly 32 lowercase hex characters. Path separators, `..`, uppercase, names, and other lengths are rejected. |
| `ChunkCount(size)` | Zero for an empty file; otherwise `ceil(size / 8 MiB)`. Negative sizes are invalid. |
| `ChunkLength(size, index)` | Exact length of a zero-based index. Every but the last is `MaxChunkBytes` (8 MiB); the last is the remainder. |
| `Stage(ctx, StageChunkRequest)` | Writes one exact chunk, verifies length and SHA-256, then publishes atomically without replacement. Repeating identical bytes is idempotent; different bytes are a conflict. |
| `Open(uploadID, index)` | Returns a published chunk for the worker. Does not re-hash; `Stage` verified the digest before publish. |
| `CleanupTemps(uploadID, olderThan)` | Removes interrupted temporary files older than the cutoff. Never removes published chunks and never traverses symlinked or non-private directories. |

`StageChunkRequest` carries `UploadID`, pinned `SizeBytes`, zero-based `Index`,
the expected `SHA256` (64 lowercase hex), and `Body`. `StagedChunk` reports
`Length`, `SHA256`, and whether the chunk was already staged.

## On-disk layout

```
<root>/<upload-id>/<index>.chunk
<root>/<upload-id>/.tmp/chunk-*.part
```

- Deployment creates the root with mode `0700` and makes the root's parent
  directory entry durable. The spool refuses a missing, non-directory,
  non-private, or symlinked root and never creates the root chain. Upload and
  temp directories are created or tightened to `0700`; chunk and temp files are
  `0600`.
- The upload token is one validated path component. No user, connection, file,
  or provider name is ever part of a path.
- Published chunk files are named only by decimal zero-based index.
- Temporary files are always removed on success, framing failure, digest
  failure, read failure, filesystem failure, and any other return path.
- All spool filesystem operations use an `os.Root` rooted at the verified root.
  The root, upload directory, temp directory, and final chunk path are checked
  with `Lstat` and rejected if they are symlinks or the wrong kind of entry;
  they are not followed.

## Durability and trust assumptions

- The root must already exist on durable storage and be owned by the app user.
  Its parent/ancestor directories are trusted: they must not be attacker-writable
  or renameable, and their entries must already be durable. The spool verifies
  the final root component (real directory, mode `0700`, not a symlink) and
  opens it with `os.OpenRoot`; it also confirms with `os.SameFile` that the
  opened handle is the directory it inspected. It does not verify ACLs or the
  ownership of every ancestor.
- Every `Stage` that can report success syncs the root directory itself after
  verifying the upload directory, even when that directory already existed or
  was created by a concurrent `Stage`. A root-sync failure returns
  `ErrChunkStorage` and leaves the shared upload directory in place; a retry
  reuses it and syncs the root again. The spool does not delete shared upload or
  temp directories when a sync fails, because another request may own them.
- When a new `.tmp` directory is created, the upload directory is synced before
  any chunk data is read. A failed creation sync leaves `.tmp` in place for
  retry. The successful final publish or identical-`EEXIST` sync of the upload
  directory also makes the `.tmp` entry durable before success is reported.
- The upload and temp directories must be real directories with mode `0700`;
  existing broader modes are tightened. Symlinked upload/temp directories are
  rejected, not traversed.
- A final chunk path must be a regular file. A symlink or other non-regular
  entry at that path is rejected as `ErrChunkStorage` before the body is read.
- `os.Root` confines path resolution to the root and blocks symlinks that escape
  it, but deployment filesystem permissions remain the boundary against a
  privileged local attacker who can replace trusted ancestors or mutate the root
  after it is opened.

## Chunk framing

- Exactly 8 MiB (`MaxChunkBytes`) for every chunk except the last.
- The last chunk may be shorter; a zero-byte file has no chunks.
- There is no total file-size cap in the spool, no per-user or per-connection
  quota, and no pDrive-wide cap. The only bounds are `int64`, the declared size,
  and actual local disk capacity. Provider limits belong to the provider layer.
- `Stage` reads at most the expected length plus enough to detect an overlong
  body. A short or long body is rejected before publish.
- SHA-256 is computed while writing the temporary file and compared with the
  request before publish. The digest is not accepted as metadata after the fact.

## Stage semantics and failures

1. Validate the upload token, declared size, index, digest shape, and body.
2. Reject a symlinked or non-regular final chunk path before reading the body.
3. Ensure the upload and `.tmp` directories are real private directories. Sync the
   root after verifying the upload directory on every `Stage`, not only when this
   `Stage` created it. Sync the upload directory after creating `.tmp`. On a sync
   failure return `ErrChunkStorage` without deleting the shared directory; a retry
   can reuse it.
4. Write the body to a unique temp file, enforcing the exact expected length.
5. Hash the written bytes and require the exact expected SHA-256.
6. Sync and close the temp file.
7. Publish with `Root.Link(temp, final)`, which is an atomic no-replace create on
   the same filesystem; an existing chunk is never overwritten.
8. On `EEXIST`, read the existing regular file and compare its exact length and
   digest. Different content returns `ErrChunkConflict` and leaves the existing
   chunk untouched. Identical content is an idempotent retry, but the upload
   directory is synced again before success is reported.
9. Sync the upload directory after a new publish. A storage error after a
   successful link leaves a complete chunk; retrying the same bytes is
   idempotent and re-syncs the publish directory.

Temporary files are removed by `defer` on every exit path. A process killed
mid-write can leave a `.tmp/chunk-*.part` file; `CleanupTemps` removes such files
once they are older than the caller's cutoff. The cutoff must be longer than the
maximum staging request deadline (30 seconds) plus clock skew, for example ten
minutes, so a live write is not removed. A live regular file's mtime advances as
it is written; a stalled writer longer than the cutoff remains the caller's
risk, which is why the cutoff must include a generous margin. Cleanup refuses
symlinked or non-private upload/temp directories, ignores symlink directory
entries, removes only regular `chunk-*.part` files directly inside `.tmp`, and
never touches `<index>.chunk` published files.

## Errors

| Error | Meaning | Suggested HTTP mapping |
| --- | --- | --- |
| `ErrInvalidChunk` | Malformed token, size, index, digest shape, or missing body | `400` (or `404` if an unknown upload token is hidden by the ownership lookup) |
| `ErrChunkLength` | Body not exactly the expected chunk length | `400`; `413` when the declared chunk exceeds 8 MiB |
| `ErrChunkDigest` | Body SHA-256 differs from the request | `422` or `400` |
| `ErrChunkConflict` | This index is already published with different bytes | `409` |
| `ErrChunkBody` | Body read failed or the client disconnected | `400`/client-abort; never retry the same bytes server-side |
| `ErrChunkStorage` | Local filesystem failure, untrusted/non-private directory, or symlinked spool path; partial temp removed | `503` |
| `ErrChunkStorageFull` | Local filesystem reports exhaustion (`ENOSPC`/`EDQUOT`); also satisfies `errors.Is(err, ErrChunkStorage)` | `507` |
| `ErrChunkNotFound` | `Open` for a chunk that is not published | Internal/worker; an incomplete intake is not ready |

A new publish should return success; `AlreadyStaged` should return success too
(for example `201` versus `204`, or a JSON body with `already_staged`).

## DB and HTTP follow-up

### Reservation and migration

- Add an opaque spool token column (for example `chunk_token`/`spool_token`) to
  the upload reservation row, unique and indexed. Generate it with
  `NewUploadID()` when the reservation is created, after ownership, destination,
  connection state, and exact declared size have been validated under the
  existing connection lock.
- Keep `size_bytes`, transport `proxy`, parent/destination pinning, and upload
  state on the reservation. Never reconstruct the spool path from a file name,
  user ID, connection ID, provider reference, or reservation number.
- Accept chunks only for an owned, live proxy reservation in the receiving
  state. A zero-byte upload has zero chunks and must not create a spool file.
- The migration and any DB writes require their own approval. This slice adds
  neither. Legacy `max_upload_bytes` values remain inert and do not bound the
  spool.

### Route and request contract

Proposed route (not mounted by this slice):

```
PUT /clouds/{connection}/items/uploads/{upload}/chunks/{index}
```

Before reading the body, the handler must:

- authenticate and authorize the owner of `{connection}` and `{upload}`;
- confirm the reservation is a live proxy intake whose pinned size and
  destination are still valid;
- resolve `{upload}` to the opaque spool token without using user/file names in
  the path (the URL identifier may remain a reservation ID, but the spool token
  itself must be opaque);
- parse `{index}` as a zero-based integer and compute the expected length with
  `ChunkLength(pinnedSize, index)`;
- require `Content-Type: application/octet-stream`, reject multipart and JSON
  parsing, reject chunked transfer, and require `Content-Length` equal to the
  expected length (never trust or infer it from the body);
- require a `X-Chunk-SHA256` (name to be finalized with the route) containing 64
  lowercase hex characters;
- reject a declared chunk larger than `MaxChunkBytes` with `413` before reading;
- enforce a 30-second actual read deadline on the raw body, not merely a
  detached handler timeout, and keep the existing pre-auth parsing limits. Only
  an authenticated, owned chunk request may acquire its bounded raw read.

Call `Stage(r.Context(), ...)`. The handler should also wrap the body so it
cannot exceed the expected length plus one byte. Do not mount the route until
the read deadline and durable staging are ready, per the approved plan.

Status handling: new or identical retry succeeds; same index with a different
digest is `409`; framing and digest failures are client errors; storage
exhaustion is `507` and other local storage failures are `503`; the request must
not fall back to a provider write or a different spool root.

### Handoff, worker, and cleanup

- Finalize only after every index in `0..ChunkCount(size)-1` exists and the sum
  of `ChunkLength` equals the pinned size. The worker reads chunks in order with
  `Open`, bounded RAM, and no second full copy; `Stage` already verified each
  chunk digest.
- The durable handoff, job claim, provider write, and status machine belong to
  plan Task 3. This spool does not enqueue work and does not write the database.
- Unfinished intake expires after 24 hours. Do not expire or clean chunks under
  a queued or running job. After verified terminal handling or intake expiry,
  reclaim the upload directory with a future `Discard`-style operation that
  first proves no live work owns it. `CleanupTemps` is only for interrupted
  temporary files and is safe to repeat.
- Local cancellation before a provider write claim may discard the spool; once a
  provider write can be in flight, cancellation must not promise remote deletion.
- No cleanup schedule or command is registered in this slice.

## Security and operational notes

- The spool root must be private, off the public tree, and on a filesystem shared
  by web and worker. Deployment creates it as an app-owned real directory with
  mode `0700` and makes its parent entry durable. The spool does not create the
  root or ancestors, and it rejects a missing, non-private, non-directory, or
  symlinked root. The root's ancestors are trusted not to be attacker-writable or
  renameable; ACLs and ancestor ownership are deployment responsibilities.
- Upload and temp directories are real `0700` directories. Symlinked root,
  upload, `.tmp`, or final chunk paths are rejected with `ErrChunkStorage`; they
  are never followed. Final chunks are always regular files. A sync failure
  never deletes a shared upload or temp directory; retries reuse it, and a
  successful publish or identical-`EEXIST` retry re-syncs the upload directory
  before success.
- `CleanupTemps` only traverses a real private `.tmp` directory, ignores symlink
  entries, removes only regular `chunk-*.part` files directly inside it, and
  never removes `<index>.chunk` published files. Its cutoff must exceed the
  maximum staging request deadline plus clock skew; zero is rejected.
- Upload tokens are unpredictable 128-bit values. The DB lookup must scope by
  owner; a valid-looking token alone is not authorization.
- Staging is fail-closed: an overlong, short, unhashed, mis-hashed, conflicting,
  or partially written chunk is never published.
- The spool reports local storage exhaustion separately from provider limits.
  It does not impose a total-size cap, and it does not silently discard bytes.

## Verification in this slice

DB-free, offline tests cover: 8 MiB geometry and no total cap; exact length and
SHA-256; malformed tokens, indices, and digests; private modes and path
traversal rejection; existing durable private-root requirements; root/upload/
`.tmp`/final symlink rejection; directory sync ordering and failure at root,
upload, publish, and identical-EEXIST retry points; root sync for already-present
upload directories and concurrent mkdir losers; leftover-directory retry;
atomic no-replace conflict behavior; identical sequential and concurrent retries;
differing concurrent content; local storage failures; interrupted body reads with
temp cleanup; and stale-temp cleanup that ignores non-temporary names, rejects
broad/symlinked directories, and leaves published chunks intact.
