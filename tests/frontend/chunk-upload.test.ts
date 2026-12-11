/// <reference types="node" />
import { createHash } from 'node:crypto';
import { expect, test } from 'vitest';
import {
    CHUNK_SIZE,
    ChunkUploadController,
    type ChunkUploadOptions,
    type ChunkUploadStatus,
} from '../../resources/js/components/chunkUpload';

const CONNECTION = 12;
const UPLOAD_ID = 7;
const NOW = Date.parse('2026-12-11T10:00:00Z');
const EXPIRES_AT = new Date(NOW + 60 * 60 * 1000).toISOString();
const COMPLETION_DEADLINE = new Date(NOW + 2 * 60 * 60 * 1000).toISOString();
const XSRF = 'test-xsrf-token';
const RESERVE_PATH = `/clouds/${CONNECTION}/items/uploads`;
const UPLOAD_PATH = `${RESERVE_PATH}/${UPLOAD_ID}`;
const FINISH_PATH = `${UPLOAD_PATH}/chunks/finish`;
const STATUS_PATH = `${UPLOAD_PATH}/chunks`;
const LEGACY_PATH = `/clouds/${CONNECTION}/items/upload`;

type FetchCall = { url: string; init: RequestInit };
type Handler = (call: FetchCall) => Response | Promise<Response>;

const chunkPath = (index: number) => `${UPLOAD_PATH}/chunks/${index}`;

function requestUrl(input: RequestInfo | URL) {
    if (typeof input === 'string') return input;
    if (input instanceof URL) return input.href;
    return input.url;
}

function jsonResponse(body: unknown, status = 200) {
    return new Response(JSON.stringify(body), {
        status,
        headers: { 'Content-Type': 'application/json' },
    });
}

function recordingFetch(handler: Handler) {
    const calls: FetchCall[] = [];
    const fetchImpl = (async (input: RequestInfo | URL, init: RequestInit = {}) => {
        const call = { url: requestUrl(input), init };
        calls.push(call);
        return handler(call);
    }) as typeof fetch;
    return { calls, fetchImpl };
}

function headersOf(call: FetchCall) {
    return new Headers(call.init.headers);
}

function jsonBody(call: FetchCall) {
    return typeof call.init.body === 'string' ? JSON.parse(call.init.body) : null;
}

function bytesOf(call: FetchCall): Buffer {
    const body = call.init.body;
    if (body instanceof ArrayBuffer) return Buffer.from(body);
    if (ArrayBuffer.isView(body)) return Buffer.from(body.buffer, body.byteOffset, body.byteLength);
    throw new Error('expected a byte body');
}

function sha256(bytes: Uint8Array) {
    return createHash('sha256').update(bytes).digest('hex');
}

function makeFile(size: number) {
    const bytes = Buffer.alloc(size);
    for (let index = 0; index < size; index += 1) bytes[index] = (index * 13 + 7) & 0xff;
    return {
        bytes,
        file: new File([bytes], 'report.bin', { type: 'application/octet-stream' }),
    };
}

function reserveBody(sizeBytes: number, overrides: Record<string, unknown> = {}) {
    return {
        upload: {
            id: UPLOAD_ID,
            transport: 'proxy',
            status: 'pending',
            name: 'report.bin',
            parent_id: null,
            size_bytes: sizeBytes,
            content_type: 'application/octet-stream',
            expires_at: EXPIRES_AT,
            completion_deadline: COMPLETION_DEADLINE,
            ...overrides,
        },
    };
}

function staged(index: number, bytes: Uint8Array, alreadyStaged = false) {
    return jsonResponse(
        { index, length: bytes.byteLength, sha256: sha256(bytes), already_staged: alreadyStaged },
        alreadyStaged ? 200 : 201,
    );
}

function setup(handler: Handler, overrides: Partial<ChunkUploadOptions> = {}) {
    const { calls, fetchImpl } = recordingFetch(handler);
    const controller = new ChunkUploadController({
        connectionId: CONNECTION,
        fetchImpl,
        xsrfToken: () => XSRF,
        now: () => NOW,
        idempotencyKey: () => 'idem-key',
        sleep: async () => {},
        ...overrides,
    });
    return { calls, controller };
}

