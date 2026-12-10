/// <reference types="node" />
import { readFileSync } from 'node:fs';
import { expect, test } from 'vitest';
import {
    CloudEditLoader,
    applyCloudConnectionSummary,
    buildCloudUpdateRequest,
    cloudEditRotationState,
    initialCloudEditSession,
    loadCloudEditDetails,
    loadedCloudEditSession,
    parseCloudConnectionSummary,
    parseCloudEditDetails,
    replacementCredentialError,
    updateCloudConnection,
    type CloudEditDetails,
    type CloudEditSession,
    type CloudUpdateRequest,
} from '../../resources/js/components/CloudConnectionEdit';
import type { CloudConnection } from '../../resources/js/components/workspace';

const fullDetails: CloudEditDetails = {
    id: 12,
    display_name: 'Team bucket',
    provider: 's3',
    revision: 'q2r8vQ-opaque-revision',
    s3: {
        endpoint: 'https://s3.us-east-1.amazonaws.com',
        bucket: 'acme-files',
        region: 'us-east-1',
        access_key_id: 'AKIAIOSFODNN7EXAMPLE',
        temporary_credentials: false,
        direct_download: false,
    },
};

const legacyFullDetails = {
    ...fullDetails,
    s3: {
        endpoint: fullDetails.s3!.endpoint,
        bucket: fullDetails.s3!.bucket,
        region: fullDetails.s3!.region,
        access_key_id: fullDetails.s3!.access_key_id,
        temporary_credentials: fullDetails.s3!.temporary_credentials,
    },
} as unknown as CloudEditDetails;

const directDownloadDetails: CloudEditDetails = {
    ...fullDetails,
    s3: { ...fullDetails.s3!, direct_download: true },
};

const activeConnection: CloudConnection = {
    id: 12,
    provider: 's3',
    display_name: 'Team bucket',
    status: 'active',
};

const summary: CloudConnection = {
    id: 12,
    provider: 's3',
    display_name: 'Team bucket',
    status: 'active',
};

type FetchCall = { url: string; init: RequestInit };

function requestUrl(input: RequestInfo | URL) {
    if (typeof input === 'string') return input;
    if (input instanceof URL) return input.href;
    return input.url;
}

function requestBody(init: RequestInit) {
    return typeof init.body === 'string' ? JSON.parse(init.body) : null;
}

function jsonResponse(body: unknown, status = 200) {
    return new Response(JSON.stringify(body), {
        status,
        headers: { 'Content-Type': 'application/json' },
    });
}

function recordingFetch(response: Response | (() => Response)) {
    const calls: FetchCall[] = [];
    const fetchImpl = (async (input: RequestInfo | URL, init: RequestInit = {}) => {
        calls.push({ url: requestUrl(input), init });
        return typeof response === 'function' ? response() : response;
    }) as typeof fetch;
    return { calls, fetchImpl };
}

function deferredFetch(ignoreAbort = false) {
    const calls: { url: string; init: RequestInit; signal: AbortSignal }[] = [];
    const resolvers: Array<(response: Response) => void> = [];
    const fetchImpl = ((input: RequestInfo | URL, init: RequestInit = {}) => {
        const signal = init.signal as AbortSignal;
        calls.push({ url: requestUrl(input), init, signal });
        return new Promise<Response>((resolve, reject) => {
            resolvers.push(resolve);
            if (!ignoreAbort) {
                signal.addEventListener('abort', () => reject(new DOMException('Aborted', 'AbortError')), {
                    once: true,
                });
            }
        });
    }) as typeof fetch;
    return {
        calls,
        fetchImpl,
        resolve(index: number, response: Response) {
            resolvers[index](response);
        },
    };
}

function updateErrorResponse(status: number, body: unknown = null) {
    return jsonResponse(body, status);
}

