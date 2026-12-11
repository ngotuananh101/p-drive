/// <reference types="node" />
import { createHash } from 'node:crypto';
import { renderToStaticMarkup } from 'react-dom/server';
import type { CSSProperties, ReactNode } from 'react';
import { beforeAll, expect, test, vi } from 'vitest';
import i18n from 'i18next';
import '../../resources/js/i18n';

// Keep the HeroUI primitive contract as plain slot elements (same approach as the
// existing upload-dialog test), so the dialog's own markup is what is asserted.
vi.mock('@heroui/react', async (importOriginal) => {
    const actual = await importOriginal<typeof import('@heroui/react')>();
    const Slot = ({ children }: { children?: ReactNode }) => <div>{children}</div>;
    const Dialog = ({ children, className }: { children?: ReactNode; className?: string; style?: CSSProperties }) => (
        <div data-slot="modal-dialog" className={className}>
            {children}
        </div>
    );
    const Header = ({ children, className }: { children?: ReactNode; className?: string }) => (
        <div data-slot="modal-header" className={className}>
            {children}
        </div>
    );
    const Body = ({ children, className }: { children?: ReactNode; className?: string }) => (
        <div data-slot="modal-body" className={className}>
            {children}
        </div>
    );
    const Footer = ({ children, className }: { children?: ReactNode; className?: string }) => (
        <div data-slot="modal-footer" className={className}>
            {children}
        </div>
    );
    const Root = ({ children }: { children?: ReactNode }) => <div>{children}</div>;

    return {
        ...actual,
        Modal: Object.assign(Root, {
            Backdrop: Slot,
            Container: Slot,
            Dialog,
            Header,
            Heading: Header,
            Body,
            Footer,
        }),
    };
});

import {
    ChunkUploadDialogSession,
    UPLOAD_DIALOG_ENABLED,
    UploadDialog,
    UploadDialogSessionStore,
    chunkUploadDialogView,
    uploadTransportForProvider,
} from '../../resources/js/components/UploadDialog';
import {
    CHUNK_SIZE,
    ChunkUploadController,
    type ChunkUploadActions,
    type ChunkUploadOutcome,
    type ChunkUploadState,
} from '../../resources/js/components/chunkUpload';
import { UploadController, type UploadControllerState } from '../../resources/js/components/upload';
import en from '../../resources/js/locales/en.json';
import viLocale from '../../resources/js/locales/vi.json';

const CONNECTION = 12;
const PARENT = 9;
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
    return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });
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

function sha256(bytes: Uint8Array) {
    return createHash('sha256').update(bytes).digest('hex');
}

function makeFile(size: number) {
    const bytes = Buffer.alloc(size);
    for (let index = 0; index < size; index += 1) bytes[index] = (index * 13 + 7) & 0xff;
    return { bytes, file: new File([bytes], 'report.bin', { type: 'application/octet-stream' }) };
}

