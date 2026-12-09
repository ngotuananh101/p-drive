/// <reference types="node" />
import { readFileSync } from 'node:fs';
import { renderToStaticMarkup } from 'react-dom/server';
import { beforeAll, expect, test } from 'vitest';
import i18n from 'i18next';
import '../../resources/js/i18n';
import { CloudConnectionMenu } from '../../resources/js/components/CloudConnectionDelete';
import type { CloudConnection } from '../../resources/js/components/workspace';

// The cloud card is inline JSX in Home.tsx and has no page-level render harness,
// so its layout contract is checked on the source structure, while the trigger
// glyph is checked on rendered markup.
const home = readFileSync(new URL('../../resources/js/pages/Home.tsx', import.meta.url), 'utf8');
const menuSource = readFileSync(
    new URL('../../resources/js/components/CloudConnectionDelete.tsx', import.meta.url),
    'utf8',
);
const s3Actions = readFileSync(new URL('../../resources/js/components/S3FileActions.tsx', import.meta.url), 'utf8');
const workspace = readFileSync(new URL('../../resources/js/components/workspace.tsx', import.meta.url), 'utf8');
const herouiCard = readFileSync(
    new URL('../../node_modules/@heroui/styles/dist/components/card.css', import.meta.url),
    'utf8',
);

const connection: CloudConnection = { id: 12, provider: 's3', display_name: 'Team bucket', status: 'active' };

beforeAll(async () => {
    await i18n.changeLanguage('en');
});

function cloudCard() {
    const start = home.indexOf('{clouds.map((cloud) => (');
    expect(start).toBeGreaterThan(-1);
    const end = home.indexOf('</li>', start);
    expect(end).toBeGreaterThan(-1);
    return home.slice(start, end + '</li>'.length);
}

function openTag(source: string, tag: string, from = 0) {
    const start = source.indexOf(tag, from);
    expect(start, `expected <${tag}>`).toBeGreaterThan(-1);
    return source.slice(start, source.indexOf('>', start) + 1);
}

// Tailwind's spacing scale is 4px per step (`min-h-16` -> 64px, `p-1` -> 4px).
function spacingPx(value: string) {
    return Number.parseFloat(value) * 4;
}

// JSX attributes can contain `>` inside arrow functions, so read the quoted class list.
function classNameAt(source: string, from: number) {
    const start = source.indexOf('className="', from);
    expect(start, 'expected a className attribute').toBeGreaterThan(-1);
    const valueStart = start + 'className="'.length;
    const end = source.indexOf('"', valueStart);
    expect(end).toBeGreaterThan(valueStart);
    return source.slice(valueStart, end);
}

function classTokens(className: string) {
    return className.split(/\s+/);
}

function paddingPx(className: string) {
    const values = classTokens(className)
        .map((token) => /^p-([\d.]+)$/.exec(token))
        .filter((match): match is RegExpExecArray => match !== null)
        .map((match) => spacingPx(match[1]));
    expect(values, `expected exactly one p-* class in "${className}"`).toHaveLength(1);
    return values[0];
}

function minHeightPx(className: string) {
    const match = classTokens(className)
        .map((token) => /^min-h-([\d.]+)$/.exec(token))
        .find((candidate) => candidate !== null);
    expect(match, `expected a min-h-* class in "${className}"`).toBeTruthy();
    return spacingPx(match![1]);
}

function cardRow() {
    const card = cloudCard();
    const cardStart = card.indexOf('<Card');
    expect(cardStart).toBeGreaterThan(-1);
    const browseStart = card.indexOf('<Button', cardStart);
    expect(browseStart).toBeGreaterThan(-1);
    const browseEnd = card.indexOf('</Button>', browseStart) + '</Button>'.length;
    const rowStart = card.lastIndexOf('<div', browseStart);
    expect(rowStart).toBeGreaterThan(-1);
    return {
        card,
        cardTag: openTag(card, '<Card', cardStart),
        rowClass: classNameAt(card, rowStart),
        browseClass: classNameAt(card, browseStart),
        browse: card.slice(browseStart, browseEnd),
    };
}

function providerIconPx(card: string) {
    const match = /<ProviderIcon[^>]*?size=(?:"(xs|sm|md|lg)"|\{(\d+)\})[^>]*?\/>/.exec(card);
    expect(match, 'expected a sized ProviderIcon on the cloud card').not.toBeNull();
    const named = { xs: 20, sm: 32, md: 36, lg: 40 } as const;
    return match![2] ? Number(match![2]) : named[match![1] as keyof typeof named];
}

function menuMarkup() {
    return renderToStaticMarkup(
        <CloudConnectionMenu
            connection={connection}
            theme="light"
            onEdit={() => undefined}
            onDelete={() => undefined}
        />,
    );
}

test('places the cloud menu as a sibling of the browse button in the same card row', () => {
    const { card, browse, rowClass } = cardRow();
    const browseEnd = card.indexOf(browse) + browse.length;
    const menuStart = card.indexOf('<CloudConnectionMenu');

    expect(menuStart).toBeGreaterThan(browseEnd);
    expect(browse).not.toContain('<CloudConnectionMenu');

    expect(classTokens(rowClass)).toContain('flex');
    expect(classTokens(rowClass)).toContain('items-center');
    expect(classTokens(rowClass)).not.toContain('flex-col');
});

