/**
 * Pure direct-upload controller, deliberately not imported by any page or route
 * yet. It is the transport/orchestration layer for a future upload UI.
 *
 * Wire contract: `docs/superpowers/evidence/2026-12-10-upload-api/CONTRACT.md`
 * with the approved round-one corrections that this controller relies on:
 *
 * - finalize is always `POST .../finalize` with `{}` for both transports;
 *   the server lists provider parts authoritatively and validates them itself;
 * - the browser never needs or reports part ETags (the approved CORS rule does
 *   not expose ETag), so no ETag response header is read;
 * - multipart finalize may complete from the authoritative listing, while a
 *   proxy finalize is readback-only (the proxy body route performs the one
 *   write);
 * - every same-origin request carries XSRF, every signed provider PUT is HTTPS,
 *   uses only the server-signed allowlisted headers, and omits credentials and
 *   referrers.
 *
 * Safety rules: no automatic retry of writes, no fallback transport, at most one
 * body/PUT per attempt, explicit cancel only, a stable idempotency key per
 * attempt, and an honest ambiguous outcome. Only an ambiguous completion request
 * (proxy content or finalize) offers an explicit readback reconcile; a part
 * failure or definitive error never does. State is in memory only; signed URLs
 * and XSRF tokens are never stored in state or outcomes.
 */

export type UploadTransport = 'multipart' | 'proxy';

export type UploadPhase = 'reserve' | 'part' | 'content' | 'finalize' | 'cancel';

export type UploadOutcomePhase = 'reserve' | 'part' | 'content' | 'finalize' | 'cancel' | 'idle';

export type UploadErrorCode =
    | 'session'
    | 'request'
    | 'invalid_input'
    | 'invalid_file'
    | 'invalid_state'
    | 'invalid_response'
    | 'part_rejected'
    | 'invalid_request'
    | 'not_found'
    | 'inactive'
    | 'reconnect'
    | 'uploads_pending'
    | 'folder_work_pending'
    | 'destination_pending'
    | 'idempotency_conflict'
    | 'completed'
    | 'aborted'
    | 'session_missing'
    | 'initiation_required'
    | 'initiation_pending'
    | 'session_conflict'
    | 'completion_pending'
    | 'completion_not_allowed'
    | 'part_mismatch'
    | 'metadata_mismatch'
    | 'parent_stale'
    | 'conflict'
    | 'destination_exists'
    | 'object_not_found'
    | 'direct_upload_disabled'
    | 'too_large'
    | 'expired'
    | 'unsupported_transport'
    | 'invalid'
    | 'invalid_part'
    | 'content_length_mismatch'
    | 'unsupported_media_type'
    | 'ambiguous'
    | 'conditional_unsupported'
    | 'completion_rejected'
    | 'unavailable'
    | 'upload_failed';

export type UploadReservation = {
    id: number;
    transport: UploadTransport;
    status: 'pending' | 'completed';
    name: string;
    parentId: number | null;
    sizeBytes: number;
    contentType: string;
    expiresAtMs: number;
    completionDeadlineMs: number;
    partSize: number | null;
    partCount: number | null;
};

export type UploadItem = {
    id: number;
    parentId: number | null;
    kind: 'file';
    name: string;
    mimeType: string;
    sizeBytes: number;
    remoteModifiedAt: string | null;
    indexedAt: string;
};

export type UploadError = {
    code: UploadErrorCode;
    phase: UploadOutcomePhase;
    status: number | null;
};

export type UploadOutcome =
    | { kind: 'completed'; item: UploadItem; alreadyCompleted: boolean }
    | { kind: 'cancelled' }
    | {
          kind: 'failed';
          error: UploadError;
          canRetryReserve: boolean;
          canReconcile: boolean;
      }
    | {
          kind: 'ambiguous';
          error: UploadError;
          canRetryReserve: boolean;
          canReconcile: boolean;
      };

export type UploadControllerState = {
    phase: 'idle' | 'reserving' | 'uploading' | 'finalizing' | 'completed' | 'cancelled' | 'failed' | 'ambiguous';
    reservation: UploadReservation | null;
    outcome: UploadOutcome | null;
};

export type StartUploadInput = {
    file: File;
    parentId?: number | null;
    name?: string;
    contentType?: string;
};

/**
 * What the controller will actually do right now. Each flag mirrors the exact
 * precondition of the corresponding explicit method: `cancel` is false once a
 * cancellation is in flight, once the reservation is already terminal, or after
 * a definitive cancel failure (so a dead DELETE is never offered); `reconcile`
 * requires a completion request that was actually sent and a still-ambiguous
 * state; `retryReserve` requires an unresolved keyed attempt with no reservation.
 */
export type UploadActionAvailability = {
    start: boolean;
    retryReserve: boolean;
    reconcile: boolean;
    cancel: boolean;
};

export type UploadControllerOptions = {
    connectionId: number;
    fetchImpl?: typeof fetch;
    xsrfToken?: () => string | null;
    now?: () => number;
    idempotencyKey?: () => string;
};