function expectChunkSurface(calls: FetchCall[]) {
    for (const call of calls) {
        expect(call.url.startsWith(`/clouds/${CONNECTION}/`)).toBe(true);
        expect(call.url).not.toBe(LEGACY_PATH);
        expect(call.url).not.toMatch(/^https?:/u);
        expect(call.init.credentials).toBe('same-origin');
        expect(call.init.redirect).toBe('error');
        expect(headersOf(call).get('X-XSRF-TOKEN')).toBe(XSRF);
    }
}

function expectChunkRequest(call: FetchCall, expected: Uint8Array) {
    const bytes = bytesOf(call);
    expect(bytes.byteLength).toBe(expected.byteLength);
    expect(bytes.equals(Buffer.from(expected))).toBe(true);
    const headers = headersOf(call);
    expect(headers.get('Content-Type')).toBe('application/octet-stream');
    expect(headers.get('X-Chunk-SHA256')).toBe(sha256(expected));
    expect(headers.get('X-Chunk-SHA256')).toMatch(/^[0-9a-f]{64}$/u);
    // The browser computes Content-Length from the exact body and forbids script-set values.
    expect(headers.has('Content-Length')).toBe(false);
}

function deferred<T>() {
    let resolve!: (value: T) => void;
    const promise = new Promise<T>((done) => {
        resolve = done;
    });
    return { promise, resolve };
}

test('slices exact 8 MiB chunks with a short last chunk and per-chunk SHA-256', async () => {
    expect(CHUNK_SIZE).toBe(8 * 1024 * 1024);
    const { file, bytes } = makeFile(CHUNK_SIZE + 5);
    const chunk0 = bytes.subarray(0, CHUNK_SIZE);
    const chunk1 = bytes.subarray(CHUNK_SIZE);
    const { calls, controller } = setup((call) => {
        if (call.url === RESERVE_PATH && call.init.method === 'POST') return jsonResponse(reserveBody(file.size), 201);
        if (call.url === chunkPath(0) && call.init.method === 'PUT') return staged(0, chunk0);
        if (call.url === chunkPath(1) && call.init.method === 'PUT') return staged(1, chunk1);
        if (call.url === FINISH_PATH && call.init.method === 'POST') return jsonResponse({ status: 'queued' });
        throw new Error(`unexpected request ${call.init.method} ${call.url}`);
    });

    const outcome = await controller.start({ file });

    expect(outcome).toEqual({ kind: 'handed_off', status: 'queued' });

    const puts = calls.filter((call) => call.init.method === 'PUT');
    expect(puts.map((call) => call.url)).toEqual([chunkPath(0), chunkPath(1)]);
    expectChunkRequest(puts[0], chunk0);
    expectChunkRequest(puts[1], chunk1);
    expect(bytesOf(puts[1]).byteLength).toBe(5);

    const reserve = calls[0];
    expect(reserve.url).toBe(RESERVE_PATH);
    expect(jsonBody(reserve)).toEqual({
        name: 'report.bin',
        size_bytes: file.size,
        content_type: 'application/octet-stream',
        idempotency_key: 'idem-key',
    });

    const finishes = calls.filter((call) => call.url === FINISH_PATH);
    expect(finishes).toHaveLength(1);
    expect(finishes[0].init.body).toBe('{}');
    expect(headersOf(finishes[0]).get('Content-Type')).toBe('application/json');

    expect(controller.getState()).toMatchObject({
        phase: 'queued',
        status: 'queued',
        chunkCount: 2,
        chunksStaged: 2,
        reservation: { id: UPLOAD_ID, transport: 'proxy', sizeBytes: file.size },
    });
    expect(JSON.stringify(controller.getState())).not.toContain(XSRF);
    expectChunkSurface(calls);
});

