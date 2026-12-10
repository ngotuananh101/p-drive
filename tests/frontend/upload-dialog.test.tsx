import { readFileSync } from 'node:fs';
import { renderToStaticMarkup } from 'react-dom/server';
import type { CSSProperties, ReactNode } from 'react';
import { beforeAll, expect, test, vi } from 'vitest';
import i18n from 'i18next';
import '../../resources/js/i18n';

// React Aria's modal overlay does not render during static markup in this checkout;
// keep the HeroUI primitive contract as plain slot elements (same approach as the
// file-preview dialog test), so the dialog's own markup is what is asserted.
vi.mock('@heroui/react', async (importOriginal) => {
    const actual = await importOriginal<typeof import('@heroui/react')>();
    const Slot = ({ children }: { children?: ReactNode }) => <div>{children}</div>;
    const Dialog = ({ children, className }: { children?: ReactNode; className?: string; style?: CSSProperties }) => (
        <div data-slot="modal-dialog" className={className}>
            {children}
        </div>
    );
    const Header = ({ children, className }: { children?: ReactNode; className?: string }) => (
        <div data-slot="modal-header" className={className}>
            {children}
        </div>
    );
    const Body = ({ children, className }: { children?: ReactNode; className?: string }) => (
        <div data-slot="modal-body" className={className}>
            {children}
        </div>
    );
    const Footer = ({ children, className }: { children?: ReactNode; className?: string }) => (
        <div data-slot="modal-footer" className={className}>
            {children}
        </div>
    );
    const Root = ({ children }: { children?: ReactNode }) => <div>{children}</div>;

    return {
        ...actual,
        Modal: Object.assign(Root, {
            Backdrop: Slot,
            Container: Slot,
            Dialog,
            Header,
            Heading: Header,
            Body,
            Footer,
        }),
    };
});
import {
    UPLOAD_DIALOG_ENABLED,
    UploadDialog,
    uploadDialogErrorMessage,
    uploadDialogView,
} from '../../resources/js/components/UploadDialog';
import type {
    UploadController,
    UploadControllerState,
    UploadErrorCode,
    UploadOutcome,
    UploadReservation,
} from '../../resources/js/components/upload';
import en from '../../resources/js/locales/en.json';
import viLocale from '../../resources/js/locales/vi.json';

const source = readFileSync(new URL('../../resources/js/components/UploadDialog.tsx', import.meta.url), 'utf8');

const multipart: UploadReservation = {
    id: 41,
    transport: 'multipart',
    status: 'pending',
    name: 'archive.zip',
    parentId: 9,
    sizeBytes: 1024,
    contentType: 'application/zip',
    expiresAtMs: 1_800_000_600_000,
    completionDeadlineMs: 1_800_086_400_000,
    partSize: 512,
    partCount: 2,
};

const proxy: UploadReservation = {
    id: 42,
    transport: 'proxy',
    status: 'pending',
    name: 'notes.txt',
    parentId: null,
    sizeBytes: 12,
    contentType: 'text/plain',
    expiresAtMs: 1_800_000_600_000,
    completionDeadlineMs: 1_800_086_400_000,
    partSize: null,
    partCount: null,
};

const completedOutcome: UploadOutcome = {
    kind: 'completed',
    alreadyCompleted: false,
    item: {
        id: 77,
        parentId: 9,
        kind: 'file',
        name: 'archive.zip',
        mimeType: 'application/zip',
        sizeBytes: 1024,
        remoteModifiedAt: null,
        indexedAt: '2026-12-10T19:00:00Z',
    },
};

function state(
    phase: UploadControllerState['phase'],
    reservation: UploadReservation | null = null,
    outcome: UploadOutcome | null = null,
): UploadControllerState {
    return { phase, reservation, outcome };
}

function fakeController(value: UploadControllerState) {
    const spies = {
        start: vi.fn(),
        retryReserve: vi.fn(),
        reconcile: vi.fn(),
        cancel: vi.fn(),
    };
    const controller = {
        ...spies,
        getState: () => value,
        subscribe: () => () => undefined,
    };

    return { controller: controller as unknown as UploadController, spies };
}

function render(
    value: UploadControllerState,
    { enabled = true, parentId = 9 as number | null }: { enabled?: boolean; parentId?: number | null } = {},
) {
    const { controller, spies } = fakeController(value);

    return {
        spies,
        markup: renderToStaticMarkup(
            <UploadDialog
                connectionId={4}
                parentId={parentId}
                theme="light"
                enabled={enabled}
                controller={controller}
                onClose={() => undefined}
            />,
        ),
    };
}

function buttonTexts(markup: string): string[] {
    return [...markup.matchAll(/<button[^>]*>([\s\S]*?)<\/button>/gu)].map((match) =>
        match[1].replace(/<[^>]*>/gu, '').trim(),
    );
}

