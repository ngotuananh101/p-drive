/// <reference types="node" />
import { readFileSync } from 'node:fs';
import { renderToStaticMarkup } from 'react-dom/server';
import { afterEach, beforeAll, expect, test } from 'vitest';
import i18n from 'i18next';
import '../../resources/js/i18n';
import {
    OverviewCards,
    RecentFiles,
    connectionSummary,
    type OverviewState,
} from '../../resources/js/components/workspaceOverview';
import type { CloudConnection } from '../../resources/js/components/workspace';

type Locale = { workspace: Record<string, string> };

const readLocale = (language: 'en' | 'vi') =>
    JSON.parse(readFileSync(new URL(`../../resources/js/locales/${language}.json`, import.meta.url), 'utf8')) as Locale;
const en = readLocale('en');
const vi = readLocale('vi');
const home = readFileSync(new URL('../../resources/js/pages/Home.tsx', import.meta.url), 'utf8');

const activeGoogle: CloudConnection = { id: 1, provider: 'google', display_name: 'Personal', status: 'active' };
const activeS3: CloudConnection = { id: 2, provider: 's3', display_name: 'Team bucket', status: 'active' };
const reauthS3: CloudConnection = { id: 3, provider: 's3', display_name: 'Old bucket', status: 'reauth_required' };
const disconnectingDropbox: CloudConnection = {
    id: 4,
    provider: 'dropbox',
    display_name: 'Retiring',
    status: 'disconnecting',
};

beforeAll(async () => {
    await i18n.changeLanguage('en');
});

afterEach(async () => {
    await i18n.changeLanguage('en');
});

function decoded(markup: string) {
    return markup
        .replaceAll('&#x27;', "'")
        .replaceAll('&#39;', "'")
        .replaceAll('&quot;', '"')
        .replaceAll('&amp;', '&')
        .replaceAll('&lt;', '<')
        .replaceAll('&gt;', '>');
}

function renderOverview(clouds: readonly CloudConnection[], state: OverviewState) {
    return decoded(renderToStaticMarkup(<OverviewCards clouds={clouds} state={state} />));
}

function renderRecent() {
    return decoded(renderToStaticMarkup(<RecentFiles />));
}

test('reports total storage as unavailable instead of inventing a zero, capacity or progress bar', () => {
    const markup = renderOverview([activeGoogle], 'ready');

    expect(markup).toContain(en.workspace.storageUnavailable);
    expect(markup).toContain('aria-hidden="true">—</span>');
    expect(markup).not.toContain('role="progressbar"');
    expect(markup).not.toContain('%');
    expect(markup).not.toMatch(/>0(?:\.0)?<\/p>/);
});

test('uses the real loaded connection count without zero-padding it', () => {
    const markup = renderOverview([activeGoogle, activeS3], 'ready');

    expect(connectionSummary([activeGoogle, activeS3], 'ready')).toMatchObject({ count: 2, active: 2, total: 2 });
    expect(markup).toMatch(/>2<\/p>/);
    expect(markup).not.toMatch(/>02<\/p>/);
    expect(markup).not.toContain('05');
});

test('shows only real provider icons for the loaded connections', () => {
    expect(renderOverview([activeGoogle, activeS3], 'ready').match(/<img /g) ?? []).toHaveLength(2);
    expect(renderOverview([activeGoogle], 'loading').match(/<img /g) ?? []).toHaveLength(0);
    expect(renderOverview([activeGoogle], 'failed').match(/<img /g) ?? []).toHaveLength(0);
});

test('does not claim every account is active when some need attention', () => {
    const markup = renderOverview([activeGoogle, reauthS3, disconnectingDropbox], 'ready');

    expect(connectionSummary([activeGoogle, reauthS3, disconnectingDropbox], 'ready')).toMatchObject({
        count: 3,
        active: 1,
        total: 3,
        status: 'partial',
    });
    expect(markup).toContain('1 of 3 active');
    expect(markup).not.toContain(en.workspace.allAccountsActive);
});

test('labels the status as all active only when every connection is active', () => {
    const markup = renderOverview([activeGoogle, activeS3], 'ready');

    expect(markup).toContain(en.workspace.allAccountsActive);
    expect(markup).not.toContain('of 2 active');
});

test('does not present loading or failed connection data as a real zero', () => {
    for (const state of ['loading', 'failed'] as const) {
        const markup = renderOverview([], state);
        const summary = connectionSummary([], state);

        expect(summary.count).toBeNull();
        expect(summary.status).toBe(state === 'loading' ? 'loading' : 'unavailable');
        expect(markup).toContain('aria-hidden="true">—</span>');
        expect(markup).not.toMatch(/>0<\/p>/);
        expect(markup).not.toContain(en.workspace.noAccountsConnected);
    }

    expect(renderOverview([], 'loading')).toContain(en.workspace.accountsLoading);
    expect(renderOverview([], 'failed')).toContain(en.workspace.accountsUnavailable);
});

