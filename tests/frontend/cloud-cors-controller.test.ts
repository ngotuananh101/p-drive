/// <reference types="node" />
import { expect, test } from 'vitest';
import { CloudCorsController } from '../../resources/js/components/cloudCORS';

const now = Date.parse('2026-12-10T08:30:00Z');

function jsonResponse(body: unknown, status = 200) {
    return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });
}

function previewBody(expiresAt = '2026-12-10T08:35:00Z') {
    return {
        status: 'ready',
        origin: 'https://pdrive.example',
        destination: 'https://s3.example/acme-files',
        current_rules: [
            {
                id: 'rule-1',
                allowed_origins: ['https://other.example'],
                allowed_methods: ['GET'],
                allowed_headers: ['*'],
            },
        ],
        proposal: {
            action: 'append',
            rule: {
                allowed_origins: ['https://pdrive.example'],
                allowed_methods: ['PUT'],
                allowed_headers: ['content-type'],
            },
        },
        confirmation: 'opaque-token',
        expires_at: expiresAt,
        warnings: [],
    };
}

function appliedBody() {
    return {
        status: 'applied',
        origin: 'https://pdrive.example',
        destination: 'https://s3.example/acme-files',
        attempted: true,
        applied: true,
        verified: true,
        already_configured: false,
        rules: [
            {
                id: 'rule-1',
                allowed_origins: ['https://other.example'],
                allowed_methods: ['GET'],
                allowed_headers: ['*'],
            },
            {
                allowed_origins: ['https://pdrive.example'],
                allowed_methods: ['PUT'],
                allowed_headers: ['content-type'],
            },
        ],
    };
}

type FetchCall = { url: string; init: RequestInit };

function deferred<T>() {
    let resolve!: (value: T) => void;
    let reject!: (reason?: unknown) => void;
    const promise = new Promise<T>((done, fail) => {
        resolve = done;
        reject = fail;
    });
    return { promise, resolve, reject };
}

function bodyDeferredResponse(): {
    response: Response;
    resolve: (body: unknown) => void;
    bodyRequested: Promise<void>;
} {
    const body = deferred<unknown>();
    let markRequested!: () => void;
    const bodyRequested = new Promise<void>((resolve) => {
        markRequested = resolve;
    });
    const response = {
        ok: true,
        status: 200,
        json: () => {
            markRequested();
            return body.promise;
        },
    } as unknown as Response;
    return { response, resolve: (value) => body.resolve(value), bodyRequested };
}

function requestUrl(input: RequestInfo | URL) {
    if (typeof input === 'string') return input;
    if (input instanceof URL) return input.href;
    return input.url;
}

function sequencedFetch(queue: Array<() => Promise<Response>>) {
    const calls: FetchCall[] = [];
    const fetchImpl = (async (input: RequestInfo | URL, init: RequestInit = {}) => {
        calls.push({ url: requestUrl(input), init });
        const next = queue.shift();
        if (!next) throw new Error(`unexpected CORS request: ${requestUrl(input)}`);
        return next();
    }) as typeof fetch;
    return { calls, fetchImpl };
}

function controllerFor(fetchImpl: typeof fetch, clock: () => number = () => now) {
    return new CloudCorsController({
        connectionId: 12,
        fetchImpl,
        xsrfToken: () => 'csrf-token',
        now: clock,
    });
}

test('starts idle and never previews automatically', () => {
    const { calls, fetchImpl } = sequencedFetch([]);
    const controller = controllerFor(fetchImpl);

    expect(controller.getState()).toEqual({
        phase: 'idle',
        preview: null,
        previewError: null,
        confirmationUsable: false,
        confirmationExpired: false,
        outcome: null,
    });
    expect(calls).toHaveLength(0);
});

test('previews only on an explicit request and offers apply only for a ready confirmation', async () => {
    const { calls, fetchImpl } = sequencedFetch([async () => jsonResponse(previewBody())]);
    const controller = controllerFor(fetchImpl);

    await controller.preview();

    expect(calls.map((call) => call.url)).toEqual(['/clouds/12/cors/preview']);
    const state = controller.getState();
    expect(state.phase).toBe('preview');
    expect(state.previewError).toBeNull();
    expect(state.preview?.status).toBe('ready');
    expect(state.preview?.rules.status).toBe('read');
    expect(state.confirmationUsable).toBe(true);
    expect(state.confirmationExpired).toBe(false);
    expect(state.outcome).toBeNull();
});

