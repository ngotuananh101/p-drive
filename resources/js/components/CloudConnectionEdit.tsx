import { Button, FieldError, Form, Input, Label, Modal, Switch, TextField } from '@heroui/react';
import { useCallback, useEffect, useRef, useState, type FormEvent, type ReactNode } from 'react';
import { useTranslation } from 'react-i18next';
import { CloudConnectionCorsPanel } from './CloudConnectionCORS';
import { PendingButton } from './PendingButton';
import { WorkspaceIcon, type CloudConnection, type CloudProvider } from './workspace';

export type CloudEditS3 = {
    endpoint: string;
    bucket: string;
    region: string;
    access_key_id: string;
    temporary_credentials: boolean;
    direct_download: boolean;
    // Optional for payloads produced before the direct-upload setting shipped.
    direct_upload?: boolean;
};

export type CloudEditDetails = {
    id: number;
    display_name: string;
    provider: CloudProvider;
    revision: string;
    detail_status?: 'unreadable' | 'unavailable';
    // Top-level and provider-agnostic; optional for older API payloads.
    max_upload_bytes?: number;
    s3?: CloudEditS3;
};

export type CloudEditResponse = { connection: CloudEditDetails };

export type CloudUpdateRequest = {
    name: string;
    revision: string;
    access_key?: string;
    secret_key?: string;
    direct_download?: boolean;
    direct_upload?: boolean;
    max_upload_bytes?: number;
};

export type CloudEditField = 'name' | 'revision' | 'access_key' | 'secret_key' | 'max_upload_bytes' | 'direct_upload';

export type CloudEditErrorCode =
    | 'invalid'
    | 'conflict'
    | 'inactive'
    | 'unreadable'
    | 'unavailable'
    | 'credentials'
    | 'uploads_pending'
    | 'session'
    | 'notFound'
    | 'request';

export class CloudEditRequestError extends Error {
    readonly code: CloudEditErrorCode;
    readonly field: CloudEditField | null;

    constructor(code: CloudEditErrorCode, field: CloudEditField | null = null) {
        super(code);
        this.name = 'CloudEditRequestError';
        this.code = code;
        this.field = field;
    }
}

export type CloudEditSession = {
    details: CloudEditDetails | null;
    name: string;
    accessKey: string;
    secretKey: string;
    directDownload: boolean;
    maxUploadBytes: string;
    directUpload: boolean;
    fieldError: CloudEditField | null;
    formError: CloudEditErrorCode | null;
    rotationBlocked: 'inactive' | 'unreadable' | 'unavailable' | null;
};

export type CloudEditLoadState =
    | { status: 'loading' }
    | { status: 'ready' }
    | { status: 'failed'; error: 'request' | 'session' | 'notFound' | 'conflict' };

export type CloudEditRotationState = 'available' | 'temporary' | 'inactive' | 'unreadable' | 'unavailable' | 'none';

const providers: CloudProvider[] = ['google', 'onedrive', 'dropbox', 's3'];
// cloudstorage.MaxUploadObjectBytes: the provider object ceiling and the
// upper bound the edit API accepts for a connection's max_upload_bytes.
export const MAX_UPLOAD_BYTES = 5_497_558_138_880;
const fieldClass = 'min-w-0 gap-1.5';
const noticeClass = 'text-xs text-auth-muted';
const errorClass = 'text-xs text-danger';

function isRecord(value: unknown): value is Record<string, unknown> {
    return typeof value === 'object' && value !== null && !Array.isArray(value);
}

function isProvider(value: unknown): value is CloudProvider {
    return typeof value === 'string' && providers.includes(value as CloudProvider);
}

function isCloudEditField(value: unknown): value is CloudEditField {
    return (
        value === 'name' ||
        value === 'revision' ||
        value === 'access_key' ||
        value === 'secret_key' ||
        value === 'max_upload_bytes' ||
        value === 'direct_upload'
    );
}

function isUploadLimit(value: unknown): value is number {
    return typeof value === 'number' && Number.isSafeInteger(value) && value >= 0 && value <= MAX_UPLOAD_BYTES;
}

// The draft input is a string so the form can reject fractions, exponents and
// signs before the PATCH serializer turns the value into a JSON integer.
export function parseUploadLimit(value: string): number | null {
    const trimmed = value.trim();
    if (!/^\d+$/.test(trimmed)) return null;
    const parsed = Number(trimmed);
    return isUploadLimit(parsed) ? parsed : null;
}

// S3 settings edits need readable credentials. If the payload reports an
// unreadable/unavailable detail state, or the session has just learned that the
// credentials cannot be read, the upload preferences must not be submitted.
export function cloudEditUploadSettingsBlocked(
    details: Pick<CloudEditDetails, 'provider' | 'detail_status' | 's3'> | null,
    rotationBlocked: CloudEditSession['rotationBlocked'] = null,
): boolean {
    if (!details || details.provider !== 's3') return false;
    if (!details.s3 || details.detail_status === 'unreadable' || details.detail_status === 'unavailable') {
        return true;
    }
    return rotationBlocked === 'unreadable' || rotationBlocked === 'unavailable';
}

