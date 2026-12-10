/// <reference types="node" />
/**
 * Round-one review: actionable eligibility must come from the controller, not
 * from UI heuristics. These tests pin `UploadController.actions()` to the exact
 * preconditions its explicit start/retry/reconcile/cancel methods enforce.
 */
import { expect, test } from 'vitest';
import {
    UploadController,
    type UploadControllerOptions,
    type UploadOutcome,
} from '../../resources/js/components/upload';

const XSRF = 'csrf-token';
const CONNECTION = 12;
const NOW = Date.parse('2026-12-10T10:00:00Z');
const EXPIRES_AT = '2026-12-10T11:00:00Z';
const COMPLETION_DEADLINE = '2026-12-10T11:01:00Z';
const RESERVE_PATH = `/clouds/${CONNECTION}/items/uploads`;
const FILE = new File(['abcdefghijkl'], 'report.pdf', { type: 'application/pdf' });

type FetchCall = { url: string; init: RequestInit };
type Handler = (call: FetchCall) => Response | Promise<Response>;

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

function jsonBody(call: FetchCall) {
    return typeof call.init.body === 'string' ? JSON.parse(call.init.body) : null;
}

function reservation(overrides: Record<string, unknown> = {}) {
    return {
        id: 7,
        transport: 'multipart',
        status: 'pending',
        name: 'report.pdf',
        parent_id: 9,
        size_bytes: 12,
        content_type: 'application/pdf',
        expires_at: EXPIRES_AT,
        completion_deadline: COMPLETION_DEADLINE,
        part_size: 8,
        part_count: 2,
        ...overrides,
    };
}

function proxyReservation(overrides: Record<string, unknown> = {}) {
    return reservation({ transport: 'proxy', part_size: undefined, part_count: undefined, ...overrides });
}

function proxyCompletion() {
    return {
        status: 'completed',
        already_completed: false,
        item: {
            id: 77,
            parent_id: 9,
            kind: 'file',
            name: 'report.pdf',
            mime_type: 'application/pdf',
            size_bytes: 12,
            remote_modified_at: null,
            indexed_at: '2026-12-10T10:02:00Z',
        },
        upload: proxyReservation({ status: 'completed' }),
    };
}

function signedPart(partNumber: number) {
    return {
        part: {
            part_number: partNumber,
            url: `https://provider.example/part-${partNumber}`,
            headers: { 'Content-Type': 'application/octet-stream' },
            expires_at: '2026-12-10T10:05:00Z',
        },
    };
}

function testController(handler: Handler, options: Partial<UploadControllerOptions> = {}) {
    const { calls, fetchImpl } = recordingFetch(handler);
    const controller = new UploadController({
        connectionId: CONNECTION,
        fetchImpl,
        xsrfToken: () => XSRF,
        now: () => NOW,
        idempotencyKey: () => 'attempt-key',
        ...options,
    });
    return { calls, controller };
}

function failure(outcome: UploadOutcome) {
    if (outcome.kind !== 'failed' && outcome.kind !== 'ambiguous') {
        throw new Error(`expected a failure outcome, got ${outcome.kind}`);
    }
    return outcome;
}

async function until(predicate: () => boolean) {
    for (let attempt = 0; attempt < 100; attempt += 1) {
        if (predicate()) return;
        await new Promise((resolve) => setTimeout(resolve, 0));
    }
    throw new Error('condition was not reached');
}

function deferred<T>() {
    let resolve!: (value: T) => void;
    const promise = new Promise<T>((onResolve) => {
        resolve = onResolve;
    });
    return { promise, resolve };
}

/** A multipart attempt whose one provider PUT is rejected, leaving the reservation owned. */
function rejectedPartHandler(cancel: () => Response) {
    return (call: FetchCall): Response => {
        if (call.url === RESERVE_PATH) {
            return jsonResponse({ upload: reservation() }, 201);
        }
        if (call.url.endsWith('/parts')) {
            return jsonResponse(signedPart(jsonBody(call).part_number as number));
        }
        if (call.url.startsWith('https://provider.example/')) return new Response(null, { status: 412 });
        if (call.init.method === 'DELETE') return cancel();
        throw new Error(`unexpected request ${call.url}`);
    };
}

test('reports idle start eligibility and no retry after a definitive reserve failure', async () => {
    const { controller } = testController(() => jsonResponse({ code: 'invalid' }, 422));

    expect(controller.actions()).toEqual({
        start: true,
        retryReserve: false,
        reconcile: false,
        cancel: false,
    });

    const outcome = await controller.start({ file: FILE, parentId: 9 });

    expect(failure(outcome).error.code).toBe('invalid');
    // Nothing owns the key/reservation, so a fresh start is the only action.
    expect(controller.actions()).toEqual({
        start: true,
        retryReserve: false,
        reconcile: false,
        cancel: false,
    });
});

test('reports only same-key reserve retry after an ambiguous reserve', async () => {
    const bodies: Array<Record<string, unknown>> = [];
    const { calls, controller } = testController((call) => {
        bodies.push(jsonBody(call) as Record<string, unknown>);
        return new Response(null, { status: 500 });
    });

    await controller.start({ file: FILE, parentId: 9 });

    expect(controller.actions()).toEqual({
        start: false,
        retryReserve: true,
        reconcile: false,
        cancel: false,
    });

    await controller.retryReserve();

    expect(calls).toHaveLength(2);
    expect(bodies.map((body) => body.idempotency_key)).toEqual(['attempt-key', 'attempt-key']);
    expect(controller.actions().retryReserve).toBe(true);
});

