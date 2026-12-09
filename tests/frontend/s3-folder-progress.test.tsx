import { renderToStaticMarkup } from 'react-dom/server';
import { beforeAll, expect, test } from 'vitest';
import i18n from 'i18next';
import '../../resources/js/i18n';
import { FolderProgressNotice, operationForDisplay } from '../../resources/js/components/S3FolderProgress';

type Operation = {
    id: number;
    action: 'move' | 'trash' | 'permanent' | 'restore';
    name: string;
    state: 'queued' | 'running' | 'done' | 'failed' | 'partial';
    phase: string;
    completed: number;
    total: number;
    error_code: string | null;
};

beforeAll(async () => {
    await i18n.changeLanguage('en');
});

function operation(overrides: Partial<Operation> = {}): Operation {
    return {
        id: 7,
        action: 'move',
        name: 'Archive',
        state: 'queued',
        phase: 'preparing',
        completed: 0,
        total: 0,
        error_code: null,
        ...overrides,
    };
}

test('hides done operations and only dismisses the matching operation id', () => {
    const queued = operation({ state: 'queued' });
    const failed = operation({ state: 'failed' });

    expect(operationForDisplay(queued, null)).toBe(queued);
    expect(operationForDisplay(operation({ state: 'done' }), null)).toBeNull();
    expect(operationForDisplay(failed, failed.id)).toBeNull();
    expect(operationForDisplay(failed, failed.id + 1)).toBe(failed);
});

test.each(['queued', 'running'] as const)('keeps showing %s operations without a close control', (state) => {
    const markup = renderToStaticMarkup(
        <FolderProgressNotice operation={operation({ state })} onClose={() => undefined} />,
    );

    expect(markup).toContain('Archive');
    expect(markup).toContain(state === 'queued' ? 'Queued' : 'Running');
    expect(markup).not.toContain('aria-label="Close"');
});

test.each(['failed', 'partial'] as const)('gives %s operations an accessible Close control', (state) => {
    const markup = renderToStaticMarkup(
        <FolderProgressNotice operation={operation({ state, error_code: 'conflict' })} onClose={() => undefined} />,
    );

    expect(markup).toContain('aria-label="Close"');
    expect(markup).toContain('>Close<');
    expect(markup).toMatch(/<button(?=[^>]*type="button")[^>]*aria-label="Close"/);
});