export function parseCloudEditDetails(value: unknown): CloudEditDetails | null {
    if (!isRecord(value)) return null;
    const { id, display_name, provider, revision, detail_status, max_upload_bytes, s3 } = value;
    if (typeof id !== 'number' || !Number.isSafeInteger(id) || id < 1) return null;
    if (typeof display_name !== 'string' || !display_name.trim()) return null;
    if (!isProvider(provider)) return null;
    if (typeof revision !== 'string' || !revision.trim()) return null;
    if (max_upload_bytes !== undefined && !isUploadLimit(max_upload_bytes)) return null;

    const details: CloudEditDetails = { id, display_name, provider, revision };
    if (max_upload_bytes !== undefined) details.max_upload_bytes = max_upload_bytes;
    if (detail_status !== undefined) {
        if (provider !== 's3') return details;
        if (detail_status !== 'unreadable' && detail_status !== 'unavailable') return null;
        return { ...details, detail_status };
    }
    if (provider !== 's3') return details;
    if (!isRecord(s3)) return null;

    const { endpoint, bucket, region, access_key_id, temporary_credentials, direct_download, direct_upload } = s3;
    if (
        typeof endpoint !== 'string' ||
        typeof bucket !== 'string' ||
        typeof region !== 'string' ||
        typeof access_key_id !== 'string' ||
        typeof temporary_credentials !== 'boolean' ||
        (direct_download !== undefined && typeof direct_download !== 'boolean') ||
        (direct_upload !== undefined && typeof direct_upload !== 'boolean')
    ) {
        return null;
    }

    const parsedS3: CloudEditS3 = {
        endpoint,
        bucket,
        region,
        access_key_id,
        temporary_credentials,
        direct_download: direct_download ?? false,
    };
    if (direct_upload !== undefined) parsedS3.direct_upload = direct_upload;
    return { ...details, s3: parsedS3 };
}

export function parseCloudConnectionSummary(value: unknown): CloudConnection | null {
    if (!isRecord(value)) return null;
    const { id, provider, display_name, status } = value;
    if (typeof id !== 'number' || !Number.isSafeInteger(id) || id < 1) return null;
    if (!isProvider(provider)) return null;
    if (typeof display_name !== 'string' || !display_name.trim()) return null;
    if (typeof status !== 'string' || !status.trim()) return null;

    return { id, provider, display_name, status };
}

function loadFailureCode(status: number): 'session' | 'notFound' | 'request' {
    if (status === 401 || status === 419) return 'session';
    if (status === 404) return 'notFound';
    return 'request';
}

async function readJson(response: Response): Promise<unknown> {
    try {
        return await response.json();
    } catch {
        return null;
    }
}

export async function loadCloudEditDetails(
    connectionId: number,
    signal: AbortSignal,
    fetchImpl: typeof fetch = fetch,
): Promise<CloudEditDetails> {
    let response: Response;
    try {
        response = await fetchImpl(`/clouds/${connectionId}/edit`, {
            credentials: 'same-origin',
            redirect: 'error',
            headers: { Accept: 'application/json' },
            signal,
        });
    } catch (error) {
        if (signal.aborted) throw error;
        throw new CloudEditRequestError('request');
    }

    const body = await readJson(response);
    if (!response.ok) throw new CloudEditRequestError(loadFailureCode(response.status));
    const details = isRecord(body) ? parseCloudEditDetails(body.connection) : null;
    if (!details) throw new CloudEditRequestError('request');
    return details;
}

function updateFailure(status: number, body: unknown): CloudEditRequestError {
    const payload = isRecord(body) ? body : {};
    if (status === 401 || status === 419) return new CloudEditRequestError('session');
    if (status === 404) return new CloudEditRequestError('notFound');
    if (status === 409) {
        const code = payload.code;
        if (code === 'uploads_pending') return new CloudEditRequestError('uploads_pending');
        if (code === 'inactive' || code === 'unreadable' || code === 'unavailable') {
            return new CloudEditRequestError(code);
        }
        return new CloudEditRequestError('conflict');
    }
    if (status === 422) {
        const field = payload.field;
        if (field === 'credentials') return new CloudEditRequestError('credentials');
        if (field === 'revision') return new CloudEditRequestError('conflict');
        if (isCloudEditField(field)) return new CloudEditRequestError('invalid', field);
        return new CloudEditRequestError('invalid');
    }
    if (status === 400 || status === 415) return new CloudEditRequestError('invalid');
    if (status === 503 && payload.code === 'unavailable') return new CloudEditRequestError('unavailable');
    return new CloudEditRequestError('request');
}

