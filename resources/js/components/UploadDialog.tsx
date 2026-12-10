import { Button, Form, Modal } from '@heroui/react';
import { useState, useSyncExternalStore, type FormEvent } from 'react';
import { useTranslation } from 'react-i18next';
import { PendingButton } from './PendingButton';
import {
    UploadController,
    type UploadActionAvailability,
    type UploadControllerState,
    type UploadErrorCode,
    type UploadItem,
    type UploadOutcome,
} from './upload';

/**
 * Explicit capability for the browser direct-upload flow. The reviewed
 * controller, routes, and settings only ship integration-ready: the legacy proxy
 * upload stays in place and this dialog renders nothing until the backend route,
 * migration, and provider/browser gates are approved and this is flipped.
 */
export const UPLOAD_DIALOG_ENABLED = false;

const statusKeys = {
    idle: 'upload.status.ready',
    reserving: 'upload.status.reserving',
    uploading: 'upload.status.uploading',
    finalizing: 'upload.status.finalizing',
    completed: 'upload.status.completed',
    cancelled: 'upload.status.cancelled',
    failed: 'upload.status.failed',
    ambiguous: 'upload.status.ambiguous',
} as const satisfies Record<UploadControllerState['phase'], string>;

const progressSteps: Record<UploadControllerState['phase'], number> = {
    idle: 0,
    reserving: 1,
    uploading: 2,
    finalizing: 3,
    completed: 3,
    cancelled: 3,
    failed: 3,
    ambiguous: 3,
};

const errorKeys = {
    session: 'upload.error.session',
    request: 'upload.error.request',
    invalid_input: 'upload.error.invalid',
    invalid_file: 'upload.error.invalid',
    invalid_state: 'upload.error.invalid',
    invalid_response: 'upload.error.invalid',
    invalid_request: 'upload.error.invalid',
    invalid: 'upload.error.invalid',
    unsupported_media_type: 'upload.error.invalid',
    part_rejected: 'upload.error.part',
    invalid_part: 'upload.error.part',
    content_length_mismatch: 'upload.error.part',
    part_mismatch: 'upload.error.part',
    metadata_mismatch: 'upload.error.part',
    not_found: 'upload.error.notFound',
    object_not_found: 'upload.error.notFound',
    session_missing: 'upload.error.notFound',
    inactive: 'upload.error.inactive',
    reconnect: 'upload.error.inactive',
    uploads_pending: 'upload.error.conflict',
    folder_work_pending: 'upload.error.conflict',
    destination_pending: 'upload.error.conflict',
    idempotency_conflict: 'upload.error.conflict',
    conflict: 'upload.error.conflict',
    destination_exists: 'upload.error.conflict',
    parent_stale: 'upload.error.conflict',
    session_conflict: 'upload.error.conflict',
    initiation_required: 'upload.error.conflict',
    initiation_pending: 'upload.error.conflict',
    completion_pending: 'upload.error.conflict',
    completion_not_allowed: 'upload.error.conflict',
    completed: 'upload.error.completed',
    aborted: 'upload.error.aborted',
    expired: 'upload.error.expired',
    direct_upload_disabled: 'upload.error.disabled',
    too_large: 'upload.error.tooLarge',
    unsupported_transport: 'upload.error.unsupported',
    conditional_unsupported: 'upload.error.unsupported',
    completion_rejected: 'upload.error.unsupported',
    ambiguous: 'upload.error.ambiguous',
    unavailable: 'upload.error.unavailable',
    upload_failed: 'upload.error.failed',
} as const satisfies Record<UploadErrorCode, string>;

const terminalCancelStatusKeys = {
    completed: 'upload.status.completed',
    aborted: 'upload.status.cancelled',
    expired: 'upload.status.expired',
} as const;

type TerminalCancel = keyof typeof terminalCancelStatusKeys | 'failed';
type UploadStatusKey =
    | (typeof statusKeys)[UploadControllerState['phase']]
    | (typeof terminalCancelStatusKeys)[keyof typeof terminalCancelStatusKeys];
type UploadErrorKey = (typeof errorKeys)[UploadErrorCode];

