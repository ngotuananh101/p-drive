import { renderToStaticMarkup } from 'react-dom/server';
import { beforeAll, expect, test } from 'vitest';
import i18n from 'i18next';
import '../../resources/js/i18n';
import {
    CloudEditForm,
    loadedCloudEditSession,
    resetBlockedUploadSettings,
    type CloudEditDetails,
    type CloudEditLoadState,
    type CloudEditSession,
} from '../../resources/js/components/CloudConnectionEdit';
import type { CloudConnection } from '../../resources/js/components/workspace';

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

const activeS3Connection: CloudConnection = {
    id: 12,
    provider: 's3',
    display_name: 'Team bucket',
    status: 'active',
};

const activeGoogleConnection: CloudConnection = {
    id: 3,
    provider: 'google',
    display_name: 'Google Drive',
    status: 'active',
};

beforeAll(async () => {
    await i18n.changeLanguage('en');
});

function renderForm({
    connection = activeS3Connection,
    details = s3Details,
    session = loadedCloudEditSession(details),
    loadState = { status: 'ready' } as CloudEditLoadState,
    pending = false,
    corsApplyPending = false,
    uploadSettingsEnabled = true,
}: {
    connection?: CloudConnection;
    details?: CloudEditDetails;
    session?: CloudEditSession;
    loadState?: CloudEditLoadState;
    pending?: boolean;
    corsApplyPending?: boolean;
    uploadSettingsEnabled?: boolean;
} = {}) {
    return renderToStaticMarkup(
        <CloudEditForm
            connection={connection}
            session={session}
            loadState={loadState}
            pending={pending}
            corsApplyPending={corsApplyPending}
            uploadSettingsEnabled={uploadSettingsEnabled}
            onNameChange={() => undefined}
            onAccessKeyChange={() => undefined}
            onSecretKeyChange={() => undefined}
            onDirectDownloadChange={() => undefined}
            onMaxUploadBytesChange={() => undefined}
            onDirectUploadChange={() => undefined}
            onSubmit={() => undefined}
            onClose={() => undefined}
            onReload={() => undefined}
        />,
    );
}

function inputMarkup(markup: string, id: string) {
    const match = new RegExp(`<input[^>]*\\bid="${id}"[^>]*>`).exec(markup);
    expect(match, `expected an input with id ${id}`).not.toBeNull();
    return match![0];
}

function buttonMarkup(markup: string, text: string) {
    const textIndex = markup.indexOf(text);
    expect(textIndex, `expected button text ${text}`).toBeGreaterThan(-1);
    const start = markup.lastIndexOf('<button', textIndex);
    expect(start).toBeGreaterThan(-1);
    const end = markup.indexOf('</button>', textIndex);
    expect(end).toBeGreaterThan(-1);
    return markup.slice(start, end + '</button>'.length);
}

function isDisabled(markup: string) {
    return /(?:^|\s)disabled(?:=|\s|>)/.test(markup) || markup.includes('aria-disabled="true"');
}

test('hides both upload settings controls unless the integration gate is enabled', () => {
    const markup = renderForm({ uploadSettingsEnabled: false });

    expect(markup).not.toContain('id="cloud-edit-max-upload-bytes"');
    expect(markup).not.toContain('id="cloud-edit-direct-upload"');
    expect(markup).not.toContain('Maximum upload size');
    expect(markup).not.toContain('Direct upload');
    // Existing controls keep their behaviour.
    expect(markup).toContain('id="cloud-edit-direct-download"');
    expect(markup).toContain('id="cloud-edit-name"');
});

test('renders the top-level upload limit with its hint and shared input styling for S3', () => {
    const markup = renderForm();

    expect(markup).toContain('Maximum upload size (bytes)');
    expect(markup).toContain('0 means no pDrive size limit');
    expect(markup).toContain('provider');
    expect(markup).toContain('id="cloud-edit-max-upload-bytes-hint"');

    const input = inputMarkup(markup, 'cloud-edit-max-upload-bytes');
    expect(input).toContain('value="1048576"');
    expect(input.toLowerCase()).toContain('inputmode="numeric"');
    expect(input).toContain('pdrive-input');
    expect(input).toContain('aria-describedby="cloud-edit-max-upload-bytes-hint"');
    expect(input.toLowerCase()).toContain('autocomplete="off"');
});