test('zero-byte file sends no chunks and finishes once', async () => {
    const { file } = makeFile(0);
    const { calls, controller } = setup((call) => {
        if (call.url === RESERVE_PATH && call.init.method === 'POST') return jsonResponse(reserveBody(0), 201);
        if (call.url === FINISH_PATH && call.init.method === 'POST') return jsonResponse({ status: 'queued' });
        throw new Error(`unexpected request ${call.init.method} ${call.url}`);
    });

    const outcome = await controller.start({ file });

    expect(outcome).toEqual({ kind: 'handed_off', status: 'queued' });
    expect(calls.map((call) => `${call.init.method} ${call.url}`)).toEqual([
        `POST ${RESERVE_PATH}`,
        `POST ${FINISH_PATH}`,
    ]);
    expect(controller.getState()).toMatchObject({ chunkCount: 0, chunksStaged: 0, phase: 'queued' });
    expect(controller.getState().reservation?.sizeBytes).toBe(0);
});

test('refuses a multipart reservation instead of falling back to direct transport', async () => {
    const { file } = makeFile(4);
    const { calls, controller } = setup((call) => {
        if (call.url === RESERVE_PATH && call.init.method === 'POST')
            return jsonResponse(reserveBody(file.size, { transport: 'multipart' }), 201);
        throw new Error(`unexpected request ${call.init.method} ${call.url}`);
    });

    const outcome = await controller.start({ file });

    expect(outcome).toEqual({
        kind: 'failed',
        error: { code: 'unsupported_transport', phase: 'reserve', status: 201 },
        canCheckStatus: false,
    });
    expect(calls).toHaveLength(1);
    expect(controller.getState().phase).toBe('failed');
});

test('retries only the failed chunk with identical index and bytes', async () => {
    const { file, bytes } = makeFile(2 * CHUNK_SIZE + 3);
    const chunks = [0, 1, 2].map((index) =>
        bytes.subarray(index * CHUNK_SIZE, Math.min((index + 1) * CHUNK_SIZE, bytes.byteLength)),
    );
    let chunkOneAttempts = 0;
    const { calls, controller } = setup((call) => {
        if (call.url === RESERVE_PATH && call.init.method === 'POST') return jsonResponse(reserveBody(file.size), 201);
        if (call.url === FINISH_PATH && call.init.method === 'POST') return jsonResponse({ status: 'queued' });
        const match = /^\/clouds\/12\/items\/uploads\/7\/chunks\/(\d+)$/u.exec(call.url);
        if (call.init.method === 'PUT' && match) {
            const index = Number(match[1]);
            if (index === 1 && chunkOneAttempts === 0) {
                chunkOneAttempts += 1;
                return jsonResponse({ code: 'unavailable' }, 503);
            }
            return staged(index, chunks[index]);
        }
        throw new Error(`unexpected request ${call.init.method} ${call.url}`);
    });

    const outcome = await controller.start({ file });

    expect(outcome).toEqual({ kind: 'handed_off', status: 'queued' });
    const puts = calls.filter((call) => call.init.method === 'PUT');
    expect(puts.map((call) => call.url)).toEqual([chunkPath(0), chunkPath(1), chunkPath(1), chunkPath(2)]);
    expect(bytesOf(puts[1]).equals(bytesOf(puts[2]))).toBe(true);
    expect(headersOf(puts[1]).get('X-Chunk-SHA256')).toBe(headersOf(puts[2]).get('X-Chunk-SHA256'));
    expectChunkRequest(puts[1], chunks[1]);
    expectChunkRequest(puts[2], chunks[1]);
    expect(calls.filter((call) => call.url === FINISH_PATH)).toHaveLength(1);
});

