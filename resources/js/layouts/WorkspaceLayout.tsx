import { Button, Chip, Drawer, Label, ProgressBar, Toast } from '@heroui/react';
import { type ReactNode, useEffect, useState } from 'react';

import { AccountMenu } from '../components/AccountMenu';
import { LanguageToggle } from '../components/LanguageToggle';
import { ThemeToggle } from '../components/ThemeToggle';
import { ProviderIcon, type SampleCloud, WorkspaceIcon, providerNames } from '../components/workspace';
import { useTheme } from '../hooks/useTheme';
import { useAppLanguage } from '../i18n';

interface WorkspaceLayoutProps {
    children: ReactNode;
    owner: { name: string };
    clouds: readonly SampleCloud[];
    used: number;
    capacity: number;
    onLogout: () => void;
    loggingOut: boolean;
}

interface SidebarProps extends Pick<WorkspaceLayoutProps, 'clouds' | 'used' | 'capacity'> {
    t: ReturnType<typeof useAppLanguage>['t'];
    language: ReturnType<typeof useAppLanguage>['language'];
    onNavigate?: () => void;
    closeControl?: ReactNode;
}

const navigation = [
    { key: 'workspace.overview', icon: 'grid', href: '#workspace-overview', current: true },
    { key: 'workspace.myFiles', icon: 'folder', href: '#workspace-recent', current: false },
    { key: 'workspace.cloudAccounts', icon: 'cloud', href: '#workspace-clouds', current: false },
] as const;

const focusClasses =
    'focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-auth-focus focus-visible:outline-solid';
const iconButtonClasses =
    'h-9 w-auto min-w-9 cursor-pointer gap-1.5 rounded-lg px-2 text-xs font-bold text-auth-muted hover:bg-auth-accent-soft hover:text-auth-text focus-visible:ring-0 focus-visible:ring-offset-0 ' +
    focusClasses;
const navRowClasses = 'flex min-h-[43px] w-full items-center justify-start gap-3 rounded-lg px-3 text-sm font-semibold';

function Wordmark({ compact = false }: { compact?: boolean }) {
    return (
        <span className="flex items-center gap-2.5 text-[22px] font-bold tracking-[-0.035em]">
            <span
                className={
                    'size-8 shrink-0 place-items-center rounded-[9px] bg-auth-brand text-white ' +
                    (compact ? 'hidden min-[360px]:grid' : 'grid')
                }
            >
                <WorkspaceIcon name="cloud" className="size-[22px]" />
            </span>
            pDrive
        </span>
    );
}

