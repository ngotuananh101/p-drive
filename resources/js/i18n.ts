import i18n from 'i18next';
import { useEffect } from 'react';
import { initReactI18next, useTranslation } from 'react-i18next';
import en from './locales/en.json';
import vi from './locales/vi.json';

const languageKey = 'pdrive.auth.language';

export function getPreferredLanguage(): 'vi' | 'en' {
    try {
        return window.localStorage.getItem(languageKey) === 'en' ? 'en' : 'vi';
    } catch {
        return i18n.resolvedLanguage === 'en' ? 'en' : 'vi';
    }
}

void i18n.use(initReactI18next).init({
    resources: { vi: { translation: vi }, en: { translation: en satisfies typeof vi } },
    lng: 'vi',
    fallbackLng: 'vi',
    supportedLngs: ['vi', 'en'],
    initAsync: false,
    interpolation: { escapeValue: false },
});

export function useAppLanguage() {
    const { t, i18n } = useTranslation();
    const language: 'vi' | 'en' = i18n.resolvedLanguage === 'en' ? 'en' : 'vi';

    useEffect(() => {
        void i18n.changeLanguage(getPreferredLanguage());
    }, [i18n]);

    useEffect(() => {
        document.documentElement.lang = language;
    }, [language]);

    function toggleLanguage() {
        const next = language === 'vi' ? 'en' : 'vi';
        try {
            window.localStorage.setItem(languageKey, next);
        } catch {
            // The language still changes for the current visit.
        }
        void i18n.changeLanguage(next);
    }

    return { t, language, toggleLanguage };
}
