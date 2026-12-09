import { renderToStaticMarkup } from 'react-dom/server';
import { beforeAll, expect, test, vi } from 'vitest';
import type { CSSProperties, ReactNode } from 'react';
import i18n from 'i18next';
import { FilePreview, FilePreviewOption } from '@ngotuananh2101/react-file-preview';
import '../../resources/js/i18n';

vi.mock('@heroui/react', async (importOriginal) => {
    const actual = await importOriginal<typeof import('@heroui/react')>();
    const Slot = ({ children }: { children?: ReactNode }) => <div>{children}</div>;
    const Dialog = ({
        children,
        className,
        style,
    }: {
        children?: ReactNode;
        className?: string;
        style?: CSSProperties;
    }) => (
        <div data-slot="modal-dialog" className={className} style={style}>
            {children}
        </div>
    );
    const Header = ({ children, className }: { children?: ReactNode; className?: string }) => (
        <div data-slot="modal-header" className={className}>
            {children}
        </div>
    );
    const Heading = ({ children, className }: { children?: ReactNode; className?: string }) => (
        <h2 className={className}>{children}</h2>
    );
    const Body = ({
        children,
        className,
        style,
    }: {
        children?: ReactNode;
        className?: string;
        style?: CSSProperties;
    }) => (
        <div data-slot="modal-body" className={className} style={style}>
            {children}
        </div>
    );
    const Footer = ({ children }: { children?: ReactNode }) => <div data-slot="modal-footer">{children}</div>;
    const Root = ({ children }: { children?: ReactNode }) => <div>{children}</div>;

    return {
        ...actual,
        Modal: Object.assign(Root, {
            Backdrop: Slot,
            Container: Slot,
            Dialog,
            Header,
            Heading,
            Body,
            Footer,
        }),
    };
});

import { FilePreviewDialog, PreviewActions, type PreviewState } from '../../resources/js/components/FilePreviewDialog';
import { createPreviewAppearance } from '../../resources/js/components/FilePreviewSurface';

const download = { href: '/clouds/7/items/11/download', download: 'report final.txt' };

beforeAll(async () => {
    await i18n.changeLanguage('en');
});

function actions(preview: PreviewState, fileDownload: typeof download | null = download) {
    return renderToStaticMarkup(
        <PreviewActions
            preview={preview}
            href="/c/7/items/11/viewer"
            download={fileDownload}
            retry={() => undefined}
            close={() => undefined}
        />,
    );
}

function openingTag(markup: string, marker: string) {
    const markerIndex = markup.indexOf(marker);
    if (markerIndex < 0) return '';
    const start = markup.lastIndexOf('<', markerIndex);
    const end = markup.indexOf('>', markerIndex);
    return start < 0 || end < 0 ? '' : markup.slice(start, end + 1);
}

function markedElement(markup: string, marker: string) {
    const markerIndex = markup.indexOf(marker);
    if (markerIndex < 0) return '';
    const start = markup.lastIndexOf('<', markerIndex);
    const name = markup.slice(start).match(/^<([a-z0-9-]+)/i)?.[1];
    if (!name) return '';
    const pattern = new RegExp(`<${name}\\b|</${name}>`, 'gi');
    pattern.lastIndex = start;
    let depth = 0;
    for (let match = pattern.exec(markup); match; match = pattern.exec(markup)) {
        depth += match[0].startsWith('</') ? -1 : 1;
        if (depth === 0) return markup.slice(start, pattern.lastIndex);
    }
    return markup.slice(start);
}

test('groups file actions and keeps an accessible icon-only close separate on error', () => {
    const markup = actions({ status: 'error' });
    const group = markedElement(markup, 'data-preview-actions="true"');
    const close = markedElement(markup, 'data-preview-close="true"');

    expect(group).toContain('>Try again<');
    expect(group).toContain('href="/clouds/7/items/11/download"');
    expect(group).toContain('download="report final.txt"');
    expect(group).toContain('aria-label="Download report final.txt"');
    expect(group).toContain('>Download<');
    expect(group).not.toContain('Open in new tab');
    expect(group).not.toContain('data-preview-close');
    expect(group).not.toContain('>Close<');
    expect(group.indexOf('>Try again<')).toBeLessThan(group.indexOf('>Download<'));

    const downloadTag = openingTag(group, 'href="/clouds/7/items/11/download"');
    expect(downloadTag).toContain('border-auth-divider');
    expect(downloadTag).toContain('bg-auth-surface');
    expect(group).toContain('min-w-0');
    expect(group).toContain('flex-wrap');
    expect(group).toContain('col-span-2');
    expect(group).toContain('row-start-2');
    expect(group).toContain('sm:col-start-2');
    expect(group).toContain('sm:row-start-1');
    expect(group).toContain('sm:justify-end');

    expect(close).toContain('aria-label="Close"');
    expect(close).toContain('<svg');
    expect(close).not.toContain('>Close<');
    expect(close).toContain('col-start-2');
    expect(close).toContain('row-start-1');
    expect(close).toContain('sm:col-start-3');
    expect(close).toContain('justify-self-end');
});

