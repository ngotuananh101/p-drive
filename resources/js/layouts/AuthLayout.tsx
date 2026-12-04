import { Chip, Toast } from '@heroui/react';
import { type ReactNode } from 'react';

import { LanguageToggle } from '../components/LanguageToggle';
import { useAppLanguage } from '../i18n';
import { ThemeToggle } from '../components/ThemeToggle';
import { useTheme } from '../hooks/useTheme';

interface AuthLayoutProps {
    children: ReactNode;
}

const icons = {
    cloud: <path d="M7 18a5 5 0 1 1 1.4-9.8 6 6 0 0 1 11.1 2A4 4 0 0 1 18 18Z" />,
    shield: <path d="M12 22s8-3 8-10V6l-8-4-8 4v6c0 7 8 10 8 10Zm-3-10 2 2 4-4" />,
};

function Icon({ name, className }: { name: keyof typeof icons; className: string }) {
    return (
        <svg
            className={className}
            viewBox="0 0 24 24"
            fill="none"
            stroke="currentColor"
            strokeWidth="1.7"
            strokeLinecap="round"
            strokeLinejoin="round"
            aria-hidden="true"
        >
            {icons[name]}
        </svg>
    );
}

const toolbarButtonClasses =
    'h-9 w-auto min-w-9 cursor-pointer gap-1.5 rounded-lg px-2 text-xs font-bold text-auth-muted data-[hovered]:bg-auth-accent-soft data-[hovered]:text-auth-text focus-visible:ring-0 focus-visible:ring-offset-0 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-auth-focus focus-visible:outline-solid';

export function AuthLayout({ children }: AuthLayoutProps) {
    const { language, t, toggleLanguage } = useAppLanguage();
    const { theme, toggleTheme } = useTheme();

    return (
        <div
            className="relative isolate grid min-h-svh grid-cols-[minmax(0,1fr)_auto] grid-rows-[auto_minmax(0,1fr)_auto] bg-auth-bg font-[family-name:ui-sans-serif,system-ui,sans-serif] text-auth-text min-[851px]:grid-cols-[minmax(0,46fr)_minmax(0,54fr)] min-[851px]:grid-rows-[85px_minmax(0,1fr)_auto]"
            data-auth-theme={theme}
            data-theme={theme}
            lang={language}
        >
            <div
                aria-hidden="true"
                className="pointer-events-none absolute inset-y-0 right-[54%] left-0 -z-10 hidden border-r border-auth-panel-line bg-auth-panel bg-[radial-gradient(ellipse_300px_215px_at_100%_26%,var(--auth-panel-glow),transparent),radial-gradient(circle_at_20px_calc(100%_+_50px),transparent_189px,var(--auth-panel-line)_190px,transparent_191px)] min-[851px]:block"
            />
            <header className="col-start-1 row-start-1 mx-auth-gutter my-[18px] flex items-center gap-2.5 self-center text-[22px] font-[750] tracking-[-0.035em] max-[441px]:mr-0 max-[441px]:ml-4 min-[851px]:mt-9 min-[851px]:mb-0 min-[851px]:self-start">
                <span className="grid size-[35px] shrink-0 place-items-center rounded-[10px] bg-auth-brand text-white">
                    <Icon name="cloud" className="size-[23px]" />
                </span>
                pDrive
            </header>

            <div className="col-start-2 row-start-1 mr-[calc(var(--auth-gutter)-8px)] ml-auth-gutter flex items-center gap-2.5 self-center justify-self-end max-[441px]:mr-3 max-[441px]:ml-0 max-[441px]:gap-1">
                <Chip className="block rounded-[7px] bg-auth-badge-bg px-2.5 py-[7px] text-center text-[10px] leading-normal font-bold tracking-[0.055em] text-auth-badge-text uppercase max-[441px]:p-1.5 max-[441px]:text-[9px] max-[341px]:hidden">
                    {t('auth.preview')}
                </Chip>
                <ThemeToggle
                    dark={theme === 'dark'}
                    label={t(theme === 'light' ? 'common.dark' : 'common.light')}
                    onPress={toggleTheme}
                    className={toolbarButtonClasses}
                />
                <LanguageToggle
                    language={language}
                    label={t('common.switchLanguage')}
                    onPress={toggleLanguage}
                    className={toolbarButtonClasses}
                />
            </div>

            <Toast.Provider placement="top" />
            <main className="col-span-full row-start-2 grid min-w-0 place-items-center px-auth-gutter pt-11 pb-[54px] min-[851px]:col-span-1 min-[851px]:col-start-2 min-[851px]:pt-6 min-[851px]:pb-[94px]">
                <div className="w-full min-w-0 max-w-[420px]">{children}</div>
            </main>

            <aside
                className="col-span-full row-start-3 grid min-w-0 place-items-center px-auth-gutter py-[42px] max-[851px]:border-t max-[851px]:border-auth-panel-line max-[851px]:bg-auth-panel max-[851px]:bg-[radial-gradient(ellipse_at_100%_15%,var(--auth-panel-glow),transparent_65%)] min-[851px]:col-span-1 min-[851px]:col-start-1 min-[851px]:row-start-2 min-[851px]:pt-6 min-[851px]:pb-12"
                aria-labelledby="pdrive-auth-story-title"
            >
                <div className="w-full min-w-0 max-w-[430px]">
                    <p className="mb-[21px] flex items-center gap-2 text-[11px] font-[750] tracking-[0.14em] text-auth-accent uppercase before:h-0.5 before:w-[22px] before:bg-current">
                        {t('auth.kicker')}
                    </p>
                    <h2
                        className="mb-[15px] text-[clamp(32px,7vw,46px)] leading-[1.13] font-[750] tracking-[-0.038em] min-[851px]:text-[clamp(35px,3.62vw,52px)]"
                        id="pdrive-auth-story-title"
                    >
                        {t('landing.titleLine1')}
                        <br />
                        {t('landing.titleLine2')}
                    </h2>
                    <p className="max-w-[380px] text-[15px] leading-[1.6] text-auth-subtle">{t('landing.intro')}</p>
                </div>
            </aside>

            <p className="col-start-1 row-start-3 mx-auth-gutter mb-9 hidden items-center gap-[7px] self-end text-xs leading-normal text-auth-subtle min-[851px]:flex">
                <Icon name="shield" className="size-[17px] shrink-0" />
                {t('auth.tagline')}
            </p>
        </div>
    );
}