const RESERVE_MAX = 128;
const NAME_MAX_BYTES = 1024;
const CONTENT_TYPE_MAX_BYTES = 255;
const URL_MAX_LENGTH = 8192;
const HEADER_VALUE_MAX = 1024;
const ISO_TIMESTAMP = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?Z$/u;
const ALLOWED_SIGNED_HEADERS = new Set(['content-type']);

const knownCodes = new Set<UploadErrorCode>([
    'session',
    'request',
    'invalid_input',
    'invalid_file',
    'invalid_state',
    'invalid_response',
    'part_rejected',
    'invalid_request',
    'not_found',
    'inactive',
    'reconnect',
    'uploads_pending',
    'folder_work_pending',
    'destination_pending',
    'idempotency_conflict',
    'completed',
    'aborted',
    'session_missing',
    'initiation_required',
    'initiation_pending',
    'session_conflict',
    'completion_pending',
    'completion_not_allowed',
    'part_mismatch',
    'metadata_mismatch',
    'parent_stale',
    'conflict',
    'destination_exists',
    'object_not_found',
    'direct_upload_disabled',
    'too_large',
    'expired',
    'unsupported_transport',
    'invalid',
    'invalid_part',
    'content_length_mismatch',
    'unsupported_media_type',
    'ambiguous',
    'conditional_unsupported',
    'completion_rejected',
    'unavailable',
    'upload_failed',
]);

type NormalizedInput = {
    // Nulled once the attempt can no longer write a body (terminal or no-write
    // failure). Pinned unresolved attempts keep their reservation/key metadata.
    file: File | null;
    name: string;
    contentType: string;
    parentId: number | null;
    sizeBytes: number;
};

type UploadFailureOutcome = Extract<UploadOutcome, { kind: 'failed' | 'ambiguous' }>;

type Attempt = {
    input: NormalizedInput;
    key: string;
    reservation: UploadReservation | null;
    completionAttempted: boolean;
    cancelState: 'none' | 'ambiguous' | 'failed' | 'cancelled';
    lastCancelFailure: UploadFailureOutcome | null;
    // Set only for a proven terminal reservation; the state/outcome stay truthful.
    resolved: boolean;
};

type ProtocolOptions = {
    ambiguous?: boolean;
    canRetryReserve?: boolean;
    canReconcile?: boolean;
};

class UploadProtocolError extends Error {
    readonly code: UploadErrorCode;
    readonly phase: UploadOutcomePhase;
    readonly status: number | null;
    readonly ambiguous: boolean;
    readonly canRetryReserve: boolean;
    readonly canReconcile: boolean;

    constructor(
        code: UploadErrorCode,
        phase: UploadOutcomePhase,
        status: number | null = null,
        options: ProtocolOptions = {},
    ) {
        super(code);
        this.name = 'UploadProtocolError';
        this.code = code;
        this.phase = phase;
        this.status = status;
        this.ambiguous = options.ambiguous ?? false;
        this.canRetryReserve = options.canRetryReserve ?? false;
        this.canReconcile = options.canReconcile ?? false;
    }
}

function isRecord(value: unknown): value is Record<string, unknown> {
    return typeof value === 'object' && value !== null && !Array.isArray(value);
}

function isPositiveId(value: unknown): value is number {
    return typeof value === 'number' && Number.isSafeInteger(value) && value > 0;
}

function isNonNegativeSize(value: unknown): value is number {
    return typeof value === 'number' && Number.isSafeInteger(value) && value >= 0;
}

function utf8Length(value: string) {
    return new TextEncoder().encode(value).byteLength;
}

function parseTimestamp(value: unknown): number | null {
    if (typeof value !== 'string' || value.length > 64 || !ISO_TIMESTAMP.test(value)) return null;
    const parsed = Date.parse(value);

    return Number.isFinite(parsed) ? parsed : null;
}

function readErrorCode(body: unknown): UploadErrorCode | null {
    if (isRecord(body) && typeof body.code === 'string' && knownCodes.has(body.code as UploadErrorCode)) {
        return body.code as UploadErrorCode;
    }

    return null;
}

