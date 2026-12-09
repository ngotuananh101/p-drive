export const PREVIEW_MAX_BYTES = 16 * 1024 * 1024;

const accept = '*/*';

export type PreviewResult =
    | { status: 'ready'; blob: Blob }
    | { status: 'too_large' }
    | { status: 'error' }
    | { status: 'aborted' };

export type DownloadLink = { href: string; download: string };

type LoadOptions = {
    connection: number;
    itemID: number;
    signal: AbortSignal;
    fetcher?: typeof fetch;
    limit?: number;
};

export function previewHref(connection: number, itemID: number) {
    return `/clouds/${connection}/items/${itemID}/preview-content`;
}

export function viewerHref(connection: number, itemID: number) {
    return `/c/${connection}/items/${itemID}/viewer`;
}

export function downloadLink(
    connection: number,
    file: { id: number; kind?: string; name: string },
): DownloadLink | null {
    if (file.kind !== 'file') return null;
    return { href: `/clouds/${connection}/items/${file.id}/download`, download: file.name };
}

export async function loadPreview({
    connection,
    itemID,
    signal,
    fetcher = fetch,
    limit = PREVIEW_MAX_BYTES,
}: LoadOptions): Promise<PreviewResult> {
    if (signal.aborted) return { status: 'aborted' };

    let response: Response;
    try {
        response = await fetcher(previewHref(connection, itemID), {
            credentials: 'same-origin',
            redirect: 'error',
            headers: { Accept: accept },
            signal,
        });
    } catch (error) {
        return signal.aborted || isAbort(error) ? { status: 'aborted' } : { status: 'error' };
    }

    if (signal.aborted) {
        await cancel(response);
        return { status: 'aborted' };
    }
    if (response.status === 413) {
        await cancel(response);
        return { status: 'too_large' };
    }
    if (!response.ok) {
        await cancel(response);
        return { status: 'error' };
    }

    const contentType = response.headers.get('content-type') ?? '';
    const declared = Number(response.headers.get('content-length'));
    if (Number.isFinite(declared) && declared > limit) {
        await cancel(response);
        return { status: 'too_large' };
    }

    try {
        const data = await readBounded(response, signal, limit);
        if (data === 'aborted') return { status: 'aborted' };
        if (data === 'too_large') return { status: 'too_large' };
        const type = contentType.split(';', 1)[0].trim().toLowerCase() || 'application/octet-stream';
        return { status: 'ready', blob: new Blob([data], { type }) };
    } catch (error) {
        return signal.aborted || isAbort(error) ? { status: 'aborted' } : { status: 'error' };
    }
}

async function readBounded(response: Response, signal: AbortSignal, limit: number) {
    const reader = response.body?.getReader();
    if (!reader) return new Uint8Array(0);

    const chunks: Uint8Array[] = [];
    let total = 0;
    const abort = () => {
        void reader.cancel().catch(() => {});
    };
    signal.addEventListener('abort', abort, { once: true });

    try {
        while (true) {
            const { done, value } = await reader.read();
            if (signal.aborted) return 'aborted' as const;
            if (done) break;
            if (!value) continue;
            total += value.byteLength;
            if (total > limit) {
                await reader.cancel().catch(() => {});
                return 'too_large' as const;
            }
            chunks.push(value);
        }
    } catch (error) {
        if (signal.aborted || isAbort(error)) return 'aborted' as const;
        throw error;
    } finally {
        signal.removeEventListener('abort', abort);
    }

    if (signal.aborted) return 'aborted' as const;
    const buffer = new ArrayBuffer(total);
    const data = new Uint8Array(buffer);
    let offset = 0;
    for (const chunk of chunks) {
        data.set(chunk, offset);
        offset += chunk.byteLength;
    }
    return data;
}

function isAbort(error: unknown) {
    return typeof error === 'object' && error !== null && 'name' in error && error.name === 'AbortError';
}

async function cancel(response: Response) {
    try {
        await response.body?.cancel();
    } catch {
        // The response is being discarded; a failed cancel has no further effect.
    }
}