async function updateFailure(status: number, body: unknown = null) {
    const { fetchImpl } = recordingFetch(() => updateErrorResponse(status, body));
    try {
        await updateCloudConnection(12, { name: 'Team bucket', revision: 'opaque' }, 'token', fetchImpl);
    } catch (error) {
        return error as Error & { code?: string; field?: string | null };
    }
    throw new Error('Expected updateCloudConnection to reject');
}

test('parses only the allowlisted full S3 edit details', () => {
    const parsed = parseCloudEditDetails({
        ...fullDetails,
        secret_access_key: 'super-secret',
        session_token: 'session-token',
        s3: {
            ...fullDetails.s3,
            secret_access_key: 'super-secret',
            session_token: 'session-token',
            access_key_id: 'AKIAIOSFODNN7EXAMPLE',
        },
    });

    expect(parsed).toEqual(fullDetails);
    expect(JSON.stringify(parsed)).not.toContain('super-secret');
    expect(JSON.stringify(parsed)).not.toContain('session-token');
});

test('defaults a legacy S3 response without direct_download to off', () => {
    const parsed = parseCloudEditDetails(legacyFullDetails);

    expect(parsed).toEqual({
        ...legacyFullDetails,
        s3: { ...legacyFullDetails.s3, direct_download: false },
    });
    expect(parsed?.s3?.direct_download).toBe(false);
});

test('preserves an explicit direct_download true or false', () => {
    expect(parseCloudEditDetails(directDownloadDetails)?.s3?.direct_download).toBe(true);
    expect(parseCloudEditDetails(fullDetails)?.s3?.direct_download).toBe(false);
});

test('keeps safe basic details for detail_status and drops unavailable s3 data', () => {
    const parsed = parseCloudEditDetails({
        id: 12,
        display_name: 'Team bucket',
        provider: 's3',
        revision: 'opaque',
        detail_status: 'unreadable',
        s3: fullDetails.s3,
    });

    expect(parsed).toEqual({
        id: 12,
        display_name: 'Team bucket',
        provider: 's3',
        revision: 'opaque',
        detail_status: 'unreadable',
    });
});

test('omits s3 for non-S3 providers even if the response includes it', () => {
    const parsed = parseCloudEditDetails({
        id: 3,
        display_name: 'Google Drive',
        provider: 'google',
        revision: 'opaque',
        s3: { ...fullDetails.s3, direct_download: true },
    });

    expect(parsed).toEqual({ id: 3, display_name: 'Google Drive', provider: 'google', revision: 'opaque' });
});

test('ignores detail_status for non-S3 providers', () => {
    expect(
        parseCloudEditDetails({
            id: 3,
            display_name: 'Google Drive',
            provider: 'google',
            revision: 'opaque',
            detail_status: 'unreadable',
        }),
    ).toEqual({ id: 3, display_name: 'Google Drive', provider: 'google', revision: 'opaque' });
});

test.each([
    [{ ...fullDetails, id: 0 }],
    [{ ...fullDetails, id: 1.5 }],
    [{ ...fullDetails, provider: 'unknown' }],
    [{ ...fullDetails, revision: '' }],
    [{ ...fullDetails, display_name: '' }],
    [{ ...fullDetails, detail_status: 'secret-error' }],
    [{ ...fullDetails, s3: undefined }],
    [{ ...fullDetails, s3: { ...fullDetails.s3, access_key_id: 42 } }],
    [{ ...fullDetails, s3: { ...fullDetails.s3, temporary_credentials: 'yes' } }],
    [{ ...fullDetails, s3: { ...fullDetails.s3, direct_download: null } }],
    [{ ...fullDetails, s3: { ...fullDetails.s3, direct_download: 'yes' } }],
    [{ ...fullDetails, s3: { ...fullDetails.s3, direct_download: 1 } }],
])('rejects malformed edit details %#', (value) => {
    expect(parseCloudEditDetails(value)).toBeNull();
});

test('parses only the public connection summary fields', () => {
    expect(
        parseCloudConnectionSummary({
            ...summary,
            revision: 'opaque',
            access_key_id: 'AKIA',
            secret_access_key: 'secret',
        }),
    ).toEqual(summary);
    expect(parseCloudConnectionSummary({ ...summary, provider: 'unknown' })).toBeNull();
    expect(parseCloudConnectionSummary({ ...summary, display_name: '' })).toBeNull();
});

