import { Button } from '@heroui/react';
import { Head, Link } from '@inertiajs/react';
import { useEffect, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { FilePreviewSurface, type PreviewState } from '../components/FilePreviewSurface';
import { ThemeToggle } from '../components/ThemeToggle';
import { downloadLink, loadPreview } from '../components/filePreview';
import { useTheme } from '../hooks/useTheme';

export default function CloudFileViewer({
    connection,
    file,
}: {
    connection: number;
    file: { id: number; name: string };
}) {
    const { t } = useTranslation();
    const { theme, toggleTheme } = useTheme();
    const [attempt, setAttempt] = useState(0);
    const [preview, setPreview] = useState<PreviewState>({ status: 'loading' });
    const download = downloadLink(connection, { ...file, kind: 'file' });

    useEffect(() => {
        const controller = new AbortController();
        let active = true;
        setPreview({ status: 'loading' });

        void loadPreview({ connection, itemID: file.id, signal: controller.signal }).then((result) => {
            if (!active || result.status === 'aborted') return;
            setPreview(result);
        });

        return () => {
            active = false;
            controller.abort();
        };
    }, [attempt, connection, file.id]);

    return (
        <div data-theme={theme} data-auth-theme={theme} className="flex min-h-svh flex-col bg-auth-bg text-auth-text">
            <Head title={file.name} />
            <header className="flex min-w-0 flex-wrap items-center gap-x-4 gap-y-2 border-b border-auth-divider bg-auth-surface px-3 py-2.5 sm:px-4">
                <div className="grid min-w-0 flex-1 gap-0.5">
                    <p className="text-[10px] font-bold tracking-widest text-auth-muted uppercase">
                        {t('filePreview.title')}
                    </p>
                    <h1 className="min-w-0 text-base leading-snug font-semibold wrap-anywhere">{file.name}</h1>
                </div>
                <div className="ml-auto flex shrink-0 items-center gap-1.5">
                    {preview.status === 'error' && (
                        <Button
                            size="sm"
                            variant="secondary"
                            className="pdrive-button pdrive-button--secondary pdrive-button--compact"
                            onPress={() => setAttempt((value) => value + 1)}
                        >
                            {t('filePreview.retry')}
                        </Button>
                    )}
                    {download && (
                        <a
                            href={download.href}
                            download={download.download}
                            aria-label={t('workspace.downloadFile', { name: download.download })}
                            className="pdrive-button pdrive-button--secondary pdrive-button--compact"
                        >
                            {t('filePreview.download')}
                        </a>
                    )}
                    <ThemeToggle
                        dark={theme === 'dark'}
                        label={t(theme === 'light' ? 'common.dark' : 'common.light')}
                        onPress={toggleTheme}
                        className="pdrive-button pdrive-button--ghost pdrive-button--icon pdrive-button--compact"
                    />
                    <Link
                        href={`/c/${connection}`}
                        className="pdrive-button pdrive-button--text h-8 px-2 text-xs hover:underline"
                    >
                        {t('filePreview.close')}
                    </Link>
                </div>
            </header>
            <main
                aria-busy={preview.status === 'loading'}
                className="flex min-h-0 flex-1 flex-col overflow-auto bg-auth-bg"
            >
                <FilePreviewSurface preview={preview} file={file} theme={theme} />
            </main>
        </div>
    );
}