test('shows a real zero only when the loaded connection list is empty', () => {
    const markup = renderOverview([], 'ready');

    expect(connectionSummary([], 'ready')).toMatchObject({ count: 0, status: 'none' });
    expect(markup).toMatch(/>0<\/p>/);
    expect(markup).toContain(en.workspace.noAccountsConnected);
});

test('anchors quick access to the existing clouds section', () => {
    const markup = renderOverview([], 'ready');

    expect(markup).toContain('href="#workspace-clouds"');
    expect(markup).toContain(en.workspace.browseClouds);
});

test('renders a recent-files table shell with headers and one honest unavailable row', () => {
    const markup = renderRecent();

    for (const label of [
        en.workspace.fileName,
        en.workspace.fileAccount,
        en.workspace.fileModified,
        en.workspace.fileSize,
        en.workspace.fileActions,
    ]) {
        expect(markup).toContain(label);
    }
    expect(markup).toContain('<table');
    expect(markup).toContain('role="status"');
    expect(markup).toContain(en.workspace.recentFilesUnavailable);
    expect(markup.match(/<tr/g) ?? []).toHaveLength(2);
    expect(markup.match(/<th[\s>]/g) ?? []).toHaveLength(5);
    expect(markup).toMatch(/colspan="5"/i);
    for (const sample of ['Demo brand guidelines', 'Sample workspace cover', 'Example product roadmap']) {
        expect(markup).not.toContain(sample);
    }
});

test('localizes both overview and recent-files states in Vietnamese', async () => {
    await i18n.changeLanguage('vi');

    const overview = renderOverview([activeGoogle, reauthS3], 'ready');
    const recent = renderRecent();

    expect(overview).toContain('1/2 đang hoạt động');
    expect(overview).toContain(vi.workspace.storageUnavailable);
    expect(overview).toContain(vi.workspace.browseClouds);
    expect(recent).toContain(vi.workspace.recentFilesUnavailable);
    expect(recent).not.toContain(en.workspace.recentFilesUnavailable);
    expect(vi.workspace.accountsLoading).not.toBe(en.workspace.accountsLoading);
    expect(vi.workspace.accountsUnavailable).not.toBe(en.workspace.accountsUnavailable);
});

test('keeps EN and VI workspace keys in sync for the restored overview', () => {
    expect(Object.keys(vi.workspace).sort()).toEqual(Object.keys(en.workspace).sort());

    for (const key of [
        'storageUnavailable',
        'accountsLoading',
        'accountsUnavailable',
        'noAccountsConnected',
        'allAccountsActive',
        'accountsActiveOfTotal',
        'recentFilesUnavailable',
        'browseClouds',
    ]) {
        expect(en.workspace[key], `en.workspace.${key}`).toBeTruthy();
        expect(vi.workspace[key], `vi.workspace.${key}`).toBeTruthy();
    }
});

test('mounts the overview on Home while preserving the compact cloud cards, CloudConnect, sidebar and browser', () => {
    expect(home).toContain(
        "import { OverviewCards, RecentFiles, type OverviewState } from '../components/workspaceOverview';",
    );
    expect(home).toContain("const overviewState: OverviewState = loading ? 'loading' : failed ? 'failed' : 'ready';");
    expect(home).toContain('<OverviewCards clouds={clouds} state={overviewState} />');
    expect(home.match(/<OverviewCards /g) ?? []).toHaveLength(1);
    expect(home.match(/<RecentFiles \/>/g) ?? []).toHaveLength(1);
    expect(home.match(/id="workspace-clouds"/g) ?? []).toHaveLength(1);
    expect(home).toMatch(/id="workspace-clouds"[^>]*className="grid scroll-mt-24 gap-3"/);

    for (const preserved of [
        '<CloudConnect',
        '<CloudBrowser',
        '<CloudConnectionMenu',
        "aria-label={t('workspace.browseFiles')}",
        'grid grid-cols-[repeat(auto-fill,minmax(min(100%,13rem),1fr))] gap-3.5',
    ]) {
        expect(home).toContain(preserved);
    }
    expect(home).toMatch(/cardClass \+ '[^']*\bp-0\b/);

    for (const mock of [
        'personal@example.com',
        'Demo brand guidelines.pdf',
        'Sample workspace cover.jpg',
        'Example product roadmap.docx',
        "t('workspace.storageSummary'",
        'used / capacity',
        '<ProgressBar',
    ]) {
        expect(home).not.toContain(mock);
    }
});
