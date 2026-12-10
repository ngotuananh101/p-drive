/// <reference types="node" />
import { expect, test, vi } from 'vitest';
import { UploadDialogSessionStore, type UploadDialogSession } from '../../resources/js/components/UploadDialog';
import {
    UploadController,
    type UploadControllerState,
    type UploadItem,
    type UploadOutcome,
    type UploadReservation,
} from '../../resources/js/components/upload';

const CONNECTION = 4;
const PARENT = 9;
const NOW = Date.parse('2026-12-10T10:00:00Z');

const cancelled: UploadOutcome = { kind: 'cancelled' };

function reservation(overrides: Partial<UploadReservation> = {}): UploadReservation {
    return {
        id: 7,
        transport: 'multipart',
        status: 'pending',
        name: 'report.pdf',
        parentId: PARENT,
        sizeBytes: 3,
        contentType: 'application/pdf',
        expiresAtMs: NOW + 3_600_000,
        completionDeadlineMs: NOW + 3_660_000,
        partSize: 3,
        partCount: 1,
        ...overrides,
    };
}

function item(overrides: Partial<UploadItem> = {}): UploadItem {
    return {
        id: 77,
        parentId: PARENT,
        kind: 'file',
        name: 'report.pdf',
        mimeType: 'application/pdf',
        sizeBytes: 3,
        remoteModifiedAt: null,
        indexedAt: '2026-12-10T10:02:00Z',
        ...overrides,
    };
}

function idle(): UploadControllerState {
    return { phase: 'idle', reservation: null, outcome: null };
}

function committed(value: UploadItem): UploadControllerState {
    return {
        phase: 'completed',
        reservation: reservation({ status: 'completed' }),
        outcome: { kind: 'completed', item: value, alreadyCompleted: false },
    };
}

function fakeController(initial: UploadControllerState = idle()) {
    let state = initial;
    const listeners = new Set<() => void>();
    const spies = {
        start: vi.fn(async () => cancelled),
        retryReserve: vi.fn(async () => cancelled),
        reconcile: vi.fn(async () => cancelled),
        cancel: vi.fn(async () => cancelled),
    };
    const controller = {
        getState: () => state,
        subscribe: (listener: () => void) => {
            listeners.add(listener);
            return () => {
                listeners.delete(listener);
            };
        },
        actions: () => ({ start: true, retryReserve: false, reconcile: false, cancel: false }),
        ...spies,
    };

    return {
        controller: controller as unknown as UploadController,
        spies,
        emit(next: UploadControllerState) {
            state = next;
            for (const listener of listeners) listener();
        },
    };
}

test('retains exactly one session and controller per pinned destination', () => {
    const first = fakeController();
    const root = fakeController();
    const makeController = vi.fn().mockReturnValueOnce(first.controller).mockReturnValueOnce(root.controller);
    const store = new UploadDialogSessionStore({ makeController });

    const session = store.sessionFor(CONNECTION, PARENT);
    const reopened = store.sessionFor(CONNECTION, PARENT);
    const other = store.sessionFor(CONNECTION, null);

    expect(reopened).toBe(session);
    expect(other).not.toBe(session);
    expect(makeController).toHaveBeenCalledTimes(2);
    expect(store.retainedCount).toBe(2);
    // Looking up or reopening a session performs no controller call, start, or
    // cancel; retention is pure bookkeeping.
    for (const spy of Object.values(first.spies)) expect(spy).not.toHaveBeenCalled();
    for (const spy of Object.values(root.spies)) expect(spy).not.toHaveBeenCalled();
    store.dispose();
});

