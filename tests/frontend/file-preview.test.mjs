import assert from 'node:assert/strict';
import test from 'node:test';

import {
    PREVIEW_MAX_BYTES,
    downloadLink,
    loadPreview,
    previewHref,
    viewerHref,
} from '../../resources/js/components/filePreview.ts';

const png = new Uint8Array([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]);
const jpeg = new Uint8Array([0xff, 0xd8, 0xff, 0xe0]);
const xlsx = new Uint8Array([0x50, 0x4b, 0x03, 0x04]);
const xlsxType = 'application/vnd.openxmlformats-officedocument.spreadsheetml.sheet';
const unknownType = 'application/x-pdrive-unknown';

function response(body, contentType, init = {}) {
    return new Response(body, {
        ...init,
        headers: { 'Content-Type': contentType, ...init.headers },
    });
}

function options(overrides = {}) {
    return {
        connection: 7,
        itemID: 11,
        signal: new AbortController().signal,
        fetcher: () => Promise.resolve(response(png, 'image/png')),
        ...overrides,
    };
}

function withoutObjectURLs(run) {
    const originalCreate = URL.createObjectURL.bind(URL);
    const originalRevoke = URL.revokeObjectURL.bind(URL);
    URL.createObjectURL = () => {
        throw new Error('the app must not create preview object URLs');
    };
    URL.revokeObjectURL = () => {
        throw new Error('the app must not revoke preview object URLs');
    };
    return Promise.resolve()
        .then(run)
        .finally(() => {
            URL.createObjectURL = originalCreate;
            URL.revokeObjectURL = originalRevoke;
        });
}

void test('loads unknown and office MIME types as local Blobs without filtering formats', async () => {
    const cases = [
        [new TextEncoder().encode('pdrive unknown payload'), unknownType, unknownType],
        [xlsx, `${xlsxType}; charset=binary`, xlsxType],
    ];
    for (const [body, header, expectedType] of cases) {
        const result = await withoutObjectURLs(() =>
            loadPreview(options({ fetcher: () => Promise.resolve(response(body, header)) })),
        );
        assert.equal(result.status, 'ready', expectedType);
        assert.equal(result.blob.type, expectedType);
        assert.deepEqual(new Uint8Array(await result.blob.arrayBuffer()), body);
    }
});

void test('uses the attachment-only transport and asks for any content type', async () => {
    const calls = [];
    const result = await loadPreview(
        options({
            fetcher: (url, init) => {
                calls.push({ url, init });
                return Promise.resolve(response(new TextEncoder().encode('data'), unknownType));
            },
        }),
    );

    assert.equal(result.status, 'ready');
    assert.equal(calls.length, 1);
    assert.equal(calls[0].url, '/clouds/7/items/11/preview-content');
    assert.equal(calls[0].init.credentials, 'same-origin');
    assert.equal(calls[0].init.redirect, 'error');
    assert.equal(calls[0].init.headers.Accept, '*/*');
});

void test('normalizes MIME parameters on local Blobs so the renderer can select a preview', async () => {
    const image = await loadPreview(
        options({ fetcher: () => Promise.resolve(response(jpeg, 'image/jpeg; charset=binary')) }),
    );
    assert.equal(image.status, 'ready');
    assert.equal(image.blob.type, 'image/jpeg');

    const text = await loadPreview(
        options({ fetcher: () => Promise.resolve(response('plain', 'text/plain; charset=utf-8')) }),
    );
    assert.equal(text.status, 'ready');
    assert.equal(text.blob.type, 'text/plain');
});

void test('loads plain text as an inert local Blob', async () => {
    const text = 'hello <script>alert(1)</script>\nsecond line';
    const result = await withoutObjectURLs(() =>
        loadPreview(options({ fetcher: () => Promise.resolve(response(text, 'text/plain; charset=utf-8')) })),
    );

    assert.equal(result.status, 'ready');
    assert.ok(result.blob instanceof Blob);
    assert.equal(result.blob.type, 'text/plain');
    assert.equal(await result.blob.text(), text);
});

void test('reports a server-enforced 413 as too large without reading the body', async () => {
    let pulled = false;
    const body = new ReadableStream(
        {
            pull(controller) {
                pulled = true;
                controller.enqueue(new TextEncoder().encode('too large'));
                controller.close();
            },
        },
        { highWaterMark: 0 },
    );
    const result = await loadPreview(options({ fetcher: () => Promise.resolve(new Response(body, { status: 413 })) }));

    assert.deepEqual(result, { status: 'too_large' });
    assert.equal(pulled, false);
});