test('applies exactly once with the confirmation and clears it on a verified success', async () => {
    const { calls, fetchImpl } = sequencedFetch([
        async () => jsonResponse(previewBody()),
        async () => jsonResponse(appliedBody()),
    ]);
    const controller = controllerFor(fetchImpl);
    await controller.preview();

    await controller.apply();

    expect(calls).toHaveLength(2);
    expect(calls[1].url).toBe('/clouds/12/cors/apply');
    expect(JSON.parse(calls[1].init.body as string)).toEqual({ confirmation: 'opaque-token' });
    const state = controller.getState();
    expect(state.phase).toBe('done');
    expect(state.outcome).toMatchObject({ kind: 'applied' });
    if (state.outcome?.kind !== 'applied') throw new Error('expected an applied outcome');
    expect(state.outcome.rules).toHaveLength(2);

    await controller.apply();
    expect(calls).toHaveLength(2);
});

test('blocks a double apply while the first is still in flight', async () => {
    const pending = deferred<Response>();
    const { calls, fetchImpl } = sequencedFetch([async () => jsonResponse(previewBody()), () => pending.promise]);
    const controller = controllerFor(fetchImpl);
    await controller.preview();

    const first = controller.apply();
    const second = controller.apply();
    expect(controller.getState().phase).toBe('applying');
    expect(calls).toHaveLength(2);

    pending.resolve(jsonResponse(appliedBody()));
    await Promise.all([first, second]);
    expect(calls).toHaveLength(2);
    expect(controller.getState().outcome).toMatchObject({ kind: 'applied' });
});

test('does not apply an expired confirmation and requires a fresh explicit preview', async () => {
    let clock = now;
    const { calls, fetchImpl } = sequencedFetch([
        async () => jsonResponse(previewBody('2026-12-10T08:35:00Z')),
        async () => jsonResponse(previewBody('2026-12-10T08:40:00Z')),
        async () => jsonResponse(appliedBody()),
    ]);
    const controller = controllerFor(fetchImpl, () => clock);
    await controller.preview();

    clock = Date.parse('2026-12-10T08:35:01Z');
    await controller.apply();

    expect(calls).toHaveLength(1);
    const expired = controller.getState();
    expect(expired.phase).toBe('preview');
    expect(expired.preview?.status).toBe('ready');
    expect(expired.confirmationUsable).toBe(false);
    expect(expired.confirmationExpired).toBe(true);

    await controller.preview();
    expect(calls).toHaveLength(2);
    expect(controller.getState().confirmationUsable).toBe(true);

    await controller.apply();
    expect(calls).toHaveLength(3);
    expect(controller.getState().outcome).toMatchObject({ kind: 'applied' });
});

test('expires a stale confirmation on a clock refresh without sending a request', async () => {
    let clock = now;
    const { calls, fetchImpl } = sequencedFetch([async () => jsonResponse(previewBody())]);
    const controller = controllerFor(fetchImpl, () => clock);
    await controller.preview();
    expect(controller.getState().confirmationUsable).toBe(true);

    clock = Date.parse('2026-12-10T08:35:00Z');
    controller.refreshExpiry();

    expect(calls).toHaveLength(1);
    const state = controller.getState();
    expect(state.phase).toBe('preview');
    expect(state.confirmationUsable).toBe(false);
    expect(state.confirmationExpired).toBe(true);

    await controller.apply();
    expect(calls).toHaveLength(1);
});

test('clears the token and requires a fresh preview when the provider reports the preview stale', async () => {
    const { calls, fetchImpl } = sequencedFetch([
        async () => jsonResponse(previewBody()),
        async () => jsonResponse({ code: 'cors_stale' }, 409),
        async () => jsonResponse(previewBody()),
    ]);
    const controller = controllerFor(fetchImpl);
    await controller.preview();

    await controller.apply();

    expect(calls).toHaveLength(2);
    const state = controller.getState();
    expect(state.phase).toBe('idle');
    expect(state.preview).toBeNull();
    expect(state.confirmationUsable).toBe(false);
    expect(state.outcome).toEqual({
        kind: 'not-applied',
        code: 'cors_stale',
        write: null,
        manualInstructions: null,
    });

    await controller.apply();
    expect(calls).toHaveLength(2);

    await controller.preview();
    expect(calls).toHaveLength(3);
});

test('never retries or auto-previews after a lost apply response', async () => {
    const { calls, fetchImpl } = sequencedFetch([
        async () => jsonResponse(previewBody()),
        async () => {
            throw new Error('connection reset');
        },
        async () => jsonResponse(previewBody()),
    ]);
    const controller = controllerFor(fetchImpl);
    await controller.preview();

    await controller.apply();

    expect(calls).toHaveLength(2);
    const state = controller.getState();
    expect(state.phase).toBe('done');
    expect(state.preview).toBeNull();
    expect(state.outcome).toEqual({
        kind: 'may-have-changed',
        code: null,
        write: null,
        manualInstructions: null,
    });

    await controller.apply();
    expect(calls).toHaveLength(2);

    await controller.preview();
    expect(calls).toHaveLength(3);
});