function setup(handler: Handler, overrides: Partial<ConstructorParameters<typeof ChunkUploadController>[0]> = {}) {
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

const proxyReservation = {
    id: UPLOAD_ID,
    transport: 'proxy' as const,
    name: 'report.bin',
    parentId: null,
    sizeBytes: 0,
    contentType: 'application/octet-stream',
    expiresAtMs: NOW + 3_600_000,
    completionDeadlineMs: NOW + 7_200_000,
};

function chunkState(overrides: Partial<ChunkUploadState> = {}): ChunkUploadState {
    return {
        phase: 'idle',
        reservation: null,
        status: null,
        chunkCount: 0,
        chunksStaged: 0,
        outcome: null,
        ...overrides,
    };
}

function chunkActions(overrides: Partial<ChunkUploadActions> = {}): ChunkUploadActions {
    return { start: false, checkStatus: false, pollStatus: false, cancel: false, ...overrides };
}

function fakeChunkSession(state: ChunkUploadState, actions: ChunkUploadActions) {
    const spies = {
        start: vi.fn(async () => ({ kind: 'cancelled' }) as ChunkUploadOutcome),
        checkStatus: vi.fn(async () => ({ kind: 'cancelled' }) as ChunkUploadOutcome),
        pollStatus: vi.fn(async () => ({ kind: 'cancelled' }) as ChunkUploadOutcome),
        cancel: vi.fn(async () => ({ kind: 'cancelled' }) as ChunkUploadOutcome),
    };
    const session = {
        kind: 'proxy',
        connectionId: CONNECTION,
        parentId: PARENT,
        controller: {},
        ...spies,
        getState: () => state,
        subscribe: () => () => undefined,
        actions: () => actions,
    };

    return { session: session as unknown as ChunkUploadDialogSession, spies };
}

function renderChunk(state: ChunkUploadState, actions: ChunkUploadActions) {
    const { session, spies } = fakeChunkSession(state, actions);

    return {
        spies,
        markup: renderToStaticMarkup(
            <UploadDialog session={session} theme="light" enabled onClose={() => undefined} />,
        ),
    };
}

function buttonTexts(markup: string): string[] {
    return [...markup.matchAll(/<button[^>]*>([\s\S]*?)<\/button>/gu)].map((match) =>
        match[1].replace(/<[^>]*>/gu, '').trim(),
    );
}

function deferred<T>() {
    let resolve!: (value: T) => void;
    const promise = new Promise<T>((done) => {
        resolve = done;
    });
    return { promise, resolve };
}

beforeAll(async () => {
    await i18n.changeLanguage('en');
});

test('selects the chunk controller for providers that must use the proxy transport', async () => {
    expect(uploadTransportForProvider('google')).toBe('proxy');
    expect(uploadTransportForProvider('onedrive')).toBe('proxy');
    expect(uploadTransportForProvider('dropbox')).toBe('proxy');
    expect(uploadTransportForProvider('s3')).toBe('direct');

    const directStart = vi.fn(async () => ({ kind: 'cancelled' }));
    const chunkStart = vi.fn(async () => ({ kind: 'cancelled' }));
    const directController = {
        getState: () => ({ phase: 'idle', reservation: null, outcome: null }) as UploadControllerState,
        subscribe: () => () => undefined,
        actions: () => ({ start: true, retryReserve: false, reconcile: false, cancel: false }),
        start: directStart,
        retryReserve: vi.fn(),
        reconcile: vi.fn(),
        cancel: vi.fn(),
    };
    const chunkController = {
        getState: () => chunkState(),
        subscribe: () => () => undefined,
        actions: () => chunkActions({ start: true }),
        start: chunkStart,
        checkStatus: vi.fn(),
        pollStatus: vi.fn(),
        cancel: vi.fn(),
    };
    const makeController = vi.fn(() => directController as unknown as UploadController);
    const makeChunkController = vi.fn(() => chunkController as unknown as ChunkUploadController);
    const store = new UploadDialogSessionStore({
        makeController,
        makeChunkController,
        onCompleted: vi.fn(),
    });

    const proxy = store.sessionFor(CONNECTION, PARENT, 'google');
    expect(proxy.kind).toBe('proxy');
    expect(proxy.getState()).toMatchObject({ phase: 'idle' });
    expect(proxy.actions()).toMatchObject({ start: true });
    expect(makeChunkController).toHaveBeenCalledWith({
        connectionId: CONNECTION,
        parentId: PARENT,
        provider: 'google',
    });
    expect(makeController).not.toHaveBeenCalled();

    const file = new File(['abc'], 'report.bin', { type: 'application/octet-stream' });
    await proxy.start(file);
    expect(chunkStart).toHaveBeenCalledWith({ file, parentId: PARENT });

    const direct = store.sessionFor(7, null, 's3');
    expect(direct.kind).toBe('direct');
    expect(makeController).toHaveBeenCalledWith({ connectionId: 7, parentId: null, provider: 's3' });
    store.dispose();
});

test('keeps a default-off capability and the legacy direct path for omitted providers', () => {
    expect(UPLOAD_DIALOG_ENABLED).toBe(false);

    const makeController = vi.fn(
        () =>
            ({
                getState: () => ({ phase: 'idle', reservation: null, outcome: null }),
                subscribe: () => () => undefined,
                actions: () => ({ start: true, retryReserve: false, reconcile: false, cancel: false }),
                start: vi.fn(),
                retryReserve: vi.fn(),
                reconcile: vi.fn(),
                cancel: vi.fn(),
            }) as unknown as UploadController,
    );
    const makeChunkController = vi.fn();
    const store = new UploadDialogSessionStore({ makeController, makeChunkController });

    expect(store.sessionFor(CONNECTION, PARENT).kind).toBe('direct');
    expect(makeChunkController).not.toHaveBeenCalled();
    store.dispose();
});

test('reports upload progress from completed chunks only', () => {
    const uploading = chunkState({
        phase: 'uploading',
        reservation: proxyReservation,
        chunkCount: 3,
        chunksStaged: 1,
    });
    const view = chunkUploadDialogView(uploading, chunkActions({ cancel: true }));

    expect(view).toMatchObject({
        statusKey: 'upload.status.uploading',
        busy: true,
        canCancel: true,
        showProgress: true,
        progressValue: 1,
        progressMax: 3,
        chunkCount: 3,
        chunksStaged: 1,
    });

    const { markup } = renderChunk(uploading, chunkActions({ cancel: true }));
    expect(markup).toMatch(/<progress[^>]*aria-label="Chunk upload progress"[^>]*max="3"[^>]*value="1"/u);
    expect(markup).toContain(en.upload.status.uploading);
    expect(markup).toContain(en.upload.cancel);
    expect(markup).not.toContain(en.upload.retryReserve);
    expect(markup).not.toContain(en.upload.reconcile);
    expect(markup).not.toContain(en.upload.status.completed);
});

test('progress advances after each chunk response while the transfer is still running', async () => {
    const { bytes, file } = makeFile(CHUNK_SIZE + 3);
    const secondStarted = deferred<void>();
    let resolveSecond!: (response: Response) => void;
    const { controller } = setup((call) => {
        if (call.url === RESERVE_PATH && call.init.method === 'POST') return jsonResponse(reserveBody(file.size), 201);
        if (call.url === chunkPath(0) && call.init.method === 'PUT') {
            return jsonResponse({ index: 0, length: CHUNK_SIZE, sha256: sha256(bytes.subarray(0, CHUNK_SIZE)) }, 201);
        }
        if (call.url === chunkPath(1) && call.init.method === 'PUT') {
            secondStarted.resolve();
            return new Promise<Response>((resolve) => {
                resolveSecond = resolve;
            });
        }
        if (call.url === FINISH_PATH && call.init.method === 'POST') return jsonResponse({ status: 'queued' });
        throw new Error(`unexpected request ${call.init.method} ${call.url}`);
    });
    const states: ChunkUploadState[] = [];
    controller.subscribe(() => states.push(controller.getState()));

    const start = controller.start({ file });
    await secondStarted.promise;

    expect(states.some((state) => state.phase === 'uploading' && state.chunksStaged === 1)).toBe(true);
    const view = chunkUploadDialogView(controller.getState(), controller.actions());
    expect(view.progressValue).toBe(1);
    expect(view.progressMax).toBe(2);

    resolveSecond(jsonResponse({ index: 1, length: 3, sha256: sha256(bytes.subarray(CHUNK_SIZE)) }, 201));
    await start;
    expect(controller.getState()).toMatchObject({ phase: 'queued', chunksStaged: 2 });
    expect(chunkUploadDialogView(controller.getState(), controller.actions())).toMatchObject({
        statusKey: 'upload.status.queued',
        progressValue: 2,
        progressMax: 2,
        showProgress: false,
    });
});

test('reports queued, transferring, and verified finish states truthfully', () => {
    const queued = chunkState({ phase: 'queued', status: 'queued', reservation: proxyReservation });
    const queuedView = chunkUploadDialogView(queued, chunkActions({ checkStatus: true }));

    expect(queuedView.statusKey).toBe('upload.status.queued');
    expect(queuedView.showHandedOffHint).toBe(true);
    expect(queuedView.canCheckStatus).toBe(true);
    expect(queuedView.showProgress).toBe(false);

    const queuedMarkup = renderChunk(queued, chunkActions({ checkStatus: true })).markup;
    expect(queuedMarkup).toContain(en.upload.status.queued);
    expect(queuedMarkup).toContain(en.upload.handedOffHint);
    expect(queuedMarkup).toContain(en.upload.checkStatus);
    expect(queuedMarkup).not.toContain(en.upload.status.verified);
    expect(queuedMarkup).not.toContain(en.upload.status.completed);
    expect(queuedMarkup).not.toContain(en.upload.verifiedHint);

    const transferring = chunkState({ phase: 'transferring', status: 'transferring', reservation: proxyReservation });
    const transferringView = chunkUploadDialogView(transferring, chunkActions({ checkStatus: true }));
    expect(transferringView.statusKey).toBe('upload.status.transferring');
    expect(transferringView.showHandedOffHint).toBe(true);
    const transferringMarkup = renderChunk(transferring, chunkActions({ checkStatus: true })).markup;
    expect(transferringMarkup).toContain(en.upload.status.transferring);
    expect(transferringMarkup).not.toContain(en.upload.status.verified);

    const verified = chunkState({
        phase: 'verified',
        status: 'verified',
        reservation: proxyReservation,
        outcome: { kind: 'verified' },
    });
    const verifiedView = chunkUploadDialogView(verified, chunkActions({ start: true }));
    expect(verifiedView.statusKey).toBe('upload.status.verified');
    expect(verifiedView.showHandedOffHint).toBe(false);
    expect(verifiedView.showVerifiedHint).toBe(true);
    expect(verifiedView.canCheckStatus).toBe(false);

    const verifiedMarkup = renderChunk(verified, chunkActions({ start: true })).markup;
    expect(verifiedMarkup).toContain(en.upload.status.verified);
    expect(verifiedMarkup).toContain(en.upload.verifiedHint);
    expect(verifiedMarkup).not.toContain(en.upload.handedOffHint);
    expect(verifiedMarkup).toContain('id="upload-dialog-file"');
});

test('offers a status check and no retry after an unconfirmed finish', async () => {
    const { file } = makeFile(0);
    let finishCalls = 0;
    const statuses = ['queued', 'verified'] as const;
    let statusCall = 0;
    const { calls, controller } = setup((call) => {
        if (call.url === RESERVE_PATH && call.init.method === 'POST')
            return jsonResponse(reserveBody(0, { parent_id: PARENT }), 201);
        if (call.url === FINISH_PATH && call.init.method === 'POST') {
            finishCalls += 1;
            return jsonResponse({ code: 'unavailable' }, 500);
        }
        if (call.url === STATUS_PATH && call.init.method === 'GET') {
            const status = statuses[Math.min(statusCall, statuses.length - 1)];
            statusCall += 1;
            return jsonResponse({ status, chunks_received: 0, chunks_required: 0, expires_at_ms: NOW });
        }
        throw new Error(`unexpected request ${call.init.method} ${call.url}`);
    });
    const session = new ChunkUploadDialogSession(CONNECTION, PARENT, controller);

    const outcome = await session.start(file);
    expect(outcome).toMatchObject({ kind: 'unconfirmed', canCheckStatus: true });
    expect(finishCalls).toBe(1);

    const view = chunkUploadDialogView(session.getState(), session.actions());
    expect(view.statusKey).toBe('upload.status.unconfirmed');
    expect(view.canCheckStatus).toBe(true);
    expect(view.canCancel).toBe(false);
    expect(view.errorKey).not.toBeNull();

    const markup = renderChunk(session.getState(), session.actions()).markup;
    expect(markup).toContain(en.upload.status.unconfirmed);
    expect(markup).toContain(en.upload.unconfirmedHint);
    expect(markup).toContain(en.upload.checkStatus);
    expect(buttonTexts(markup)).not.toContain(en.upload.retryReserve);
    expect(buttonTexts(markup)).not.toContain(en.upload.reconcile);
    expect(markup).not.toContain(en.upload.status.completed);
    expect(markup).not.toContain(en.upload.status.verified);

    const first = await session.checkStatus();
    expect(first).toEqual({ kind: 'handed_off', status: 'queued' });
    const second = await session.checkStatus();
    expect(second).toEqual({ kind: 'verified' });
    expect(finishCalls).toBe(1);
    expect(calls.filter((call) => call.url === FINISH_PATH)).toHaveLength(1);
    expect(calls.filter((call) => call.url === STATUS_PATH)).toHaveLength(2);
    expect(calls.some((call) => call.url === LEGACY_PATH)).toBe(false);
});

test('keeps the direct multipart path unchanged for S3 selections', async () => {
    const reserve = {
        upload: {
            id: 41,
            transport: 'multipart',
            status: 'pending',
            name: 'archive.zip',
            parent_id: null,
            size_bytes: 3,
            content_type: 'application/zip',
            expires_at: EXPIRES_AT,
            completion_deadline: COMPLETION_DEADLINE,
            part_size: 3,
            part_count: 1,
        },
    };
    const completion = {
        status: 'completed',
        already_completed: false,
        upload: { ...reserve.upload, status: 'completed' },
        item: {
            id: 77,
            parent_id: null,
            kind: 'file',
            name: 'archive.zip',
            mime_type: 'application/zip',
            size_bytes: 3,
            remote_modified_at: null,
            indexed_at: '2026-12-11T10:02:00Z',
        },
    };
    const { calls, fetchImpl } = recordingFetch((call) => {
        if (call.url === RESERVE_PATH && call.init.method === 'POST') return jsonResponse(reserve, 201);
        if (call.url === `${RESERVE_PATH}/41/parts` && call.init.method === 'POST')
            return jsonResponse(
                {
                    part: {
                        part_number: 1,
                        url: 'https://bucket.example.com/upload?signature=abc',
                        headers: { 'content-type': 'application/zip' },
                        expires_at: EXPIRES_AT,
                    },
                },
                200,
            );
        if (call.url === 'https://bucket.example.com/upload?signature=abc' && call.init.method === 'PUT')
            return new Response(null, { status: 200 });
        if (call.url === `${RESERVE_PATH}/41/finalize` && call.init.method === 'POST')
            return jsonResponse(completion, 200);
        throw new Error(`unexpected request ${call.init.method} ${call.url}`);
    });
    const uploadController = new UploadController({
        connectionId: CONNECTION,
        fetchImpl,
        xsrfToken: () => XSRF,
        now: () => NOW,
        idempotencyKey: () => 'direct-key',
    });
    const store = new UploadDialogSessionStore({ makeController: () => uploadController });
    const session = store.sessionFor(CONNECTION, null, 's3');

    expect(session.kind).toBe('direct');
    const outcome = await session.start(new File(['abc'], 'archive.zip', { type: 'application/zip' }));

    expect(outcome.kind).toBe('completed');
    expect(calls.map((call) => `${call.init.method} ${call.url}`)).toEqual([
        `POST ${RESERVE_PATH}`,
        `POST ${RESERVE_PATH}/41/parts`,
        'PUT https://bucket.example.com/upload?signature=abc',
        `POST ${RESERVE_PATH}/41/finalize`,
    ]);
    expect(calls.some((call) => call.url.includes('/chunks'))).toBe(false);
    expect(calls.some((call) => call.url === LEGACY_PATH)).toBe(false);
    store.dispose();
});

test('offers cancellation only before finish, never after the handoff', async () => {
    const { bytes, file } = makeFile(CHUNK_SIZE + 1);
    const firstStarted = deferred<void>();
    let resolveFirst!: (response: Response) => void;
    const { calls, controller } = setup((call) => {
        if (call.url === RESERVE_PATH && call.init.method === 'POST')
            return jsonResponse(reserveBody(file.size, { parent_id: PARENT }), 201);
        if (call.url === chunkPath(0) && call.init.method === 'PUT') {
            firstStarted.resolve();
            return new Promise<Response>((resolve) => {
                resolveFirst = resolve;
            });
        }
        if (call.url === FINISH_PATH && call.init.method === 'POST') return jsonResponse({ status: 'queued' });
        throw new Error(`unexpected request ${call.init.method} ${call.url}`);
    });
    const session = new ChunkUploadDialogSession(CONNECTION, PARENT, controller);

    const start = session.start(file);
    await firstStarted.promise;
    expect(session.actions().cancel).toBe(true);
    const view = chunkUploadDialogView(session.getState(), session.actions());
    expect(view.canCancel).toBe(true);
    expect(renderChunk(session.getState(), session.actions()).markup).toContain(en.upload.cancel);

    expect(await session.cancel()).toEqual({ kind: 'cancelled' });
    resolveFirst(jsonResponse({ index: 0, length: CHUNK_SIZE, sha256: sha256(bytes.subarray(0, CHUNK_SIZE)) }, 201));
    expect(await start).toEqual({ kind: 'cancelled' });
    expect(calls.some((call) => call.url === FINISH_PATH)).toBe(false);
    expect(calls.some((call) => call.init.method === 'DELETE')).toBe(false);

    const { controller: finished } = setup((call) => {
        if (call.url === RESERVE_PATH && call.init.method === 'POST')
            return jsonResponse(reserveBody(0, { parent_id: PARENT }), 201);
        if (call.url === FINISH_PATH && call.init.method === 'POST') return jsonResponse({ status: 'queued' });
        throw new Error(`unexpected request ${call.init.method} ${call.url}`);
    });
    const finishedSession = new ChunkUploadDialogSession(CONNECTION, PARENT, finished);
    await finishedSession.start(new File([], 'report.bin', { type: 'application/octet-stream' }));

    expect(finishedSession.actions().cancel).toBe(false);
    const refused = await finishedSession.cancel();
    expect(refused).toMatchObject({ kind: 'failed', error: { code: 'invalid_state', phase: 'cancel' } });

    const finishedView = chunkUploadDialogView(finishedSession.getState(), finishedSession.actions());
    expect(finishedView.statusKey).toBe('upload.status.queued');
    expect(finishedView.canCancel).toBe(false);
    const finishedMarkup = renderChunk(finishedSession.getState(), finishedSession.actions()).markup;
    expect(buttonTexts(finishedMarkup)).not.toContain(en.upload.cancel);
    expect(finishedMarkup).not.toContain(en.upload.status.completed);
});

test('keeps the chunk copy keys in EN and VI parity', () => {
    const keys = [
        'status.queued',
        'status.transferring',
        'status.verified',
        'status.unconfirmed',
        'chunkHint',
        'handedOffHint',
        'verifiedHint',
        'unconfirmedHint',
        'checkStatus',
        'chunkProgress',
    ];

    for (const key of keys) {
        const path = `upload.${key}`;
        const english = path
            .split('.')
            .reduce<unknown>((value, part) => (value as Record<string, unknown>)?.[part], en);
        const vietnamese = path
            .split('.')
            .reduce<unknown>((value, part) => (value as Record<string, unknown>)?.[part], viLocale);

        expect(typeof english, `missing ${path}`).toBe('string');
        expect(typeof vietnamese, `missing ${path}`).toBe('string');
        expect(english as string).not.toBe('');
        expect(vietnamese as string).not.toBe('');
    }
});