function parseReservation(
    value: unknown,
    status: UploadReservation['status'],
    expected: { name: string; parentId: number | null; sizeBytes: number; contentType: string },
): UploadReservation | null {
    if (!isRecord(value)) return null;
    const { id, transport, status: actualStatus, name, parent_id, size_bytes, content_type } = value;
    if (!isPositiveId(id)) return null;
    if (transport !== 'multipart' && transport !== 'proxy') return null;
    if (actualStatus !== status) return null;
    if (typeof name !== 'string' || name !== expected.name) return null;
    if (utf8Length(name) > NAME_MAX_BYTES) return null;
    if (parent_id !== null && !isPositiveId(parent_id)) return null;
    const parentId = parent_id as number | null;
    if (parentId !== expected.parentId) return null;
    if (size_bytes !== expected.sizeBytes || !isNonNegativeSize(size_bytes)) return null;
    if (typeof content_type !== 'string' || content_type !== expected.contentType) return null;
    if (utf8Length(content_type) > CONTENT_TYPE_MAX_BYTES) return null;
    const expiresAtMs = parseTimestamp(value.expires_at);
    const completionDeadlineMs = parseTimestamp(value.completion_deadline);
    if (expiresAtMs === null || completionDeadlineMs === null) return null;
    if (completionDeadlineMs < expiresAtMs) return null;

    if (transport === 'multipart') {
        const partSize = value.part_size;
        const partCount = value.part_count;
        if (!isPositiveId(partSize) || !isPositiveId(partCount)) return null;
        if (size_bytes <= 0) return null;
        const expectedCount = Math.ceil(size_bytes / partSize);
        if (partCount !== expectedCount) return null;
        if ((partCount - 1) * partSize >= size_bytes) return null;
        return {
            id,
            transport,
            status,
            name,
            parentId,
            sizeBytes: size_bytes,
            contentType: content_type,
            expiresAtMs,
            completionDeadlineMs,
            partSize,
            partCount,
        };
    }

    if (value.part_size !== undefined && value.part_size !== null) return null;
    if (value.part_count !== undefined && value.part_count !== null) return null;

    return {
        id,
        transport,
        status,
        name,
        parentId,
        sizeBytes: size_bytes,
        contentType: content_type,
        expiresAtMs,
        completionDeadlineMs,
        partSize: null,
        partCount: null,
    };
}

function parseItem(value: unknown, reservation: UploadReservation): UploadItem | null {
    if (!isRecord(value)) return null;
    const { id, parent_id, kind, name, mime_type, size_bytes, remote_modified_at, indexed_at } = value;
    if (!isPositiveId(id)) return null;
    if (parent_id !== reservation.parentId) return null;
    const parentId = reservation.parentId;
    if (kind !== 'file') return null;
    if (typeof name !== 'string' || name !== reservation.name) return null;
    if (typeof mime_type !== 'string' || mime_type !== reservation.contentType) return null;
    if (size_bytes !== reservation.sizeBytes || !isNonNegativeSize(size_bytes)) return null;
    if (
        remote_modified_at !== null &&
        (typeof remote_modified_at !== 'string' || parseTimestamp(remote_modified_at) === null)
    )
        return null;
    if (parseTimestamp(indexed_at) === null) return null;

    return {
        id,
        parentId,
        kind,
        name,
        mimeType: mime_type,
        sizeBytes: size_bytes,
        remoteModifiedAt: remote_modified_at,
        indexedAt: indexed_at as string,
    };
}

function parseCompletion(
    body: unknown,
    reservation: UploadReservation,
): { item: UploadItem; alreadyCompleted: boolean } | null {
    if (!isRecord(body) || body.status !== 'completed') return null;
    if (typeof body.already_completed !== 'boolean') return null;
    const upload = parseReservation(body.upload, 'completed', reservation);
    if (!upload) return null;
    if (
        upload.id !== reservation.id ||
        upload.transport !== reservation.transport ||
        upload.expiresAtMs !== reservation.expiresAtMs ||
        upload.completionDeadlineMs !== reservation.completionDeadlineMs ||
        upload.partSize !== reservation.partSize ||
        upload.partCount !== reservation.partCount
    ) {
        return null;
    }
    const item = parseItem(body.item, upload);
    if (!item) return null;

    return { item, alreadyCompleted: body.already_completed };
}

function parseSignedUrl(value: unknown): URL | null {
    if (typeof value !== 'string' || value.length === 0 || value.length > URL_MAX_LENGTH) return null;
    let url: URL;
    try {
        url = new URL(value);
    } catch {
        return null;
    }
    if (url.protocol !== 'https:') return null;
    if (url.username !== '' || url.password !== '') return null;
    if (url.hostname === '') return null;

    return url;
}

function parseSignedHeaders(
    value: unknown,
): { headers: Record<string, string>; entries: Array<[string, string]> } | null {
    if (!isRecord(value)) return null;
    const headers: Record<string, string> = {};
    const entries: Array<[string, string]> = [];
    const seen = new Set<string>();
    for (const [rawName, rawValue] of Object.entries(value)) {
        const name = rawName.toLowerCase();
        if (!ALLOWED_SIGNED_HEADERS.has(name)) return null;
        if (seen.has(name)) return null;
        if (typeof rawValue !== 'string' || rawValue === '' || rawValue.length > HEADER_VALUE_MAX) return null;
        if (/[\r\n]/u.test(rawValue)) return null;
        seen.add(name);
        headers[rawName] = rawValue;
        entries.push([rawName, rawValue]);
    }

    return { headers, entries };
}