function lookup(value: unknown, path: string): unknown {
    return path
        .split('.')
        .reduce<unknown>((current, key) => (current as Record<string, unknown> | undefined)?.[key], value);
}

function flattenKeys(value: Record<string, unknown>, prefix = ''): string[] {
    return Object.entries(value).flatMap(([key, child]) =>
        child !== null && typeof child === 'object'
            ? flattenKeys(child as Record<string, unknown>, `${prefix}${key}.`)
            : [`${prefix}${key}`],
    );
}

beforeAll(async () => {
    await i18n.changeLanguage('en');
});

test('defaults the browser upload dialog capability off', () => {
    expect(UPLOAD_DIALOG_ENABLED).toBe(false);
    expect(source).toContain('export const UPLOAD_DIALOG_ENABLED = false;');
});

test('renders nothing when the explicit capability is off', () => {
    const { markup, spies } = render(state('idle'), { enabled: false });

    expect(markup).toBe('');
    for (const spy of Object.values(spies)) expect(spy).not.toHaveBeenCalled();
});

test('shows the file picker and no automatic request while idle', () => {
    const { markup, spies } = render(state('idle'));

    expect(markup).toContain('id="upload-dialog-file"');
    expect(markup).toContain('type="file"');
    expect(markup).toContain('Ready to upload from this browser.');
    expect(markup).toMatch(/<button[^>]*disabled[^>]*>[\s\S]*?Start upload/u);
    for (const spy of Object.values(spies)) expect(spy).not.toHaveBeenCalled();
});

test('reports a reservation attempt as busy and not closable', () => {
    const view = uploadDialogView(state('reserving'));

    expect(view.statusKey).toBe('upload.status.reserving');
    expect(view.progressStep).toBe(1);
    expect(view.busy).toBe(true);
    expect(view.closable).toBe(false);
    expect(view.showFilePicker).toBe(false);
    expect(view.canCancel).toBe(false);
    expect(view.canReconcile).toBe(false);
    expect(view.canRetryReserve).toBe(false);
    expect(view.errorKey).toBeNull();
});

test('reports multipart progress and explicit cancellation while uploading', () => {
    const view = uploadDialogView(state('uploading', multipart));

    expect(view.statusKey).toBe('upload.status.uploading');
    expect(view.progressStep).toBe(2);
    expect(view.busy).toBe(true);
    expect(view.closable).toBe(false);
    expect(view.canCancel).toBe(true);
    expect(view.reservationName).toBe('archive.zip');
    expect(view.partCount).toBe(2);

    const { markup } = render(state('uploading', multipart));
    expect(markup).toContain('Uploading the file…');
    expect(markup).toContain('Cancel upload');
    expect(markup).not.toContain('id="upload-dialog-file"');
    expect(markup).toMatch(/<progress[^>]*aria-label="Upload progress"/u);
});

test('reports finalization and its explicit cancellation', () => {
    const view = uploadDialogView(state('finalizing', proxy));

    expect(view.statusKey).toBe('upload.status.finalizing');
    expect(view.progressStep).toBe(3);
    expect(view.busy).toBe(true);
    expect(view.canCancel).toBe(true);
    expect(view.partCount).toBeNull();
});

test('offers only closing after a completed upload', () => {
    const view = uploadDialogView(state('completed', multipart, completedOutcome));

    expect(view.statusKey).toBe('upload.status.completed');
    expect(view.busy).toBe(false);
    expect(view.closable).toBe(true);
    expect(view.canCancel).toBe(false);
    expect(view.canReconcile).toBe(false);
    expect(view.canRetryReserve).toBe(false);
    expect(view.completedName).toBe('archive.zip');
    expect(view.alreadyCompleted).toBe(false);

    const rerun: UploadOutcome = { ...completedOutcome, alreadyCompleted: true };
    const markup = render(state('completed', multipart, rerun)).markup;
    expect(markup).toContain('Upload completed.');
    expect(markup).toContain('This upload was already completed. pDrive did not upload it again.');
});

test('keeps cancellation explicit after a failed part write', () => {
    const outcome: UploadOutcome = {
        kind: 'failed',
        error: { code: 'part_rejected', phase: 'part', status: 412 },
        canRetryReserve: false,
        canReconcile: false,
    };
    const value = state('failed', multipart, outcome);
    const view = uploadDialogView(value);

    expect(view.statusKey).toBe('upload.status.failed');
    expect(view.closable).toBe(true);
    expect(view.canCancel).toBe(true);
    expect(view.canRetryReserve).toBe(false);
    expect(view.canReconcile).toBe(false);
    expect(view.errorKey).toBe('upload.error.part');

    const { markup } = render(value);
    expect(markup).toContain('Upload failed.');
    expect(markup).toContain('The upload part was rejected. Cancel this upload before starting again.');
    expect(markup).toContain('Cancel upload');
    expect(buttonTexts(markup)).not.toContain('Retry reservation');
    expect(buttonTexts(markup)).not.toContain('Check result');
});

