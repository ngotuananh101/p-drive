import { renderToStaticMarkup } from 'react-dom/server';
import { beforeAll, expect, test } from 'vitest';
import i18n from 'i18next';
import '../../resources/js/i18n';
import {
    CloudEditForm,
    initialCloudEditSession,
    loadedCloudEditSession,
    type CloudEditDetails,
    type CloudEditLoadState,
    type CloudEditSession,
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

const activeConnection: CloudConnection = {
    id: 12,
    provider: 's3',
    display_name: 'Team bucket',
    status: 'active',
};

beforeAll(async () => {
    await i18n.changeLanguage('en');
});

function renderForm(
    connection: CloudConnection = activeConnection,
    details: CloudEditDetails | null = fullDetails,
    session: CloudEditSession = loadedCloudEditSession(details ?? fullDetails),
    loadState: CloudEditLoadState = { status: 'ready' },
    pending = false,
) {
    return renderToStaticMarkup(
        <CloudEditForm
            connection={connection}
            session={session}
            loadState={loadState}
            pending={pending}
            onNameChange={() => undefined}
            onAccessKeyChange={() => undefined}
            onSecretKeyChange={() => undefined}
            onDirectDownloadChange={() => undefined}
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

test('shows all available nonsecret S3 details, the full current key and empty replacement inputs', () => {
    const markup = renderForm();

    expect(markup).toContain('Team bucket');
    expect(markup).toContain('https://s3.us-east-1.amazonaws.com');
    expect(markup).toContain('acme-files');
    expect(markup).toContain('us-east-1');
    expect(markup).toContain('Current Access Key ID');
    expect(markup).toContain('New Access Key ID');
    expect(markup).toContain('New Secret Access Key');
    expect(markup).toContain('Leave both fields empty to keep the current credentials.');

    const current = inputMarkup(markup, 'cloud-edit-current-access-key');
    expect(current).toContain('value="AKIAIOSFODNN7EXAMPLE"');
    expect(current).toMatch(/readonly/i);
    expect(current.toLowerCase()).toContain('autocomplete="off"');

    const access = inputMarkup(markup, 'cloud-edit-access-key');
    const secret = inputMarkup(markup, 'cloud-edit-secret-key');
    expect(access).toContain('value=""');
    expect(secret).toContain('value=""');
    expect(access.toLowerCase()).toContain('autocomplete="off"');
    expect(secret.toLowerCase()).toContain('autocomplete="off"');
    expect(access).not.toContain('AKIAIOSFODNN7EXAMPLE');
    expect(secret).not.toContain('AKIAIOSFODNN7EXAMPLE');

    expect(markup.match(/AKIAIOSFODNN7EXAMPLE/g)).toHaveLength(1);
    expect(markup).not.toContain('super-secret');
    expect(isDisabled(buttonMarkup(markup, 'Save changes'))).toBe(false);
});

test('renders the opt-in direct download switch off with the browser and up-to-ten-minute warning', () => {
    const markup = renderForm();
    const toggle = inputMarkup(markup, 'cloud-edit-direct-download');

    expect(toggle).toContain('role="switch"');
    expect(toggle).not.toContain('checked');
    expect(markup).toContain('Direct download');
    expect(markup).toContain('endpoint must be reachable from the browser');
    expect(markup).toContain('up to 10 minutes');
    expect(markup).toContain('anyone who has it can download the file until then');
    expect(markup).toContain('id="cloud-edit-direct-download-hint"');
});

test('associates the direct download switch with its warning text', () => {
    const markup = renderForm();
    const toggle = inputMarkup(markup, 'cloud-edit-direct-download');
    const describedBy = /aria-describedby="([^"]*)"/.exec(toggle)?.[1].split(/\s+/) ?? [];

    expect(describedBy).toContain('cloud-edit-direct-download-hint');
    expect(markup).toContain('id="cloud-edit-direct-download-hint"');
});

test('renders the direct download switch on when the connection has opted in', () => {
    const details: CloudEditDetails = {
        ...fullDetails,
        s3: { ...fullDetails.s3!, direct_download: true },
    };
    const markup = renderForm(activeConnection, details);
    const toggle = inputMarkup(markup, 'cloud-edit-direct-download');

    expect(toggle).toContain('checked');
    expect(toggle).toContain('role="switch"');
    expect(markup).toContain('Direct download');
});

test('renders the direct download warning in Vietnamese', async () => {
    await i18n.changeLanguage('vi');
    try {
        const markup = renderForm();

        expect(markup).toContain('Tải xuống trực tiếp');
        expect(markup).toContain('trình duyệt');
        expect(markup).toContain('tối đa 10 phút');
        expect(markup).toContain('id="cloud-edit-direct-download"');
    } finally {
        await i18n.changeLanguage('en');
    }
});

test('temporary credentials keep the name and current key editable but omit replacement fields', () => {
    const details: CloudEditDetails = {
        ...fullDetails,
        s3: { ...fullDetails.s3!, temporary_credentials: true },
    };
    const markup = renderForm(activeConnection, details);

    expect(markup).toContain('Current Access Key ID');
    expect(markup).toContain('AKIAIOSFODNN7EXAMPLE');
    expect(markup).toContain('temporary credentials');
    expect(markup).not.toContain('New Access Key ID');
    expect(markup).not.toContain('New Secret Access Key');
    expect(markup).not.toContain('id="cloud-edit-access-key"');
    expect(markup).not.toContain('id="cloud-edit-secret-key"');
    expect(markup).toContain('id="cloud-edit-name"');
    expect(markup).toContain('id="cloud-edit-direct-download"');
    expect(markup).toContain('Direct download');
    expect(isDisabled(buttonMarkup(markup, 'Save changes'))).toBe(false);
});

test.each([
    ['unreadable', 'cannot be read'],
    ['unavailable', 'credential details are unavailable'],
] as const)('detail_status %s hides S3 location and rotation while allowing name-only edit', (status, message) => {
    const details: CloudEditDetails = {
        id: 12,
        display_name: 'Team bucket',
        provider: 's3',
        revision: 'q2r8vQ-opaque-revision',
        detail_status: status,
    };
    const markup = renderForm(activeConnection, details);

    expect(markup).toContain(message);
    expect(markup).toContain('Team bucket');
    expect(markup).toContain('id="cloud-edit-name"');
    expect(markup).not.toContain('Current Access Key ID');
    expect(markup).not.toContain('New Access Key ID');
    expect(markup).not.toContain('Endpoint');
    expect(markup).not.toContain('acme-files');
    expect(markup).not.toContain('Direct download');
    expect(markup).not.toContain('id="cloud-edit-direct-download"');
    expect(isDisabled(buttonMarkup(markup, 'Save changes'))).toBe(false);
});

test('non-S3 providers expose only the name and never show credential or location fields', () => {
    const details: CloudEditDetails = {
        id: 3,
        display_name: 'Google Drive',
        provider: 'google',
        revision: 'opaque',
    };
    const connection: CloudConnection = { id: 3, provider: 'google', display_name: 'Google Drive', status: 'active' };
    const markup = renderForm(connection, details);

    expect(markup).toContain('Google Drive');
    expect(markup).toContain('Only the connection name can be changed for this provider.');
    expect(markup).toContain('id="cloud-edit-name"');
    expect(markup).not.toContain('Current Access Key ID');
    expect(markup).not.toContain('New Access Key ID');
    expect(markup).not.toContain('Endpoint');
    expect(markup).not.toContain('Direct download');
    expect(markup).not.toContain('id="cloud-edit-direct-download"');
});

test('a non-active connection disables rotation and explains name-only editing', () => {
    const connection: CloudConnection = { ...activeConnection, status: 'disconnecting' };
    const markup = renderForm(connection);

    expect(markup).toContain('This connection is not active.');
    expect(markup).not.toContain('id="cloud-edit-access-key"');
    expect(markup).not.toContain('id="cloud-edit-secret-key"');
    expect(markup).toContain('id="cloud-edit-name"');
    expect(isDisabled(buttonMarkup(markup, 'Save changes'))).toBe(false);
});

test('a server rotation error blocks replacement fields but keeps name-only editing', () => {
    const session: CloudEditSession = {
        ...loadedCloudEditSession(fullDetails),
        rotationBlocked: 'unreadable',
    };
    const markup = renderForm(activeConnection, fullDetails, session);

    expect(markup).toContain('Stored credentials cannot be read.');
    expect(markup).not.toContain('id="cloud-edit-access-key"');
    expect(markup).not.toContain('id="cloud-edit-secret-key"');
    expect(markup).toContain('id="cloud-edit-name"');
    expect(markup).toContain('id="cloud-edit-direct-download"');
    expect(markup).toContain('Direct download');
    expect(isDisabled(buttonMarkup(markup, 'Save changes'))).toBe(false);
});

test('an S3 payload without s3 details never exposes or submits the direct download switch', () => {
    const details: CloudEditDetails = {
        id: 12,
        display_name: 'Team bucket',
        provider: 's3',
        revision: 'q2r8vQ-opaque-revision',
    };
    const markup = renderForm(activeConnection, details);

    expect(markup).toContain('id="cloud-edit-name"');
    expect(markup).not.toContain('Direct download');
    expect(markup).not.toContain('id="cloud-edit-direct-download"');
    expect(markup).not.toContain('cloud-edit-direct-download-hint');
});

test('shows loading without a form or an enabled save action', () => {
    const markup = renderForm(activeConnection, null, initialCloudEditSession(), { status: 'loading' });

    expect(markup).toContain('Loading connection details');
    expect(markup).not.toContain('id="cloud-edit-name"');
    expect(markup).not.toContain('Save changes');
    expect(markup).not.toContain('Current Access Key ID');
});

test.each([
    [{ status: 'failed', error: 'request' }, 'Could not load connection details.'],
    [{ status: 'failed', error: 'notFound' }, 'This connection is no longer available.'],
    [
        { status: 'failed', error: 'conflict' },
        'This connection changed while you were editing. Reload the latest details and review your changes.',
    ],
] as const)('renders a safe load failure state %#', (loadState, message) => {
    const markup = renderForm(activeConnection, null, initialCloudEditSession(), loadState);

    expect(markup).toContain(message);
    expect(markup).toContain('Reload details');
    expect(markup).not.toContain('id="cloud-edit-name"');
    expect(markup).not.toContain('Current Access Key ID');
});

test('renders a localized partial-pair error without exposing a server message', () => {
    const session: CloudEditSession = { ...loadedCloudEditSession(fullDetails), fieldError: 'access_key' };
    const markup = renderForm(activeConnection, fullDetails, session);

    expect(markup).toContain('Enter both replacement fields, or leave both empty.');
    expect(markup).toContain('id="cloud-edit-access-key"');
    expect(markup).not.toContain('provider said');
});

test('renders safe credential rejection and session errors', () => {
    const rejected: CloudEditSession = {
        ...loadedCloudEditSession(fullDetails),
        formError: 'credentials',
    };
    expect(renderForm(activeConnection, fullDetails, rejected)).toContain(
        'The new credentials were rejected. Check them and try again.',
    );

    const expired: CloudEditSession = { ...loadedCloudEditSession(fullDetails), formError: 'session' };
    expect(renderForm(activeConnection, fullDetails, expired)).toContain(
        'Your session expired. Reload the page and try again.',
    );
});

test('disables save and all controls while a submit is pending', () => {
    const markup = renderForm(
        activeConnection,
        fullDetails,
        loadedCloudEditSession(fullDetails),
        { status: 'ready' },
        true,
    );
    const save = buttonMarkup(markup, 'Saving');

    expect(isDisabled(save)).toBe(true);
    expect(save).toContain('data-pending="true"');
    expect(isDisabled(buttonMarkup(markup, 'Cancel'))).toBe(true);
    expect(isDisabled(inputMarkup(markup, 'cloud-edit-direct-download'))).toBe(true);
});
