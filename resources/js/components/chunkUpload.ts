/**
 * Pure browser chunk-upload controller, deliberately not imported by any page
 * yet. It stages one File into the proxy chunk intake:
 *
 *   PUT  /clouds/{connection}/items/uploads/{upload}/chunks/{index}
 *        application/octet-stream, exact body length, X-Chunk-SHA256 (lowercase hex)
 *   POST /clouds/{connection}/items/uploads/{upload}/chunks/finish  {}
 *   GET  /clouds/{connection}/items/uploads/{upload}/chunks
 *
 * The server reserves a proxy reservation through the existing
 * `POST /clouds/{connection}/items/uploads` contract. This controller requires
 * the returned transport to be `proxy`: it never falls back to multipart, to
 * the legacy `/items/upload` route, or to a provider/signed-URL transport.
 *
 * Safety rules:
 * - a chunk is retried only as the same index with the same bytes and digest,
 *   because staging is idempotent; a server "already staged" 200 is success;
 * - 404/409/410 and every other definitive chunk rejection stop immediately;
 * - finish is sent at most once per attempt and is never retried; an unknown or
 *   ambiguous finish result marks the intake `unconfirmed` and offers an
 *   explicit status check instead;
 * - cancel is local-only (the backend has no chunk release route yet), may be
 *   requested only before finish, and stops later chunk/finish writes;
 * - XSRF tokens and signed URLs are never stored in controller state.
 *
 * The chunk SHA-256 is computed over the exact bytes sent. `Content-Length` is
 * not set by script: it is a forbidden browser header, and an exact ArrayBuffer
 * body already produces the exact length the ingress requires.
 */

export const CHUNK_SIZE = 8 * 1024 * 1024;
export const CHUNK_SHA256_HEADER = 'X-Chunk-SHA256';

const RESERVE_MAX = 128;
const NAME_MAX_BYTES = 1024;
const CONTENT_TYPE_MAX_BYTES = 255;
const ISO_TIMESTAMP = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?Z$/u;
const SHA256_HEX = /^[0-9a-f]{64}$/u;

export type ChunkUploadStatus =
    | 'receiving'
    | 'queued'
    | 'transferring'
    | 'verified'
    | 'cancelled'
    | 'failed'
    | 'unconfirmed';

export type ChunkUploadPhase = 'idle' | 'reserving' | 'uploading' | 'finishing' | ChunkUploadStatus;

export type ChunkPhase = 'idle' | 'reserve' | 'chunk' | 'finish' | 'status' | 'cancel';

export type ChunkUploadErrorCode =
    | 'session'
    | 'request'
    | 'invalid_input'
    | 'invalid_file'
    | 'invalid_response'
    | 'invalid_state'
    | 'unsupported_transport'
    | 'conflict'
    | 'not_found'
    | 'expired'
    | 'completed'
    | 'aborted'
    | 'unavailable'
    | 'invalid'
    | 'too_large'
    | 'unsupported_media_type'
    | 'length_required'
    | 'chunk_failed'
    | 'chunk_rejected'
    | 'finish_rejected'
    | 'transfer_failed';

export type ChunkUploadError = {
    code: ChunkUploadErrorCode;
    phase: ChunkPhase;
    status: number | null;
};

export type ChunkReservation = {
    id: number;
    transport: 'proxy';
    name: string;
    parentId: number | null;
    sizeBytes: number;
    contentType: string;
    expiresAtMs: number;
    completionDeadlineMs: number;
};

export type ChunkUploadOutcome =
    | { kind: 'verified' }
    | { kind: 'handed_off'; status: 'receiving' | 'queued' | 'transferring' }
    | { kind: 'cancelled' }
    | { kind: 'unconfirmed'; error: ChunkUploadError | null; canCheckStatus: true }
    | { kind: 'failed'; error: ChunkUploadError; canCheckStatus: boolean }
    | { kind: 'ambiguous'; error: ChunkUploadError; canCheckStatus: boolean };