test('loads edit details from the no-store owner route with an abort signal', async () => {
    const { calls, fetchImpl } = recordingFetch(jsonResponse({ connection: fullDetails }));
    const controller = new AbortController();

    await expect(loadCloudEditDetails(12, controller.signal, fetchImpl)).resolves.toEqual(fullDetails);

    expect(calls[0].url).toBe('/clouds/12/edit');
    expect(calls[0].init.method ?? 'GET').toBe('GET');
    expect(calls[0].init.credentials).toBe('same-origin');
    expect(new Headers(calls[0].init.headers).get('Accept')).toBe('application/json');
    expect(calls[0].init.signal).toBe(controller.signal);
});

test.each([
    [404, 'notFound'],
    [401, 'session'],
    [419, 'session'],
    [500, 'request'],
])('maps edit-detail load failures safely (%i)', async (status, code) => {
    const { fetchImpl } = recordingFetch(() => jsonResponse({ error: 'raw provider text' }, status));
    const controller = new AbortController();

    const error = await loadCloudEditDetails(12, controller.signal, fetchImpl).catch((reason) => reason);
    expect(error).toMatchObject({ code });
    expect(String(error)).not.toContain('raw provider text');
});

test('rejects a malformed edit-detail response instead of rendering it', async () => {
    const { fetchImpl } = recordingFetch(() => jsonResponse({ connection: { ...fullDetails, s3: undefined } }));
    await expect(loadCloudEditDetails(12, new AbortController().signal, fetchImpl)).rejects.toMatchObject({
        code: 'request',
    });
});

test('rejects a malformed present direct_download instead of treating it as off', async () => {
    const { fetchImpl } = recordingFetch(() =>
        jsonResponse({ connection: { ...fullDetails, s3: { ...fullDetails.s3, direct_download: 'yes' } } }),
    );

    await expect(loadCloudEditDetails(12, new AbortController().signal, fetchImpl)).rejects.toMatchObject({
        code: 'request',
    });
});

test('CloudEditLoader aborts the previous request and ignores its stale response', async () => {
    const deferred = deferredFetch(true);
    const loader = new CloudEditLoader();

    const first = loader.load(12, deferred.fetchImpl);
    const second = loader.load(13, deferred.fetchImpl);

    expect(deferred.calls).toHaveLength(2);
    expect(deferred.calls[0].signal.aborted).toBe(true);
    expect(deferred.calls[1].signal.aborted).toBe(false);

    deferred.resolve(1, jsonResponse({ connection: { ...fullDetails, id: 13, display_name: 'Second' } }));
    deferred.resolve(0, jsonResponse({ connection: fullDetails }));

    await expect(first).resolves.toBeNull();
    await expect(second).resolves.toMatchObject({ id: 13, display_name: 'Second' });
});

test('CloudEditLoader reports no result after closing while the request is pending', async () => {
    const deferred = deferredFetch();
    const loader = new CloudEditLoader();

    const pending = loader.load(12, deferred.fetchImpl);
    loader.close();

    expect(deferred.calls[0].signal.aborted).toBe(true);
    deferred.resolve(0, jsonResponse({ connection: fullDetails }));

    await expect(pending).resolves.toBeNull();
});

test('sends a name-only PATCH without credential fields', async () => {
    const { calls, fetchImpl } = recordingFetch(jsonResponse(summary));
    const request: CloudUpdateRequest = { name: 'Team bucket', revision: 'q2r8vQ-opaque-revision' };

    await expect(updateCloudConnection(12, request, 'csrf-token', fetchImpl)).resolves.toEqual(summary);

    expect(calls[0].url).toBe('/clouds/12');
    expect(calls[0].init.method).toBe('PATCH');
    expect(calls[0].init.credentials).toBe('same-origin');
    expect(calls[0].init.redirect).toBe('error');
    const headers = new Headers(calls[0].init.headers);
    expect(headers.get('Accept')).toBe('application/json');
    expect(headers.get('Content-Type')).toBe('application/json');
    expect(headers.get('X-XSRF-TOKEN')).toBe('csrf-token');
    expect(requestBody(calls[0].init)).toEqual(request);
});