test('treats an identical already-staged 200 as success', async () => {
    const { file, bytes } = makeFile(CHUNK_SIZE);
    const chunk = bytes.subarray(0, CHUNK_SIZE);
    const { calls, controller } = setup((call) => {
        if (call.url === RESERVE_PATH && call.init.method === 'POST') return jsonResponse(reserveBody(file.size), 201);
        if (call.url === chunkPath(0) && call.init.method === 'PUT') return staged(0, chunk, true);
        if (call.url === FINISH_PATH && call.init.method === 'POST') return jsonResponse({ status: 'queued' });
        throw new Error(`unexpected request ${call.init.method} ${call.url}`);
    });

    const outcome = await controller.start({ file });

    expect(outcome).toEqual({ kind: 'handed_off', status: 'queued' });
    expect(calls.filter((call) => call.init.method === 'PUT')).toHaveLength(1);
    expect(calls.filter((call) => call.url === FINISH_PATH)).toHaveLength(1);
});

test.each([404, 409, 410])('stops on a %i chunk conflict without retrying', async (status) => {
    const { file } = makeFile(1);
    const { calls, controller } = setup((call) => {
        if (call.url === RESERVE_PATH && call.init.method === 'POST') return jsonResponse(reserveBody(file.size), 201);
        if (call.url === chunkPath(0) && call.init.method === 'PUT') return jsonResponse({ code: 'conflict' }, status);
        throw new Error(`unexpected request ${call.init.method} ${call.url}`);
    });

    const outcome = await controller.start({ file });

    expect(outcome).toMatchObject({ kind: 'failed', error: { phase: 'chunk', status }, canCheckStatus: false });
    expect(calls.filter((call) => call.init.method === 'PUT')).toHaveLength(1);
    expect(calls.some((call) => call.url === FINISH_PATH)).toBe(false);
});

test.each([
    [
        'a network failure',
        () => {
            throw new TypeError('network down');
        },
    ],
    ['a server error', () => jsonResponse({ code: 'unavailable' }, 500)],
    ['a timeout after sending', () => jsonResponse({}, 408)],
    ['an unreadable success', () => jsonResponse({}, 200)],
])(
    'marks unconfirmed after %s and offers an explicit status check without retrying finish',
    async (_label, finishHandler) => {
        const { file } = makeFile(0);
        const { calls, controller } = setup((call) => {
            if (call.url === RESERVE_PATH && call.init.method === 'POST') return jsonResponse(reserveBody(0), 201);
            if (call.url === FINISH_PATH && call.init.method === 'POST') return finishHandler();
            if (call.url === STATUS_PATH && call.init.method === 'GET')
                return jsonResponse({ status: 'verified', chunks_received: 0, chunks_required: 0, expires_at_ms: NOW });
            throw new Error(`unexpected request ${call.init.method} ${call.url}`);
        });

        const outcome = await controller.start({ file });

        expect(outcome).toMatchObject({ kind: 'unconfirmed', canCheckStatus: true });
        expect(controller.getState()).toMatchObject({ phase: 'unconfirmed', status: 'unconfirmed' });
        expect(controller.actions().checkStatus).toBe(true);
        expect(controller.actions().cancel).toBe(false);
        expect(calls.filter((call) => call.url === FINISH_PATH)).toHaveLength(1);

        const confirmation = await controller.checkStatus();

        expect(confirmation).toEqual({ kind: 'verified' });
        expect(calls.filter((call) => call.url === FINISH_PATH)).toHaveLength(1);
        expect(calls.filter((call) => call.url === STATUS_PATH)).toHaveLength(1);
    },
);

test('a finish rejected before it is sent is failed, not unconfirmed', async () => {
    const { file } = makeFile(0);
    let tokensRequested = 0;
    const { calls, controller } = setup(
        (call) => {
            if (call.url === RESERVE_PATH && call.init.method === 'POST') return jsonResponse(reserveBody(0), 201);
            throw new Error(`unexpected request ${call.init.method} ${call.url}`);
        },
        {
            xsrfToken: () => {
                tokensRequested += 1;
                return tokensRequested === 1 ? XSRF : null;
            },
        },
    );

    const outcome = await controller.start({ file });

    expect(outcome).toMatchObject({
        kind: 'failed',
        error: { code: 'session', phase: 'finish' },
        canCheckStatus: false,
    });
    expect(controller.getState().phase).toBe('failed');
    expect(calls).toHaveLength(1);
    expect(calls.some((call) => call.url === FINISH_PATH)).toBe(false);
});