void test('reports connection and server failures as request errors', async () => {
    const network = await loadPreview(options({ fetcher: () => Promise.reject(new TypeError('Failed to fetch')) }));
    assert.deepEqual(network, { status: 'error' });

    for (const status of [409, 501, 502]) {
        const failed = await loadPreview(
            options({ fetcher: () => Promise.resolve(response('nope', 'text/plain', { status })) }),
        );
        assert.deepEqual(failed, { status: 'error' }, String(status));
    }
});

void test('does not start a request when the signal is already aborted', async () => {
    const controller = new AbortController();
    controller.abort();
    let called = false;
    const result = await loadPreview(
        options({
            signal: controller.signal,
            fetcher: () => {
                called = true;
                return Promise.resolve(response(png, 'image/png'));
            },
        }),
    );

    assert.deepEqual(result, { status: 'aborted' });
    assert.equal(called, false);
});

void test('aborts an in-flight preview when the dialog closes or switches files', async () => {
    const controller = new AbortController();
    let called = false;
    const pending = loadPreview(
        options({
            signal: controller.signal,
            fetcher: (_url, init) => {
                called = true;
                return new Promise((_resolve, reject) => {
                    init.signal.addEventListener('abort', () => reject(new DOMException('Aborted', 'AbortError')));
                });
            },
        }),
    );
    controller.abort();

    assert.deepEqual(await pending, { status: 'aborted' });
    assert.equal(called, true);
});

void test('aborts while reading a response body and releases the reader', async () => {
    const controller = new AbortController();
    const body = new ReadableStream({
        start(stream) {
            stream.enqueue(new TextEncoder().encode('first chunk'));
        },
    });
    const pending = loadPreview(
        options({
            signal: controller.signal,
            fetcher: () => Promise.resolve(new Response(body, { headers: { 'Content-Type': 'text/plain' } })),
        }),
    );
    setTimeout(() => controller.abort(), 0);

    assert.deepEqual(await pending, { status: 'aborted' });
});

void test('cancels a response body discarded by a close before it is consumed', async () => {
    const controller = new AbortController();
    let cancelled = false;
    const body = new ReadableStream({
        cancel() {
            cancelled = true;
        },
    });
    const result = await loadPreview(
        options({
            signal: controller.signal,
            fetcher: () => {
                controller.abort();
                return Promise.resolve(new Response(body, { headers: { 'Content-Type': 'image/png' } }));
            },
        }),
    );

    assert.deepEqual(result, { status: 'aborted' });
    assert.equal(cancelled, true);
});

void test('rejects oversized content announced by Content-Length before reading', async () => {
    const result = await loadPreview(
        options({
            limit: 4,
            fetcher: () => Promise.resolve(response('12345', 'text/plain', { headers: { 'Content-Length': '5' } })),
        }),
    );

    assert.deepEqual(result, { status: 'too_large' });
});

void test('bounds streamed content without trusting the server', async () => {
    const body = new ReadableStream({
        start(controller) {
            controller.enqueue(new TextEncoder().encode('123'));
            controller.enqueue(new TextEncoder().encode('45'));
            controller.close();
        },
    });
    const result = await loadPreview(
        options({
            limit: 4,
            fetcher: () => Promise.resolve(new Response(body, { headers: { 'Content-Type': 'text/plain' } })),
        }),
    );

    assert.deepEqual(result, { status: 'too_large' });
});

void test('accepts content exactly at the streamed limit', async () => {
    const body = new ReadableStream({
        start(controller) {
            controller.enqueue(new TextEncoder().encode('123'));
            controller.enqueue(new TextEncoder().encode('45'));
            controller.close();
        },
    });
    const result = await loadPreview(
        options({
            limit: 5,
            fetcher: () => Promise.resolve(new Response(body, { headers: { 'Content-Type': 'text/plain' } })),
        }),
    );

    assert.equal(result.status, 'ready');
    assert.equal(await result.blob.text(), '12345');
});

void test('builds the authenticated attachment and viewer endpoints', () => {
    assert.equal(previewHref(7, 11), '/clouds/7/items/11/preview-content');
    assert.equal(viewerHref(7, 11), '/c/7/items/11/viewer');
    assert.deepEqual(downloadLink(7, { id: 11, kind: 'file', name: 'report final.txt' }), {
        href: '/clouds/7/items/11/download',
        download: 'report final.txt',
    });
});

void test('never offers a download for a folder or non-file item', () => {
    assert.equal(downloadLink(7, { id: 11, kind: 'folder', name: 'Reports' }), null);
    assert.equal(downloadLink(7, { id: 11, name: 'Unknown' }), null);
});

void test('establishes the bounded preview limit at 16 MiB', () => {
    assert.equal(PREVIEW_MAX_BYTES, 16 * 1024 * 1024);
});