test('sends both replacement fields on rotation and trims only the access key', async () => {
    const { calls, fetchImpl } = recordingFetch(jsonResponse(summary));
    const request = buildCloudUpdateRequest(fullDetails, '  New name  ', '  AKIANEWACCESSKEY0001  ', ' new-secret ');

    expect(request).toEqual({
        name: 'New name',
        revision: fullDetails.revision,
        access_key: 'AKIANEWACCESSKEY0001',
        secret_key: ' new-secret ',
    });

    await updateCloudConnection(12, request, 'csrf-token', fetchImpl);
    expect(requestBody(calls[0].init)).toEqual(request);
});

test('blank replacement inputs build a name-only request', () => {
    expect(buildCloudUpdateRequest(fullDetails, 'Team bucket', '', '')).toEqual({
        name: 'Team bucket',
        revision: fullDetails.revision,
    });
    expect(buildCloudUpdateRequest(fullDetails, 'Team bucket', '   ', '\n\t')).toEqual({
        name: 'Team bucket',
        revision: fullDetails.revision,
    });
});

test('omits an unchanged direct_download setting from the PATCH', () => {
    const request = buildCloudUpdateRequest(fullDetails, 'Team bucket', '', '', false);

    expect(request).toEqual({ name: 'Team bucket', revision: fullDetails.revision });
    expect('direct_download' in request).toBe(false);
});

test('sends an explicit true direct_download change at the top level', () => {
    expect(buildCloudUpdateRequest(fullDetails, 'Team bucket', '', '', true)).toEqual({
        name: 'Team bucket',
        revision: fullDetails.revision,
        direct_download: true,
    });
});

test('sends an explicit false direct_download change for an enabled connection', () => {
    expect(buildCloudUpdateRequest(directDownloadDetails, 'Team bucket', '', '', false)).toEqual({
        name: 'Team bucket',
        revision: directDownloadDetails.revision,
        direct_download: false,
    });
});

test('never submits direct_download for non-S3 or missing S3 details', () => {
    const google = { ...fullDetails, provider: 'google' as const, s3: undefined };
    const missing = { ...fullDetails, s3: undefined };
    const unreadable = { ...fullDetails, detail_status: 'unreadable' as const, s3: undefined };

    expect(buildCloudUpdateRequest(google, 'Team bucket', '', '', true)).toEqual({
        name: 'Team bucket',
        revision: fullDetails.revision,
    });
    expect(buildCloudUpdateRequest(missing, 'Team bucket', '', '', true)).toEqual({
        name: 'Team bucket',
        revision: fullDetails.revision,
    });
    expect(buildCloudUpdateRequest(unreadable, 'Team bucket', '', '', true)).toEqual({
        name: 'Team bucket',
        revision: fullDetails.revision,
    });
});

test('keeps replacement credentials in the same PATCH as a changed direct_download', () => {
    expect(
        buildCloudUpdateRequest(fullDetails, '  Team bucket  ', '  AKIANEWACCESSKEY0001  ', ' new-secret ', true),
    ).toEqual({
        name: 'Team bucket',
        revision: fullDetails.revision,
        access_key: 'AKIANEWACCESSKEY0001',
        secret_key: ' new-secret ',
        direct_download: true,
    });
});

test('sends explicit false direct_download through the PATCH JSON body', async () => {
    const { calls, fetchImpl } = recordingFetch(jsonResponse(summary));
    const request = buildCloudUpdateRequest(directDownloadDetails, 'Team bucket', '', '', false);

    await updateCloudConnection(12, request, 'csrf-token', fetchImpl);

    expect(requestBody(calls[0].init)).toEqual({
        name: 'Team bucket',
        revision: directDownloadDetails.revision,
        direct_download: false,
    });
});