test('removes the cloud card footer and its divider', () => {
    const { card } = cardRow();

    expect(card).not.toContain('border-t border-auth-divider');
    expect(card).not.toContain('justify-end');
});

test('replaces the cloud card chevron with the menu trigger', () => {
    const { browse, card } = cardRow();
    const browseEnd = card.indexOf('</Button>');

    expect(browse).not.toContain('name="chevron"');
    expect(card).not.toContain('name="chevron"');
    expect(card.slice(browseEnd)).toContain('<CloudConnectionMenu');
});

test('renders the cloud card menu trigger with a vertical ellipsis', () => {
    const markup = menuMarkup();

    expect(markup).toContain('circle cx="12" cy="19"');
    expect(markup).toContain('circle cx="12" cy="12"');
    expect(markup).not.toContain('circle cx="19" cy="12"');
});

test('keeps the horizontal ellipsis for file menus and the shared more icon', () => {
    const moreStart = workspace.indexOf('\n    more: (');
    const moreVerticalStart = workspace.indexOf('\n    moreVertical: (');
    expect(moreStart).toBeGreaterThan(-1);
    expect(moreVerticalStart).toBeGreaterThan(-1);

    expect(workspace.slice(moreStart, moreVerticalStart)).toContain('circle cx="19" cy="12"');
    const moreVertical = workspace.slice(moreVerticalStart, workspace.indexOf('\n    ),', moreVerticalStart));
    expect(moreVertical).toContain('circle cx="12" cy="19"');
    expect(moreVertical).not.toContain('cx="19"');

    expect(menuSource).toContain('<WorkspaceIcon name="moreVertical" />');
    expect(s3Actions).toContain('<WorkspaceIcon name="more" />');
    expect(s3Actions).not.toContain('moreVertical');
});

test('preserves the cloud card browse and menu handlers', () => {
    const { card } = cardRow();

    expect(card).toContain('onPress={() => selectCloud(cloud.id)}');
    expect(card).toContain('connection={cloud}');
    expect(card).toContain('onEdit={() => setEditingCloud(cloud)}');
    expect(card).toContain('onDelete={() => setDeletingCloud(cloud)}');
    expect(menuSource).toContain('id="edit"');
    expect(menuSource).toContain('onAction={onEdit}');
    expect(menuSource).toContain('id="delete"');
    expect(menuSource).toContain('onAction={onDelete}');
});

test('removes the HeroUI card padding that wrapped the whole cloud card row', () => {
    expect(herouiCard).toMatch(/\.card \{[^}]*\bp-4\b/);

    const { cardTag } = cardRow();
    expect(cardTag).toMatch(/cardClass \+ '[^']*\bp-0\b/);
});

test('keeps cloud cards equal height in a grid row without stretching their contents', () => {
    const { cardTag, rowClass, browseClass } = cardRow();

    // `h-full` fills the stretched grid cell so a wrapped name does not leave ragged bottoms;
    // the inner row and browse button must not carry their own stretch, which is what padded the card.
    expect(cardTag).toContain('h-full');
    expect(classTokens(rowClass)).not.toContain('h-full');
    expect(classTokens(browseClass)).not.toContain('h-full');
});

test('keeps a short-name cloud card between 72 and 80 pixels tall', () => {
    const { card, browseClass, rowClass } = cardRow();

    const rowPadding = paddingPx(rowClass);
    const buttonPadding = paddingPx(browseClass);
    const buttonMinHeight = minHeightPx(browseClass);
    // The ghost Button applies `text-sm`/leading-5 (20px name line), the stack gap is 4px,
    // and the provider line is `text-xs`/leading-4 (16px): 40px of text for a short name.
    const textHeight = 20 + 4 + 16;
    const contentHeight = Math.max(providerIconPx(card), textHeight);
    const cardHeight = 2 + rowPadding * 2 + Math.max(buttonMinHeight, contentHeight + buttonPadding * 2);

    expect(cardHeight).toBeGreaterThanOrEqual(72);
    expect(cardHeight).toBeLessThanOrEqual(80);
});

test('lets the browse button grow with wrapped names instead of stretching to a fixed height', () => {
    const { browseClass } = cardRow();
    const tokens = classTokens(browseClass);

    expect(tokens).toContain('h-auto');
    expect(tokens).toContain('flex-1');
    expect(tokens).not.toContain('h-full');
    expect(tokens).not.toContain('min-h-20');
    expect(tokens).not.toContain('w-full');
});

test('shows a larger provider logo on the compact cloud card', () => {
    const { card } = cardRow();

    expect(providerIconPx(card)).toBeGreaterThanOrEqual(44);
});

test('keeps the menu trigger hit area and right alignment inside the compact row', () => {
    const { card, rowClass } = cardRow();
    const triggerSource = menuSource.slice(menuSource.indexOf('<Dropdown.Trigger'));

    expect(classTokens(rowClass)).toContain('items-center');
    expect(classTokens(rowClass)).toContain('gap-1');
    // The shared icon modifier derives the 32px hit area from the compact size.
    expect(triggerSource).toContain('pdrive-button--icon');
    expect(triggerSource).toContain('pdrive-button--compact');
    expect(card.indexOf('<CloudConnectionMenu')).toBeGreaterThan(card.indexOf('</Button>'));
});