export async function updateCloudConnection(
    connectionId: number,
    request: CloudUpdateRequest,
    xsrfToken: string,
    fetchImpl: typeof fetch = fetch,
): Promise<CloudConnection> {
    if (!xsrfToken.trim()) throw new CloudEditRequestError('session');

    let response: Response;
    try {
        response = await fetchImpl(`/clouds/${connectionId}`, {
            method: 'PATCH',
            credentials: 'same-origin',
            redirect: 'error',
            headers: {
                Accept: 'application/json',
                'Content-Type': 'application/json',
                'X-XSRF-TOKEN': xsrfToken,
            },
            body: JSON.stringify(request),
        });
    } catch {
        throw new CloudEditRequestError('request');
    }

    const body = await readJson(response);
    if (!response.ok) throw updateFailure(response.status, body);
    const summary = parseCloudConnectionSummary(body);
    if (!summary) throw new CloudEditRequestError('request');
    return summary;
}

export function replacementCredentialError(accessKey: string, secretKey: string): 'access_key' | 'secret_key' | null {
    const hasAccessKey = accessKey.trim() !== '';
    const hasSecretKey = secretKey.trim() !== '';
    if (hasAccessKey === hasSecretKey) return null;
    return hasAccessKey ? 'secret_key' : 'access_key';
}

export function buildCloudUpdateRequest(
    details: CloudEditDetails,
    name: string,
    accessKey: string,
    secretKey: string,
    directDownload: boolean = details.s3?.direct_download ?? false,
    maxUploadBytes: number = details.max_upload_bytes ?? 0,
    directUpload: boolean = details.s3?.direct_upload ?? false,
    uploadSettingsBlocked: boolean = false,
): CloudUpdateRequest {
    const request: CloudUpdateRequest = { name: name.trim(), revision: details.revision };
    const trimmedAccessKey = accessKey.trim();
    if (trimmedAccessKey && secretKey.trim()) {
        request.access_key = trimmedAccessKey;
        request.secret_key = secretKey;
    }
    const settingsBlocked = uploadSettingsBlocked || cloudEditUploadSettingsBlocked(details);
    // All three S3 settings are rejected while details/credentials are
    // unreadable or encryption is unavailable.
    if (!settingsBlocked && details.s3 && directDownload !== details.s3.direct_download) {
        request.direct_download = directDownload;
    }
    // max_upload_bytes is top-level and provider-agnostic; direct_upload is an
    // S3-only setting nested in the read payload but top-level on the PATCH.
    if (!settingsBlocked && maxUploadBytes !== (details.max_upload_bytes ?? 0)) {
        request.max_upload_bytes = maxUploadBytes;
    }
    if (!settingsBlocked && details.s3 && directUpload !== (details.s3.direct_upload ?? false)) {
        request.direct_upload = directUpload;
    }
    return request;
}

export function cloudEditRotationState(
    connection: Pick<CloudConnection, 'status'>,
    details: CloudEditDetails | null,
    blocked: CloudEditSession['rotationBlocked'],
): CloudEditRotationState {
    if (!details?.s3) return 'none';
    if (details.s3.temporary_credentials) return 'temporary';
    if (blocked) return blocked;
    if (connection.status !== 'active') return 'inactive';
    return 'available';
}

export function applyCloudConnectionSummary(clouds: CloudConnection[], summary: CloudConnection): CloudConnection[] {
    const index = clouds.findIndex((cloud) => cloud.id === summary.id);
    if (index === -1) return clouds;
    const next = clouds.slice();
    next[index] = { ...clouds[index], ...summary, id: clouds[index].id };
    return next;
}

export function initialCloudEditSession(): CloudEditSession {
    return {
        details: null,
        name: '',
        accessKey: '',
        secretKey: '',
        directDownload: false,
        maxUploadBytes: '0',
        directUpload: false,
        fieldError: null,
        formError: null,
        rotationBlocked: null,
    };
}

export function loadedCloudEditSession(details: CloudEditDetails): CloudEditSession {
    return {
        details,
        name: details.display_name,
        accessKey: '',
        secretKey: '',
        directDownload: details.s3?.direct_download ?? false,
        maxUploadBytes: String(details.max_upload_bytes ?? 0),
        directUpload: details.s3?.direct_upload ?? false,
        fieldError: null,
        formError: null,
        rotationBlocked: null,
    };
}

export function resetBlockedUploadSettings(session: CloudEditSession, resetDirectDownload = false): CloudEditSession {
    return {
        ...session,
        directDownload: resetDirectDownload ? (session.details?.s3?.direct_download ?? false) : session.directDownload,
        maxUploadBytes: String(session.details?.max_upload_bytes ?? 0),
        directUpload: session.details?.s3?.direct_upload ?? false,
    };
}

export class CloudEditLoader {
    private controller: AbortController | null = null;
    private generation = 0;

    load(connectionId: number, fetchImpl: typeof fetch = fetch): Promise<CloudEditDetails | null> {
        this.close();
        const generation = ++this.generation;
        const controller = new AbortController();
        this.controller = controller;

        return loadCloudEditDetails(connectionId, controller.signal, fetchImpl)
            .then(
                (details) => (generation === this.generation && !controller.signal.aborted ? details : null),
                (error: unknown) => {
                    if (generation !== this.generation || controller.signal.aborted) return null;
                    throw error;
                },
            )
            .finally(() => {
                if (this.controller === controller) this.controller = null;
            });
    }

