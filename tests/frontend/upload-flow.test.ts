/// <reference types="node" />
import { expect, test } from 'vitest';
import {
    UploadController,
    xsrfTokenFromCookie,
    type UploadControllerOptions,
    type UploadOutcome,
} from '../../resources/js/components/upload';

const XSRF = 'csrf-token';
const CONNECTION = 12;
const NOW = Date.parse('2026-12-10T10:00:00Z');
const EXPIRES_AT = '2026-12-10T11:00:00Z';
const COMPLETION_DEADLINE = '2026-12-10T11:01:00Z';
const RESERVE_PATH = `/clouds/${CONNECTION}/items/uploads`;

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

function headersOf(call: FetchCall) {
    return new Headers(call.init.headers);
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

function completion(overrides: Record<string, unknown> = {}, uploadOverrides: Record<string, unknown> = {}) {
    const upload = reservation({ status: 'completed', ...uploadOverrides });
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
            ...overrides,
        },
        upload,
    };
}

function proxyCompletion(overrides: Record<string, unknown> = {}, uploadOverrides: Record<string, unknown> = {}) {
    return completion(overrides, {
        transport: 'proxy',
        part_size: undefined,
        part_count: undefined,
        ...uploadOverrides,
    });
}

function signedPart(partNumber: number, overrides: Record<string, unknown> = {}) {
    return {
        part: {
            part_number: partNumber,
            url: `https://provider.example/part-${partNumber}`,
            headers: { 'Content-Type': 'application/octet-stream' },
            expires_at: '2026-12-10T10:05:00Z',
            ...overrides,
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

function trackedFile(content: string, name = 'report.pdf', type = 'application/pdf') {
    const file = new File([content], name, { type });
    const slices: Array<[number, number]> = [];
    const slice = file.slice.bind(file);
    file.slice = ((start?: number, end?: number, contentType?: string) => {
        slices.push([start ?? 0, end ?? file.size]);
        return slice(start, end, contentType);
    }) as typeof file.slice;
    return { file, slices };
}

function failure(outcome: UploadOutcome) {
    if (outcome.kind !== 'failed' && outcome.kind !== 'ambiguous') {
        throw new Error(`expected a failure outcome, got ${outcome.kind}`);
    }
    return outcome;
}

function multipartHandler(reservationOverrides: Record<string, unknown> = {}) {
    return (call: FetchCall): Response => {
        if (call.url === RESERVE_PATH) return jsonResponse({ upload: reservation(reservationOverrides) }, 201);
        if (call.url.endsWith('/parts')) {
            const partNumber = jsonBody(call).part_number as number;
            return jsonResponse(signedPart(partNumber));
        }
        if (call.url.startsWith('https://provider.example/')) return new Response(null, { status: 200 });
        if (call.url.endsWith('/finalize')) return jsonResponse(completion());
        throw new Error(`unexpected request ${call.url}`);
    };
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
    let reject!: (error: unknown) => void;
    const promise = new Promise<T>((onResolve, onReject) => {
        resolve = onResolve;
        reject = onReject;
    });
    return { promise, resolve, reject };
}

test('runs reserve, sequential signed part PUTs, and an empty-body finalize', async () => {
    const { file, slices } = trackedFile('abcdefghijkl');
    const { calls, controller } = testController(multipartHandler());

    const outcome = await controller.start({ file, parentId: 9 });

    expect(outcome).toEqual({
        kind: 'completed',
        item: expect.objectContaining({ id: 77, name: 'report.pdf', sizeBytes: 12 }),
        alreadyCompleted: false,
    });
    expect(calls.map((call) => call.url)).toEqual([
        RESERVE_PATH,
        `${RESERVE_PATH}/7/parts`,
        'https://provider.example/part-1',
        `${RESERVE_PATH}/7/parts`,
        'https://provider.example/part-2',
        `${RESERVE_PATH}/7/finalize`,
    ]);
    expect(slices).toEqual([
        [0, 8],
        [8, 12],
    ]);

    const firstPut = calls[2];
    const secondPut = calls[4];
    expect(firstPut.init.method).toBe('PUT');
    expect(secondPut.init.method).toBe('PUT');
    expect(firstPut.init.body).toBeInstanceOf(Blob);
    expect((firstPut.init.body as Blob).size).toBe(8);
    expect(await (firstPut.init.body as Blob).text()).toBe('abcdefgh');
    expect((secondPut.init.body as Blob).size).toBe(4);
    expect(await (secondPut.init.body as Blob).text()).toBe('ijkl');

    expect(jsonBody(calls[0])).toEqual({
        name: 'report.pdf',
        parent_id: 9,
        size_bytes: 12,
        content_type: 'application/pdf',
        idempotency_key: 'attempt-key',
    });
    expect(jsonBody(calls[1])).toEqual({ part_number: 1 });
    expect(jsonBody(calls[3])).toEqual({ part_number: 2 });
    // Round-one correction: the server lists parts authoritatively, so the
    // browser never reports ETags and finalize always carries an empty object.
    expect(jsonBody(calls[5])).toEqual({});
    expect(JSON.stringify(jsonBody(calls[5]))).not.toContain('etag');
    for (const call of [calls[0], calls[1], calls[3], calls[5]]) {
        expect(call.init.credentials).toBe('same-origin');
        expect(call.init.redirect).toBe('error');
        expect(headersOf(call).get('Accept')).toBe('application/json');
        expect(headersOf(call).get('Content-Type')).toBe('application/json');
        expect(headersOf(call).get('X-XSRF-TOKEN')).toBe(XSRF);
    }
});

test('sends only the server-signed allowlisted headers on the external PUT', async () => {
    const { file } = trackedFile('abcdefghijkl');
    const { calls, controller } = testController((call) => {
        if (call.url === RESERVE_PATH) return jsonResponse({ upload: reservation() }, 201);
        if (call.url.endsWith('/parts')) {
            const partNumber = jsonBody(call).part_number as number;
            return jsonResponse(
                signedPart(partNumber, {
                    headers: { 'content-type': 'application/octet-stream' },
                }),
            );
        }
        if (call.url.startsWith('https://provider.example/')) {
            // No ETag header is exposed by the approved CORS rule and none is read.
            return new Response(null, { status: 200 });
        }
        return jsonResponse(completion());
    });

    const outcome = await controller.start({ file, parentId: 9 });

    expect(outcome.kind).toBe('completed');
    for (const call of [calls[2], calls[4]]) {
        expect(call.init.method).toBe('PUT');
        expect(call.init.credentials).toBe('omit');
        expect(call.init.referrerPolicy).toBe('no-referrer');
        expect(call.init.redirect).toBe('error');
        expect(Object.fromEntries(headersOf(call).entries())).toEqual({
            'content-type': 'application/octet-stream',
        });
        expect(headersOf(call).has('X-XSRF-TOKEN')).toBe(false);
        expect(headersOf(call).has('Host')).toBe(false);
        expect(headersOf(call).has('Content-Length')).toBe(false);
    }
    for (const call of [calls[0], calls[1], calls[3], calls[5]]) {
        expect(call.init.credentials).toBe('same-origin');
        expect(call.init.redirect).toBe('error');
        expect(headersOf(call).get('X-XSRF-TOKEN')).toBe(XSRF);
    }
});

test('omits parent_id for a root upload', async () => {
    const { file } = trackedFile('abcdefghijkl');
    const { calls, controller } = testController(multipartHandler({ parent_id: null }));

    await controller.start({ file });

    expect(jsonBody(calls[0])).toEqual({
        name: 'report.pdf',
        size_bytes: 12,
        content_type: 'application/pdf',
        idempotency_key: 'attempt-key',
    });
    expect(jsonBody(calls[0])).not.toHaveProperty('parent_id');
});

test('accepts a zero-byte file through the proxy exactly once', async () => {
    const file = new File([], 'empty.bin', { type: 'application/octet-stream' });
    const { calls, controller } = testController((call) => {
        if (call.url === RESERVE_PATH) {
            return jsonResponse(
                {
                    upload: proxyReservation({
                        name: 'empty.bin',
                        parent_id: null,
                        size_bytes: 0,
                        content_type: 'application/octet-stream',
                    }),
                },
                201,
            );
        }
        if (call.url.endsWith('/content')) {
            return jsonResponse(
                proxyCompletion(
                    {
                        name: 'empty.bin',
                        parent_id: null,
                        size_bytes: 0,
                        mime_type: 'application/octet-stream',
                    },
                    {
                        name: 'empty.bin',
                        parent_id: null,
                        size_bytes: 0,
                        content_type: 'application/octet-stream',
                    },
                ),
            );
        }
        throw new Error(`unexpected request ${call.url}`);
    });

    const outcome = await controller.start({ file });

    expect(outcome.kind).toBe('completed');
    expect(calls.map((call) => call.url)).toEqual([RESERVE_PATH, `${RESERVE_PATH}/7/content`]);
    expect(calls[1].init.body).toBe(file);
});

test.each([
    ['fractional', 1.5],
    ['negative', -1],
    ['NaN', Number.NaN],
    ['infinite', Number.POSITIVE_INFINITY],
    ['unsafe integer', Number.MAX_SAFE_INTEGER + 1],
    ['non-numeric', '12'],
])('rejects a %s file size before any request', async (_name, size) => {
    const file = new File(['x'], 'report.pdf', { type: 'application/pdf' });
    Object.defineProperty(file, 'size', { value: size });
    const { calls, controller } = testController(multipartHandler());

    const outcome = await controller.start({ file });

    expect(failure(outcome).error.code).toBe('invalid_file');
    expect(calls).toHaveLength(0);
});

test('does not retry a rejected reserve', async () => {
    const { file } = trackedFile('abcdefghijkl');
    const { calls, controller } = testController(() => jsonResponse({ code: 'inactive' }, 409));

    const outcome = await controller.start({ file, parentId: 9 });

    const rejected = failure(outcome);
    expect(rejected.kind).toBe('failed');
    expect(rejected.error.code).toBe('inactive');
    expect(rejected.canRetryReserve).toBe(false);
    expect(calls).toHaveLength(1);
});

test('retries only reserve with the same idempotency key after an ambiguous reserve', async () => {
    const { file } = trackedFile('abc');
    let reserveAttempts = 0;
    const keyCalls: string[] = [];
    const { calls, controller } = testController(
        (call) => {
            if (call.url === RESERVE_PATH) {
                reserveAttempts += 1;
                if (reserveAttempts === 1) return jsonResponse({ code: 'upload_failed' }, 500);
                return jsonResponse(
                    {
                        upload: proxyReservation({
                            name: 'report.pdf',
                            parent_id: null,
                            size_bytes: 3,
                            content_type: 'application/pdf',
                        }),
                    },
                    201,
                );
            }
            if (call.url.endsWith('/content')) {
                return jsonResponse(
                    proxyCompletion(
                        { name: 'report.pdf', parent_id: null, size_bytes: 3 },
                        { name: 'report.pdf', parent_id: null, size_bytes: 3, content_type: 'application/pdf' },
                    ),
                );
            }
            throw new Error(`unexpected request ${call.url}`);
        },
        {
            idempotencyKey: () => {
                const key = `attempt-${keyCalls.length + 1}`;
                keyCalls.push(key);
                return key;
            },
        },
    );

    const first = await controller.start({ file });
    const ambiguous = failure(first);
    expect(ambiguous.kind).toBe('ambiguous');
    expect(ambiguous.canRetryReserve).toBe(true);
    expect(calls).toHaveLength(1);

    // The unresolved reserve owns this attempt and key. A new start must not
    // replace either, even though there is no upload ID to cancel yet.
    const blocked = await controller.start({ file });
    expect(failure(blocked).error.code).toBe('invalid_state');
    expect(calls).toHaveLength(1);
    expect(keyCalls).toEqual(['attempt-1']);

    // There is no reservation ID, so there is nothing to cancel; only the same
    // reserve attempt/key may be retried.
    const cancelled = await controller.cancel();
    expect(failure(cancelled).error.code).toBe('invalid_state');
    expect(calls).toHaveLength(1);
    expect(keyCalls).toEqual(['attempt-1']);

    const second = await controller.retryReserve();

    expect(second.kind).toBe('completed');
    expect(calls.map((call) => call.url)).toEqual([RESERVE_PATH, RESERVE_PATH, `${RESERVE_PATH}/7/content`]);
    expect(jsonBody(calls[0]).idempotency_key).toBe('attempt-1');
    expect(jsonBody(calls[1]).idempotency_key).toBe('attempt-1');
    expect(keyCalls).toEqual(['attempt-1']);
});

test('rejects fractional or mismatched multipart plans without signing a part', async () => {
    const { file } = trackedFile('abcdefghijkl');
    const cases: Array<Record<string, unknown>> = [
        { part_size: 2.5 },
        { part_size: 0 },
        { part_count: 0 },
        { part_count: 3 },
        { part_count: 1 },
        { part_size: 5, part_count: 2 },
        { size_bytes: 0 },
        { size_bytes: 12.5 },
    ];

    for (const overrides of cases) {
        const { calls, controller } = testController(multipartHandler(overrides));
        const outcome = await controller.start({ file, parentId: 9 });
        expect(failure(outcome).error.code).toBe('invalid_response');
        expect(calls.map((call) => call.url)).toEqual([RESERVE_PATH]);
    }
});

test('rejects a proxy reservation that carries multipart plan fields', async () => {
    const { file } = trackedFile('abc');
    const { calls, controller } = testController((call) => {
        if (call.url === RESERVE_PATH)
            return jsonResponse(
                { upload: reservation({ transport: 'proxy', name: 'report.pdf', size_bytes: 3, parent_id: null }) },
                201,
            );
        throw new Error(`unexpected request ${call.url}`);
    });

    const outcome = await controller.start({ file });

    expect(failure(outcome).error.code).toBe('invalid_response');
    expect(calls).toHaveLength(1);
});

test.each([
    ['name', { name: 'other.pdf' }],
    ['size', { size_bytes: 13 }],
    ['parent', { parent_id: null }],
    ['content type', { content_type: 'text/plain' }],
    ['id', { id: 0 }],
    ['transport', { transport: 'direct' }],
    ['status', { status: 'completed' }],
    ['expiry', { expires_at: 'not-a-date' }],
    ['deadline', { completion_deadline: '2026-12-10T09:00:00Z' }],
])('rejects a reserve response with a mismatched %s', async (_name, overrides) => {
    const { file } = trackedFile('abcdefghijkl');
    const { calls, controller } = testController((call) => {
        if (call.url === RESERVE_PATH) return jsonResponse({ upload: reservation(overrides) }, 201);
        throw new Error(`unexpected request ${call.url}`);
    });

    const outcome = await controller.start({ file, parentId: 9 });

    expect(failure(outcome).error.code).toBe('invalid_response');
    expect(calls).toHaveLength(1);
});

test('does not sign a part after the reservation expires', async () => {
    const { file } = trackedFile('abcdefghijkl');
    let clock = NOW;
    const { calls, controller } = testController(multipartHandler(), { now: () => clock });

    clock = Date.parse(EXPIRES_AT);
    const outcome = await controller.start({ file, parentId: 9 });

    expect(failure(outcome).error.code).toBe('expired');
    expect(calls.map((call) => call.url)).toEqual([RESERVE_PATH]);
});

test.each([
    ['an expired signature', { expires_at: '2026-12-10T09:59:59Z' }],
    ['a signature beyond the reservation expiry', { expires_at: '2026-12-10T11:00:01Z' }],
])('rejects %s without a PUT', async (_name, overrides) => {
    const { file } = trackedFile('abcdefghijkl');
    const { calls, controller } = testController((call) => {
        if (call.url === RESERVE_PATH) return jsonResponse({ upload: reservation() }, 201);
        if (call.url.endsWith('/parts')) return jsonResponse(signedPart(1, overrides));
        throw new Error(`unexpected request ${call.url}`);
    });

    const outcome = await controller.start({ file, parentId: 9 });

    expect(failure(outcome).error.code).toBe('invalid_response');
    expect(calls.map((call) => call.url)).toEqual([RESERVE_PATH, `${RESERVE_PATH}/7/parts`]);
});

test.each([
    ['HTTP', { url: 'http://provider.example/part-1' }],
    ['credentialed', { url: 'https://user:pass@provider.example/part-1' }],
    ['relative', { url: '/part-1' }],
])('rejects an %s signed URL without a PUT', async (_name, overrides) => {
    const { file } = trackedFile('abcdefghijkl');
    const { calls, controller } = testController((call) => {
        if (call.url === RESERVE_PATH) return jsonResponse({ upload: reservation() }, 201);
        if (call.url.endsWith('/parts')) return jsonResponse(signedPart(1, overrides));
        throw new Error(`unexpected request ${call.url}`);
    });

    const outcome = await controller.start({ file, parentId: 9 });

    expect(failure(outcome).error.code).toBe('invalid_response');
    expect(calls.map((call) => call.url)).toEqual([RESERVE_PATH, `${RESERVE_PATH}/7/parts`]);
});

test.each([
    ['Host', { Host: 'provider.example' }],
    ['Content-Length', { 'Content-Length': '8' }],
    ['X-XSRF-TOKEN', { 'X-XSRF-TOKEN': XSRF }],
    ['ETag', { ETag: '"part-etag"' }],
    [
        'a duplicate content-type with different case',
        { 'Content-Type': 'application/octet-stream', 'content-type': 'application/octet-stream' },
    ],
])('rejects a signed %s header without a PUT', async (_name, headers) => {
    const { file } = trackedFile('abcdefghijkl');
    const { calls, controller } = testController((call) => {
        if (call.url === RESERVE_PATH) return jsonResponse({ upload: reservation() }, 201);
        if (call.url.endsWith('/parts')) return jsonResponse(signedPart(1, { headers }));
        throw new Error(`unexpected request ${call.url}`);
    });

    const outcome = await controller.start({ file, parentId: 9 });

    expect(failure(outcome).error.code).toBe('invalid_response');
    expect(calls.map((call) => call.url)).toEqual([RESERVE_PATH, `${RESERVE_PATH}/7/parts`]);
});

test('rejects a signed part for a different part number without a PUT', async () => {
    const { file } = trackedFile('abcdefghijkl');
    const { calls, controller } = testController((call) => {
        if (call.url === RESERVE_PATH) return jsonResponse({ upload: reservation() }, 201);
        if (call.url.endsWith('/parts')) return jsonResponse(signedPart(2));
        throw new Error(`unexpected request ${call.url}`);
    });

    const outcome = await controller.start({ file, parentId: 9 });

    expect(failure(outcome).error.code).toBe('invalid_response');
    expect(calls).toHaveLength(2);
});

test('uploads the exact file once for proxy and reads back only on explicit reconcile', async () => {
    const file = new File(['abc'], 'report.pdf', { type: 'application/pdf' });
    const { calls, controller } = testController((call) => {
        if (call.url === RESERVE_PATH) {
            return jsonResponse(
                {
                    upload: proxyReservation({
                        name: 'report.pdf',
                        parent_id: null,
                        size_bytes: 3,
                        content_type: 'application/pdf',
                    }),
                },
                201,
            );
        }
        if (call.url.endsWith('/content')) return jsonResponse({ code: 'ambiguous' }, 502);
        if (call.url.endsWith('/finalize')) {
            return jsonResponse(
                proxyCompletion(
                    { name: 'report.pdf', parent_id: null, size_bytes: 3 },
                    { name: 'report.pdf', parent_id: null, size_bytes: 3, content_type: 'application/pdf' },
                ),
            );
        }
        throw new Error(`unexpected request ${call.url}`);
    });

    const first = await controller.start({ file });

    const ambiguous = failure(first);
    expect(ambiguous.kind).toBe('ambiguous');
    expect(ambiguous.error.code).toBe('ambiguous');
    expect(ambiguous.canReconcile).toBe(true);
    expect(calls.map((call) => call.url)).toEqual([RESERVE_PATH, `${RESERVE_PATH}/7/content`]);
    expect(calls[1].init.method).toBe('POST');
    expect(calls[1].init.body).toBe(file);
    expect(calls[1].init.credentials).toBe('same-origin');
    expect(calls[1].init.redirect).toBe('error');
    expect(headersOf(calls[1]).get('Accept')).toBe('application/json');
    expect(headersOf(calls[1]).get('Content-Type')).toBe('application/octet-stream');
    expect(headersOf(calls[1]).get('X-XSRF-TOKEN')).toBe(XSRF);
    // The browser generates the exact Content-Length from the File body. Setting
    // it (or Host) from script is forbidden and would not be trustworthy.
    expect(headersOf(calls[1]).has('Content-Length')).toBe(false);
    expect(headersOf(calls[1]).has('Host')).toBe(false);

    const reconciled = await controller.reconcile();

    expect(reconciled.kind).toBe('completed');
    expect(calls.map((call) => call.url)).toEqual([
        RESERVE_PATH,
        `${RESERVE_PATH}/7/content`,
        `${RESERVE_PATH}/7/finalize`,
    ]);
    expect(jsonBody(calls[2])).toEqual({});
    expect(calls.filter((call) => call.url.endsWith('/content'))).toHaveLength(1);
});

test('does not reconcile a lost part PUT because completion was never sent', async () => {
    const { file } = trackedFile('abcdefghijkl');
    let putAttempts = 0;
    const { calls, controller } = testController((call) => {
        if (call.url === RESERVE_PATH) return jsonResponse({ upload: reservation() }, 201);
        if (call.url.endsWith('/parts')) return jsonResponse(signedPart(jsonBody(call).part_number));
        if (call.url.startsWith('https://provider.example/')) {
            putAttempts += 1;
            throw new TypeError('network lost');
        }
        if (call.url.endsWith('/finalize')) return jsonResponse(completion());
        throw new Error(`unexpected request ${call.url}`);
    });

    const outcome = await controller.start({ file, parentId: 9 });

    const ambiguous = failure(outcome);
    expect(ambiguous.kind).toBe('ambiguous');
    expect(ambiguous.canReconcile).toBe(false);
    expect(putAttempts).toBe(1);
    expect(calls.map((call) => call.url)).toEqual([
        RESERVE_PATH,
        `${RESERVE_PATH}/7/parts`,
        'https://provider.example/part-1',
    ]);

    const reconciled = await controller.reconcile();
    expect(failure(reconciled).error.code).toBe('invalid_state');
    expect(putAttempts).toBe(1);
    expect(calls.some((call) => call.url.endsWith('/finalize'))).toBe(false);
});

test('does not retry a lost proxy content write', async () => {
    const file = new File(['abc'], 'report.pdf', { type: 'application/pdf' });
    let contentAttempts = 0;
    const { calls, controller } = testController((call) => {
        if (call.url === RESERVE_PATH) {
            return jsonResponse(
                {
                    upload: proxyReservation({
                        name: 'report.pdf',
                        parent_id: null,
                        size_bytes: 3,
                        content_type: 'application/pdf',
                    }),
                },
                201,
            );
        }
        if (call.url.endsWith('/content')) {
            contentAttempts += 1;
            throw new TypeError('network lost');
        }
        throw new Error(`unexpected request ${call.url}`);
    });

    const outcome = await controller.start({ file });

    const ambiguous = failure(outcome);
    expect(ambiguous.kind).toBe('ambiguous');
    expect(contentAttempts).toBe(1);
    expect(calls.map((call) => call.url)).toEqual([RESERVE_PATH, `${RESERVE_PATH}/7/content`]);

    await controller.reconcile();

    expect(contentAttempts).toBe(1);
    expect(calls.filter((call) => call.url.endsWith('/content'))).toHaveLength(1);
});

test('treats completion_pending as an explicit reconcile state without repeating writes', async () => {
    const file = new File(['abc'], 'report.pdf', { type: 'application/pdf' });
    const { calls, controller } = testController((call) => {
        if (call.url === RESERVE_PATH) {
            return jsonResponse(
                {
                    upload: proxyReservation({
                        name: 'report.pdf',
                        parent_id: null,
                        size_bytes: 3,
                        content_type: 'application/pdf',
                    }),
                },
                201,
            );
        }
        if (call.url.endsWith('/content')) {
            return jsonResponse({ code: 'completion_pending' }, 409);
        }
        if (call.url.endsWith('/finalize')) return jsonResponse({ code: 'completion_pending' }, 409);
        throw new Error(`unexpected request ${call.url}`);
    });

    const first = await controller.start({ file });

    const pending = failure(first);
    expect(pending.kind).toBe('ambiguous');
    expect(pending.error.code).toBe('completion_pending');
    expect(pending.canReconcile).toBe(true);
    expect(calls).toHaveLength(2);

    const reconciled = await controller.reconcile();

    expect(failure(reconciled).error.code).toBe('completion_pending');
    expect(calls.filter((call) => call.url.endsWith('/content'))).toHaveLength(1);
    expect(calls.filter((call) => call.url.endsWith('/finalize'))).toHaveLength(1);
});

test('does not retry an ambiguous finalize automatically', async () => {
    const { file } = trackedFile('abcdefghijkl');
    const { calls, controller } = testController((call) => {
        if (call.url === RESERVE_PATH) return jsonResponse({ upload: reservation() }, 201);
        if (call.url.endsWith('/parts')) return jsonResponse(signedPart(jsonBody(call).part_number));
        if (call.url.startsWith('https://provider.example/')) return new Response(null, { status: 200 });
        if (call.url.endsWith('/finalize')) return jsonResponse({ code: 'ambiguous' }, 502);
        throw new Error(`unexpected request ${call.url}`);
    });

    const outcome = await controller.start({ file, parentId: 9 });

    const ambiguous = failure(outcome);
    expect(ambiguous.kind).toBe('ambiguous');
    expect(ambiguous.error.code).toBe('ambiguous');
    expect(calls.filter((call) => call.url.endsWith('/finalize'))).toHaveLength(1);
});

test('does not fall back from failed multipart signing to proxy', async () => {
    const { file } = trackedFile('abcdefghijkl');
    const { calls, controller } = testController((call) => {
        if (call.url === RESERVE_PATH) return jsonResponse({ upload: reservation() }, 201);
        if (call.url.endsWith('/parts')) return jsonResponse({ code: 'unavailable' }, 503);
        throw new Error(`unexpected request ${call.url}`);
    });

    const outcome = await controller.start({ file, parentId: 9 });

    expect(failure(outcome).kind).toBe('failed');
    expect(calls.map((call) => call.url)).toEqual([RESERVE_PATH, `${RESERVE_PATH}/7/parts`]);
    expect(calls.some((call) => call.url.endsWith('/content'))).toBe(false);
});

test('cancels only when cancel is called explicitly and ignores late results', async () => {
    const { file } = trackedFile('abcdefghijkl');
    const parts = deferred<Response>();
    const { calls, controller } = testController((call) => {
        if (call.url === RESERVE_PATH) return jsonResponse({ upload: reservation() }, 201);
        if (call.url.endsWith('/parts')) return parts.promise;
        if (call.init.method === 'DELETE') {
            return jsonResponse({ status: 'aborted', upload: reservation({ status: 'aborted' }) });
        }
        throw new Error(`unexpected request ${call.url}`);
    });

    const startPromise = controller.start({ file, parentId: 9 });
    await until(() => calls.length === 2);
    expect(calls.filter((call) => call.init.method === 'DELETE')).toHaveLength(0);

    const cancelOutcome = await controller.cancel();
    expect(cancelOutcome.kind).toBe('cancelled');

    parts.resolve(jsonResponse(signedPart(1)));
    const startOutcome = await startPromise;

    expect(startOutcome.kind).toBe('cancelled');
    expect(calls.map((call) => call.url)).toEqual([RESERVE_PATH, `${RESERVE_PATH}/7/parts`, `${RESERVE_PATH}/7`]);
    expect(calls[2].init.method).toBe('DELETE');
    expect(headersOf(calls[2]).get('X-XSRF-TOKEN')).toBe(XSRF);
    expect(calls.some((call) => call.url.startsWith('https://provider.example/'))).toBe(false);
    expect(calls.some((call) => call.url.endsWith('/finalize'))).toBe(false);
});

test('does not cancel automatically after a failed write', async () => {
    const file = new File(['abc'], 'report.pdf', { type: 'application/pdf' });
    const { calls, controller } = testController((call) => {
        if (call.url === RESERVE_PATH) {
            return jsonResponse(
                {
                    upload: proxyReservation({
                        name: 'report.pdf',
                        parent_id: null,
                        size_bytes: 3,
                        content_type: 'application/pdf',
                    }),
                },
                201,
            );
        }
        if (call.url.endsWith('/content')) return jsonResponse({ code: 'too_large' }, 413);
        if (call.init.method === 'DELETE') {
            return jsonResponse({
                status: 'aborted',
                upload: proxyReservation({
                    status: 'aborted',
                    name: 'report.pdf',
                    parent_id: null,
                    size_bytes: 3,
                    content_type: 'application/pdf',
                }),
            });
        }
        throw new Error(`unexpected request ${call.url}`);
    });

    const outcome = await controller.start({ file });

    expect(failure(outcome).error.code).toBe('too_large');
    expect(failure(outcome).canReconcile).toBe(false);
    expect(calls.filter((call) => call.init.method === 'DELETE')).toHaveLength(0);

    const cancelled = await controller.cancel();
    expect(cancelled.kind).toBe('cancelled');
    const deleteCalls = calls.filter((call) => call.init.method === 'DELETE');
    expect(deleteCalls).toHaveLength(1);
    expect(headersOf(deleteCalls[0]).get('Accept')).toBe('application/json');
    expect(headersOf(deleteCalls[0]).has('Content-Type')).toBe(false);
    expect(headersOf(deleteCalls[0]).get('X-XSRF-TOKEN')).toBe(XSRF);
    expect(deleteCalls[0].init.credentials).toBe('same-origin');
    expect(deleteCalls[0].init.redirect).toBe('error');
    expect(deleteCalls[0].init.body).toBeUndefined();
});

test('rejects cancel before a reservation exists without a request', async () => {
    const { calls, controller } = testController(multipartHandler());
    const outcome = await controller.cancel();

    expect(failure(outcome).error.code).toBe('invalid_state');
    expect(calls).toHaveLength(0);
});

test('fails closed on malformed completion responses without a repeat call', async () => {
    const { file } = trackedFile('abcdefghijkl');
    const base = completion();
    const cases: unknown[] = [
        { ...base, status: 'pending' },
        { ...base, already_completed: 'yes' },
        { ...base, item: { ...base.item, id: 0 } },
        { ...base, item: { ...base.item, size_bytes: 13 } },
        { ...base, item: { ...base.item, name: 'other.pdf' } },
        { ...base, item: { ...base.item, parent_id: null } },
        { ...base, item: { ...base.item, mime_type: 'text/plain' } },
        { ...base, upload: { ...base.upload, id: 8 } },
    ];

    for (const response of cases) {
        const { calls, controller } = testController((call) => {
            if (call.url === RESERVE_PATH) return jsonResponse({ upload: reservation() }, 201);
            if (call.url.endsWith('/parts')) return jsonResponse(signedPart(jsonBody(call).part_number));
            if (call.url.startsWith('https://provider.example/')) return new Response(null, { status: 200 });
            return jsonResponse(response);
        });

        const outcome = await controller.start({ file, parentId: 9 });

        expect(failure(outcome).error.code).toBe('invalid_response');
        expect(calls.filter((call) => call.url.endsWith('/finalize'))).toHaveLength(1);
    }
});

test('never echoes provider error text or unknown codes', async () => {
    const { file } = trackedFile('abc');
    const { controller } = testController(() =>
        jsonResponse({ code: 'provider_secret_code', detail: 'X-Amz-Signature=secret' }, 500),
    );

    const outcome = await controller.start({ file });
    const ambiguous = failure(outcome);

    expect(ambiguous.kind).toBe('ambiguous');
    expect(ambiguous.error.code).toBe('unavailable');
    expect(JSON.stringify(outcome)).not.toContain('secret');
    expect(JSON.stringify(outcome)).not.toContain('X-Amz');
});

test('keeps signed URLs, XSRF tokens, and credentials out of state and outcomes', async () => {
    const { file } = trackedFile('abcdefghijkl');
    const { controller } = testController(multipartHandler());

    const states: string[] = [];
    controller.subscribe(() => states.push(JSON.stringify(controller.getState())));
    const outcome = await controller.start({ file, parentId: 9 });

    expect(outcome.kind).toBe('completed');
    const serialized = JSON.stringify(controller.getState()) + JSON.stringify(outcome) + states.join('');
    expect(serialized).not.toContain('provider.example');
    expect(serialized).not.toContain(XSRF);
    expect(serialized).not.toContain('X-Amz');
});

test('requires an XSRF token before any same-origin request', async () => {
    const { file } = trackedFile('abc');
    const { calls, controller } = testController(multipartHandler(), { xsrfToken: () => null });

    const outcome = await controller.start({ file });

    expect(failure(outcome).error.code).toBe('session');
    expect(calls).toHaveLength(0);
});

test('parses the XSRF cookie without exposing other cookies', () => {
    expect(xsrfTokenFromCookie('session=abc; XSRF-TOKEN=csrf%20token; other=1')).toBe('csrf token');
    expect(xsrfTokenFromCookie('session=abc')).toBeNull();
    expect(xsrfTokenFromCookie('XSRF-TOKEN=')).toBeNull();
    expect(xsrfTokenFromCookie('XSRF-TOKEN=%E0%A4%A')).toBeNull();
});

test('rejects a second start while an attempt is still unresolved', async () => {
    const { file } = trackedFile('abcdefghijkl');
    const parts = deferred<Response>();
    const { calls, controller } = testController((call) => {
        if (call.url === RESERVE_PATH) return jsonResponse({ upload: reservation() }, 201);
        if (call.url.endsWith('/parts')) return parts.promise;
        throw new Error(`unexpected request ${call.url}`);
    });

    const first = controller.start({ file, parentId: 9 });
    await until(() => calls.length === 2);
    const second = await controller.start({ file: new File(['x'], 'other.pdf') });

    expect(failure(second).error.code).toBe('invalid_state');

    parts.resolve(jsonResponse(signedPart(1)));
    await first;
    expect(calls).toHaveLength(3);
    expect(calls.filter((call) => call.url === RESERVE_PATH)).toHaveLength(1);
});

test('does not finalize after the completion deadline', async () => {
    const { file } = trackedFile('abcdefghijkl');
    let clock = NOW;
    let providerPuts = 0;
    const { calls, controller } = testController(
        (call) => {
            if (call.url === RESERVE_PATH) return jsonResponse({ upload: reservation() }, 201);
            if (call.url.endsWith('/parts')) return jsonResponse(signedPart(jsonBody(call).part_number));
            if (call.url.startsWith('https://provider.example/')) {
                providerPuts += 1;
                if (providerPuts === 2) clock = Date.parse(COMPLETION_DEADLINE);
                return new Response(null, { status: 200 });
            }
            if (call.url.endsWith('/finalize')) return jsonResponse(completion());
            throw new Error(`unexpected request ${call.url}`);
        },
        { now: () => clock },
    );

    const outcome = await controller.start({ file, parentId: 9 });

    expect(failure(outcome).error.code).toBe('expired');
    expect(calls.filter((call) => call.url.endsWith('/finalize'))).toHaveLength(0);
    expect(calls.map((call) => call.url)).toEqual([
        RESERVE_PATH,
        `${RESERVE_PATH}/7/parts`,
        'https://provider.example/part-1',
        `${RESERVE_PATH}/7/parts`,
        'https://provider.example/part-2',
    ]);
});

test('rejects a cancel response that does not prove the reservation was aborted', async () => {
    const file = new File(['abc'], 'report.pdf', { type: 'application/pdf' });
    const { calls, controller } = testController((call) => {
        if (call.url === RESERVE_PATH) {
            return jsonResponse(
                {
                    upload: proxyReservation({
                        name: 'report.pdf',
                        parent_id: null,
                        size_bytes: 3,
                        content_type: 'application/pdf',
                    }),
                },
                201,
            );
        }
        if (call.url.endsWith('/content')) return jsonResponse({ code: 'too_large' }, 413);
        if (call.init.method === 'DELETE') {
            return jsonResponse({
                status: 'completed',
                upload: proxyReservation({
                    name: 'report.pdf',
                    parent_id: null,
                    size_bytes: 3,
                    content_type: 'application/pdf',
                }),
            });
        }
        throw new Error(`unexpected request ${call.url}`);
    });

    await controller.start({ file });
    const outcome = await controller.cancel();

    expect(failure(outcome).kind).toBe('ambiguous');
    expect(failure(outcome).error.code).toBe('invalid_response');
    expect(failure(outcome).canReconcile).toBe(false);
    expect(controller.getState().phase).toBe('ambiguous');
    expect(calls.filter((call) => call.init.method === 'DELETE')).toHaveLength(1);
});

test('does not offer a reserve retry after a content failure', async () => {
    const file = new File(['abc'], 'report.pdf', { type: 'application/pdf' });
    const { calls, controller } = testController((call) => {
        if (call.url === RESERVE_PATH) {
            return jsonResponse(
                {
                    upload: proxyReservation({
                        name: 'report.pdf',
                        parent_id: null,
                        size_bytes: 3,
                        content_type: 'application/pdf',
                    }),
                },
                201,
            );
        }
        if (call.url.endsWith('/content')) return jsonResponse({ code: 'upload_failed' }, 500);
        throw new Error(`unexpected request ${call.url}`);
    });

    await controller.start({ file });
    const retry = await controller.retryReserve();

    expect(failure(retry).error.code).toBe('invalid_state');
    expect(calls.filter((call) => call.url === RESERVE_PATH)).toHaveLength(1);
});

test('reconciles once after an ambiguous finalize completion request', async () => {
    const { file } = trackedFile('abcdefghijkl');
    let finalizeAttempts = 0;
    const { calls, controller } = testController((call) => {
        if (call.url === RESERVE_PATH) return jsonResponse({ upload: reservation() }, 201);
        if (call.url.endsWith('/parts')) return jsonResponse(signedPart(jsonBody(call).part_number));
        if (call.url.startsWith('https://provider.example/')) return new Response(null, { status: 200 });
        if (call.url.endsWith('/finalize')) {
            finalizeAttempts += 1;
            return finalizeAttempts === 1 ? jsonResponse({ code: 'ambiguous' }, 502) : jsonResponse(completion());
        }
        throw new Error(`unexpected request ${call.url}`);
    });

    const outcome = await controller.start({ file, parentId: 9 });

    const ambiguous = failure(outcome);
    expect(ambiguous.kind).toBe('ambiguous');
    expect(ambiguous.canReconcile).toBe(true);
    expect(finalizeAttempts).toBe(1);

    const reconciled = await controller.reconcile();

    expect(reconciled.kind).toBe('completed');
    expect(finalizeAttempts).toBe(2);
    expect(calls.filter((call) => call.url.endsWith('/finalize'))).toHaveLength(2);
    expect(calls.filter((call) => call.url.startsWith('https://provider.example/'))).toHaveLength(2);
    expect(jsonBody(calls[calls.length - 1])).toEqual({});
});

test('does not reconcile definitive completion errors', async () => {
    const { file } = trackedFile('abcdefghijkl');
    const cases: Array<[number, string]> = [
        [409, 'part_mismatch'],
        [409, 'metadata_mismatch'],
        [409, 'object_not_found'],
        [502, 'completion_rejected'],
        [502, 'conditional_unsupported'],
        [413, 'too_large'],
    ];

    for (const [status, code] of cases) {
        const { calls, controller } = testController((call) => {
            if (call.url === RESERVE_PATH) return jsonResponse({ upload: reservation() }, 201);
            if (call.url.endsWith('/parts')) return jsonResponse(signedPart(jsonBody(call).part_number));
            if (call.url.startsWith('https://provider.example/')) return new Response(null, { status: 200 });
            if (call.url.endsWith('/finalize')) return jsonResponse({ code }, status);
            throw new Error(`unexpected request ${call.url}`);
        });

        const outcome = await controller.start({ file, parentId: 9 });
        const definitive = failure(outcome);

        expect(definitive.kind).toBe('failed');
        expect(definitive.error.code).toBe(code);
        expect(definitive.canReconcile).toBe(false);
        expect(controller.getState().phase).toBe('failed');

        const reconciled = await controller.reconcile();
        expect(failure(reconciled).error.code).toBe('invalid_state');
        expect(calls.filter((call) => call.url.endsWith('/finalize'))).toHaveLength(1);
    }
});

test('classifies a lost DELETE as ambiguous and retries only the same reservation explicitly', async () => {
    const file = new File(['abc'], 'report.pdf', { type: 'application/pdf' });
    let deleteAttempts = 0;
    const keyCalls: string[] = [];
    const { calls, controller } = testController(
        (call) => {
            if (call.url === RESERVE_PATH) {
                return jsonResponse(
                    {
                        upload: proxyReservation({
                            name: 'report.pdf',
                            parent_id: null,
                            size_bytes: 3,
                            content_type: 'application/pdf',
                        }),
                    },
                    201,
                );
            }
            if (call.url.endsWith('/content')) return jsonResponse({ code: 'ambiguous' }, 502);
            if (call.init.method === 'DELETE') {
                deleteAttempts += 1;
                if (deleteAttempts === 1) throw new TypeError('network lost');
                return jsonResponse({
                    status: 'aborted',
                    upload: proxyReservation({
                        status: 'aborted',
                        name: 'report.pdf',
                        parent_id: null,
                        size_bytes: 3,
                        content_type: 'application/pdf',
                    }),
                });
            }
            throw new Error(`unexpected request ${call.url}`);
        },
        {
            idempotencyKey: () => {
                const key = `key-${keyCalls.length + 1}`;
                keyCalls.push(key);
                return key;
            },
        },
    );

    await controller.start({ file });

    const lost = await controller.cancel();

    const ambiguous = failure(lost);
    expect(ambiguous.kind).toBe('ambiguous');
    expect(ambiguous.error.code).toBe('request');
    expect(ambiguous.canReconcile).toBe(false);
    expect(controller.getState().phase).toBe('ambiguous');
    expect(deleteAttempts).toBe(1);
    expect(calls).toHaveLength(3);

    // The ambiguous cancel still owns the reservation; start cannot replace the
    // attempt/key and no request may be sent.
    const blocked = await controller.start({ file });
    expect(failure(blocked).error.code).toBe('invalid_state');
    expect(calls).toHaveLength(3);
    expect(keyCalls).toEqual(['key-1']);

    const retried = await controller.cancel();

    expect(retried.kind).toBe('cancelled');
    expect(deleteAttempts).toBe(2);
    expect(calls).toHaveLength(4);
    expect(calls.filter((call) => call.init.method === 'DELETE').map((call) => call.url)).toEqual([
        `${RESERVE_PATH}/7`,
        `${RESERVE_PATH}/7`,
    ]);
    expect(keyCalls).toEqual(['key-1']);
});

test('does not retry a definitive cancel failure', async () => {
    const file = new File(['abc'], 'report.pdf', { type: 'application/pdf' });
    let deleteAttempts = 0;
    const { calls, controller } = testController((call) => {
        if (call.url === RESERVE_PATH) {
            return jsonResponse(
                {
                    upload: proxyReservation({
                        name: 'report.pdf',
                        parent_id: null,
                        size_bytes: 3,
                        content_type: 'application/pdf',
                    }),
                },
                201,
            );
        }
        if (call.url.endsWith('/content')) return jsonResponse({ code: 'ambiguous' }, 502);
        if (call.init.method === 'DELETE') {
            deleteAttempts += 1;
            return jsonResponse({ code: 'completed' }, 409);
        }
        throw new Error(`unexpected request ${call.url}`);
    });

    await controller.start({ file });
    const first = await controller.cancel();
    expect(failure(first).error.code).toBe('completed');
    expect(deleteAttempts).toBe(1);

    const second = await controller.cancel();
    expect(failure(second).error.code).toBe('completed');
    expect(deleteAttempts).toBe(1);
    expect(calls.filter((call) => call.init.method === 'DELETE')).toHaveLength(1);
});

test('notifies subscribers through the attempt and stops after unsubscribe', async () => {
    const file = new File(['abc'], 'report.pdf', { type: 'application/pdf' });
    const phases: string[] = [];
    const { controller } = testController((call) => {
        if (call.url === RESERVE_PATH) {
            return jsonResponse(
                {
                    upload: proxyReservation({
                        name: 'report.pdf',
                        parent_id: null,
                        size_bytes: 3,
                        content_type: 'application/pdf',
                    }),
                },
                201,
            );
        }
        if (call.url.endsWith('/content')) {
            return jsonResponse(
                proxyCompletion(
                    { name: 'report.pdf', parent_id: null, size_bytes: 3 },
                    { name: 'report.pdf', parent_id: null, size_bytes: 3, content_type: 'application/pdf' },
                ),
            );
        }
        throw new Error(`unexpected request ${call.url}`);
    });
    const unsubscribe = controller.subscribe(() => phases.push(controller.getState().phase));

    const outcome = await controller.start({ file });

    expect(outcome.kind).toBe('completed');
    expect(phases).toEqual(['reserving', 'uploading', 'completed']);
    expect(controller.getState().phase).toBe('completed');

    unsubscribe();
    const invalid = new File(['x'], 'report.pdf', { type: 'application/pdf' });
    Object.defineProperty(invalid, 'size', { value: 1.5 });
    await controller.start({ file: invalid });

    expect(phases).toEqual(['reserving', 'uploading', 'completed']);
});

test('releases the attempt after a terminal DELETE while preserving the truthful outcome', async () => {
    const file = new File(['abc'], 'report.pdf', { type: 'application/pdf' });
    const cases = [
        {
            name: 'completed',
            response: () => jsonResponse({ code: 'completed' }, 409),
            expectedKind: 'failed',
            expectedCode: 'completed',
        },
        {
            name: 'expired',
            response: () => jsonResponse({ code: 'expired' }, 410),
            expectedKind: 'failed',
            expectedCode: 'expired',
        },
        {
            name: 'aborted',
            response: () =>
                jsonResponse({
                    status: 'aborted',
                    upload: proxyReservation({
                        status: 'aborted',
                        name: 'report.pdf',
                        parent_id: null,
                        size_bytes: 3,
                        content_type: 'application/pdf',
                    }),
                }),
            expectedKind: 'cancelled',
            expectedCode: null,
        },
        {
            name: 'aborted-conflict',
            response: () => jsonResponse({ code: 'aborted' }, 409),
            expectedKind: 'failed',
            expectedCode: 'aborted',
        },
    ] as const;

    for (const terminal of cases) {
        const keyCalls: string[] = [];
        let reserveAttempts = 0;
        const { calls, controller } = testController(
            (call) => {
                if (call.url === RESERVE_PATH) {
                    reserveAttempts += 1;
                    return jsonResponse(
                        {
                            upload: proxyReservation({
                                name: 'report.pdf',
                                parent_id: null,
                                size_bytes: 3,
                                content_type: 'application/pdf',
                            }),
                        },
                        201,
                    );
                }
                if (call.url.endsWith('/content')) {
                    if (reserveAttempts === 1) return jsonResponse({ code: 'ambiguous' }, 502);
                    return jsonResponse(
                        proxyCompletion(
                            { name: 'report.pdf', parent_id: null, size_bytes: 3 },
                            {
                                name: 'report.pdf',
                                parent_id: null,
                                size_bytes: 3,
                                content_type: 'application/pdf',
                            },
                        ),
                    );
                }
                if (call.init.method === 'DELETE') return terminal.response();
                throw new Error(`unexpected request ${call.url}`);
            },
            {
                idempotencyKey: () => {
                    const key = `key-${keyCalls.length + 1}`;
                    keyCalls.push(key);
                    return key;
                },
            },
        );

        const started = await controller.start({ file });
        expect(failure(started).kind).toBe('ambiguous');
        expect(calls.filter((call) => call.init.method === 'DELETE')).toHaveLength(0);

        const cancelled = await controller.cancel();
        if (terminal.expectedKind === 'cancelled') {
            expect(cancelled.kind).toBe('cancelled');
        } else {
            const failureOutcome = failure(cancelled);
            expect(failureOutcome.kind).toBe('failed');
            expect(failureOutcome.error.code).toBe(terminal.expectedCode);
            expect(failureOutcome.canReconcile).toBe(false);
        }

        const terminalState = controller.getState();
        expect(terminalState.phase).toBe(terminal.expectedKind === 'cancelled' ? 'cancelled' : 'failed');
        expect(terminalState.reservation?.id).toBe(7);
        if (terminal.expectedCode === null) {
            expect(terminalState.outcome?.kind).toBe('cancelled');
        } else {
            if (!terminalState.outcome) throw new Error('expected a terminal outcome');
            expect(failure(terminalState.outcome).error.code).toBe(terminal.expectedCode);
        }
        expect(calls.filter((call) => call.init.method === 'DELETE')).toHaveLength(1);
        expect(keyCalls).toEqual(['key-1']);

        // The terminal reservation no longer owns the attempt; a fresh upload is
        // allowed and uses a new key. The failure/cancelled outcome was preserved.
        const restarted = await controller.start({ file });
        expect(restarted.kind).toBe('completed');
        expect(reserveAttempts).toBe(2);
        expect(keyCalls).toEqual(['key-1', 'key-2']);
        const reserves = calls.filter((call) => call.url === RESERVE_PATH);
        expect(reserves).toHaveLength(2);
        expect(jsonBody(reserves[1]).idempotency_key).toBe('key-2');
    }
});

test('does not release an attempt on pending, unknown, server, or lost DELETE', async () => {
    const file = new File(['abc'], 'report.pdf', { type: 'application/pdf' });
    const cases = [
        {
            name: 'pending',
            response: () => jsonResponse({ code: 'completion_pending' }, 409),
            expectedKind: 'ambiguous',
        },
        { name: 'unknown', response: () => jsonResponse({}, 409), expectedKind: 'failed' },
        { name: 'server', response: () => jsonResponse({ code: 'upload_failed' }, 500), expectedKind: 'ambiguous' },
        {
            name: 'lost',
            response: () => {
                throw new TypeError('network lost');
            },
            expectedKind: 'ambiguous',
        },
    ] as const;

    for (const item of cases) {
        const keyCalls: string[] = [];
        let reserveAttempts = 0;
        const { calls, controller } = testController(
            (call) => {
                if (call.url === RESERVE_PATH) {
                    reserveAttempts += 1;
                    return jsonResponse(
                        {
                            upload: proxyReservation({
                                name: 'report.pdf',
                                parent_id: null,
                                size_bytes: 3,
                                content_type: 'application/pdf',
                            }),
                        },
                        201,
                    );
                }
                if (call.url.endsWith('/content')) return jsonResponse({ code: 'ambiguous' }, 502);
                if (call.init.method === 'DELETE') return item.response();
                throw new Error(`unexpected request ${call.url}`);
            },
            {
                idempotencyKey: () => {
                    const key = `key-${keyCalls.length + 1}`;
                    keyCalls.push(key);
                    return key;
                },
            },
        );

        await controller.start({ file });
        const cancelled = await controller.cancel();
        expect(cancelled.kind).toBe(item.expectedKind);
        expect(controller.getState().reservation?.id).toBe(7);
        expect(calls.filter((call) => call.init.method === 'DELETE')).toHaveLength(1);

        const blocked = await controller.start({ file });
        expect(failure(blocked).error.code).toBe('invalid_state');
        expect(reserveAttempts).toBe(1);
        expect(keyCalls).toEqual(['key-1']);
        expect(calls.filter((call) => call.url === RESERVE_PATH)).toHaveLength(1);
        expect(calls.filter((call) => call.init.method === 'DELETE')).toHaveLength(1);
    }
});

test('allows explicit cancel and a fresh re-upload after a definitive pre-claim part mismatch', async () => {
    const { file } = trackedFile('abcdefghijkl');
    const keyCalls: string[] = [];
    let reserveAttempts = 0;
    let putAttempts = 0;
    let finalizeAttempts = 0;
    const { calls, controller } = testController(
        (call) => {
            if (call.url === RESERVE_PATH) {
                reserveAttempts += 1;
                return jsonResponse({ upload: reservation() }, 201);
            }
            if (call.url.endsWith('/parts')) return jsonResponse(signedPart(jsonBody(call).part_number));
            if (call.url.startsWith('https://provider.example/')) {
                putAttempts += 1;
                return putAttempts === 1
                    ? jsonResponse({ code: 'part_mismatch' }, 412)
                    : new Response(null, { status: 200 });
            }
            if (call.init.method === 'DELETE') {
                return jsonResponse({ status: 'aborted', upload: reservation({ status: 'aborted' }) });
            }
            if (call.url.endsWith('/finalize')) {
                finalizeAttempts += 1;
                return jsonResponse(completion());
            }
            throw new Error(`unexpected request ${call.url}`);
        },
        {
            idempotencyKey: () => {
                const key = `key-${keyCalls.length + 1}`;
                keyCalls.push(key);
                return key;
            },
        },
    );

    const first = await controller.start({ file, parentId: 9 });
    const mismatch = failure(first);
    expect(mismatch.kind).toBe('failed');
    expect(mismatch.error.code).toBe('part_rejected');
    expect(mismatch.canReconcile).toBe(false);
    expect(putAttempts).toBe(1);
    expect(finalizeAttempts).toBe(0);

    // No blind retry: the failed reservation must be cancelled first.
    const blocked = await controller.start({ file, parentId: 9 });
    expect(failure(blocked).error.code).toBe('invalid_state');
    expect(reserveAttempts).toBe(1);
    expect(putAttempts).toBe(1);
    expect(keyCalls).toEqual(['key-1']);

    const cancelled = await controller.cancel();
    expect(cancelled.kind).toBe('cancelled');

    const reuploaded = await controller.start({ file, parentId: 9 });
    expect(reuploaded.kind).toBe('completed');
    expect(reserveAttempts).toBe(2);
    expect(putAttempts).toBe(3);
    expect(finalizeAttempts).toBe(1);
    expect(keyCalls).toEqual(['key-1', 'key-2']);
    expect(calls.filter((call) => call.url === RESERVE_PATH)).toHaveLength(2);
    expect(calls.filter((call) => call.url.endsWith('/finalize'))).toHaveLength(1);
});

test('pins ambiguous multipart finalize to explicit reconcile without a re-PUT', async () => {
    const { file } = trackedFile('abcdefghijkl');
    const cases = [
        {
            name: 'lost',
            first: () => {
                throw new TypeError('network lost');
            },
        },
        { name: '500', first: () => jsonResponse({ code: 'upload_failed' }, 500) },
        { name: 'pending', first: () => jsonResponse({ code: 'completion_pending' }, 409) },
        { name: 'malformed', first: () => jsonResponse({}, 200) },
    ] as const;

    for (const item of cases) {
        let putAttempts = 0;
        let signAttempts = 0;
        let finalizeAttempts = 0;
        const { calls, controller } = testController((call) => {
            if (call.url === RESERVE_PATH) return jsonResponse({ upload: reservation() }, 201);
            if (call.url.endsWith('/parts')) {
                signAttempts += 1;
                return jsonResponse(signedPart(jsonBody(call).part_number));
            }
            if (call.url.startsWith('https://provider.example/')) {
                putAttempts += 1;
                return new Response(null, { status: 200 });
            }
            if (call.url.endsWith('/finalize')) {
                finalizeAttempts += 1;
                return finalizeAttempts === 1 ? item.first() : jsonResponse(completion());
            }
            throw new Error(`unexpected request ${call.url}`);
        });

        const outcome = await controller.start({ file, parentId: 9 });
        const ambiguous = failure(outcome);
        expect(ambiguous.kind).toBe('ambiguous');
        expect(ambiguous.canReconcile).toBe(true);
        expect(putAttempts).toBe(2);
        expect(signAttempts).toBe(2);
        expect(finalizeAttempts).toBe(1);

        const reconciled = await controller.reconcile();

        expect(reconciled.kind).toBe('completed');
        expect(putAttempts).toBe(2);
        expect(signAttempts).toBe(2);
        expect(finalizeAttempts).toBe(2);
        const finalizeCalls = calls.filter((call) => call.url.endsWith('/finalize'));
        expect(finalizeCalls).toHaveLength(2);
        expect(finalizeCalls.map((call) => jsonBody(call))).toEqual([{}, {}]);
    }
});
