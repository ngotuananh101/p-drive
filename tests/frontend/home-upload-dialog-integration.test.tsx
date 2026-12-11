import { readFileSync } from 'node:fs';
import { expect, test } from 'vitest';
import { UPLOAD_DIALOG_ENABLED } from '../../resources/js/components/UploadDialog';

const home = readFileSync(new URL('../../resources/js/pages/Home.tsx', import.meta.url), 'utf8');
const dialog = readFileSync(new URL('../../resources/js/components/UploadDialog.tsx', import.meta.url), 'utf8');

test('keeps the new Home upload flow behind an explicit default-off capability', () => {
    expect(UPLOAD_DIALOG_ENABLED).toBe(false);
    expect(home).toContain("from '../components/UploadDialog';");
    expect(home).toContain('UploadDialogSessionStore');
    expect(home).toContain('type UploadDialogSession');
    expect(home).toContain('{UPLOAD_DIALOG_ENABLED && uploadOpen && uploadSession && (');
    expect(home).toContain('enabled={UPLOAD_DIALOG_ENABLED}');
});

test('keeps the legacy upload dialog and its route unchanged while the capability is off', () => {
    expect(home).toContain("onPress={() => (UPLOAD_DIALOG_ENABLED ? onUpload(parent) : openAction('upload'))}");
    expect(home).toContain("(!UPLOAD_DIALOG_ENABLED && rawAction === 'upload')");
    expect(home).toContain("action === 'folder' ? 'folders' : 'upload'");
    expect(home).toContain("rawAction === 'folder' ||");
});

test('pins the destination parent, connection, and provider on a retained session', () => {
    expect(home).toContain('uploadSessions.sessionFor(selectedCloud.id, parentId, selectedCloud.provider)');
    expect(home).toContain('session={uploadSession}');
    // The dialog renders the captured session, never the live URL/folder.
    expect(home).not.toContain('parentId={parent}');
    expect(home).not.toContain('connectionId={uploadSession');
});

test('keeps the legacy S3-only upload gating while the dialog capability is off', () => {
    expect(home).toContain("const canUpload = status === 'active' && (provider === 's3' || UPLOAD_DIALOG_ENABLED);");
    expect(home).toContain("const canWrite = status === 'active' && provider === 's3';");
});

test('hides the dialog without cancelling or discarding the retained attempt', () => {
    expect(home).toContain('onClose={() => setUploadOpen(false)}');
    expect(home).not.toContain('setUploadSession(null)');
    expect(home).not.toMatch(/\.(cancel|retryReserve|reconcile)\(\)/u);
    // Retention lives in Home; the dialog owns no effect/timer/router, so hiding
    // or unmounting the UI can never cancel, retry, or fall back.
    expect(dialog).not.toContain('useEffect');
    expect(dialog).not.toContain('@inertiajs');
    expect(home).not.toContain('new UploadController');
});

test('refreshes the destination folder after a verified completion using Home conventions', () => {
    expect(home).toContain('onCompleted: (session, item) =>');
    expect(home).toContain('completedUpload?.connectionId === selectedCloud.id ? completedUpload : null');
    expect(home).toContain('refreshUpload={');
    expect(home).toContain('if (refreshUpload && refreshUpload.parentId === parent) refresh();');
    expect(home).toContain('refresh();');
});

test('never falls back to the legacy upload request after a new-flow attempt', () => {
    for (const forbidden of ['/items/upload', 'items/upload', 'FormData', 'fetch(']) {
        expect(dialog).not.toContain(forbidden);
    }
});
