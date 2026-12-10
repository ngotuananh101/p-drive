import { readFileSync } from 'node:fs';
import { expect, test } from 'vitest';
import { UPLOAD_DIALOG_ENABLED } from '../../resources/js/components/UploadDialog';

const home = readFileSync(new URL('../../resources/js/pages/Home.tsx', import.meta.url), 'utf8');
const dialog = readFileSync(new URL('../../resources/js/components/UploadDialog.tsx', import.meta.url), 'utf8');

test('keeps the new Home upload flow behind an explicit default-off capability', () => {
    expect(UPLOAD_DIALOG_ENABLED).toBe(false);
    expect(home).toContain("import { UploadDialog, UPLOAD_DIALOG_ENABLED } from '../components/UploadDialog';");
    expect(home).toContain('{UPLOAD_DIALOG_ENABLED && uploadDialog && (');
    expect(home).toContain('enabled={UPLOAD_DIALOG_ENABLED}');
});

test('keeps the legacy upload dialog and its route unchanged while the capability is off', () => {
    expect(home).toContain("onPress={() => (UPLOAD_DIALOG_ENABLED ? onUpload(parent) : openAction('upload'))}");
    expect(home).toContain("(!UPLOAD_DIALOG_ENABLED && rawAction === 'upload')");
    expect(home).toContain("action === 'folder' ? 'folders' : 'upload'");
    expect(home).toContain("rawAction === 'folder' ||");
});

test('pins the destination parent and connection when the dialog opens', () => {
    expect(home).toContain('onUpload={(parentId) => setUploadDialog({ connectionId: selectedCloud.id, parentId })}');
    expect(home).toContain('connectionId={uploadDialog.connectionId}');
    expect(home).toContain('parentId={uploadDialog.parentId}');
    // The dialog reads the captured state, never the live URL/folder of the browser.
    expect(home).not.toContain('parentId={parent}');
});

test('does not cancel, retry, or reconcile an upload on navigation or close', () => {
    expect(home).toContain('onClose={() => setUploadDialog(null)}');
    expect(home).not.toMatch(/\.(cancel|retryReserve|reconcile)\(\)/u);
    for (const forbidden of ['useEffect(() => {\n                    if (uploadDialog', 'setTimeout']) {
        expect(home).not.toContain(forbidden);
    }
    // The dialog itself owns no effects/timers/router, so unmounting it cannot act.
    expect(dialog).not.toContain('useEffect');
    expect(dialog).not.toContain('@inertiajs');
});

test('never falls back to the legacy upload request after a new-flow attempt', () => {
    expect(dialog).toContain('import { UploadController');
    expect(dialog).toContain('UploadController');
    for (const forbidden of ['/items/upload', 'items/upload', 'FormData', 'fetch(']) {
        expect(dialog).not.toContain(forbidden);
    }
});
