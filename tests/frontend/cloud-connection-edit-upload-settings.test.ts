/// <reference types="node" />
import { readFileSync } from 'node:fs';
import { expect, test } from 'vitest';
import {
    MAX_UPLOAD_BYTES,
    buildCloudUpdateRequest,
    cloudEditUploadSettingsBlocked,
    initialCloudEditSession,
    loadedCloudEditSession,
    parseCloudEditDetails,
    parseUploadLimit,
    resetBlockedUploadSettings,
    updateCloudConnection,
    uploadSettingsBlockedMessage,
    type CloudEditDetails,
} from '../../resources/js/components/CloudConnectionEdit';

const s3Details: CloudEditDetails = {
    id: 12,
    display_name: 'Team bucket',
    provider: 's3',
    revision: 'q2r8vQ-opaque-revision',
    max_upload_bytes: 1048576,
    s3: {
        endpoint: 'https://s3.us-east-1.amazonaws.com',
        bucket: 'acme-files',
        region: 'us-east-1',
        access_key_id: 'AKIAIOSFODNN7EXAMPLE',
        temporary_credentials: false,
        direct_download: false,
        direct_upload: true,
    },
};

const googleDetails: CloudEditDetails = {
    id: 3,
    display_name: 'Google Drive',
    provider: 'google',
    revision: 'google-revision',
    max_upload_bytes: 0,
};

function jsonResponse(body: unknown, status = 200) {
    return new Response(JSON.stringify(body), {
        status,
        headers: { 'Content-Type': 'application/json' },
    });
}

function requestUrl(input: RequestInfo | URL) {
    if (typeof input === 'string') return input;
    if (input instanceof URL) return input.href;
    return input.url;
}

function requestBody(init: RequestInit) {
    return typeof init.body === 'string' ? JSON.parse(init.body) : null;
}

function recordingFetch(response: Response | (() => Response)) {
    const calls: { url: string; init: RequestInit }[] = [];
    const fetchImpl = (async (input: RequestInfo | URL, init: RequestInit = {}) => {
        calls.push({ url: requestUrl(input), init });
        return typeof response === 'function' ? response() : response;
    }) as typeof fetch;
    return { calls, fetchImpl };
}

async function updateFailure(status: number, body: unknown = null) {
    const { fetchImpl } = recordingFetch(() => jsonResponse(body, status));
    try {
        await updateCloudConnection(12, { name: 'Team bucket', revision: 'opaque' }, 'token', fetchImpl);
    } catch (error) {
        return error as Error & { code?: string; field?: string | null };
    }
    throw new Error('Expected updateCloudConnection to reject');
}

// --- read path -------------------------------------------------------------

test('reads the top-level max_upload_bytes limit for S3 and every other provider', () => {
    expect(parseCloudEditDetails(s3Details)?.max_upload_bytes).toBe(1048576);
    expect(parseCloudEditDetails(googleDetails)?.max_upload_bytes).toBe(0);
});

test('reads an explicit S3 direct_upload preference', () => {
    expect(parseCloudEditDetails(s3Details)?.s3?.direct_upload).toBe(true);
    expect(
        parseCloudEditDetails({ ...s3Details, s3: { ...s3Details.s3!, direct_upload: false } })?.s3?.direct_upload,
    ).toBe(false);
});

test('accepts the server bound and keeps the top-level limit with unreadable S3 details', () => {
    expect(parseCloudEditDetails({ ...s3Details, max_upload_bytes: MAX_UPLOAD_BYTES })?.max_upload_bytes).toBe(
        MAX_UPLOAD_BYTES,
    );

    expect(
        parseCloudEditDetails({
            id: 12,
            display_name: 'Team bucket',
            provider: 's3',
            revision: 'rev',
            detail_status: 'unreadable',
            max_upload_bytes: 4096,
        }),
    ).toEqual({
        id: 12,
        display_name: 'Team bucket',
        provider: 's3',
        revision: 'rev',
        detail_status: 'unreadable',
        max_upload_bytes: 4096,
    });
});

test.each([
    [{ max_upload_bytes: -1 }],
    [{ max_upload_bytes: MAX_UPLOAD_BYTES + 1 }],
    [{ max_upload_bytes: 1.5 }],
    [{ max_upload_bytes: '1048576' }],
    [{ max_upload_bytes: null }],
    [{ max_upload_bytes: true }],
    [{ s3: { ...s3Details.s3!, direct_upload: 'yes' } }],
    [{ s3: { ...s3Details.s3!, direct_upload: 1 } }],
    [{ s3: { ...s3Details.s3!, direct_upload: null } }],
])('rejects malformed upload settings in edit details %#', (patch) => {
    expect(parseCloudEditDetails({ ...s3Details, ...patch })).toBeNull();
});

