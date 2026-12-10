/// <reference types="node" />
import { readFileSync } from 'node:fs';
import { renderToStaticMarkup } from 'react-dom/server';
import { beforeAll, expect, test } from 'vitest';
import i18n from 'i18next';
import '../../resources/js/i18n';
import {
    CloudConnectionCorsControls,
    CloudConnectionCorsPanel,
} from '../../resources/js/components/CloudConnectionCORS';
import {
    parseCorsPreviewResponse,
    type CorsOutcome,
    type CorsPanelState,
    type CorsPreview,
    type CorsRule,
} from '../../resources/js/components/cloudCORS';

type Body = Record<string, unknown>;

const rule: CorsRule = {
    id: 'rule-1',
    allowedOrigins: ['https://other.example'],
    allowedMethods: ['GET'],
    allowedHeaders: ['*'],
    exposeHeaders: ['ETag'],
    maxAgeSeconds: 3000,
};

function previewBody(): Body {
    return {
        status: 'ready',
        origin: 'https://pdrive.example',
        destination: 'https://s3.example/acme-files',
        current_rules: [
            {
                id: 'rule-1',
                allowed_origins: ['https://other.example'],
                allowed_methods: ['GET'],
                allowed_headers: ['*'],
                expose_headers: ['ETag'],
                max_age_seconds: 3000,
            },
        ],
        proposal: {
            action: 'append',
            rule: {
                allowed_origins: ['https://pdrive.example'],
                allowed_methods: ['PUT'],
                allowed_headers: ['content-type'],
            },
        },
        confirmation: 'opaque-token',
        expires_at: '2026-12-10T08:35:00Z',
        warnings: ['Bucket CORS allows a wildcard origin. Remove it and keep the exact pDrive origin.'],
    };
}

function manualBody(overrides: Body = {}): Body {
    return {
        status: 'manual',
        reason: 'wildcard_origin',
        origin: 'https://pdrive.example',
        destination: 'https://s3.example/acme-files',
        manual_instructions: 'Add one rule with the exact pDrive origin and keep every existing rule and its order.',
        warnings: [],
        ...overrides,
    };
}

function previewFrom(body: Body): CorsPreview {
    const parsed = parseCorsPreviewResponse(body);
    if (!parsed) throw new Error('expected a valid preview payload');
    return parsed.preview;
}

function state(overrides: Partial<CorsPanelState> = {}): CorsPanelState {
    return {
        phase: 'idle',
        preview: null,
        previewError: null,
        confirmationUsable: false,
        confirmationExpired: false,
        outcome: null,
        ...overrides,
    };
}