test('never retries a definitive finish rejection', async () => {
    const { file } = makeFile(0);
    const { calls, controller } = setup((call) => {
        if (call.url === RESERVE_PATH && call.init.method === 'POST') return jsonResponse(reserveBody(0), 201);
        if (call.url === FINISH_PATH && call.init.method === 'POST')
            return jsonResponse({ code: 'already_claimed' }, 409);
        throw new Error(`unexpected request ${call.init.method} ${call.url}`);
    });

    const outcome = await controller.start({ file });

    expect(outcome).toMatchObject({ kind: 'failed', error: { code: 'conflict', phase: 'finish', status: 409 } });
    expect(calls.filter((call) => call.url === FINISH_PATH)).toHaveLength(1);
    expect(calls.some((call) => call.url === STATUS_PATH)).toBe(false);
});

const statusCases: ChunkUploadStatus[] = [
    'receiving',
    'queued',
    'transferring',
    'verified',
    'cancelled',
    'failed',
    'unconfirmed',
];

for (const status of statusCases) {
    test(`maps the status ${status}`, async () => {
        const { file } = makeFile(0);
        const { calls, controller } = setup((call) => {
            if (call.url === RESERVE_PATH && call.init.method === 'POST') return jsonResponse(reserveBody(0), 201);
            if (call.url === FINISH_PATH && call.init.method === 'POST') return jsonResponse({ status: 'queued' });
            if (call.url === STATUS_PATH && call.init.method === 'GET')
                return jsonResponse({ status, chunks_received: 0, chunks_required: 0, expires_at_ms: NOW });
            throw new Error(`unexpected request ${call.init.method} ${call.url}`);
        });

        await controller.start({ file });
        const outcome = await controller.checkStatus();

        expect(outcome).toEqual(
            status === 'receiving' || status === 'queued' || status === 'transferring'
                ? { kind: 'handed_off', status }
                : status === 'verified'
                  ? { kind: 'verified' }
                  : status === 'cancelled'
                    ? { kind: 'cancelled' }
                    : status === 'failed'
                      ? {
                            kind: 'failed',
                            error: { code: 'transfer_failed', phase: 'status', status: null },
                            canCheckStatus: true,
                        }
                      : { kind: 'unconfirmed', error: null, canCheckStatus: true },
        );
        expect(controller.getState().status).toBe(status);
        expect(calls.filter((call) => call.url === FINISH_PATH)).toHaveLength(1);
    });
}

test('polls status through queued and transferring to verified', async () => {
    const { file } = makeFile(0);
    const sequence: ChunkUploadStatus[] = ['queued', 'transferring', 'verified'];
    const sleeps: number[] = [];
    let statusCall = 0;
    const { calls, controller } = setup(
        (call) => {
            if (call.url === RESERVE_PATH && call.init.method === 'POST') return jsonResponse(reserveBody(0), 201);
            if (call.url === FINISH_PATH && call.init.method === 'POST') return jsonResponse({ status: 'queued' });
            if (call.url === STATUS_PATH && call.init.method === 'GET') {
                const status = sequence[Math.min(statusCall, sequence.length - 1)];
                statusCall += 1;
                return jsonResponse({ status, chunks_received: 0, chunks_required: 0, expires_at_ms: NOW });
            }
            throw new Error(`unexpected request ${call.init.method} ${call.url}`);
        },
        {
            sleep: async (ms) => {
                sleeps.push(ms);
            },
        },
    );

    await controller.start({ file });
    const outcome = await controller.pollStatus({ attempts: 5, intervalMs: 25 });

    expect(outcome).toEqual({ kind: 'verified' });
    expect(controller.getState()).toMatchObject({ phase: 'verified', status: 'verified' });
    expect(calls.filter((call) => call.url === STATUS_PATH)).toHaveLength(3);
    expect(sleeps).toEqual([25, 25]);
    expect(calls.filter((call) => call.url === FINISH_PATH)).toHaveLength(1);
});

