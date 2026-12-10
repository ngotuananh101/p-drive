import { Button, Form, Modal } from '@heroui/react';
import { useState, useSyncExternalStore, type FormEvent } from 'react';
import { useTranslation } from 'react-i18next';
import { PendingButton } from './PendingButton';
import { UploadController, type UploadControllerState, type UploadErrorCode } from './upload';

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

type UploadStatusKey = (typeof statusKeys)[UploadControllerState['phase']];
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
    reservationName: string | null;
    partCount: number | null;
    completedName: string | null;
    alreadyCompleted: boolean;
};

/**
 * The dialog renders only what the controller state says. Every retry,
 * reconciliation, and cancellation is an explicit user action: no effect,
 * timer, router, or automatic call exists here, so navigating or unmounting
 * cannot cancel, retry, or fall back to a legacy upload request.
 */
export function uploadDialogView(state: UploadControllerState): UploadDialogView {
    const reservation = state.reservation;
    const outcome = state.outcome;
    const failure = outcome?.kind === 'failed' || outcome?.kind === 'ambiguous' ? outcome : null;
    const busy = state.phase === 'reserving' || state.phase === 'uploading' || state.phase === 'finalizing';
    const activePhase =
        state.phase === 'uploading' ||
        state.phase === 'finalizing' ||
        state.phase === 'failed' ||
        state.phase === 'ambiguous';
    const terminalCancelFailure = failure?.kind === 'failed' && failure.error.phase === 'cancel';

    return {
        statusKey: statusKeys[state.phase],
        progressStep: progressSteps[state.phase],
        busy,
        closable: !busy,
        showFilePicker: state.phase === 'idle',
        canCancel: reservation !== null && activePhase && !terminalCancelFailure,
        canReconcile: state.phase === 'ambiguous' && outcome?.kind === 'ambiguous' && outcome.canReconcile,
        canRetryReserve: failure?.canRetryReserve === true,
        errorKey: failure ? uploadDialogErrorMessage(failure.error.code) : null,
        reservationName: reservation?.name ?? null,
        partCount: reservation?.partCount ?? null,
        completedName: outcome?.kind === 'completed' ? outcome.item.name : null,
        alreadyCompleted: outcome?.kind === 'completed' && outcome.alreadyCompleted,
    };
}

type UploadDialogProps = {
    connectionId: number;
    parentId?: number | null;
    theme: 'light' | 'dark';
    enabled?: boolean;
    controller?: UploadController;
    onClose: () => void;
};

export function UploadDialog({
    connectionId,
    parentId = null,
    theme,
    enabled = UPLOAD_DIALOG_ENABLED,
    controller,
    onClose,
}: UploadDialogProps) {
    if (!enabled) return null;

    return (
        <ActiveUploadDialog
            connectionId={connectionId}
            parentId={parentId}
            theme={theme}
            controller={controller}
            onClose={onClose}
        />
    );
}

function ActiveUploadDialog({
    connectionId,
    parentId,
    theme,
    controller: provided,
    onClose,
}: Omit<UploadDialogProps, 'enabled'>) {
    const { t } = useTranslation();
    const [owned] = useState(() => (provided ? null : new UploadController({ connectionId })));
    const controller = provided ?? (owned as UploadController);
    const state = useSyncExternalStore(controller.subscribe, controller.getState, controller.getState);
    const [file, setFile] = useState<File | null>(null);
    const [cancelling, setCancelling] = useState(false);
    const view = uploadDialogView(state);

    function start(event: FormEvent<HTMLFormElement>) {
        event.preventDefault();
        if (!file || view.busy) return;
        void controller.start({ file, parentId });
    }

    function cancel() {
        setCancelling(true);
        void controller.cancel().finally(() => setCancelling(false));
    }

    return (
        <Modal
            isOpen
            onOpenChange={(open) => {
                if (!open && view.closable) onClose();
            }}
        >
            <Modal.Backdrop isDismissable={view.closable} isKeyboardDismissDisabled={!view.closable}>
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
                                {state.phase === 'failed' && <p>{t('upload.failedHint')}</p>}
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
                                        isPending={state.phase === 'finalizing'}
                                        onPress={() => void controller.reconcile()}
                                        className="pdrive-button pdrive-button--secondary"
                                    >
                                        {t('upload.reconcile')}
                                    </PendingButton>
                                )}
                                {view.canRetryReserve && (
                                    <PendingButton
                                        type="button"
                                        variant="secondary"
                                        isPending={state.phase === 'reserving'}
                                        onPress={() => void controller.retryReserve()}
                                        className="pdrive-button pdrive-button--secondary"
                                    >
                                        {t('upload.retryReserve')}
                                    </PendingButton>
                                )}
                                {view.canCancel && (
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
                                    isDisabled={!view.closable}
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