function parseSignedPart(
    body: unknown,
    partNumber: number,
    reservation: UploadReservation,
    now: number,
): { url: string; headers: Record<string, string>; expiresAtMs: number } | null {
    if (!isRecord(body) || !isRecord(body.part)) return null;
    const part = body.part;
    if (part.part_number !== partNumber) return null;
    const url = parseSignedUrl(part.url);
    if (!url) return null;
    const headers = parseSignedHeaders(part.headers);
    if (!headers) return null;
    const expiresAtMs = parseTimestamp(part.expires_at);
    if (expiresAtMs === null) return null;
    if (expiresAtMs <= now) return null;
    // The contract caps a part capability at the credential and reservation
    // expiry. A capability outliving the reservation is not accepted.
    if (expiresAtMs > reservation.expiresAtMs) return null;

    return { url: url.href, headers: headers.headers, expiresAtMs };
}

function parseCancel(body: unknown, reservation: UploadReservation): boolean {
    if (!isRecord(body) || body.status !== 'aborted' || !isRecord(body.upload)) return false;

    return (
        body.upload.id === reservation.id &&
        body.upload.transport === reservation.transport &&
        body.upload.status === 'aborted'
    );
}

function normalizeInput(value: StartUploadInput, connectionId: number): NormalizedInput {
    if (!isPositiveId(connectionId)) throw new UploadProtocolError('invalid_input', 'reserve');
    if (!isRecord(value) || !isRecord(value.file)) throw new UploadProtocolError('invalid_file', 'reserve');
    const file = value.file as File;
    if (
        typeof file.name !== 'string' ||
        typeof file.name.length !== 'number' ||
        typeof file.slice !== 'function' ||
        !isNonNegativeSize(file.size)
    ) {
        throw new UploadProtocolError('invalid_file', 'reserve');
    }
    if (file.name.trim() === '' || utf8Length(file.name) > NAME_MAX_BYTES) {
        throw new UploadProtocolError('invalid_file', 'reserve');
    }
    const name = value.name ?? file.name;
    if (typeof name !== 'string' || name.trim() === '' || utf8Length(name) > NAME_MAX_BYTES) {
        throw new UploadProtocolError('invalid_file', 'reserve');
    }
    const contentType = value.contentType ?? (file.type === '' ? 'application/octet-stream' : file.type);
    if (
        typeof contentType !== 'string' ||
        contentType.trim() === '' ||
        utf8Length(contentType) > CONTENT_TYPE_MAX_BYTES
    ) {
        throw new UploadProtocolError('invalid_input', 'reserve');
    }
    const parentId = value.parentId ?? null;
    if (parentId !== null && !isPositiveId(parentId)) throw new UploadProtocolError('invalid_input', 'reserve');

    return { file, name, contentType, parentId, sizeBytes: file.size };
}

export function xsrfTokenFromCookie(cookie: string): string | null {
    const item = cookie.split('; ').find((entry) => entry.startsWith('XSRF-TOKEN='));
    if (!item) return null;
    try {
        const token = decodeURIComponent(item.slice('XSRF-TOKEN='.length));

        return token.trim() === '' ? null : token;
    } catch {
        return null;
    }
}

export function readXsrfToken(): string | null {
    if (typeof document === 'undefined') return null;

    return xsrfTokenFromCookie(document.cookie);
}

function defaultIdempotencyKey(): string {
    return crypto.randomUUID();
}

function idleState(): UploadControllerState {
    return { phase: 'idle', reservation: null, outcome: null };
}

/**
 * Same-origin JSON body for reserve/parts/finalize.
 *
 * The proxy body is a File and the browser therefore generates the exact
 * `Content-Length` itself; setting it (or Host) from script is both forbidden
 * and untrustworthy. XSRF is added to every same-origin request, including the
 * raw body route, and redirects fail closed instead of being followed.
 */
export class UploadController {
    private state: UploadControllerState = idleState();
    private readonly listeners = new Set<() => void>();
    private readonly connectionId: number;
    private readonly fetchImpl: typeof fetch;
    private readonly tokenProvider: () => string | null;
    private readonly clock: () => number;
    private readonly keyFactory: () => string;
    private generation = 0;
    private busyEpoch: number | null = null;
    private cancelTask: Promise<UploadOutcome> | null = null;
    private attempt: Attempt | null = null;

    constructor(options: UploadControllerOptions) {
        this.connectionId = options.connectionId;
        this.fetchImpl = options.fetchImpl ?? fetch;
        this.tokenProvider = options.xsrfToken ?? readXsrfToken;
        this.clock = options.now ?? Date.now;
        this.keyFactory = options.idempotencyKey ?? defaultIdempotencyKey;
    }

    getState = (): UploadControllerState => this.state;

    subscribe = (listener: () => void): (() => void) => {
        this.listeners.add(listener);

        return () => {
            this.listeners.delete(listener);
        };
    };