function WorkspaceSidebar({ clouds, used, capacity, t, language, onNavigate, closeControl }: SidebarProps) {
    const usage = capacity > 0 ? Math.min(100, Math.max(0, (used / capacity) * 100)) : 0;
    const percent = new Intl.NumberFormat(language, { style: 'percent' }).format(usage / 100);
    const number = new Intl.NumberFormat(language, { maximumFractionDigits: 1 });

    return (
        <div className="flex h-full min-h-0 flex-col">
            <div className="flex shrink-0 items-center justify-between px-6 pt-[21px] pb-5">
                <Wordmark />
                {closeControl}
            </div>

            <div className="flex min-h-0 grow touch-pan-y flex-col overflow-y-auto overscroll-contain px-4">
                <nav aria-label={t('workspace.navHeading')} className="pt-7">
                    <p className="px-2.5 pb-2.5 text-[10px] font-bold tracking-[0.1em] text-auth-muted uppercase">
                        {t('workspace.navHeading')}
                    </p>
                    <ul className="flex flex-col gap-[3px]">
                        {navigation.map(({ key, icon, href, current }) => (
                            <li key={key}>
                                <a
                                    href={href}
                                    aria-current={current ? 'page' : undefined}
                                    onClick={onNavigate}
                                    className={
                                        navRowClasses +
                                        ' ' +
                                        focusClasses +
                                        (current
                                            ? ' bg-auth-accent-soft text-auth-accent'
                                            : ' text-auth-muted hover:bg-auth-accent-soft hover:text-auth-text')
                                    }
                                >
                                    <WorkspaceIcon name={icon} className="size-[19px] shrink-0" />
                                    {t(key)}
                                </a>
                            </li>
                        ))}
                    </ul>
                </nav>

                <section className="mt-8 pb-6" aria-label={t('workspace.connectedClouds')}>
                    <div className="flex items-center justify-between gap-1 px-2.5">
                        <h2 className="text-[10px] font-bold tracking-[0.1em] text-auth-muted uppercase">
                            {t('workspace.connectedClouds')}
                        </h2>
                        <a
                            href="#workspace-clouds"
                            onClick={onNavigate}
                            className={
                                'rounded-sm py-1 text-[11px] font-semibold text-auth-muted hover:text-auth-accent ' +
                                focusClasses
                            }
                        >
                            {t('workspace.manage')}
                        </a>
                    </div>
                    <ul aria-label={t('workspace.sampleData')} className="mt-2 flex flex-col">
                        {clouds.map((cloud) => (
                            <li key={cloud.id} className="flex min-h-[54px] items-center gap-2.5 px-2">
                                <span className="shrink-0">
                                    <ProviderIcon provider={cloud.provider} size={31} />
                                </span>
                                <div className="min-w-0">
                                    <p className="truncate text-xs leading-5 font-bold">
                                        {providerNames[cloud.provider]}
                                    </p>
                                    <p
                                        title={cloud.account}
                                        className="truncate text-[11px] leading-[17px] text-auth-muted"
                                    >
                                        {cloud.account}
                                    </p>
                                </div>
                            </li>
                        ))}
                    </ul>
                    <p className="mt-2 px-2.5 text-[10px] font-semibold text-auth-muted">{t('workspace.sampleData')}</p>
                </section>

                <div className="mt-auto pt-4">
                    <div className="px-2.5 pb-5">
                        <ProgressBar value={usage} aria-valuetext={percent} className="gap-y-3">
                            <Label className="flex items-center gap-2 text-sm font-bold text-auth-text">
                                <WorkspaceIcon name="drive" className="size-4" />
                                {t('workspace.storage')}
                            </Label>
                            <ProgressBar.Output className="self-center text-[11px] font-normal text-auth-muted">
                                {percent}
                            </ProgressBar.Output>
                            <ProgressBar.Track className="h-1.5 rounded-full bg-auth-divider">
                                <ProgressBar.Fill className="rounded-full bg-auth-brand" />
                            </ProgressBar.Track>
                        </ProgressBar>
                        <p className="mt-2 text-[11px] text-auth-muted">
                            {t('workspace.storageAmount', {
                                used: number.format(used),
                                capacity: number.format(capacity),
                            })}
                        </p>
                    </div>
                    <div className="border-t border-auth-divider py-2">
                        <Button
                            type="button"
                            variant="ghost"
                            isDisabled
                            aria-label={t('workspace.settings') + ' — ' + t('workspace.unavailable')}
                            className={navRowClasses + ' text-auth-muted data-[disabled]:opacity-70'}
                        >
                            <WorkspaceIcon name="settings" className="size-[19px] shrink-0" />
                            {t('workspace.settings')}
                        </Button>
                    </div>
                </div>
            </div>
        </div>
    );
}

