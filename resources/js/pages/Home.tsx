import { Button, Card, Dropdown, Form, Input, Label, Modal, TextField } from '@heroui/react';
import { Head, router, usePage } from '@inertiajs/react';
import { useCallback, useEffect, useRef, useState, type FormEvent } from 'react';
import { CloudConnect } from '../components/CloudConnect';
import { CloudConnectionEditDialog, applyCloudConnectionSummary } from '../components/CloudConnectionEdit';
import {
    CloudConnectionDeleteDialog,
    CloudConnectionMenu,
    withoutCloudConnection,
} from '../components/CloudConnectionDelete';
import { FilePreviewDialog } from '../components/FilePreviewDialog';
import { fileIconName } from '../components/fileIcon';
import { downloadLink } from '../components/filePreview';
import { PendingButton } from '../components/PendingButton';
import { S3FileDialog, S3FileMenu, S3TrashDialog, type S3FileAction } from '../components/S3FileActions';
import { S3FolderProgress } from '../components/S3FolderProgress';
import {
    UploadDialog,
    UPLOAD_DIALOG_ENABLED,
    UploadDialogSessionStore,
    type UploadDialogSessionLike,
} from '../components/UploadDialog';
import { type CloudConnection, ProviderIcon, WorkspaceIcon, providerNames } from '../components/workspace';
import { OverviewCards, RecentFiles, type OverviewState } from '../components/workspaceOverview';
import { useLogout } from '../hooks/useLogout';
import { useTheme } from '../hooks/useTheme';
import { useAppLanguage } from '../i18n';
import { WorkspaceLayout } from '../layouts/WorkspaceLayout';

type CloudItem = {
    id: number;
    kind: 'file' | 'folder';
    name: string;
    size_bytes: number | null;
    remote_modified_at: string | null;
};

type FolderLink = Pick<CloudItem, 'id' | 'name'>;

function cloudPath(id: number, folder?: number) {
    return '/c/' + id + (folder === undefined ? '' : '/folders/' + folder);
}

function routeWithQuery(path: string, params: URLSearchParams) {
    const query = params.toString();
    return query ? path + '?' + query : path;
}

type Cursor = number | string | null;
type ItemPage = { items: CloudItem[] | null; next_after: Cursor };
type Resource<T> = { data: T; failed: false } | { failed: true };

const cardClass = 'min-w-0 rounded-workspace-panel border border-auth-divider bg-auth-surface text-auth-text shadow-sm';
const textButton = 'pdrive-button pdrive-button--text min-w-0 px-2 py-1.5';

async function getJSON<T>(url: string, options: RequestInit): Promise<T> {
    const headers = new Headers(options.headers);
    headers.set('Accept', 'application/json');
    const response = await fetch(url, { ...options, credentials: 'same-origin', headers });
    if (!response.ok) throw new Error('Cloud request failed');
    return (await response.json()) as T;
}

async function getConnections(signal: AbortSignal) {
    const clouds: CloudConnection[] = [];
    let after: number | null = null;
    do {
        const query = after === null ? '' : '?' + new URLSearchParams({ after: String(after) });
        const page: { connections: CloudConnection[] | null; next_after: number | null } = await getJSON(
            '/clouds' + query,
            { signal },
        );
        clouds.push(...(page.connections ?? []));
        after = page.next_after ?? null;
    } while (after !== null);
    return clouds;
}

function getItems(
    id: CloudConnection['id'],
    provider: CloudConnection['provider'],
    parent: number | null,
    after: Cursor,
    signal: AbortSignal,
) {
    const path = `/clouds/${id}`;
    if (provider === 's3') {
        // Browsing S3 updates the indexed folder, so this provider uses the CSRF-protected route.
        const token = document.cookie.split('; ').find((cookie) => cookie.startsWith('XSRF-TOKEN='));
        if (!token) throw new Error('Missing CSRF token');
        return getJSON<ItemPage>(path + '/browse', {
            method: 'POST',
            headers: {
                'Content-Type': 'application/json',
                'X-XSRF-TOKEN': decodeURIComponent(token.slice('XSRF-TOKEN='.length)),
            },
            body: JSON.stringify({ parent_id: parent, after: after === null ? undefined : String(after) }),
            signal,
        });
    }

    const query = new URLSearchParams({ parent: parent === null ? '' : String(parent) });
    if (after !== null) query.set('after', String(after));
    return getJSON<ItemPage>(path + '/items?' + query, { signal });
}