// --- session defaults and write path --------------------------------------

test('defaults the upload limit to zero and direct upload to off for legacy payloads', () => {
    const legacy = parseCloudEditDetails({
        id: 12,
        display_name: 'Team bucket',
        provider: 's3',
        revision: 'rev',
        s3: {
            endpoint: 'https://s3.example',
            bucket: 'bucket',
            region: 'region',
            access_key_id: 'AKIA',
            temporary_credentials: false,
            direct_download: false,
        },
    });
    expect(legacy).not.toBeNull();

    const session = loadedCloudEditSession(legacy!);
    expect(session.maxUploadBytes).toBe('0');
    expect(session.directUpload).toBe(false);
});

test('prefills the upload limit and direct-upload preference from details', () => {
    const session = loadedCloudEditSession(s3Details);

    expect(session.maxUploadBytes).toBe('1048576');
    expect(session.directUpload).toBe(true);
});

test('defaults the upload settings for non-S3 details', () => {
    const session = loadedCloudEditSession(googleDetails);

    expect(session.maxUploadBytes).toBe('0');
    expect(session.directUpload).toBe(false);
});

test('the initial session has explicit default upload settings', () => {
    const session = initialCloudEditSession();

    expect(session.maxUploadBytes).toBe('0');
    expect(session.directUpload).toBe(false);
});

test('omits unchanged upload settings from the PATCH', () => {
    expect(buildCloudUpdateRequest(s3Details, 'Team bucket', '', '', false, 1048576, true)).toEqual({
        name: 'Team bucket',
        revision: s3Details.revision,
    });
});

test('sends a changed top-level max_upload_bytes for S3', () => {
    expect(buildCloudUpdateRequest(s3Details, 'Team bucket', '', '', false, 0, true)).toEqual({
        name: 'Team bucket',
        revision: s3Details.revision,
        max_upload_bytes: 0,
    });
});

test('sends max_upload_bytes for every non-S3 provider', () => {
    expect(buildCloudUpdateRequest(googleDetails, 'Google Drive', '', '', false, 2048)).toEqual({
        name: 'Google Drive',
        revision: googleDetails.revision,
        max_upload_bytes: 2048,
    });
});

test('sends an explicit S3 direct_upload change', () => {
    expect(buildCloudUpdateRequest(s3Details, 'Team bucket', '', '', false, 1048576, false)).toEqual({
        name: 'Team bucket',
        revision: s3Details.revision,
        direct_upload: false,
    });
});

test('never sends direct_upload for non-S3 or missing S3 details', () => {
    expect(buildCloudUpdateRequest(googleDetails, 'Google Drive', '', '', false, 0, true)).toEqual({
        name: 'Google Drive',
        revision: googleDetails.revision,
    });
    expect(
        buildCloudUpdateRequest(
            { ...s3Details, s3: undefined, detail_status: 'unreadable' },
            'Team bucket',
            '',
            '',
            false,
            0,
            true,
        ),
    ).toEqual({
        name: 'Team bucket',
        revision: s3Details.revision,
    });
});

test('keeps credentials and the other transfer preferences in one settings PATCH', () => {
    const directDownloadOn: CloudEditDetails = {
        ...s3Details,
        s3: { ...s3Details.s3!, direct_download: true, direct_upload: false },
    };
    const request = buildCloudUpdateRequest(directDownloadOn, '  Renamed  ', '  AKIA2  ', 'secret2', false, 0, true);

    expect(request).toEqual({
        name: 'Renamed',
        revision: directDownloadOn.revision,
        access_key: 'AKIA2',
        secret_key: 'secret2',
        direct_download: false,
        direct_upload: true,
        max_upload_bytes: 0,
    });
});

test('the settings PATCH carries no CORS or upload-endpoint fields', () => {
    const request = buildCloudUpdateRequest(s3Details, 'Team bucket', '', '', false, 0, false);

    expect(Object.keys(request).sort()).toEqual(['direct_upload', 'max_upload_bytes', 'name', 'revision']);
    expect(JSON.stringify(request)).not.toContain('/cors');
    expect(JSON.stringify(request)).not.toContain('/items/uploads');
});

