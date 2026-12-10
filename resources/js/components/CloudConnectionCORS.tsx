import { Button } from '@heroui/react';
import { useEffect, useState, useSyncExternalStore } from 'react';
import { useTranslation } from 'react-i18next';
import {
    CloudCorsController,
    type CorsApplyErrorCode,
    type CorsManualReason,
    type CorsOutcome,
    type CorsPanelState,
    type CorsPreview,
    type CorsPreviewErrorCode,
    type CorsRule,
    type CorsRulesRead,
} from './cloudCORS';
import { PendingButton } from './PendingButton';

const noticeClass = 'text-xs text-auth-muted';
const errorClass = 'text-xs text-danger';
const codeClass =
    'max-h-40 overflow-y-auto whitespace-pre-wrap wrap-anywhere rounded-auth border border-auth-divider bg-auth-subtle p-2 font-mono text-[11px]';

const previewErrorMessages = {
    session: 'cloudCors.session',
    notFound: 'cloudCors.notFound',
    origin_untrusted: 'cloudCors.originUntrusted',
    inactive: 'cloudCors.inactive',
    unavailable: 'cloudCors.unavailable',
    unsupported_provider: 'cloudCors.unsupportedProvider',
    provider_failure: 'cloudCors.providerFailure',
    request: 'cloudCors.previewFailed',
} as const satisfies Record<CorsPreviewErrorCode, string>;

const applyErrorMessages = {
    session: 'cloudCors.session',
    notFound: 'cloudCors.notFound',
    confirmation_invalid: 'cloudCors.invalidConfirmation',
    confirmation_expired: 'cloudCors.expired',
    cors_stale: 'cloudCors.stale',
    cors_rule_limit: 'cloudCors.reasonRuleLimit',
    cors_wildcard_origin: 'cloudCors.reasonWildcard',
    cors_denied: 'cloudCors.reasonDenied',
    cors_unsupported: 'cloudCors.reasonUnsupported',
    cors_not_round_trippable: 'cloudCors.reasonNotRoundTrippable',
    cors_readback_failed: 'cloudCors.requestFailed',
    cors_readback_mismatch: 'cloudCors.requestFailed',
    cors_apply_unconfirmed: 'cloudCors.mayHaveChanged',
    origin_untrusted: 'cloudCors.originUntrusted',
    inactive: 'cloudCors.inactive',
    unavailable: 'cloudCors.unavailable',
    unsupported_provider: 'cloudCors.unsupportedProvider',
    provider_failure: 'cloudCors.providerFailure',
    request: 'cloudCors.requestFailed',
} as const satisfies Record<CorsApplyErrorCode, string>;

const reasonMessages = {
    wildcard_origin: 'cloudCors.reasonWildcard',
    rule_limit: 'cloudCors.reasonRuleLimit',
    provider_denied: 'cloudCors.reasonDenied',
    provider_unsupported: 'cloudCors.reasonUnsupported',
    not_round_trippable: 'cloudCors.reasonNotRoundTrippable',
} as const satisfies Record<CorsManualReason, string>;

/** Operator-facing rule JSON; the raw provider body is never rendered. */
function ruleDisplay(rule: CorsRule): string {
    return JSON.stringify(
        {
            id: rule.id,
            allowed_origins: rule.allowedOrigins,
            allowed_methods: rule.allowedMethods,
            allowed_headers: rule.allowedHeaders,
            expose_headers: rule.exposeHeaders,
            max_age_seconds: rule.maxAgeSeconds,
        },
        null,
        2,
    );
}

function formatExpiry(expiresAtMs: number): string {
    return `${new Date(expiresAtMs).toISOString().slice(11, 16)} UTC`;
}

function CorsRules({ rules }: { rules: CorsRulesRead }) {
    const { t } = useTranslation();
    if (rules.status === 'unreadable') {
        return <p className={noticeClass}>{t('cloudCors.rulesUnreadable')}</p>;
    }
    if (rules.rules.length === 0) {
        return <p className={noticeClass}>{t('cloudCors.noRules')}</p>;
    }

    return (
        <ol className="grid gap-1">
            {rules.rules.map((rule, index) => (
                <li key={`${rule.id ?? 'rule'}-${index}`}>
                    <pre className={codeClass}>{ruleDisplay(rule)}</pre>
                </li>
            ))}
        </ol>
    );
}

