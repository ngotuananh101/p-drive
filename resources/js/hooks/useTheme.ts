import { useEffect, useState } from 'react';

type Theme = 'light' | 'dark';
const themeKey = 'pdrive.auth.theme';

export function useTheme() {
    const [theme, setTheme] = useState<Theme>('light');

    useEffect(() => {
        try {
            const saved = window.localStorage.getItem(themeKey);
            if (saved === 'light' || saved === 'dark') setTheme(saved);
        } catch {
            // Storage can be unavailable in private browsing contexts.
        }
    }, []);

    function toggleTheme() {
        const next = theme === 'light' ? 'dark' : 'light';
        setTheme(next);
        try {
            window.localStorage.setItem(themeKey, next);
        } catch {
            // The current page still changes theme.
        }
    }

    return { theme, toggleTheme };
}