    /**
     * Reads the actionable surface without mutating state or sending anything.
     * The dialog renders these flags verbatim instead of re-deriving them.
     */
    actions = (): UploadActionAvailability => {
        const busy = this.busyEpoch !== null;
        const attempt = this.attempt;
        const last = this.state.outcome;
        const reservation = attempt?.reservation ?? null;
        const cancelable =
            this.cancelTask === null &&
            this.state.phase !== 'cancelled' &&
            this.state.phase !== 'completed' &&
            reservation !== null &&
            !(attempt?.cancelState === 'failed' && attempt?.lastCancelFailure != null);

        return {
            start: !busy && !this.unresolvedAttempt(),
            retryReserve:
                !busy &&
                attempt !== null &&
                reservation === null &&
                last !== null &&
                last.kind === 'ambiguous' &&
                last.canRetryReserve,
            reconcile:
                !busy &&
                attempt !== null &&
                reservation !== null &&
                attempt.completionAttempted &&
                this.state.phase === 'ambiguous' &&
                last !== null &&
                last.kind === 'ambiguous' &&
                last.canReconcile,
            cancel: cancelable,
        };
    };

    /**
     * Starts one attempt. Any unresolved attempt owns its idempotency key,
     * including an ambiguous reserve that has no upload ID yet. A new start is
     * refused without a request or key replacement; only retryReserve (same key)
     * or cancel can resolve that attempt. There is no automatic retry/fallback.
     */
    start = async (value: StartUploadInput): Promise<UploadOutcome> => {
        if (this.busyEpoch !== null || this.unresolvedAttempt()) {
            return this.failure(new UploadProtocolError('invalid_state', 'reserve'));
        }

        let input: NormalizedInput;
        let key: string;
        try {
            input = normalizeInput(value, this.connectionId);
            key = this.keyFactory();
            if (typeof key !== 'string' || key === '' || utf8Length(key) > RESERVE_MAX) {
                throw new UploadProtocolError('invalid_input', 'reserve');
            }
        } catch (error) {
            const failure = this.failure(error);
            this.attempt = null;
            this.setState({ phase: 'failed', reservation: null, outcome: failure });

            return failure;
        }

        const attempt: Attempt = {
            input,
            key,
            reservation: null,
            completionAttempted: false,
            cancelState: 'none',
            lastCancelFailure: null,
            resolved: false,
        };
        this.attempt = attempt;
        const epoch = ++this.generation;
        this.busyEpoch = epoch;
        this.setState({ phase: 'reserving', reservation: null, outcome: null });

        try {
            await this.runAttempt(attempt, epoch);
        } finally {
            if (this.busyEpoch === epoch) this.busyEpoch = null;
        }

        return this.currentOutcome(epoch);
    };

    /**
     * The only safe repeat of a write: the reserve request itself, with the same
     * per-attempt idempotency key. It is offered only after an ambiguous reserve
     * that produced no reservation. Body/part/finalize writes are never retried.
     */
    retryReserve = async (): Promise<UploadOutcome> => {
        if (this.busyEpoch !== null) return this.failure(new UploadProtocolError('invalid_state', 'reserve'));
        const attempt = this.attempt;
        const last = this.state.outcome;
        if (!attempt || attempt.reservation !== null || !last || last.kind !== 'ambiguous' || !last.canRetryReserve) {
            return this.failure(new UploadProtocolError('invalid_state', 'reserve'));
        }

        const epoch = ++this.generation;
        this.busyEpoch = epoch;
        this.setState({ phase: 'reserving', reservation: null, outcome: null });
        try {
            await this.runAttempt(attempt, epoch);
        } finally {
            if (this.busyEpoch === epoch) this.busyEpoch = null;
        }

        return this.currentOutcome(epoch);
    };

    /**
     * Explicit readback reconcile after an ambiguous *completion request*
     * (proxy content or finalize). Part failures and definitive errors are not
     * eligible, and `completionAttempted` is enforced again here. It only calls
     * finalize with `{}`; it never repeats a part PUT or body write.
     */
    reconcile = async (): Promise<UploadOutcome> => {
        if (this.busyEpoch !== null) return this.failure(new UploadProtocolError('invalid_state', 'finalize'));
        const attempt = this.attempt;
        const last = this.state.outcome;
        if (
            !attempt?.reservation ||
            !attempt.completionAttempted ||
            !last ||
            !('canReconcile' in last) ||
            !last.canReconcile ||
            this.state.phase !== 'ambiguous'
        ) {
            return this.failure(new UploadProtocolError('invalid_state', 'finalize'));
        }

        const epoch = ++this.generation;
        this.busyEpoch = epoch;
        this.setState({ phase: 'finalizing', reservation: attempt.reservation, outcome: last });
        try {
            const completion = await this.finalize(attempt, epoch);
            if (this.generation !== epoch) return this.currentOutcome(epoch);
            const outcome: UploadOutcome = {
                kind: 'completed',
                item: completion.item,
                alreadyCompleted: completion.alreadyCompleted,
            };
            this.setState({ phase: 'completed', reservation: attempt.reservation, outcome });
        } catch (error) {
            if (this.generation === epoch) this.settleFailure(attempt, error);
        } finally {
            if (this.busyEpoch === epoch) this.busyEpoch = null;
        }

        return this.currentOutcome(epoch);
    };

