import { Button, FieldError, Form, Input, Label, Modal, Radio, RadioGroup, TextField } from '@heroui/react';
import { useRef, useState, type FormEvent, type ReactNode } from 'react';
import { useTranslation } from 'react-i18next';
import { PendingButton } from './PendingButton';
import {
    ProviderIcon,
    WorkspaceIcon,
    providerColors,
    providerNames,
    type CloudConnection,
    type CloudProvider,
} from './workspace';

type Stage = { step: 1 } | { step: 2 } | { step: 3; connection: CloudConnection };
type ConnectError =
    | 'invalidSettings'
    | 'sessionExpired'
    | 'duplicateConnection'
    | 'providerUnavailable'
    | 'connectUnavailable'
    | 'connectFailed'
    | 'nameInvalid'
    | 'bucketInvalid'
    | 'regionInvalid'
    | 'endpointInvalid'
    | 'addressingInvalid'
    | 'accessKeyInvalid'
    | 'secretKeyInvalid'
    | 'sessionTokenInvalid';

const s3FieldErrors = new Map<string, ConnectError>([
    ['display_name', 'nameInvalid'],
    ['bucket', 'bucketInvalid'],
    ['region', 'regionInvalid'],
    ['endpoint', 'endpointInvalid'],
    ['addressing_style', 'addressingInvalid'],
    ['access_key_id', 'accessKeyInvalid'],
    ['secret_access_key', 'secretKeyInvalid'],
    ['session_token', 'sessionTokenInvalid'],
]);

const providers = [
    ['google', 'Google'],
    ['onedrive', 'Microsoft'],
    ['dropbox', 'Dropbox'],
    ['s3', 'AWS'],
] as const;
const solidButton =
    'rounded-auth bg-auth-accent px-3.5 text-xs font-bold text-auth-on-accent hover:bg-auth-accent-hover';
const outlineButton = 'rounded-auth border border-auth-border bg-auth-surface px-3.5 text-xs font-bold text-auth-text';
const successColor = 'bg-emerald-500/10 text-emerald-700 dark:text-emerald-300';

