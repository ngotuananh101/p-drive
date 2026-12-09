import { FilePreview, FilePreviewAppearance, FilePreviewOption } from '@ngotuananh2101/react-file-preview';
import { useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react';
import { useTranslation } from 'react-i18next';
import type { PreviewResult } from './filePreview';

export type PreviewState = PreviewResult | { status: 'loading' };

const useIsomorphicLayoutEffect = typeof window === 'undefined' ? useEffect : useLayoutEffect;

export function createPreviewAppearance(height: number, downloadLabel: string) {
    return new FilePreviewAppearance({
        common: {
            fallback: {
                align: 'center',
                style: { color: 'var(--auth-muted)', padding: '1.5rem' },
            },
            download: {
                label: downloadLabel,
                style: {
                    display: 'inline-flex',
                    alignItems: 'center',
                    justifyContent: 'center',
                    height: '2rem',
                    padding: '0 0.625rem',
                    border: '1px solid var(--auth-divider)',
                    borderRadius: 'var(--auth-radius)',
                    backgroundColor: 'var(--auth-surface)',
                    color: 'var(--auth-text)',
                    fontSize: '0.75rem',
                    fontWeight: 600,
                    textDecoration: 'none',
                },
            },
            ...(height > 0
                ? {
                      source: { height: `${height}px` },
                      preview: { height: `${height}px`, padding: 0 },
                  }
                : {}),
        },
    });
}

export function fitPreviewHeight(measured: number, parent: number) {
    if (!Number.isFinite(measured) || !Number.isFinite(parent)) return 0;
    return Math.max(0, Math.floor(Math.min(measured, parent)));
}

export function nextPreviewHeight(current: number, measured: number) {
    return Math.abs(current - measured) < 1 ? current : measured;
}

function usePreviewHeight(enabled: boolean) {
    const host = useRef<HTMLDivElement>(null);
    const [height, setHeight] = useState(0);

    useIsomorphicLayoutEffect(() => {
        if (!enabled) return;

        const node = host.current;
        if (!node) return;
        const parent = node.parentElement;

        const update = (measured: number, available: number) => {
            const next = fitPreviewHeight(measured, available);
            setHeight((current) => nextPreviewHeight(current, next));
        };
        const measure = () => ({
            measured: node.getBoundingClientRect().height,
            available: parent?.getBoundingClientRect().height ?? node.getBoundingClientRect().height,
        });

        const initial = measure();
        update(initial.measured, initial.available);

        if (typeof ResizeObserver === 'undefined') return;

        let active = true;
        let measured = initial.measured;
        let available = initial.available;
        const observer = new ResizeObserver((entries) => {
            if (!active) return;
            for (const entry of entries) {
                if (entry.target === node) measured = entry.contentRect.height;
                if (entry.target === parent) available = entry.contentRect.height;
            }
            update(measured, available);
        });
        observer.observe(node);
        if (parent) observer.observe(parent);

        return () => {
            active = false;
            observer.disconnect();
        };
    }, [enabled]);

    return [host, enabled ? height : 0] as const;
}

export function FilePreviewSurface({
    preview,
    file,
    theme,
}: {
    preview: PreviewState;
    file: { name: string };
    theme: 'light' | 'dark';
}) {
    const { t } = useTranslation();
    const [host, height] = usePreviewHeight(preview.status === 'ready');
    const downloadLabel = t('filePreview.download');
    const appearance = useMemo(() => createPreviewAppearance(height, downloadLabel), [height, downloadLabel]);
    const option = useMemo(
        () =>
            new FilePreviewOption({
                allowOfficeLinks: false,
                showErrorDetails: false,
                downloadFileName: file.name,
            }),
        [file.name],
    );

    if (preview.status === 'loading') {
        return (
            <p role="status" className="m-auto p-4 text-sm text-auth-muted">
                {t('filePreview.loading')}
            </p>
        );
    }
    if (preview.status === 'too_large') {
        return (
            <p role="status" className="m-auto max-w-md p-4 text-center text-sm text-auth-muted">
                {t('filePreview.tooLarge')}
            </p>
        );
    }
    if (preview.status === 'error') {
        return (
            <p role="alert" className="m-auto max-w-md p-4 text-center text-sm text-auth-muted">
                {t('filePreview.error')}
            </p>
        );
    }
    if (preview.status === 'aborted') {
        return null;
    }

    // Flex-bounded scroll container so the measured pane height cannot feed back into the host.
    return (
        <div ref={host} data-preview-surface="ready" className="min-h-0 w-full min-w-0 flex-1 overflow-auto">
            <FilePreview
                content={preview.blob}
                alt={t('filePreview.imageAlt', { name: file.name })}
                theme={theme}
                appearance={appearance}
                option={option}
            />
        </div>
    );
}
