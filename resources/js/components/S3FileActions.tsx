import { Button, Dropdown, Form, Input, Label, Modal, TextField } from '@heroui/react';
import { useEffect, useRef, useState, type FormEvent } from 'react';
import { useTranslation } from 'react-i18next';
import {
    ActionRequestError,
    operationID,
    pollFolderOperation,
    retryableActionError,
    type FolderOperationResult,
} from './folderOperation';
import { PendingButton } from './PendingButton';
import { WorkspaceIcon } from './workspace';

export type S3FileAction = 'rename' | 'move' | 'trash' | 'permanent';
type FileEntry = { id: number; name: string; kind?: 'file' | 'folder' };
type Theme = 'light' | 'dark';
type FolderPage = { items: (FileEntry & { kind: string })[] | null; next_after: number | null };
type TrashEntry = FileEntry & { state: string; purge_after: string | null; folder: boolean };
type TrashPage = { items: TrashEntry[] | null; next_after: number | null };
const actions = ['rename', 'move', 'trash', 'permanent'] as const;
const popover = 'rounded-workspace-panel border border-auth-divider bg-auth-surface text-auth-text';
const itemClass = 'rounded-workspace-inset';
const errors = [
    'partial',
    'versions_unverified',
    'delete_denied',
    'copy_size',
    'conflict',
    'invalid_target',
    'inactive',
    'not_found',
    'tree_limit',
    'status_unknown',
] as const;

type ActionError = (typeof errors)[number] | 'failure';

function actionError(value: unknown): ActionError {
    return value instanceof Error ? (errors.find((code) => code === value.message) ?? 'failure') : 'failure';
}

async function send(path: string, method: string, data: object) {
    const token = document.cookie.split('; ').find((cookie) => cookie.startsWith('XSRF-TOKEN='));
    if (!token) throw new ActionRequestError('failure', null);
    const response = await fetch(path, {
        method,
        credentials: 'same-origin',
        redirect: 'error',
        headers: {
            Accept: 'application/json',
            'Content-Type': 'application/json',
            'X-XSRF-TOKEN': decodeURIComponent(token.slice('XSRF-TOKEN='.length)),
        },
        body: JSON.stringify(data),
    });
    if (!response.ok) {
        const payload = (await response.json().catch(() => null)) as { code?: unknown } | null;
        const code = errors.find((item) => item === payload?.code);
        throw new ActionRequestError(
            code ?? (response.status === 409 ? 'conflict' : response.status === 422 ? 'invalid_target' : 'failure'),
            response.status,
        );
    }
    const body = await response.text();
    if (!body) return undefined;
    try {
        return JSON.parse(body) as unknown;
    } catch {
        return undefined;
    }
}

function wait(ms: number, signal: AbortSignal) {
    return new Promise<void>((resolve) => {
        if (signal.aborted) {
            resolve();
            return;
        }
        let timer: ReturnType<typeof setTimeout>;
        const finish = () => {
            clearTimeout(timer);
            signal.removeEventListener('abort', finish);
            resolve();
        };
        timer = setTimeout(finish, ms);
        signal.addEventListener('abort', finish, { once: true });
    });
}

async function readPage<T>(url: string, signal: AbortSignal): Promise<T> {
    const res = await fetch(url, {
        credentials: 'same-origin',
        redirect: 'error',
        headers: { Accept: 'application/json' },
        signal,
    });
    if (!res.ok) throw new Error('failure');
    return (await res.json()) as T;
}

export function S3FileMenu({
    file,
    theme,
    onAction,
    download,
}: {
    file: FileEntry;
    theme: Theme;
    onAction?: (action: S3FileAction) => void;
    download?: { href: string; download: string } | null;
}) {
    const { t } = useTranslation();
    if (!download && !onAction) return null;
    return (
        <Dropdown>
            <Dropdown.Trigger
                aria-label={t('fileManagement.actions', { name: file.name })}
                className="pdrive-button pdrive-button--ghost pdrive-button--icon pdrive-button--compact"
            >
                <WorkspaceIcon name="more" />
            </Dropdown.Trigger>
            <Dropdown.Popover placement="bottom end" data-theme={theme} data-auth-theme={theme} className={popover}>
                <Dropdown.Menu aria-label={t('fileManagement.actions', { name: file.name })}>
                    {download && (
                        <Dropdown.Item
                            id="download"
                            href={download.href}
                            download={download.download}
                            className={itemClass}
                        >
                            {t('fileManagement.download')}
                        </Dropdown.Item>
                    )}
                    {onAction &&
                        actions.map((action) => (
                            <Dropdown.Item
                                key={action}
                                id={action}
                                onAction={() => onAction(action)}
                                className={itemClass + (action === 'permanent' ? ' text-danger' : '')}
                            >
                                {t(`fileManagement.${action}`)}
                            </Dropdown.Item>
                        ))}
                </Dropdown.Menu>
            </Dropdown.Popover>
        </Dropdown>
    );
}