    /**
     * Explicit user cancellation. Nothing in this controller calls DELETE on its
     * own. A lost DELETE is ambiguous; calling cancel again is the only retry and
     * it targets the same reservation. A definitive cancel failure is retained
     * and never retried. A definitive terminal reservation (aborted/expired/
     * completed) releases the attempt so a new upload may start, while the state
     * keeps the truthful outcome and terminal reservation. Pending, lost, and
     * unknown outcomes never release it. Any in-flight upload result is
     * invalidated immediately so a late provider response cannot write state or
     * issue another request.
     */
    cancel = (): Promise<UploadOutcome> => {
        if (this.cancelTask) return this.cancelTask;
        if (this.state.phase === 'cancelled') return Promise.resolve({ kind: 'cancelled' });
        if (this.state.phase === 'completed') {
            return Promise.resolve(this.failure(new UploadProtocolError('completed', 'cancel')));
        }
        const attempt = this.attempt;
        if (!attempt?.reservation) {
            return Promise.resolve(this.failure(new UploadProtocolError('invalid_state', 'cancel')));
        }
        if (attempt.cancelState === 'failed' && attempt.lastCancelFailure) {
            return Promise.resolve(attempt.lastCancelFailure);
        }

        const epoch = ++this.generation;
        this.busyEpoch = epoch;
        const task = this.runCancel(attempt, epoch);
        this.cancelTask = task;
        void task.finally(() => {
            if (this.cancelTask === task) this.cancelTask = null;
            if (this.busyEpoch === epoch) this.busyEpoch = null;
        });

        return task;
    };

    private async runCancel(attempt: Attempt, epoch: number): Promise<UploadOutcome> {
        try {
            const reservation = attempt.reservation as UploadReservation;
            const response = await this.apiRequest(this.path(reservation, ''), { method: 'DELETE' }, 'cancel', true);
            if (response.status !== 200) throw await this.statusFailure(response, 'cancel');
            const body = await this.readJson(response);
            if (!parseCancel(body, reservation)) {
                throw new UploadProtocolError('invalid_response', 'cancel', response.status, {
                    ambiguous: true,
                });
            }
            if (this.generation !== epoch) return this.currentOutcome(epoch);
            attempt.cancelState = 'cancelled';
            attempt.lastCancelFailure = null;
            const outcome: UploadOutcome = { kind: 'cancelled' };
            this.setState({ phase: 'cancelled', reservation, outcome });
            this.releaseAttempt(attempt);
            this.releaseFile(attempt);

            return outcome;
        } catch (error) {
            if (this.generation !== epoch) return this.currentOutcome(epoch);
            const failure = this.failure(error);
            attempt.cancelState = failure.kind === 'ambiguous' ? 'ambiguous' : 'failed';
            attempt.lastCancelFailure = failure;
            this.setState({
                phase: failure.kind === 'ambiguous' ? 'ambiguous' : 'failed',
                reservation: attempt.reservation,
                outcome: failure,
            });
            this.releaseFile(attempt);
            if (
                failure.kind === 'failed' &&
                failure.error.phase === 'cancel' &&
                (failure.error.code === 'aborted' ||
                    failure.error.code === 'completed' ||
                    failure.error.code === 'expired')
            ) {
                this.releaseAttempt(attempt);
            }

            return failure;
        }
    }

    private async runAttempt(attempt: Attempt, epoch: number) {
        try {
            const reservation = await this.reserve(attempt, epoch);
            if (this.generation !== epoch) return;
            attempt.reservation = reservation;
            this.setState({ phase: 'uploading', reservation, outcome: null });

            const completion =
                reservation.transport === 'multipart'
                    ? await this.runMultipart(attempt, reservation, epoch)
                    : await this.runProxy(attempt, reservation, epoch);
            if (this.generation !== epoch) return;

            const outcome: UploadOutcome = {
                kind: 'completed',
                item: completion.item,
                alreadyCompleted: completion.alreadyCompleted,
            };
            this.setState({ phase: 'completed', reservation, outcome });
            this.releaseFile(attempt);
        } catch (error) {
            if (this.generation === epoch) this.settleFailure(attempt, error);
        }
    }

    private async reserve(attempt: Attempt, epoch: number): Promise<UploadReservation> {
        const input = attempt.input;
        const payload: Record<string, unknown> = {
            name: input.name,
            size_bytes: input.sizeBytes,
            content_type: input.contentType,
            idempotency_key: attempt.key,
        };
        if (input.parentId !== null) payload.parent_id = input.parentId;

        const response = await this.apiRequest(
            `/clouds/${this.connectionId}/items/uploads`,
            { method: 'POST', body: JSON.stringify(payload) },
            'reserve',
            true,
        );
        if (this.generation !== epoch) throw new UploadProtocolError('invalid_state', 'reserve');
        if (response.status !== 201) throw await this.statusFailure(response, 'reserve');
        const body = await this.readJson(response);
        const reservation = parseReservation(body && isRecord(body) ? body.upload : null, 'pending', input);
        if (!reservation) {
            throw new UploadProtocolError('invalid_response', 'reserve', response.status, {
                ambiguous: true,
                canRetryReserve: true,
            });
        }
        if (this.clock() >= reservation.expiresAtMs) {
            throw new UploadProtocolError('expired', 'reserve', response.status);
        }

        return reservation;
    }