export function CloudConnect({
    theme,
    onConnected,
    open,
    onOpenChange,
}: {
    theme: 'light' | 'dark';
    onConnected: (connection: CloudConnection) => void;
    open: boolean;
    onOpenChange: (open: boolean) => void;
}) {
    const { t } = useTranslation();
    const [stage, setStage] = useState<Stage>({ step: 1 });
    const [pending, setPending] = useState(false);
    const reset = () => setStage({ step: 1 });
    const close = () => {
        onOpenChange(false);
        reset();
    };
    const complete = (connection: CloudConnection) => {
        setStage({ step: 3, connection });
        onConnected(connection);
    };

    return (
        <Modal
            isOpen={open}
            onOpenChange={(next) => {
                if (pending) return;
                if (next) onOpenChange(true);
                else close();
            }}
        >
            <Button
                variant="secondary"
                className="h-10 rounded-auth border border-auth-divider bg-auth-surface px-3 text-xs font-semibold text-auth-text"
            >
                <WorkspaceIcon name="plus" /> {t('workspace.connectCloud')}
            </Button>
            <Modal.Backdrop
                variant="opaque"
                className="bg-black/50"
                isDismissable={!pending}
                isKeyboardDismissDisabled={pending}
            >
                <Modal.Container size="md" placement="center" scroll="inside" className="p-3 sm:p-4">
                    <Modal.Dialog
                        data-theme={theme}
                        data-auth-theme={theme}
                        className="w-full max-w-[550px] gap-0 overflow-hidden rounded-workspace-panel border border-auth-divider bg-auth-surface p-0 text-auth-text shadow-2xl"
                    >
                        <Modal.Header className="w-full flex-row items-center gap-3 border-b border-auth-divider px-4 py-5 sm:px-6">
                            <span className="grid size-9 shrink-0 place-items-center rounded-auth bg-auth-accent-soft text-auth-accent">
                                <WorkspaceIcon name="cloud" className="size-5" />
                            </span>
                            <div className="min-w-0 flex-1">
                                <Modal.Heading className="text-sm font-bold">
                                    {t('workspace.connectCloud')}
                                </Modal.Heading>
                                <p className="mt-0.5 text-[11px] text-auth-muted">{t('cloudConnect.subtitle')}</p>
                            </div>
                            <Button
                                isIconOnly
                                variant="ghost"
                                aria-label={t('cloudConnect.close')}
                                isDisabled={pending}
                                onPress={close}
                                className="size-9 min-w-0 text-auth-muted"
                            >
                                <WorkspaceIcon name="close" />
                            </Button>
                        </Modal.Header>
                        <ol className="flex w-full items-center gap-2 border-b border-auth-divider px-4 py-4 sm:gap-3 sm:px-6">
                            {(['chooseStep', 'connectStep', 'doneStep'] as const).map((label, index) => {
                                const step = index + 1;
                                const current = step === stage.step;
                                const done = step < stage.step;
                                return (
                                    <li
                                        key={label}
                                        aria-current={current ? 'step' : undefined}
                                        className={'flex items-center gap-1.5 sm:gap-2 ' + (step < 3 ? 'flex-1' : '')}
                                    >
                                        <span
                                            aria-hidden="true"
                                            className={
                                                'grid size-[23px] shrink-0 place-items-center rounded-full text-[11px] font-bold ' +
                                                (current
                                                    ? 'bg-auth-accent text-auth-on-accent'
                                                    : done
                                                      ? 'bg-auth-accent-soft text-auth-accent'
                                                      : 'border border-auth-border text-auth-muted')
                                            }
                                        >
                                            {done ? <WorkspaceIcon name="check" className="size-3.5" /> : step}
                                        </span>
                                        <span
                                            className={
                                                'text-[10px] leading-tight font-semibold sm:text-[11px] ' +
                                                (current ? 'text-auth-accent' : 'text-auth-muted')
                                            }
                                        >
                                            {t(`cloudConnect.${label}`)}
                                        </span>
                                        {step < 3 && (
                                            <span aria-hidden="true" className="h-px min-w-1 flex-1 bg-auth-divider" />
                                        )}
                                    </li>
                                );
                            })}
                        </ol>
                        <Modal.Body className="w-full min-w-0 px-4 py-5 sm:px-6 sm:py-6">
                            {stage.step === 1 && (
                                <div className="grid gap-4 sm:gap-5">
                                    <PanelHeading
                                        title={t('cloudConnect.chooseTitle')}
                                        description={t('cloudConnect.chooseDescription')}
                                    />
                                    <div className="grid gap-2">
                                        {providers.map(([id, company]) => (
                                            <Button
                                                key={id}
                                                variant="ghost"
                                                isDisabled={id !== 's3'}
                                                onPress={() => {
                                                    if (id === 's3') setStage({ step: 2 });
                                                }}
                                                className="h-auto min-h-[66px] w-full justify-start gap-3 rounded-auth border border-auth-divider bg-auth-surface px-3 py-2.5 text-left hover:bg-auth-bg"
                                            >
                                                <ProviderBadge provider={id} />
                                                <span className="grid flex-1 gap-0.5">
                                                    <span className="text-[13px] font-bold text-auth-text">
                                                        {id === 's3' ? t('cloudConnect.s3Provider') : providerNames[id]}
                                                    </span>
                                                    <span className="text-[11px] text-auth-muted">{company}</span>
                                                </span>
                                                {id === 's3' ? (
                                                    <WorkspaceIcon name="chevron" className="size-4 text-auth-muted" />
                                                ) : (
                                                    <span className="text-[11px] text-auth-muted">
                                                        {t('cloudConnect.notEnabled')}
                                                    </span>
                                                )}
                                            </Button>
                                        ))}
                                    </div>
                                    <Notice>{t('cloudConnect.multiple')}</Notice>
                                </div>
                            )}
                            {stage.step === 2 && (
                                <div className="grid gap-4 sm:gap-5">
                                    <PanelHeading
                                        badge={<ProviderBadge provider="s3" large />}
                                        title={t('cloudConnect.connectTitle')}
                                        description={t('cloudConnect.s3Description')}
                                    />
                                    <S3Form
                                        onBack={reset}
                                        onComplete={complete}
                                        pending={pending}
                                        setPending={setPending}
                                    />
                                </div>
                            )}
                            {stage.step === 3 && (
                                <div className="grid gap-4 sm:gap-5" role="status">
                                    <span
                                        className={
                                            'grid size-12 place-items-center rounded-workspace-panel ' + successColor
                                        }
                                    >
                                        <WorkspaceIcon name="success" className="size-7" />
                                    </span>
                                    <PanelHeading
                                        title={t('cloudConnect.successTitle')}
                                        description={t('cloudConnect.successDescription')}
                                    />
                                    <div className="flex items-start gap-3 rounded-auth border border-auth-divider p-3.5">
                                        <ProviderBadge provider={stage.connection.provider} />
                                        <dl className="grid min-w-0 grid-cols-[auto_1fr] gap-x-3 gap-y-1 text-xs">
                                            {(
                                                [
                                                    ['connectionName', stage.connection.display_name],
                                                    ['summaryProvider', stage.connection.provider],
                                                    ['summaryStatus', stage.connection.status],
                                                    ['summaryId', stage.connection.id],
                                                ] as const
                                            ).map(([key, value]) => (
                                                <div key={key} className="contents">
                                                    <dt className="font-semibold text-auth-muted">
                                                        {t(`cloudConnect.${key}`)}
                                                    </dt>
                                                    <dd className="wrap-anywhere">{value}</dd>
                                                </div>
                                            ))}
                                        </dl>
                                    </div>
                                    <Actions
                                        secondary={t('cloudConnect.finish')}
                                        onSecondary={close}
                                        primary={t('cloudConnect.connectAnother')}
                                        onPrimary={reset}
                                    />
                                </div>
                            )}
                        </Modal.Body>
                    </Modal.Dialog>
                </Modal.Container>
            </Modal.Backdrop>
        </Modal>
    );
}

