import { renderToStaticMarkup } from 'react-dom/server';
import { beforeAll, expect, test, vi } from 'vitest';
import i18n from 'i18next';
import type { FilePreviewProps } from '@ngotuananh2101/react-file-preview';
import '../../resources/js/i18n';

vi.mock('@ngotuananh2101/react-file-preview', async (importOriginal) => {
    const actual = await importOriginal<typeof import('@ngotuananh2101/react-file-preview')>();

    return {
        ...actual,
        FilePreview: (props: FilePreviewProps) => {
            const { content, appearance, option } = props;
            const settings = appearance?.resolve('light') ?? {};
            const legacyProps = ['downloadFileName', 'showErrorDetails', 'allowOfficeLinks'].filter(
                (key) => key in props,
            );

            return (
                <div
                    data-mock-file-preview="true"
                    data-blob={content instanceof Blob ? content.type : ''}
                    data-source-height={settings.source?.height ?? ''}
                    data-preview-height={settings.preview?.height ?? ''}
                    data-preview-padding={settings.preview?.padding ?? ''}
                    data-fallback-align={settings.fallback?.align ?? ''}
                    data-fallback-color={settings.fallback?.style?.color ?? ''}
                    data-download-label={settings.download?.label ?? ''}
                    data-download-background={settings.download?.style?.backgroundColor ?? ''}
                    data-download-color={settings.download?.style?.color ?? ''}
                    data-download-border={settings.download?.style?.border ?? ''}
                    data-download-radius={settings.download?.style?.borderRadius ?? ''}
                    data-option-instance={option instanceof actual.FilePreviewOption ? 'true' : 'false'}
                    data-option-download-file-name={option?.downloadFileName ?? ''}
                    data-option-show-error-details={String(option?.showErrorDetails)}
                    data-option-allow-office-links={String(option?.allowOfficeLinks)}
                    data-legacy-props={legacyProps.join(',')}
                />
            );
        },
    };
});

import {
    FilePreviewSurface,
    createPreviewAppearance,
    fitPreviewHeight,
    nextPreviewHeight,
} from '../../resources/js/components/FilePreviewSurface';

beforeAll(async () => {
    await i18n.changeLanguage('en');
});

test('maps a measured height to source and preview appearance with no padding', () => {
    const settings = createPreviewAppearance(512, 'Tải xuống').resolve('light');

    expect(settings.source?.height).toBe('512px');
    expect(settings.preview?.height).toBe('512px');
    expect(settings.preview?.padding).toBe(0);
    expect(settings.fallback?.align).toBe('center');
    expect(settings.fallback?.style?.color).toBe('var(--auth-muted)');
    expect(settings.download?.label).toBe('Tải xuống');
    expect(settings.download?.style?.backgroundColor).toBe('var(--auth-surface)');
    expect(settings.download?.style?.color).toBe('var(--auth-text)');
    expect(settings.download?.style?.border).toContain('var(--auth-divider)');
    expect(settings.download?.style?.borderRadius).toBe('var(--auth-radius)');
});

test('keeps fallback styling available before a height is measured', () => {
    const settings = createPreviewAppearance(0, 'Download').resolve('light');

    expect(settings.source?.height).toBeUndefined();
    expect(settings.preview?.height).toBeUndefined();
    expect(settings.fallback?.align).toBe('center');
    expect(settings.download?.label).toBe('Download');
});

test('localizes the fallback download label for the active language', async () => {
    await i18n.changeLanguage('vi');
    try {
        const markup = renderToStaticMarkup(
            <FilePreviewSurface
                preview={{ status: 'ready', blob: new Blob(['x'], { type: 'image/png' }) }}
                file={{ name: 'report.png' }}
                theme="light"
            />,
        );

        expect(markup).toContain('data-download-label="Tải xuống"');
    } finally {
        await i18n.changeLanguage('en');
    }
});

test('bounds measured height to the parent', () => {
    expect(fitPreviewHeight(720, 480)).toBe(480);
    expect(fitPreviewHeight(480.9, 481)).toBe(480);
    expect(fitPreviewHeight(480, 0)).toBe(0);
    expect(fitPreviewHeight(0, 480)).toBe(0);
    expect(fitPreviewHeight(Number.NaN, 480)).toBe(0);
});

test('keeps the previous height for subpixel observer churn', () => {
    expect(nextPreviewHeight(480, 480.4)).toBe(480);
    expect(nextPreviewHeight(480, 481)).toBe(481);
});

test('fills the body without ready padding or centering and keeps the Blob with the sole renderer', () => {
    const markup = renderToStaticMarkup(
        <FilePreviewSurface
            preview={{ status: 'ready', blob: new Blob(['x'], { type: 'image/png' }) }}
            file={{ name: 'report.png' }}
            theme="light"
        />,
    );

    const start = markup.indexOf('data-preview-surface="ready"');
    expect(start).toBeGreaterThanOrEqual(0);
    const ready = markup.slice(start);
    const openingTag = ready.slice(0, ready.indexOf('>') + 1);

    expect(openingTag).toContain('flex-1');
    expect(openingTag).toContain('min-h-0');
    expect(openingTag).toContain('overflow-auto');
    expect(openingTag).not.toContain('p-3');
    expect(openingTag).not.toContain('sm:p-4');
    expect(openingTag).not.toContain('items-center');
    expect(openingTag).not.toContain('justify-center');

    expect(ready.match(/data-mock-file-preview/g)).toHaveLength(1);
    expect(ready).toContain('data-blob="image/png"');
    expect(ready).toContain('data-fallback-align="center"');
    expect(ready).toContain('data-fallback-color="var(--auth-muted)"');
    expect(ready).toContain('data-download-label="Download"');
    expect(ready).toContain('data-download-background="var(--auth-surface)"');
    expect(ready).toContain('data-download-color="var(--auth-text)"');
    expect(ready).toContain('data-download-border="1px solid var(--auth-divider)"');
    expect(ready).toContain('data-download-radius="var(--auth-radius)"');
    expect(ready).not.toContain('<img');
    expect(ready).not.toContain('<pre');
});

test('passes behavior through FilePreviewOption with Office links off, errors hidden, and the original filename', () => {
    const markup = renderToStaticMarkup(
        <FilePreviewSurface
            preview={{ status: 'ready', blob: new Blob(['x'], { type: 'image/png' }) }}
            file={{ name: 'report.png' }}
            theme="light"
        />,
    );

    expect(markup).toContain('data-option-instance="true"');
    expect(markup).toContain('data-option-download-file-name="report.png"');
    expect(markup).toContain('data-option-show-error-details="false"');
    expect(markup).toContain('data-option-allow-office-links="false"');
    expect(markup).toContain('data-legacy-props=""');
    expect(markup).toContain('data-blob="image/png"');
});