test('reports an attempted but unverified write honestly', async () => {
    const { calls, fetchImpl } = sequencedFetch([
        async () => jsonResponse(previewBody()),
        async () =>
            jsonResponse({ code: 'cors_readback_failed', attempted: true, applied: true, verified: false }, 502),
    ]);
    const controller = controllerFor(fetchImpl);
    await controller.preview();

    await controller.apply();

    expect(calls).toHaveLength(2);
    expect(controller.getState().outcome).toEqual({
        kind: 'may-have-changed',
        code: 'cors_readback_failed',
        write: { attempted: true, applied: true, verified: false },
        manualInstructions: null,
    });
});

test('treats a malformed successful payload as unverified instead of applied', async () => {
    const { calls, fetchImpl } = sequencedFetch([
        async () => jsonResponse(previewBody()),
        async () => jsonResponse({ status: 'applied', attempted: true, applied: true }),
    ]);
    const controller = controllerFor(fetchImpl);
    await controller.preview();

    await controller.apply();

    expect(calls).toHaveLength(2);
    expect(controller.getState().outcome).toEqual({
        kind: 'may-have-changed',
        code: null,
        write: null,
        manualInstructions: null,
    });
    expect(controller.getState().phase).toBe('done');
});

test('reports a failure without write evidence as not applied and offers no write action', async () => {
    const { calls, fetchImpl } = sequencedFetch([
        async () => jsonResponse(previewBody()),
        async () => jsonResponse({ code: 'cors_rule_limit', manual_instructions: 'remove or consolidate rules' }, 409),
    ]);
    const controller = controllerFor(fetchImpl);
    await controller.preview();

    await controller.apply();

    const state = controller.getState();
    expect(state.phase).toBe('idle');
    expect(state.preview).toBeNull();
    expect(state.outcome).toEqual({
        kind: 'not-applied',
        code: 'cors_rule_limit',
        write: null,
        manualInstructions: 'remove or consolidate rules',
    });
    expect(calls).toHaveLength(2);
});

test('maps a session failure on apply to a safe not-applied outcome', async () => {
    const { fetchImpl } = sequencedFetch([
        async () => jsonResponse(previewBody()),
        async () => jsonResponse(null, 401),
    ]);
    const controller = controllerFor(fetchImpl);
    await controller.preview();

    await controller.apply();

    expect(controller.getState().outcome).toEqual({
        kind: 'not-applied',
        code: 'session',
        write: null,
        manualInstructions: null,
    });
});

test('ignores a late preview result after the panel closes and clears the token', async () => {
    const pending = deferred<Response>();
    const { calls, fetchImpl } = sequencedFetch([() => pending.promise]);
    const controller = controllerFor(fetchImpl);

    const loading = controller.preview();
    expect(controller.getState().phase).toBe('previewing');

    controller.dispose();
    pending.resolve(jsonResponse(previewBody()));
    await loading;

    expect(calls).toHaveLength(1);
    expect(controller.getState()).toMatchObject({ phase: 'idle', preview: null, confirmationUsable: false });

    await controller.apply();
    expect(calls).toHaveLength(1);
});

test('previews at most once at a time', async () => {
    const pending = deferred<Response>();
    const { calls, fetchImpl } = sequencedFetch([() => pending.promise]);
    const controller = controllerFor(fetchImpl);

    const first = controller.preview();
    const second = controller.preview();
    expect(calls).toHaveLength(1);

    pending.resolve(jsonResponse(previewBody()));
    await Promise.all([first, second]);
    expect(controller.getState().phase).toBe('preview');
});

test('does not apply before a preview, while previewing, or while already applying', async () => {
    const pendingPreview = deferred<Response>();
    const { calls, fetchImpl } = sequencedFetch([() => pendingPreview.promise]);
    const controller = controllerFor(fetchImpl);

    await controller.apply();
    expect(calls).toHaveLength(0);

    const loading = controller.preview();
    await controller.apply();
    expect(calls).toHaveLength(1);

    pendingPreview.resolve(jsonResponse(previewBody()));
    await loading;
    expect(calls).toHaveLength(1);
});

test('retries a failed preview only on an explicit request', async () => {
    const { calls, fetchImpl } = sequencedFetch([
        async () => {
            throw new Error('offline');
        },
        async () => jsonResponse(previewBody()),
    ]);
    const controller = controllerFor(fetchImpl);

    await controller.preview();
    expect(controller.getState().previewError).toBe('request');
    expect(controller.getState().phase).toBe('idle');
    expect(calls).toHaveLength(1);

    await controller.preview();
    expect(calls).toHaveLength(2);
    expect(controller.getState().previewError).toBeNull();
    expect(controller.getState().preview?.status).toBe('ready');
});

