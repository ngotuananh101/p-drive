import { toast } from '@heroui/react';
import { useState } from 'react';
import { useTranslation } from 'react-i18next';

export function useLogout() {
    const { i18n } = useTranslation();
    const [loggingOut, setLoggingOut] = useState(false);

    async function logout() {
        if (loggingOut) return;
        setLoggingOut(true);
        try {
            const token = document.cookie.split('; ').find((cookie) => cookie.startsWith('XSRF-TOKEN='));
            if (!token) throw new Error('Missing CSRF token');
            const response = await fetch('/auth/session', {
                method: 'DELETE',
                credentials: 'same-origin',
                headers: {
                    Accept: 'application/json',
                    'X-XSRF-TOKEN': decodeURIComponent(token.slice('XSRF-TOKEN='.length)),
                },
            });
            if (!response.ok && response.status !== 401) throw new Error('Unable to sign out');
            window.location.assign('/login');
        } catch {
            toast.danger(i18n.t('workspace.logoutFailed'));
            setLoggingOut(false);
        }
    }

    return { logout, loggingOut };
}