export type ChunkUploadState = {
    phase: ChunkUploadPhase;
    reservation: ChunkReservation | null;
    status: ChunkUploadStatus | null;
    chunkCount: number;
    // Chunks the controller has successfully staged (200/201) for this attempt.
    chunksStaged: number;
    outcome: ChunkUploadOutcome | null;
};

/**
 * What the controller will do right now. `checkStatus`/`pollStatus` are offered
 * whenever a reservation exists and the attempt is not locally terminal;
 * `cancel` is offered only before a finish request was sent.
 */
export type ChunkUploadActions = {
    start: boolean;
    checkStatus: boolean;
    pollStatus: boolean;
    cancel: boolean;
};

export type StartChunkUploadInput = {
    file: File;
    parentId?: number | null;
    name?: string;
    contentType?: string;
};

export type ChunkUploadOptions = {
    connectionId: number;
    fetchImpl?: typeof fetch;
    xsrfToken?: () => string | null;
    now?: () => number;
    idempotencyKey?: () => string;
    /** Must return the lowercase hex SHA-256 of the exact bytes. */
    digest?: (bytes: ArrayBuffer) => Promise<string>;
    /** Bounded retries of one failed chunk; defaults to 3 total attempts. */
    maxChunkAttempts?: number;
    retryDelayMs?: number;
    sleep?: (milliseconds: number) => Promise<void>;
};

type NormalizedInput = {
    file: File;
    name: string;
    contentType: string;
    parentId: number | null;
    sizeBytes: number;
};

type ErrorOptions = {
    ambiguous?: boolean;
    retryable?: boolean;
    terminal?: boolean;
};

class ChunkProtocolError extends Error {
    readonly code: ChunkUploadErrorCode;
    readonly phase: ChunkPhase;
    readonly status: number | null;
    readonly ambiguous: boolean;
    readonly retryable: boolean;
    readonly terminal: boolean;

