import { Head, Link } from '@inertiajs/react';

export default function Home() {
    return (
        <main className="grid min-h-svh place-items-center bg-background px-6 text-foreground">
            <Head title="Trang chủ" />
            <div className="flex max-w-md flex-col items-start gap-4">
                <p className="text-sm font-semibold text-red-700">pDrive</p>
                <h1 className="text-3xl font-bold tracking-tight">Chào mừng đến với pDrive</h1>
                <p className="text-muted">Bạn đã đăng nhập. Không gian làm việc sẽ sớm có mặt tại đây.</p>
                <Link href="/" className="button button--secondary">
                    Về trang giới thiệu
                </Link>
            </div>
        </main>
    );
}
