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
    type UploadDialogSession,
    uploadDialogErrorMessage,
    uploadDialogView,
} from '../../resources/js/components/UploadDialog';
import type {
    UploadActionAvailability,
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

const idleActions: UploadActionAvailability = {
    start: true,
    retryReserve: false,
    reconcile: false,
    cancel: false,
};

const noActions: UploadActionAvailability = {
    start: false,
    retryReserve: false,
    reconcile: false,
    cancel: false,
};

function eligibility(overrides: Partial<UploadActionAvailability>): UploadActionAvailability {
    return { ...noActions, ...overrides };
}

function state(
    phase: UploadControllerState['phase'],
    reservation: UploadReservation | null = null,
    outcome: UploadOutcome | null = null,
): UploadControllerState {
    return { phase, reservation, outcome };
}

function fakeSession(value: UploadControllerState, actions: UploadActionAvailability) {
    const spies = {
        start: vi.fn(),
        retryReserve: vi.fn(),
        reconcile: vi.fn(),
        cancel: vi.fn(),
    };
    const session = {
        connectionId: 4,
        parentId: 9,
        ...spies,
        getState: () => value,
        subscribe: () => () => undefined,
        actions: () => actions,
    };

    return { session: session as unknown as UploadDialogSession, spies };
}

function render(
    value: UploadControllerState,
    actions: UploadActionAvailability = idleActions,
    { enabled = true }: { enabled?: boolean } = {},
) {
    const { session, spies } = fakeSession(value, actions);

    return {
        spies,
        markup: renderToStaticMarkup(
            <UploadDialog session={session} theme="light" enabled={enabled} onClose={() => undefined} />,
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
    const { markup, spies } = render(state('idle'), idleActions, { enabled: false });

    expect(markup).toBe('');
    for (const spy of Object.values(spies)) expect(spy).not.toHaveBeenCalled();
});

test('shows the file picker and no automatic request while idle', () => {
    const { markup, spies } = render(state('idle'));

    expect(markup).toContain('id="upload-dialog-file"');
    expect(markup).toContain('type="file"');
    expect(markup).toContain(en.upload.status.ready);
    expect(markup).toContain(en.upload.retained);
    expect(markup).toMatch(/<button[^>]*disabled[^>]*>[\s\S]*?Start upload/u);
    for (const spy of Object.values(spies)) expect(spy).not.toHaveBeenCalled();
});

test('reports a reservation attempt as busy but still dismissable', () => {
    const view = uploadDialogView(state('reserving'), noActions);

    expect(view.statusKey).toBe('upload.status.reserving');
    expect(view.progressStep).toBe(1);
    expect(view.busy).toBe(true);
    // Round-one review: the process is retained outside the dialog, so hiding the
    // UI is allowed and never cancels or writes.
    expect(view.closable).toBe(true);
    expect(view.showFilePicker).toBe(false);
    expect(view.canCancel).toBe(false);
    expect(view.canReconcile).toBe(false);
    expect(view.canRetryReserve).toBe(false);
    expect(view.errorKey).toBeNull();
    expect(view.terminalCancel).toBeNull();
    expect(view.showRetainedHint).toBe(true);

    const { markup } = render(state('reserving'), noActions);
    const close = markup.match(/<button[^>]*>[\s\S]*?Close[\s\S]*?<\/button>/u)?.[0] ?? '';
    expect(close).not.toContain('disabled');
});

test('reports multipart progress and explicit cancellation while uploading', () => {
    const actions = eligibility({ cancel: true });
    const view = uploadDialogView(state('uploading', multipart), actions);

    expect(view.statusKey).toBe('upload.status.uploading');
    expect(view.progressStep).toBe(2);
    expect(view.busy).toBe(true);
    expect(view.closable).toBe(true);
    expect(view.canCancel).toBe(true);
    expect(view.terminalCancel).toBeNull();
    expect(view.showRetainedHint).toBe(true);
    expect(view.reservationName).toBe('archive.zip');
    expect(view.partCount).toBe(2);

    const { markup } = render(state('uploading', multipart), actions);
    expect(markup).toContain(en.upload.status.uploading);
    expect(markup).toContain(en.upload.cancel);
    expect(markup).not.toContain('id="upload-dialog-file"');
    expect(markup).toMatch(/<progress[^>]*aria-label="Upload progress"/u);
});

test('reports finalization and its explicit cancellation', () => {
    const view = uploadDialogView(state('finalizing', proxy), eligibility({ cancel: true }));

    expect(view.statusKey).toBe('upload.status.finalizing');
    expect(view.progressStep).toBe(3);
    expect(view.busy).toBe(true);
    expect(view.canCancel).toBe(true);
    expect(view.partCount).toBeNull();
});

test('shows completed copy, a fresh picker, and no dead actions after completion', () => {
    const view = uploadDialogView(state('completed', multipart, completedOutcome), eligibility({ start: true }));

    expect(view.statusKey).toBe('upload.status.completed');
    expect(view.busy).toBe(false);
    expect(view.closable).toBe(true);
    expect(view.showFilePicker).toBe(true);
    expect(view.canCancel).toBe(false);
    expect(view.canReconcile).toBe(false);
    expect(view.canRetryReserve).toBe(false);
    expect(view.completedName).toBe('archive.zip');
    expect(view.alreadyCompleted).toBe(false);

    const rerun: UploadOutcome = { ...completedOutcome, alreadyCompleted: true };
    const markup = render(state('completed', multipart, rerun), eligibility({ start: true })).markup;
    expect(markup).toContain(en.upload.status.completed);
    expect(markup).toContain(en.upload.alreadyCompleted);
    expect(markup).toContain(en.upload.completedHint);
    expect(markup).toContain('id="upload-dialog-file"');
});

test('keeps cancellation explicit and controller-derived after a failed part write', () => {
    const outcome: UploadOutcome = {
        kind: 'failed',
        error: { code: 'part_rejected', phase: 'part', status: 412 },
        canRetryReserve: false,
        canReconcile: false,
    };
    const value = state('failed', multipart, outcome);
    const actions = eligibility({ cancel: true });
    const view = uploadDialogView(value, actions);

    expect(view.statusKey).toBe('upload.status.failed');
    expect(view.closable).toBe(true);
    expect(view.showFilePicker).toBe(false);
    expect(view.canCancel).toBe(true);
    expect(view.canRetryReserve).toBe(false);
    expect(view.canReconcile).toBe(false);
    expect(view.errorKey).toBe('upload.error.part');
    expect(view.terminalCancel).toBeNull();
    expect(view.showRetainedHint).toBe(true);

    const { markup } = render(value, actions);
    expect(markup).toContain(en.upload.status.failed);
    expect(markup).toContain(en.upload.failedHint);
    expect(buttonTexts(markup)).toContain(en.upload.cancel);
    expect(buttonTexts(markup)).not.toContain(en.upload.retryReserve);
    expect(buttonTexts(markup)).not.toContain(en.upload.reconcile);
});

test('offers the same-key reserve retry only after an ambiguous reserve', () => {
    const outcome: UploadOutcome = {
        kind: 'ambiguous',
        error: { code: 'request', phase: 'reserve', status: null },
        canRetryReserve: true,
        canReconcile: false,
    };
    const value = state('ambiguous', null, outcome);
    const actions = eligibility({ retryReserve: true });
    const view = uploadDialogView(value, actions);

    expect(view.statusKey).toBe('upload.status.ambiguous');
    expect(view.canRetryReserve).toBe(true);
    expect(view.canReconcile).toBe(false);
    expect(view.canCancel).toBe(false);
    expect(view.showFilePicker).toBe(false);
    expect(view.closable).toBe(true);

    const { markup } = render(value, actions);
    expect(markup).toContain(en.upload.status.ambiguous);
    expect(markup).toContain(en.upload.retryReserve);
    expect(markup).not.toContain(en.upload.cancel);
    expect(markup).not.toContain(en.upload.reconcile);
});

test('offers reconcile only for an ambiguous completion that was sent', () => {
    const outcome: UploadOutcome = {
        kind: 'ambiguous',
        error: { code: 'ambiguous', phase: 'finalize', status: 500 },
        canRetryReserve: false,
        canReconcile: true,
    };
    const value = state('ambiguous', multipart, outcome);
    const actions = eligibility({ reconcile: true, cancel: true });
    const view = uploadDialogView(value, actions);

    expect(view.canReconcile).toBe(true);
    expect(view.canRetryReserve).toBe(false);
    expect(view.canCancel).toBe(true);
    expect(view.showFilePicker).toBe(false);

    const { markup } = render(value, actions);
    expect(markup).toContain(en.upload.reconcile);
    expect(markup).toContain(en.upload.cancel);
    expect(markup).not.toContain(en.upload.retryReserve);
});

test('takes cancel eligibility from the controller, not from a reservation heuristic', () => {
    // The old view heuristic would offer Cancel for any uploading reservation. The
    // controller says no (e.g. an in-flight cancel or a dead cancellation), and the
    // view must not invent the action.
    const dead = uploadDialogView(state('uploading', multipart), noActions);
    expect(dead.canCancel).toBe(false);
    const markup = render(state('uploading', multipart), noActions).markup;
    expect(markup).not.toContain(en.upload.cancel);

    const partFailure: UploadOutcome = {
        kind: 'failed',
        error: { code: 'part_rejected', phase: 'part', status: 412 },
        canRetryReserve: false,
        canReconcile: false,
    };
    const eligible = uploadDialogView(state('failed', multipart, partFailure), eligibility({ cancel: true }));
    expect(eligible.canCancel).toBe(true);
});

test('shows a fresh picker after a resolved failure or a terminal cancel', () => {
    const resolvedFailure: UploadOutcome = {
        kind: 'failed',
        error: { code: 'invalid', phase: 'reserve', status: 422 },
        canRetryReserve: false,
        canReconcile: false,
    };
    const failedView = uploadDialogView(state('failed', null, resolvedFailure), eligibility({ start: true }));
    expect(failedView.showFilePicker).toBe(true);
    expect(failedView.canCancel).toBe(false);
    expect(render(state('failed', null, resolvedFailure), eligibility({ start: true })).markup).toContain(
        'id="upload-dialog-file"',
    );

    const terminalCancel: UploadOutcome = {
        kind: 'failed',
        error: { code: 'aborted', phase: 'cancel', status: 409 },
        canRetryReserve: false,
        canReconcile: false,
    };
    const cancelledView = uploadDialogView(state('failed', multipart, terminalCancel), eligibility({ start: true }));
    expect(cancelledView.showFilePicker).toBe(true);
    expect(cancelledView.canCancel).toBe(false);
    expect(cancelledView.statusKey).toBe('upload.status.cancelled');
    expect(cancelledView.terminalCancel).toBe('aborted');
    expect(cancelledView.errorKey).toBeNull();
    expect(cancelledView.showRetainedHint).toBe(false);
});

test('explains a definitive cancel failure without offering a dead or fresh action', () => {
    const outcome: UploadOutcome = {
        kind: 'failed',
        error: { code: 'conflict', phase: 'cancel', status: 409 },
        canRetryReserve: false,
        canReconcile: false,
    };
    const value = state('failed', multipart, outcome);
    const view = uploadDialogView(value, noActions);

    expect(view.canCancel).toBe(false);
    expect(view.showFilePicker).toBe(false);
    expect(view.statusKey).toBe('upload.status.cancelUnconfirmed');
    expect(view.terminalCancel).toBe('failed');
    expect(view.errorKey).toBe('upload.error.conflict');
    expect(view.showRetainedHint).toBe(false);

    const { markup } = render(value, noActions);
    expect(markup).toContain(en.upload.cancelFailedHint);
    expect(markup).toContain(en.upload.error.conflict);
    expect(markup).not.toContain(en.upload.failedHint);
    expect(markup).not.toContain(en.upload.retained);
    expect(en.upload.cancelFailedHint).toMatch(/unconfirmed|not confirm/i);
    expect(en.upload.cancelFailedHint).toMatch(/pDrive reservation/i);
    expect(en.upload.cancelFailedHint).not.toMatch(/provider reservation|reload|retained/i);
    expect(buttonTexts(markup)).not.toContain(en.upload.cancel);
    expect(buttonTexts(markup)).not.toContain(en.upload.start);
});

test('renders truthful terminal-cancel copy for completed, aborted, and expired reservations', () => {
    const cases = [
        {
            code: 'completed',
            statusKey: 'upload.status.completed',
            terminal: 'completed',
            hint: en.upload.cancelCompletedHint,
        },
        {
            code: 'aborted',
            statusKey: 'upload.status.cancelled',
            terminal: 'aborted',
            hint: en.upload.cancelAbortedHint,
        },
        { code: 'expired', statusKey: 'upload.status.expired', terminal: 'expired', hint: en.upload.cancelExpiredHint },
    ] as const;

    for (const item of cases) {
        const outcome: UploadOutcome = {
            kind: 'failed',
            error: { code: item.code, phase: 'cancel', status: 409 },
            canRetryReserve: false,
            canReconcile: false,
        };
        const value = state('failed', multipart, outcome);
        const actions = eligibility({ start: true });
        const view = uploadDialogView(value, actions);

        expect(view.statusKey).toBe(item.statusKey);
        expect(view.terminalCancel).toBe(item.terminal);
        expect(view.errorKey).toBeNull();
        expect(view.showRetainedHint).toBe(false);
        expect(view.showFilePicker).toBe(true);

        const { markup } = render(value, actions);
        expect(markup).toContain(item.hint);
        expect(markup).not.toContain(en.upload.failedHint);
        expect(markup).not.toContain(en.upload.retained);
        expect(markup).not.toContain(en.upload.cancelFailedHint);
    }

    // A DELETE that returns already-completed has no verified item callback, so it
    // cannot trigger the completion refresh. The copy must not claim it does.
    expect(en.upload.cancelCompletedHint).toMatch(/refresh|reopen/i);
    expect(en.upload.cancelCompletedHint).not.toMatch(/automatically/i);
    expect(viLocale.upload.cancelCompletedHint).toMatch(/làm mới|mở lại/i);
    expect(viLocale.upload.cancelCompletedHint).not.toMatch(/tự động làm mới/i);
    // A verified completion still carries the item and does auto-refresh.
    expect(en.upload.completedHint).toMatch(/automatically/i);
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
    // Only the explicit user handlers may call these session operations, and the
    // dialog consumes a pinned retained session rather than creating a controller.
    expect(source).toContain('session: UploadDialogSession');
    expect(source).toContain('void session.start(');
    expect(source).toContain('session.retryReserve()');
    expect(source).toContain('session.reconcile()');
    expect(source).toContain('session.cancel()');
    expect(source).toContain('useSyncExternalStore(session.subscribe, session.getState');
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