test('detects a partial replacement credential pair before submit', () => {
    expect(replacementCredentialError('', '')).toBeNull();
    expect(replacementCredentialError('   ', ' \n')).toBeNull();
    expect(replacementCredentialError('AKIA', 'secret')).toBeNull();
    expect(replacementCredentialError('AKIA', '')).toBe('secret_key');
    expect(replacementCredentialError('', 'secret')).toBe('access_key');
});

test('rejects a PATCH without the CSRF token before sending credentials', async () => {
    const { calls, fetchImpl } = recordingFetch(jsonResponse(summary));

    await expect(
        updateCloudConnection(12, { name: 'Team bucket', revision: 'opaque' }, '', fetchImpl),
    ).rejects.toMatchObject({ code: 'session' });
    expect(calls).toHaveLength(0);
});

test.each([
    [409, { code: 'conflict' }, 'conflict', null],
    [409, { code: 'inactive' }, 'inactive', null],
    [409, { code: 'unreadable' }, 'unreadable', null],
    [503, { code: 'unavailable' }, 'unavailable', null],
    [422, { field: 'name' }, 'invalid', 'name'],
    [422, { field: 'access_key' }, 'invalid', 'access_key'],
    [422, { field: 'secret_key' }, 'invalid', 'secret_key'],
    [422, { field: 'credentials' }, 'credentials', null],
    [422, { field: 'revision' }, 'conflict', null],
    [422, { field: 'provider' }, 'invalid', null],
    [400, null, 'invalid', null],
    [415, null, 'invalid', null],
    [401, null, 'session', null],
    [419, null, 'session', null],
    [404, null, 'notFound', null],
    [500, null, 'request', null],
    [409, { code: 'unknown' }, 'conflict', null],
    [503, { code: 'unknown' }, 'request', null],
])('maps PATCH failure %i %j to a safe code', async (status, body, code, field) => {
    const error = await updateFailure(status, body);
    expect(error).toMatchObject({ code, field });
    expect(String(error)).not.toContain('raw provider text');
    expect(String(error)).not.toContain('new-secret');
});

test('reports a malformed PATCH success response as a request failure', async () => {
    const { fetchImpl } = recordingFetch(() => jsonResponse({ id: 12, display_name: '' }));
    await expect(
        updateCloudConnection(12, { name: 'Team bucket', revision: 'opaque' }, 'token', fetchImpl),
    ).rejects.toMatchObject({ code: 'request' });
});

test('initial session contains no details, name, revision, or credentials', () => {
    expect(initialCloudEditSession()).toEqual({
        details: null,
        name: '',
        accessKey: '',
        secretKey: '',
        directDownload: false,
        maxUploadBytes: '0',
        directUpload: false,
        fieldError: null,
        formError: null,
        rotationBlocked: null,
    });
});

test('loading details prefills only the name and keeps replacement fields empty', () => {
    const session = loadedCloudEditSession(fullDetails);

    expect(session.details).toEqual(fullDetails);
    expect(session.name).toBe('Team bucket');
    expect(session.accessKey).toBe('');
    expect(session.secretKey).toBe('');
    expect(session.directDownload).toBe(false);
    expect(session.fieldError).toBeNull();
    expect(session.formError).toBeNull();
});

test('loads the opt-in direct_download state and defaults legacy or non-S3 details to off', () => {
    expect(loadedCloudEditSession(directDownloadDetails).directDownload).toBe(true);
    expect(loadedCloudEditSession(fullDetails).directDownload).toBe(false);
    expect(loadedCloudEditSession(legacyFullDetails).directDownload).toBe(false);
    expect(loadedCloudEditSession({ ...fullDetails, provider: 'google', s3: undefined }).directDownload).toBe(false);
});