export function uploadDialogErrorMessage(code: UploadErrorCode): UploadErrorKey {
    return errorKeys[code];
}

export type UploadDialogView = {
    statusKey: UploadStatusKey;
    progressStep: number;
    busy: boolean;
    closable: boolean;
    showFilePicker: boolean;
    canCancel: boolean;
    canReconcile: boolean;
    canRetryReserve: boolean;
    errorKey: UploadErrorKey | null;
    terminalCancel: TerminalCancel | null;
    showRetainedHint: boolean;
    reservationName: string | null;
    partCount: number | null;
    completedName: string | null;
    alreadyCompleted: boolean;
};

/**
 * The dialog renders only what the controller state and controller-derived
 * actions say. Retries, reconciliation, and cancellation are explicit user
 * actions: no effect, timer, router, or automatic call exists here, so
 * navigating or hiding the UI cannot act. Closing merely hides the retained
 * session; the attempt (and its key) stays available for recovery.
 */
export function uploadDialogView(state: UploadControllerState, actions: UploadActionAvailability): UploadDialogView {
    const reservation = state.reservation;
    const outcome = state.outcome;
    const failure = outcome?.kind === 'failed' || outcome?.kind === 'ambiguous' ? outcome : null;
    const busy = state.phase === 'reserving' || state.phase === 'uploading' || state.phase === 'finalizing';
    const terminalCancel: TerminalCancel | null =
        failure?.kind === 'failed' && failure.error.phase === 'cancel'
            ? failure.error.code === 'completed'
                ? 'completed'
                : failure.error.code === 'aborted'
                  ? 'aborted'
                  : failure.error.code === 'expired'
                    ? 'expired'
                    : 'failed'
            : null;
    let statusKey: UploadStatusKey = statusKeys[state.phase];
    if (terminalCancel === 'completed') statusKey = terminalCancelStatusKeys.completed;
    else if (terminalCancel === 'aborted') statusKey = terminalCancelStatusKeys.aborted;
    else if (terminalCancel === 'expired') statusKey = terminalCancelStatusKeys.expired;

    return {
        statusKey,
        progressStep: progressSteps[state.phase],
        busy,
        // The process is retained by Home, so the UI can always be dismissed; that
        // action never cancels or writes.
        closable: true,
        showFilePicker: actions.start,
        canCancel: actions.cancel,
        canReconcile: actions.reconcile,
        canRetryReserve: actions.retryReserve,
        // A terminal cancel has its own truthful copy, not the generic upload
        // failure/error text (a 409 completed cancel is not a failed upload).
        errorKey: failure && terminalCancel === null ? uploadDialogErrorMessage(failure.error.code) : null,
        terminalCancel,
        showRetainedHint: terminalCancel === null && state.phase !== 'cancelled',
        reservationName: reservation?.name ?? null,
        partCount: reservation?.partCount ?? null,
        completedName: outcome?.kind === 'completed' ? outcome.item.name : null,
        alreadyCompleted: outcome?.kind === 'completed' && outcome.alreadyCompleted,
    };
}

export type UploadDestination = {
    connectionId: number;
    parentId: number | null;
};

/**
 * One retained upload attempt for a pinned destination. The session owns the
 * controller so the dialog can be closed and reopened without losing the
 * attempt or replacing its idempotency key; Home owns the session, not the
 * dialog. It performs no request and starts no attempt by itself.
 */
export class UploadDialogSession {
    readonly connectionId: number;
    readonly parentId: number | null;
    readonly controller: UploadController;

    constructor(connectionId: number, parentId: number | null, controller: UploadController) {
        this.connectionId = connectionId;
        this.parentId = parentId;
        this.controller = controller;
    }

    getState = (): UploadControllerState => this.controller.getState();

    subscribe = (listener: () => void): (() => void) => this.controller.subscribe(listener);

    actions = (): UploadActionAvailability => this.controller.actions();

    start = (file: File): Promise<UploadOutcome> => this.controller.start({ file, parentId: this.parentId });

    retryReserve = (): Promise<UploadOutcome> => this.controller.retryReserve();

    reconcile = (): Promise<UploadOutcome> => this.controller.reconcile();