export function S3FileDialog({
    file,
    action,
    connection,
    theme,
    close,
    done,
    onOperation,
    onRelease,
}: {
    file: FileEntry;
    action: S3FileAction;
    connection: number;
    theme: Theme;
    close: () => void;
    done: () => void;
    onOperation?: (id: number) => void;
    onRelease?: (id: number) => void;
}) {
    const { t } = useTranslation();
    const [name, setName] = useState(file.name);
    const [confirm, setConfirm] = useState('');
    const [saving, setSaving] = useState(false);
    const [error, setError] = useState<ActionError | ''>('');
    const [job, setJob] = useState<'queued' | 'running' | null>(null);
    const [unknownOutcome, setUnknownOutcome] = useState(false);
    const [path, setPath] = useState<FileEntry[]>([]);
    const submitting = useRef(false);
    const finished = useRef(false);
    const mounted = useRef(true);
    const ownedID = useRef<number | null>(null);
    const pollController = useRef<AbortController | null>(null);
    const releaseRef = useRef(onRelease);
    releaseRef.current = onRelease;
    const parent = path.at(-1)?.id ?? null;

    useEffect(() => {
        mounted.current = true;
        return () => {
            mounted.current = false;
            pollController.current?.abort();
            if (ownedID.current !== null && !finished.current) {
                releaseRef.current?.(ownedID.current);
                ownedID.current = null;
            }
        };
    }, []);

    async function pollRename(id: number, signal: AbortSignal) {
        let failures = 0;
        while (!signal.aborted) {
            let result: FolderOperationResult;
            try {
                const response = await fetch('/clouds/' + connection + '/folder-operations', {
                    headers: { Accept: 'application/json' },
                    credentials: 'same-origin',
                    redirect: 'error',
                    signal,
                });
                if (!response.ok) throw new Error('failure');
                result = { type: 'response', body: await response.json() };
            } catch {
                if (signal.aborted) return;
                result = { type: 'error' };
            }

            const decision = pollFolderOperation(id, result, failures);
            if (decision.type === 'stop') return;
            if (decision.type === 'complete') {
                if (finished.current) return;
                finished.current = true;
                ownedID.current = null;
                pollController.current = null;
                setJob(null);
                setSaving(false);
                submitting.current = false;
                done();
                return;
            }
            if (decision.type === 'failed') {
                pollController.current = null;
                setJob(null);
                setError(actionError(new Error(decision.error)));
                setSaving(false);
                submitting.current = false;
                return;
            }
            if (decision.type === 'unknown') {
                pollController.current = null;
                setJob(null);
                setError(decision.error);
                setUnknownOutcome(true);
                setSaving(false);
                submitting.current = false;
                if (ownedID.current !== null) {
                    releaseRef.current?.(ownedID.current);
                    ownedID.current = null;
                }
                return;
            }
            if (decision.progress.type === 'pending') setJob(decision.progress.state);
            failures = decision.progress.type === 'unknown' ? failures + 1 : 0;
            await wait(decision.delay, signal);
        }
    }

    async function submit(event: FormEvent<HTMLFormElement>) {
        event.preventDefault();
        if (submitting.current || unknownOutcome || (action === 'permanent' && confirm !== file.name)) return;
        if (ownedID.current !== null) {
            releaseRef.current?.(ownedID.current);
            ownedID.current = null;
        }
        const renaming = file.kind === 'folder' && action === 'rename';
        submitting.current = true;
        setSaving(true);
        setError('');
        setUnknownOutcome(false);
        if (renaming) setJob('queued');
        let controller: AbortController | null = null;
        let enqueuedID: number | null = null;
        try {
            const base = '/clouds/' + connection + '/items/' + file.id;
            if (file.kind === 'folder') {
                const result = await send(
                    '/clouds/' + connection + '/folders/' + file.id + '/operations',
                    'POST',
                    action === 'rename' ? { action, name } : { action, parent_id: parent, name: confirm },
                );
                if (!mounted.current) return;
                if (renaming) {
                    enqueuedID = operationID(
                        typeof result === 'object' && result !== null ? (result as { id?: unknown }).id : undefined,
                    );
                    if (enqueuedID === null) {
                        setJob(null);
                        setError('status_unknown');
                        setUnknownOutcome(true);
                        return;
                    }
                    ownedID.current = enqueuedID;
                    controller = new AbortController();
                    pollController.current = controller;
                    onOperation?.(enqueuedID);
                }
            } else {
                if (action === 'rename') await send(base + '/name', 'PATCH', { name });
                if (action === 'move') await send(base + '/parent', 'PATCH', { parent_id: parent });
                if (action === 'trash') await send(base + '/trash', 'POST', {});
                if (action === 'permanent') await send(base, 'DELETE', { name: confirm });
            }
            if (!renaming) {
                if (!mounted.current) return;
                done();
            }
        } catch (err) {
            if (!mounted.current) return;
            setJob(null);
            if (renaming && !retryableActionError(err)) {
                setError('status_unknown');
                setUnknownOutcome(true);
                return;
            }
            setError(actionError(err));
        } finally {
            if (!controller) {
                submitting.current = false;
                if (mounted.current) setSaving(false);
            }
        }
        if (!controller || enqueuedID === null || !mounted.current) return;
        await pollRename(enqueuedID, controller.signal);
    }
    return (
        <Modal
            isOpen
            onOpenChange={(open) => {
                if (!open && !saving) close();
            }}
        >
            <Modal.Backdrop isDismissable={!saving} isKeyboardDismissDisabled={saving}>
                <Modal.Container
                    size="md"
                    placement="center"
                    scroll="inside"
                    className={action === 'move' ? '[&_[data-slot=modal-dialog]]:max-w-[48rem]' : undefined}
                >
                    <Modal.Dialog data-theme={theme} data-auth-theme={theme} className={popover}>
                        <Modal.Header>
                            <Modal.Heading>{t(`fileManagement.${action}`)}</Modal.Heading>
                        </Modal.Header>
                        <Form key={action} className="w-full" onSubmit={submit} aria-busy={saving}>
                            <Modal.Body className="w-full gap-3">
                                <p className="text-sm font-semibold wrap-anywhere">{file.name}</p>
                                {action === 'rename' && (
                                    <TextField value={name} onChange={setName} isRequired isReadOnly={saving}>
                                        <Label>{t('fileManagement.newName')}</Label>
                                        <Input maxLength={1024} className="pdrive-input" />
                                    </TextField>
                                )}
                                {job && (
                                    <div role="status" className="text-sm text-auth-muted">
                                        <span>{t(`fileManagement.job.${job}`)}</span>
                                    </div>
                                )}
                                {action === 'trash' && (
                                    <p className="text-sm text-auth-muted">
                                        {t(
                                            file.kind === 'folder'
                                                ? 'fileManagement.trashTreeNotice'
                                                : 'fileManagement.trashNotice',
                                        )}
                                    </p>
                                )}
                                {action === 'permanent' && (
                                    <>
                                        <p className="text-sm text-danger">
                                            {t(
                                                file.kind === 'folder'
                                                    ? 'fileManagement.permanentTreeNotice'
                                                    : 'fileManagement.permanentNotice',
                                            )}
                                        </p>
                                        <TextField value={confirm} onChange={setConfirm} isRequired isReadOnly={saving}>
                                            <Label>
                                                {t(
                                                    file.kind === 'folder'
                                                        ? 'fileManagement.confirmFolder'
                                                        : 'fileManagement.confirmName',
                                                )}
                                            </Label>
                                            <Input autoComplete="off" className="pdrive-input" />
                                        </TextField>
                                    </>
                                )}
                                {action === 'move' && (
                                    <FolderPicker
                                        connection={connection}
                                        path={path}
                                        select={setPath}
                                        disabled={saving}
                                    />
                                )}

                                {error && (
                                    <p role="alert" className="text-sm text-danger">
                                        {t(`fileManagement.error.${error}`)}
                                    </p>
                                )}
                            </Modal.Body>
                            <Modal.Footer className="w-full">
                                <Button
                                    type="button"
                                    variant="secondary"
                                    className="pdrive-button pdrive-button--secondary"
                                    isDisabled={saving}
                                    onPress={close}
                                >
                                    {t(unknownOutcome ? 'fileManagement.close' : 'profile.cancel')}
                                </Button>
                                <PendingButton
                                    type="submit"
                                    variant={action === 'permanent' || action === 'trash' ? 'danger' : 'primary'}
                                    className={
                                        action === 'permanent' || action === 'trash'
                                            ? 'pdrive-button pdrive-button--danger'
                                            : 'pdrive-button pdrive-button--primary'
                                    }
                                    isPending={saving}
                                    isDisabled={unknownOutcome || (action === 'permanent' && confirm !== file.name)}
                                >
                                    {t(`fileManagement.${action}`)}
                                </PendingButton>
                            </Modal.Footer>
                        </Form>
                    </Modal.Dialog>
                </Modal.Container>
            </Modal.Backdrop>
        </Modal>
    );
}

