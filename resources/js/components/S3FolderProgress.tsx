import { Button } from '@heroui/react';
import { useEffect, useRef, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { visibleOperations } from './folderOperation';
import { WorkspaceIcon } from './workspace';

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
const errors = [
    'partial',
    'versions_unverified',
    'delete_denied',
    'copy_size',
    'conflict',
    'invalid_target',
    'tree_limit',
    'failure',
] as const;

export function operationForDisplay(operation: Operation | null, dismissedID: number | null): Operation | null {
    if (!operation || operation.state === 'done' || operation.id === dismissedID) return null;
    return operation;
}

export function S3FolderProgress({
    connection,
    revision,
    ignoredID,
    onComplete,
}: {
    connection: number;
    revision: number;
    ignoredID?: number | null;
    onComplete: (operationID: number) => void;
}) {
    const [operation, setOperation] = useState<Operation | null>(null);
    const [dismissedID, setDismissedID] = useState<number | null>(null);
    const last = useRef<Operation | undefined>(undefined);
    useEffect(() => {
        const ctrl = new AbortController();
        let timer: ReturnType<typeof setTimeout> | undefined;
        async function poll() {
            try {
                const response = await fetch('/clouds/' + connection + '/folder-operations', {
                    headers: { Accept: 'application/json' },
                    credentials: 'same-origin',
                    signal: ctrl.signal,
                });
                if (!response.ok) return;
                const data = (await response.json()) as { operations: Operation[] | null };
                if (ctrl.signal.aborted) return;
                const next = visibleOperations(data.operations, ignoredID)[0];
                const seen = last.current;
                last.current = next;
                setOperation(next ?? null);
                if (next && (next.state === 'queued' || next.state === 'running'))
                    timer = setTimeout(() => void poll(), 1800);
                else if (seen && next && next.id === seen.id && (seen.state === 'queued' || seen.state === 'running'))
                    onComplete(next.id);
            } catch {
                if (!ctrl.signal.aborted && last.current && ['queued', 'running'].includes(last.current.state))
                    timer = setTimeout(() => void poll(), 4000);
            }
        }
        void poll();
        return () => {
            ctrl.abort();
            clearTimeout(timer);
        };
    }, [connection, revision, ignoredID, onComplete]);
    const shown = operationForDisplay(operation, dismissedID);
    if (!shown) return null;
    return <FolderProgressNotice operation={shown} onClose={() => setDismissedID(shown.id)} />;
}

export function FolderProgressNotice({ operation, onClose }: { operation: Operation; onClose: () => void }) {
    const { t } = useTranslation();
    const operationError = errors.find((code) => code === operation.error_code) ?? 'failure';
    const phaseLabel = operation.phase === 'copying' || operation.phase === 'removing' ? operation.phase : 'preparing';
    return (
        <div
            role="status"
            className="grid gap-2 rounded-workspace-panel border border-auth-divider bg-auth-surface px-4 py-3 text-xs"
        >
            <div className="flex min-w-0 items-center gap-2">
                <WorkspaceIcon name="folder" className="size-4 shrink-0 text-auth-accent" />
                <span className="min-w-0 flex-1 truncate font-semibold" title={operation.name}>
                    {t(`fileManagement.${operation.action}`)} · {operation.name}
                </span>
                <span className="shrink-0 text-auth-muted">{t(`fileManagement.job.${operation.state}`)}</span>
            </div>
            {operation.state === 'running' && (
                <div className="flex flex-wrap items-center gap-2 text-auth-muted">
                    <span>{t(`fileManagement.job.${phaseLabel}`)}</span>
                    {operation.total > 0 && (
                        <>
                            <progress
                                aria-label={t(`fileManagement.job.${phaseLabel}`)}
                                className="h-2 min-w-20 flex-1 accent-auth-accent"
                                max={operation.total}
                                value={operation.completed}
                            />
                            <span>
                                {operation.completed}/{operation.total}
                            </span>
                        </>
                    )}
                </div>
            )}
            {(operation.state === 'partial' || operation.state === 'failed') && (
                <div className="flex flex-wrap items-start justify-between gap-2">
                    <p className="text-danger">{t(`fileManagement.error.${operationError}`)}</p>
                    <Button
                        type="button"
                        variant="ghost"
                        aria-label={t('fileManagement.close')}
                        onPress={onClose}
                        className="pdrive-button pdrive-button--ghost h-auto min-w-0 px-2 py-1"
                    >
                        {t('fileManagement.close')}
                    </Button>
                </div>
            )}
        </div>
    );
}