function renderControls(overrides: Partial<CorsPanelState> = {}, disabled = false) {
    return renderToStaticMarkup(
        <CloudConnectionCorsControls
            state={state(overrides)}
            disabled={disabled}
            onPreview={() => undefined}
            onApply={() => undefined}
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

beforeAll(async () => {
    await i18n.changeLanguage('en');
});

test('starts with one separate secondary Update CORS button and no write action', () => {
    const markup = renderControls();

    expect(markup).toContain('Bucket CORS for browser uploads');
    expect(markup).toContain('Previewing changes nothing');
    expect(markup).toContain('Update CORS');
    expect(markup).not.toContain('Apply CORS');
    expect(markup).not.toContain('Preview ready');
    const update = buttonMarkup(markup, 'Update CORS');
    expect(update).toContain('type="button"');
    expect(update).toContain('pdrive-button--secondary');
    expect(isDisabled(update)).toBe(false);
});

test('shows a busy read-only preview state without a write action', () => {
    const markup = renderControls({ phase: 'previewing' });

    expect(markup).toContain('Reading bucket CORS');
    expect(markup).toContain('role="status"');
    expect(markup).not.toContain('Apply CORS');
    expect(isDisabled(buttonMarkup(markup, 'Update CORS'))).toBe(true);
});

test('renders a retryable preview error with a read-only Preview again action', () => {
    const markup = renderControls({ previewError: 'request' });

    expect(markup).toContain('Could not read the bucket CORS configuration.');
    expect(markup).toContain('role="alert"');
    expect(markup).toContain('Preview again');
    expect(markup).not.toContain('Apply CORS');
    expect(buttonMarkup(markup, 'Preview again')).toContain('type="button"');
});

test('renders the exact origin, destination, ordered rules, the single proposal, and the replace-all warning', () => {
    const markup = renderControls({
        phase: 'preview',
        preview: previewFrom(previewBody()),
        confirmationUsable: true,
    });

    expect(markup).toContain('Preview ready');
    expect(markup).toContain('Allowed origin');
    expect(markup).toContain('https://pdrive.example');
    expect(markup).toContain('Bucket destination');
    expect(markup).toContain('https://s3.example/acme-files');
    expect(markup).toContain('Current rules (in order)');
    expect(markup).toContain('&quot;allowed_origins&quot;');
    expect(markup).toContain('https://other.example');
    expect(markup).toContain('Proposed rule (appended)');
    expect(markup).toContain('content-type');
    expect(markup).toContain('replaced as a whole');
    expect(markup).toContain('Review the rule, then apply it explicitly.');
    expect(markup).toContain('Warnings');
    expect(markup).toContain('Bucket CORS allows a wildcard origin.');
    expect(markup).toContain('valid until 08:35 UTC');

    const apply = buttonMarkup(markup, 'Apply CORS');
    expect(apply).toContain('type="button"');
    expect(apply).toContain('pdrive-button--primary');
    expect(isDisabled(apply)).toBe(false);
    expect(markup).toContain('Preview again');
});

test('keeps rule order and the proposal after the current rules', () => {
    const body = previewBody();
    body.current_rules = [
        {
            id: 'alpha',
            allowed_origins: ['https://alpha.example'],
            allowed_methods: ['GET'],
            allowed_headers: ['*'],
        },
        {
            id: 'beta',
            allowed_origins: ['https://beta.example'],
            allowed_methods: ['PUT'],
            allowed_headers: ['content-type'],
        },
    ];
    const markup = renderControls({ phase: 'preview', preview: previewFrom(body), confirmationUsable: true });

    expect(markup.indexOf('&quot;alpha&quot;')).toBeGreaterThan(-1);
    expect(markup.indexOf('&quot;alpha&quot;')).toBeLessThan(markup.indexOf('&quot;beta&quot;'));
    expect(markup.indexOf('Current rules (in order)')).toBeLessThan(markup.indexOf('Proposed rule (appended)'));
});

test('requires a fresh explicit preview when the confirmation expired', () => {
    const markup = renderControls({
        phase: 'preview',
        preview: previewFrom(previewBody()),
        confirmationUsable: false,
        confirmationExpired: true,
    });

    expect(markup).toContain('expired before it was applied');
    expect(markup).not.toContain('Apply CORS');
    expect(markup).toContain('Preview again');
});

test('distinguishes an empty rule set from unreadable rules', () => {
    const empty = previewBody();
    empty.current_rules = [];
    const emptyMarkup = renderControls({
        phase: 'preview',
        preview: previewFrom(empty),
        confirmationUsable: true,
    });
    expect(emptyMarkup).toContain('This bucket has no CORS rules.');
    expect(emptyMarkup).not.toContain('could not be read');

    // A manual preview is the only contract state that may omit the rules; a
    // ready preview without readable rules is rejected by the parser instead.
    const unreadableMarkup = renderControls({
        phase: 'preview',
        preview: previewFrom(manualBody()),
        confirmationUsable: false,
    });
    expect(unreadableMarkup).toContain('The current CORS rules could not be read.');
    expect(unreadableMarkup).not.toContain('This bucket has no CORS rules.');
});

test('offers no write action when the bucket is already configured', () => {
    const markup = renderControls({
        phase: 'preview',
        preview: previewFrom({
            status: 'already_configured',
            origin: 'https://pdrive.example',
            destination: 'https://s3.example/acme-files',
            current_rules: [],
        }),
    });

    expect(markup).toContain('Already configured');
    expect(markup).toContain('already allows browser uploads from this exact origin');
    expect(markup).toContain('This bucket has no CORS rules.');
    expect(markup).not.toContain('Apply CORS');
});

test('renders manual guidance as plain escaped text with no write action', () => {
    const instructions = '<CORSRule><AllowedOrigin>https://pdrive.example</AllowedOrigin></CORSRule>';
    const markup = renderControls({
        phase: 'preview',
        preview: previewFrom(manualBody({ manual_instructions: instructions })),
    });

    expect(markup).toContain('Manual CORS change needed');
    expect(markup).toContain('Existing rules contain a wildcard origin.');
    expect(markup).toContain('Operator instructions');
    expect(markup).toContain('&lt;CORSRule&gt;');
    expect(markup).not.toContain('<CORSRule>');
    expect(markup).not.toContain('Apply CORS');
    expect(markup).not.toContain('<a ');
});

test('explains consolidating rules instead of adding another rule at the provider limit', () => {
    const markup = renderControls({
        phase: 'preview',
        preview: previewFrom(manualBody({ reason: 'rule_limit' })),
    });

    expect(markup).toContain('maximum of 100 CORS rules');
    expect(markup).toContain('consolidate');
    expect(markup).toContain('pDrive never removes rules for you');
    expect(markup).not.toContain('Apply CORS');
});

test('renders a verified applied result with the readback rules and no write action', () => {
    const outcome: CorsOutcome = { kind: 'applied', rules: [rule] };
    const markup = renderControls({ phase: 'done', outcome });

    expect(markup).toContain('CORS rule applied and verified');
    expect(markup).toContain('Rules after the change');
    expect(markup).toContain('https://other.example');
    expect(markup).not.toContain('Apply CORS');
    expect(markup).toContain('Preview again');
});

test('renders an unchanged result without a write action', () => {
    const markup = renderControls({ phase: 'done', outcome: { kind: 'unchanged', rules: [] } });

    expect(markup).toContain('No change was needed');
    expect(markup).not.toContain('Apply CORS');
});

test('tells the user the provider may have changed after a lost or unverified write', () => {
    const lost = renderControls({
        phase: 'done',
        outcome: { kind: 'may-have-changed', code: null, write: null, manualInstructions: null },
    });
    expect(lost).toContain('role="alert"');
    expect(lost).toContain('Provider state unconfirmed');
    expect(lost).toContain('may have changed');
    expect(lost).toContain('Preview again');
    expect(lost).not.toContain('Apply CORS');

    const unverified = renderControls({
        phase: 'done',
        outcome: {
            kind: 'may-have-changed',
            code: 'cors_readback_failed',
            write: { attempted: true, applied: true, verified: false },
            manualInstructions: null,
        },
    });
    expect(unverified).toContain('could not verify the result');
    expect(unverified).not.toContain('Apply CORS');
});

test('renders a safe not-applied error with only a read-only preview action', () => {
    const stale = renderControls({
        phase: 'idle',
        outcome: { kind: 'not-applied', code: 'cors_stale', write: null, manualInstructions: null },
    });
    expect(stale).toContain('changed after the preview');
    expect(stale).toContain('Preview again');
    expect(stale).not.toContain('Apply CORS');

    const limited = renderControls({
        phase: 'idle',
        outcome: {
            kind: 'not-applied',
            code: 'cors_rule_limit',
            write: null,
            manualInstructions: 'remove or consolidate rules',
        },
    });
    expect(limited).toContain('consolidate');
    expect(limited).not.toContain('Apply CORS');

    const session = renderControls({
        phase: 'idle',
        outcome: { kind: 'not-applied', code: 'session', write: null, manualInstructions: null },
    });
    expect(session).toContain('session expired');
});

test('applies the completed state disabled while a CORS write is pending', () => {
    const markup = renderControls(
        { phase: 'applying', preview: previewFrom(previewBody()), confirmationUsable: false },
        true,
    );

    expect(markup).toContain('Applying');
    expect(markup).toContain('role="status"');
    const disabled = markup.match(/<button[^>]*>/g) ?? [];
    expect(disabled.length).toBeGreaterThan(0);
    for (const button of disabled) expect(isDisabled(button)).toBe(true);
});

test('renders every CORS control as type=button so the connection form is never submitted', () => {
    const states: Partial<CorsPanelState>[] = [
        {},
        { phase: 'previewing' },
        { phase: 'preview', preview: previewFrom(previewBody()), confirmationUsable: true },
        { phase: 'preview', preview: previewFrom(manualBody()) },
        { phase: 'done', outcome: { kind: 'applied', rules: [] } },
        {
            phase: 'done',
            outcome: { kind: 'may-have-changed', code: null, write: null, manualInstructions: null },
        },
    ];

    for (const overrides of states) {
        const markup = renderControls(overrides);
        const buttons = markup.match(/<button[^>]*>/g) ?? [];
        expect(buttons.length).toBeGreaterThan(0);
        for (const button of buttons) expect(button).toContain('type="button"');
    }
});

test('never renders the confirmation token or request paths', () => {
    const markup = renderControls({
        phase: 'preview',
        preview: previewFrom(previewBody()),
        confirmationUsable: true,
    });

    expect(markup).not.toContain('opaque-token');
    expect(markup).not.toContain('/cors/preview');
    expect(markup).not.toContain('/cors/apply');
});

test('uses the same controls in Vietnamese', async () => {
    await i18n.changeLanguage('vi');
    try {
        const idle = renderControls();
        expect(idle).toContain('Cập nhật CORS');
        expect(idle).toContain('CORS bucket cho tải lên từ trình duyệt');

        const ready = renderControls({
            phase: 'preview',
            preview: previewFrom(previewBody()),
            confirmationUsable: true,
        });
        expect(ready).toContain('Áp dụng CORS');
        expect(ready).toContain('Bản xem trước sẵn sàng');

        const busy = renderControls({ phase: 'previewing' });
        expect(busy).toContain('Đang đọc CORS');
    } finally {
        await i18n.changeLanguage('en');
    }
});

test('keeps EN and VI CORS strings complete', () => {
    const locales = ['en', 'vi'].map(
        (language) =>
            JSON.parse(
                readFileSync(new URL(`../../resources/js/locales/${language}.json`, import.meta.url), 'utf8'),
            ) as { cloudCors: Record<string, string> },
    );
    const [en, vi] = locales;

    expect(Object.keys(vi.cloudCors).sort()).toEqual(Object.keys(en.cloudCors).sort());
    for (const [key, value] of Object.entries(en.cloudCors)) expect(value, key).toBeTruthy();
    for (const [key, value] of Object.entries(vi.cloudCors)) {
        expect(value, key).toBeTruthy();
        expect(value, key).not.toBe(en.cloudCors[key]);
    }
    expect(en.cloudCors.apply).toBe('Apply CORS');
    expect(vi.cloudCors.apply).toBe('Áp dụng CORS');
    expect(en.cloudCors.reasonRuleLimit).toMatch(/consolidate/);
    expect(vi.cloudCors.reasonRuleLimit).toMatch(/gộp/);
});

test('server renders the panel idle without requesting a preview', () => {
    const markup = renderToStaticMarkup(
        <CloudConnectionCorsPanel connectionId={12} onApplyPendingChange={() => undefined} />,
    );

    expect(markup).toContain('Update CORS');
    expect(markup).not.toContain('Apply CORS');
    expect(markup).not.toContain('/cors/preview');
});

test('cannot offer a write action when the contract payload is unusable', () => {
    const withoutRules = previewBody();
    delete withoutRules.current_rules;
    expect(parseCorsPreviewResponse(withoutRules)).toBeNull();

    const withoutDestination = previewBody();
    delete withoutDestination.destination;
    expect(parseCorsPreviewResponse(withoutDestination)).toBeNull();

    // An unusable payload only produces the safe retry state, never a confirmation.
    const markup = renderControls({ previewError: 'request' });
    expect(markup).not.toContain('Apply CORS');
    expect(buttonMarkup(markup, 'Preview again')).toContain('type="button"');
    expect(markup).not.toContain('Preview ready');
});
