/// <reference types="node" />
import { existsSync, readFileSync } from 'node:fs';
import { renderToStaticMarkup } from 'react-dom/server';
import { beforeAll, expect, test } from 'vitest';
import i18n from 'i18next';
import '../../resources/js/i18n';
import { CloudConnectionDeleteForm } from '../../resources/js/components/CloudConnectionDelete';
import { PreviewActions, type PreviewState } from '../../resources/js/components/FilePreviewDialog';
import { FolderProgressNotice } from '../../resources/js/components/S3FolderProgress';
import type { CloudConnection } from '../../resources/js/components/workspace';

// Group A migration contract: app-owned controls on Overview, the cloud browser,
// the file preview and the cloud/file dialogs use the shared pdrive-* component
// classes from resources/css/app.css instead of local geometry/colour copies.
// Third-party renderer internals, menu primitives, native file/choice inputs and
// the landing/auth/layout scopes are intentionally untouched (see exceptions).
function source(path: string) {
    return readFileSync(new URL(`../../resources/js/${path}`, import.meta.url), 'utf8');
}

const home = source('pages/Home.tsx');
const overview = source('components/workspaceOverview.tsx');
const connect = source('components/CloudConnect.tsx');
const edit = source('components/CloudConnectionEdit.tsx');
const remove = source('components/CloudConnectionDelete.tsx');
const s3 = source('components/S3FileActions.tsx');
const progress = source('components/S3FolderProgress.tsx');
const preview = source('components/FilePreviewDialog.tsx');
const surface = source('components/FilePreviewSurface.tsx');

const groupA = { home, overview, connect, edit, remove, s3, progress, preview };

const connection: CloudConnection = { id: 12, provider: 's3', display_name: 'Team bucket', status: 'active' };

beforeAll(async () => {
    await i18n.changeLanguage('en');
});

function occurrences(text: string, needle: string) {
    return text.split(needle).length - 1;
}

function renderPreviewActions(previewState: PreviewState) {
    return renderToStaticMarkup(
        <PreviewActions
            preview={previewState}
            href="/c/7/items/11/viewer"
            download={{ href: '/clouds/7/items/11/download', download: 'report final.txt' }}
            retry={() => undefined}
            close={() => undefined}
        />,
    );
}

function openingTag(markup: string, marker: string) {
    const markerIndex = markup.indexOf(marker);
    expect(markerIndex, `expected ${marker}`).toBeGreaterThan(-1);
    const start = markup.lastIndexOf('<', markerIndex);
    const end = markup.indexOf('>', markerIndex);
    return markup.slice(start, end + 1);
}

test('drops the local workspace button module once call sites share the utilities', () => {
    expect(existsSync(new URL('../../resources/js/components/workspaceButtons.ts', import.meta.url))).toBe(false);

    for (const [name, text] of Object.entries(groupA)) {
        expect(text, `${name} must not import the retired local button classes`).not.toContain('workspaceButton');
    }
});

test('uses shared primary and secondary classes for the cloud browser header actions', () => {
    expect(home).toContain('className="pdrive-button pdrive-button--secondary"');
    expect(home).toContain('className="pdrive-button pdrive-button--primary"');
    expect(home).not.toContain('const fileOutline');
    expect(home).not.toContain('bg-auth-accent text-auth-on-accent hover:bg-auth-accent-hover');
});

test('keeps the cloud card hit area but paints it with the shared ghost row classes', () => {
    expect(home).toContain(
        'className="pdrive-button pdrive-button--ghost pdrive-button--start pdrive-button--block h-auto min-h-16 min-w-0 flex-1 gap-2.5 rounded-workspace-panel p-2 text-auth-text"',
    );
    expect(home).not.toContain('justify-start gap-2.5 rounded-workspace-panel');
});

test('renders folder and file names as shared text buttons without losing the link hover', () => {
    expect(home).toContain(
        "'pdrive-button pdrive-button--text pdrive-button--start min-w-0 gap-2.5 text-xs text-auth-text whitespace-normal hover:underline'",
    );
    // The inactive span keeps the layout-only fallback, but interactive names must not
    // rebuild the old button geometry or a second focus ring.
    expect(home).toContain('className={linkStyle}');
    expect(home).not.toContain('rounded-workspace-inset hover:underline focus-visible:outline-2');
});