test('a retained ambiguous reserve keep its key and explicit retry across reopen', async () => {
    const bodies: Array<Record<string, unknown>> = [];
    let keyCalls = 0;
    const fetchImpl = (async (_input: RequestInfo | URL, init: RequestInit = {}) => {
        if (typeof init.body === 'string') bodies.push(JSON.parse(init.body) as Record<string, unknown>);
        return new Response(null, { status: 500 });
    }) as typeof fetch;
    const store = new UploadDialogSessionStore({
        makeController: ({ connectionId }) =>
            new UploadController({
                connectionId,
                fetchImpl,
                xsrfToken: () => 'csrf',
                now: () => NOW,
                idempotencyKey: () => {
                    keyCalls += 1;
                    return `key-${keyCalls}`;
                },
            }),
    });

    const session = store.sessionFor(CONNECTION, PARENT);
    const file = new File(['abc'], 'report.pdf', { type: 'application/pdf' });
    const first = await session.start(file);

    expect(first.kind).toBe('ambiguous');
    expect(keyCalls).toBe(1);
    expect(session.actions().retryReserve).toBe(true);

    // Closing the dialog only drops the UI reference; Home keeps the store, so
    // the same attempt (and its key) is recovered instead of creating a new one.
    const reopened = store.sessionFor(CONNECTION, PARENT);
    expect(reopened).toBe(session);
    expect(keyCalls).toBe(1);
    expect(reopened.actions().retryReserve).toBe(true);
    expect(reopened.actions().start).toBe(false);

    const retried = await reopened.retryReserve();

    expect(retried.kind).toBe('ambiguous');
    expect(keyCalls).toBe(1);
    expect(bodies).toHaveLength(2);
    expect(bodies[0].idempotency_key).toBe('key-1');
    expect(bodies[1].idempotency_key).toBe('key-1');
    store.dispose();
});

test('pins the connection and parent folder on the session, not on the dialog', async () => {
    const fake = fakeController();
    const store = new UploadDialogSessionStore({ makeController: () => fake.controller });

    const session = store.sessionFor(CONNECTION, PARENT);
    const file = new File(['abc'], 'report.pdf', { type: 'application/pdf' });
    await session.start(file);

    expect(session.connectionId).toBe(CONNECTION);
    expect(session.parentId).toBe(PARENT);
    expect(fake.spies.start).toHaveBeenCalledWith({ file, parentId: PARENT });
    expect(fake.spies.cancel).not.toHaveBeenCalled();
    expect(fake.spies.retryReserve).not.toHaveBeenCalled();
    expect(fake.spies.reconcile).not.toHaveBeenCalled();
    store.dispose();
});

test('reports a verified completion once per item, and stops after dispose', () => {
    const fake = fakeController();
    const onCompleted = vi.fn();
    const store = new UploadDialogSessionStore({
        makeController: () => fake.controller,
        onCompleted,
    });

    const session = store.sessionFor(CONNECTION, PARENT);
    const completed = item();
    fake.emit(committed(completed));
    fake.emit(committed(completed));
    expect(onCompleted).toHaveBeenCalledTimes(1);
    expect(onCompleted).toHaveBeenCalledWith(session, completed);

    // A DELETE that discovers the item already completed yields a failed cancel
    // outcome with no verified item, so there is no item callback to refresh from.
    fake.emit({
        phase: 'failed',
        reservation: reservation({ status: 'pending' }),
        outcome: {
            kind: 'failed',
            error: { code: 'completed', phase: 'cancel', status: 409 },
            canRetryReserve: false,
            canReconcile: false,
        },
    });
    expect(onCompleted).toHaveBeenCalledTimes(1);

    // A new attempt for the same reservation may complete with the same id; the
    // callback is per verified completion outcome, not per store lifetime.
    fake.emit({ phase: 'reserving', reservation: null, outcome: null });
    fake.emit(committed(completed));
    expect(onCompleted).toHaveBeenCalledTimes(2);

    store.dispose();
    fake.emit({ phase: 'reserving', reservation: null, outcome: null });
    fake.emit(committed(item({ id: 88 })));
    expect(onCompleted).toHaveBeenCalledTimes(2);
});

test('one session view sees the retained controller state after the dialog reopens', () => {
    const fake = fakeController();
    const store = new UploadDialogSessionStore({ makeController: () => fake.controller });
    const session = store.sessionFor(CONNECTION, PARENT);

    fake.emit(committed(item()));

    const reopened = store.sessionFor(CONNECTION, PARENT) as UploadDialogSession;
    expect(reopened.getState()).toBe(session.getState());
    expect(reopened.getState().outcome).toEqual({
        kind: 'completed',
        item: expect.objectContaining({ id: 77 }),
        alreadyCompleted: false,
    });
    expect(reopened.actions().start).toBe(true);
    store.dispose();
});