// --- exact upload limit validation ----------------------------------------

test('pins the server upload ceiling at five tebibytes', () => {
    expect(MAX_UPLOAD_BYTES).toBe(5_497_558_138_880);
    expect(parseUploadLimit(String(MAX_UPLOAD_BYTES))).toBe(MAX_UPLOAD_BYTES);
});

test.each([
    ['0', 0],
    ['1', 1],
    ['1048576', 1048576],
    [' 42 ', 42],
    ['00042', 42],
])('parses an exact nonnegative integer byte value %j', (input, expected) => {
    expect(parseUploadLimit(input)).toBe(expected);
});

test.each([
    '',
    '   ',
    '-1',
    '+1',
    '1.5',
    '1.0',
    '1e3',
    '1E3',
    '0x10',
    'abc',
    '10 bytes',
    String(MAX_UPLOAD_BYTES + 1),
    '9007199254740993',
])('rejects a non-exact or out-of-range upload limit %j', (input) => {
    expect(parseUploadLimit(input)).toBeNull();
});

// --- typed PATCH failures and transport -----------------------------------

test('maps a 422 max_upload_bytes field error to the exact form field', async () => {
    const error = await updateFailure(422, { field: 'max_upload_bytes' });
    expect(error).toMatchObject({ code: 'invalid', field: 'max_upload_bytes' });
});

test('maps a 422 direct_upload field error to the exact form field', async () => {
    const error = await updateFailure(422, { field: 'direct_upload' });
    expect(error).toMatchObject({ code: 'invalid', field: 'direct_upload' });
});

test('maps 409 uploads_pending to its own retryable code, not a revision conflict', async () => {
    const pending = await updateFailure(409, { code: 'uploads_pending' });

    expect(pending).toMatchObject({ code: 'uploads_pending', field: null });
    expect(pending.code).not.toBe('conflict');
});

test('leaves unknown 409 codes and revision conflicts on the existing error paths', async () => {
    expect(await updateFailure(409, { code: 'conflict' })).toMatchObject({ code: 'conflict', field: null });
    expect(await updateFailure(409, { code: 'unknown' })).toMatchObject({ code: 'conflict', field: null });
    expect(await updateFailure(422, { field: 'revision' })).toMatchObject({ code: 'conflict', field: null });
    expect(await updateFailure(422, { field: 'provider' })).toMatchObject({ code: 'invalid', field: null });
});

test('does not echo provider error text for upload settings failures', async () => {
    for (const [status, body] of [
        [422, { field: 'max_upload_bytes', message: 'raw provider text' }],
        [409, { code: 'uploads_pending', message: 'raw provider text' }],
        [503, { code: 'unavailable', message: 'raw provider text' }],
    ] as const) {
        const error = await updateFailure(status, body);
        expect(String(error)).not.toContain('raw provider text');
    }
});

test('sends settings through the existing connection PATCH only', async () => {
    const { calls, fetchImpl } = recordingFetch(() =>
        jsonResponse({ id: 12, provider: 's3', display_name: 'Team bucket', status: 'active' }),
    );
    const request = buildCloudUpdateRequest(s3Details, 'Team bucket', '', '', false, 0, false);

    await updateCloudConnection(12, request, 'csrf-token', fetchImpl);

    expect(calls).toHaveLength(1);
    expect(calls[0].url).toBe('/clouds/12');
    expect(calls[0].init.method).toBe('PATCH');
    expect(calls[0].url).not.toContain('/items/uploads');
    expect(calls[0].url).not.toContain('/cors');
    expect(requestBody(calls[0].init)).toEqual({
        name: 'Team bucket',
        revision: s3Details.revision,
        direct_upload: false,
        max_upload_bytes: 0,
    });
});

// --- integration gate and scope guards ------------------------------------

const componentSource = readFileSync(
    new URL('../../resources/js/components/CloudConnectionEdit.tsx', import.meta.url),
    'utf8',
);
const homeSource = readFileSync(new URL('../../resources/js/pages/Home.tsx', import.meta.url), 'utf8');

test('the upload settings controls default off in both the form and dialog integration gate', () => {
    expect(componentSource.match(/uploadSettingsEnabled = false/g)?.length).toBe(2);
    expect(componentSource).toContain('uploadSettingsEnabled={uploadSettingsEnabled}');
});

