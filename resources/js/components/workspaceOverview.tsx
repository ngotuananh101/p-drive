import { Button, Card } from '@heroui/react';
import { useAppLanguage } from '../i18n';
import { ProviderIcon, WorkspaceIcon, type CloudConnection } from './workspace';

export type OverviewState = 'loading' | 'failed' | 'ready';

export type ConnectionSummary = {
    count: number | null;
    active: number;
    total: number;
    status: 'loading' | 'unavailable' | 'none' | 'allActive' | 'partial';
};

export function connectionSummary(clouds: readonly CloudConnection[], state: OverviewState): ConnectionSummary {
    if (state !== 'ready') {
        return {
            count: null,
            active: 0,
            total: 0,
            status: state === 'loading' ? 'loading' : 'unavailable',
        };
    }

    const total = clouds.length;
    const active = clouds.filter((cloud) => cloud.status === 'active').length;

    return {
        count: total,
        active,
        total,
        status: total === 0 ? 'none' : active === total ? 'allActive' : 'partial',
    };
}

const cardClass = 'min-w-0 rounded-workspace-panel border border-auth-divider bg-auth-surface text-auth-text shadow-sm';
const recentUnavailableId = 'workspace-recent-unavailable';

function connectionStatusText(summary: ConnectionSummary, t: ReturnType<typeof useAppLanguage>['t']): string {
    switch (summary.status) {
        case 'loading':
            return t('workspace.accountsLoading');
        case 'unavailable':
            return t('workspace.accountsUnavailable');
        case 'none':
            return t('workspace.noAccountsConnected');
        case 'allActive':
            return t('workspace.allAccountsActive');
        case 'partial':
            return t('workspace.accountsActiveOfTotal', { active: summary.active, total: summary.total });
    }
}

const statusTone: Record<ConnectionSummary['status'], string> = {
    loading: 'bg-auth-muted',
    unavailable: 'bg-red-500',
    none: 'bg-auth-muted',
    allActive: 'bg-emerald-500',
    partial: 'bg-amber-500',
};

export function OverviewCards({ clouds, state }: { clouds: readonly CloudConnection[]; state: OverviewState }) {
    const { t, language } = useAppLanguage();
    const number = new Intl.NumberFormat(language);
    const summary = connectionSummary(clouds, state);
    const statusText = connectionStatusText(summary, t);
    const count = summary.count === null ? null : number.format(summary.count);

    return (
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
                    <span aria-hidden="true">—</span>
                    <span className="sr-only">{t('workspace.storageUnavailable')}</span>
                </p>
                <p className="text-xs text-auth-muted">{t('workspace.storageUnavailable')}</p>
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
                <p className="text-[32px] leading-none font-bold tracking-tight tabular-nums">
                    {count ?? (
                        <>
                            <span aria-hidden="true">—</span>
                            <span className="sr-only">{statusText}</span>
                        </>
                    )}
                </p>
                <p className="flex items-center gap-2 text-xs text-auth-muted">
                    <span
                        aria-hidden="true"
                        className={'size-1.5 shrink-0 rounded-full ' + statusTone[summary.status]}
                    />
                    {statusText}
                </p>
                {state === 'ready' && clouds.length > 0 && (
                    <div aria-hidden="true" className="flex flex-wrap justify-end gap-1">
                        {clouds.map((cloud) => (
                            <ProviderIcon key={cloud.id} provider={cloud.provider} size="xs" />
                        ))}
                    </div>
                )}
            </Card>

            <Card className="gap-3 rounded-workspace-panel border border-transparent bg-auth-accent p-4 text-auth-on-accent shadow-sm sm:col-span-2 xl:col-span-1">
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
                    href="#workspace-clouds"
                    className="pdrive-button pdrive-button--text w-fit items-center gap-1.5 rounded-sm py-1 text-xs font-bold text-auth-on-accent hover:underline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-current"
                >
                    {t('workspace.browseClouds')} <WorkspaceIcon name="arrow" className="size-3.5" />
                </a>
            </Card>
        </div>
    );
}

export function RecentFiles() {
    const { t } = useAppLanguage();

    return (
        <section id="workspace-recent" aria-labelledby="workspace-recent-title" className="grid scroll-mt-24 gap-3">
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
                    aria-describedby={recentUnavailableId}
                    className="pdrive-button pdrive-button--text pdrive-button--compact h-8 shrink-0 gap-1 px-0 text-xs font-semibold"
                >
                    {t('workspace.viewAll')} <WorkspaceIcon name="chevron" />
                </Button>
                <p id={recentUnavailableId} className="sr-only">
                    {t('workspace.recentFilesUnavailable')}
                </p>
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
                        <tr className="border-t border-auth-divider">
                            <td colSpan={5} className="px-3 py-8 text-center text-auth-muted">
                                <p role="status">{t('workspace.recentFilesUnavailable')}</p>
                            </td>
                        </tr>
                    </tbody>
                </table>
            </Card>
        </section>
    );
}