function CorsOutcomeBlock({ outcome }: { outcome: CorsOutcome }) {
    const { t } = useTranslation();

    if (outcome.kind === 'applied') {
        return (
            <div className="grid gap-1" role="status">
                <p className="font-bold">{t('cloudCors.appliedTitle')}</p>
                <p className={noticeClass}>{t('cloudCors.appliedHint')}</p>
                <p className="font-bold">{t('cloudCors.rulesAfter')}</p>
                <CorsRules rules={{ status: 'read', rules: outcome.rules }} />
            </div>
        );
    }

    if (outcome.kind === 'unchanged') {
        return (
            <div className="grid gap-1" role="status">
                <p className="font-bold">{t('cloudCors.unchangedTitle')}</p>
                <p className={noticeClass}>{t('cloudCors.unchangedHint')}</p>
            </div>
        );
    }

    if (outcome.kind === 'may-have-changed') {
        return (
            <div className="grid gap-1" role="alert">
                <p className="font-bold">{t('cloudCors.mayHaveChangedTitle')}</p>
                <p>{t('cloudCors.mayHaveChanged')}</p>
                {outcome.write?.attempted === true &&
                    outcome.write.applied === true &&
                    outcome.write.verified !== true && <p>{t('cloudCors.writeAppliedUnverified')}</p>}
            </div>
        );
    }

    return (
        <div className="grid gap-1" role="alert">
            <p className={errorClass}>{t(applyErrorMessages[outcome.code])}</p>
            {outcome.write?.attempted === true && outcome.write.applied === false && (
                <p>{t('cloudCors.writeFailed')}</p>
            )}
            {outcome.manualInstructions !== null && <pre className={codeClass}>{outcome.manualInstructions}</pre>}
        </div>
    );
}

function CorsPreviewBlock({
    state,
    preview,
    locked,
    onPreview,
    onApply,
}: {
    state: CorsPanelState;
    preview: CorsPreview;
    locked: boolean;
    onPreview: () => void;
    onApply: () => void;
}) {
    const { t } = useTranslation();
    const applying = state.phase === 'applying';
    const showApply = preview.status === 'ready' && (applying || state.confirmationUsable);

    return (
        <div className="grid gap-2">
            {preview.status === 'ready' && <p className="font-bold">{t('cloudCors.readyTitle')}</p>}
            {preview.status === 'already_configured' && (
                <div className="grid gap-1">
                    <p className="font-bold">{t('cloudCors.alreadyTitle')}</p>
                    <p className={noticeClass}>{t('cloudCors.alreadyHint')}</p>
                </div>
            )}
            {preview.status === 'manual' && (
                <div className="grid gap-1">
                    <p className="font-bold">{t('cloudCors.manualTitle')}</p>
                    <p className={noticeClass}>{t('cloudCors.manualHint')}</p>
                    {preview.reason !== null && <p className={noticeClass}>{t(reasonMessages[preview.reason])}</p>}
                </div>
            )}

            <dl className="grid gap-1">
                <div className="grid grid-cols-[8rem_minmax(0,1fr)] gap-2">
                    <dt className="text-auth-muted">{t('cloudCors.origin')}</dt>
                    <dd className="wrap-anywhere">{preview.origin}</dd>
                </div>
                <div className="grid grid-cols-[8rem_minmax(0,1fr)] gap-2">
                    <dt className="text-auth-muted">{t('cloudCors.destination')}</dt>
                    <dd className="wrap-anywhere">{preview.destination ?? '—'}</dd>
                </div>
            </dl>

            <div className="grid gap-1">
                <p className="font-bold">{t('cloudCors.currentRules')}</p>
                <CorsRules rules={preview.rules} />
            </div>

            {preview.proposal !== null && (
                <div className="grid gap-1">
                    <p className="font-bold">{t('cloudCors.proposedRule')}</p>
                    <pre className={codeClass}>{ruleDisplay(preview.proposal.rule)}</pre>
                </div>
            )}

            {preview.warnings.length > 0 && (
                <div className="grid gap-1">
                    <p className="font-bold">{t('cloudCors.warnings')}</p>
                    <ul className="grid gap-1">
                        {preview.warnings.map((warning, index) => (
                            <li key={index} className={noticeClass}>
                                {warning}
                            </li>
                        ))}
                    </ul>
                </div>
            )}

            {preview.manualInstructions !== null && (
                <div className="grid gap-1">
                    <p className="font-bold">{t('cloudCors.manualInstructions')}</p>
                    <pre className={codeClass}>{preview.manualInstructions}</pre>
                </div>
            )}

            {preview.status === 'ready' && (
                <div className="grid gap-1">
                    <p className={noticeClass}>{t('cloudCors.readyHint')}</p>
                    <p className={noticeClass}>{t('cloudCors.replaceAllWarning')}</p>
                    {state.confirmationExpired && (
                        <p role="alert" className={errorClass}>
                            {t('cloudCors.expired')}
                        </p>
                    )}
                    {!applying && state.confirmationUsable && preview.expiresAtMs !== null && (
                        <p className={noticeClass}>
                            {t('cloudCors.confirmWindow', { time: formatExpiry(preview.expiresAtMs) })}
                        </p>
                    )}
                </div>
            )}

            <div className="flex flex-wrap gap-2">
                {showApply && (
                    <PendingButton
                        type="button"
                        variant="primary"
                        isPending={applying}
                        isDisabled={locked || !state.confirmationUsable}
                        onPress={onApply}
                        className="pdrive-button pdrive-button--primary"
                    >
                        {t(applying ? 'cloudCors.applying' : 'cloudCors.apply')}
                    </PendingButton>
                )}
                <Button
                    type="button"
                    variant="secondary"
                    isDisabled={locked}
                    onPress={onPreview}
                    className="pdrive-button pdrive-button--secondary"
                >
                    {t('cloudCors.retryPreview')}
                </Button>
            </div>
        </div>
    );
}