test('groups the cloud filter into the shared field instead of a private focus ring', () => {
    expect(home).toContain(
        'className="pdrive-field pdrive-field--compact pdrive-field--block min-w-0 flex-1 sm:min-w-48"',
    );
    expect(home).not.toContain('focus-within:outline-2');
    expect(home).toContain('className="w-full min-w-0"');
});

test('renders the view switch as its own segmented container with a visible active segment', () => {
    // The grouped-field wrapper repaints the active segment with the field background and
    // adds a second focus ring, so the switch keeps an independent 36px (h-9) container that
    // lines up with the compact filter field next to it.
    expect(home).toContain(
        'className="flex h-9 shrink-0 items-center gap-0.5 rounded-auth border border-auth-divider p-0.5"',
    );
    expect(home).not.toContain('pdrive-field pdrive-field--compact shrink-0');
    expect(home).toContain("'pdrive-button pdrive-button--ghost pdrive-button--icon pdrive-button--compact ' +");
    expect(home).toContain("(view === mode ? 'bg-auth-bg text-auth-text' : '')");
});

test('uses the shared text control for breadcrumbs, pagination, retry and overview links', () => {
    expect(home).toContain("const textButton = 'pdrive-button pdrive-button--text min-w-0 px-2 py-1.5';");
    expect(overview).toContain(
        'className="pdrive-button pdrive-button--text pdrive-button--compact h-8 shrink-0 gap-1 px-0 text-xs font-semibold"',
    );
    expect(overview).toContain('pdrive-button pdrive-button--text w-fit items-center gap-1.5 rounded-sm py-1 text-xs');
});

test('gives the Connect Cloud trigger, provider rows and footer actions shared classes', () => {
    expect(connect).toContain('className="pdrive-button pdrive-button--secondary px-3"');
    expect(connect).toContain(
        'className="pdrive-button pdrive-button--secondary pdrive-button--start pdrive-button--block h-auto min-h-[66px] gap-3 px-3 py-2.5"',
    );
    expect(connect).toContain('className="pdrive-button pdrive-button--secondary px-3.5"');
    expect(connect).toContain('className="pdrive-button pdrive-button--primary px-3.5"');
    expect(connect).not.toContain('const solidButton');
    expect(connect).not.toContain('const outlineButton');
});

test('uses the shared dense icon control for dialog closes and the compact one for inline icons', () => {
    const closeGlyph = 'pdrive-button pdrive-button--ghost pdrive-button--icon pdrive-button--dense';
    const inlineGlyph = 'pdrive-button pdrive-button--ghost pdrive-button--icon pdrive-button--compact';

    expect(connect).toContain(`className="${closeGlyph}"`);
    expect(remove).toContain(`className="${closeGlyph}"`);
    expect(edit).toContain(`className="${closeGlyph}"`);
    expect(remove).toContain(`className="${inlineGlyph}"`);
    expect(s3).toContain(`className="${inlineGlyph}"`);
    expect(connect).toContain(
        'className="pdrive-button pdrive-button--ghost pdrive-button--icon pdrive-button--compact absolute top-1/2 right-1 -translate-y-1/2"',
    );

    for (const [name, text] of Object.entries({ home, connect, edit, remove, s3 })) {
        expect(text, `${name} should not keep the old icon button copy`).not.toContain(
            'size-9 min-w-0 text-auth-muted',
        );
        expect(text, `${name} should not keep the old trigger geometry`).not.toContain(
            'grid size-8 shrink-0 cursor-pointer place-items-center rounded-workspace-inset',
        );
    }
});

test('moves cloud and file dialog fields onto the shared input surface', () => {
    for (const [name, text] of Object.entries({ home, connect, edit, remove, s3 })) {
        expect(text, `${name} should use the shared input`).toContain('pdrive-input');
        expect(text, `${name} should not keep the old field copy`).not.toContain(
            'rounded-auth border border-auth-border bg-auth-surface text-xs text-auth-text placeholder:text-auth-muted',
        );
        expect(text, `${name} should not keep an inputClass constant`).not.toContain('const inputClass =');
    }
    expect(connect).toContain('className="pdrive-input pr-11"');
});