    constructor(
        code: ChunkUploadErrorCode,
        phase: ChunkPhase,
        status: number | null = null,
        options: ErrorOptions = {},
    ) {
        super(code);
        this.name = 'ChunkProtocolError';
        this.code = code;
        this.phase = phase;
        this.status = status;
        this.ambiguous = options.ambiguous ?? false;
        this.retryable = options.retryable ?? false;
        this.terminal = options.terminal ?? !this.retryable;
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

function chunkCountFor(sizeBytes: number) {
    return Math.ceil(sizeBytes / CHUNK_SIZE);
}

function statusOf(value: unknown): ChunkUploadStatus | null {
    switch (value) {
        case 'receiving':
        case 'queued':
        case 'transferring':
        case 'verified':
        case 'cancelled':
        case 'failed':
        case 'unconfirmed':
            return value;
        default:
            return null;
    }
}

function codeForStatus(status: number): ChunkUploadErrorCode {
    if (status === 401 || status === 419) return 'session';
    if (status === 404) return 'not_found';
    if (status === 409) return 'conflict';
    if (status === 410) return 'expired';
    if (status === 411) return 'length_required';
    if (status === 413) return 'too_large';
    if (status === 415) return 'unsupported_media_type';
    if (status === 422) return 'invalid';
    if (status >= 500) return 'unavailable';

    return 'request';
}

function normalizeInput(value: StartChunkUploadInput, connectionId: number): NormalizedInput {
    if (!isPositiveId(connectionId)) throw new ChunkProtocolError('invalid_input', 'reserve');
    if (!isRecord(value) || !isRecord(value.file)) throw new ChunkProtocolError('invalid_file', 'reserve');
    const file = value.file as File;
    if (
        typeof file.name !== 'string' ||
        typeof file.size !== 'number' ||
        typeof file.slice !== 'function' ||
        !isNonNegativeSize(file.size)
    ) {
        throw new ChunkProtocolError('invalid_file', 'reserve');
    }
    if (file.name.trim() === '' || utf8Length(file.name) > NAME_MAX_BYTES) {
        throw new ChunkProtocolError('invalid_file', 'reserve');
    }
    const name = value.name ?? file.name;
    if (typeof name !== 'string' || name.trim() === '' || utf8Length(name) > NAME_MAX_BYTES) {
        throw new ChunkProtocolError('invalid_file', 'reserve');
    }
    const contentType = value.contentType ?? (file.type === '' ? 'application/octet-stream' : file.type);
    if (
        typeof contentType !== 'string' ||
        contentType.trim() === '' ||
        utf8Length(contentType) > CONTENT_TYPE_MAX_BYTES
    ) {
        throw new ChunkProtocolError('invalid_input', 'reserve');
    }
    const parentId = value.parentId ?? null;
    if (parentId !== null && !isPositiveId(parentId)) throw new ChunkProtocolError('invalid_input', 'reserve');

    return { file, name, contentType, parentId, sizeBytes: file.size };
}

type ReservationParse = { kind: 'ok'; reservation: ChunkReservation } | { kind: 'unsupported' } | { kind: 'invalid' };

function parseReservation(body: unknown, expected: NormalizedInput): ReservationParse {
    const upload = isRecord(body) && isRecord(body.upload) ? body.upload : null;
    if (!upload) return { kind: 'invalid' };
    if (upload.transport === 'multipart') return { kind: 'unsupported' };
    if (upload.transport !== 'proxy') return { kind: 'invalid' };
    if (!isPositiveId(upload.id)) return { kind: 'invalid' };
    if (upload.status !== 'pending') return { kind: 'invalid' };
    if (typeof upload.name !== 'string' || upload.name !== expected.name) return { kind: 'invalid' };
    if (upload.parent_id !== null && !isPositiveId(upload.parent_id)) return { kind: 'invalid' };
    const parentId = upload.parent_id as number | null;
    if (parentId !== expected.parentId) return { kind: 'invalid' };
    if (upload.size_bytes !== expected.sizeBytes || !isNonNegativeSize(upload.size_bytes)) {
        return { kind: 'invalid' };
    }
    if (typeof upload.content_type !== 'string' || upload.content_type !== expected.contentType) {
        return { kind: 'invalid' };
    }
    if (upload.part_size !== undefined && upload.part_size !== null) return { kind: 'invalid' };
    if (upload.part_count !== undefined && upload.part_count !== null) return { kind: 'invalid' };
    const expiresAtMs = parseTimestamp(upload.expires_at);
    const completionDeadlineMs = parseTimestamp(upload.completion_deadline);
    if (expiresAtMs === null || completionDeadlineMs === null || completionDeadlineMs < expiresAtMs) {
        return { kind: 'invalid' };
    }

    return {
        kind: 'ok',
        reservation: {
            id: upload.id,
            transport: 'proxy',
            name: upload.name,
            parentId,
            sizeBytes: upload.size_bytes,
            contentType: upload.content_type,
            expiresAtMs,
            completionDeadlineMs,
        },
    };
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

async function defaultDigest(bytes: ArrayBuffer): Promise<string> {
    const digest = await crypto.subtle.digest('SHA-256', bytes);

    return Array.from(new Uint8Array(digest), (byte) => byte.toString(16).padStart(2, '0')).join('');
}

function defaultIdempotencyKey(): string {
    return crypto.randomUUID();
}

function defaultSleep(milliseconds: number): Promise<void> {
    return new Promise((resolve) => setTimeout(resolve, milliseconds));
}

function idleState(): ChunkUploadState {
    return { phase: 'idle', reservation: null, status: null, chunkCount: 0, chunksStaged: 0, outcome: null };
}

function parseStatusBody(body: unknown): ChunkUploadStatus | null {
    if (!isRecord(body)) return null;

    return statusOf(body.status);
}

export class ChunkUploadController {
    private state: ChunkUploadState = idleState();
    private readonly listeners = new Set<() => void>();
    private readonly connectionId: number;
    private readonly fetchImpl: typeof fetch;
    private readonly tokenProvider: () => string | null;
    private readonly clock: () => number;
    private readonly keyFactory: () => string;
    private readonly digest: (bytes: ArrayBuffer) => Promise<string>;
    private readonly maxChunkAttempts: number;
    private readonly retryDelayMs: number;
    private readonly sleep: (milliseconds: number) => Promise<void>;
    private generation = 0;
    private busyEpoch: number | null = null;
    private finishAttempted = false;
    private cancelled = false;

    constructor(options: ChunkUploadOptions) {
        this.connectionId = options.connectionId;
        this.fetchImpl = options.fetchImpl ?? fetch;
        this.tokenProvider = options.xsrfToken ?? readXsrfToken;
        this.clock = options.now ?? Date.now;
        this.keyFactory = options.idempotencyKey ?? defaultIdempotencyKey;
        this.digest = options.digest ?? defaultDigest;
        this.maxChunkAttempts = Math.max(1, Math.floor(options.maxChunkAttempts ?? 3));
        this.retryDelayMs = Math.max(0, options.retryDelayMs ?? 0);
        this.sleep = options.sleep ?? defaultSleep;
    }

    getState = (): ChunkUploadState => this.state;

    subscribe = (listener: () => void): (() => void) => {
        this.listeners.add(listener);

        return () => {
            this.listeners.delete(listener);
        };
    };

    actions = (): ChunkUploadActions => {
        const busy = this.busyEpoch !== null;
        const { phase, reservation } = this.state;
        const observing = reservation !== null && !busy && phase !== 'cancelled' && phase !== 'verified';

        return {
            start:
                !busy &&
                (phase === 'idle' ||
                    phase === 'cancelled' ||
                    phase === 'verified' ||
                    (phase === 'failed' && reservation === null)),
            checkStatus: observing,
            pollStatus: observing,
            cancel: !this.finishAttempted && (phase === 'reserving' || phase === 'uploading'),
        };
    };

    /**
     * Runs one upload attempt: reserve, stage every exact chunk in order, then
     * finish once. A chunk is only retried as the same index with identical
     * bytes. No fallback transport, no finish retry, no global retry.
     */
    start = async (value: StartChunkUploadInput): Promise<ChunkUploadOutcome> => {
        if (this.busyEpoch !== null || !this.actions().start) {
            return this.failureOutcome(new ChunkProtocolError('invalid_state', 'reserve'));
        }

        let input: NormalizedInput;
        let key: string;
        try {
            input = normalizeInput(value, this.connectionId);
            key = this.keyFactory();
            if (typeof key !== 'string' || key === '' || utf8Length(key) > RESERVE_MAX) {
                throw new ChunkProtocolError('invalid_input', 'reserve');
            }
        } catch (error) {
            const failure = this.failureOutcome(error);
            this.replaceState({
                phase: 'failed',
                reservation: null,
                status: null,
                chunkCount: 0,
                chunksStaged: 0,
                outcome: failure,
            });

            return failure;
        }

        this.cancelled = false;
        this.finishAttempted = false;
        const epoch = ++this.generation;
        this.busyEpoch = epoch;
        this.replaceState({
            phase: 'reserving',
            reservation: null,
            status: null,
            chunkCount: chunkCountFor(input.sizeBytes),
            chunksStaged: 0,
            outcome: null,
        });

        try {
            await this.run(input, key, epoch);
        } catch (error) {
            if (this.generation === epoch) this.settleFailure(error);
        } finally {
            if (this.busyEpoch === epoch) this.busyEpoch = null;
        }

        return this.currentOutcome(epoch);
    };

    /**
     * One explicit read of the durable intake status. This is the only action
     * offered after an ambiguous finish: finish itself is never re-sent.
     */
    checkStatus = async (): Promise<ChunkUploadOutcome> => {
        if (this.busyEpoch !== null) return this.failureOutcome(new ChunkProtocolError('invalid_state', 'status'));
        const reservation = this.state.reservation;
        if (!reservation || this.state.phase === 'cancelled' || this.state.phase === 'verified') {
            return this.failureOutcome(new ChunkProtocolError('invalid_state', 'status'));
        }

        this.busyEpoch = ++this.generation;
        try {
            return await this.refreshStatus(reservation);
        } finally {
            this.busyEpoch = null;
        }
    };

    /**
     * Polls the status view until it is terminal or the bounded attempt budget
     * is exhausted. It never sends finish and never a chunk write.
     */
    pollStatus = async (options: { attempts?: number; intervalMs?: number } = {}): Promise<ChunkUploadOutcome> => {
        if (this.busyEpoch !== null) return this.failureOutcome(new ChunkProtocolError('invalid_state', 'status'));
        const reservation = this.state.reservation;
        if (!reservation || this.state.phase === 'cancelled' || this.state.phase === 'verified') {
            return this.failureOutcome(new ChunkProtocolError('invalid_state', 'status'));
        }

        const attempts = Math.max(1, Math.floor(options.attempts ?? 6));
        const interval = Math.max(0, options.intervalMs ?? 1000);
        this.busyEpoch = ++this.generation;
        try {
            let outcome = await this.refreshStatus(reservation);
            for (let attempt = 1; attempt < attempts; attempt += 1) {
                if (!this.statusPending()) break;
                await this.sleep(interval);
                outcome = await this.refreshStatus(reservation);
            }

            return outcome;
        } finally {
            this.busyEpoch = null;
        }
    };

    /**
     * Explicit local cancellation before finish. The backend has no durable
     * chunk-cancel route yet, so this only stops later chunk/finish writes and
     * marks the attempt cancelled; it never sends a DELETE or a provider write.
     * Once finish was sent, cancellation is refused because the handoff cannot
     * be undone by the browser.
     */
    cancel = (): Promise<ChunkUploadOutcome> => {
        if (this.state.phase === 'cancelled') return Promise.resolve({ kind: 'cancelled' });
        if (!this.actions().cancel) {
            return Promise.resolve(this.failureOutcome(new ChunkProtocolError('invalid_state', 'cancel')));
        }

        this.cancelled = true;
        // Invalidate the in-flight attempt so a late response cannot write state
        // or send another chunk/finish request.
        this.generation += 1;
        this.replaceState({ ...this.state, phase: 'cancelled', status: null, outcome: { kind: 'cancelled' } });

        return Promise.resolve({ kind: 'cancelled' });
    };

    private async run(input: NormalizedInput, key: string, epoch: number) {
        const reservation = await this.reserve(input, key, epoch);
        if (this.stopped(epoch)) return;
        this.replaceState({
            phase: 'uploading',
            reservation,
            status: null,
            chunkCount: chunkCountFor(reservation.sizeBytes),
            chunksStaged: 0,
            outcome: null,
        });

        const file = input.file;
        for (let index = 0; index < this.state.chunkCount; index += 1) {
            if (this.stopped(epoch)) return;
            if (this.clock() >= reservation.expiresAtMs) throw new ChunkProtocolError('expired', 'chunk');

            const start = index * CHUNK_SIZE;
            const end = Math.min(start + CHUNK_SIZE, reservation.sizeBytes);
            const length = end - start;
            const slice = file.slice(start, end);
            if (slice.size !== length) throw new ChunkProtocolError('invalid_file', 'chunk');
            const bytes = await slice.arrayBuffer();
            if (this.stopped(epoch)) return;
            if (bytes.byteLength !== length) throw new ChunkProtocolError('invalid_file', 'chunk');

            const sha256 = await this.digest(bytes);
            if (this.stopped(epoch)) return;
            if (!SHA256_HEX.test(sha256)) throw new ChunkProtocolError('invalid_response', 'chunk');

            await this.putChunk(reservation, index, bytes, sha256, epoch);
            if (this.stopped(epoch)) return;
            this.replaceState({ ...this.state, chunksStaged: index + 1 });
        }

        if (this.stopped(epoch)) return;
        await this.finish(reservation, epoch);
    }

    private async reserve(input: NormalizedInput, key: string, epoch: number): Promise<ChunkReservation> {
        const payload: Record<string, unknown> = {
            name: input.name,
            size_bytes: input.sizeBytes,
            content_type: input.contentType,
            idempotency_key: key,
        };
        if (input.parentId !== null) payload.parent_id = input.parentId;

        const response = await this.request(
            `/clouds/${this.connectionId}/items/uploads`,
            { method: 'POST', body: JSON.stringify(payload), contentType: 'application/json' },
            'reserve',
            true,
        );
        if (this.stopped(epoch)) throw new ChunkProtocolError('invalid_state', 'reserve');
        if (response.status !== 201) throw await this.responseFailure(response, 'reserve');

        const parsed = parseReservation(await this.readJson(response), input);
        if (parsed.kind === 'unsupported') {
            throw new ChunkProtocolError('unsupported_transport', 'reserve', response.status, { terminal: true });
        }
        if (parsed.kind === 'invalid') {
            throw new ChunkProtocolError('invalid_response', 'reserve', response.status, {
                ambiguous: true,
                terminal: true,
            });
        }
        if (this.clock() >= parsed.reservation.expiresAtMs) {
            throw new ChunkProtocolError('expired', 'reserve', response.status);
        }

        return parsed.reservation;
    }

    private async putChunk(
        reservation: ChunkReservation,
        index: number,
        bytes: ArrayBuffer,
        sha256: string,
        epoch: number,
    ) {
        let lastError: ChunkProtocolError | null = null;
        for (let attempt = 1; attempt <= this.maxChunkAttempts; attempt += 1) {
            if (this.stopped(epoch)) return;
            try {
                const response = await this.request(
                    this.chunkPath(reservation, index),
                    {
                        method: 'PUT',
                        body: bytes,
                        contentType: 'application/octet-stream',
                        headers: { [CHUNK_SHA256_HEADER]: sha256 },
                    },
                    'chunk',
                    true,
                );
                if (this.stopped(epoch)) return;
                if (response.ok) {
                    await this.acceptChunk(response, index, bytes.byteLength, sha256);
                    return;
                }
                const error = await this.responseFailure(response, 'chunk');
                if (error.terminal) throw error;
                lastError = error;
            } catch (error) {
                if (this.stopped(epoch)) return;
                const protocol = this.asProtocol(error, 'chunk');
                if (protocol.terminal || !protocol.retryable) throw protocol;
                lastError = protocol;
            }
            if (attempt < this.maxChunkAttempts && this.retryDelayMs > 0) {
                await this.sleep(this.retryDelayMs);
                if (this.stopped(epoch)) return;
            }
        }

        // The last request may have reached the spool, so the failure is honest
        // about being ambiguous, but this controller never re-sends finish or a
        // chunk write beyond its bounded per-chunk attempts.
        throw new ChunkProtocolError('chunk_failed', 'chunk', lastError?.status ?? null, {
            ambiguous: lastError?.ambiguous ?? true,
        });
    }

    private async acceptChunk(response: Response, index: number, length: number, sha256: string) {
        const body = await this.readJson(response);
        if (!isRecord(body)) return;
        if (typeof body.index === 'number' && body.index !== index) {
            throw new ChunkProtocolError('invalid_response', 'chunk', response.status);
        }
        if (typeof body.length === 'number' && body.length !== length) {
            throw new ChunkProtocolError('invalid_response', 'chunk', response.status);
        }
        if (typeof body.sha256 === 'string' && body.sha256 !== sha256) {
            throw new ChunkProtocolError('invalid_response', 'chunk', response.status);
        }
    }

    private async finish(reservation: ChunkReservation, epoch: number) {
        if (this.stopped(epoch)) return;
        this.finishAttempted = true;
        this.replaceState({ ...this.state, phase: 'finishing', status: null, outcome: null });

        let response: Response;
        try {
            response = await this.request(
                `${this.chunkPath(reservation, '')}/finish`,
                { method: 'POST', body: '{}', contentType: 'application/json' },
                'finish',
                true,
            );
        } catch (error) {
            if (this.stopped(epoch)) return;
            const protocol = this.asProtocol(error, 'finish');
            // A request rejected before it was sent (for example a missing
            // session token) is definitive: it must not be reported as an
            // unconfirmed handoff.
            if (protocol.terminal && !protocol.ambiguous) {
                this.settleFailure(protocol);
                return;
            }
            this.markUnconfirmed(protocol);
            return;
        }
        if (this.stopped(epoch)) return;

        if (response.ok) {
            const status = parseStatusBody(await this.readJson(response));
            if (!status) {
                this.markUnconfirmed(
                    new ChunkProtocolError('invalid_response', 'finish', response.status, {
                        ambiguous: true,
                        terminal: true,
                    }),
                );
                return;
            }
            this.applyStatus(status, reservation, null);

            return;
        }

        const error = await this.responseFailure(response, 'finish');
        if (error.ambiguous) {
            this.markUnconfirmed(error);
            return;
        }
        this.settleFailure(error);
    }

    private async refreshStatus(reservation: ChunkReservation): Promise<ChunkUploadOutcome> {
        let response: Response;
        try {
            response = await this.request(this.chunkPath(reservation, ''), { method: 'GET' }, 'status', false);
        } catch (error) {
            return this.statusFailureOutcome(error);
        }
        if (!response.ok) return this.statusFailureOutcome(await this.responseFailure(response, 'status'));

        const status = parseStatusBody(await this.readJson(response));
        if (!status) {
            return this.statusFailureOutcome(
                new ChunkProtocolError('invalid_response', 'status', response.status, { terminal: true }),
            );
        }
        this.applyStatus(status, reservation, null);

        return this.state.outcome as ChunkUploadOutcome;
    }

    private applyStatus(status: ChunkUploadStatus, reservation: ChunkReservation, error: ChunkUploadError | null) {
        const base = { reservation, status, chunkCount: this.state.chunkCount, chunksStaged: this.state.chunksStaged };
        switch (status) {
            case 'verified':
                this.replaceState({ ...base, phase: 'verified', outcome: { kind: 'verified' } });
                return;
            case 'cancelled':
                this.replaceState({ ...base, phase: 'cancelled', outcome: { kind: 'cancelled' } });
                return;
            case 'failed':
                this.replaceState({
                    ...base,
                    phase: 'failed',
                    outcome: {
                        kind: 'failed',
                        error: { code: 'transfer_failed', phase: 'status', status: null },
                        canCheckStatus: true,
                    },
                });
                return;
            case 'unconfirmed':
                this.replaceState({
                    ...base,
                    phase: 'unconfirmed',
                    outcome: { kind: 'unconfirmed', error, canCheckStatus: true },
                });
                return;
            default:
                this.replaceState({ ...base, phase: status, outcome: { kind: 'handed_off', status } });
        }
    }

    private markUnconfirmed(error: ChunkProtocolError) {
        this.replaceState({
            ...this.state,
            phase: 'unconfirmed',
            status: 'unconfirmed',
            outcome: {
                kind: 'unconfirmed',
                error: { code: error.code, phase: error.phase, status: error.status },
                canCheckStatus: true,
            },
        });
    }

    private statusFailureOutcome(error: unknown): ChunkUploadOutcome {
        const protocol = this.asProtocol(error, 'status');
        const failure = { code: protocol.code, phase: protocol.phase, status: protocol.status };
        if (this.state.status === 'unconfirmed' || this.state.phase === 'unconfirmed') {
            return { kind: 'unconfirmed', error: failure, canCheckStatus: true };
        }

        return { kind: 'failed', error: failure, canCheckStatus: true };
    }

    private async request(
        path: string,
        init: { method: string; body?: BodyInit; contentType?: string; headers?: Record<string, string> },
        phase: ChunkPhase,
        ambiguousNetwork: boolean,
    ): Promise<Response> {
        const token = this.tokenProvider();
        if (typeof token !== 'string' || token.trim() === '') {
            throw new ChunkProtocolError('session', phase, null, { terminal: true });
        }
        const headers: Record<string, string> = {
            Accept: 'application/json',
            'X-XSRF-TOKEN': token.trim(),
            ...init.headers,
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
            throw new ChunkProtocolError('request', phase, null, {
                ambiguous: ambiguousNetwork,
                retryable: phase === 'chunk',
            });
        }
    }

    private async responseFailure(response: Response, phase: ChunkPhase): Promise<ChunkProtocolError> {
        const retryable =
            phase === 'chunk' && (response.status === 408 || response.status === 429 || response.status >= 500);
        const body = await this.readJson(response);
        let code = codeForStatus(response.status);
        if (isRecord(body) && typeof body.code === 'string' && isErrorCode(body.code)) code = body.code;

        return new ChunkProtocolError(code, phase, response.status, {
            // A finish request that timed out after being sent may have been
            // handed off even though the response was lost.
            ambiguous: response.status >= 500 || (phase === 'finish' && response.status === 408),
            retryable,
            terminal: !retryable,
        });
    }

    private chunkPath(reservation: ChunkReservation, suffix: string | number) {
        const tail = suffix === '' ? '' : `/${suffix}`;

        return `/clouds/${this.connectionId}/items/uploads/${reservation.id}/chunks${tail}`;
    }

    private async readJson(response: Response): Promise<unknown> {
        try {
            return await response.json();
        } catch {
            return null;
        }
    }

    private stopped(epoch: number) {
        return this.generation !== epoch || this.cancelled;
    }

    private statusPending() {
        return (
            this.state.phase !== 'cancelled' &&
            this.state.phase !== 'verified' &&
            this.state.phase !== 'failed' &&
            this.state.status !== 'cancelled' &&
            this.state.status !== 'verified' &&
            this.state.status !== 'failed'
        );
    }

    private settleFailure(error: unknown) {
        const protocol = this.asProtocol(error, 'chunk');
        this.replaceState({ ...this.state, phase: 'failed', outcome: this.failureOutcome(protocol) });
    }

    private failureOutcome(error: unknown): ChunkUploadOutcome {
        const protocol = this.asProtocol(error, 'idle');
        const failure = { code: protocol.code, phase: protocol.phase, status: protocol.status };
        if (protocol.ambiguous) return { kind: 'ambiguous', error: failure, canCheckStatus: false };

        return { kind: 'failed', error: failure, canCheckStatus: false };
    }

    private asProtocol(error: unknown, fallbackPhase: ChunkPhase): ChunkProtocolError {
        return error instanceof ChunkProtocolError
            ? error
            : new ChunkProtocolError('invalid_response', fallbackPhase, null, { terminal: true });
    }

    private currentOutcome(epoch: number): ChunkUploadOutcome {
        if (this.state.outcome) return this.state.outcome;
        if (this.generation !== epoch && this.state.phase === 'cancelled') return { kind: 'cancelled' };

        return this.failureOutcome(new ChunkProtocolError('invalid_state', 'idle'));
    }

    private replaceState(state: ChunkUploadState) {
        this.state = state;
        for (const listener of this.listeners) listener();
    }
}

const errorCodes = new Set<ChunkUploadErrorCode>([
    'session',
    'request',
    'invalid_input',
    'invalid_file',
    'invalid_response',
    'invalid_state',
    'unsupported_transport',
    'conflict',
    'not_found',
    'expired',
    'completed',
    'aborted',
    'unavailable',
    'invalid',
    'too_large',
    'unsupported_media_type',
    'length_required',
    'chunk_failed',
    'chunk_rejected',
    'finish_rejected',
    'transfer_failed',
]);

function isErrorCode(value: string): value is ChunkUploadErrorCode {
    return errorCodes.has(value as ChunkUploadErrorCode);
}
