/// <reference types="node" />
import { expect, test } from 'vitest';
import {
    CloudDeleteRequestError,
    deleteCloudConnection,
    withoutCloudConnection,
} from '../../resources/js/components/CloudConnectionDelete';
import type { CloudConnection } from '../../resources/js/components/workspace';

const connection: CloudConnection = { id: 12, provider: 's3', display_name: 'Team bucket', status: 'active' };
const other: CloudConnection = { id: 3, provider: 'google', display_name: 'Google Drive', status: 'active' };

type FetchCall = { url: string; init: RequestInit };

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

async function deleteFailure(status: number, body: unknown = null) {
    const { fetchImpl } = recordingFetch(() => jsonResponse(body, status));
    try {
        await deleteCloudConnection(12, 'Team bucket', 'token', fetchImpl);
    } catch (error) {
        return error as CloudDeleteRequestError;
    }
    throw new Error('Expected deleteCloudConnection to reject');
}

test('sends an exact-name confirmation with the CSRF token', async () => {
    const { calls, fetchImpl } = recordingFetch(() => jsonResponse({ id: 12 }));

    await deleteCloudConnection(12, 'Team bucket', 'csrf-token', fetchImpl);

    expect(calls).toHaveLength(1);
    expect(calls[0].url).toBe('/clouds/12');
    expect(calls[0].init.method).toBe('DELETE');
    expect(calls[0].init.credentials).toBe('same-origin');
    expect(calls[0].init.redirect).toBe('error');
    expect(calls[0].init.body).toBe(JSON.stringify({ name: 'Team bucket' }));
    const headers = new Headers(calls[0].init.headers);
    expect(headers.get('Accept')).toBe('application/json');
    expect(headers.get('Content-Type')).toBe('application/json');
    expect(headers.get('X-XSRF-TOKEN')).toBe('csrf-token');
});

test('rejects a missing CSRF token before sending any request', async () => {
    const { calls, fetchImpl } = recordingFetch(() => jsonResponse({ id: 12 }));

    await expect(deleteCloudConnection(12, 'Team bucket', '   ', fetchImpl)).rejects.toMatchObject({
        code: 'session',
    });
    expect(calls).toHaveLength(0);
});

test.each([
    [401, null, 'session'],
    [419, null, 'session'],
    [404, null, 'notFound'],
    [409, { code: 'name_mismatch' }, 'name_mismatch'],
    [409, { code: 'trash_pending' }, 'trash_pending'],
    [409, { code: 'operations_pending' }, 'operations_pending'],
    [409, { code: 'busy' }, 'busy'],
    [409, { code: 'unexpected' }, 'request'],
    [422, { field: 'name' }, 'invalid'],
    [400, null, 'invalid'],
    [415, null, 'invalid'],
    [503, null, 'request'],
] as const)('maps status %d and body %j to %s', async (status, body, code) => {
    const error = await deleteFailure(status, body);

    expect(error).toBeInstanceOf(CloudDeleteRequestError);
    expect(error.code).toBe(code);
});

test('maps a network failure to a safe request error', async () => {
    const fetchImpl = (async () => {
        throw new TypeError('network down');
    }) as typeof fetch;

    await expect(deleteCloudConnection(12, 'Team bucket', 'token', fetchImpl)).rejects.toMatchObject({
        code: 'request',
    });
});

test('removes only the deleted connection and keeps the other cards', () => {
    const clouds = [connection, other];

    expect(withoutCloudConnection(clouds, connection.id)).toEqual([other]);
    expect(withoutCloudConnection(clouds, 99)).toBe(clouds);
});