test('renders the S3 direct-upload switch with an explicit no-CORS-write hint', () => {
    const markup = renderForm();
    const toggle = inputMarkup(markup, 'cloud-edit-direct-upload');

    expect(toggle).toContain('role="switch"');
    expect(toggle).toContain('checked');
    expect(markup).toContain('Direct upload');
    expect(markup).toContain('CORS');
    expect(markup).toContain('does not change CORS');
    expect(markup).toContain('id="cloud-edit-direct-upload-hint"');
    const describedBy = /aria-describedby="([^"]*)"/.exec(toggle)?.[1].split(/\s+/) ?? [];
    expect(describedBy).toContain('cloud-edit-direct-upload-hint');
});

test('defaults the direct-upload switch off for legacy S3 details', () => {
    const legacy: CloudEditDetails = {
        ...s3Details,
        max_upload_bytes: 0,
        s3: { ...s3Details.s3!, direct_upload: undefined },
    };
    const markup = renderForm({ details: legacy, session: loadedCloudEditSession(legacy) });
    const toggle = inputMarkup(markup, 'cloud-edit-direct-upload');

    expect(toggle).not.toContain('checked');
    expect(inputMarkup(markup, 'cloud-edit-max-upload-bytes')).toContain('value="0"');
});

test('shows the top-level upload limit for non-S3 providers without the S3-only switch', () => {
    const markup = renderForm({
        connection: activeGoogleConnection,
        details: googleDetails,
        session: loadedCloudEditSession(googleDetails),
    });

    expect(markup).toContain('Maximum upload size (bytes)');
    expect(markup).toContain('id="cloud-edit-max-upload-bytes"');
    expect(markup).not.toContain('id="cloud-edit-direct-upload"');
    expect(markup).not.toContain('Direct upload');
    expect(markup).toContain('Only the connection name and upload limit can be changed for this provider.');
    expect(markup).not.toContain('Only the connection name can be changed for this provider.');
    expect(isDisabled(inputMarkup(markup, 'cloud-edit-max-upload-bytes'))).toBe(false);
});

test('keeps the top-level upload limit available when S3 details are unreadable', () => {
    const details: CloudEditDetails = {
        id: 12,
        display_name: 'Team bucket',
        provider: 's3',
        revision: 'rev',
        detail_status: 'unreadable',
        max_upload_bytes: 4096,
    };
    const markup = renderForm({ details, session: loadedCloudEditSession(details) });

    expect(markup).toContain('id="cloud-edit-max-upload-bytes"');
    expect(inputMarkup(markup, 'cloud-edit-max-upload-bytes')).toContain('value="4096"');
    expect(markup).not.toContain('id="cloud-edit-direct-upload"');
    expect(markup).not.toContain('Current Access Key ID');
});

test('disables upload settings while a save or CORS apply is pending', () => {
    const saving = renderForm({ pending: true });
    expect(isDisabled(inputMarkup(saving, 'cloud-edit-max-upload-bytes'))).toBe(true);
    expect(isDisabled(inputMarkup(saving, 'cloud-edit-direct-upload'))).toBe(true);

    const cors = renderForm({ corsApplyPending: true });
    expect(isDisabled(inputMarkup(cors, 'cloud-edit-max-upload-bytes'))).toBe(true);
    expect(isDisabled(inputMarkup(cors, 'cloud-edit-direct-upload'))).toBe(true);
});

test('renders a typed max_upload_bytes field error without a server message', () => {
    const session: CloudEditSession = {
        ...loadedCloudEditSession(s3Details),
        fieldError: 'max_upload_bytes',
    };
    const markup = renderForm({ session });

    expect(markup).toContain('Enter a whole number');
    expect(markup).toContain('5,497,558,138,880');
    expect(markup).not.toContain('provider said');
});

test('renders a typed direct_upload field error', () => {
    const session: CloudEditSession = {
        ...loadedCloudEditSession(s3Details),
        fieldError: 'direct_upload',
    };
    const markup = renderForm({ session });

    expect(markup).toContain('only available for S3 connections');
});

