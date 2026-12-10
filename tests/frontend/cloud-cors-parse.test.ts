/// <reference types="node" />
import { expect, test } from 'vitest';
import {
    classifyCorsApplyFailure,
    parseCorsApplyResponse,
    parseCorsPreviewFailure,
    parseCorsPreviewResponse,
} from '../../resources/js/components/cloudCORS';

type Body = Record<string, unknown>;

function corsRule(overrides: Record<string, unknown> = {}): Record<string, unknown> {
    return {
        id: 'rule-1',
        allowed_origins: ['https://other.example'],
        allowed_methods: ['GET'],
        allowed_headers: ['*'],
        expose_headers: ['ETag'],
        max_age_seconds: 3000,
        ...overrides,
    };
}

function proposalRule(overrides: Record<string, unknown> = {}): Record<string, unknown> {
    return {
        allowed_origins: ['https://pdrive.example'],
        allowed_methods: ['PUT'],
        allowed_headers: ['content-type'],
        ...overrides,
    };
}

function readyBody(): Body {
    return {
        status: 'ready',
        origin: 'https://pdrive.example',
        destination: 'https://s3.example/acme-files',
        current_rules: [corsRule()],
        proposal: { action: 'append', rule: proposalRule() },
        confirmation: 'opaque-token',
        expires_at: '2026-12-10T08:35:00Z',
        warnings: [],
    };
}

function manualBody(reason = 'wildcard_origin'): Body {
    return {
        status: 'manual',
        reason,
        origin: 'https://pdrive.example',
        destination: 'https://s3.example/acme-files',
        manual_instructions: 'Add this rule manually and keep every existing rule and its order.',
        warnings: ['Bucket CORS allows a wildcard origin.'],
    };
}

test('parses a ready preview with ordered rules and the single proposal, keeping the token out of the preview', () => {
    const parsed = parseCorsPreviewResponse(readyBody());
    expect(parsed).not.toBeNull();

    const { preview, confirmation } = parsed!;
    expect(preview.status).toBe('ready');
    expect(preview.reason).toBeNull();
    expect(preview.origin).toBe('https://pdrive.example');
    expect(preview.destination).toBe('https://s3.example/acme-files');
    expect(preview.rules.status).toBe('read');
    if (preview.rules.status !== 'read') throw new Error('expected readable rules');
    expect(preview.rules.rules).toHaveLength(1);
    expect(preview.rules.rules[0]).toEqual({
        id: 'rule-1',
        allowedOrigins: ['https://other.example'],
        allowedMethods: ['GET'],
        allowedHeaders: ['*'],
        exposeHeaders: ['ETag'],
        maxAgeSeconds: 3000,
    });
    expect(preview.proposal).toEqual({
        action: 'append',
        rule: {
            id: null,
            allowedOrigins: ['https://pdrive.example'],
            allowedMethods: ['PUT'],
            allowedHeaders: ['content-type'],
            exposeHeaders: [],
            maxAgeSeconds: null,
        },
    });
    expect(preview.warnings).toEqual([]);
    expect(preview.expiresAtMs).toBe(Date.parse('2026-12-10T08:35:00Z'));
    expect(confirmation).toEqual({ token: 'opaque-token', expiresAtMs: Date.parse('2026-12-10T08:35:00Z') });
    expect(Object.keys(preview)).not.toContain('confirmation');
    expect(JSON.stringify(preview)).not.toContain('opaque-token');
});

test('keeps an explicit empty rule set distinct from unreadable rules', () => {
    const empty = readyBody();
    empty.current_rules = [];
    expect(parseCorsPreviewResponse(empty)?.preview.rules).toEqual({ status: 'read', rules: [] });

    // Only a manual preview may carry rules pDrive could not read; a ready
    // preview always carries the current rules, so omitted/null means malformed.
    const manual = manualBody();
    delete manual.current_rules;
    expect(parseCorsPreviewResponse(manual)?.preview.rules).toEqual({ status: 'unreadable' });
});

test('rejects a ready preview without readable current rules or a usable destination', () => {
    const cases: Array<[string, Body]> = [
        ['omitted rules', readyBody()],
        ['null rules', { ...readyBody(), current_rules: null }],
        ['omitted destination', readyBody()],
        ['empty destination', { ...readyBody(), destination: '' }],
        ['blank destination', { ...readyBody(), destination: '   ' }],
        ['null destination', { ...readyBody(), destination: null }],
    ];
    delete cases[0][1].current_rules;
    delete cases[2][1].destination;

    for (const [name, body] of cases) {
        expect(parseCorsPreviewResponse(body), name).toBeNull();
    }
});