    cancel = (): Promise<UploadOutcome> => this.controller.cancel();
}

export type UploadDialogSessionStoreOptions = {
    makeController?: (destination: UploadDestination) => UploadController;
    onCompleted?: (session: UploadDialogSession, item: UploadItem) => void;
};

/**
 * Home-owned retention seam. Sessions are keyed by the pinned destination and
 * reused across dialog open/close, so reopening never creates a new key or
 * replaces an unresolved attempt. The store itself sends nothing; only explicit
 * session methods do. `onCompleted` reports a verified completion outcome once
 * per item so Home can refresh the destination folder.
 */
export class UploadDialogSessionStore {
    private readonly sessions = new Map<string, UploadDialogSession>();
    private readonly stops: Array<() => void> = [];
    private readonly options: UploadDialogSessionStoreOptions;

    constructor(options: UploadDialogSessionStoreOptions = {}) {
        this.options = options;
    }

    get retainedCount(): number {
        return this.sessions.size;
    }

    sessionFor(connectionId: number, parentId: number | null): UploadDialogSession {
        const key = `${connectionId}:${parentId ?? 'root'}`;
        const existing = this.sessions.get(key);
        if (existing) return existing;

        const controller =
            this.options.makeController?.({ connectionId, parentId }) ?? new UploadController({ connectionId });
        const session = new UploadDialogSession(connectionId, parentId, controller);
        this.sessions.set(key, session);
        this.watchCompletion(session);

        return session;
    }

    /** Stops observing retained sessions; the controllers and attempts are untouched. */
    dispose() {
        for (const stop of this.stops) stop();
        this.stops.length = 0;
    }

    private watchCompletion(session: UploadDialogSession) {
        if (!this.options.onCompleted) return;

        let lastItemId: number | null = null;
        this.stops.push(
            session.subscribe(() => {
                const outcome = session.getState().outcome;
                if (outcome?.kind !== 'completed') {
                    lastItemId = null;

                    return;
                }
                if (outcome.item.id === lastItemId) return;
                lastItemId = outcome.item.id;
                this.options.onCompleted?.(session, outcome.item);
            }),
        );
    }
}

type UploadDialogProps = {
    session: UploadDialogSession;
    theme: 'light' | 'dark';
    enabled?: boolean;
    onClose: () => void;
};

export function UploadDialog({ session, theme, enabled = UPLOAD_DIALOG_ENABLED, onClose }: UploadDialogProps) {
    if (!enabled) return null;

    return <ActiveUploadDialog session={session} theme={theme} onClose={onClose} />;
}