test('renders uploads_pending as a distinct retry-later message, not a revision conflict', () => {
    const session: CloudEditSession = {
        ...loadedCloudEditSession(s3Details),
        formError: 'uploads_pending',
    };
    const markup = renderForm({ session });

    expect(markup).toContain('upload is in progress');
    expect(markup).toContain('Wait for it to finish');
    expect(markup).not.toContain('changed while you were editing');
    expect(markup).toContain('id="cloud-edit-max-upload-bytes"');
    expect(isDisabled(buttonMarkup(markup, 'Save changes'))).toBe(false);
});

test('renders localized upload settings copy in Vietnamese', async () => {
    await i18n.changeLanguage('vi');
    try {
        const markup = renderForm();

        expect(markup).toContain('Kích thước tải lên tối đa');
        expect(markup).toContain('không giới hạn');
        expect(markup).toContain('Tải lên trực tiếp');
        expect(markup).toContain('CORS');
        expect(markup).toContain('id="cloud-edit-max-upload-bytes"');
        expect(markup).toContain('id="cloud-edit-direct-upload"');
    } finally {
        await i18n.changeLanguage('en');
    }
});

test.each(['unreadable', 'unavailable'] as const)(
    'disables the limit and explains blocked upload settings for %s S3 details',
    (detail_status) => {
        const details: CloudEditDetails = {
            id: 12,
            display_name: 'Team bucket',
            provider: 's3',
            revision: 'rev',
            detail_status,
            max_upload_bytes: 4096,
        };
        const markup = renderForm({ details, session: loadedCloudEditSession(details) });

        expect(markup).toContain('id="cloud-edit-max-upload-bytes"');
        expect(inputMarkup(markup, 'cloud-edit-max-upload-bytes')).toContain('value="4096"');
        expect(isDisabled(inputMarkup(markup, 'cloud-edit-max-upload-bytes'))).toBe(true);
        expect(markup).toContain('Upload settings cannot be changed');
        expect(markup).not.toContain('Stored S3 details cannot be read');
        expect(markup).not.toContain('S3 credential details are unavailable');
        expect(markup).not.toContain('id="cloud-edit-direct-upload"');
        expect(isDisabled(buttonMarkup(markup, 'Save changes'))).toBe(false);
    },
);

test('keeps the existing name-only copy and hides upload controls when the gate is off', () => {
    const details: CloudEditDetails = {
        id: 12,
        display_name: 'Team bucket',
        provider: 's3',
        revision: 'rev',
        detail_status: 'unreadable',
        max_upload_bytes: 4096,
    };
    const markup = renderForm({ details, session: loadedCloudEditSession(details), uploadSettingsEnabled: false });

    expect(markup).toContain('Stored S3 details cannot be read. You can still update the connection name.');
    expect(markup).not.toContain('Upload settings cannot be changed');
    expect(markup).not.toContain('id="cloud-edit-max-upload-bytes"');
    expect(markup).not.toContain('id="cloud-edit-direct-upload"');
});

test.each(['unreadable', 'unavailable'] as const)(
    'makes a mid-edit %s save failure visible and disables both upload controls',
    (rotationBlocked) => {
        const session: CloudEditSession = {
            ...resetBlockedUploadSettings(
                {
                    ...loadedCloudEditSession(s3Details),
                    directDownload: true,
                    maxUploadBytes: '0',
                    directUpload: false,
                },
                true,
            ),
            rotationBlocked,
        };
        const markup = renderForm({ session });

        expect(markup).toContain(
            rotationBlocked === 'unreadable'
                ? 'Stored credentials cannot be read. Credentials cannot be replaced here; you can still update the connection name.'
                : 'Credential encryption is unavailable. Credentials cannot be replaced here; you can still update the connection name.',
        );
        expect(markup).toContain(
            rotationBlocked === 'unreadable'
                ? 'Stored S3 credentials cannot be read. Upload settings cannot be changed; you can still update the connection name.'
                : 'Credential encryption is unavailable on this server. Upload settings cannot be changed; you can still update the connection name.',
        );
        expect(markup).not.toContain('you can still update the name.');
        expect(markup).not.toContain('connection name and direct download');
        expect((markup.match(/role="alert"/g) ?? []).length).toBeGreaterThanOrEqual(2);
        expect(inputMarkup(markup, 'cloud-edit-max-upload-bytes')).toContain('value="1048576"');
        expect(inputMarkup(markup, 'cloud-edit-direct-upload')).toContain('checked');
        expect(isDisabled(inputMarkup(markup, 'cloud-edit-max-upload-bytes'))).toBe(true);
        expect(isDisabled(inputMarkup(markup, 'cloud-edit-direct-upload'))).toBe(true);
        expect(markup).toContain('id="cloud-edit-direct-download"');
        expect(inputMarkup(markup, 'cloud-edit-direct-download')).not.toContain('checked');
        expect(isDisabled(inputMarkup(markup, 'cloud-edit-direct-download'))).toBe(true);
        expect(markup).toContain('Downloads redirect to the storage endpoint');
        expect(isDisabled(buttonMarkup(markup, 'Save changes'))).toBe(false);
    },
);

