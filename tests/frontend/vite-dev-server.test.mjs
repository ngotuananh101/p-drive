import assert from 'node:assert/strict';
import test from 'node:test';

import config, { resolveDevServer } from '../../vite.config.ts';

void test('excludes the file preview renderer from dependency optimization', () => {
    assert.deepEqual(config.optimizeDeps?.exclude, ['@ngotuananh2101/react-file-preview']);
});

void test('prebundles office-viewer so its CommonJS numfmt is transformed', () => {
    assert.deepEqual(config.optimizeDeps?.include, ['office-viewer']);
});

void test('dedupes React so the linked preview package shares the app copy', () => {
    assert.deepEqual(config.resolve?.dedupe, ['react', 'react-dom']);
});

void test('keeps local Vite defaults when the proxy opt-in is unset', () => {
    assert.deepEqual(resolveDevServer(false), {
        host: 'localhost',
        watch: { ignored: ['**/storage/**'] },
    });
});

void test('configures the strict preview proxy when the opt-in is enabled', () => {
    assert.deepEqual(resolveDevServer(true), {
        host: '0.0.0.0',
        port: 5173,
        strictPort: true,
        allowedHosts: ['preview-5173.ponta.dev'],
        origin: 'https://preview-5173.ponta.dev',
        cors: { origin: 'https://preview-8000.ponta.dev' },
        ws: {
            protocol: 'wss',
            host: 'preview-5173.ponta.dev',
            clientPort: 443,
        },
        watch: { ignored: ['**/storage/**'] },
    });
});
