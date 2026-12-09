import { readFileSync } from 'node:fs';
import { renderToStaticMarkup } from 'react-dom/server';
import { expect, test } from 'vitest';
import { WorkspaceIcon } from '../../resources/js/components/workspace';

// Tailwind class strings are the observable contract for responsive grid sizing
// without a DOM test environment in this checkout.
const home = readFileSync(new URL('../../resources/js/pages/Home.tsx', import.meta.url), 'utf8');

function buttonAround(label: string) {
    const labelIndex = home.indexOf(label);
    expect(labelIndex).toBeGreaterThan(-1);
    const start = home.lastIndexOf('<Button', labelIndex);
    expect(start).toBeGreaterThan(-1);
    return home.slice(start, labelIndex);
}

// The workspace filter is inline JSX inside CloudBrowser, so its focus contract is
// the class string on the wrapping label and the input it contains.
function filterField() {
    const labelIndex = home.indexOf("aria-label={t('workspace.searchPage')}");
    expect(labelIndex).toBeGreaterThan(-1);
    const wrapperStart = home.lastIndexOf('<label', labelIndex);
    expect(wrapperStart).toBeGreaterThan(-1);
    const inputStart = home.lastIndexOf('<input', labelIndex);
    expect(inputStart).toBeGreaterThan(-1);
    const end = home.indexOf('</label>', labelIndex);
    expect(end).toBeGreaterThan(-1);
    return {
        wrapper: home.slice(wrapperStart, home.indexOf('>', wrapperStart) + 1),
        input: home.slice(inputStart, end),
        field: home.slice(wrapperStart, end),
    };
}

test('renders a decorative trash glyph for workspace icons', () => {
    const markup = renderToStaticMarkup(<WorkspaceIcon name="trash" />);

    expect(markup).toContain('viewBox="0 0 24 24"');
    expect(markup).toContain('aria-hidden="true"');
    expect(markup).toContain('stroke="currentColor"');
    expect(markup).toMatch(/<path d="M3 6h18/);
    expect(markup).toMatch(/<path d="M10 11v6/);
});

test('shows the trash glyph in the S3 Trash toolbar button', () => {
    expect(buttonAround("t('fileManagement.bin')")).toContain('<WorkspaceIcon name="trash" />');
});

test('sizes the file grid for six desktop tiles while keeping two mobile columns', () => {
    expect(home).toContain(
        'grid grid-cols-2 gap-2 border-t border-auth-divider pt-4 md:grid-cols-[repeat(auto-fill,minmax(15rem,1fr))] lg:gap-3',
    );
    expect(home).not.toContain(
        'grid grid-cols-2 gap-2 border-t border-auth-divider pt-4 md:grid-cols-[repeat(auto-fill,minmax(13rem,1fr))] lg:gap-3',
    );
});

test('keeps the connections grid unchanged', () => {
    expect(home).toContain('grid grid-cols-[repeat(auto-fill,minmax(min(100%,13rem),1fr))] gap-3.5');
});

test('shows auth-focus around the whole filter control while its input is focused', () => {
    const { wrapper } = filterField();

    for (const token of [
        'focus-within:outline-2',
        'focus-within:outline-offset-2',
        'focus-within:outline-auth-focus',
        'focus-within:outline-solid',
    ]) {
        expect(wrapper).toContain(token);
    }
    expect(wrapper).toContain('rounded-auth');
});

test('keeps the filter input outline-free without changing dimensions, label or query binding', () => {
    const { wrapper, input, field } = filterField();

    expect(input).toContain('outline-none');
    expect(input).toContain('type="search"');
    expect(input).toContain("aria-label={t('workspace.searchPage')}");
    expect(input).toContain('value={query}');
    expect(input).toContain('updateURL({ q: event.target.value.slice(0, 200) }, true)');
    for (const token of ['h-9', 'w-full', 'min-w-0', 'bg-transparent', 'text-xs']) {
        expect(input).toContain(token);
    }
    expect(input).not.toContain('disabled');
    expect(input).not.toContain('tabIndex');

    for (const token of ['min-w-0', 'flex-1', 'px-2.5', 'sm:min-w-48']) {
        expect(wrapper).toContain(token);
    }
    expect(field).toContain('<WorkspaceIcon name="search"');
});

test('uses one file-style menu for edit and local delete instead of a footer edit button', () => {
    expect(home).toContain('<CloudConnectionMenu');
    expect(home).toContain('onEdit={() => setEditingCloud(cloud)}');
    expect(home).toContain('onDelete={() => setDeletingCloud(cloud)}');
    expect(home).toContain('<CloudConnectionDeleteDialog');
    expect(home).toContain('withoutCloudConnection');
    expect(home).not.toContain("aria-label={t('cloudEdit.open'");
    expect(home).not.toContain('<WorkspaceIcon name="settings" className="size-3.5" />');
});