function FolderPicker({
    connection,
    path,
    select,
    disabled,
}: {
    connection: number;
    path: FileEntry[];
    select: (next: FileEntry[]) => void;
    disabled: boolean;
}) {
    const { t } = useTranslation();
    const parent = path.at(-1) ?? null;
    const previous = path.at(-2) ?? null;
    return (
        <div className="grid min-w-0 gap-2.5 text-sm">
            <nav
                aria-label={t('fileManagement.destination')}
                className="flex min-w-0 items-center gap-1 overflow-x-auto pb-1"
            >
                <Button
                    variant="ghost"
                    isDisabled={disabled}
                    onPress={() => select([])}
                    aria-current={!parent ? 'location' : undefined}
                    className="pdrive-button pdrive-button--ghost pdrive-button--compact min-w-0 shrink-0 px-2"
                >
                    <WorkspaceIcon name="home" />
                    {t('workspace.rootFolder')}
                </Button>
                {path.map((entry, index) => (
                    <span key={entry.id} className="flex min-w-0 shrink-0 items-center gap-1">
                        <WorkspaceIcon name="chevron" className="size-3 text-auth-muted" />
                        <Button
                            variant="ghost"
                            isDisabled={disabled}
                            onPress={() => select(path.slice(0, index + 1))}
                            aria-current={index === path.length - 1 ? 'location' : undefined}
                            className="pdrive-button pdrive-button--ghost pdrive-button--compact min-w-0 max-w-40 shrink-0 px-2"
                        >
                            <span className="truncate">{entry.name}</span>
                        </Button>
                    </span>
                ))}
            </nav>
            <div
                className={
                    'grid h-[min(19rem,45dvh)] min-w-0 overflow-hidden rounded-workspace-panel border border-auth-divider bg-auth-bg ' +
                    (parent ? 'sm:grid-cols-2' : '')
                }
            >
                {parent && (
                    <div className="hidden min-h-0 min-w-0 border-r border-auth-divider sm:block">
                        <FolderColumn
                            key={previous?.id ?? 'root'}
                            connection={connection}
                            parent={previous}
                            selected={parent}
                            disabled={disabled}
                            onPick={(entry) => select([...path.slice(0, -1), entry])}
                        />
                    </div>
                )}
                <FolderColumn
                    key={parent?.id ?? 'root'}
                    connection={connection}
                    parent={parent}
                    selected={null}
                    disabled={disabled}
                    onPick={(entry) => select([...path, entry])}
                />
            </div>
            <p className="text-xs text-auth-muted wrap-anywhere">
                {t('fileManagement.destination')}: <strong>{parent?.name ?? t('workspace.rootFolder')}</strong>
            </p>
        </div>
    );
}