test.each([
    [activeConnection, fullDetails, null, 'available'],
    [activeConnection, { ...fullDetails, s3: { ...fullDetails.s3!, temporary_credentials: true } }, null, 'temporary'],
    [{ ...activeConnection, status: 'disconnecting' }, fullDetails, null, 'inactive'],
    [activeConnection, fullDetails, 'unreadable', 'unreadable'],
    [activeConnection, fullDetails, 'unavailable', 'unavailable'],
    [activeConnection, { ...fullDetails, s3: undefined, detail_status: 'unreadable' }, null, 'none'],
    [{ ...activeConnection, provider: 'google' }, { ...fullDetails, provider: 'google', s3: undefined }, null, 'none'],
    [activeConnection, null, null, 'none'],
])('derives the rotation state from details, status and server errors %#', (connection, details, blocked, expected) => {
    expect(
        cloudEditRotationState(
            connection,
            details as CloudEditDetails | null,
            blocked as CloudEditSession['rotationBlocked'],
        ),
    ).toBe(expected);
});

test('applies the public summary without changing connection ids or list order', () => {
    const clouds: CloudConnection[] = [
        { id: 7, provider: 's3', display_name: 'Old name', status: 'active' },
        { id: 12, provider: 's3', display_name: 'Team bucket', status: 'active' },
    ];

    const updated = applyCloudConnectionSummary(clouds, { ...summary, display_name: 'Renamed bucket' });

    expect(updated).toEqual([clouds[0], { id: 12, provider: 's3', display_name: 'Renamed bucket', status: 'active' }]);
    expect(updated[1].id).toBe(12);
    expect(clouds[1].display_name).toBe('Team bucket');
    expect(applyCloudConnectionSummary(clouds, { ...summary, id: 99 })).toBe(clouds);
});

const home = readFileSync(new URL('../../resources/js/pages/Home.tsx', import.meta.url), 'utf8');
const component = readFileSync(
    new URL('../../resources/js/components/CloudConnectionEdit.tsx', import.meta.url),
    'utf8',
);

test('the card edit affordance opens the dialog without selecting or navigating into the cloud', () => {
    const menuStart = home.indexOf('<CloudConnectionMenu');
    expect(menuStart).toBeGreaterThan(-1);
    const menuEnd = home.indexOf('/>', menuStart);
    expect(menuEnd).toBeGreaterThan(menuStart);
    const menu = home.slice(menuStart, menuEnd);

    expect(menu).toContain('onEdit={() => setEditingCloud(cloud)}');
    expect(menu).not.toContain('selectCloud');
    expect(menu).not.toContain('router.');
});

test('keeps browse and edit as separate card actions and mounts the edit dialog with refresh', () => {
    const cardStart = home.lastIndexOf('<Card', home.indexOf('<CloudConnectionMenu'));
    const cardEnd = home.indexOf('</Card>', cardStart);
    const card = home.slice(cardStart, cardEnd);
    expect(card).toContain('onPress={() => selectCloud(cloud.id)}');
    expect(card).toContain('<CloudConnectionMenu');
    expect(card).toContain('onEdit={() => setEditingCloud(cloud)}');

    const dialogStart = home.indexOf('<CloudConnectionEditDialog');
    expect(dialogStart).toBeGreaterThan(-1);
    const dialogEnd = home.indexOf('/>', dialogStart);
    const dialog = home.slice(dialogStart, dialogEnd);
    expect(dialog).toContain('key={editingCloud.id}');
    expect(dialog).toContain('connection={editingCloud}');
    expect(dialog).toContain('onUpdated={cloudUpdated}');
    expect(dialog).toContain('onClose={() => setEditingCloud(null)}');
    expect(home).toContain('applyCloudConnectionSummary(current, updated)');
});

test('the edit UI loads details only through the component, never while Home renders cards', () => {
    expect(home).not.toContain('/edit');
    expect(home).not.toContain('loadCloudEditDetails');
    expect(home).not.toContain('CloudEditLoader');
    expect(component).toContain('AbortController');
    expect(component).toContain('.abort()');
    expect(component).toContain('signal.aborted');
});