test('offers the same-key reserve retry only after an ambiguous reserve', () => {
    const outcome: UploadOutcome = {
        kind: 'ambiguous',
        error: { code: 'request', phase: 'reserve', status: null },
        canRetryReserve: true,
        canReconcile: false,
    };
    const value = state('ambiguous', null, outcome);
    const view = uploadDialogView(value);

    expect(view.statusKey).toBe('upload.status.ambiguous');
    expect(view.canRetryReserve).toBe(true);
    expect(view.canReconcile).toBe(false);
    expect(view.canCancel).toBe(false);
    expect(view.closable).toBe(true);

    const { markup } = render(value);
    expect(markup).toContain('Upload outcome unknown.');
    expect(markup).toContain('Retry reservation');
    expect(markup).not.toContain('Cancel upload');
    expect(markup).not.toContain('Check result');
});

test('offers reconcile only for an ambiguous completion that was sent', () => {
    const outcome: UploadOutcome = {
        kind: 'ambiguous',
        error: { code: 'ambiguous', phase: 'finalize', status: 500 },
        canRetryReserve: false,
        canReconcile: true,
    };
    const value = state('ambiguous', multipart, outcome);
    const view = uploadDialogView(value);

    expect(view.canReconcile).toBe(true);
    expect(view.canRetryReserve).toBe(false);
    expect(view.canCancel).toBe(true);

    const { markup } = render(value);
    expect(markup).toContain('Check result');
    expect(markup).toContain('Cancel upload');
    expect(markup).not.toContain('Retry reservation');
});

test('retains no retry after a definitive cancel failure', () => {
    const outcome: UploadOutcome = {
        kind: 'failed',
        error: { code: 'aborted', phase: 'cancel', status: 409 },
        canRetryReserve: false,
        canReconcile: false,
    };
    const view = uploadDialogView(state('failed', multipart, outcome));

    expect(view.canCancel).toBe(false);
    expect(view.canRetryReserve).toBe(false);
    expect(view.canReconcile).toBe(false);
});

test('has no automatic navigation, cancellation, retry, or legacy fallback in the dialog', () => {
    for (const forbidden of [
        'useEffect',
        '@inertiajs',
        'router.',
        'setTimeout',
        'setInterval',
        'fetch(',
        'items/upload',
        'FormData',
    ]) {
        expect(source).not.toContain(forbidden);
    }
    // Only the explicit user handlers may call these controller operations.
    expect(source).toContain('void controller.start(');
    expect(source).toContain('void controller.retryReserve()');
    expect(source).toContain('void controller.reconcile()');
    expect(source).toContain('void controller.cancel()');
});

test('maps every upload error code to a rendered translation key', () => {
    const expected: Partial<Record<UploadErrorCode, string>> = {
        direct_upload_disabled: 'upload.error.disabled',
        too_large: 'upload.error.tooLarge',
        part_rejected: 'upload.error.part',
        completion_pending: 'upload.error.conflict',
        parent_stale: 'upload.error.conflict',
        conditional_unsupported: 'upload.error.unsupported',
        completion_rejected: 'upload.error.unsupported',
        expired: 'upload.error.expired',
        aborted: 'upload.error.aborted',
        completed: 'upload.error.completed',
        session: 'upload.error.session',
        unavailable: 'upload.error.unavailable',
        ambiguous: 'upload.error.ambiguous',
        upload_failed: 'upload.error.failed',
    };

    for (const [code, key] of Object.entries(expected)) {
        expect(uploadDialogErrorMessage(code as UploadErrorCode)).toBe(key);
        for (const locale of [en, viLocale]) {
            const value = lookup(locale, key);
            expect(typeof value, `missing ${key}`).toBe('string');
            expect(value as string).not.toBe('');
        }
    }
});

test('keeps the EN and VI upload locale keys in parity', () => {
    expect(flattenKeys(en.upload).sort()).toEqual(flattenKeys(viLocale.upload).sort());
    for (const key of flattenKeys(en.upload)) {
        const english = lookup(en, `upload.${key}`);
        const vietnamese = lookup(viLocale, `upload.${key}`);
        expect(typeof english).toBe('string');
        expect(typeof vietnamese).toBe('string');
        expect(english).not.toBe('');
        expect(vietnamese).not.toBe('');
    }
    expect(viLocale.upload.title).not.toBe(en.upload.title);
});

test('renders the dialog in Vietnamese when Vietnamese is selected', async () => {
    await i18n.changeLanguage('vi');
    const { markup } = render(state('idle'));

    expect(markup).toContain(viLocale.upload.title);
    expect(markup).toContain(viLocale.upload.status.ready);
    await i18n.changeLanguage('en');
});
