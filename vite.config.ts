import inertia from '@inertiajs/vite';
import tailwindcss from '@tailwindcss/vite';
import { wgslVitePlugin } from '@vgpu/wgsl/loader-vite';
import react from '@vitejs/plugin-react';
import laravel from 'laravel-vite-plugin';
import { defineConfig, lazyPlugins } from 'vite-plus';

export function resolveDevServer(proxyEnabled: boolean) {
    return {
        host: proxyEnabled ? '0.0.0.0' : 'localhost',
        ...(proxyEnabled
            ? {
                  port: 5173,
                  strictPort: true,
                  allowedHosts: ['preview-5173.ponta.dev'],
                  // laravel-vite-plugin writes server.origin to public/hot; keep it on the
                  // public HTTPS origin instead of the 0.0.0.0 bind address.
                  origin: 'https://preview-5173.ponta.dev',
                  cors: { origin: 'https://preview-8000.ponta.dev' },
                  // Vite 8 reads transport settings from server.ws; server.hmr.* is deprecated.
                  ws: {
                      protocol: 'wss',
                      host: 'preview-5173.ponta.dev',
                      clientPort: 443,
                  },
              }
            : {}),
        watch: { ignored: ['**/storage/**'] },
    };
}

export default defineConfig({
    lint: {
        ignorePatterns: ['public/**', 'bootstrap/ssr/**', 'storage/**'],
        options: { denyWarnings: true, typeAware: true, typeCheck: true },
    },
    fmt: {
        printWidth: 120,
        tabWidth: 4,
        singleQuote: true,
        ignorePatterns: ['**/*.md', 'resources/views/**'],
    },
    plugins: lazyPlugins(() => [
        laravel({
            input: ['resources/css/app.css', 'resources/js/app.tsx'],
            refresh: false,
            detectTls: false,
        }),
        inertia(),
        react(),
        tailwindcss(),
        wgslVitePlugin(),
    ]),
    // The linked preview package carries its own React copy. Resolve React imports
    // to the app copy so the renderer and the app share one dispatcher.
    resolve: {
        dedupe: ['react', 'react-dom'],
    },
    // The preview package lazy-loads its PDF worker with a `?url` import. Pre-bundling
    // the package makes the optimizer resolve that URL as a file and fail with
    // UNLOADABLE_DEPENDENCY. Serve the package through the dev module graph instead.
    optimizeDeps: {
        exclude: ['@ngotuananh2101/react-file-preview'],
        // office-viewer's Excel renderer imports the CommonJS numfmt package.
        // Pre-bundling office-viewer lets Vite convert that require while the
        // preview package itself stays in the dev module graph.
        include: ['office-viewer'],
    },
    server: resolveDevServer(process.env.PDRIVE_VITE_PROXY === '1'),
});