test('Home does not opt in to the upload settings controls yet', () => {
    const dialogStart = homeSource.indexOf('<CloudConnectionEditDialog');
    expect(dialogStart).toBeGreaterThan(-1);
    const dialogEnd = homeSource.indexOf('/>', dialogStart);
    expect(dialogEnd).toBeGreaterThan(dialogStart);
    const dialog = homeSource.slice(dialogStart, dialogEnd);

    expect(dialog).not.toContain('uploadSettingsEnabled');
});

test('routes mid-edit credential failures through the blocked upload reset', () => {
    const start = componentSource.indexOf("failure.code === 'inactive'");
    const end = componentSource.indexOf('if (failure.field)', start);
    const blocking = componentSource.slice(start, end);

    expect(blocking).toContain('resetBlockedUploadSettings');

    const submitStart = componentSource.indexOf('const request = buildCloudUpdateRequest(');
    const submitEnd = componentSource.indexOf('submitting.current = true', submitStart);
    const submit = componentSource.slice(submitStart, submitEnd);
    expect(submit).toMatch(/uploadSettingsEnabled\s*&&\s*cloudEditUploadSettingsBlocked/);
});

test('the settings slice never calls CORS or upload endpoints', () => {
    for (const path of ['/items/uploads', '/cors', 'applyCors', 'previewCors']) {
        expect(componentSource).not.toContain(path);
    }
});

type UploadSettingsLocale = {
    cloudEdit: {
        maxUploadBytes: string;
        maxUploadBytesHint: string;
        maxUploadBytesInvalid: string;
        directUpload: string;
        directUploadHint: string;
        directUploadInvalid: string;
        uploadsPending: string;
        uploadSettingsUnreadable: string;
        uploadSettingsUnavailable: string;
        oauthNoteSettings: string;
        temporaryCredentialsSettings: string;
        inactiveSettings: string;
        credentialsUnreadableSettings: string;
        credentialsUnavailableSettings: string;
    };
};

const uploadSettingsLocales = (['en', 'vi'] as const).map((language) => ({
    language,
    messages: JSON.parse(
        readFileSync(new URL(`../../resources/js/locales/${language}.json`, import.meta.url), 'utf8'),
    ) as UploadSettingsLocale,
}));

test('ships translated upload-limit and direct-upload hints in both locales', () => {
    for (const { language, messages } of uploadSettingsLocales) {
        const copy = messages.cloudEdit;
        expect(copy.maxUploadBytes, language).toBeTruthy();
        expect(copy.maxUploadBytesHint, language).toMatch(/0/);
        expect(copy.maxUploadBytesHint, language).toMatch(
            language === 'en' ? /no pDrive size limit/i : /không giới hạn/i,
        );
        expect(copy.maxUploadBytesInvalid, language).toMatch(/5[.,]497[.,]558[.,]138[.,]880/);
        expect(copy.directUpload, language).toBeTruthy();
        expect(copy.directUploadHint, language).toMatch(/CORS/);
        expect(copy.directUploadHint, language).toMatch(
            language === 'en' ? /does not change CORS/i : /không thay đổi CORS/i,
        );
        expect(copy.directUploadInvalid, language).toMatch(/S3/);
        expect(copy.uploadsPending, language).toBeTruthy();
        expect(copy.uploadsPending, language).not.toMatch(/changed while you were editing|thay đổi trong khi/i);
        for (const blocked of [copy.uploadSettingsUnreadable, copy.uploadSettingsUnavailable]) {
            expect(blocked, language).toMatch(/upload settings|cài đặt tải lên/i);
            expect(blocked, language).toMatch(/cannot be changed|không thể thay đổi/i);
            expect(blocked, language).toMatch(/name|tên kết nối/i);
            expect(blocked, language).not.toMatch(/direct download|tải xuống trực tiếp/i);
        }
        expect(copy.oauthNoteSettings, language).toMatch(/upload limit|giới hạn tải lên/i);
        for (const capability of [copy.temporaryCredentialsSettings, copy.inactiveSettings]) {
            expect(capability, language).toMatch(/upload settings|cài đặt tải lên/i);
            expect(capability, language).toMatch(/direct download|tải xuống trực tiếp/i);
        }
        for (const credential of [copy.credentialsUnreadableSettings, copy.credentialsUnavailableSettings]) {
            expect(credential, language).toMatch(/connection name|tên kết nối/i);
            expect(credential, language).not.toMatch(/direct download|tải xuống trực tiếp/i);
            expect(credential, language).not.toMatch(/upload settings|cài đặt tải lên/i);
        }
    }
});