function ActiveUploadDialog({ session, theme, onClose }: Omit<UploadDialogProps, 'enabled'>) {
    const { t } = useTranslation();
    const state = useSyncExternalStore(session.subscribe, session.getState, session.getState);
    const actions = session.actions();
    const [file, setFile] = useState<File | null>(null);
    const [cancelling, setCancelling] = useState(false);
    const view = uploadDialogView(state, actions);
    // A cancellation in flight is no longer "available" to the controller, but its
    // button must stay visible with a spinner until the outcome settles.
    const showCancel = view.canCancel || cancelling;

    function start(event: FormEvent<HTMLFormElement>) {
        event.preventDefault();
        if (!file || !view.showFilePicker) return;
        void session.start(file);
    }

    function cancel() {
        setCancelling(true);
        void session.cancel().finally(() => setCancelling(false));
    }

    return (
        <Modal
            isOpen
            onOpenChange={(open) => {
                if (!open) onClose();
            }}
        >
            <Modal.Backdrop>
                <Modal.Container size="sm" placement="center">
                    <Modal.Dialog
                        data-theme={theme}
                        data-auth-theme={theme}
                        className="rounded-workspace-panel bg-auth-surface text-auth-text"
                    >
                        <Modal.Header>
                            <Modal.Heading>{t('upload.title')}</Modal.Heading>
                        </Modal.Header>
                        <Form onSubmit={start} className="w-full">
                            <Modal.Body className="grid w-full gap-3 text-xs">
                                <p className="text-auth-muted">{t('upload.hint')}</p>
                                <p className="text-auth-muted">{t('upload.pinned')}</p>
                                {view.showRetainedHint && <p className="text-auth-muted">{t('upload.retained')}</p>}
                                <div role="status" className="grid gap-1.5">
                                    <p className="font-bold">{t(view.statusKey)}</p>
                                    {view.busy && (
                                        <progress
                                            aria-label={t('upload.progress')}
                                            className="h-2 w-full accent-auth-accent"
                                            max={3}
                                            value={view.progressStep}
                                        />
                                    )}
                                    {view.reservationName !== null && (
                                        <p className="wrap-anywhere">{view.reservationName}</p>
                                    )}
                                    {view.partCount !== null && (
                                        <p className="text-auth-muted">
                                            {t('upload.parts')}: {view.partCount}
                                        </p>
                                    )}
                                </div>
                                {view.alreadyCompleted && <p className="font-bold">{t('upload.alreadyCompleted')}</p>}
                                {view.completedName !== null && <p>{t('upload.completedHint')}</p>}
                                {state.phase === 'cancelled' && <p>{t('upload.cancelledHint')}</p>}
                                {view.terminalCancel === 'completed' && <p>{t('upload.cancelCompletedHint')}</p>}
                                {view.terminalCancel === 'aborted' && <p>{t('upload.cancelAbortedHint')}</p>}
                                {view.terminalCancel === 'expired' && <p>{t('upload.cancelExpiredHint')}</p>}
                                {view.terminalCancel === 'failed' && <p>{t('upload.cancelFailedHint')}</p>}
                                {state.phase === 'failed' && view.terminalCancel === null && (
                                    <p>{t('upload.failedHint')}</p>
                                )}
                                {view.errorKey !== null && (
                                    <p role="alert" className="text-danger">
                                        {t(view.errorKey)}
                                    </p>
                                )}
                                {state.phase === 'ambiguous' && <p>{t('upload.ambiguousHint')}</p>}
                                {view.showFilePicker && (
                                    <label className="grid gap-2 text-sm" htmlFor="upload-dialog-file">
                                        {t('upload.chooseFile')}
                                        <input
                                            id="upload-dialog-file"
                                            type="file"
                                            name="file"
                                            className="pdrive-input"
                                            onChange={(event) => setFile(event.currentTarget.files?.[0] ?? null)}
                                        />
                                    </label>
                                )}
                            </Modal.Body>
                            <Modal.Footer className="w-full flex-wrap justify-end gap-2">
                                {view.canReconcile && (
                                    <PendingButton
                                        type="button"
                                        variant="secondary"
                                        onPress={() => void session.reconcile()}
                                        className="pdrive-button pdrive-button--secondary"
                                    >
                                        {t('upload.reconcile')}
                                    </PendingButton>
                                )}
                                {view.canRetryReserve && (
                                    <PendingButton
                                        type="button"
                                        variant="secondary"
                                        onPress={() => void session.retryReserve()}
                                        className="pdrive-button pdrive-button--secondary"
                                    >
                                        {t('upload.retryReserve')}
                                    </PendingButton>
                                )}
                                {showCancel && (
                                    <PendingButton
                                        type="button"
                                        variant="secondary"
                                        isPending={cancelling}
                                        onPress={() => cancel()}
                                        className="pdrive-button pdrive-button--secondary"
                                    >
                                        {t('upload.cancel')}
                                    </PendingButton>
                                )}
                                {view.showFilePicker && (
                                    <PendingButton
                                        type="submit"
                                        isPending={view.busy}
                                        isDisabled={file === null}
                                        className="pdrive-button pdrive-button--primary"
                                    >
                                        {t('upload.start')}
                                    </PendingButton>
                                )}
                                <Button
                                    type="button"
                                    variant="secondary"
                                    onPress={onClose}
                                    className="pdrive-button pdrive-button--secondary"
                                >
                                    {t('upload.close')}
                                </Button>
                            </Modal.Footer>
                        </Form>
                    </Modal.Dialog>
                </Modal.Container>
            </Modal.Backdrop>
        </Modal>
    );
}
