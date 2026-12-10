/// <reference types="node" />
import { expect, test } from 'vitest';
import {
    CloudCorsController,
    CorsRequestError,
    postCorsApply,
    postCorsPreview,
    xsrfTokenFromCookie,
} from '../../resources/js/components/cloudCORS';

type FetchCall = { url: string; init: RequestInit };

const now = Date.parse('2026-12-10T08:30:00Z');

function requestUrl(input: RequestInfo | URL) {
    if (typeof input === 'string') return input;
    if (input instanceof URL) return input.href;
    return input.url;
}

function recordingFetch(response: Response | (() => Response)) {
    const calls: FetchCall[] = [];
    const fetchImpl = (async (input: RequestInfo | URL, init: RequestInit = {}) => {
        calls.push({ url: requestUrl(input), init });
        return typeof response === 'function' ? response() : response;
    }) as typeof fetch;
    return { calls, fetchImpl };
}

function jsonResponse(body: unknown, status = 200) {
    return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });
}

function previewBody() {
    return {
        status: 'ready',
        origin: 'https://pdrive.example',
        destination: 'https://s3.example/acme-files',
        current_rules: [],
        proposal: {
            action: 'append',
            rule: {
                allowed_origins: ['https://pdrive.example'],
                allowed_methods: ['PUT'],
                allowed_headers: ['content-type'],
            },
        },
        confirmation: 'opaque-token',
        expires_at: '2026-12-10T08:35:00Z',
        warnings: [],
    };
}

test('reads the XSRF token from the request cookie', () => {
    expect(xsrfTokenFromCookie('foo=bar; XSRF-TOKEN=abc%2Fdef%3D')).toBe('abc/def=');
    expect(xsrfTokenFromCookie('XSRF-TOKEN=only')).toBe('only');
    expect(xsrfTokenFromCookie('foo=bar')).toBeNull();
    expect(xsrfTokenFromCookie('')).toBeNull();
    expect(xsrfTokenFromCookie('XSRF-TOKEN=%E0%A4%A')).toBeNull();
});

test('preview posts to the preview endpoint with the CSRF token and no body', async () => {
    const { calls, fetchImpl } = recordingFetch(() => jsonResponse(previewBody()));

    const response = await postCorsPreview(12, 'csrf-token', fetchImpl);

    expect(response.ok).toBe(true);
    expect(calls).toHaveLength(1);
    expect(calls[0].url).toBe('/clouds/12/cors/preview');
    expect(calls[0].init.method).toBe('POST');
    expect(calls[0].init.body).toBeUndefined();
    expect(calls[0].init.credentials).toBe('same-origin');
    expect(calls[0].init.redirect).toBe('error');
    const headers = new Headers(calls[0].init.headers);
    expect(headers.get('Accept')).toBe('application/json');
    expect(headers.get('X-XSRF-TOKEN')).toBe('csrf-token');
    expect(headers.get('Content-Type')).toBeNull();
});

test('preview never sends a request without a CSRF token', async () => {
    const { calls, fetchImpl } = recordingFetch(() => jsonResponse(previewBody()));

    await expect(postCorsPreview(12, '   ', fetchImpl)).rejects.toMatchObject({ code: 'session' });
    expect(calls).toHaveLength(0);
});

test('apply posts exactly the confirmation and no rule, origin, or provider fields', async () => {
    const { calls, fetchImpl } = recordingFetch(() => jsonResponse({ status: 'unchanged' }));

    await postCorsApply(12, 'opaque-token', 'csrf-token', fetchImpl);

    expect(calls).toHaveLength(1);
    expect(calls[0].url).toBe('/clouds/12/cors/apply');
    expect(calls[0].init.method).toBe('POST');
    expect(calls[0].init.credentials).toBe('same-origin');
    expect(calls[0].init.redirect).toBe('error');
    const rawBody = calls[0].init.body;
    expect(typeof rawBody).toBe('string');
    const body = JSON.parse(rawBody as string) as Record<string, unknown>;
    expect(Object.keys(body)).toEqual(['confirmation']);
    expect(body.confirmation).toBe('opaque-token');
    const headers = new Headers(calls[0].init.headers);
    expect(headers.get('Accept')).toBe('application/json');
    expect(headers.get('Content-Type')).toBe('application/json');
    expect(headers.get('X-XSRF-TOKEN')).toBe('csrf-token');
});

test('apply sends no request for a blank confirmation or a blank CSRF token', async () => {
    const { calls, fetchImpl } = recordingFetch(() => jsonResponse({ status: 'unchanged' }));

    await expect(postCorsApply(12, '  ', 'csrf-token', fetchImpl)).rejects.toBeInstanceOf(CorsRequestError);
    await expect(postCorsApply(12, 'opaque-token', '', fetchImpl)).rejects.toMatchObject({ code: 'session' });
    expect(calls).toHaveLength(0);
});

test('maps a transport failure to a safe request error', async () => {
    const failing = (async () => {
        throw new Error('network down');
    }) as typeof fetch;

    await expect(postCorsPreview(12, 'csrf-token', failing)).rejects.toMatchObject({ code: 'request' });
    await expect(postCorsApply(12, 'opaque-token', 'csrf-token', failing)).rejects.toMatchObject({
        code: 'request',
    });
});

test('a preview never calls the apply endpoint', async () => {
    const { calls, fetchImpl } = recordingFetch(() => jsonResponse(previewBody()));
    const controller = new CloudCorsController({
        connectionId: 12,
        fetchImpl,
        xsrfToken: () => 'csrf-token',
        now: () => now,
    });

    await controller.preview();

    expect(calls.map((call) => call.url)).toEqual(['/clouds/12/cors/preview']);
});