export default function Home({ owner, folders }: { owner: { name: string }; folders: FolderLink[] }) {
    const { url } = usePage();
    const location = new URL(url, 'https://pdrive.invalid');
    const selectedID = Number(/^\/c\/(\d+)(?:\/|$)/.exec(location.pathname)?.[1]) || null;
    function selectCloud(id: number | null) {
        const path = id === null ? '/home' : cloudPath(id);
        if (location.pathname !== path || location.search) router.get(path, {}, { preserveState: true });
    }
    const { t } = useAppLanguage();
    const { logout, loggingOut } = useLogout();
    const { theme, toggleTheme } = useTheme();
    const [revision, setRevision] = useState(0);
    const [clouds, setClouds] = useState<CloudConnection[]>([]);
    const [connectionsResult, setConnectionsResult] = useState<{ revision: number; failed: boolean }>();
    const [editingCloud, setEditingCloud] = useState<CloudConnection | null>(null);
    const [deletingCloud, setDeletingCloud] = useState<CloudConnection | null>(null);
    const [completedUpload, setCompletedUpload] = useState<{
        connectionId: number;
        parentId: number | null;
        itemId: number;
        nonce: number;
    } | null>(null);
    // Home owns retained upload sessions so hiding the dialog never discards an
    // unresolved attempt or replaces its idempotency key. Opening a destination
    // again recovers the same controller, including terminal/ambiguous outcomes.
    const [uploadSessions] = useState(
        () =>
            new UploadDialogSessionStore({
                onCompleted: (session, item) =>
                    setCompletedUpload((current) => ({
                        connectionId: session.connectionId,
                        parentId: session.parentId,
                        itemId: item.id,
                        nonce: (current?.nonce ?? 0) + 1,
                    })),
            }),
    );
    const [uploadSession, setUploadSession] = useState<UploadDialogSessionLike | null>(null);
    const [uploadOpen, setUploadOpen] = useState(false);

    useEffect(() => {
        const controller = new AbortController();
        void getConnections(controller.signal).then(
            (data) => {
                if (controller.signal.aborted) return;
                setClouds(data);
                setConnectionsResult({ revision, failed: false });
            },
            () => {
                if (!controller.signal.aborted) setConnectionsResult({ revision, failed: true });
            },
        );
        return () => controller.abort();
    }, [revision]);

    function reloadConnections() {
        setRevision((current) => current + 1);
    }

    function cloudUpdated(updated: CloudConnection) {
        setClouds((current) => applyCloudConnectionSummary(current, updated));
        setEditingCloud((current) => (current && current.id === updated.id ? { ...current, ...updated } : current));
    }

    function cloudDeleted(connectionId: number) {
        setClouds((current) => withoutCloudConnection(current, connectionId));
        setEditingCloud((current) => (current && current.id === connectionId ? null : current));
        setDeletingCloud((current) => (current && current.id === connectionId ? null : current));
    }

    const selectedCloud = clouds.find((cloud) => cloud.id === selectedID) ?? null;
    const loading = connectionsResult?.revision !== revision;
    const failed = !loading && connectionsResult.failed;
    const overviewState: OverviewState = loading ? 'loading' : failed ? 'failed' : 'ready';

    return (
        <WorkspaceLayout
            owner={owner}
            theme={theme}
            toggleTheme={toggleTheme}
            clouds={clouds}
            selectedCloud={selectedCloud}
            onSelectCloud={selectCloud}
            onLogout={logout}
            loggingOut={loggingOut}
        >
            <Head title={selectedCloud?.display_name ?? t('workspace.overview')} />
            <div className="flex min-w-0 flex-1 flex-col gap-6 pt-6 pb-5 text-auth-text lg:gap-7 lg:pt-8">
                {selectedID === null && (
                    <header className="flex flex-wrap items-start justify-between gap-4">
                        <div className="grid min-w-0 gap-2">
                            <p className="text-[11px] font-bold tracking-widest text-auth-accent uppercase">
                                {t('workspace.eyebrow')}
                            </p>
                            <h1 className="text-3xl leading-tight font-bold tracking-tight wrap-anywhere">
                                {t('workspace.welcome')}
                            </h1>
                            <p className="text-sm text-auth-muted">{t('workspace.intro')}</p>
                        </div>
                        <CloudConnect
                            theme={theme}
                            onConnected={reloadConnections}
                            open={location.pathname === '/c/new'}
                            onOpenChange={(open) => {
                                if (open) router.push({ url: '/c/new', preserveState: true, preserveScroll: true });
                                else router.replace({ url: '/home', preserveState: true, preserveScroll: true });
                            }}
                        />
                    </header>
                )}

                {selectedID === null && <OverviewCards clouds={clouds} state={overviewState} />}
                {failed && <LoadError message={t('workspace.connectionsError')} onRetry={reloadConnections} />}
                {selectedCloud ? (
                    <CloudBrowser
                        key={selectedCloud.id}
                        cloud={selectedCloud}
                        theme={theme}
                        folders={folders}
                        search={location.search}
                        onUpload={(parentId) => {
                            setUploadSession(
                                uploadSessions.sessionFor(selectedCloud.id, parentId, selectedCloud.provider),
                            );
                            setUploadOpen(true);
                        }}
                        refreshUpload={completedUpload?.connectionId === selectedCloud.id ? completedUpload : null}
                    />
                ) : selectedID !== null ? (
                    !failed && (
                        <StateCard
                            message={t(loading ? 'workspace.loadingConnections' : 'workspace.connectionsError')}
                        />
                    )
                ) : (
                    <section
                        id="workspace-clouds"
                        aria-labelledby="workspace-clouds-title"
                        className="grid scroll-mt-24 gap-3"
                        aria-busy={loading}
                    >
                        <header className="grid gap-1.5">
                            <h2 id="workspace-clouds-title" className="text-lg font-medium">
                                {t('workspace.clouds')}
                            </h2>
                            <p className="text-sm text-auth-muted">{t('workspace.cloudsIntro')}</p>
                        </header>
                        {loading && <StateCard message={t('workspace.loadingConnections')} />}
                        {!loading && !failed && clouds.length === 0 && (
                            <StateCard message={t('workspace.noConnections')} />
                        )}
                        {clouds.length > 0 && (
                            <ul className="grid grid-cols-[repeat(auto-fill,minmax(min(100%,13rem),1fr))] gap-3.5">
                                {clouds.map((cloud) => (
                                    <li key={cloud.id} className="min-w-0">
                                        <Card className={cardClass + ' h-full p-0'}>
                                            <div className="flex min-w-0 items-center gap-1 p-1">
                                                <Button
                                                    type="button"
                                                    variant="ghost"
                                                    onPress={() => selectCloud(cloud.id)}
                                                    className="pdrive-button pdrive-button--ghost pdrive-button--start pdrive-button--block h-auto min-h-16 min-w-0 flex-1 gap-2.5 rounded-workspace-panel p-2 text-auth-text"
                                                >
                                                    <ProviderIcon provider={cloud.provider} size={44} />
                                                    <span className="grid min-w-0 flex-1 gap-1 whitespace-normal">
                                                        <span className="wrap-anywhere font-bold">
                                                            {cloud.display_name}
                                                        </span>
                                                        <span className="text-xs text-auth-muted">
                                                            {providerNames[cloud.provider]}
                                                        </span>
                                                    </span>
                                                </Button>
                                                <CloudConnectionMenu
                                                    connection={cloud}
                                                    theme={theme}
                                                    onEdit={() => setEditingCloud(cloud)}
                                                    onDelete={() => setDeletingCloud(cloud)}
                                                />
                                            </div>
                                        </Card>
                                    </li>
                                ))}
                            </ul>
                        )}
                    </section>
                )}
                {selectedID === null && <RecentFiles />}
                {editingCloud && (
                    <CloudConnectionEditDialog
                        key={editingCloud.id}
                        connection={editingCloud}
                        open
                        theme={theme}
                        onClose={() => setEditingCloud(null)}
                        onUpdated={cloudUpdated}
                    />
                )}
                {deletingCloud && (
                    <CloudConnectionDeleteDialog
                        key={deletingCloud.id}
                        connection={deletingCloud}
                        open
                        theme={theme}
                        onClose={() => setDeletingCloud(null)}
                        onDeleted={cloudDeleted}
                    />
                )}
                {UPLOAD_DIALOG_ENABLED && uploadOpen && uploadSession && (
                    <UploadDialog
                        session={uploadSession}
                        theme={theme}
                        enabled={UPLOAD_DIALOG_ENABLED}
                        onClose={() => setUploadOpen(false)}
                    />
                )}
            </div>
        </WorkspaceLayout>
    );
}

