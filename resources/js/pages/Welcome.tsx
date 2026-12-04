import { Head, Link as InertiaLink } from '@inertiajs/react';
import { useEffect, useRef, useState } from 'react';

import sky from '../../images/sky.webp';
import { LanguageToggle } from '../components/LanguageToggle';
import { useAppLanguage } from '../i18n';
import { ThemeToggle } from '../components/ThemeToggle';
import { useTheme } from '../hooks/useTheme';

interface Props {
    signedIn: boolean;
}

export default function Welcome({ signedIn }: Props) {
    const { theme, toggleTheme } = useTheme();
    const { language, t, toggleLanguage } = useAppLanguage();

    return (
        <>
            <Head title="pDrive" />
            <main
                data-auth-theme={theme}
                data-theme={theme}
                lang={language}
                className="relative isolate grid min-h-svh place-items-center overflow-hidden bg-auth-bg px-6 py-24 text-auth-text"
            >
                <Terrain />
                <div className="absolute top-6 right-6 z-20 flex items-center gap-2">
                    <LanguageToggle
                        language={language}
                        label={t('common.switchLanguage')}
                        onPress={toggleLanguage}
                        className="h-10 rounded-full border border-auth-border bg-auth-surface px-3 text-auth-text data-[hovered]:bg-auth-accent-soft focus-visible:outline-auth-focus"
                    />
                    <ThemeToggle
                        dark={theme === 'dark'}
                        label={t(theme === 'dark' ? 'common.light' : 'common.dark')}
                        onPress={toggleTheme}
                        className="size-10 rounded-full border border-auth-border bg-auth-surface text-auth-text data-[hovered]:bg-auth-accent-soft focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-auth-focus"
                    />
                    <InertiaLink
                        href={signedIn ? '/home' : '/login'}
                        className="button button--primary rounded-full bg-auth-accent px-5 text-auth-on-accent hover:bg-auth-accent-hover focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-auth-focus"
                    >
                        {t(signedIn ? 'common.openApp' : 'common.signIn')}
                    </InertiaLink>
                </div>
                <div className="relative z-10 flex max-w-3xl flex-col items-center gap-5 text-center">
                    <p className="rounded-full border border-auth-border/70 bg-auth-surface/75 px-4 py-1.5 text-xs font-bold tracking-[0.22em] text-auth-accent uppercase backdrop-blur-sm">
                        pDrive
                    </p>
                    <h1 className="text-5xl leading-[1.02] font-semibold tracking-tight text-auth-text sm:text-7xl lg:text-8xl">
                        {t('landing.titleLine1')}
                        <br />
                        {t('landing.titleLine2')}
                    </h1>
                    <p className="max-w-md text-balance text-base leading-relaxed font-medium text-auth-text sm:text-lg">
                        {t('landing.intro')}
                    </p>
                </div>
            </main>
        </>
    );
}

/** Draws the WebGPU terrain, keeping the sky image for browsers without WebGPU. */
function Terrain() {
    const canvas = useRef<HTMLCanvasElement>(null);
    const [rendering, setRendering] = useState(false);

    useEffect(() => {
        let stop: (() => void) | undefined;
        let cancelled = false;

        import('../welcome/terrain')
            .then(({ renderTerrain }) => renderTerrain(canvas.current!))
            .then((dispose) => {
                if (cancelled) return dispose();
                stop = dispose;
                setRendering(true);
            })
            .catch(() => undefined);

        return () => {
            cancelled = true;
            stop?.();
        };
    }, []);

    return (
        <>
            {!rendering && (
                <div
                    className="absolute inset-0 bg-cover bg-top bg-no-repeat opacity-20 grayscale"
                    style={{ backgroundImage: `url(${sky})` }}
                />
            )}
            <canvas ref={canvas} aria-hidden className="pointer-events-none absolute inset-0 size-full" />
        </>
    );
}