/**
 * Presentational CORS panel. It renders only what the controller state says:
 * the apply action exists solely for a ready preview with a usable confirmation.
 */
export function CloudConnectionCorsControls({
    state,
    disabled = false,
    onPreview,
    onApply,
}: {
    state: CorsPanelState;
    disabled?: boolean;
    onPreview: () => void;
    onApply: () => void;
}) {
    const { t } = useTranslation();
    const busy = state.phase === 'previewing' || state.phase === 'applying';
    const locked = disabled || busy;
    const retry = state.previewError !== null || state.outcome !== null;

    return (
        <section
            aria-labelledby="cloud-cors-title"
            className="grid gap-2 rounded-auth border border-auth-divider p-3 text-xs"
        >
            <p id="cloud-cors-title" className="font-bold">
                {t('cloudCors.title')}
            </p>
            <p className={noticeClass}>{t('cloudCors.hint')}</p>

            {state.phase === 'previewing' && (
                <p role="status" className={noticeClass}>
                    {t('cloudCors.previewing')}
                </p>
            )}
            {state.phase === 'applying' && (
                <p role="status" className={noticeClass}>
                    {t('cloudCors.applying')}
                </p>
            )}
            {state.previewError !== null && (
                <p role="alert" className={errorClass}>
                    {t(previewErrorMessages[state.previewError])}
                </p>
            )}

            {state.outcome !== null && <CorsOutcomeBlock outcome={state.outcome} />}

            {(state.phase === 'idle' || state.phase === 'previewing' || state.phase === 'done') && (
                <div className="flex flex-wrap gap-2">
                    <Button
                        type="button"
                        variant="secondary"
                        isDisabled={locked}
                        onPress={onPreview}
                        className="pdrive-button pdrive-button--secondary"
                    >
                        {t(retry ? 'cloudCors.retryPreview' : 'cloudCors.button')}
                    </Button>
                </div>
            )}

            {state.preview !== null && (state.phase === 'preview' || state.phase === 'applying') && (
                <CorsPreviewBlock
                    state={state}
                    preview={state.preview}
                    locked={locked}
                    onPreview={onPreview}
                    onApply={onApply}
                />
            )}
        </section>
    );
}

/**
 * Stateful panel for the connection edit dialog. No preview is ever requested on
 * mount: both requests start from the user pressing a button inside the panel.
 */
export function CloudConnectionCorsPanel({
    connectionId,
    disabled = false,
    onApplyPendingChange,
}: {
    connectionId: number;
    disabled?: boolean;
    onApplyPendingChange: (pending: boolean) => void;
}) {
    const [controller] = useState(() => new CloudCorsController({ connectionId }));
    const state = useSyncExternalStore(controller.subscribe, controller.getState, controller.getState);
    const applying = state.phase === 'applying';

    useEffect(() => {
        onApplyPendingChange(applying);

        return () => onApplyPendingChange(false);
    }, [applying, onApplyPendingChange]);

    useEffect(() => () => controller.dispose(), [controller]);

    useEffect(() => {
        const expiresAtMs = state.preview?.expiresAtMs;
        if (
            state.phase !== 'preview' ||
            !state.confirmationUsable ||
            expiresAtMs === null ||
            expiresAtMs === undefined
        ) {
            return;
        }
        const timer = setTimeout(() => controller.refreshExpiry(), Math.max(0, expiresAtMs - Date.now()));

        return () => clearTimeout(timer);
    }, [controller, state.phase, state.confirmationUsable, state.preview?.expiresAtMs]);

    return (
        <CloudConnectionCorsControls
            state={state}
            disabled={disabled}
            onPreview={() => void controller.preview()}
            onApply={() => void controller.apply()}
        />
    );
}