function CloudBrowser({
    cloud: { id, provider, status, display_name: name },
    theme,
    folders,
    search,
    onUpload,
    refreshUpload,
}: {
    cloud: CloudConnection;
    theme: 'light' | 'dark';
    folders: FolderLink[];
    search: string;
    onUpload: (parentId: number | null) => void;
    refreshUpload: { parentId: number | null; itemId: number; nonce: number } | null;
}) {
    const { t, language } = useAppLanguage();
    const params = new URLSearchParams(search);
    const cursors = [null, ...params.getAll('after')];
    const rawAction = params.get('action');
    const action =
        provider === 's3' &&
        status === 'active' &&
        (rawAction === 'folder' || (!UPLOAD_DIALOG_ENABLED && rawAction === 'upload'))
            ? rawAction
            : null;
    const view = params.get('view') === 'grid' ? 'grid' : 'list';
    const query = params.get('q') ?? '';
    const [attempt, setAttempt] = useState(0);
    const [inlineOperationID, setInlineOperationID] = useState<number | null>(null);
    const inlineOperationIDs = useRef(new Set<number>());
    const [result, setResult] = useState<{ request: string; resource: Resource<ItemPage> }>();
    const [saving, setSaving] = useState(false);
    const [actionError, setActionError] = useState(false);
    const [previewID, setPreviewID] = useState<number | null>(null);
    const parent = folders.at(-1)?.id ?? null;
    const after = cursors.at(-1) ?? null;
    const request = JSON.stringify([parent, after, attempt]);

    useEffect(() => {
        const controller = new AbortController();
        async function load() {
            try {
                const data = await getItems(id, provider, parent, after, controller.signal);
                if (!controller.signal.aborted) setResult({ request, resource: { data, failed: false } });
            } catch {
                if (!controller.signal.aborted) setResult({ request, resource: { failed: true } });
            }
        }
        void load();
        return () => controller.abort();
    }, [id, provider, parent, after, request]);

    useEffect(() => () => inlineOperationIDs.current.clear(), []);

    const resource = result?.request === request ? result.resource : undefined;
    const items = resource?.failed === false ? (resource.data.items ?? []) : [];
    const filter = query.trim().toLocaleLowerCase(language);
    const matches = items.filter((item) => item.name.toLocaleLowerCase(language).includes(filter));
    const visible = [
        ...matches.filter((item) => item.kind === 'folder'),
        ...matches.filter((item) => item.kind === 'file'),
    ];
    const targetID = Number(params.get('file'));
    const selectedFile = items.find((item) => item.id === targetID);
    const previewFile = items.find((item) => item.id === previewID) ?? null;
    const fileAction =
        rawAction === 'rename' || rawAction === 'move' || rawAction === 'trash' || rawAction === 'permanent'
            ? rawAction
            : null;
    const nextAfter = resource?.failed === false ? (resource.data.next_after ?? null) : null;
    const date = new Intl.DateTimeFormat(language, { dateStyle: 'medium' });
    const breadcrumbs = [{ id: null, name: t('workspace.rootFolder') }, ...folders];
    const canWrite = status === 'active' && provider === 's3';
    // The legacy upload action is S3-only. The reviewed dialog adds the chunked
    // proxy path for every provider, but it stays behind its default-off flag;
    // with the flag off this reduces to the existing S3-only behaviour.
    const canUpload = status === 'active' && (provider === 's3' || UPLOAD_DIALOG_ENABLED);
    const showFileMenu = canWrite || (status === 'active' && visible.some((item) => item.kind === 'file'));
    const refresh = useCallback(() => setAttempt((current) => current + 1), []);
    // A verified completion refreshes only the folder it landed in, using the same
    // attempt counter as the rest of Home's item mutations. The token is ignored
    // for other connections and until the user is viewing that destination.
    useEffect(() => {
        if (refreshUpload && refreshUpload.parentId === parent) refresh();
    }, [parent, refresh, refreshUpload]);
    const completeFolderOperation = useCallback(
        (operationID: number) => {
            if (!inlineOperationIDs.current.has(operationID)) refresh();
        },
        [refresh],
    );
    const releaseInlineOperation = useCallback((operationID: number) => {
        inlineOperationIDs.current.delete(operationID);
        setInlineOperationID((current) => (current === operationID ? null : current));
    }, []);

    function trackInlineOperation(id: number) {
        inlineOperationIDs.current.add(id);
        setInlineOperationID(id);
    }

    function updateURL(values: Record<string, string | string[] | null>, replace = false) {
        const updated = new URLSearchParams(search);
        for (const [key, value] of Object.entries(values)) {
            updated.delete(key);
            if (Array.isArray(value)) value.forEach((v) => updated.append(key, v));
            else if (value) updated.set(key, value);
        }
        const url = routeWithQuery(cloudPath(id, parent ?? undefined), updated);
        const options = { url, preserveState: true, preserveScroll: true };
        if (replace) router.replace(options);
        else router.push(options);
    }

    function changeFolder(next: typeof folders) {
        setPreviewID(null);
        const updated = new URLSearchParams();
        if (view === 'grid') updated.set('view', view);
        router.get(routeWithQuery(cloudPath(id, next.at(-1)?.id), updated), {}, { preserveState: true });
    }

    function openAction(next: 'folder' | 'upload') {
        setActionError(false);
        updateURL({ action: next });
    }

    function closeAction() {
        setActionError(false);
        updateURL({ action: null, file: null }, true);
    }

    async function submitAction(event: FormEvent<HTMLFormElement>) {
        event.preventDefault();
        if (!action || saving) return;
        const form = new FormData(event.currentTarget);
        const token = document.cookie.split('; ').find((cookie) => cookie.startsWith('XSRF-TOKEN='));
        setSaving(true);
        setActionError(false);
        try {
            if (!token) throw new Error('Missing CSRF token');
            const headers = new Headers({ 'X-XSRF-TOKEN': decodeURIComponent(token.slice('XSRF-TOKEN='.length)) });
            let body: BodyInit = form;
            if (action === 'folder') {
                headers.set('Content-Type', 'application/json');
                body = JSON.stringify({ name: form.get('name'), parent_id: parent });
            } else if (parent !== null) {
                form.set('parent_id', String(parent));
            }
            await getJSON<{ id: number }>(`/clouds/${id}/items/${action === 'folder' ? 'folders' : 'upload'}`, {
                method: 'POST',
                headers,
                body,
                redirect: 'error',
            });
            updateURL({ action: null, after: null, q: null }, true);
            refresh();
        } catch {
            setActionError(true);
        } finally {
            setSaving(false);
        }
    }

    function fileDate(item: CloudItem) {
        const time = item.remote_modified_at ? new Date(item.remote_modified_at) : null;
        return time && Number.isFinite(time.getTime()) ? date.format(time) : '—';
    }

    function fileSize(item: CloudItem) {
        if (item.size_bytes === null) return '—';
        const units = ['B', 'KB', 'MB', 'GB', 'TB'];
        const i = Math.min(
            units.length - 1,
            Math.max(0, Math.floor(Math.log(Math.max(1, item.size_bytes)) / Math.log(1024))),
        );
        return (
            new Intl.NumberFormat(language, { maximumFractionDigits: 1 }).format(item.size_bytes / 1024 ** i) +
            ' ' +
            units[i]
        );
    }

    function fileMenu(item: CloudItem) {
        const download = status === 'active' ? downloadLink(id, item) : null;
        if (!download && !canWrite) return null;
        return (
            <S3FileMenu
                file={item}
                theme={theme}
                download={download}
                onAction={canWrite ? (action: S3FileAction) => updateURL({ action, file: String(item.id) }) : undefined}
            />
        );
    }

    function itemName(item: CloudItem, stacked = false) {
        const icon = <FileBadge item={item} />;
        const name = <span className="min-w-0 wrap-anywhere font-semibold">{item.name}</span>;
        const style =
            'flex min-w-0 items-center gap-2.5 text-left text-auth-text ' + (stacked ? 'flex-col items-start' : '');
        const linkStyle =
            'pdrive-button pdrive-button--text pdrive-button--start min-w-0 gap-2.5 text-xs text-auth-text whitespace-normal hover:underline' +
            (stacked ? ' flex-col items-start' : '');
        if (item.kind === 'folder')
            return (
                <button type="button" onClick={() => changeFolder([...folders, item])} className={linkStyle}>
                    {icon}
                    {name}
                </button>
            );
        if (status === 'active')
            return (
                <button
                    type="button"
                    onClick={() => setPreviewID(item.id)}
                    aria-label={t('filePreview.open', { name: item.name })}
                    className={linkStyle}
                >
                    {icon}
                    {name}
                </button>
            );
        return (
            <span className={style}>
                {icon}
                {name}
            </span>
        );
    }

    return (
        <section aria-label={t('workspace.browseFiles')} className="flex w-full min-w-0 flex-1 flex-col gap-4">
            <header className="flex flex-wrap items-end justify-between gap-x-4 gap-y-3 pb-2">
                <div className="grid min-w-0 gap-2">
                    <p className="text-[11px] font-bold tracking-widest text-auth-accent uppercase">
                        {providerNames[provider]}
                    </p>
                    <h1 className="text-3xl leading-tight font-bold tracking-tight wrap-anywhere">{name}</h1>
                </div>
                <div className="flex flex-wrap gap-2">
                    <Button
                        variant="secondary"
                        onPress={refresh}
                        isDisabled={!resource}
                        className="pdrive-button pdrive-button--secondary"
                    >
                        <WorkspaceIcon name="refresh" />
                        {t('workspace.refreshFolder')}
                    </Button>
                    {provider === 's3' && (
                        <Button
                            variant="secondary"
                            className="pdrive-button pdrive-button--secondary"
                            onPress={() => updateURL({ action: 'bin', file: null })}
                        >
                            <WorkspaceIcon name="trash" />
                            {t('fileManagement.bin')}
                        </Button>
                    )}
                    {canUpload && (
                        <>
                            {canWrite && (
                                <Button
                                    variant="secondary"
                                    onPress={() => openAction('folder')}
                                    className="pdrive-button pdrive-button--secondary"
                                >
                                    <WorkspaceIcon name="folderPlus" />
                                    {t('workspace.newFolder')}
                                </Button>
                            )}
                            <Button
                                onPress={() => (UPLOAD_DIALOG_ENABLED ? onUpload(parent) : openAction('upload'))}
                                className="pdrive-button pdrive-button--primary"
                            >
                                <WorkspaceIcon name="upload" />
                                {t('workspace.upload')}
                            </Button>
                        </>
                    )}
                </div>
            </header>
            {provider === 's3' && (
                <S3FolderProgress
                    connection={id}
                    revision={attempt}
                    ignoredID={inlineOperationID}
                    onComplete={completeFolderOperation}
                />
            )}
            <Card className={cardClass + ' w-full max-w-none flex-1 gap-0 p-3 sm:p-4'}>
                <header className="flex flex-wrap items-center justify-between gap-3 px-2 py-3 sm:px-4 sm:py-4">
                    <nav aria-label={t('workspace.folderPath')} className="min-w-0">
                        <ol className="flex flex-wrap items-center gap-1 text-xs font-semibold">
                            {breadcrumbs.map((folder, index) => {
                                if (folders.length > 3 && index > 1 && index < folders.length) {
                                    if (index !== 2) return null;
                                    return (
                                        <li className="flex items-center gap-1" key="ancestor-menu">
                                            <WorkspaceIcon name="chevron" className="size-3 shrink-0 text-auth-muted" />
                                            <Dropdown>
                                                <Dropdown.Trigger
                                                    aria-label={t('workspace.hiddenFolders')}
                                                    className="pdrive-button pdrive-button--ghost pdrive-button--icon pdrive-button--compact"
                                                >
                                                    …
                                                </Dropdown.Trigger>
                                                <Dropdown.Popover
                                                    data-theme={theme}
                                                    data-auth-theme={theme}
                                                    className="max-h-[min(24rem,70svh)] max-w-[min(18rem,90vw)] overflow-y-auto rounded-workspace-panel border border-auth-divider bg-auth-surface text-auth-text"
                                                >
                                                    <Dropdown.Menu aria-label={t('workspace.hiddenFolders')}>
                                                        {folders.slice(1, -1).map((ancestor, offset) => (
                                                            <Dropdown.Item
                                                                key={ancestor.id}
                                                                id={ancestor.id}
                                                                textValue={ancestor.name}
                                                                onAction={() =>
                                                                    changeFolder(folders.slice(0, offset + 2))
                                                                }
                                                                className="rounded-workspace-inset wrap-anywhere"
                                                            >
                                                                {ancestor.name}
                                                            </Dropdown.Item>
                                                        ))}
                                                    </Dropdown.Menu>
                                                </Dropdown.Popover>
                                            </Dropdown>
                                        </li>
                                    );
                                }
                                return (
                                    <li
                                        key={folder.id ?? 'root'}
                                        className="flex min-w-0 items-center gap-1 wrap-anywhere"
                                    >
                                        {index > 0 && (
                                            <WorkspaceIcon name="chevron" className="size-3 shrink-0 text-auth-muted" />
                                        )}
                                        {index === folders.length ? (
                                            <span aria-current="location" className="inline-flex items-center gap-1.5">
                                                {index === 0 && (
                                                    <WorkspaceIcon name="home" className="size-4 shrink-0" />
                                                )}
                                                {folder.name}
                                            </span>
                                        ) : (
                                            <Button
                                                type="button"
                                                variant="ghost"
                                                onPress={() => changeFolder(folders.slice(0, index))}
                                                className={textButton}
                                            >
                                                {index === 0 && (
                                                    <WorkspaceIcon name="home" className="size-4 shrink-0" />
                                                )}
                                                {folder.name}
                                            </Button>
                                        )}
                                    </li>
                                );
                            })}
                        </ol>
                    </nav>
                    <div className="flex min-w-0 flex-wrap items-center gap-2">
                        <label className="pdrive-field pdrive-field--compact pdrive-field--block min-w-0 flex-1 sm:min-w-48">
                            <WorkspaceIcon name="search" className="size-4 shrink-0 text-auth-muted" />
                            <input
                                type="search"
                                aria-label={t('workspace.searchPage')}
                                placeholder={t('workspace.searchPage')}
                                value={query}
                                onChange={(event) => updateURL({ q: event.target.value.slice(0, 200) }, true)}
                                className="w-full min-w-0"
                            />
                        </label>
                        <div className="flex h-9 shrink-0 items-center gap-0.5 rounded-auth border border-auth-divider p-0.5">
                            {(['list', 'grid'] as const).map((mode) => (
                                <Button
                                    key={mode}
                                    isIconOnly
                                    variant="ghost"
                                    aria-pressed={view === mode}
                                    aria-label={t(mode === 'list' ? 'workspace.listView' : 'workspace.gridView')}
                                    onPress={() => updateURL({ view: mode === 'grid' ? mode : null })}
                                    className={
                                        'pdrive-button pdrive-button--ghost pdrive-button--icon pdrive-button--compact ' +
                                        (view === mode ? 'bg-auth-bg text-auth-text' : '')
                                    }
                                >
                                    <WorkspaceIcon name={mode === 'list' ? 'list' : 'grid'} />
                                </Button>
                            ))}
                        </div>
                    </div>
                </header>
                {!resource ? (
                    <p role="status" className="px-4 py-6 text-sm text-auth-muted">
                        {t('workspace.loadingItems')}
                    </p>
                ) : resource.failed ? (
                    <LoadError message={t('workspace.itemsError')} onRetry={refresh} />
                ) : !visible.length ? (
                    <p role="status" className="px-4 py-6 text-sm text-auth-muted">
                        {t(filter ? 'workspace.noMatchingPage' : 'workspace.emptyFolder')}
                    </p>
                ) : view === 'list' ? (
                    <div className="overflow-hidden rounded-auth">
                        <table className="w-full table-fixed text-left text-xs" aria-label={t('workspace.browseFiles')}>
                            <thead className="bg-auth-bg text-[10px] tracking-wide text-auth-muted uppercase">
                                <tr>
                                    <th scope="col" className="px-3 py-3 sm:w-3/5">
                                        {t('workspace.fileName')}
                                    </th>
                                    <th scope="col" className="hidden px-3 py-3 sm:table-cell">
                                        {t('workspace.fileModified')}
                                    </th>
                                    <th scope="col" className="hidden px-3 py-3 sm:table-cell">
                                        {t('workspace.fileSize')}
                                    </th>
                                    {showFileMenu && (
                                        <th scope="col" className="w-12">
                                            <span className="sr-only">{t('fileManagement.column')}</span>
                                        </th>
                                    )}
                                </tr>
                            </thead>
                            <tbody>
                                {visible.map((item) => (
                                    <tr key={item.id} className="border-t border-auth-divider hover:bg-auth-bg/60">
                                        <th scope="row" className="px-3 py-2.5">
                                            {itemName(item)}
                                            <span className="ml-11 block text-[10px] font-normal text-auth-muted sm:hidden">
                                                {fileSize(item)} · {fileDate(item)}
                                            </span>
                                        </th>
                                        <td className="hidden px-3 text-auth-muted sm:table-cell">{fileDate(item)}</td>
                                        <td className="hidden px-3 text-auth-muted sm:table-cell">{fileSize(item)}</td>
                                        {showFileMenu && <td className="pr-2">{fileMenu(item)}</td>}
                                    </tr>
                                ))}
                            </tbody>
                        </table>
                    </div>
                ) : (
                    <ul className="grid grid-cols-2 gap-2 border-t border-auth-divider pt-4 md:grid-cols-[repeat(auto-fill,minmax(15rem,1fr))] lg:gap-3">
                        {visible.map((item) => (
                            <li
                                key={item.id}
                                className="grid min-w-0 content-start gap-2 rounded-auth border border-auth-divider p-3 text-xs sm:p-4"
                            >
                                <div className="flex min-w-0 items-start justify-between gap-1">
                                    {itemName(item, true)}
                                    {fileMenu(item)}
                                </div>
                                <p className="text-[10px] text-auth-muted">
                                    {fileSize(item)} · {fileDate(item)}
                                </p>
                            </li>
                        ))}
                    </ul>
                )}
                {(cursors.length > 1 || nextAfter !== null) && (
                    <div className="flex justify-between gap-3 px-2 pt-3">
                        <Button
                            variant="ghost"
                            isDisabled={cursors.length === 1}
                            onPress={() => updateURL({ after: params.getAll('after').slice(0, -1) })}
                            className={textButton}
                        >
                            {t('workspace.previousPage')}
                        </Button>
                        <Button
                            variant="ghost"
                            isDisabled={nextAfter === null}
                            onPress={() =>
                                nextAfter !== null &&
                                updateURL({ after: [...params.getAll('after'), String(nextAfter)] })
                            }
                            className={textButton}
                        >
                            {t('workspace.nextPage')}
                        </Button>
                    </div>
                )}
            </Card>
            {canWrite && selectedFile && fileAction && (
                <S3FileDialog
                    key={selectedFile.id + ':' + fileAction}
                    file={selectedFile}
                    action={fileAction}
                    connection={id}
                    theme={theme}
                    onOperation={trackInlineOperation}
                    onRelease={releaseInlineOperation}
                    close={closeAction}
                    done={() => {
                        closeAction();
                        refresh();
                    }}
                />
            )}
            {provider === 's3' && rawAction === 'bin' && (
                <S3TrashDialog
                    connection={id}
                    theme={theme}
                    close={closeAction}
                    restored={refresh}
                    canRestore={canWrite}
                />
            )}
            {previewFile && status === 'active' && (
                <FilePreviewDialog connection={id} file={previewFile} theme={theme} close={() => setPreviewID(null)} />
            )}
            <Modal
                isOpen={action !== null}
                onOpenChange={(open) => {
                    if (!open && !saving) closeAction();
                }}
            >
                <Modal.Backdrop isDismissable={!saving} isKeyboardDismissDisabled={saving}>
                    <Modal.Container size="sm" placement="center">
                        <Modal.Dialog
                            data-theme={theme}
                            data-auth-theme={theme}
                            className="rounded-workspace-panel bg-auth-surface text-auth-text"
                        >
                            <Modal.Header>
                                <Modal.Heading>
                                    {t(action === 'folder' ? 'workspace.newFolder' : 'workspace.upload')}
                                </Modal.Heading>
                            </Modal.Header>
                            <Form onSubmit={submitAction} className="w-full">
                                <Modal.Body className="w-full">
                                    {action === 'folder' ? (
                                        <TextField name="name" isRequired>
                                            <Label>{t('workspace.folderName')}</Label>
                                            <Input maxLength={255} className="pdrive-input" />
                                        </TextField>
                                    ) : (
                                        <label className="grid gap-2 text-sm">
                                            {t('workspace.chooseFile')}
                                            <input type="file" name="file" required />
                                        </label>
                                    )}
                                    {actionError && (
                                        <p role="alert" className="text-sm text-danger">
                                            {t('workspace.fileActionError')}
                                        </p>
                                    )}
                                </Modal.Body>
                                <Modal.Footer className="w-full">
                                    <Button
                                        type="button"
                                        variant="secondary"
                                        onPress={() => closeAction()}
                                        isDisabled={saving}
                                        className="pdrive-button pdrive-button--secondary"
                                    >
                                        {t('profile.cancel')}
                                    </Button>
                                    <PendingButton
                                        type="submit"
                                        isPending={saving}
                                        className="pdrive-button pdrive-button--primary"
                                    >
                                        {t(action === 'folder' ? 'workspace.newFolder' : 'workspace.upload')}
                                    </PendingButton>
                                </Modal.Footer>
                            </Form>
                        </Modal.Dialog>
                    </Modal.Container>
                </Modal.Backdrop>
            </Modal>
        </section>
    );
}

