/// <reference types="node" />
import { readFileSync } from 'node:fs';
import { renderToStaticMarkup } from 'react-dom/server';
import type { ReactNode } from 'react';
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

const activeConnection: CloudConnection = {
    id: 12,
    provider: 's3',
    display_name: 'Team bucket',
    status: 'active',
};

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

const editSource = readFileSync(
    new URL('../../resources/js/components/CloudConnectionEdit.tsx', import.meta.url),
    'utf8',
);
const corsSource = readFileSync(
    new URL('../../resources/js/components/CloudConnectionCORS.tsx', import.meta.url),
    'utf8',
);

beforeAll(async () => {
    await i18n.changeLanguage('en');
});

function renderForm({
    connection = activeConnection,
    details = fullDetails,
    session = loadedCloudEditSession(details ?? fullDetails),
    loadState = { status: 'ready' } as CloudEditLoadState,
    corsApplyPending = false,
    renderCorsControls = () => <span data-cors-controls="stub">CORS controls</span>,
}: {
    connection?: CloudConnection;
    details?: CloudEditDetails | null;
    session?: CloudEditSession;
    loadState?: CloudEditLoadState;
    corsApplyPending?: boolean;
    renderCorsControls?: () => ReactNode;
} = {}) {
    return renderToStaticMarkup(
        <CloudEditForm
            connection={connection}
            session={session}
            loadState={loadState}
            pending={false}
            corsApplyPending={corsApplyPending}
            renderCorsControls={renderCorsControls}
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

test('shows the separate CORS controls only for an active S3 connection with readable details', () => {
    const markup = renderForm();
    expect(markup).toContain('data-cors-controls');
    expect(markup.indexOf('cloud-edit-direct-download')).toBeGreaterThan(-1);
    expect(markup.indexOf('data-cors-controls')).toBeGreaterThan(markup.indexOf('cloud-edit-direct-download'));
    expect(markup.indexOf('data-cors-controls')).toBeLessThan(markup.indexOf('Save changes'));

    expect(renderForm({ connection: { ...activeConnection, status: 'inactive' } })).not.toContain('data-cors-controls');

    expect(
        renderForm({
            details: { ...fullDetails, s3: undefined, detail_status: 'unreadable' } as CloudEditDetails,
        }),
    ).not.toContain('data-cors-controls');

    expect(
        renderForm({
            connection: { ...activeConnection, provider: 'google', display_name: 'Drive' },
            details: { id: 12, display_name: 'Drive', provider: 'google', revision: 'rev' },
        }),
    ).not.toContain('data-cors-controls');

    expect(renderForm({ loadState: { status: 'loading' } })).not.toContain('data-cors-controls');
    expect(renderForm({ loadState: { status: 'failed', error: 'request' } })).not.toContain('data-cors-controls');
    expect(
        renderForm({
            session: { ...loadedCloudEditSession(fullDetails), details: null },
        }),
    ).not.toContain('data-cors-controls');
});

test('locks cloud save, credential rotation, and dismissal while a CORS apply is pending', () => {
    const pending = renderForm({ corsApplyPending: true });

    const save = buttonMarkup(pending, 'Save changes');
    expect(isDisabled(save)).toBe(true);
    expect(pending).not.toContain('Saving…');

    expect(isDisabled(buttonMarkup(pending, 'Cancel'))).toBe(true);
    expect(inputMarkup(pending, 'cloud-edit-name').toLowerCase()).toContain('readonly');
    expect(inputMarkup(pending, 'cloud-edit-current-access-key').toLowerCase()).toContain('readonly');
    expect(inputMarkup(pending, 'cloud-edit-access-key').toLowerCase()).toContain('readonly');
    expect(inputMarkup(pending, 'cloud-edit-secret-key').toLowerCase()).toContain('readonly');
    expect(isDisabled(inputMarkup(pending, 'cloud-edit-direct-download'))).toBe(true);

    const idle = renderForm();
    expect(isDisabled(buttonMarkup(idle, 'Save changes'))).toBe(false);
    expect(inputMarkup(idle, 'cloud-edit-name').toLowerCase()).not.toContain('readonly');
});

test('CORS controls never reset or hide unsaved credential and name edits', () => {
    const session: CloudEditSession = {
        ...loadedCloudEditSession(fullDetails),
        name: 'Unsaved name',
        accessKey: 'AKIA-UNSAVED-NEW',
        secretKey: 'unsaved-secret',
    };
    const markup = renderForm({ session });

    expect(markup).toContain('data-cors-controls');
    expect(inputMarkup(markup, 'cloud-edit-name')).toContain('value="Unsaved name"');
    expect(inputMarkup(markup, 'cloud-edit-access-key')).toContain('value="AKIA-UNSAVED-NEW"');
    expect(inputMarkup(markup, 'cloud-edit-secret-key')).toContain('value="unsaved-secret"');
});

test('keeps the initial session free of any CORS state', () => {
    const session = initialCloudEditSession();
    expect(session).not.toHaveProperty('cors');
    expect(JSON.stringify(session)).not.toContain('confirmation');
});

test('saving the connection form never calls the CORS endpoints', () => {
    expect(editSource).not.toContain('/cors/preview');
    expect(editSource).not.toContain('/cors/apply');
    expect(editSource).not.toContain("from './cloudCORS'");
    expect(editSource).not.toMatch(/\bfetch\(/);
    expect(editSource).toContain('CloudConnectionCorsPanel');
    expect(editSource).toContain('onApplyPendingChange');
    expect(editSource).toContain('renderCorsControls');
    expect(editSource).toContain('corsApplyPending');
});

test('renders CORS controls as plain buttons inside the connection form, never a nested form', () => {
    expect(corsSource).not.toContain('<form');
    expect(corsSource).toContain('type="button"');
});