test('renders dialog fields and footer controls from the shared classes', () => {
    const markup = renderToStaticMarkup(
        <CloudConnectionDeleteForm
            connection={connection}
            name=""
            pending={false}
            error={null}
            onNameChange={() => undefined}
            onSubmit={() => undefined}
            onClose={() => undefined}
        />,
    );

    expect(markup).toContain('pdrive-input');
    expect(markup).toContain('pdrive-button pdrive-button--secondary');
    expect(markup).toContain('pdrive-button pdrive-button--danger');
});

test('uses shared footer controls in the S3 file, picker and trash dialogs', () => {
    expect(occurrences(s3, 'pdrive-button pdrive-button--secondary')).toBeGreaterThanOrEqual(2);
    expect(s3).toContain('pdrive-button pdrive-button--danger');
    expect(s3).toContain('pdrive-button pdrive-button--primary');
    expect(s3).toContain('className="pdrive-button pdrive-button--ghost pdrive-button--compact min-w-0 shrink-0 px-2"');
    expect(s3).toContain(
        'className="pdrive-button pdrive-button--ghost pdrive-button--compact min-w-0 max-w-40 shrink-0 px-2"',
    );
    expect(s3).toContain(
        "'pdrive-button pdrive-button--ghost pdrive-button--compact pdrive-button--start pdrive-button--block h-9 min-w-0 gap-2 px-2 text-xs ' +",
    );
    expect(s3).toContain("'bg-auth-accent-soft text-auth-accent'");
    expect(s3).not.toContain('rounded-workspace-inset text-xs font-semibold text-auth-muted hover:bg-auth-bg');
});

test('migrates the hidden-folder menu trigger while menu items stay primitives', () => {
    expect(home).toContain('className="pdrive-button pdrive-button--ghost pdrive-button--icon pdrive-button--compact"');
    expect(home).not.toContain('grid size-8 cursor-pointer place-items-center rounded-workspace-inset');
    expect(home).toContain('<Dropdown.Item');
    expect(home).toContain('className="rounded-workspace-inset wrap-anywhere"');
});

test('keeps menu popovers and their items as the documented primitive exception', () => {
    for (const [name, text] of Object.entries({ remove, s3 })) {
        expect(text, `${name} keeps menu item styling`).toContain("const itemClass = 'rounded-workspace-inset';");
        expect(text, `${name} keeps dropdown items`).toContain('<Dropdown.Item');
    }
    expect(home).toContain('<Dropdown.Trigger');
});

test('renders the preview header actions and close control from the shared classes', () => {
    const markup = renderPreviewActions({ status: 'error' });
    const download = openingTag(markup, 'href="/clouds/7/items/11/download"');
    const close = openingTag(markup, 'aria-label="Close"');

    expect(download).toContain('pdrive-button pdrive-button--secondary pdrive-button--compact');
    expect(download).toContain('download="report final.txt"');
    expect(close).toContain('pdrive-button pdrive-button--ghost pdrive-button--icon pdrive-button--compact');
    expect(markup).toContain('>Try again<');
    expect(markup).toContain('>Download<');

    const ready = renderPreviewActions({ status: 'ready', blob: new Blob(['x'], { type: 'image/png' }) });
    const open = openingTag(ready, 'href="/c/7/items/11/viewer"');
    expect(open).toContain('pdrive-button pdrive-button--secondary pdrive-button--compact');
    expect(open).toContain('target="_blank"');
    expect(open).toContain('rel="noopener noreferrer"');
});

test('renders the folder progress close control on the shared text/ghost variant', () => {
    const markup = renderToStaticMarkup(
        <FolderProgressNotice
            operation={{
                id: 7,
                action: 'move',
                name: 'Archive',
                state: 'failed',
                phase: 'preparing',
                completed: 0,
                total: 0,
                error_code: 'conflict',
            }}
            onClose={() => undefined}
        />,
    );
    const close = openingTag(markup, 'aria-label="Close"');

    expect(close).toContain('pdrive-button pdrive-button--ghost h-auto');
    expect(close).not.toContain('pdrive-button--text');
    expect(close).toContain('min-w-0');
    expect(close).toContain('px-2');
    expect(close).toContain('py-1');
    expect(markup).toContain('>Close<');
});

test('leaves third-party renderer appearance and native choice/file inputs untouched', () => {
    expect(surface).not.toContain('pdrive-');
    expect(home).toContain('<input type="file" name="file" required />');
    expect(connect).toContain('className="size-4 accent-auth-accent"');
    expect(connect).toContain('<RadioOption value="aws">');
});
