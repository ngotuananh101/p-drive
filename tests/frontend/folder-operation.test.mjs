import assert from 'node:assert/strict';
import test from 'node:test';

import {
    ActionRequestError,
    operationID,
    operationProgress,
    pollFolderOperation,
    retryableActionError,
    visibleOperations,
} from '../../resources/js/components/folderOperation.ts';

const response = (operations) => ({ type: 'response', body: { operations } });
const operation = (id, state, error_code = null) => ({ id, state, error_code });

test('accepts only positive safe integer operation ids', () => {
    assert.equal(operationID(17), 17);
    for (const value of [undefined, null, 0, -1, 1.5, '17', Number.MAX_SAFE_INTEGER + 1]) {
        assert.equal(operationID(value), null);
    }
});

test('matches the exact operation id rather than the newest operation', () => {
    const operations = [operation(12, 'running'), operation(11, 'done')];

    assert.deepEqual(operationProgress(operations, 11), { type: 'success' });
});

test('does not fall back to another operation when the exact id is missing', () => {
    assert.deepEqual(pollFolderOperation(11, response([operation(12, 'running')])), {
        type: 'continue',
        progress: { type: 'unknown' },
        delay: 4000,
    });
});

test('treats a job that finished before the first poll as success', () => {
    assert.deepEqual(pollFolderOperation(7, response([operation(7, 'done')])), { type: 'complete' });
});

test('keeps polling while the exact job is queued or running', () => {
    assert.deepEqual(pollFolderOperation(7, response([operation(7, 'queued')])), {
        type: 'continue',
        progress: { type: 'pending', state: 'queued' },
        delay: 1500,
    });
    assert.deepEqual(pollFolderOperation(7, response([operation(7, 'running')])), {
        type: 'continue',
        progress: { type: 'pending', state: 'running' },
        delay: 1500,
    });
});

test('reports a terminal failure with its specific error', () => {
    assert.deepEqual(pollFolderOperation(7, response([operation(7, 'failed', 'conflict')])), {
        type: 'failed',
        error: 'conflict',
    });
    assert.deepEqual(pollFolderOperation(7, response([operation(7, 'partial')])), {
        type: 'failed',
        error: 'failure',
    });
});

test('retries a transient status failure without treating the outcome as known', () => {
    assert.deepEqual(pollFolderOperation(7, { type: 'error' }, 0), {
        type: 'continue',
        progress: { type: 'unknown' },
        delay: 4000,
    });
});

test('stops with a distinct unknown status after repeated indeterminate polls', () => {
    assert.deepEqual(pollFolderOperation(7, { type: 'error' }, 2), {
        type: 'unknown',
        error: 'status_unknown',
    });
    assert.deepEqual(pollFolderOperation(11, response([operation(12, 'running')]), 2), {
        type: 'unknown',
        error: 'status_unknown',
    });
});

test('stops without completing when the poll is aborted', () => {
    assert.deepEqual(pollFolderOperation(7, { type: 'aborted' }), { type: 'stop' });
});

test('excludes the inline rename from the global progress completion owner', () => {
    assert.deepEqual(visibleOperations([{ id: 2 }, { id: 1 }], 2), [{ id: 1 }]);
    assert.deepEqual(visibleOperations([{ id: 2 }], 2), []);
    assert.deepEqual(visibleOperations([{ id: 2 }], null), [{ id: 2 }]);
});

test('allows re-enqueue only for definite non-ambiguous request failures', () => {
    assert.equal(retryableActionError(new ActionRequestError('failure', null)), true);
    assert.equal(retryableActionError(new ActionRequestError('conflict', 409)), true);
    assert.equal(retryableActionError(new ActionRequestError('invalid_target', 422)), true);
    assert.equal(retryableActionError(new ActionRequestError('failure', 500)), false);
    assert.equal(retryableActionError(new ActionRequestError('partial', 503)), false);
    assert.equal(retryableActionError(new TypeError('Failed to fetch')), false);
    assert.equal(retryableActionError(new Error('failure')), false);
});