function FolderColumn({
    connection,
    parent,
    selected,
    disabled,
    onPick,
}: {
    connection: number;
    parent: FileEntry | null;
    selected: FileEntry | null;
    disabled: boolean;
    onPick: (entry: FileEntry) => void;
}) {
    const { t } = useTranslation();
    const [pages, setPages] = useState<FileEntry[]>([]);
    const [cursor, setCursor] = useState<number | null>(null);
    const [result, setResult] = useState<{ cursor: number | null; next: number | null; failed: boolean }>();
    const [retry, setRetry] = useState(0);
    const parentID = parent?.id ?? null;
    const busy = result?.cursor !== cursor;
    useEffect(() => {
        const controller = new AbortController();
        const params = new URLSearchParams();
        if (parentID !== null) params.set('parent', String(parentID));
        if (cursor !== null) params.set('after', String(cursor));
        void readPage<FolderPage>('/clouds/' + connection + '/items?' + params.toString(), controller.signal).then(
            (page) => {
                if (controller.signal.aborted) return;
                const folders = (page.items ?? []).filter((entry) => entry.kind === 'folder');
                setPages((current) =>
                    cursor === null
                        ? folders
                        : [...current, ...folders.filter((entry) => !current.some((old) => old.id === entry.id))],
                );
                setResult({ cursor, next: page.next_after, failed: false });
            },
            () => {
                if (!controller.signal.aborted) setResult({ cursor, next: null, failed: true });
            },
        );
        return () => controller.abort();
    }, [connection, parentID, cursor, retry]);
    const visible = selected && !pages.some((entry) => entry.id === selected.id) ? [selected, ...pages] : pages;
    return (
        <section
            aria-label={parent?.name ?? t('workspace.rootFolder')}
            className="flex h-full min-h-0 min-w-0 flex-col"
        >
            <p
                className="truncate border-b border-auth-divider px-3 py-2 text-xs font-semibold text-auth-muted"
                title={parent?.name}
            >
                {parent?.name ?? t('workspace.rootFolder')}
            </p>
            <div className="min-h-0 flex-1 overflow-y-auto p-1.5">
                <ul className="grid gap-0.5">
                    {visible.map((entry) => (
                        <li key={entry.id} className="min-w-0">
                            <Button
                                variant="ghost"
                                isDisabled={disabled}
                                onPress={() => onPick(entry)}
                                aria-current={selected?.id === entry.id ? 'true' : undefined}
                                className={
                                    'pdrive-button pdrive-button--ghost pdrive-button--compact pdrive-button--start pdrive-button--block h-9 min-w-0 gap-2 px-2 text-xs ' +
                                    (selected?.id === entry.id
                                        ? 'bg-auth-accent-soft text-auth-accent'
                                        : 'text-auth-text hover:bg-auth-surface')
                                }
                            >
                                <WorkspaceIcon name="folder" className="size-4 shrink-0" />
                                <span className="min-w-0 flex-1 truncate text-left" title={entry.name}>
                                    {entry.name}
                                </span>
                                <WorkspaceIcon name="chevron" className="size-3 shrink-0 text-auth-muted" />
                            </Button>
                        </li>
                    ))}
                </ul>
                {busy ? (
                    <p role="status" className="p-2 text-xs text-auth-muted">
                        {t('workspace.loadingItems')}
                    </p>
                ) : result?.failed ? (
                    <Button
                        variant="ghost"
                        isDisabled={disabled}
                        onPress={() => {
                            setResult(undefined);
                            setRetry((value) => value + 1);
                        }}
                        className="pdrive-button pdrive-button--ghost"
                    >
                        {t('workspace.retry')}
                    </Button>
                ) : result?.next != null ? (
                    <Button
                        variant="ghost"
                        isDisabled={disabled}
                        onPress={() => setCursor(result.next)}
                        className="pdrive-button pdrive-button--ghost"
                    >
                        {t('workspace.nextPage')}
                    </Button>
                ) : visible.length === 0 ? (
                    <p className="p-2 text-xs text-auth-muted">{t('fileManagement.noSubfolders')}</p>
                ) : null}
            </div>
        </section>
    );
}

