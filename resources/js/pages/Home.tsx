import { Button, Card, ProgressBar } from '@heroui/react';
import { Head } from '@inertiajs/react';
import { ProviderIcon, WorkspaceIcon, providerColors, providerNames, type SampleCloud } from '../components/workspace';
import { useLogout } from '../hooks/useLogout';
import { useAppLanguage } from '../i18n';
import { WorkspaceLayout } from '../layouts/WorkspaceLayout';

const clouds = [
    { id: 'personal-drive', provider: 'google', account: 'personal@example.com', used: 68.4, capacity: 100 },
    { id: 'work-drive', provider: 'google', account: 'work@example.com', used: 11.2, capacity: 15 },
    { id: 'onedrive', provider: 'onedrive', account: 'onedrive@example.com', used: 32.8, capacity: 100 },
    { id: 'dropbox', provider: 'dropbox', account: 'dropbox@example.com', used: 4.2, capacity: 10 },
    { id: 's3', provider: 's3', account: 'pdrive-example-assets', used: 85, capacity: 200 },
] as const satisfies readonly SampleCloud[];

const used = clouds.reduce((total, cloud) => total + cloud.used, 0);
const capacity = clouds.reduce((total, cloud) => total + cloud.capacity, 0);

const recentFiles = [
    { name: 'Demo brand guidelines.pdf', kind: 'pdf', modified: '2026-12-01', size: 4.8, unit: 'MB' },
    { name: 'Sample workspace cover.jpg', kind: 'image', modified: '2026-11-29', size: 2.4, unit: 'MB' },
    { name: 'Example product roadmap.docx', kind: 'document', modified: '2026-11-27', size: 824, unit: 'KB' },
    { name: 'Demo assets backup.zip', kind: 'archive', modified: '2026-11-25', size: 128, unit: 'MB' },
    { name: 'Sample meeting notes.docx', kind: 'document', modified: '2026-11-24', size: 284, unit: 'KB' },
] as const;

const fileStyles = {
    pdf: { icon: 'file', color: 'bg-auth-provider-orange-bg text-auth-provider-orange-text' },
    image: { icon: 'image', color: 'bg-violet-500/10 text-violet-700 dark:text-violet-300' },
    document: { icon: 'file', color: 'bg-auth-provider-blue-bg text-auth-provider-blue-text' },
    archive: { icon: 'archive', color: 'bg-violet-500/10 text-violet-700 dark:text-violet-300' },
} as const;

const cardClass = 'min-w-0 rounded-xl border border-auth-divider bg-auth-surface text-auth-text shadow-sm';
const unavailableId = 'workspace-actions-unavailable';