test('cancels before finish only and stops every later write', async () => {
    const { file, bytes } = makeFile(CHUNK_SIZE + 1);
    const chunk0 = bytes.subarray(0, CHUNK_SIZE);
    const putStarted = deferred<void>();
    let resolvePut!: (response: Response) => void;
    const { calls, controller } = setup((call) => {
        if (call.url === RESERVE_PATH && call.init.method === 'POST') return jsonResponse(reserveBody(file.size), 201);
        if (call.url === chunkPath(0) && call.init.method === 'PUT') {
            putStarted.resolve();
            return new Promise<Response>((resolve) => {
                resolvePut = resolve;
            });
        }
        throw new Error(`unexpected request ${call.init.method} ${call.url}`);
    });

    const start = controller.start({ file });
    await putStarted.promise;
    expect(controller.actions().cancel).toBe(true);

    expect(await controller.cancel()).toEqual({ kind: 'cancelled' });
    resolvePut(staged(0, chunk0));

    expect(await start).toEqual({ kind: 'cancelled' });
    expect(controller.getState().phase).toBe('cancelled');
    expect(calls.filter((call) => call.init.method === 'PUT')).toHaveLength(1);
    expect(calls.some((call) => call.url === FINISH_PATH)).toBe(false);
    expect(calls.some((call) => call.init.method === 'DELETE')).toBe(false);
    expect(controller.actions().cancel).toBe(false);
});

test('refuses cancel after finish was attempted', async () => {
    const { file } = makeFile(0);
    const { calls, controller } = setup((call) => {
        if (call.url === RESERVE_PATH && call.init.method === 'POST') return jsonResponse(reserveBody(0), 201);
        if (call.url === FINISH_PATH && call.init.method === 'POST') return jsonResponse({ status: 'queued' });
        throw new Error(`unexpected request ${call.init.method} ${call.url}`);
    });

    await controller.start({ file });
    const before = calls.length;

    expect(controller.actions().cancel).toBe(false);
    const outcome = await controller.cancel();

    expect(outcome).toMatchObject({ kind: 'failed', error: { code: 'invalid_state', phase: 'cancel' } });
    expect(calls).toHaveLength(before);
    expect(calls.some((call) => call.init.method === 'DELETE')).toBe(false);
});

test('a missing XSRF token fails before any request and is never stored in state', async () => {
    const { file } = makeFile(1);
    const { calls, controller } = setup(
        () => {
            throw new Error('no request expected');
        },
        { xsrfToken: () => null },
    );

    const outcome = await controller.start({ file });

    expect(outcome).toMatchObject({ kind: 'failed', error: { code: 'session', phase: 'reserve' } });
    expect(calls).toHaveLength(0);
    expect(JSON.stringify(controller.getState())).not.toContain(XSRF);
});

test('never falls back to the legacy route or an absolute transport URL', async () => {
    const { file } = makeFile(1);
    const { calls, controller } = setup(
        (call) => {
            if (call.url === RESERVE_PATH && call.init.method === 'POST')
                return jsonResponse(reserveBody(file.size), 201);
            if (call.url === chunkPath(0) && call.init.method === 'PUT')
                return jsonResponse({ code: 'unavailable' }, 500);
            throw new Error(`unexpected request ${call.init.method} ${call.url}`);
        },
        { maxChunkAttempts: 2 },
    );

    const outcome = await controller.start({ file });

    expect(outcome).toMatchObject({
        kind: 'ambiguous',
        error: { code: 'chunk_failed', phase: 'chunk', status: 500 },
        canCheckStatus: false,
    });
    expect(calls.filter((call) => call.init.method === 'PUT').map((call) => call.url)).toEqual([
        chunkPath(0),
        chunkPath(0),
    ]);
    expect(calls.some((call) => call.url === LEGACY_PATH)).toBe(false);
    expect(calls.some((call) => call.url === FINISH_PATH)).toBe(false);
    expectChunkSurface(calls);
});