test('keeps direct download editable after a gate-off rotation failure', () => {
    const session: CloudEditSession = {
        ...loadedCloudEditSession(s3Details),
        directDownload: true,
        rotationBlocked: 'unreadable',
    };
    const markup = renderForm({ session, uploadSettingsEnabled: false });

    expect(markup).toContain(
        'Stored credentials cannot be read. Credentials cannot be replaced here; you can still update the name.',
    );
    expect(markup).not.toContain('Upload settings cannot be changed');
    expect(markup).not.toContain('id="cloud-edit-max-upload-bytes"');
    expect(inputMarkup(markup, 'cloud-edit-direct-download')).toContain('checked');
    expect(isDisabled(inputMarkup(markup, 'cloud-edit-direct-download'))).toBe(false);
});

test('gate-on temporary credentials name the settings that remain editable', () => {
    const details: CloudEditDetails = {
        ...s3Details,
        s3: { ...s3Details.s3!, temporary_credentials: true },
    };
    const markup = renderForm({ details, session: loadedCloudEditSession(details) });

    expect(markup).toContain(
        'This connection uses temporary credentials. Credentials cannot be replaced here; you can still update the name, direct download, and upload settings.',
    );
    expect(markup).not.toContain('you can still update the name.');
    expect(markup).not.toContain('id="cloud-edit-access-key"');
    expect(markup).not.toContain('id="cloud-edit-secret-key"');
    expect(isDisabled(inputMarkup(markup, 'cloud-edit-max-upload-bytes'))).toBe(false);
    expect(isDisabled(inputMarkup(markup, 'cloud-edit-direct-upload'))).toBe(false);
    expect(isDisabled(inputMarkup(markup, 'cloud-edit-direct-download'))).toBe(false);
    expect(isDisabled(buttonMarkup(markup, 'Save changes'))).toBe(false);
});

test.each(['unreadable', 'unavailable'] as const)(
    'prioritizes the blocked copy for gate-on temporary credentials after a %s failure',
    (rotationBlocked) => {
        const details: CloudEditDetails = {
            ...s3Details,
            s3: { ...s3Details.s3!, temporary_credentials: true },
        };
        const session: CloudEditSession = { ...loadedCloudEditSession(details), rotationBlocked };
        const markup = renderForm({ details, session });

        expect(markup).toContain(
            rotationBlocked === 'unreadable'
                ? 'Stored credentials cannot be read. Credentials cannot be replaced here; you can still update the connection name.'
                : 'Credential encryption is unavailable. Credentials cannot be replaced here; you can still update the connection name.',
        );
        expect(markup).toContain(
            rotationBlocked === 'unreadable'
                ? 'Stored S3 credentials cannot be read. Upload settings cannot be changed; you can still update the connection name.'
                : 'Credential encryption is unavailable on this server. Upload settings cannot be changed; you can still update the connection name.',
        );
        expect(markup).not.toContain('This connection uses temporary credentials');
        expect(markup).not.toContain('direct download, and upload settings');
        expect(markup).not.toContain('id="cloud-edit-access-key"');
        expect(markup).not.toContain('id="cloud-edit-secret-key"');
        expect(isDisabled(inputMarkup(markup, 'cloud-edit-max-upload-bytes'))).toBe(true);
        expect(isDisabled(inputMarkup(markup, 'cloud-edit-direct-upload'))).toBe(true);
        expect(isDisabled(inputMarkup(markup, 'cloud-edit-direct-download'))).toBe(true);
        expect(isDisabled(buttonMarkup(markup, 'Save changes'))).toBe(false);
    },
);