    private async runMultipart(attempt: Attempt, reservation: UploadReservation, epoch: number) {
        const partSize = reservation.partSize as number;
        const partCount = reservation.partCount as number;
        for (let partNumber = 1; partNumber <= partCount; partNumber += 1) {
            if (this.generation !== epoch) throw new UploadProtocolError('invalid_state', 'part');
            if (this.clock() >= reservation.expiresAtMs) {
                throw new UploadProtocolError('expired', 'part');
            }

            const signed = await this.signPart(reservation, partNumber, epoch);
            if (this.generation !== epoch) throw new UploadProtocolError('invalid_state', 'part');
            if (this.clock() >= signed.expiresAtMs || this.clock() >= reservation.expiresAtMs) {
                throw new UploadProtocolError('expired', 'part');
            }

            const start = (partNumber - 1) * partSize;
            const end = Math.min(start + partSize, reservation.sizeBytes);
            const file = attempt.input.file;
            if (!file) throw new UploadProtocolError('invalid_state', 'part');
            const body = file.slice(start, end);
            if (body.size !== end - start) {
                throw new UploadProtocolError('invalid_file', 'part');
            }
            await this.putPart(signed, body, epoch);
        }

        return this.finalize(attempt, epoch);
    }

    private async signPart(
        reservation: UploadReservation,
        partNumber: number,
        epoch: number,
    ): Promise<{ url: string; headers: Record<string, string>; expiresAtMs: number }> {
        const response = await this.apiRequest(
            this.path(reservation, '/parts'),
            { method: 'POST', body: JSON.stringify({ part_number: partNumber }) },
            'part',
            true,
        );
        if (this.generation !== epoch) throw new UploadProtocolError('invalid_state', 'part');
        if (response.status !== 200) throw await this.statusFailure(response, 'part');
        const body = await this.readJson(response);
        const now = this.clock();
        const signed = parseSignedPart(body, partNumber, reservation, now);
        if (!signed) {
            throw new UploadProtocolError('invalid_response', 'part', response.status, {
                ambiguous: true,
            });
        }

        return signed;
    }

    private async putPart(
        signed: { url: string; headers: Record<string, string>; expiresAtMs: number },
        body: Blob,
        epoch: number,
    ) {
        let response: Response;
        try {
            response = await this.fetchImpl(signed.url, {
                method: 'PUT',
                body,
                headers: signed.headers,
                credentials: 'omit',
                referrerPolicy: 'no-referrer',
                redirect: 'error',
            });
        } catch {
            throw new UploadProtocolError('request', 'part', null, { ambiguous: true });
        }
        if (this.generation !== epoch) throw new UploadProtocolError('invalid_state', 'part');
        if (response.ok) return;

        const ambiguous = response.status >= 500 || response.status === 408;
        throw new UploadProtocolError(ambiguous ? 'ambiguous' : 'part_rejected', 'part', response.status, {
            ambiguous,
        });
    }

    private async runProxy(attempt: Attempt, reservation: UploadReservation, epoch: number) {
        if (this.clock() >= reservation.expiresAtMs) throw new UploadProtocolError('expired', 'content');
        const file = attempt.input.file;
        if (!file) throw new UploadProtocolError('invalid_state', 'content');
        attempt.completionAttempted = true;
        const response = await this.apiRequest(
            this.path(reservation, '/content'),
            {
                method: 'POST',
                body: file,
                contentType: 'application/octet-stream',
            },
            'content',
            true,
        );
        if (this.generation !== epoch) throw new UploadProtocolError('invalid_state', 'content');
        if (response.status !== 200) throw await this.statusFailure(response, 'content');
        const body = await this.readJson(response);
        const completion = parseCompletion(body, reservation);
        if (!completion) {
            throw new UploadProtocolError('invalid_response', 'content', response.status, {
                ambiguous: true,
                canReconcile: true,
            });
        }

        return completion;
    }

    private async finalize(attempt: Attempt, epoch: number) {
        const reservation = attempt.reservation as UploadReservation;
        if (this.clock() >= reservation.completionDeadlineMs) {
            throw new UploadProtocolError('expired', 'finalize');
        }

        this.setState({ phase: 'finalizing', reservation, outcome: this.state.outcome });
        attempt.completionAttempted = true;
        const response = await this.apiRequest(
            this.path(reservation, '/finalize'),
            { method: 'POST', body: '{}' },
            'finalize',
            true,
        );
        if (this.generation !== epoch) throw new UploadProtocolError('invalid_state', 'finalize');
        if (response.status !== 200) throw await this.statusFailure(response, 'finalize');
        const body = await this.readJson(response);
        const completion = parseCompletion(body, reservation);
        if (!completion) {
            throw new UploadProtocolError('invalid_response', 'finalize', response.status, {
                ambiguous: true,
                canReconcile: true,
            });
        }

        return completion;
    }

