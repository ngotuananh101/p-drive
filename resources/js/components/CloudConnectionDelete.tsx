import { Button, Dropdown, Form, Input, Label, Modal, TextField } from '@heroui/react';
import { useEffect, useRef, useState, type FormEvent } from 'react';
import { useTranslation } from 'react-i18next';
import { PendingButton } from './PendingButton';
import { WorkspaceIcon, type CloudConnection } from './workspace';
import { workspaceButton } from './workspaceButtons';

export type CloudDeleteErrorCode =
    | 'name_mismatch'
    | 'trash_pending'
    | 'operations_pending'
    | 'busy'
    | 'session'
    | 'notFound'
    | 'invalid'
    | 'request';

export class CloudDeleteRequestError extends Error {
    readonly code: CloudDeleteErrorCode;

    constructor(code: CloudDeleteErrorCode) {
        super(code);
        this.name = 'CloudDeleteRequestError';
        this.code = code;
    }
}

const errorMessages = {
    name_mismatch: 'cloudDelete.nameMismatch',
    trash_pending: 'cloudDelete.trashPending',
    operations_pending: 'cloudDelete.operationsPending',
    busy: 'cloudDelete.busy',
    session: 'cloudDelete.sessionExpired',
    notFound: 'cloudDelete.notFound',
    invalid: 'cloudDelete.invalid',
    request: 'cloudDelete.requestFailed',
} as const satisfies Record<CloudDeleteErrorCode, string>;
const inputClass =
    'w-full rounded-auth border border-auth-border bg-auth-surface text-xs text-auth-text placeholder:text-auth-muted';
const errorClass = 'text-xs text-danger';
const noticeClass = 'text-xs text-auth-muted';
const popover = 'rounded-workspace-panel border border-auth-divider bg-auth-surface text-auth-text';
const itemClass = 'rounded-workspace-inset';

function isRecord(value: unknown): value is Record<string, unknown> {
    return typeof value === 'object' && value !== null && !Array.isArray(value);
}

function requestToken(): string | null {
    const cookie = document.cookie.split('; ').find((item) => item.startsWith('XSRF-TOKEN='));
    if (!cookie) return null;
    try {
        return decodeURIComponent(cookie.slice('XSRF-TOKEN='.length));
    } catch {
        return null;
    }
}

function deleteFailure(status: number, body: unknown): CloudDeleteErrorCode {
    if (status === 401 || status === 419) return 'session';
    if (status === 404) return 'notFound';
    if (status === 422 || status === 400 || status === 415) return 'invalid';
    if (status === 409) {
        const code = isRecord(body) ? body.code : null;
        if (code === 'name_mismatch' || code === 'trash_pending' || code === 'operations_pending' || code === 'busy') {
            return code;
        }
    }
    return 'request';
}

export async function deleteCloudConnection(
    connectionId: number,
    name: string,
    xsrfToken: string,
    fetchImpl: typeof fetch = fetch,
): Promise<void> {
    if (!xsrfToken.trim()) throw new CloudDeleteRequestError('session');

    let response: Response;
    try {
        response = await fetchImpl(`/clouds/${connectionId}`, {
            method: 'DELETE',
            credentials: 'same-origin',
            redirect: 'error',
            headers: {
                Accept: 'application/json',
                'Content-Type': 'application/json',
                'X-XSRF-TOKEN': xsrfToken,
            },
            body: JSON.stringify({ name }),
        });
    } catch {
        throw new CloudDeleteRequestError('request');
    }

    let body: unknown = null;
    try {
        body = await response.json();
    } catch {
        body = null;
    }
    if (!response.ok) throw new CloudDeleteRequestError(deleteFailure(response.status, body));
}

export function cloudDeleteNameMatches(displayName: string, name: string): boolean {
    return name === displayName;
}

export function withoutCloudConnection(clouds: CloudConnection[], connectionId: number): CloudConnection[] {
    const next = clouds.filter((cloud) => cloud.id !== connectionId);
    return next.length === clouds.length ? clouds : next;
}

export function CloudConnectionMenu({
    connection,
    theme,
    onEdit,
    onDelete,
}: {
    connection: CloudConnection;
    theme: 'light' | 'dark';
    onEdit: () => void;
    onDelete: () => void;
}) {
    const { t } = useTranslation();
    const label = t('cloudEdit.actions', { name: connection.display_name });

    return (
        <Dropdown>
            <Dropdown.Trigger
                aria-label={label}
                className="grid size-8 shrink-0 cursor-pointer place-items-center rounded-workspace-inset text-auth-muted hover:bg-auth-bg hover:text-auth-text focus-visible:outline-2 focus-visible:outline-auth-focus"
            >
                <WorkspaceIcon name="moreVertical" />
            </Dropdown.Trigger>
            <Dropdown.Popover placement="bottom end" data-theme={theme} data-auth-theme={theme} className={popover}>
                <Dropdown.Menu aria-label={label}>
                    <Dropdown.Item id="edit" onAction={onEdit} className={itemClass}>
                        {t('cloudEdit.edit')}
                    </Dropdown.Item>
                    <Dropdown.Item id="delete" onAction={onDelete} className={itemClass + ' text-danger'}>
                        {t('cloudEdit.delete')}
                    </Dropdown.Item>
                </Dropdown.Menu>
            </Dropdown.Popover>
        </Dropdown>
    );
}