test('preserves rule order and optional rule fields', () => {
    const body = readyBody();
    body.current_rules = [
        corsRule({ id: 'first', max_age_seconds: undefined, expose_headers: undefined }),
        corsRule({ id: 'second', allowed_origins: ['https://second.example'] }),
    ];
    const parsed = parseCorsPreviewResponse(body)!;
    if (parsed.preview.rules.status !== 'read') throw new Error('expected readable rules');
    expect(parsed.preview.rules.rules.map((rule) => rule.id)).toEqual(['first', 'second']);
    expect(parsed.preview.rules.rules[0]).toMatchObject({ maxAgeSeconds: null, exposeHeaders: [] });
    expect(parsed.preview.rules.rules[1].allowedOrigins).toEqual(['https://second.example']);
});

test('refuses malformed preview payloads', () => {
    const cases: Array<[string, (body: Body) => void]> = [
        ['unknown status', (body) => (body.status = 'applying')],
        ['non-string status', (body) => (body.status = 1)],
        ['missing origin', (body) => delete body.origin],
        ['untrusted origin', (body) => (body.origin = 'http://localhost:8000')],
        ['origin with path', (body) => (body.origin = 'https://pdrive.example/app')],
        ['non-string destination', (body) => (body.destination = 42)],
        ['missing confirmation', (body) => delete body.confirmation],
        ['empty confirmation', (body) => (body.confirmation = '')],
        ['missing expiry', (body) => delete body.expires_at],
        ['expiry without zone', (body) => (body.expires_at = '2026-12-10T08:35:00')],
        ['expiry garbage', (body) => (body.expires_at = 'later')],
        ['non-array rules', (body) => (body.current_rules = 'none')],
        ['rule without origins', (body) => (body.current_rules = [{ allowed_methods: ['GET'] }])],
        ['rule without methods', (body) => (body.current_rules = [{ allowed_origins: ['https://x.example'] }])],
        ['rule with string origin', (body) => (body.current_rules = [corsRule({ allowed_origins: 'https://x' })])],
        ['rule with negative max age', (body) => (body.current_rules = [corsRule({ max_age_seconds: -1 })])],
        ['rule with string max age', (body) => (body.current_rules = [corsRule({ max_age_seconds: '300' })])],
        ['rule with numeric id', (body) => (body.current_rules = [corsRule({ id: 7 })])],
        ['missing proposal', (body) => delete body.proposal],
        ['non-append action', (body) => (body.proposal = { action: 'replace', rule: proposalRule() })],
        [
            'proposal for another origin',
            (body) =>
                (body.proposal = {
                    action: 'append',
                    rule: proposalRule({ allowed_origins: ['https://evil.example'] }),
                }),
        ],
        [
            'proposal without PUT',
            (body) => (body.proposal = { action: 'append', rule: proposalRule({ allowed_methods: ['GET'] }) }),
        ],
        [
            'proposal without content-type',
            (body) => (body.proposal = { action: 'append', rule: proposalRule({ allowed_headers: ['x-amz-date'] }) }),
        ],
        ['warnings not strings', (body) => (body.warnings = [42])],
        ['manual instructions not a string', (body) => (body.manual_instructions = { text: 'x' })],
    ];

    for (const [name, mutate] of cases) {
        const body = readyBody();
        mutate(body);
        expect(parseCorsPreviewResponse(body), name).toBeNull();
    }
});

test('refuses contradictory preview payloads', () => {
    const cases: Array<[string, Body]> = [
        ['ready with a manual reason', { ...readyBody(), reason: 'wildcard_origin' }],
        ['manual without a reason', { ...manualBody(), reason: undefined }],
        ['manual with an unknown reason', manualBody('something_else')],
        ['manual with a confirmation', { ...manualBody(), confirmation: 'opaque-token' }],
        ['manual with a proposal', { ...manualBody(), proposal: { action: 'append', rule: proposalRule() } }],
        [
            'already configured with a proposal',
            {
                status: 'already_configured',
                origin: 'https://pdrive.example',
                current_rules: [corsRule()],
                proposal: { action: 'append', rule: proposalRule() },
            },
        ],
        [
            'already configured without readable rules',
            { status: 'already_configured', origin: 'https://pdrive.example' },
        ],
        [
            'already configured with a confirmation',
            {
                status: 'already_configured',
                origin: 'https://pdrive.example',
                current_rules: [corsRule()],
                confirmation: 'opaque-token',
            },
        ],
        ['ready with a malformed confirmation', { ...readyBody(), confirmation: 42 }],
    ];

    for (const [name, body] of cases) {
        expect(parseCorsPreviewResponse(body), name).toBeNull();
    }
});