test('keeps gate-off temporary copy after an unreadable failure', () => {
    const details: CloudEditDetails = {
        ...s3Details,
        s3: { ...s3Details.s3!, temporary_credentials: true },
    };
    const session: CloudEditSession = { ...loadedCloudEditSession(details), rotationBlocked: 'unreadable' };
    const markup = renderForm({ details, session, uploadSettingsEnabled: false });

    expect(markup).toContain(
        'This connection uses temporary credentials. Credentials cannot be replaced here; you can still update the name.',
    );
    expect(markup).not.toContain('Stored credentials cannot be read. Credentials cannot be replaced here;');
    expect(markup).not.toContain('Upload settings cannot be changed');
    expect(markup).not.toContain('id="cloud-edit-max-upload-bytes"');
    expect(isDisabled(inputMarkup(markup, 'cloud-edit-direct-download'))).toBe(false);
});

test('gate-on inactive connections name the settings that remain editable', () => {
    const connection: CloudConnection = { ...activeS3Connection, status: 'disconnecting' };
    const markup = renderForm({ connection });

    expect(markup).toContain(
        'This connection is not active. Credentials cannot be replaced now; you can still update the name, direct download, and upload settings.',
    );
    expect(markup).not.toContain('you can still update the name.');
    expect(isDisabled(inputMarkup(markup, 'cloud-edit-max-upload-bytes'))).toBe(false);
    expect(isDisabled(inputMarkup(markup, 'cloud-edit-direct-upload'))).toBe(false);
    expect(isDisabled(inputMarkup(markup, 'cloud-edit-direct-download'))).toBe(false);
    expect(isDisabled(buttonMarkup(markup, 'Save changes'))).toBe(false);
});

test('keeps gate-off temporary and inactive copy unchanged', () => {
    const temporary: CloudEditDetails = {
        ...s3Details,
        s3: { ...s3Details.s3!, temporary_credentials: true },
    };
    const temporaryMarkup = renderForm({
        details: temporary,
        session: loadedCloudEditSession(temporary),
        uploadSettingsEnabled: false,
    });
    expect(temporaryMarkup).toContain(
        'This connection uses temporary credentials. Credentials cannot be replaced here; you can still update the name.',
    );
    expect(temporaryMarkup).not.toContain('upload settings');
    expect(temporaryMarkup).not.toContain('id="cloud-edit-max-upload-bytes"');

    const inactiveMarkup = renderForm({
        connection: { ...activeS3Connection, status: 'disconnecting' },
        uploadSettingsEnabled: false,
    });
    expect(inactiveMarkup).toContain(
        'This connection is not active. Credentials cannot be replaced now; you can still update the name.',
    );
    expect(inactiveMarkup).not.toContain('upload settings');
});

test('renders gate-on capability-aware OAuth copy in Vietnamese', async () => {
    await i18n.changeLanguage('vi');
    try {
        const markup = renderForm({
            connection: activeGoogleConnection,
            details: googleDetails,
            session: loadedCloudEditSession(googleDetails),
        });

        expect(markup).toContain('Chỉ có thể đổi tên kết nối và giới hạn tải lên cho nhà cung cấp này.');
        expect(markup).not.toContain('Chỉ có thể đổi tên kết nối cho nhà cung cấp này.');
    } finally {
        await i18n.changeLanguage('en');
    }
});

test('renders the gate-on blocked upload-settings copy in Vietnamese', async () => {
    await i18n.changeLanguage('vi');
    try {
        const details: CloudEditDetails = {
            id: 12,
            display_name: 'Team bucket',
            provider: 's3',
            revision: 'rev',
            detail_status: 'unreadable',
            max_upload_bytes: 4096,
        };
        const markup = renderForm({ details, session: loadedCloudEditSession(details) });

        expect(markup).toContain('Không thể thay đổi cài đặt tải lên');
        expect(markup).not.toContain('Không thể đọc thông tin S3 đã lưu');
    } finally {
        await i18n.changeLanguage('en');
    }
});
