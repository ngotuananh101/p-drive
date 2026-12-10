/**
 * Bucket CORS preview/apply client logic for the connection edit dialog.
 *
 * The backend contract lives in
 * `docs/superpowers/evidence/2026-12-10-upload-cors/backend/CONTRACT.md`. Every
 * parser here is deliberately strict and fails closed: a payload that does not
 * show complete, consistent write evidence is never reported as a verified
 * write, and a confirmation token is kept in memory only.
 */

export type CorsRule = {
    id: string | null;
    allowedOrigins: string[];
    allowedMethods: string[];
    allowedHeaders: string[];
    exposeHeaders: string[];
    maxAgeSeconds: number | null;
};

export type CorsRulesRead = { status: 'read'; rules: CorsRule[] } | { status: 'unreadable' };

export type CorsProposal = { action: 'append'; rule: CorsRule };

export type CorsPreviewStatus = 'ready' | 'already_configured' | 'manual';

export type CorsManualReason =
    | 'wildcard_origin'
    | 'rule_limit'
    | 'provider_denied'
    | 'provider_unsupported'
    | 'not_round_trippable';

export type CorsPreview = {
    status: CorsPreviewStatus;
    reason: CorsManualReason | null;
    origin: string;
    destination: string | null;
    rules: CorsRulesRead;
    proposal: CorsProposal | null;
    manualInstructions: string | null;
    warnings: string[];
    expiresAtMs: number | null;
};

/** The opaque single-use token is deliberately never part of `CorsPreview`. */
export type CorsConfirmation = { token: string; expiresAtMs: number };

export type ParsedCorsPreview = { preview: CorsPreview; confirmation: CorsConfirmation | null };

export type CorsPreviewErrorCode =
    | 'session'
    | 'notFound'
    | 'origin_untrusted'
    | 'inactive'
    | 'unavailable'
    | 'unsupported_provider'
    | 'provider_failure'
    | 'request';

export type CorsApplyErrorCode =
    | 'session'
    | 'notFound'
    | 'confirmation_invalid'
    | 'confirmation_expired'
    | 'cors_stale'
    | 'cors_rule_limit'
    | 'cors_wildcard_origin'
    | 'cors_denied'
    | 'cors_unsupported'
    | 'cors_not_round_trippable'
    | 'cors_readback_failed'
    | 'cors_readback_mismatch'
    | 'cors_apply_unconfirmed'
    | 'origin_untrusted'
    | 'inactive'
    | 'unavailable'
    | 'unsupported_provider'
    | 'provider_failure'
    | 'request';

export type CorsWriteEvidence = {
    attempted: boolean;
    applied: boolean | null;
    verified: boolean | null;
};

export type CorsApplySuccess =
    | { kind: 'applied'; rules: CorsRule[] }
    | { kind: 'unchanged'; rules: CorsRule[] }
    | { kind: 'unverified'; write: CorsWriteEvidence | null }
    | { kind: 'malformed' };

export type CorsApplyFailure =
    | {
          kind: 'not-applied';
          code: CorsApplyErrorCode;
          write: CorsWriteEvidence | null;
          manualInstructions: string | null;
      }
    | {
          kind: 'may-have-changed';
          code: CorsApplyErrorCode | null;
          write: CorsWriteEvidence | null;
          manualInstructions: string | null;
      };

export type CorsOutcome =
    | { kind: 'applied'; rules: CorsRule[] }
    | { kind: 'unchanged'; rules: CorsRule[] }
    | {
          kind: 'may-have-changed';
          code: CorsApplyErrorCode | null;
          write: CorsWriteEvidence | null;
          manualInstructions: string | null;
      }
    | {
          kind: 'not-applied';
          code: CorsApplyErrorCode;
          write: CorsWriteEvidence | null;
          manualInstructions: string | null;
      };

export type CorsPanelState = {
    phase: 'idle' | 'previewing' | 'preview' | 'applying' | 'done';
    preview: CorsPreview | null;
    previewError: CorsPreviewErrorCode | null;
    confirmationUsable: boolean;
    confirmationExpired: boolean;
    outcome: CorsOutcome | null;
};

