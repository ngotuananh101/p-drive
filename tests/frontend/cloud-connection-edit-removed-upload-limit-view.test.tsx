import { renderToStaticMarkup } from 'react-dom/server';
import { beforeAll, expect, test } from 'vitest';
import i18n from 'i18next';
import '../../resources/js/i18n';
import {
    CloudEditForm,
    loadedCloudEditSession,
    type CloudEditDetails,
} from '../../resources/js/components/CloudConnectionEdit';
import type { CloudConnection } from '../../resources/js/components/workspace';

const activeS3Connection: CloudConnection = {
    id: 12,
    provider: 's3',
    display_name: 'Team bucket',
    status: 'active',
};

const s3Details = {
    id: 12,
    display_name: 'Team bucket',
    provider: 's3',
    revision: 'rev',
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
} as CloudEditDetails;

const googleDetails = {
    id: 3,
    display_name: 'Google Drive',
    provider: 'google',
    revision: 'google-revision',
    max_upload_bytes: 0,
} as CloudEditDetails;

beforeAll(async () => {
    await i18n.changeLanguage('en');
});

function renderForm({
    connection = activeS3Connection,
    details = s3Details,
    uploadSettingsEnabled = true,
}: {
    connection?: CloudConnection;
    details?: CloudEditDetails;
    uploadSettingsEnabled?: boolean;
} = {}) {
    return renderToStaticMarkup(
        <CloudEditForm
            connection={connection}
            session={loadedCloudEditSession(details)}
            loadState={{ status: 'ready' }}
            pending={false}
            uploadSettingsEnabled={uploadSettingsEnabled}
            onNameChange={() => undefined}
            onAccessKeyChange={() => undefined}
            onSecretKeyChange={() => undefined}
            onDirectDownloadChange={() => undefined}
            onDirectUploadChange={() => undefined}
            onSubmit={() => undefined}
            onClose={() => undefined}
            onReload={() => undefined}
        />,
    );
}

test('renders no upload-size input while keeping the direct-upload switch', () => {
    const markup = renderForm();

    expect(markup).not.toContain('cloud-edit-max-upload-bytes');
    expect(markup).not.toContain('Maximum upload size');
    expect(markup).not.toContain('max_upload_bytes');
    expect(markup).not.toContain('upload limit');
    expect(markup).toContain('id="cloud-edit-direct-upload"');
    expect(markup).toContain('Direct upload');
    expect(markup).toContain('CORS');
});

test('hides the direct-upload switch when the integration gate is off', () => {
    const markup = renderForm({ uploadSettingsEnabled: false });

    expect(markup).not.toContain('id="cloud-edit-direct-upload"');
    expect(markup).not.toContain('id="cloud-edit-max-upload-bytes"');
});

test('non-S3 connections only allow the name', () => {
    const markup = renderForm({ connection: { ...activeS3Connection, id: 3, provider: 'google' }, details: googleDetails });

    expect(markup).not.toContain('id="cloud-edit-direct-upload"');
    expect(markup).not.toContain('id="cloud-edit-max-upload-bytes"');
    expect(markup).toContain('Only the connection name can be changed for this provider.');
    expect(markup).not.toContain('upload limit');
});