export function CloudConnectionDeleteForm({
    connection,
    name,
    pending,
    error,
    onNameChange,
    onSubmit,
    onClose,
}: {
    connection: CloudConnection;
    name: string;
    pending: boolean;
    error: CloudDeleteErrorCode | null;
    onNameChange: (value: string) => void;
    onSubmit: (event: FormEvent<HTMLFormElement>) => void;
    onClose: () => void;
}) {
    const { t } = useTranslation();
    const matches = cloudDeleteNameMatches(connection.display_name, name);

    return (
        <Form onSubmit={onSubmit} autoComplete="off" className="grid w-full gap-0" aria-busy={pending}>
            <div className="grid gap-4 px-4 py-5 sm:px-6">
                <div className="grid gap-2 text-xs">
                    <p>{t('cloudDelete.localOnly', { name: connection.display_name })}</p>
                    <p className={noticeClass}>{t('cloudDelete.noRemote')}</p>
                </div>
                <div className="grid gap-1 rounded-auth border border-auth-divider p-3 text-xs">
                    <span className="font-bold text-auth-muted">{t('cloudDelete.connection')}</span>
                    <span className="wrap-anywhere font-bold">{connection.display_name}</span>
                </div>
                <TextField
                    name="name"
                    value={name}
                    onChange={onNameChange}
                    isReadOnly={pending}
                    className="min-w-0 gap-1.5"
                >
                    <Label className="text-xs font-bold">{t('cloudDelete.confirmLabel')}</Label>
                    <Input id="cloud-delete-name" autoComplete="off" className={inputClass} />
                </TextField>
                {error && (
                    <p role="alert" className={errorClass}>
                        {t(errorMessages[error])}
                    </p>
                )}
            </div>
            <div className="flex flex-wrap justify-end gap-2 border-t border-auth-divider px-4 py-4 sm:px-6">
                <Button type="button" variant="secondary" isDisabled={pending} onPress={onClose}>
                    {t('cloudDelete.cancel')}
                </Button>
                <PendingButton
                    type="submit"
                    variant="danger"
                    isPending={pending}
                    isDisabled={pending || !matches}
                    className={workspaceButton.danger}
                >
                    {t(pending ? 'cloudDelete.deleting' : 'cloudDelete.delete')}
                </PendingButton>
            </div>
        </Form>
    );
}

export function CloudConnectionDeleteDialog({
    connection,
    open,
    theme,
    onClose,
    onDeleted,
}: {
    connection: CloudConnection;
    open: boolean;
    theme: 'light' | 'dark';
    onClose: () => void;
    onDeleted: (connectionId: number) => void;
}) {
    const { t } = useTranslation();
    const [name, setName] = useState('');
    const [error, setError] = useState<CloudDeleteErrorCode | null>(null);
    const [pending, setPending] = useState(false);
    const submitting = useRef(false);

    useEffect(() => {
        if (!open) {
            setName('');
            setError(null);
            setPending(false);
            submitting.current = false;
        }
    }, [open]);

    function close() {
        if (pending) return;
        setName('');
        setError(null);
        onClose();
    }

    async function submit(event: FormEvent<HTMLFormElement>) {
        event.preventDefault();
        if (submitting.current || pending || !cloudDeleteNameMatches(connection.display_name, name)) return;

        const token = requestToken();
        if (!token) {
            setError('session');
            return;
        }

        submitting.current = true;
        setPending(true);
        setError(null);
        try {
            await deleteCloudConnection(connection.id, name, token);
            submitting.current = false;
            setPending(false);
            onDeleted(connection.id);
        } catch (failure) {
            submitting.current = false;
            setPending(false);
            setError(failure instanceof CloudDeleteRequestError ? failure.code : 'request');
        }
    }

    return (
        <Modal
            isOpen={open}
            onOpenChange={(next) => {
                if (!next && !pending) close();
            }}
        >
            <Modal.Backdrop isDismissable={!pending} isKeyboardDismissDisabled={pending}>
                <Modal.Container size="md" placement="center" scroll="inside" className="p-3 sm:p-4">
                    <Modal.Dialog
                        data-theme={theme}
                        data-auth-theme={theme}
                        className="w-full max-w-[550px] gap-0 overflow-hidden rounded-workspace-panel border border-auth-divider bg-auth-surface p-0 text-auth-text shadow-2xl"
                    >
                        <Modal.Header className="w-full flex-row items-center gap-3 border-b border-auth-divider px-4 py-5 sm:px-6">
                            <span className="grid size-9 shrink-0 place-items-center rounded-auth bg-danger/10 text-danger">
                                <WorkspaceIcon name="trash" className="size-5" />
                            </span>
                            <div className="min-w-0 flex-1">
                                <Modal.Heading className="text-sm font-bold">{t('cloudDelete.title')}</Modal.Heading>
                                <p className="mt-0.5 text-[11px] text-auth-muted wrap-anywhere">
                                    {connection.display_name}
                                </p>
                            </div>
                            <Button
                                isIconOnly
                                variant="ghost"
                                aria-label={t('cloudDelete.cancel')}
                                isDisabled={pending}
                                onPress={close}
                                className="size-9 min-w-0 text-auth-muted"
                            >
                                <WorkspaceIcon name="close" />
                            </Button>
                        </Modal.Header>
                        <CloudConnectionDeleteForm
                            connection={connection}
                            name={name}
                            pending={pending}
                            error={error}
                            onNameChange={(value) => {
                                setName(value);
                                setError(null);
                            }}
                            onSubmit={submit}
                            onClose={close}
                        />
                    </Modal.Dialog>
                </Modal.Container>
            </Modal.Backdrop>
        </Modal>
    );
}
