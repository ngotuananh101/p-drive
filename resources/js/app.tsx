import '../css/app.css';
import './i18n';
import { createInertiaApp } from '@inertiajs/react';

void createInertiaApp({
    serverHead: true,
    progress: {
        color: '#F53003',
    },
});