    private async apiRequest(
        path: string,
        init: { method: string; body?: BodyInit; contentType?: string },
        phase: UploadPhase,
        ambiguousNetwork: boolean,
    ): Promise<Response> {
        const token = this.tokenProvider();
        if (typeof token !== 'string' || token.trim() === '') {
            throw new UploadProtocolError('session', phase);
        }
        const headers: Record<string, string> = {
            Accept: 'application/json',
            'X-XSRF-TOKEN': token.trim(),
        };
        if (init.body !== undefined) headers['Content-Type'] = init.contentType ?? 'application/json';

        try {
            return await this.fetchImpl(path, {
                method: init.method,
                credentials: 'same-origin',
                redirect: 'error',
                headers,
                body: init.body,
            });
        } catch {
            throw new UploadProtocolError('request', phase, null, {
                ambiguous: ambiguousNetwork,
                canRetryReserve: phase === 'reserve' && ambiguousNetwork,
                canReconcile: ambiguousNetwork && (phase === 'content' || phase === 'finalize'),
            });
        }
    }

    private path(reservation: UploadReservation, suffix: string) {
        return `/clouds/${this.connectionId}/items/uploads/${reservation.id}${suffix}`;
    }

    private async readJson(response: Response): Promise<unknown> {
        try {
            return await response.json();
        } catch {
            return null;
        }
    }

    private async statusFailure(response: Response, phase: UploadPhase): Promise<UploadProtocolError> {
        const body = await this.readJson(response);
        let code = readErrorCode(body);
        if (!code) {
            if (response.status === 401 || response.status === 419) code = 'session';
            else if (response.status === 404) code = 'not_found';
            else if (response.status === 409) code = 'conflict';
            else if (response.status === 410) code = 'expired';
            else if (response.status === 411) code = 'invalid_request';
            else if (response.status === 413) code = 'too_large';
            else if (response.status === 415) code = 'unsupported_media_type';
            else if (response.status === 422) code = 'invalid';
            else if (response.status === 503) code = 'unavailable';
            else if (response.status >= 500) code = 'unavailable';
            else code = 'request';
        }

        const definitiveCompletion = code === 'conditional_unsupported' || code === 'completion_rejected';
        const ambiguous =
            !definitiveCompletion &&
            (code === 'ambiguous' ||
                code === 'completion_pending' ||
                (response.status >= 500 && response.status !== 503));

        return new UploadProtocolError(code, phase, response.status, {
            ambiguous,
            canRetryReserve: phase === 'reserve' && ambiguous,
            canReconcile: ambiguous && (phase === 'content' || phase === 'finalize'),
        });
    }

    private releaseAttempt(attempt: Attempt) {
        if (this.attempt === attempt) attempt.resolved = true;
    }

    /**
     * Drops the browser File once this attempt can no longer write a body while
     * keeping the attempt, reservation, and idempotency key for explicit cancel,
     * reconcile, or a later truthful start. A retryable ambiguous reserve keeps
     * its file because retryReserve will upload it.
     */
    private releaseFile(attempt: Attempt) {
        attempt.input.file = null;
    }

    private unresolvedAttempt(): boolean {
        if (!this.attempt || this.attempt.resolved) return false;
        if (this.state.phase === 'ambiguous') return true;

        return (
            this.attempt.reservation !== null && this.state.phase !== 'cancelled' && this.state.phase !== 'completed'
        );
    }

    private settleFailure(attempt: Attempt, error: unknown) {
        const failure = this.failure(error);
        this.setState({
            phase: failure.kind === 'ambiguous' ? 'ambiguous' : 'failed',
            reservation: attempt.reservation,
            outcome: failure,
        });
        const retryableReserve =
            failure.kind === 'ambiguous' && failure.canRetryReserve && attempt.reservation === null;
        if (!retryableReserve) this.releaseFile(attempt);
    }

    private failure(error: unknown): Extract<UploadOutcome, { kind: 'failed' | 'ambiguous' }> {
        const protocol =
            error instanceof UploadProtocolError ? error : new UploadProtocolError('upload_failed', 'reserve');
        const value = {
            error: { code: protocol.code, phase: protocol.phase, status: protocol.status },
            canRetryReserve: protocol.canRetryReserve,
            canReconcile: protocol.canReconcile,
        };

        return protocol.ambiguous ? { kind: 'ambiguous', ...value } : { kind: 'failed', ...value };
    }

    private async currentOutcome(epoch: number): Promise<UploadOutcome> {
        if (this.generation !== epoch) {
            if (this.cancelTask) return this.cancelTask;
            if (this.state.outcome) return this.state.outcome;

            return this.failure(new UploadProtocolError('invalid_state', 'idle'));
        }
        if (this.state.outcome) return this.state.outcome;

        return this.failure(new UploadProtocolError('invalid_state', 'idle'));
    }

    private setState(state: UploadControllerState) {
        this.state = state;
        for (const listener of this.listeners) listener();
    }
}
