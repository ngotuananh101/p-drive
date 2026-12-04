import { Button, Drawer, Toast } from '@heroui/react';
import { type ReactNode, useEffect, useState } from 'react';

import { AccountMenu } from '../components/AccountMenu';
import { LanguageToggle } from '../components/LanguageToggle';
import { ThemeToggle } from '../components/ThemeToggle';
import { ProviderIcon, type CloudConnection, WorkspaceIcon, providerNames } from '../components/workspace';
import type { useTheme } from '../hooks/useTheme';
import { useAppLanguage } from '../i18n';

interface WorkspaceLayoutProps extends ReturnType<typeof useTheme> {
    children: ReactNode;
    owner: { name: string };
    clouds: readonly CloudConnection[];
    selectedCloud: CloudConnection | null;
    onSelectCloud: (id: number | null) => void;
    onLogout: () => void;
    loggingOut: boolean;
}

interface SidebarProps extends Pick<WorkspaceLayoutProps, 'clouds' | 'selectedCloud' | 'onSelectCloud'> {
    t: ReturnType<typeof useAppLanguage>['t'];
    onNavigate?: () => void;
    closeControl?: ReactNode;
}

const focusClasses =
    'focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-auth-focus focus-visible:outline-solid';
const iconButtonClasses =
    'h-9 w-auto min-w-9 cursor-pointer gap-1.5 rounded-auth px-2 text-xs font-bold text-auth-muted hover:bg-auth-accent-soft hover:text-auth-text focus-visible:ring-0 focus-visible:ring-offset-0 ' +
    focusClasses;
const navRowClasses =
    'flex min-h-[43px] w-full items-center justify-start gap-3 rounded-auth px-3 text-sm font-semibold';

function Wordmark({ compact = false }: { compact?: boolean }) {
    return (
        <span className="flex items-center gap-2.5 text-[22px] font-bold tracking-[-0.035em]">
            <span
                className={
                    'size-8 shrink-0 place-items-center rounded-auth bg-auth-brand text-white ' +
                    (compact ? 'hidden min-[360px]:grid' : 'grid')
                }
            >
                <WorkspaceIcon name="cloud" className="size-[22px]" />
            </span>
            pDrive
        </span>
    );
}

function WorkspaceSidebar({ clouds, selectedCloud, onSelectCloud, t, onNavigate, closeControl }: SidebarProps) {
    function selectConnection(id: number | null) {
        onSelectCloud(id);
        onNavigate?.();
    }

    return (
        <div className="flex h-full min-h-0 flex-col">
            <div className="flex shrink-0 items-center justify-between px-6 pt-[21px] pb-5">
                <Wordmark />
                {closeControl}
            </div>

            <nav
                aria-label={t('workspace.navHeading')}
                className="min-h-0 grow touch-pan-y overflow-y-auto overscroll-contain px-4 pt-7 pb-6"
            >
                <p className="px-2.5 pb-2.5 text-[10px] font-bold tracking-[0.1em] text-auth-muted uppercase">
                    {t('workspace.navHeading')}
                </p>
                <Button
                    type="button"
                    variant="ghost"
                    aria-current={selectedCloud ? undefined : 'page'}
                    onPress={() => selectConnection(null)}
                    className={navClasses(!selectedCloud)}
                >
                    <WorkspaceIcon name="grid" className="size-[19px] shrink-0" />
                    {t('workspace.overview')}
                </Button>

                <section className="mt-8" aria-label={t('workspace.connectedClouds')}>
                    <h2 className="px-2.5 text-[10px] font-bold tracking-[0.1em] text-auth-muted uppercase">
                        {t('workspace.connectedClouds')}
                    </h2>
                    <ul className="mt-2 flex flex-col">
                        {clouds.map((cloud) => {
                            const current = selectedCloud?.id === cloud.id;
                            return (
                                <li key={cloud.id}>
                                    <Button
                                        type="button"
                                        variant="ghost"
                                        aria-current={current ? 'page' : undefined}
                                        onPress={() => selectConnection(cloud.id)}
                                        className={navClasses(current) + ' h-auto min-h-[54px] gap-2.5 px-2 text-left'}
                                    >
                                        <ProviderIcon provider={cloud.provider} size={31} />
                                        <span className="grid min-w-0">
                                            <span
                                                title={cloud.display_name}
                                                className="truncate text-xs leading-5 font-bold"
                                            >
                                                {cloud.display_name}
                                            </span>
                                            <span className="truncate text-[11px] leading-[17px] font-normal text-auth-muted">
                                                {providerNames[cloud.provider]}
                                            </span>
                                        </span>
                                    </Button>
                                </li>
                            );
                        })}
                    </ul>
                </section>
            </nav>
        </div>
    );
}

function navClasses(current: boolean) {
    return (
        navRowClasses +
        ' ' +
        focusClasses +
        (current
            ? ' bg-auth-accent-soft text-auth-accent'
            : ' text-auth-muted hover:bg-auth-accent-soft hover:text-auth-text')
    );
}

export function WorkspaceLayout({
    children,
    owner,
    onLogout,
    loggingOut,
    theme,
    toggleTheme,
    ...sidebar
}: WorkspaceLayoutProps) {
    const { language, t, toggleLanguage } = useAppLanguage();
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
                <WorkspaceSidebar {...sidebar} t={t} />
            </aside>

            <div className="flex min-w-0 flex-col">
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

                    <div className="hidden min-w-0 items-center gap-3.5 text-sm lg:flex">
                        <span className="text-auth-muted">pDrive</span>
                        <WorkspaceIcon name="chevron" className="size-3.5 shrink-0 text-auth-muted" />
                        <span className="truncate text-[13px] font-bold">
                            {sidebar.selectedCloud?.display_name ?? t('workspace.overview')}
                        </span>
                    </div>

                    <div className="flex shrink-0 items-center gap-1.5 sm:gap-2.5">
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
                <main id="workspace-overview" className="flex min-w-0 flex-1 flex-col px-4 sm:px-6 xl:px-[38px]">
                    {children}
                </main>
            </div>
        </div>
    );
}