    close() {
        this.generation += 1;
        this.controller?.abort();
        this.controller = null;
    }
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

function loadFailure(error: unknown): 'request' | 'session' | 'notFound' | 'conflict' {
    if (error instanceof CloudEditRequestError && error.code === 'notFound') return 'notFound';
    if (error instanceof CloudEditRequestError && error.code === 'session') return 'session';
    if (error instanceof CloudEditRequestError && error.code === 'conflict') return 'conflict';
    return 'request';
}

const loadMessages = {
    request: 'cloudEdit.loadError',
    session: 'cloudEdit.sessionExpired',
    notFound: 'cloudEdit.notFound',
    conflict: 'cloudEdit.conflict',
} as const;

const formMessages = {
    invalid: 'cloudEdit.invalid',
    conflict: 'cloudEdit.conflict',
    inactive: 'cloudEdit.inactive',
    unreadable: 'cloudEdit.credentialsUnreadable',
    unavailable: 'cloudEdit.credentialsUnavailable',
    credentials: 'cloudEdit.credentialsInvalid',
    uploads_pending: 'cloudEdit.uploadsPending',
    session: 'cloudEdit.sessionExpired',
    notFound: 'cloudEdit.notFound',
    request: 'cloudEdit.requestFailed',
} as const;

const rotationMessages = {
    temporary: 'cloudEdit.temporaryCredentials',
    inactive: 'cloudEdit.inactive',
    unreadable: 'cloudEdit.credentialsUnreadable',
    unavailable: 'cloudEdit.credentialsUnavailable',
} as const;

const rotationMessagesWithSettings = {
    temporary: 'cloudEdit.temporaryCredentialsSettings',
    inactive: 'cloudEdit.inactiveSettings',
    unreadable: 'cloudEdit.credentialsUnreadableSettings',
    unavailable: 'cloudEdit.credentialsUnavailableSettings',
} as const;

// Temporary credentials normally keep the settings editable, but unreadable or
// unavailable details lock them; the blocked copy wins over the temporary
// capability promise.
type UploadSettingsBlockedStatus = 'unreadable' | 'unavailable';

function loadMessage(error: 'request' | 'session' | 'notFound' | 'conflict') {
    return loadMessages[error];
}

function formMessage(error: CloudEditErrorCode) {
    return formMessages[error];
}

function rotationMessage(
    rotation: Exclude<CloudEditRotationState, 'available' | 'none'>,
    uploadSettingsEnabled: boolean,
    blockedSettingsStatus: UploadSettingsBlockedStatus | null,
) {
    if (!uploadSettingsEnabled) return rotationMessages[rotation];
    if (rotation === 'temporary' && blockedSettingsStatus) {
        return rotationMessagesWithSettings[blockedSettingsStatus];
    }
    return rotationMessagesWithSettings[rotation];
}

function detailsStatusMessage(status: 'unreadable' | 'unavailable') {
    return status === 'unreadable' ? 'cloudEdit.detailsUnreadable' : 'cloudEdit.detailsUnavailable';
}

// This key is only the upload-settings failure explanation. Rotation failures
// keep their own credential/direct-download copy and render separately.
export function uploadSettingsBlockedMessage(
    details: CloudEditDetails | null,
    rotationBlocked: CloudEditSession['rotationBlocked'],
    uploadSettingsEnabled: boolean,
): 'cloudEdit.uploadSettingsUnreadable' | 'cloudEdit.uploadSettingsUnavailable' | null {
    if (!uploadSettingsEnabled) return null;
    const status = uploadSettingsBlockedStatus(details, rotationBlocked);
    if (!status) return null;
    return status === 'unreadable' ? 'cloudEdit.uploadSettingsUnreadable' : 'cloudEdit.uploadSettingsUnavailable';
}

function uploadSettingsBlockedStatus(
    details: CloudEditDetails | null,
    rotationBlocked: CloudEditSession['rotationBlocked'],
): UploadSettingsBlockedStatus | null {
    if (!cloudEditUploadSettingsBlocked(details, rotationBlocked)) return null;
    if (details?.detail_status === 'unreadable' || details?.detail_status === 'unavailable') {
        return details.detail_status;
    }
    return rotationBlocked === 'unreadable' || rotationBlocked === 'unavailable' ? rotationBlocked : null;
}

export function CloudEditForm({
    connection,
    session,
    loadState,
    pending,
    corsApplyPending = false,
    uploadSettingsEnabled = false,
    renderCorsControls,
    onNameChange,
    onAccessKeyChange,
    onSecretKeyChange,
    onDirectDownloadChange,
    onMaxUploadBytesChange,
    onDirectUploadChange,
    onSubmit,
    onClose,
    onReload,
}: {
    connection: CloudConnection;
    session: CloudEditSession;
    loadState: CloudEditLoadState;
    pending: boolean;
    corsApplyPending?: boolean;
    uploadSettingsEnabled?: boolean;
    renderCorsControls?: () => ReactNode;
    onNameChange: (value: string) => void;
    onAccessKeyChange: (value: string) => void;
    onSecretKeyChange: (value: string) => void;
    onDirectDownloadChange: (value: boolean) => void;
    onMaxUploadBytesChange?: (value: string) => void;
    onDirectUploadChange?: (value: boolean) => void;
    onSubmit: (event: FormEvent<HTMLFormElement>) => void;
    onClose: () => void;
    onReload: () => void;
}) {
    const { t } = useTranslation();
    const details = session.details;
    const ready = loadState.status === 'ready' && details !== null;
    const rotation = cloudEditRotationState(connection, details, session.rotationBlocked);
    const s3 = details?.s3;
    // A CORS apply changes the same bucket configuration, so the connection form
    // stays locked until the apply settles; previewing never blocks saving.
    const locked = pending || corsApplyPending;
    const blockedSettingsStatus = uploadSettingsBlockedStatus(details, session.rotationBlocked);
    const settingsBlocked = uploadSettingsEnabled && blockedSettingsStatus !== null;
    const settingsLocked = locked || settingsBlocked;
    const blockedSettingsMessage = uploadSettingsBlockedMessage(
        details,
        session.rotationBlocked,
        uploadSettingsEnabled,
    );

    return (
        <Form onSubmit={onSubmit} autoComplete="off" className="grid w-full gap-0" aria-busy={locked}>
            <div className="grid gap-4 px-4 py-5 sm:px-6">
                {loadState.status === 'loading' && (
                    <p role="status" className={noticeClass}>
                        {t('cloudEdit.loading')}
                    </p>
                )}
                {loadState.status === 'failed' && (
                    <div className="grid gap-3">
                        <p role="alert" className={errorClass}>
                            {t(loadMessage(loadState.error))}
                        </p>
                        <div>
                            <Button
                                type="button"
                                variant="secondary"
                                onPress={onReload}
                                className="pdrive-button pdrive-button--secondary"
                            >
                                {t('cloudEdit.reload')}
                            </Button>
                        </div>
                    </div>
                )}
                {loadState.status === 'ready' && details === null && (
                    <div className="grid gap-3">
                        <p role="alert" className={errorClass}>
                            {t('cloudEdit.loadError')}
                        </p>
                        <div>
                            <Button
                                type="button"
                                variant="secondary"
                                onPress={onReload}
                                className="pdrive-button pdrive-button--secondary"
                            >
                                {t('cloudEdit.reload')}
                            </Button>
                        </div>
                    </div>
                )}
                {ready && (
                    <>
                        <TextField
                            name="name"
                            value={session.name}
                            onChange={onNameChange}
                            isRequired
                            isReadOnly={locked}
                            isInvalid={session.fieldError === 'name'}
                            className={fieldClass}
                        >
                            <Label className="text-xs font-bold">{t('cloudEdit.name')}</Label>
                            <Input id="cloud-edit-name" autoComplete="off" maxLength={100} className="pdrive-input" />
                            {session.fieldError === 'name' && (
                                <FieldError className={errorClass}>{t('cloudEdit.nameInvalid')}</FieldError>
                            )}
                        </TextField>

                        {uploadSettingsEnabled && (
                            <TextField
                                name="max_upload_bytes"
                                value={session.maxUploadBytes}
                                onChange={(value) => onMaxUploadBytesChange?.(value)}
                                isDisabled={settingsLocked}
                                isInvalid={session.fieldError === 'max_upload_bytes'}
                                className={fieldClass}
                            >
                                <Label className="text-xs font-bold">{t('cloudEdit.maxUploadBytes')}</Label>
                                <Input
                                    id="cloud-edit-max-upload-bytes"
                                    inputMode="numeric"
                                    autoComplete="off"
                                    aria-describedby="cloud-edit-max-upload-bytes-hint"
                                    className="pdrive-input"
                                />
                                <p id="cloud-edit-max-upload-bytes-hint" className={noticeClass}>
                                    {t('cloudEdit.maxUploadBytesHint')}
                                </p>
                                {session.fieldError === 'max_upload_bytes' && (
                                    <FieldError className={errorClass}>
                                        {t('cloudEdit.maxUploadBytesInvalid')}
                                    </FieldError>
                                )}
                            </TextField>
                        )}

                        {s3 && (
                            <>
                                <div className="grid gap-2 rounded-auth border border-auth-divider p-3 text-xs">
                                    <p className="font-bold">{t('cloudEdit.location')}</p>
                                    <dl className="grid gap-1.5">
                                        {(
                                            [
                                                ['endpoint', t('cloudEdit.endpoint'), s3.endpoint],
                                                ['bucket', t('cloudEdit.bucket'), s3.bucket],
                                                ['region', t('cloudEdit.region'), s3.region],
                                            ] as const
                                        ).map(([key, label, value]) => (
                                            <div key={key} className="grid grid-cols-[5.5rem_minmax(0,1fr)] gap-2">
                                                <dt className="text-auth-muted">{label}</dt>
                                                <dd className="wrap-anywhere">{value || '—'}</dd>
                                            </div>
                                        ))}
                                    </dl>
                                </div>

                                <div className="grid gap-2 rounded-auth border border-auth-divider p-3 text-xs">
                                    <Switch
                                        id="cloud-edit-direct-download"
                                        isSelected={session.directDownload}
                                        onChange={onDirectDownloadChange}
                                        isDisabled={settingsLocked}
                                        aria-describedby="cloud-edit-direct-download-hint"
                                        className="w-full"
                                    >
                                        <Switch.Content className="flex w-full items-center justify-between gap-3">
                                            <Label className="text-xs font-bold">{t('cloudEdit.directDownload')}</Label>
                                            <Switch.Control>
                                                <Switch.Thumb />
                                            </Switch.Control>
                                        </Switch.Content>
                                    </Switch>
                                    <p id="cloud-edit-direct-download-hint" className={noticeClass}>
                                        {t('cloudEdit.directDownloadHint')}
                                    </p>
                                </div>

                                {uploadSettingsEnabled && (
                                    <div className="grid gap-2 rounded-auth border border-auth-divider p-3 text-xs">
                                        <Switch
                                            id="cloud-edit-direct-upload"
                                            isSelected={session.directUpload}
                                            onChange={(value) => onDirectUploadChange?.(value)}
                                            isDisabled={settingsLocked}
                                            aria-describedby="cloud-edit-direct-upload-hint"
                                            className="w-full"
                                        >
                                            <Switch.Content className="flex w-full items-center justify-between gap-3">
                                                <Label className="text-xs font-bold">
                                                    {t('cloudEdit.directUpload')}
                                                </Label>
                                                <Switch.Control>
                                                    <Switch.Thumb />
                                                </Switch.Control>
                                            </Switch.Content>
                                        </Switch>
                                        <p id="cloud-edit-direct-upload-hint" className={noticeClass}>
                                            {t('cloudEdit.directUploadHint')}
                                        </p>
                                        {session.fieldError === 'direct_upload' && (
                                            <p role="alert" className={errorClass}>
                                                {t('cloudEdit.directUploadInvalid')}
                                            </p>
                                        )}
                                    </div>
                                )}

                                {renderCorsControls && connection.status === 'active' && renderCorsControls()}

                                <TextField value={s3.access_key_id} isReadOnly className={fieldClass}>
                                    <Label className="text-xs font-bold">{t('cloudEdit.currentAccessKey')}</Label>
                                    <Input
                                        id="cloud-edit-current-access-key"
                                        readOnly
                                        autoComplete="off"
                                        className="pdrive-input"
                                    />
                                </TextField>

                                {rotation === 'available' ? (
                                    <div className="grid gap-3">
                                        <div className="grid gap-1">
                                            <p className="text-xs font-bold">{t('cloudEdit.replacement')}</p>
                                            <p className={noticeClass}>{t('cloudEdit.replacementHint')}</p>
                                        </div>
                                        <div className="grid gap-3 sm:grid-cols-2">
                                            <TextField
                                                name="access_key"
                                                value={session.accessKey}
                                                onChange={onAccessKeyChange}
                                                isReadOnly={locked}
                                                isInvalid={session.fieldError === 'access_key'}
                                                className={fieldClass}
                                            >
                                                <Label className="text-xs font-bold">
                                                    {t('cloudEdit.newAccessKey')}
                                                </Label>
                                                <Input
                                                    id="cloud-edit-access-key"
                                                    autoComplete="off"
                                                    className="pdrive-input"
                                                />
                                                {session.fieldError === 'access_key' && (
                                                    <FieldError className={errorClass}>
                                                        {t('cloudEdit.accessKeyRequired')}
                                                    </FieldError>
                                                )}
                                            </TextField>
                                            <TextField
                                                name="secret_key"
                                                value={session.secretKey}
                                                onChange={onSecretKeyChange}
                                                isReadOnly={locked}
                                                isInvalid={session.fieldError === 'secret_key'}
                                                className={fieldClass}
                                            >
                                                <Label className="text-xs font-bold">
                                                    {t('cloudEdit.newSecretKey')}
                                                </Label>
                                                <Input
                                                    id="cloud-edit-secret-key"
                                                    type="password"
                                                    autoComplete="off"
                                                    className="pdrive-input"
                                                />
                                                {session.fieldError === 'secret_key' && (
                                                    <FieldError className={errorClass}>
                                                        {t('cloudEdit.secretKeyRequired')}
                                                    </FieldError>
                                                )}
                                            </TextField>
                                        </div>
                                    </div>
                                ) : (
                                    rotation !== 'none' && (
                                        <p role="alert" className={errorClass}>
                                            {t(rotationMessage(rotation, uploadSettingsEnabled, blockedSettingsStatus))}
                                        </p>
                                    )
                                )}
                            </>
                        )}

                        {!s3 && details.detail_status && !uploadSettingsEnabled && (
                            <p role="alert" className={errorClass}>
                                {t(detailsStatusMessage(details.detail_status))}
                            </p>
                        )}

                        {blockedSettingsMessage && (
                            <p role="alert" className={errorClass}>
                                {t(blockedSettingsMessage)}
                            </p>
                        )}

                        {!s3 && !details.detail_status && details.provider !== 's3' && (
                            <p className={noticeClass}>
                                {t(uploadSettingsEnabled ? 'cloudEdit.oauthNoteSettings' : 'cloudEdit.oauthNote')}
                            </p>
                        )}

                        {session.formError && (
                            <p role="alert" className={errorClass}>
                                {t(formMessage(session.formError))}
                            </p>
                        )}
                    </>
                )}
            </div>
            <div className="flex flex-wrap justify-end gap-2 border-t border-auth-divider px-4 py-4 sm:px-6">
                <Button
                    type="button"
                    variant="secondary"
                    isDisabled={locked}
                    onPress={onClose}
                    className="pdrive-button pdrive-button--secondary"
                >
                    {t('cloudEdit.cancel')}
                </Button>
                {ready && (
                    <PendingButton
                        type="submit"
                        isPending={pending}
                        isDisabled={locked || !details.revision}
                        className="pdrive-button pdrive-button--primary"
                    >
                        {t(pending ? 'cloudEdit.saving' : 'cloudEdit.save')}
                    </PendingButton>
                )}
            </div>
        </Form>
    );
}

export function CloudConnectionEditDialog({
    connection,
    open,
    theme,
    uploadSettingsEnabled = false,
    onClose,
    onUpdated,
}: {
    connection: CloudConnection;
    open: boolean;
    theme: 'light' | 'dark';
    uploadSettingsEnabled?: boolean;
    onClose: () => void;
    onUpdated: (connection: CloudConnection) => void;
}) {
    const { t } = useTranslation();
    const loader = useRef<CloudEditLoader | null>(null);
    if (loader.current === null) loader.current = new CloudEditLoader();
    const submitting = useRef(false);
    const [session, setSession] = useState<CloudEditSession>(initialCloudEditSession);
    const [loadState, setLoadState] = useState<CloudEditLoadState>({ status: 'loading' });
    const [pending, setPending] = useState(false);
    const [corsApplyPending, setCorsApplyPending] = useState(false);
    const [reloadKey, setReloadKey] = useState(0);
    const locked = pending || corsApplyPending;
    const handleCorsApplyPending = useCallback((busy: boolean) => setCorsApplyPending(busy), []);

    useEffect(() => {
        const current = loader.current;
        if (!current) return;
        if (!open) {
            current.close();
            setSession(initialCloudEditSession());
            setLoadState({ status: 'loading' });
            setPending(false);
            setCorsApplyPending(false);
            submitting.current = false;
            return;
        }

        let active = true;
        setSession(initialCloudEditSession());
        setLoadState({ status: 'loading' });
        setPending(false);
        void current.load(connection.id).then(
            (details) => {
                if (!active || !details) return;
                setSession(loadedCloudEditSession(details));
                setLoadState({ status: 'ready' });
            },
            (error: unknown) => {
                if (!active) return;
                setLoadState({ status: 'failed', error: loadFailure(error) });
            },
        );

        return () => {
            active = false;
            current.close();
        };
    }, [connection.id, open, reloadKey]);

    function close() {
        if (locked) return;
        loader.current?.close();
        setSession(initialCloudEditSession());
        setLoadState({ status: 'loading' });
        setPending(false);
        setCorsApplyPending(false);
        submitting.current = false;
        onClose();
    }

    function handleFailure(error: unknown) {
        const failure = error instanceof CloudEditRequestError ? error : new CloudEditRequestError('request');
        if (failure.code === 'conflict') {
            loader.current?.close();
            setSession(initialCloudEditSession());
            setLoadState({ status: 'failed', error: 'conflict' });
            return;
        }
        if (failure.code === 'notFound') {
            loader.current?.close();
            setSession(initialCloudEditSession());
            setLoadState({ status: 'failed', error: 'notFound' });
            return;
        }
        if (failure.code === 'inactive' || failure.code === 'unreadable' || failure.code === 'unavailable') {
            const blocked = failure.code;
            setSession((current) => {
                const next = {
                    ...current,
                    accessKey: '',
                    secretKey: '',
                    fieldError: null,
                    formError: null,
                    rotationBlocked: blocked,
                };
                return blocked === 'unreadable' || blocked === 'unavailable'
                    ? resetBlockedUploadSettings(next, uploadSettingsEnabled)
                    : next;
            });
            return;
        }
        if (failure.field) {
            setSession((current) => ({ ...current, fieldError: failure.field, formError: null }));
            return;
        }
        setSession((current) => ({ ...current, fieldError: null, formError: failure.code }));
    }

    async function submit(event: FormEvent<HTMLFormElement>) {
        event.preventDefault();
        const details = session.details;
        if (submitting.current || locked || loadState.status !== 'ready' || !details) return;

        const name = session.name.trim();
        if (!name) {
            setSession((current) => ({ ...current, fieldError: 'name', formError: null }));
            return;
        }

        const maxUploadBytes = parseUploadLimit(session.maxUploadBytes);
        if (maxUploadBytes === null) {
            setSession((current) => ({ ...current, fieldError: 'max_upload_bytes', formError: null }));
            return;
        }

        const rotation = cloudEditRotationState(connection, details, session.rotationBlocked);
        let accessKey = '';
        let secretKey = '';
        if (rotation === 'available') {
            const partial = replacementCredentialError(session.accessKey, session.secretKey);
            if (partial) {
                setSession((current) => ({ ...current, fieldError: partial, formError: null }));
                return;
            }
            accessKey = session.accessKey;
            secretKey = session.secretKey;
        }

        const token = requestToken();
        if (!token) {
            setSession((current) => ({ ...current, fieldError: null, formError: 'session' }));
            return;
        }

        const request = buildCloudUpdateRequest(
            details,
            name,
            accessKey,
            secretKey,
            session.directDownload,
            maxUploadBytes,
            session.directUpload,
            uploadSettingsEnabled && cloudEditUploadSettingsBlocked(details, session.rotationBlocked),
        );
        submitting.current = true;
        setPending(true);
        setSession((current) => ({ ...current, fieldError: null, formError: null }));
        try {
            const updated = await updateCloudConnection(connection.id, request, token);
            submitting.current = false;
            setPending(false);
            onUpdated(updated);
            close();
        } catch (error) {
            submitting.current = false;
            setPending(false);
            handleFailure(error);
        }
    }

    return (
        <Modal
            isOpen={open}
            onOpenChange={(next) => {
                if (!next && !locked) close();
            }}
        >
            <Modal.Backdrop isDismissable={!locked} isKeyboardDismissDisabled={locked}>
                <Modal.Container size="md" placement="center" scroll="inside" className="p-3 sm:p-4">
                    <Modal.Dialog
                        data-theme={theme}
                        data-auth-theme={theme}
                        className="w-full max-w-[550px] gap-0 overflow-hidden rounded-workspace-panel border border-auth-divider bg-auth-surface p-0 text-auth-text shadow-2xl"
                    >
                        <Modal.Header className="w-full flex-row items-center gap-3 border-b border-auth-divider px-4 py-5 sm:px-6">
                            <span className="grid size-9 shrink-0 place-items-center rounded-auth bg-auth-accent-soft text-auth-accent">
                                <WorkspaceIcon name="settings" className="size-5" />
                            </span>
                            <div className="min-w-0 flex-1">
                                <Modal.Heading className="text-sm font-bold">{t('cloudEdit.title')}</Modal.Heading>
                                <p className="mt-0.5 text-[11px] text-auth-muted wrap-anywhere">
                                    {connection.display_name}
                                </p>
                            </div>
                            <Button
                                isIconOnly
                                variant="ghost"
                                aria-label={t('cloudEdit.cancel')}
                                isDisabled={locked}
                                onPress={close}
                                className="pdrive-button pdrive-button--ghost pdrive-button--icon pdrive-button--dense"
                            >
                                <WorkspaceIcon name="close" />
                            </Button>
                        </Modal.Header>
                        <CloudEditForm
                            connection={connection}
                            session={session}
                            loadState={loadState}
                            pending={pending}
                            corsApplyPending={corsApplyPending}
                            uploadSettingsEnabled={uploadSettingsEnabled}
                            renderCorsControls={
                                loadState.status === 'ready'
                                    ? () => (
                                          <CloudConnectionCorsPanel
                                              key={connection.id}
                                              connectionId={connection.id}
                                              disabled={pending}
                                              onApplyPendingChange={handleCorsApplyPending}
                                          />
                                      )
                                    : undefined
                            }
                            onNameChange={(value) =>
                                setSession((current) => ({ ...current, name: value, fieldError: null }))
                            }
                            onAccessKeyChange={(value) =>
                                setSession((current) => ({
                                    ...current,
                                    accessKey: value,
                                    fieldError: current.fieldError === 'access_key' ? null : current.fieldError,
                                }))
                            }
                            onSecretKeyChange={(value) =>
                                setSession((current) => ({
                                    ...current,
                                    secretKey: value,
                                    fieldError: current.fieldError === 'secret_key' ? null : current.fieldError,
                                }))
                            }
                            onDirectDownloadChange={(value) =>
                                setSession((current) => ({ ...current, directDownload: value }))
                            }
                            onMaxUploadBytesChange={(value) =>
                                setSession((current) => ({ ...current, maxUploadBytes: value }))
                            }
                            onDirectUploadChange={(value) =>
                                setSession((current) => ({ ...current, directUpload: value }))
                            }
                            onSubmit={submit}
                            onClose={close}
                            onReload={() => {
                                if (!pending) setReloadKey((key) => key + 1);
                            }}
                        />
                    </Modal.Dialog>
                </Modal.Container>
            </Modal.Backdrop>
        </Modal>
    );
}