test('parses manual and already-configured previews without a confirmation or write proposal', () => {
    const manual = parseCorsPreviewResponse(manualBody('rule_limit'))!;
    expect(manual.confirmation).toBeNull();
    expect(manual.preview.status).toBe('manual');
    expect(manual.preview.reason).toBe('rule_limit');
    expect(manual.preview.rules.status).toBe('unreadable');
    expect(manual.preview.manualInstructions).toBe(
        'Add this rule manually and keep every existing rule and its order.',
    );
    expect(manual.preview.proposal).toBeNull();

    const already = {
        status: 'already_configured',
        origin: 'https://pdrive.example',
        destination: 'https://s3.example/bucket',
        current_rules: [],
    };
    const parsed = parseCorsPreviewResponse(already)!;
    expect(parsed.confirmation).toBeNull();
    expect(parsed.preview.status).toBe('already_configured');
    expect(parsed.preview.reason).toBeNull();
    expect(parsed.preview.rules).toEqual({ status: 'read', rules: [] });
});

test('parses apply success only when the write evidence is complete', () => {
    const appliedRules = [corsRule()];
    const applied = parseCorsApplyResponse({
        status: 'applied',
        origin: 'https://pdrive.example',
        destination: 'https://s3.example/bucket',
        attempted: true,
        applied: true,
        verified: true,
        already_configured: false,
        rules: appliedRules,
    });
    expect(applied.kind).toBe('applied');
    if (applied.kind !== 'applied') throw new Error('expected an applied result');
    expect(applied.rules).toHaveLength(1);
    expect(applied.rules[0].id).toBe('rule-1');

    const unchanged = parseCorsApplyResponse({
        status: 'unchanged',
        origin: 'https://pdrive.example',
        destination: 'https://s3.example/bucket',
        attempted: false,
        applied: false,
        verified: false,
        already_configured: true,
        rules: [],
    });
    expect(unchanged).toEqual({ kind: 'unchanged', rules: [] });

    const unverified = parseCorsApplyResponse({
        status: 'applied',
        attempted: true,
        applied: true,
        verified: false,
        already_configured: false,
        rules: [corsRule()],
    });
    expect(unverified).toEqual({
        kind: 'unverified',
        write: { attempted: true, applied: true, verified: false },
    });

    const contradiction = parseCorsApplyResponse({
        status: 'applied',
        attempted: false,
        applied: true,
        verified: true,
        already_configured: false,
        rules: [corsRule()],
    });
    expect(contradiction).toEqual({ kind: 'unverified', write: null });
});

test('treats a malformed successful apply payload as unknown rather than success', () => {
    expect(parseCorsApplyResponse({ status: 'applied' })).toEqual({ kind: 'malformed' });
    expect(
        parseCorsApplyResponse({
            status: 'applied',
            attempted: true,
            applied: true,
            verified: true,
            already_configured: false,
        }),
    ).toEqual({ kind: 'unverified', write: null });
    expect(
        parseCorsApplyResponse({
            status: 'unchanged',
            attempted: true,
            applied: true,
            verified: true,
            already_configured: true,
            rules: [],
        }),
    ).toEqual({ kind: 'unverified', write: null });
    expect(parseCorsApplyResponse(null)).toEqual({ kind: 'malformed' });
});

test('classifies apply failures as not applied or as possibly changed', () => {
    expect(classifyCorsApplyFailure(409, { code: 'cors_stale' })).toEqual({
        kind: 'not-applied',
        code: 'cors_stale',
        write: null,
        manualInstructions: null,
    });
    expect(classifyCorsApplyFailure(409, { code: 'confirmation_expired' })).toMatchObject({
        kind: 'not-applied',
        code: 'confirmation_expired',
    });
    expect(classifyCorsApplyFailure(422, { code: 'confirmation_invalid' })).toMatchObject({
        kind: 'not-applied',
        code: 'confirmation_invalid',
    });
    expect(
        classifyCorsApplyFailure(409, { code: 'cors_rule_limit', manual_instructions: 'consolidate rules' }),
    ).toMatchObject({
        kind: 'not-applied',
        code: 'cors_rule_limit',
        manualInstructions: 'consolidate rules',
    });
    expect(classifyCorsApplyFailure(403, { code: 'cors_denied' })).toMatchObject({
        kind: 'not-applied',
        code: 'cors_denied',
    });
    expect(
        classifyCorsApplyFailure(502, {
            code: 'cors_readback_failed',
            attempted: true,
            applied: true,
            verified: false,
        }),
    ).toEqual({
        kind: 'may-have-changed',
        code: 'cors_readback_failed',
        write: { attempted: true, applied: true, verified: false },
        manualInstructions: null,
    });
    expect(
        classifyCorsApplyFailure(500, {
            code: 'cors_apply_unconfirmed',
            attempted: true,
            applied: true,
            verified: false,
        }),
    ).toMatchObject({ kind: 'may-have-changed', code: 'cors_apply_unconfirmed' });
    // A readback code proves a write was attempted; `applied: false` contradicts
    // it, so the client fails closed and reports the provider as possibly changed.
    expect(
        classifyCorsApplyFailure(502, {
            code: 'cors_readback_failed',
            attempted: true,
            applied: false,
            verified: false,
        }),
    ).toEqual({
        kind: 'may-have-changed',
        code: 'cors_readback_failed',
        write: { attempted: true, applied: false, verified: false },
        manualInstructions: null,
    });
    expect(
        classifyCorsApplyFailure(500, {
            code: 'cors_apply_unconfirmed',
            attempted: true,
            applied: false,
            verified: false,
        }),
    ).toEqual({
        kind: 'may-have-changed',
        code: 'cors_apply_unconfirmed',
        write: { attempted: true, applied: false, verified: false },
        manualInstructions: null,
    });
    expect(classifyCorsApplyFailure(502, { code: 'provider_failure', attempted: 'true', applied: true })).toMatchObject(
        { kind: 'may-have-changed', write: null },
    );
    expect(classifyCorsApplyFailure(409, { code: 'cors_stale', applied: true })).toMatchObject({
        kind: 'may-have-changed',
    });
});

