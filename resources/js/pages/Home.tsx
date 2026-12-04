import { Head, Link } from '@inertiajs/react';
import { useAppLanguage } from '../i18n';

export default function Home() {
    const { t } = useAppLanguage();

    return (
        <main className="grid min-h-svh place-items-center bg-background px-6 text-foreground">
            <Head title={t('home.title')} />
            <div className="flex max-w-md flex-col items-start gap-4">
                <p className="text-sm font-semibold text-red-700">pDrive</p>
                <h1 className="text-3xl font-bold tracking-tight">{t('home.heading')}</h1>
                <p className="text-muted">{t('home.intro')}</p>
                <Link href="/" className="button button--secondary">
                    {t('home.back')}
                </Link>
            </div>
        </main>
    );
}