export function WorkspaceLayout({ children, owner, onLogout, loggingOut, ...sidebar }: WorkspaceLayoutProps) {
    const { language, t, toggleLanguage } = useAppLanguage();
    const { theme, toggleTheme } = useTheme();
    const [navigationOpen, setNavigationOpen] = useState(false);

    useEffect(() => {
        const desktop = window.matchMedia('(min-width: 64rem)');
        function closeOnDesktop() {
            if (desktop.matches) setNavigationOpen(false);
        }
        desktop.addEventListener('change', closeOnDesktop);
        return () => desktop.removeEventListener('change', closeOnDesktop);
    }, []);

    return (
        <div
            data-auth-theme={theme}
            data-theme={theme}
            lang={language}
            className="grid min-h-svh grid-cols-[minmax(0,1fr)] bg-workspace-canvas text-auth-text lg:grid-cols-[254px_minmax(0,1fr)]"
        >
            <aside className="sticky top-0 hidden h-svh self-start overflow-hidden border-r border-auth-divider bg-auth-bg lg:block">
                <WorkspaceSidebar {...sidebar} t={t} language={language} />
            </aside>

            <div className="min-w-0">
                <header className="flex min-h-[70px] items-center justify-between gap-2 border-b border-auth-divider bg-auth-bg px-4 sm:px-6 xl:px-[38px]">
                    <div className="flex min-w-0 items-center gap-1.5 lg:hidden">
                        <Drawer isOpen={navigationOpen} onOpenChange={setNavigationOpen}>
                            <Drawer.Trigger
                                type="button"
                                aria-label={t('workspace.openNavigation')}
                                className={iconButtonClasses + ' -ml-2 grid place-items-center'}
                            >
                                <WorkspaceIcon name="menu" className="size-5" />
                            </Drawer.Trigger>
                            <Drawer.Backdrop>
                                <Drawer.Content placement="left">
                                    <Drawer.Dialog
                                        aria-label={t('workspace.navHeading')}
                                        data-auth-theme={theme}
                                        data-theme={theme}
                                        lang={language}
                                        className="w-[300px] bg-auth-bg p-0 text-auth-text sm:w-[300px]"
                                    >
                                        <WorkspaceSidebar
                                            {...sidebar}
                                            t={t}
                                            language={language}
                                            onNavigate={() => setNavigationOpen(false)}
                                            closeControl={
                                                <Drawer.CloseTrigger
                                                    aria-label={t('workspace.closeNavigation')}
                                                    className={iconButtonClasses + ' static grid place-items-center'}
                                                >
                                                    <WorkspaceIcon name="close" className="size-5" />
                                                </Drawer.CloseTrigger>
                                            }
                                        />
                                    </Drawer.Dialog>
                                </Drawer.Content>
                            </Drawer.Backdrop>
                        </Drawer>
                        <Wordmark compact />
                    </div>

                    <div className="hidden items-center gap-3.5 text-sm lg:flex">
                        <span className="text-auth-muted">pDrive</span>
                        <WorkspaceIcon name="chevron" className="size-3.5 text-auth-muted" />
                        <span className="text-[13px] font-bold">{t('workspace.overview')}</span>
                    </div>

                    <div className="flex shrink-0 items-center gap-1.5 sm:gap-2.5">
                        <Chip className="flex h-auto items-center gap-1 rounded-md bg-auth-badge-bg px-1.5 py-1.5 text-[9px] font-bold tracking-[0.055em] whitespace-nowrap text-auth-badge-text uppercase sm:px-2 sm:text-[10px]">
                            <span aria-hidden="true" className="size-1 rounded-full bg-current" />
                            {t('workspace.sampleData')}
                        </Chip>
                        <ThemeToggle
                            dark={theme === 'dark'}
                            label={t(theme === 'light' ? 'common.dark' : 'common.light')}
                            onPress={toggleTheme}
                            className={iconButtonClasses}
                        />
                        <LanguageToggle
                            language={language}
                            label={t('common.switchLanguage')}
                            onPress={toggleLanguage}
                            className={
                                iconButtonClasses +
                                ' gap-1 pr-2.5 after:size-1.5 after:rotate-45 after:border-r after:border-b after:border-current [&>svg]:hidden'
                            }
                        />
                        <AccountMenu name={owner.name} theme={theme} onLogout={onLogout} loggingOut={loggingOut} />
                    </div>
                </header>

                <Toast.Provider placement="top" />
                <main id="workspace-overview" className="min-w-0 px-4 sm:px-6 xl:px-[38px]">
                    {children}
                </main>
            </div>
        </div>
    );
}
