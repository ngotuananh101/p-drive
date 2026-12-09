/// <reference types="node" />
import { readFileSync } from 'node:fs';
import { renderToStaticMarkup } from 'react-dom/server';
import { beforeAll, expect, test } from 'vitest';
import i18n from 'i18next';
import '../../resources/js/i18n';
import {
    CloudConnectionDeleteForm,
    CloudConnectionMenu,
    cloudDeleteNameMatches,
    type CloudDeleteErrorCode,
} from '../../resources/js/components/CloudConnectionDelete';
import type { CloudConnection } from '../../resources/js/components/workspace';

const connection: CloudConnection = { id: 12, provider: 's3', display_name: 'Team bucket', status: 'active' };
const menuSource = readFileSync(
    new URL('../../resources/js/components/CloudConnectionDelete.tsx', import.meta.url),
    'utf8',
);
const s3Actions = readFileSync(new URL('../../resources/js/components/S3FileActions.tsx', import.meta.url), 'utf8');
type DeleteLocale = { cloudDelete: { trashPending: string; busy: string } };
const deleteLocales = ['en', 'vi'].map(
    (language) =>
        JSON.parse(
            readFileSync(new URL(`../../resources/js/locales/${language}.json`, import.meta.url), 'utf8'),
        ) as DeleteLocale,
);

beforeAll(async () => {
    await i18n.changeLanguage('en');
});

function renderForm(name: string, error: CloudDeleteErrorCode | null = null, pending = false) {
    return renderToStaticMarkup(
        <CloudConnectionDeleteForm
            connection={connection}
            name={name}
            pending={pending}
            error={error}
            onNameChange={() => undefined}
            onSubmit={() => undefined}
            onClose={() => undefined}
        />,
    );
}

function buttonMarkup(markup: string, text: string) {
    const textIndex = markup.indexOf(text);
    expect(textIndex, `expected button text ${text}`).toBeGreaterThan(-1);
    const start = markup.lastIndexOf('<button', textIndex);
    expect(start).toBeGreaterThan(-1);
    const end = markup.indexOf('</button>', textIndex);
    expect(end).toBeGreaterThan(-1);
    return markup.slice(start, end + '</button>'.length);
}

function isDisabled(markup: string) {
    return /(?:^|\s)disabled(?:=|\s|>)/.test(markup) || markup.includes('aria-disabled="true"');
}

test('requires the exact connection name before enabling deletion', () => {
    expect(cloudDeleteNameMatches(connection.display_name, 'Team bucket')).toBe(true);
    for (const name of ['', 'team bucket', 'Team bucket ', 'Team  bucket', 'Team']) {
        expect(cloudDeleteNameMatches(connection.display_name, name)).toBe(false);
    }

    for (const name of ['', 'team bucket', 'Team bucket ']) {
        const markup = renderForm(name);
        const remove = buttonMarkup(markup, 'Delete connection');
        expect(isDisabled(remove)).toBe(true);
    }

    const enabled = renderForm('Team bucket');
    expect(isDisabled(buttonMarkup(enabled, 'Delete connection'))).toBe(false);
});

test('explains that deletion only disconnects pDrive and does not delete remote files', () => {
    const markup = renderForm('');

    expect(markup).toContain('This removes Team bucket from pDrive only.');
    expect(markup).toContain('Files in your cloud are not deleted, and access is not revoked.');
    expect(markup).toContain('Type the exact connection name to confirm');
    expect(markup).toContain('id="cloud-delete-name"');
    expect(markup).toContain('value=""');
    expect(markup.toLowerCase()).toContain('autocomplete="off"');
});

test.each([
    ['trash_pending', 'Restore entries if available'],
    ['operations_pending', 'folder operation is queued or running'],
    ['busy', 'Wait for the ongoing activity to finish'],
    ['name_mismatch', 'connection changed'],
    ['session', 'session expired'],
    ['notFound', 'no longer available'],
    ['invalid', 'Check the form'],
    ['request', 'Unable to delete the connection'],
] as const)('renders a safe localized %s error', (error, message) => {
    const markup = renderForm('Team bucket', error);

    expect(markup).toContain(message);
    expect(markup).not.toContain('SQL');
    expect(markup).not.toContain('pq:');
});

test('keeps the strict Trash blocker guidance in both locales without suggesting Trash emptying', () => {
    for (const locale of deleteLocales) {
        expect(locale.cloudDelete.trashPending).not.toMatch(/empty Trash|dọn Thùng rác/i);
        expect(locale.cloudDelete.trashPending).toMatch(/restore|khôi phục/i);
        expect(locale.cloudDelete.trashPending).toMatch(/administrator|quản trị viên/i);
        expect(locale.cloudDelete.busy).toMatch(/wait|đợi/i);
    }
});

test('disables cancel and the submit while deletion is pending', () => {
    const markup = renderForm('Team bucket', null, true);
    const remove = buttonMarkup(markup, 'Deleting');

    expect(isDisabled(remove)).toBe(true);
    expect(remove).toContain('data-pending="true"');
    expect(isDisabled(buttonMarkup(markup, 'Cancel'))).toBe(true);
});

test('keeps the shared ellipsis trigger geometry with a cloud-only vertical glyph and danger menu item', () => {
    const markup = renderToStaticMarkup(
        <CloudConnectionMenu
            connection={connection}
            theme="light"
            onEdit={() => undefined}
            onDelete={() => undefined}
        />,
    );

    expect(markup).toContain('aria-label="Actions for Team bucket"');
    expect(markup).toContain('aria-haspopup="true"');
    expect(markup).toContain('<svg');
    expect(markup).toContain('circle cx="12" cy="19"');
    expect(markup).not.toContain('circle cx="19" cy="12"');

    const fileTrigger = s3Actions.slice(
        s3Actions.indexOf('className="pdrive-button pdrive-button--ghost pdrive-button--icon pdrive-button--compact"'),
        s3Actions.indexOf('<WorkspaceIcon name="more" />'),
    );
    expect(fileTrigger).toContain('pdrive-button');
    expect(menuSource).toContain(fileTrigger.trim());
    expect(menuSource).toContain('id="edit"');
    expect(menuSource).toContain('onAction={onEdit}');
    expect(menuSource).toContain('id="delete"');
    expect(menuSource).toContain('onAction={onDelete}');
    expect(menuSource).toContain('text-danger');
    expect(menuSource).toContain("t('cloudEdit.delete')");
    expect(menuSource).toContain("t('cloudEdit.edit')");
});