function FileBadge({ item }: { item: CloudItem }) {
    const icon = fileIconName(item.name, item.kind);
    const style =
        icon === 'folder'
            ? 'bg-amber-500/15 text-amber-700 dark:text-amber-300'
            : icon === 'pdf'
              ? 'bg-orange-500/15 text-orange-700 dark:text-orange-300'
              : icon === 'image'
                ? 'bg-violet-500/15 text-violet-700 dark:text-violet-300'
                : 'bg-blue-500/15 text-blue-700 dark:text-blue-300';
    return (
        <span className={'grid size-9 shrink-0 place-items-center rounded-auth ' + style}>
            <WorkspaceIcon name={icon} />
        </span>
    );
}

function StateCard({ message }: { message: string }) {
    return (
        <Card className={cardClass + ' p-5 text-sm'}>
            <p role="status" className="text-auth-muted">
                {message}
            </p>
        </Card>
    );
}

function LoadError({ message, onRetry }: { message: string; onRetry: () => void }) {
    const { t } = useAppLanguage();
    return (
        <Card className={cardClass + ' flex-row flex-wrap items-center justify-between gap-2 p-4 text-sm'}>
            <p role="alert">{message}</p>
            <Button type="button" variant="ghost" onPress={onRetry} className={textButton}>
                {t('workspace.retry')}
            </Button>
        </Card>
    );
}