test('reports cancel for a failed part and suppresses it after a definitive cancel failure', async () => {
    const { calls, controller } = testController(rejectedPartHandler(() => jsonResponse({ code: 'conflict' }, 409)));

    const outcome = await controller.start({ file: FILE, parentId: 9 });
    expect(failure(outcome).error.code).toBe('part_rejected');
    expect(controller.actions()).toEqual({
        start: false,
        retryReserve: false,
        reconcile: false,
        cancel: true,
    });

    const cancelled = await controller.cancel();
    expect(failure(cancelled).error.code).toBe('conflict');
    // The reservation is still owned, but the controller will not send another
    // DELETE for the same attempt: the dead cancel must not be offered.
    expect(controller.actions()).toEqual({
        start: false,
        retryReserve: false,
        reconcile: false,
        cancel: false,
    });
    expect(calls.filter((call) => call.init.method === 'DELETE')).toHaveLength(1);
});

test('reports a fresh start (not cancel) after a proven terminal cancel', async () => {
    const { controller } = testController(rejectedPartHandler(() => jsonResponse({ code: 'aborted' }, 409)));

    await controller.start({ file: FILE, parentId: 9 });
    const cancelled = await controller.cancel();

    expect(failure(cancelled).error.code).toBe('aborted');
    expect(controller.actions()).toEqual({
        start: true,
        retryReserve: false,
        reconcile: false,
        cancel: false,
    });
});

test('reports explicit cancel retry, not start, after an ambiguous cancel', async () => {
    const { controller } = testController(
        rejectedPartHandler(() => {
            throw new TypeError('network lost');
        }),
    );

    await controller.start({ file: FILE, parentId: 9 });
    const cancelled = await controller.cancel();

    expect(failure(cancelled).error.code).toBe('request');
    expect(controller.actions()).toEqual({
        start: false,
        retryReserve: false,
        reconcile: false,
        cancel: true,
    });
});

test('reports reconcile only after an ambiguous completion request', async () => {
    const { controller } = testController((call) => {
        if (call.url === RESERVE_PATH) {
            return jsonResponse({ upload: proxyReservation() }, 201);
        }
        if (call.url.endsWith('/content')) return jsonResponse({ code: 'ambiguous' }, 502);
        throw new Error(`unexpected request ${call.url}`);
    });

    const outcome = await controller.start({ file: FILE, parentId: 9 });
    expect(failure(outcome).canReconcile).toBe(true);

    expect(controller.actions()).toEqual({
        start: false,
        retryReserve: false,
        reconcile: true,
        cancel: true,
    });
});

test('reports a fresh start after a verified completion', async () => {
    const { controller } = testController((call) => {
        if (call.url === RESERVE_PATH) {
            return jsonResponse({ upload: proxyReservation() }, 201);
        }
        if (call.url.endsWith('/content')) return jsonResponse(proxyCompletion());
        throw new Error(`unexpected request ${call.url}`);
    });

    const outcome = await controller.start({ file: FILE, parentId: 9 });
    expect(outcome.kind).toBe('completed');

    expect(controller.actions()).toEqual({
        start: true,
        retryReserve: false,
        reconcile: false,
        cancel: false,
    });
});

test('offers active cancel while a part is in flight and sends exactly one DELETE', async () => {
    const put = deferred<Response>();
    let deletes = 0;
    const { calls, controller } = testController((call) => {
        if (call.url === RESERVE_PATH) return jsonResponse({ upload: reservation() }, 201);
        if (call.url.endsWith('/parts')) {
            return jsonResponse(signedPart(jsonBody(call).part_number as number));
        }
        if (call.url.startsWith('https://provider.example/')) return put.promise;
        if (call.init.method === 'DELETE') {
            deletes += 1;
            return jsonResponse({ code: 'aborted' }, 409);
        }
        throw new Error(`unexpected request ${call.url}`);
    });

    const started = controller.start({ file: FILE, parentId: 9 });
    await until(() => calls.some((call) => call.url.startsWith('https://provider.example/')));

    // The controller accepts cancel while the part request is still pending; the
    // dialog's eligibility must therefore surface it during active upload too.
    expect(controller.actions()).toEqual({
        start: false,
        retryReserve: false,
        reconcile: false,
        cancel: true,
    });

    const cancelled = await controller.cancel();
    expect(failure(cancelled).error.code).toBe('aborted');
    expect(deletes).toBe(1);

    put.resolve(new Response(null, { status: 200 }));
    const final = await started;

    // The late part result is ignored and no second DELETE is sent.
    expect(failure(final).error.code).toBe('aborted');
    expect(deletes).toBe(1);
    expect(calls.filter((call) => call.url.startsWith('https://provider.example/'))).toHaveLength(1);
    expect(controller.actions().start).toBe(true);
});

test('retains the file for a retryable ambiguous reserve and completes on same-key retry', async () => {
    let reserves = 0;
    const { calls, controller } = testController((call) => {
        if (call.url === RESERVE_PATH) {
            reserves += 1;
            if (reserves === 1) return new Response(null, { status: 500 });
            return jsonResponse({ upload: proxyReservation() }, 201);
        }
        if (call.url.endsWith('/content')) return jsonResponse(proxyCompletion());
        throw new Error(`unexpected request ${call.url}`);
    });

    await controller.start({ file: FILE, parentId: 9 });
    expect(controller.actions().retryReserve).toBe(true);

    const retried = await controller.retryReserve();

    expect(retried.kind).toBe('completed');
    expect(calls.map((call) => call.url)).toEqual([RESERVE_PATH, RESERVE_PATH, `${RESERVE_PATH}/7/content`]);
    const content = calls.find((call) => call.url.endsWith('/content'));
    expect(content?.init.body).toBe(FILE);
    expect(jsonBody(calls[1]).idempotency_key).toBe('attempt-key');
});
