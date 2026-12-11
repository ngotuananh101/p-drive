import { readFileSync } from 'node:fs';
import { expect, test } from 'vitest';
import {
    buildCloudUpdateRequest,
    loadedCloudEditSession,
    parseCloudEditDetails,
    type CloudEditDetails,
} from '../../resources/js/components/CloudConnectionEdit';

const legacyPayload = {
    id: 12,
    display_name: 'Team bucket',
    provider: 's3',
    revision: 'legacy-revision',
    max_upload_bytes: 1048576,
    s3: {
        endpoint: 'https://s3.us-east-1.amazonaws.com',
        bucket: 'acme-files',
        region: 'us-east-1',
        access_key_id: 'AKIAIOSFODNN7EXAMPLE',
        temporary_credentials: false,
        direct_download: false,
        direct_upload: false,
    },
};

// Legacy rows still carry the inert key. It must be tolerated but never surface
// or travel back in an update; removal must not require a data backfill.
test('edit details ignore a legacy max_upload_bytes payload', () => {
    const details = parseCloudEditDetails(legacyPayload);

    expect(details).not.toBeNull();
    expect(details).not.toHaveProperty('max_upload_bytes');
    expect(details).toEqual({
        id: 12,
        display_name: 'Team bucket',
        provider: 's3',
        revision: 'legacy-revision',
        s3: {
            endpoint: 'https://s3.us-east-1.amazonaws.com',
            bucket: 'acme-files',
            region: 'us-east-1',
            access_key_id: 'AKIAIOSFODNN7EXAMPLE',
            temporary_credentials: false,
            direct_download: false,
            direct_upload: false,
        },
    });
});

test('updates never send max_upload_bytes, even when the server payload still has it', () => {
    const details = parseCloudEditDetails(legacyPayload) as CloudEditDetails;
    const request = buildCloudUpdateRequest(details, 'Team bucket', '', '');
    const session = loadedCloudEditSession(details);

    expect(session).not.toHaveProperty('maxUploadBytes');
    expect(request).not.toHaveProperty('max_upload_bytes');
    expect(JSON.stringify(request)).not.toContain('max_upload_bytes');
});

test('keeps the direct-upload setting in the same settings PATCH', () => {
    const details = parseCloudEditDetails(legacyPayload) as CloudEditDetails;
    const request = buildCloudUpdateRequest(details, 'Team bucket', '', '', false, true);

    expect(request).toEqual({
        name: 'Team bucket',
        revision: 'legacy-revision',
        direct_upload: true,
    });
});

test('the edit component no longer exposes the upload-limit field', () => {
    const source = readFileSync(new URL('../../resources/js/components/CloudConnectionEdit.tsx', import.meta.url), 'utf8');

    expect(source).not.toContain('max_upload_bytes');
    expect(source).not.toContain('maxUploadBytes');
    expect(source).not.toContain('MAX_UPLOAD_BYTES');
    expect(source).not.toContain('parseUploadLimit');
});

test('locales no longer ship upload-limit field copy', () => {
    for (const language of ['en', 'vi']) {
        const messages = JSON.parse(
            readFileSync(new URL(`../../resources/js/locales/${language}.json`, import.meta.url), 'utf8'),
        ) as { cloudEdit: Record<string, unknown> };

        expect(messages.cloudEdit).not.toHaveProperty('maxUploadBytes');
        expect(messages.cloudEdit).not.toHaveProperty('maxUploadBytesHint');
        expect(messages.cloudEdit).not.toHaveProperty('maxUploadBytesInvalid');
        expect(JSON.stringify(messages)).not.toMatch(/upload limit|giới hạn tải lên/i);
    }
});