test('keeps state-dependent actions in the group and closes for every preview state', () => {
    const ready = actions({ status: 'ready', blob: new Blob(['x'], { type: 'image/png' }) });
    const readyGroup = markedElement(ready, 'data-preview-actions="true"');

    expect(readyGroup).toContain('>Download<');
    expect(readyGroup).toContain('>Open in new tab<');
    expect(readyGroup).not.toContain('Try again');
    expect(readyGroup).not.toContain('data-preview-close');
    expect(readyGroup.indexOf('>Download<')).toBeLessThan(readyGroup.indexOf('>Open in new tab<'));

    const openTag = openingTag(readyGroup, 'href="/c/7/items/11/viewer"');
    expect(openTag).toContain('border-auth-divider');
    expect(openTag).toContain('bg-auth-surface');
    expect(openTag).toContain('target="_blank"');
    expect(openTag).toContain('rel="noopener noreferrer"');
    expect(ready).toContain('data-preview-close');

    const tooLarge = actions({ status: 'too_large' });
    expect(markedElement(tooLarge, 'data-preview-actions="true"')).toContain('>Download<');
    expect(tooLarge).not.toContain('Open in new tab');
    expect(tooLarge).toContain('data-preview-close');

    const loading = actions({ status: 'loading' });
    const loadingGroup = markedElement(loading, 'data-preview-actions="true"');
    expect(loadingGroup).toContain('>Download<');
    expect(loadingGroup).not.toContain('Try again');
    expect(loadingGroup).not.toContain('Open in new tab');
    expect(loading).toContain('data-preview-close');
});

test('omits the action group entirely when there are no file actions', () => {
    const markup = actions({ status: 'loading' }, null);

    expect(markup).not.toContain('data-preview-actions');
    expect(markup).toContain('data-preview-close="true"');
    expect(markup).toContain('aria-label="Close"');
});

test('renders a full-height dialog with a responsive header grid and no footer', () => {
    const markup = renderToStaticMarkup(
        <FilePreviewDialog
            connection={7}
            file={{ id: 11, name: 'report final.txt' }}
            theme="light"
            close={() => undefined}
        />,
    );

    const dialogStart = markup.indexOf('data-slot="modal-dialog"');
    const headerStart = markup.indexOf('data-slot="modal-header"');
    const bodyStart = markup.indexOf('data-slot="modal-body"');

    expect(dialogStart).toBeGreaterThanOrEqual(0);
    expect(headerStart).toBeGreaterThan(dialogStart);
    expect(bodyStart).toBeGreaterThan(headerStart);
    expect(markup).not.toContain('data-slot="modal-footer"');

    const dialog = markup.slice(dialogStart, headerStart);
    expect(dialog).toContain('h-full');
    const dialogTag = markup.slice(dialogStart, markup.indexOf('>', dialogStart) + 1);
    expect(dialogTag).toContain('style="padding:0"');

    const header = markup.slice(headerStart, bodyStart);
    const headerTag = markup.slice(headerStart, markup.indexOf('>', headerStart) + 1);
    expect(headerTag).toContain('grid');
    expect(headerTag).toContain('grid-cols-[minmax(0,1fr)_auto]');
    expect(headerTag).toContain('sm:grid-cols-[minmax(0,1fr)_auto_auto]');
    expect(headerTag).toContain('items-start');
    expect(headerTag).toContain('sm:items-center');
    expect(headerTag).not.toContain('flex-col');
    expect(header).toContain('report final.txt');
    expect(header).toContain('data-preview-actions="true"');
    expect(header).toContain('data-preview-close="true"');
    expect(header).toContain('href="/clouds/7/items/11/download"');
    expect(header).not.toContain('>Close<');

    const title = markedElement(header, 'data-preview-title="true"');
    expect(title).toContain('min-w-0');
    expect(title).toContain('col-start-1');
    expect(title).toContain('row-start-1');

    const group = markedElement(header, 'data-preview-actions="true"');
    expect(group).toContain('col-span-2');
    expect(group).toContain('sm:col-span-1');
    expect(group).toContain('sm:col-start-2');
    expect(group).toContain('sm:row-start-1');
    expect(group).toContain('flex-wrap');

    const close = markedElement(header, 'data-preview-close="true"');
    expect(close).toContain('col-start-2');
    expect(close).toContain('row-start-1');
    expect(close).toContain('sm:col-start-3');
    expect(close).toContain('aria-label="Close"');

    const body = markup.slice(bodyStart);
    const bodyTag = markup.slice(bodyStart, markup.indexOf('>', bodyStart) + 1);
    expect(bodyTag).toContain('style="margin:0;padding:0;overflow:hidden"');
    expect(body).toContain('Loading preview');
    expect(body).toContain('flex-1');
    expect(body).not.toContain('max-w-4xl');
});

test('uses the installed renderer for local Blob previews and leaves BMP to download', () => {
    const image = renderToStaticMarkup(
        <FilePreview content={new Blob(['x'], { type: 'image/png' })} alt="report final.txt" theme="light" />,
    );
    expect(image).toContain('data-file-preview-theme="light"');
    expect(image).toContain('Preparing image');

    const text = renderToStaticMarkup(<FilePreview content={new Blob(['x'], { type: 'text/plain' })} theme="light" />);
    expect(text).toContain('Reading text');

    const bmp = renderToStaticMarkup(
        <FilePreview
            content={new Blob(['x'], { type: 'image/bmp' })}
            theme="light"
            appearance={createPreviewAppearance(512, 'Download')}
            option={new FilePreviewOption({ showErrorDetails: false, downloadFileName: 'report.bmp' })}
        />,
    );
    expect(bmp).toContain('MIME type not supported.');
    expect(bmp).not.toContain('MIME type:');
    expect(bmp).toContain('text-align:center');
    expect(bmp).toContain('var(--auth-muted)');
});