function ProviderBadge({ provider, large = false }: { provider: CloudProvider; large?: boolean }) {
    return (
        <span
            className={
                'grid shrink-0 place-items-center rounded-auth ' +
                providerColors[provider].icon +
                (large ? ' size-[46px]' : ' size-10')
            }
        >
            <ProviderIcon provider={provider} size={large ? 32 : 28} />
        </span>
    );
}

function PanelHeading({ title, description, badge }: { title: string; description: string; badge?: ReactNode }) {
    return (
        <div className="flex items-start gap-3">
            {badge}
            <div className="grid gap-1.5">
                <h2 className="text-[21px] leading-tight font-bold tracking-tight">{title}</h2>
                <p className="text-[13px] leading-relaxed text-auth-muted">{description}</p>
            </div>
        </div>
    );
}

function Notice({ children, security = false }: { children: ReactNode; security?: boolean }) {
    return (
        <p
            className={
                'flex min-h-11 items-center gap-2 rounded-auth border px-3 py-2.5 text-xs text-auth-muted ' +
                (security ? 'border-emerald-500/15 bg-emerald-500/5' : 'border-auth-divider bg-auth-bg')
            }
        >
            <WorkspaceIcon
                name={security ? 'shield' : 'info'}
                className={'size-4 shrink-0 ' + (security ? 'text-emerald-700 dark:text-emerald-300' : '')}
            />
            {children}
        </p>
    );
}

function Actions({
    secondary,
    onSecondary,
    primary,
    onPrimary,
    pending = false,
}: {
    secondary: string;
    onSecondary: () => void;
    primary: string;
    onPrimary?: () => void;
    pending?: boolean;
}) {
    return (
        <div className="flex flex-wrap justify-end gap-2">
            <Button
                type="button"
                variant="secondary"
                onPress={onSecondary}
                isDisabled={pending}
                className={outlineButton}
            >
                {secondary}
            </Button>
            <PendingButton
                type={onPrimary ? 'button' : 'submit'}
                onPress={onPrimary}
                isPending={pending}
                className={solidButton}
            >
                {primary} {!pending && <WorkspaceIcon name="forward" />}
            </PendingButton>
        </div>
    );
}