test('maps a rejected preview to a safe retryable code', async () => {
    const { fetchImpl } = sequencedFetch([async () => jsonResponse({ code: 'origin_untrusted' }, 422)]);
    const controller = controllerFor(fetchImpl);

    await controller.preview();

    expect(controller.getState().previewError).toBe('origin_untrusted');
    expect(controller.getState().phase).toBe('idle');
});

test('does not preview or apply without a CSRF token', async () => {
    const { calls, fetchImpl } = sequencedFetch([]);
    const controller = new CloudCorsController({
        connectionId: 12,
        fetchImpl,
        xsrfToken: () => null,
        now: () => now,
    });

    await controller.preview();
    expect(controller.getState().previewError).toBe('session');
    await controller.apply();
    expect(calls).toHaveLength(0);
});

test('returns to idle without an outcome when the panel closes during an apply', async () => {
    const pending = deferred<Response>();
    const { calls, fetchImpl } = sequencedFetch([async () => jsonResponse(previewBody()), () => pending.promise]);
    const controller = controllerFor(fetchImpl);
    await controller.preview();

    const apply = controller.apply();
    expect(controller.getState().phase).toBe('applying');

    controller.dispose();
    pending.resolve(jsonResponse(appliedBody()));
    await apply;

    expect(calls).toHaveLength(2);
    expect(controller.getState()).toEqual({
        phase: 'idle',
        preview: null,
        previewError: null,
        confirmationUsable: false,
        confirmationExpired: false,
        outcome: null,
    });
});

test('does not read or wait for the apply body once the panel is disposed', async () => {
    // The body never resolves: only the request-level generation guard can settle
    // the apply, so a missing guard leaves the promise hanging and fails this test.
    const stuck = deferred<unknown>();
    const stuckResponse = { ok: true, status: 200, json: () => stuck.promise } as unknown as Response;
    const pending = deferred<Response>();
    const { fetchImpl } = sequencedFetch([async () => jsonResponse(previewBody()), () => pending.promise]);
    const controller = controllerFor(fetchImpl);
    await controller.preview();

    const apply = controller.apply();
    controller.dispose();
    pending.resolve(stuckResponse);

    const settled = await Promise.race([
        apply.then(() => 'settled' as const),
        new Promise<'pending'>((resolve) => setTimeout(() => resolve('pending'), 100)),
    ]);

    expect(settled).toBe('settled');
    expect(controller.getState().phase).toBe('idle');
});

test('does not let a stale apply body overwrite a newer preview', async () => {
    const late = bodyDeferredResponse();
    const { calls, fetchImpl } = sequencedFetch([
        async () => jsonResponse(previewBody()),
        async () => late.response,
        async () => jsonResponse(previewBody('2026-12-10T08:40:00Z')),
    ]);
    const controller = controllerFor(fetchImpl);
    await controller.preview();

    const apply = controller.apply();
    // Wait until the apply has passed the request-level guard and is reading the
    // body, so only the body-completion guard can reject the stale result.
    await late.bodyRequested;

    controller.dispose();
    await controller.preview();
    expect(calls).toHaveLength(3);
    expect(controller.getState().preview?.expiresAtMs).toBe(Date.parse('2026-12-10T08:40:00Z'));

    late.resolve(appliedBody());
    await apply;

    const state = controller.getState();
    expect(state.phase).toBe('preview');
    expect(state.preview?.expiresAtMs).toBe(Date.parse('2026-12-10T08:40:00Z'));
    expect(state.outcome).toBeNull();
    expect(state.confirmationUsable).toBe(true);
});

test('treats an already-expired preview confirmation as unusable without a request', async () => {
    const { calls, fetchImpl } = sequencedFetch([async () => jsonResponse(previewBody('2026-12-10T08:29:00Z'))]);
    const controller = controllerFor(fetchImpl);

    await controller.preview();

    const state = controller.getState();
    expect(state.phase).toBe('preview');
    expect(state.confirmationUsable).toBe(false);
    expect(state.confirmationExpired).toBe(true);

    await controller.apply();
    expect(calls).toHaveLength(1);
    expect(controller.getState().phase).toBe('preview');
    expect(controller.getState().outcome).toBeNull();
});

test('refuses a ready preview that does not carry readable current rules', async () => {
    const body = previewBody() as Record<string, unknown>;
    delete body.current_rules;
    const { calls, fetchImpl } = sequencedFetch([async () => jsonResponse(body)]);
    const controller = controllerFor(fetchImpl);

    await controller.preview();

    const state = controller.getState();
    expect(state.phase).toBe('idle');
    expect(state.preview).toBeNull();
    expect(state.previewError).toBe('request');
    expect(state.confirmationUsable).toBe(false);

    await controller.apply();
    expect(calls).toHaveLength(1);
});
