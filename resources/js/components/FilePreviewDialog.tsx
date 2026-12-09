import { Button, Modal } from '@heroui/react';
import { useEffect, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { FilePreviewSurface, type PreviewState } from './FilePreviewSurface';
import { downloadLink, loadPreview, viewerHref, type DownloadLink } from './filePreview';
import { WorkspaceIcon } from './workspace';

type File = { id: number; name: string };

export type { PreviewState } from './FilePreviewSurface';

const headerAction =
    'inline-flex h-8 items-center justify-center gap-1 rounded-auth border border-auth-divider bg-auth-surface px-2.5 text-xs font-semibold whitespace-nowrap text-auth-text hover:bg-auth-bg';

export function PreviewActions({
    preview,
    href,
    download,
    retry,
    close,
}: {
    preview: PreviewState;
    href: string;
    download: DownloadLink | null;
    retry: () => void;
    close: () => void;
}) {
    const { t } = useTranslation();
    const canOpenNewTab = preview.status === 'ready';
    const hasActions = preview.status === 'error' || download !== null || canOpenNewTab;

    return (
        <>
            {hasActions && (
                <div
                    data-preview-actions="true"
                    className="col-span-2 col-start-1 row-start-2 flex min-w-0 flex-wrap items-center gap-1.5 sm:col-span-1 sm:col-start-2 sm:row-start-1 sm:justify-end"
                >
                    {preview.status === 'error' && (
                        <Button size="sm" variant="secondary" className={headerAction} onPress={retry}>
                            {t('filePreview.retry')}
                        </Button>
                    )}
                    {download && (
                        <a
                            href={download.href}
                            download={download.download}
                            aria-label={t('workspace.downloadFile', { name: download.download })}
                            className={headerAction}
                        >
                            <WorkspaceIcon name="upload" className="size-3.5 rotate-180" />
                            {t('filePreview.download')}
                        </a>
                    )}
                    {canOpenNewTab && (
                        <a href={href} target="_blank" rel="noopener noreferrer" className={headerAction}>
                            <WorkspaceIcon name="arrow" className="size-3.5" />
                            {t('filePreview.openNewTab')}
                        </a>
                    )}
                </div>
            )}
            <div
                data-preview-close="true"
                className="col-start-2 row-start-1 justify-self-end self-start sm:col-start-3 sm:self-center"
            >
                <Button
                    isIconOnly
                    variant="ghost"
                    aria-label={t('filePreview.close')}
                    onPress={close}
                    className="size-8 min-w-0 text-auth-muted"
                >
                    <WorkspaceIcon name="close" />
                </Button>
            </div>
        </>
    );
}

export function FilePreviewDialog({
    connection,
    file,
    theme,
    close,
}: {
    connection: number;
    file: File;
    theme: 'light' | 'dark';
    close: () => void;
}) {
    const { t } = useTranslation();
    const [attempt, setAttempt] = useState(0);
    const [preview, setPreview] = useState<PreviewState>({ status: 'loading' });
    const download = downloadLink(connection, { ...file, kind: 'file' });
    const href = viewerHref(connection, file.id);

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
    }, [connection, file.id, attempt]);

    return (
        <Modal
            isOpen
            onOpenChange={(open) => {
                if (!open) close();
            }}
        >
            <Modal.Backdrop>
                <Modal.Container size="full" placement="center" scroll="inside">
                    <Modal.Dialog
                        data-theme={theme}
                        data-auth-theme={theme}
                        style={{ padding: 0 }}
                        className="flex h-full max-h-none w-full max-w-none flex-col rounded-none border-0 bg-auth-surface text-auth-text"
                    >
                        <Modal.Header className="grid min-w-0 grid-cols-[minmax(0,1fr)_auto] items-start gap-x-3 gap-y-2 border-b border-auth-divider px-3 py-2.5 sm:grid-cols-[minmax(0,1fr)_auto_auto] sm:items-center sm:gap-x-4 sm:px-4">
                            <div data-preview-title="true" className="col-start-1 row-start-1 grid min-w-0 gap-0.5">
                                <p className="text-[10px] font-bold tracking-widest text-auth-muted uppercase">
                                    {t('filePreview.title')}
                                </p>
                                <Modal.Heading className="min-w-0 text-base leading-snug font-semibold wrap-anywhere">
                                    {file.name}
                                </Modal.Heading>
                            </div>
                            <PreviewActions
                                preview={preview}
                                href={href}
                                download={download}
                                retry={() => setAttempt((value) => value + 1)}
                                close={close}
                            />
                        </Modal.Header>
                        <Modal.Body
                            aria-busy={preview.status === 'loading'}
                            data-preview-body="true"
                            style={{ margin: 0, padding: 0, overflow: 'hidden' }}
                            className="flex min-h-0 flex-1 flex-col overflow-hidden bg-auth-bg"
                        >
                            <FilePreviewSurface preview={preview} file={file} theme={theme} />
                        </Modal.Body>
                    </Modal.Dialog>
                </Modal.Container>
            </Modal.Backdrop>
        </Modal>
    );
}