export class CorsRequestError extends Error {
    readonly code: 'session' | 'request';

    constructor(code: 'session' | 'request') {
        super(code);
        this.name = 'CorsRequestError';
        this.code = code;
    }
}

const manualReasons: readonly CorsManualReason[] = [
    'wildcard_origin',
    'rule_limit',
    'provider_denied',
    'provider_unsupported',
    'not_round_trippable',
];

const applyCodes: readonly CorsApplyErrorCode[] = [
    'confirmation_invalid',
    'confirmation_expired',
    'cors_stale',
    'cors_rule_limit',
    'cors_wildcard_origin',
    'cors_denied',
    'cors_unsupported',
    'cors_not_round_trippable',
    'cors_readback_failed',
    'cors_readback_mismatch',
    'cors_apply_unconfirmed',
    'origin_untrusted',
    'inactive',
    'unavailable',
    'unsupported_provider',
    'provider_failure',
];

const previewCodes: readonly CorsPreviewErrorCode[] = [
    'origin_untrusted',
    'inactive',
    'unavailable',
    'unsupported_provider',
    'provider_failure',
];

// The trusted origin is scheme + host + non-default port; a path, query, or
// fragment can never be part of it.
const originPattern = /^https:\/\/[^\s/?#]+$/u;
const expiryPattern = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?Z$/u;
const maxTokenLength = 4096;
const maxTextLength = 8192;

function isRecord(value: unknown): value is Record<string, unknown> {
    return typeof value === 'object' && value !== null && !Array.isArray(value);
}

function isStringArray(value: unknown): value is string[] {
    return Array.isArray(value) && value.every((item) => typeof item === 'string');
}

function parseRule(value: unknown): CorsRule | null {
    if (!isRecord(value)) return null;
    const { id, allowed_origins, allowed_methods, allowed_headers, expose_headers, max_age_seconds } = value;
    if (id !== undefined && id !== null && typeof id !== 'string') return null;
    if (!isStringArray(allowed_origins) || !isStringArray(allowed_methods)) return null;
    if (allowed_headers !== undefined && !isStringArray(allowed_headers)) return null;
    if (expose_headers !== undefined && !isStringArray(expose_headers)) return null;
    if (max_age_seconds !== undefined && max_age_seconds !== null) {
        if (typeof max_age_seconds !== 'number' || !Number.isSafeInteger(max_age_seconds) || max_age_seconds < 0) {
            return null;
        }
    }

    return {
        id: typeof id === 'string' && id !== '' ? id : null,
        allowedOrigins: allowed_origins.slice(),
        allowedMethods: allowed_methods.slice(),
        allowedHeaders: allowed_headers === undefined ? [] : allowed_headers.slice(),
        exposeHeaders: expose_headers === undefined ? [] : expose_headers.slice(),
        maxAgeSeconds: typeof max_age_seconds === 'number' ? max_age_seconds : null,
    };
}

function parseRules(value: unknown): CorsRule[] | null {
    if (!Array.isArray(value)) return null;
    const rules: CorsRule[] = [];
    for (const item of value) {
        const rule = parseRule(item);
        if (!rule) return null;
        rules.push(rule);
    }

    return rules;
}

function parseRulesRead(value: unknown): CorsRulesRead | null {
    if (value === undefined || value === null) return { status: 'unreadable' };
    const rules = parseRules(value);

    return rules === null ? null : { status: 'read', rules };
}

function parseWarnings(value: unknown): string[] | null {
    if (value === undefined || value === null) return [];
    if (!isStringArray(value)) return null;

    return value.slice();
}

function parseText(value: unknown): string | null {
    if (value === undefined || value === null) return null;
    if (typeof value !== 'string' || value.length > maxTextLength) return null;

    return value;
}

function parseProposal(value: unknown, origin: string): CorsProposal | null {
    if (!isRecord(value) || value.action !== 'append') return null;
    const rule = parseRule(value.rule);
    if (!rule) return null;
    const exactOrigin = rule.allowedOrigins.length === 1 && rule.allowedOrigins[0] === origin;
    const allowsPut = rule.allowedMethods.some((method) => method.toUpperCase() === 'PUT');
    const allowsContentType = rule.allowedHeaders.some((header) => header.toLowerCase() === 'content-type');
    if (!exactOrigin || !allowsPut || !allowsContentType) return null;

    return { action: 'append', rule };
}

/**
 * Parses a preview response. Returns `null` for anything that is malformed or
 * self-contradictory: a ready status without usable write evidence, a manual
 * status that still carries a token, or a proposal that differs from the exact
 * trusted-origin PUT rule.
 */
export function parseCorsPreviewResponse(body: unknown): ParsedCorsPreview | null {
    if (!isRecord(body)) return null;

    const status = body.status;
    if (status !== 'ready' && status !== 'already_configured' && status !== 'manual') return null;

    const origin = body.origin;
    if (typeof origin !== 'string' || !originPattern.test(origin)) return null;

    const destination =
        body.destination === undefined || body.destination === null
            ? null
            : typeof body.destination === 'string' && body.destination.trim() !== ''
              ? body.destination
              : undefined;
    if (destination === undefined) return null;

    const rules = parseRulesRead(body.current_rules);
    if (!rules) return null;

    const warnings = parseWarnings(body.warnings);
    if (!warnings) return null;

    const manualInstructions = parseText(body.manual_instructions);
    if (body.manual_instructions !== undefined && manualInstructions === null) return null;

    const rawReason = body.reason;
    let reason: CorsManualReason | null | undefined;
    if (rawReason === undefined || rawReason === null || rawReason === '') {
        reason = null;
    } else if (typeof rawReason === 'string' && manualReasons.includes(rawReason as CorsManualReason)) {
        reason = rawReason as CorsManualReason;
    } else {
        reason = undefined;
    }
    if (reason === undefined) return null;

    const hasTokenField = body.confirmation !== undefined || body.expires_at !== undefined;
    const hasProposalField = body.proposal !== undefined && body.proposal !== null;

    if (status === 'ready') {
        if (reason !== null) return null;
        // The contract always carries the bucket destination and the readable
        // current rules for a ready preview; without them an Apply action could
        // overwrite a configuration pDrive never saw.
        if (destination === null) return null;
        if (rules.status !== 'read') return null;
        if (typeof body.confirmation !== 'string' || body.confirmation.trim() === '') return null;
        if (body.confirmation.length > maxTokenLength) return null;
        if (typeof body.expires_at !== 'string' || !expiryPattern.test(body.expires_at)) return null;
        const expiresAtMs = Date.parse(body.expires_at);
        if (!Number.isFinite(expiresAtMs)) return null;
        const proposal = parseProposal(body.proposal, origin);
        if (!proposal) return null;

        return {
            preview: {
                status,
                reason: null,
                origin,
                destination,
                rules,
                proposal,
                manualInstructions,
                warnings,
                expiresAtMs,
            },
            confirmation: { token: body.confirmation, expiresAtMs },
        };
    }

    if (status === 'manual') {
        if (reason === null) return null;
    } else if (reason !== null) {
        return null;
    }
    if (hasTokenField || hasProposalField) return null;
    if (status === 'already_configured' && rules.status !== 'read') return null;

    return {
        preview: {
            status,
            reason,
            origin,
            destination,
            rules,
            proposal: null,
            manualInstructions,
            warnings,
            expiresAtMs: null,
        },
        confirmation: null,
    };
}

function readCode(body: unknown): string | null {
    return isRecord(body) && typeof body.code === 'string' ? body.code : null;
}

export function parseCorsPreviewFailure(status: number, body: unknown): CorsPreviewErrorCode {
    if (status === 401 || status === 419) return 'session';
    if (status === 404) return 'notFound';
    const code = readCode(body);
    if (code && previewCodes.includes(code as CorsPreviewErrorCode)) {
        return code as CorsPreviewErrorCode;
    }
    if (status === 503) return 'unavailable';
    if (status === 502) return 'provider_failure';

    return 'request';
}

function applyFailureCode(status: number, body: unknown): CorsApplyErrorCode {
    if (status === 401 || status === 419) return 'session';
    if (status === 404) return 'notFound';
    const code = readCode(body);
    if (code && applyCodes.includes(code as CorsApplyErrorCode)) {
        return code as CorsApplyErrorCode;
    }
    if (status === 503) return 'unavailable';
    if (status === 502) return 'provider_failure';

    return 'request';
}

function readWriteEvidence(body: Record<string, unknown>): {
    write: CorsWriteEvidence | null;
    ambiguous: boolean;
} {
    const attemptedRaw = body.attempted;
    const appliedRaw = body.applied;
    const verifiedRaw = body.verified;
    if (attemptedRaw === undefined && appliedRaw === undefined && verifiedRaw === undefined) {
        return { write: null, ambiguous: false };
    }

    const attempted = typeof attemptedRaw === 'boolean' ? attemptedRaw : null;
    const applied = typeof appliedRaw === 'boolean' ? appliedRaw : null;
    const verified = typeof verifiedRaw === 'boolean' ? verifiedRaw : null;
    if (attempted === null) return { write: null, ambiguous: true };
    if (appliedRaw !== undefined && applied === null) return { write: null, ambiguous: true };
    if (verifiedRaw !== undefined && verified === null) return { write: null, ambiguous: true };
    if (!attempted && applied === true) return { write: null, ambiguous: true };
    if (attempted && applied === null) return { write: null, ambiguous: true };

    return { write: { attempted, applied, verified }, ambiguous: false };
}

/**
 * Classifies a non-2xx apply response. A provider write is only reported as
 * "not applied" when the response carries no evidence of an attempt; tied or
 * contradictory flags are treated as possibly changed and never retried.
 */
export function classifyCorsApplyFailure(status: number, body: unknown): CorsApplyFailure {
    const record = isRecord(body) ? body : {};
    const code = applyFailureCode(status, body);
    const manualInstructions = parseText(record.manual_instructions);
    const { write, ambiguous } = readWriteEvidence(record);

    // These codes only exist after a provider write was attempted, so any
    // contradictory flags mean the provider may have changed; never retry.
    const writeAttemptedCode =
        code === 'cors_apply_unconfirmed' || code === 'cors_readback_failed' || code === 'cors_readback_mismatch';
    // A 5xx can come from the app, a proxy, or a gateway after the provider PUT
    // already happened; absent write evidence is not evidence of no write.
    const unevidencedServerFailure = status >= 500 && write === null;
    if (
        ambiguous ||
        unevidencedServerFailure ||
        writeAttemptedCode ||
        (write?.attempted === true && write.applied !== false)
    ) {
        return {
            kind: 'may-have-changed',
            code: code === 'session' || code === 'notFound' ? null : code,
            write: ambiguous ? null : write,
            manualInstructions,
        };
    }

    return { kind: 'not-applied', code, write, manualInstructions };
}

/**
 * Parses a 2xx apply response. Only complete applied/verified evidence becomes
 * `applied`; anything inconsistent or unreadable is reported as unverified so
 * the caller can tell the user the provider may have changed.
 */
export function parseCorsApplyResponse(body: unknown): CorsApplySuccess {
    if (!isRecord(body)) return { kind: 'malformed' };
    const status = body.status;
    if (status !== 'applied' && status !== 'unchanged') return { kind: 'malformed' };

    const attempted = typeof body.attempted === 'boolean' ? body.attempted : null;
    const applied = typeof body.applied === 'boolean' ? body.applied : null;
    const verified = typeof body.verified === 'boolean' ? body.verified : null;
    const alreadyConfigured = typeof body.already_configured === 'boolean' ? body.already_configured : null;
    const rules = Array.isArray(body.rules) ? parseRules(body.rules) : null;
    if (attempted === null || applied === null || alreadyConfigured === null) return { kind: 'malformed' };

    if (status === 'applied') {
        if (!attempted || !applied || alreadyConfigured) return { kind: 'unverified', write: null };
        if (verified !== true) {
            return { kind: 'unverified', write: { attempted: true, applied: true, verified } };
        }
        if (!rules) return { kind: 'unverified', write: null };

        return { kind: 'applied', rules };
    }

    if (attempted || applied || !alreadyConfigured) return { kind: 'unverified', write: null };
    if (!rules) return { kind: 'unverified', write: null };

    return { kind: 'unchanged', rules };
}

export function xsrfTokenFromCookie(cookie: string): string | null {
    const item = cookie.split('; ').find((entry) => entry.startsWith('XSRF-TOKEN='));
    if (!item) return null;
    try {
        const token = decodeURIComponent(item.slice('XSRF-TOKEN='.length));

        return token.trim() === '' ? null : token;
    } catch {
        return null;
    }
}

export function readXsrfToken(): string | null {
    if (typeof document === 'undefined') return null;

    return xsrfTokenFromCookie(document.cookie);
}

export async function postCorsPreview(
    connectionId: number,
    xsrfToken: string,
    fetchImpl: typeof fetch = fetch,
): Promise<Response> {
    const token = xsrfToken.trim();
    if (!token) throw new CorsRequestError('session');
    try {
        return await fetchImpl(`/clouds/${connectionId}/cors/preview`, {
            method: 'POST',
            credentials: 'same-origin',
            redirect: 'error',
            headers: { Accept: 'application/json', 'X-XSRF-TOKEN': token },
        });
    } catch {
        throw new CorsRequestError('request');
    }
}

export async function postCorsApply(
    connectionId: number,
    confirmation: string,
    xsrfToken: string,
    fetchImpl: typeof fetch = fetch,
): Promise<Response> {
    const value = confirmation.trim();
    const token = xsrfToken.trim();
    if (!value) throw new CorsRequestError('request');
    if (!token) throw new CorsRequestError('session');
    try {
        return await fetchImpl(`/clouds/${connectionId}/cors/apply`, {
            method: 'POST',
            credentials: 'same-origin',
            redirect: 'error',
            headers: {
                Accept: 'application/json',
                'Content-Type': 'application/json',
                'X-XSRF-TOKEN': token,
            },
            body: JSON.stringify({ confirmation: value }),
        });
    } catch {
        throw new CorsRequestError('request');
    }
}

async function readJson(response: Response): Promise<unknown> {
    try {
        return await response.json();
    } catch {
        return null;
    }
}

function initialState(): CorsPanelState {
    return {
        phase: 'idle',
        preview: null,
        previewError: null,
        confirmationUsable: false,
        confirmationExpired: false,
        outcome: null,
    };
}

export type CorsControllerOptions = {
    connectionId: number;
    fetchImpl?: typeof fetch;
    xsrfToken?: () => string | null;
    now?: () => number;
};

/**
 * Drives the preview/apply panel. A confirmation is requested only from an
 * explicit user action, is cleared as soon as an apply is sent (single use), and
 * a late result from a previous connection or a closed panel is ignored.
 */
export class CloudCorsController {
    private state: CorsPanelState = initialState();
    private listeners = new Set<() => void>();
    private generation = 0;
    private token: CorsConfirmation | null = null;
    private applying = false;
    private readonly connectionId: number;
    private readonly fetchImpl: typeof fetch | undefined;
    private readonly tokenProvider: () => string | null;
    private readonly clock: () => number;

    constructor(options: CorsControllerOptions) {
        this.connectionId = options.connectionId;
        this.fetchImpl = options.fetchImpl;
        this.tokenProvider = options.xsrfToken ?? readXsrfToken;
        this.clock = options.now ?? Date.now;
    }

    getState = (): CorsPanelState => this.state;

    subscribe = (listener: () => void): (() => void) => {
        this.listeners.add(listener);

        return () => {
            this.listeners.delete(listener);
        };
    };

    /** Invalidates in-flight results, drops the token, and returns to idle. */
    dispose() {
        this.generation += 1;
        this.token = null;
        this.applying = false;
        this.set(initialState());
    }

    private set(state: CorsPanelState) {
        this.state = state;
        for (const listener of this.listeners) listener();
    }

    /**
     * Drops a confirmation that the local clock has passed without any request.
     * The panel uses this so an expired Apply action is never offered.
     */
    refreshExpiry() {
        if (!this.token || this.clock() < this.token.expiresAtMs) return;
        this.token = null;
        this.set({ ...this.state, confirmationUsable: false, confirmationExpired: true });
    }

    private confirmationFlags(): Pick<CorsPanelState, 'confirmationUsable' | 'confirmationExpired'> {
        if (!this.token) return { confirmationUsable: false, confirmationExpired: false };
        const expired = this.clock() >= this.token.expiresAtMs;

        return { confirmationUsable: !expired, confirmationExpired: expired };
    }

    async preview(): Promise<void> {
        if (this.state.phase === 'previewing' || this.state.phase === 'applying') return;
        const xsrfToken = this.tokenProvider();
        if (!xsrfToken || xsrfToken.trim() === '') {
            this.token = null;
            this.set({ ...initialState(), previewError: 'session' });

            return;
        }

        const generation = ++this.generation;
        this.token = null;
        this.set({ ...initialState(), phase: 'previewing' });

        try {
            const response = await postCorsPreview(this.connectionId, xsrfToken, this.fetchImpl ?? fetch);
            if (generation !== this.generation) return;
            const body = await readJson(response);
            if (generation !== this.generation) return;
            if (!response.ok) {
                this.set({ ...initialState(), previewError: parseCorsPreviewFailure(response.status, body) });

                return;
            }
            const parsed = parseCorsPreviewResponse(body);
            if (!parsed) {
                this.set({ ...initialState(), previewError: 'request' });

                return;
            }
            this.token = parsed.confirmation;
            this.set({
                phase: 'preview',
                preview: parsed.preview,
                previewError: null,
                ...this.confirmationFlags(),
                outcome: null,
            });
        } catch {
            if (generation === this.generation) this.set({ ...initialState(), previewError: 'request' });
        }
    }

    async apply(): Promise<void> {
        if (this.applying || this.state.phase !== 'preview') return;
        const preview = this.state.preview;
        if (!preview || preview.status !== 'ready') return;

        const confirmation = this.token;
        if (!confirmation) {
            this.set({ ...this.state, confirmationUsable: false });

            return;
        }
        if (this.clock() >= confirmation.expiresAtMs) {
            this.token = null;
            this.set({ ...this.state, confirmationUsable: false, confirmationExpired: true });

            return;
        }
        const xsrfToken = this.tokenProvider();
        if (!xsrfToken || xsrfToken.trim() === '') {
            this.token = null;
            this.finish({ kind: 'not-applied', code: 'session', write: null, manualInstructions: null });

            return;
        }

        this.applying = true;
        // The confirmation is single use: clear it before the request so no
        // retry can ever reuse it, even after a lost response.
        this.token = null;
        const generation = ++this.generation;
        this.set({
            phase: 'applying',
            preview,
            previewError: null,
            confirmationUsable: false,
            confirmationExpired: false,
            outcome: null,
        });

        try {
            const response = await postCorsApply(
                this.connectionId,
                confirmation.token,
                xsrfToken,
                this.fetchImpl ?? fetch,
            );
            if (generation !== this.generation) return;
            const body = await readJson(response);
            if (generation !== this.generation) return;

            if (response.ok) {
                const parsed = parseCorsApplyResponse(body);
                if (parsed.kind === 'applied') {
                    this.finish({ kind: 'applied', rules: parsed.rules });
                } else if (parsed.kind === 'unchanged') {
                    this.finish({ kind: 'unchanged', rules: parsed.rules });
                } else {
                    this.finish({
                        kind: 'may-have-changed',
                        code: null,
                        write: parsed.kind === 'unverified' ? parsed.write : null,
                        manualInstructions: null,
                    });
                }

                return;
            }

            this.finish(classifyCorsApplyFailure(response.status, body));
        } catch {
            if (generation === this.generation) {
                this.finish({ kind: 'may-have-changed', code: null, write: null, manualInstructions: null });
            }
        } finally {
            this.applying = false;
        }
    }

    private finish(outcome: CorsOutcome) {
        this.token = null;
        this.set({
            phase: outcome.kind === 'not-applied' ? 'idle' : 'done',
            preview: null,
            previewError: null,
            confirmationUsable: false,
            confirmationExpired: false,
            outcome,
        });
    }
}
