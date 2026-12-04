export type FolderOperationProgress =
    | { type: 'pending'; state: 'queued' | 'running' }
    | { type: 'unknown' }
    | { type: 'success' }
    | { type: 'failure'; error: string };

export type FolderOperationPoll =
    | { type: 'continue'; progress: FolderOperationProgress; delay: number }
    | { type: 'complete' }
    | { type: 'failed'; error: string }
    | { type: 'unknown'; error: 'status_unknown' }
    | { type: 'stop' };

export type FolderOperationResult = { type: 'response'; body: unknown } | { type: 'error' } | { type: 'aborted' };

export class ActionRequestError extends Error {
    readonly code: string;
    readonly status: number | null;

    constructor(code: string, status: number | null) {
        super(code);
        this.name = 'ActionRequestError';
        this.code = code;
        this.status = status;
    }

    get retryable() {
        return this.status === null || this.status < 500;
    }
}

const pendingDelay = 1500;
const unknownPollLimit = 3;
const retryDelay = (failures: number) =>
    Math.min(4000 * 2 ** Math.max(0, Number.isFinite(failures) ? Math.floor(failures) : 0), 30000);

function unknownPoll(failures: number): FolderOperationPoll {
    const attempts = Math.max(0, Number.isFinite(failures) ? Math.floor(failures) : 0) + 1;
    return attempts >= unknownPollLimit
        ? { type: 'unknown', error: 'status_unknown' }
        : { type: 'continue', progress: { type: 'unknown' }, delay: retryDelay(failures) };
}

function record(value: unknown): Record<string, unknown> | null {
    return typeof value === 'object' && value !== null ? (value as Record<string, unknown>) : null;
}

export function operationID(value: unknown): number | null {
    return typeof value === 'number' && Number.isSafeInteger(value) && value > 0 ? value : null;
}

export function retryableActionError(value: unknown): boolean {
    return value instanceof ActionRequestError && value.retryable;
}

export function visibleOperations<T extends { id: number }>(
    operations: T[] | null | undefined,
    ignoredID?: number | null,
): T[] {
    return (operations ?? []).filter((operation) => operation.id !== ignoredID);
}

export function operationProgress(operations: unknown, id: number): FolderOperationProgress {
    if (!Array.isArray(operations)) return { type: 'unknown' };
    const operation = operations.map(record).find((item) => item?.id === id);
    if (!operation) return { type: 'unknown' };

    switch (operation.state) {
        case 'queued':
        case 'running':
            return { type: 'pending', state: operation.state };
        case 'done':
            return { type: 'success' };
        case 'failed':
        case 'partial':
            return {
                type: 'failure',
                error:
                    typeof operation.error_code === 'string' && operation.error_code ? operation.error_code : 'failure',
            };
        default:
            return { type: 'unknown' };
    }
}

export function pollFolderOperation(id: number, result: FolderOperationResult, failures = 0): FolderOperationPoll {
    if (result.type === 'aborted') return { type: 'stop' };
    if (result.type === 'error') return unknownPoll(failures);

    const progress = operationProgress(record(result.body)?.operations, id);
    switch (progress.type) {
        case 'success':
            return { type: 'complete' };
        case 'failure':
            return { type: 'failed', error: progress.error };
        case 'pending':
            return { type: 'continue', progress, delay: pendingDelay };
        case 'unknown':
            return unknownPoll(failures);
    }
}