// --- blocked S3 upload settings -------------------------------------------

test('blocks upload settings only for S3 when details or credentials are unreadable', () => {
    expect(cloudEditUploadSettingsBlocked(s3Details)).toBe(false);
    expect(cloudEditUploadSettingsBlocked(googleDetails)).toBe(false);
    expect(cloudEditUploadSettingsBlocked(null)).toBe(false);

    expect(cloudEditUploadSettingsBlocked({ ...s3Details, s3: undefined })).toBe(true);
    expect(cloudEditUploadSettingsBlocked({ ...s3Details, s3: undefined, detail_status: 'unreadable' })).toBe(true);
    expect(cloudEditUploadSettingsBlocked({ ...s3Details, s3: undefined, detail_status: 'unavailable' })).toBe(true);

    expect(cloudEditUploadSettingsBlocked(s3Details, 'unreadable')).toBe(true);
    expect(cloudEditUploadSettingsBlocked(s3Details, 'unavailable')).toBe(true);
    expect(cloudEditUploadSettingsBlocked(s3Details, 'inactive')).toBe(false);
});

test('resets changed upload drafts when S3 credentials become unreadable', () => {
    const changed = {
        ...loadedCloudEditSession(s3Details),
        directDownload: true,
        maxUploadBytes: '0',
        directUpload: false,
    };

    expect(resetBlockedUploadSettings(changed, true)).toMatchObject({
        directDownload: false,
        maxUploadBytes: '1048576',
        directUpload: true,
    });
    // Gate-off keeps its existing draft behavior.
    expect(resetBlockedUploadSettings(changed)).toMatchObject({ directDownload: true });
});

test('never sends upload settings when S3 details are unreadable or unavailable', () => {
    for (const detail_status of ['unreadable', 'unavailable'] as const) {
        const blocked: CloudEditDetails = { ...s3Details, detail_status, s3: undefined };

        expect(buildCloudUpdateRequest(blocked, 'Team bucket', '', '', false, 0, true)).toEqual({
            name: 'Team bucket',
            revision: s3Details.revision,
        });
    }
});

test('never sends upload settings after the session records unreadable S3 credentials', () => {
    expect(buildCloudUpdateRequest(s3Details, 'Team bucket', '', '', false, 0, false, true)).toEqual({
        name: 'Team bucket',
        revision: s3Details.revision,
    });
});

test('a blocked settings PATCH omits all S3 settings but keeps name and credentials', () => {
    expect(buildCloudUpdateRequest(s3Details, '  Renamed  ', ' AKIA2 ', 'secret2', true, 0, false, true)).toEqual({
        name: 'Renamed',
        revision: s3Details.revision,
        access_key: 'AKIA2',
        secret_key: 'secret2',
    });
});

test('a gate-off rotation failure still sends direct_download', () => {
    expect(buildCloudUpdateRequest(s3Details, 'Team bucket', '', '', true, 1048576, true, false)).toEqual({
        name: 'Team bucket',
        revision: s3Details.revision,
        direct_download: true,
    });
});

test('non-S3 providers stay editable when another provider has unreadable S3 details', () => {
    expect(buildCloudUpdateRequest(googleDetails, 'Google Drive', '', '', false, 4096)).toEqual({
        name: 'Google Drive',
        revision: googleDetails.revision,
        max_upload_bytes: 4096,
    });
    expect(cloudEditUploadSettingsBlocked(googleDetails, 'unreadable')).toBe(false);
});

test('selects the upload-settings failure copy without replacing rotation copy', () => {
    expect(uploadSettingsBlockedMessage(s3Details, 'unreadable', true)).toBe('cloudEdit.uploadSettingsUnreadable');
    expect(uploadSettingsBlockedMessage(s3Details, 'unavailable', true)).toBe('cloudEdit.uploadSettingsUnavailable');
    expect(uploadSettingsBlockedMessage(s3Details, 'inactive', true)).toBeNull();
    expect(uploadSettingsBlockedMessage(s3Details, null, true)).toBeNull();
    expect(uploadSettingsBlockedMessage(googleDetails, 'unreadable', true)).toBeNull();
    expect(uploadSettingsBlockedMessage(s3Details, 'unreadable', false)).toBeNull();
    expect(uploadSettingsBlockedMessage({ ...s3Details, s3: undefined, detail_status: 'unreadable' }, null, true)).toBe(
        'cloudEdit.uploadSettingsUnreadable',
    );
});