test('clears the in-memory edit session on close, success and conflict', () => {
    const closeStart = component.indexOf('function close()');
    expect(closeStart).toBeGreaterThan(-1);
    const closeEnd = component.indexOf('\n    }', closeStart);
    const close = component.slice(closeStart, closeEnd);
    expect(close).toContain('loader.current?.close()');
    expect(close).toContain('setSession(initialCloudEditSession())');
    expect(close).toContain('submitting.current = false');

    const successStart = component.indexOf('onUpdated(updated)');
    expect(successStart).toBeGreaterThan(-1);
    expect(component.slice(successStart, successStart + 120)).toContain('close();');

    const conflictStart = component.indexOf("failure.code === 'conflict'");
    const conflictEnd = component.indexOf("failure.code === 'notFound'", conflictStart);
    expect(conflictStart).toBeGreaterThan(-1);
    expect(conflictEnd).toBeGreaterThan(conflictStart);
    expect(component.slice(conflictStart, conflictEnd)).toContain('setSession(initialCloudEditSession())');
});

test('changing direct download only updates that setting and preserves credential inputs', () => {
    const start = component.indexOf('onDirectDownloadChange={(value)');
    expect(start).toBeGreaterThan(-1);
    const end = component.indexOf('onSubmit={submit}', start);
    expect(end).toBeGreaterThan(start);
    const handler = component.slice(start, end);

    expect(handler).toContain('directDownload: value');
    expect(handler).not.toContain('accessKey');
    expect(handler).not.toContain('secretKey');
    expect(handler).not.toContain('fieldError');
});

test('credential blocking clears only replacement secrets and keeps direct download editable', () => {
    const start = component.indexOf("failure.code === 'inactive'");
    expect(start).toBeGreaterThan(-1);
    const end = component.indexOf('if (failure.field)', start);
    const blocking = component.slice(start, end);

    expect(blocking).toContain('accessKey: ');
    expect(blocking).toContain('secretKey: ');
    expect(blocking).not.toContain('directDownload');
});

test('keeps edit credentials, revisions and secrets out of storage, history and logs', () => {
    for (const token of [
        'localStorage',
        'sessionStorage',
        'history.',
        'window.location',
        'URLSearchParams',
        'console.',
    ]) {
        expect(component).not.toContain(token);
    }
    expect(component).not.toContain('revision=');
    expect(component).not.toContain('access_key=');
    expect(component).not.toContain('secret_key=');
});

test('declares the exact shared contract fields', () => {
    for (const token of [
        'export type CloudEditS3',
        'temporary_credentials: boolean',
        'direct_download: boolean',
        'export type CloudEditDetails',
        "detail_status?: 'unreadable' | 'unavailable'",
        'export type CloudUpdateRequest',
        'revision: string',
        'access_key?: string',
        'secret_key?: string',
        'direct_download?: boolean',
        'directDownload: boolean',
    ]) {
        expect(component).toContain(token);
    }
});

type CloudEditLocale = {
    cloudEdit: { directDownload: string; directDownloadHint: string };
};

const cloudEditLocales = (['en', 'vi'] as const).map((language) => ({
    language,
    messages: JSON.parse(
        readFileSync(new URL(`../../resources/js/locales/${language}.json`, import.meta.url), 'utf8'),
    ) as CloudEditLocale,
}));

test('ships localized direct-download copy with the browser and up-to-ten-minute warning in both locales', () => {
    for (const { language, messages } of cloudEditLocales) {
        const copy = messages.cloudEdit;
        const lifetime = language === 'en' ? /up to 10 minutes/i : /tối đa 10 phút/i;
        expect(copy.directDownload, language).toBeTruthy();
        expect(copy.directDownloadHint, language).toMatch(/browser|trình duyệt/i);
        expect(copy.directDownloadHint, language).toMatch(lifetime);
        expect(copy.directDownloadHint, language).toMatch(/valid|hiệu lực/i);
    }
});