function isHttpsEndpoint(value: string) {
    try {
        const url = new URL(value);
        return (
            url.protocol === 'https:' &&
            /^https:\/\/[^/?#]+\/?$/i.test(value) &&
            !!url.hostname &&
            url.port !== '0' &&
            !url.username &&
            !url.password &&
            !url.search &&
            !url.hash
        );
    } catch {
        return false;
    }
}

function parseConnection(value: unknown): CloudConnection | null {
    if (typeof value !== 'object' || value === null) return null;
    const { id, provider, display_name, status } = value as Partial<CloudConnection>;
    if (
        typeof id !== 'number' ||
        !Number.isSafeInteger(id) ||
        id < 1 ||
        provider !== 's3' ||
        typeof display_name !== 'string' ||
        !display_name.trim() ||
        typeof status !== 'string' ||
        !status.trim()
    ) {
        return null;
    }
    return { id, provider, display_name, status };
}

function S3Form({
    onBack,
    onComplete,
    pending,
    setPending,
}: {
    onBack: () => void;
    onComplete: (connection: CloudConnection) => void;
    pending: boolean;
    setPending: (value: boolean) => void;
}) {
    const { t } = useTranslation();
    const submitting = useRef(false);
    const [showSecret, setShowSecret] = useState(false);
    const [compatible, setCompatible] = useState(false);
    const [skipTLSVerify, setSkipTLSVerify] = useState(false);
    const [addressingStyle, setAddressingStyle] = useState<'path' | 'virtual'>('virtual');
    const [endpointInvalid, setEndpointInvalid] = useState(false);
    const [error, setError] = useState<ConnectError | null>(null);
    const inputClass =
        'w-full rounded-auth border border-auth-border bg-auth-surface text-xs text-auth-text placeholder:text-auth-muted';
    const field = (key: 'connectionName' | 'bucket' | 'region' | 'accessKey', name: string) => (
        <TextField name={name} isRequired isReadOnly={pending} className="min-w-0 gap-1.5">
            <Label className="text-xs font-bold">{t(`cloudConnect.${key}`)}</Label>
            <Input autoComplete="off" placeholder={t(`cloudConnect.${key}Placeholder`)} className={inputClass} />
        </TextField>
    );

    async function connect(event: FormEvent<HTMLFormElement>) {
        event.preventDefault();
        if (submitting.current) return;
        setError(null);
        const form = new FormData(event.currentTarget);
        const read = (name: string) => {
            const value = form.get(name);
            return typeof value === 'string' ? value : '';
        };
        const payload = {
            display_name: read('display_name').trim(),
            bucket: read('bucket').trim(),
            region: read('region').trim(),
            endpoint: compatible ? read('endpoint').trim() : '',
            addressing_style: addressingStyle,
            skip_tls_verify: compatible && skipTLSVerify,
            access_key_id: read('access_key_id').trim(),
            secret_access_key: read('secret_access_key'),
            session_token: read('session_token'),
        };
        if (compatible && !isHttpsEndpoint(payload.endpoint)) {
            setEndpointInvalid(true);
            return;
        }
        for (const key of ['display_name', 'bucket', 'region', 'access_key_id', 'secret_access_key'] as const) {
            if (!payload[key].trim()) {
                setError(s3FieldErrors.get(key) ?? 'invalidSettings');
                return;
            }
        }
        submitting.current = true;
        setPending(true);
        let connection: CloudConnection | null = null;
        try {
            const token = document.cookie.split('; ').find((cookie) => cookie.startsWith('XSRF-TOKEN='));
            if (!token) {
                setError('sessionExpired');
                return;
            }
            const response = await fetch('/clouds/s3', {
                method: 'POST',
                credentials: 'same-origin',
                redirect: 'error',
                headers: {
                    Accept: 'application/json',
                    'Content-Type': 'application/json',
                    'X-XSRF-TOKEN': decodeURIComponent(token.slice('XSRF-TOKEN='.length)),
                },
                body: JSON.stringify(payload),
            });
            if (!response.ok) {
                if (response.status === 401 || response.status === 419) setError('sessionExpired');
                else if (response.status === 409) setError('duplicateConnection');
                else if (response.status === 422) {
                    const data = (await response.json().catch(() => null)) as { field?: unknown } | null;
                    const key = typeof data?.field === 'string' ? s3FieldErrors.get(data.field) : undefined;
                    if (key === 'endpointInvalid') setEndpointInvalid(true);
                    else setError(key ?? 'invalidSettings');
                } else if (response.status === 400) setError('invalidSettings');
                else if (response.status === 502) setError('providerUnavailable');
                else if (response.status === 503) setError('connectUnavailable');
                else setError('connectFailed');
                return;
            }
            connection = parseConnection(await response.json());
            if (!connection) setError('connectFailed');
        } catch {
            setError('connectFailed');
        } finally {
            submitting.current = false;
            setPending(false);
        }
        if (connection) onComplete(connection);
    }

    return (
        <Form method="post" autoComplete="off" className="grid w-full gap-3.5" onSubmit={connect} aria-busy={pending}>
            <RadioGroup
                name="service"
                orientation="horizontal"
                value={compatible ? 'compatible' : 'aws'}
                isDisabled={pending}
                onChange={(value) => {
                    const custom = value === 'compatible';
                    setCompatible(custom);
                    setSkipTLSVerify(false);
                    setAddressingStyle(custom ? 'path' : 'virtual');
                    setEndpointInvalid(false);
                    setError(null);
                }}
            >
                <Label className="text-xs font-bold">{t('cloudConnect.service')}</Label>
                <RadioOption value="aws">{t('cloudConnect.aws')}</RadioOption>
                <RadioOption value="compatible">{t('cloudConnect.compatible')}</RadioOption>
            </RadioGroup>
            {field('connectionName', 'display_name')}
            <div className="grid gap-3.5 sm:grid-cols-2 sm:gap-2.5">
                {field('bucket', 'bucket')}
                {field('region', 'region')}
            </div>
            {compatible && (
                <TextField
                    name="endpoint"
                    isRequired
                    isReadOnly={pending}
                    isInvalid={endpointInvalid}
                    onChange={() => setEndpointInvalid(false)}
                    className="min-w-0 gap-1.5"
                >
                    <Label className="text-xs font-bold">{t('cloudConnect.endpoint')}</Label>
                    <Input
                        autoComplete="off"
                        inputMode="url"
                        placeholder="https://s3.example.com"
                        className={inputClass}
                    />
                    <FieldError className="text-xs text-danger">{t('cloudConnect.endpointInvalid')}</FieldError>
                </TextField>
            )}
            {compatible && (
                <div className="grid gap-1.5 rounded-auth border border-auth-divider p-3 text-xs">
                    <label className="flex items-center gap-2 font-semibold">
                        <input
                            type="checkbox"
                            className="size-4 accent-auth-accent"
                            checked={skipTLSVerify}
                            disabled={pending}
                            onChange={(event) => setSkipTLSVerify(event.currentTarget.checked)}
                            aria-describedby="s3-tls-warning"
                        />
                        {t('cloudConnect.skipTLSVerify')}
                    </label>
                    <p id="s3-tls-warning" className="text-auth-muted">
                        {t('cloudConnect.skipTLSWarning')}
                    </p>
                </div>
            )}
            <RadioGroup
                name="addressing_style"
                orientation="horizontal"
                value={addressingStyle}
                isDisabled={pending}
                onChange={(value) => setAddressingStyle(value === 'path' ? 'path' : 'virtual')}
            >
                <Label className="text-xs font-bold">{t('cloudConnect.addressingStyle')}</Label>
                <RadioOption value="virtual">{t('cloudConnect.virtualStyle')}</RadioOption>
                <RadioOption value="path">{t('cloudConnect.pathStyle')}</RadioOption>
            </RadioGroup>
            {field('accessKey', 'access_key_id')}
            <TextField name="secret_access_key" isRequired isReadOnly={pending} className="min-w-0 gap-1.5">
                <Label className="text-xs font-bold">{t('cloudConnect.secretKey')}</Label>
                <div className="relative">
                    <Input
                        type={showSecret ? 'text' : 'password'}
                        autoComplete="off"
                        placeholder={t('cloudConnect.secretKeyPlaceholder')}
                        className={inputClass + ' pr-11'}
                    />
                    <Button
                        type="button"
                        isIconOnly
                        isDisabled={pending}
                        variant="ghost"
                        aria-label={t(showSecret ? 'cloudConnect.hideSecret' : 'cloudConnect.showSecret')}
                        onPress={() => setShowSecret(!showSecret)}
                        className="absolute top-1/2 right-1 size-8 min-w-0 -translate-y-1/2 text-auth-muted"
                    >
                        <WorkspaceIcon name={showSecret ? 'eyeOff' : 'eye'} />
                    </Button>
                </div>
            </TextField>
            <TextField name="session_token" isReadOnly={pending} className="min-w-0 gap-1.5">
                <Label className="text-xs font-bold">{t('cloudConnect.sessionToken')}</Label>
                <Input type="password" autoComplete="off" className={inputClass} />
            </TextField>
            <Notice security>{t('cloudConnect.s3Safety')}</Notice>
            {error && (
                <p role="alert" className="text-xs text-danger">
                    {t(`cloudConnect.${error}`)}
                </p>
            )}
            <Actions
                secondary={t('cloudConnect.back')}
                onSecondary={onBack}
                primary={t(pending ? 'cloudConnect.connecting' : 'cloudConnect.submit')}
                pending={pending}
            />
        </Form>
    );
}

function RadioOption({ value, children }: { value: string; children: ReactNode }) {
    return (
        <Radio value={value}>
            <Radio.Content className="text-xs">
                <Radio.Control>
                    <Radio.Indicator />
                </Radio.Control>
                {children}
            </Radio.Content>
        </Radio>
    );
}