export function S3TrashDialog({
    connection,
    theme,
    close,
    restored,
    canRestore,
}: {
    connection: number;
    theme: Theme;
    close: () => void;
    restored: () => void;
    canRestore: boolean;
}) {
    const { t, i18n } = useTranslation();
    const [revision, setRevision] = useState(0);
    const [after, setAfter] = useState<number | null>(null);
    const [listing, setListing] = useState<{ key: string; page?: TrashPage }>();
    const [selected, setSelected] = useState<TrashEntry | null>(null);
    const [saving, setSaving] = useState(false);
    const [error, setError] = useState<ActionError | ''>('');
    const key = String(revision) + ':' + String(after);
    const page = listing?.key === key ? listing.page : undefined;
    const base = '/clouds/' + connection + '/trash';
    useEffect(() => {
        const controller = new AbortController();
        void readPage<TrashPage>(after === null ? base : base + '?after=' + after, controller.signal).then(
            (page) => {
                if (!controller.signal.aborted) setListing({ key, page });
            },
            () => {
                if (!controller.signal.aborted) setListing({ key });
            },
        );
        return () => controller.abort();
    }, [base, key, after]);

    async function restore(event: FormEvent<HTMLFormElement>) {
        event.preventDefault();
        if (!selected || saving || !canRestore) return;
        const name = new FormData(event.currentTarget).get('name');
        setSaving(true);
        setError('');
        try {
            await send(base + '/' + selected.id + (selected.folder ? '/restore-tree' : '/restore'), 'POST', { name });
            if (selected.folder) close();
            setSelected(null);
            setAfter(null);
            setRevision((value) => value + 1);
            restored();
        } catch (err) {
            setError(actionError(err));
        } finally {
            setSaving(false);
        }
    }
    return (
        <Modal
            isOpen
            onOpenChange={(open) => {
                if (!open && !saving) close();
            }}
        >
            <Modal.Backdrop isDismissable={!saving} isKeyboardDismissDisabled={saving}>
                <Modal.Container size="lg" placement="center" scroll="inside">
                    <Modal.Dialog data-theme={theme} data-auth-theme={theme} className={popover}>
                        <Modal.Header>
                            <Modal.Heading>{t('fileManagement.bin')}</Modal.Heading>
                        </Modal.Header>
                        <Modal.Body className="gap-3">
                            {!page ? (
                                <p role="status">
                                    {t(listing?.key === key ? 'workspace.itemsError' : 'workspace.loadingItems')}
                                </p>
                            ) : !page.items?.length ? (
                                <p>{t('fileManagement.emptyBin')}</p>
                            ) : (
                                <ul className="grid max-h-64 gap-1 overflow-y-auto">
                                    {page.items.map((entry) => (
                                        <li
                                            key={entry.id}
                                            className="flex flex-wrap items-center justify-between gap-2 border-b border-auth-divider py-2"
                                        >
                                            <div className="min-w-0 text-sm">
                                                <p className="font-semibold wrap-anywhere">{entry.name}</p>
                                                <p className="text-xs text-auth-muted">
                                                    {entry.state !== 'trashed'
                                                        ? t('fileManagement.needsRecovery')
                                                        : entry.purge_after &&
                                                          t('fileManagement.restoreUntil', {
                                                              date: new Intl.DateTimeFormat(i18n.language, {
                                                                  dateStyle: 'medium',
                                                                  timeStyle: 'short',
                                                              }).format(new Date(entry.purge_after)),
                                                          })}
                                                </p>
                                            </div>
                                            <Button
                                                variant="ghost"
                                                className="pdrive-button pdrive-button--ghost"
                                                isDisabled={
                                                    !canRestore ||
                                                    (entry.folder && entry.state !== 'trashed') ||
                                                    saving ||
                                                    (!!entry.purge_after && Date.parse(entry.purge_after) <= Date.now())
                                                }
                                                onPress={() => {
                                                    setSelected(entry);
                                                    setError('');
                                                }}
                                            >
                                                {t('fileManagement.restore')}
                                            </Button>
                                        </li>
                                    ))}
                                </ul>
                            )}
                            <div className="flex justify-between">
                                {after !== null && (
                                    <Button
                                        variant="ghost"
                                        className="pdrive-button pdrive-button--ghost"
                                        isDisabled={saving}
                                        onPress={() => setAfter(null)}
                                    >
                                        {t('fileManagement.firstPage')}
                                    </Button>
                                )}
                                {page?.next_after != null && (
                                    <Button
                                        variant="ghost"
                                        className="pdrive-button pdrive-button--ghost"
                                        isDisabled={saving}
                                        onPress={() => setAfter(page.next_after)}
                                    >
                                        {t('workspace.nextPage')}
                                    </Button>
                                )}
                            </div>
                            {selected && (
                                <Form onSubmit={restore} key={selected.id} className="w-full gap-3">
                                    <TextField name="name" defaultValue={selected.name} isRequired isReadOnly={saving}>
                                        <Label>{t('fileManagement.restoreName')}</Label>
                                        <Input maxLength={1024} className="pdrive-input" />
                                    </TextField>
                                    {error && (
                                        <p role="alert" className="text-sm text-danger">
                                            {t(`fileManagement.error.${error}`)}
                                        </p>
                                    )}
                                    <PendingButton
                                        type="submit"
                                        className="pdrive-button pdrive-button--primary"
                                        isPending={saving}
                                    >
                                        {t('fileManagement.restore')}
                                    </PendingButton>
                                </Form>
                            )}
                        </Modal.Body>
                        <Modal.Footer>
                            <Button
                                variant="secondary"
                                className="pdrive-button pdrive-button--secondary"
                                onPress={close}
                                isDisabled={saving}
                            >
                                {t('profile.cancel')}
                            </Button>
                        </Modal.Footer>
                    </Modal.Dialog>
                </Modal.Container>
            </Modal.Backdrop>
        </Modal>
    );
}