export default function Home({ owner }: { owner: { name: string } }) {
    const { t, language } = useAppLanguage();
    const { logout, loggingOut } = useLogout();
    const number = new Intl.NumberFormat(language, { maximumFractionDigits: 1 });
    const percent = new Intl.NumberFormat(language, { style: 'percent' });
    const date = new Intl.DateTimeFormat(language, {
        day: '2-digit',
        month: '2-digit',
        year: 'numeric',
        timeZone: 'UTC',
    });
    const gb = (value: number) => number.format(value) + ' GB';
    const count = new Intl.NumberFormat(language, { minimumIntegerDigits: 2 }).format(clouds.length);

    return (
        <WorkspaceLayout
            owner={owner}
            clouds={clouds}
            used={used}
            capacity={capacity}
            onLogout={logout}
            loggingOut={loggingOut}
        >
            <Head title={t('workspace.overview')} />
            <div className="flex min-w-0 flex-col gap-6 pt-6 pb-5 text-auth-text lg:gap-7 lg:pt-8">
                <div className="flex flex-col gap-5">
                    <header className="flex flex-col items-start justify-between gap-4 md:flex-row md:items-end">
                        <div className="grid gap-2">
                            <p className="text-[11px] font-bold tracking-widest text-auth-accent uppercase">
                                {t('workspace.eyebrow')}
                            </p>
                            <h1 className="text-3xl leading-tight font-bold tracking-tight">
                                {t('workspace.welcome')} <span aria-hidden="true">👋</span>
                            </h1>
                            <p className="text-sm text-auth-muted">{t('workspace.intro')}</p>
                        </div>
                        <div className="flex flex-wrap items-center gap-2">
                            <Button
                                isDisabled
                                variant="secondary"
                                aria-describedby={unavailableId}
                                className="h-10 rounded-auth border border-auth-divider bg-auth-surface px-3 text-xs font-semibold text-auth-text"
                            >
                                <WorkspaceIcon name="plus" /> {t('workspace.connectCloud')}
                            </Button>
                            <Button
                                isDisabled
                                aria-describedby={unavailableId}
                                className="h-10 rounded-auth bg-auth-accent px-3 text-xs font-semibold text-auth-on-accent"
                            >
                                <WorkspaceIcon name="upload" /> {t('workspace.upload')}
                            </Button>
                            <p id={unavailableId} className="sr-only">
                                {t('workspace.actionsUnavailable')}
                            </p>
                        </div>
                    </header>

                    <div className="grid gap-4 sm:grid-cols-2 xl:grid-cols-[1fr_1fr_0.85fr]">
                        <Card className={cardClass + ' gap-3 p-4'}>
                            <div className="flex items-center justify-between gap-2">
                                <h2 className="text-[11px] font-bold tracking-wide text-auth-muted uppercase">
                                    {t('workspace.totalStorage')}
                                </h2>
                                <span className="grid size-8 shrink-0 place-items-center rounded-lg bg-auth-accent-soft text-auth-accent">
                                    <WorkspaceIcon name="drive" />
                                </span>
                            </div>
                            <p className="text-[32px] leading-none font-bold tracking-tight tabular-nums">
                                {number.format(used)} <span className="text-sm font-semibold text-auth-muted">GB</span>
                            </p>
                            <p className="text-xs text-auth-muted">
                                {t('workspace.storageSummary', {
                                    capacity: gb(capacity),
                                    percent: percent.format(used / capacity),
                                })}
                            </p>
                            <StorageBar label={t('workspace.totalStorage')} value={used / capacity} />
                        </Card>

                        <Card className={cardClass + ' gap-3 p-4'}>
                            <div className="flex items-center justify-between gap-2">
                                <h2 className="text-[11px] font-bold tracking-wide text-auth-muted uppercase">
                                    {t('workspace.connectedAccounts')}
                                </h2>
                                <span className="grid size-8 shrink-0 place-items-center rounded-lg bg-auth-provider-blue-bg text-auth-provider-blue-text">
                                    <WorkspaceIcon name="cloud" />
                                </span>
                            </div>
                            <p className="text-[32px] leading-none font-bold tracking-tight tabular-nums">{count}</p>
                            <p className="flex items-center gap-2 text-xs text-auth-muted">
                                <span aria-hidden="true" className="size-1.5 rounded-full bg-emerald-500" />
                                {t('workspace.active')}
                            </p>
                            <div aria-hidden="true" className="flex justify-end">
                                {clouds.map((cloud) => (
                                    <ProviderIcon key={cloud.id} provider={cloud.provider} size="xs" />
                                ))}
                            </div>
                        </Card>

                        <Card className="gap-3 rounded-xl border border-transparent bg-auth-accent p-4 text-auth-on-accent shadow-sm sm:col-span-2 xl:col-span-1">
                            <div
                                aria-hidden="true"
                                className="flex items-center justify-between text-[11px] font-bold tracking-wider"
                            >
                                <span>pDRIVE</span>
                                <WorkspaceIcon name="arrow" />
                            </div>
                            <h2 className="text-lg font-bold">{t('workspace.quickAccess')}</h2>
                            <p className="text-xs">{t('workspace.quickAccessIntro')}</p>
                            <a
                                href="#workspace-recent"
                                className="inline-flex w-fit items-center gap-1.5 rounded-sm py-1 text-xs font-bold hover:underline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-current"
                            >
                                {t('workspace.browseFiles')} <WorkspaceIcon name="arrow" className="size-3.5" />
                            </a>
                        </Card>
                    </div>
                </div>

                <section
                    id="workspace-clouds"
                    aria-labelledby="workspace-clouds-title"
                    className="grid scroll-mt-24 gap-3"
                    tabIndex={-1}
                >
                    <header className="flex items-end justify-between gap-2">
                        <div className="grid gap-1.5">
                            <h2 id="workspace-clouds-title" className="text-lg font-medium">
                                {t('workspace.clouds')}
                            </h2>
                            <p className="text-xs text-auth-muted">{t('workspace.cloudsIntro')}</p>
                        </div>
                        <Button
                            isDisabled
                            variant="ghost"
                            aria-describedby={unavailableId}
                            className="h-8 shrink-0 gap-1 px-0 text-xs font-semibold text-auth-accent"
                        >
                            {t('workspace.manage')} <WorkspaceIcon name="chevron" />
                        </Button>
                    </header>
                    <div className="grid grid-cols-[repeat(auto-fit,minmax(min(100%,11.5rem),1fr))] gap-3.5">
                        {clouds.map((cloud) => (
                            <Card key={cloud.id} className={cardClass + ' gap-3 p-3.5'}>
                                <div className="flex items-center justify-between gap-2">
                                    <ProviderIcon provider={cloud.provider} size="lg" />
                                    <Button
                                        isIconOnly
                                        isDisabled
                                        variant="ghost"
                                        aria-label={t('workspace.manage') + ': ' + cloud.account}
                                        aria-describedby={unavailableId}
                                        className="size-8 min-w-0 p-0 text-auth-muted"
                                    >
                                        <WorkspaceIcon name="arrow" />
                                    </Button>
                                </div>
                                <div className="grid gap-1">
                                    <h3 className="text-sm font-bold">{providerNames[cloud.provider]}</h3>
                                    <p className="text-xs break-all text-auth-muted">{cloud.account}</p>
                                </div>
                                <div className="mt-auto grid gap-2 text-[11px] text-auth-muted">
                                    <p className="flex flex-wrap items-center justify-between gap-1">
                                        {t('workspace.storageUsed')}
                                        <span className="tabular-nums">
                                            {percent.format(cloud.used / cloud.capacity)}
                                        </span>
                                    </p>
                                    <StorageBar
                                        label={t('workspace.storageUsed') + ': ' + cloud.account}
                                        value={cloud.used / cloud.capacity}
                                        provider={cloud.provider}
                                    />
                                    <p className="tabular-nums">
                                        {gb(cloud.used)} / {gb(cloud.capacity)}
                                    </p>
                                </div>
                            </Card>
                        ))}
                    </div>
                </section>

                <section
                    id="workspace-recent"
                    aria-labelledby="workspace-recent-title"
                    className="grid scroll-mt-24 gap-3"
                    tabIndex={-1}
                >
                    <header className="flex items-end justify-between gap-2">
                        <div className="grid gap-1.5">
                            <h2 id="workspace-recent-title" className="text-lg font-medium">
                                {t('workspace.recentFiles')}
                            </h2>
                            <p className="text-xs text-auth-muted">{t('workspace.recentFilesIntro')}</p>
                        </div>
                        <Button
                            isDisabled
                            variant="ghost"
                            aria-describedby={unavailableId}
                            className="h-8 shrink-0 gap-1 px-0 text-xs font-semibold text-auth-accent"
                        >
                            {t('workspace.viewAll')} <WorkspaceIcon name="chevron" />
                        </Button>
                    </header>
                    <Card className={cardClass + ' p-2 sm:p-3'}>
                        <table
                            aria-labelledby="workspace-recent-title"
                            className="w-full table-fixed border-collapse text-left text-xs"
                        >
                            <thead className="text-[11px] tracking-wide text-auth-muted uppercase">
                                <tr>
                                    <th scope="col" className="rounded-ss-xl px-2 py-3 font-bold sm:px-4 md:w-[37%]">
                                        {t('workspace.fileName')}
                                    </th>
                                    <th scope="col" className="hidden w-[22%] px-2 py-3 font-bold md:table-cell">
                                        {t('workspace.fileAccount')}
                                    </th>
                                    <th scope="col" className="hidden w-[17%] px-2 py-3 font-bold md:table-cell">
                                        {t('workspace.fileModified')}
                                    </th>
                                    <th scope="col" className="hidden w-[16%] px-2 py-3 font-bold md:table-cell">
                                        {t('workspace.fileSize')}
                                    </th>
                                    <th scope="col" className="w-10 rounded-se-xl py-3 sm:w-12 md:w-[8%]">
                                        <span className="sr-only">{t('workspace.fileActions')}</span>
                                    </th>
                                </tr>
                            </thead>
                            <tbody>
                                {recentFiles.map((file) => {
                                    const { icon, color } = fileStyles[file.kind];
                                    const modified = date.format(new Date(file.modified));
                                    const size = number.format(file.size) + ' ' + file.unit;
                                    return (
                                        <tr key={file.name} className="border-t border-auth-divider">
                                            <th scope="row" className="px-2 py-2.5 font-semibold sm:px-4">
                                                <div className="flex items-center gap-2.5">
                                                    <span
                                                        className={
                                                            'grid size-9 shrink-0 place-items-center rounded-lg ' +
                                                            color
                                                        }
                                                    >
                                                        <WorkspaceIcon name={icon} className="size-[18px]" />
                                                    </span>
                                                    <div className="min-w-0">
                                                        <div className="wrap-break-word">{file.name}</div>
                                                        <div className="mt-1 flex flex-wrap gap-x-2 gap-y-0.5 text-[11px] font-normal text-auth-muted md:hidden">
                                                            <span>
                                                                <span className="sr-only">
                                                                    {t('workspace.fileAccount')}:{' '}
                                                                </span>
                                                                {providerNames.google}
                                                            </span>
                                                            <span>
                                                                <span className="sr-only">
                                                                    {t('workspace.fileModified')}:{' '}
                                                                </span>
                                                                <time dateTime={file.modified}>{modified}</time>
                                                            </span>
                                                            <span>
                                                                <span className="sr-only">
                                                                    {t('workspace.fileSize')}:{' '}
                                                                </span>
                                                                {size}
                                                            </span>
                                                        </div>
                                                    </div>
                                                </div>
                                            </th>
                                            <td className="hidden px-2 py-2.5 text-auth-muted md:table-cell">
                                                <span className="inline-flex items-center gap-2">
                                                    <span
                                                        aria-hidden="true"
                                                        className="size-1.5 shrink-0 rounded-full bg-auth-provider-blue-text"
                                                    />
                                                    {providerNames.google}
                                                </span>
                                            </td>
                                            <td className="hidden px-2 py-2.5 text-auth-muted tabular-nums md:table-cell">
                                                <time dateTime={file.modified}>{modified}</time>
                                            </td>
                                            <td className="hidden px-2 py-2.5 text-auth-muted tabular-nums md:table-cell">
                                                {size}
                                            </td>
                                            <td className="text-center">
                                                <Button
                                                    isIconOnly
                                                    isDisabled
                                                    variant="ghost"
                                                    aria-label={t('workspace.fileActions') + ': ' + file.name}
                                                    aria-describedby={unavailableId}
                                                    className="size-8 min-w-0 p-0 text-auth-muted"
                                                >
                                                    <WorkspaceIcon name="more" />
                                                </Button>
                                            </td>
                                        </tr>
                                    );
                                })}
                            </tbody>
                        </table>
                    </Card>
                </section>

                <footer className="flex flex-wrap justify-between gap-x-6 gap-y-2 border-t border-auth-divider pt-4 text-[11px] text-auth-muted">
                    <span>{t('workspace.footerTagline')}</span>
                    <span>{t('workspace.footerSample')}</span>
                </footer>
            </div>
        </WorkspaceLayout>
    );
}

function StorageBar({ label, value, provider }: { label: string; value: number; provider?: SampleCloud['provider'] }) {
    return (
        <ProgressBar aria-label={label} value={value * 100}>
            <ProgressBar.Track
                className={provider ? 'h-1 rounded-full bg-auth-divider' : 'h-1.5 rounded-full bg-auth-divider'}
            >
                <ProgressBar.Fill
                    className={`rounded-full ${provider ? providerColors[provider].progress : 'bg-auth-accent'}`}
                />
            </ProgressBar.Track>
        </ProgressBar>
    );
}