test('treats a server-side failure without usable write evidence as possibly changed', () => {
    // A 5xx from the app, a proxy, or a gateway can arrive after the provider PUT
    // happened; absence of evidence is not evidence of no write.
    expect(classifyCorsApplyFailure(500, { detail: 'Internal Server Error' })).toEqual({
        kind: 'may-have-changed',
        code: 'request',
        write: null,
        manualInstructions: null,
    });
    expect(classifyCorsApplyFailure(502, { code: 'provider_failure' })).toEqual({
        kind: 'may-have-changed',
        code: 'provider_failure',
        write: null,
        manualInstructions: null,
    });
    expect(classifyCorsApplyFailure(503, { code: 'unavailable' })).toMatchObject({
        kind: 'may-have-changed',
        code: 'unavailable',
        write: null,
    });
    expect(classifyCorsApplyFailure(500, { code: 'internal', manual_instructions: 'check the bucket' })).toEqual({
        kind: 'may-have-changed',
        code: 'request',
        write: null,
        manualInstructions: 'check the bucket',
    });

    // Definitive pre-write client errors keep their not-applied meaning.
    expect(classifyCorsApplyFailure(400, { detail: 'bad request' })).toEqual({
        kind: 'not-applied',
        code: 'request',
        write: null,
        manualInstructions: null,
    });
    expect(classifyCorsApplyFailure(409, { code: 'cors_stale' })).toMatchObject({ kind: 'not-applied' });

    // Explicit write evidence stays authoritative even on a 5xx.
    expect(
        classifyCorsApplyFailure(500, {
            code: 'provider_failure',
            attempted: false,
            applied: false,
            verified: false,
        }),
    ).toEqual({
        kind: 'not-applied',
        code: 'provider_failure',
        write: { attempted: false, applied: false, verified: false },
        manualInstructions: null,
    });
    expect(
        classifyCorsApplyFailure(500, {
            code: 'provider_failure',
            attempted: true,
            applied: false,
            verified: false,
        }),
    ).toEqual({
        kind: 'not-applied',
        code: 'provider_failure',
        write: { attempted: true, applied: false, verified: false },
        manualInstructions: null,
    });
});

test('maps statuses to safe apply error codes without echoing provider bodies', () => {
    const cases: Array<[number, unknown, string]> = [
        [401, null, 'session'],
        [419, null, 'session'],
        [404, null, 'notFound'],
        [409, { code: 'inactive' }, 'inactive'],
        [422, { code: 'origin_untrusted' }, 'origin_untrusted'],
        [422, { code: 'unsupported_provider' }, 'unsupported_provider'],
        [503, { code: 'unavailable' }, 'unavailable'],
        [502, { code: 'provider_failure' }, 'provider_failure'],
        [409, { code: 'unexpected' }, 'request'],
        [500, { detail: 'pq: secret provider body' }, 'request'],
    ];

    for (const [status, body, code] of cases) {
        const failure = classifyCorsApplyFailure(status, body);
        expect(failure.code).toBe(code);
        expect(JSON.stringify(failure)).not.toContain('secret provider body');
    }
});

test('maps preview failures to safe retryable codes', () => {
    const cases: Array<[number, unknown, string]> = [
        [401, null, 'session'],
        [419, null, 'session'],
        [404, null, 'notFound'],
        [422, { code: 'origin_untrusted' }, 'origin_untrusted'],
        [422, { code: 'unsupported_provider' }, 'unsupported_provider'],
        [409, { code: 'inactive' }, 'inactive'],
        [503, { code: 'unavailable' }, 'unavailable'],
        [502, { code: 'provider_failure' }, 'provider_failure'],
        [500, { detail: 'raw provider body' }, 'request'],
        [400, null, 'request'],
    ];

    for (const [status, body, code] of cases) {
        expect(parseCorsPreviewFailure(status, body)).toBe(code);
    }
});
