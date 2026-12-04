import { Head } from '@inertiajs/react';
import { Button, Form, Input, Label, TextField } from '@heroui/react';
import { useEffect, useState, type FormEvent } from 'react';
import { AuthLayout } from '../../layouts/AuthLayout';

type Stage = 'email' | 'code' | 'totp';
type Language = 'vi' | 'en';
interface Props {
    googleEnabled: boolean;
    passkeyEnabled: boolean;
    stage: 'email' | 'totp';
    googleError: boolean;
}

const copy = {
    vi: {
        account: 'Tài khoản pDrive',
        title: 'Đăng nhập',
        email: 'Địa chỉ email',
        send: 'Gửi mã đăng nhập',
        intro: 'Nhập email để nhận mã đăng nhập dùng một lần, hoặc sử dụng passkey.',
        codeTitle: 'Nhập mã đăng nhập',
        codeIntro: 'Nếu email hợp lệ, bạn sẽ nhận được mã 6 số. Hãy kiểm tra cả thư mục Spam.',
        totpTitle: 'Xác minh hai bước',
        totpIntro: 'Nhập mã 6 số từ ứng dụng Authenticator của bạn.',
        code: 'Mã 6 số',
        verify: 'Xác minh',
        back: 'Quay lại đăng nhập',
        or: 'hoặc',
        passkey: 'Đăng nhập bằng passkey',
        google: 'Đăng nhập bằng Google',
        unavailable: 'Passkey chưa được cấu hình hoặc trình duyệt không hỗ trợ.',
        invalid: 'Mã không hợp lệ hoặc đã hết hạn. Vui lòng thử lại.',
        rate: 'Bạn thao tác quá nhanh. Vui lòng thử lại sau.',
        failed: 'Không thể đăng nhập lúc này. Vui lòng thử lại.',
        googleFailed: 'Không thể đăng nhập bằng Google.',
        expired: 'Phiên đã hết hạn. Hãy tải lại trang và thử lại.',
    },
    en: {
        account: 'pDrive account',
        title: 'Sign in',
        email: 'Email address',
        send: 'Send sign-in code',
        intro: 'Enter your email to receive a one-time sign-in code, or use a passkey.',
        codeTitle: 'Enter your sign-in code',
        codeIntro: 'If the email is eligible, you will receive a 6-digit code. Check the spam folder too.',
        totpTitle: 'Two-step verification',
        totpIntro: 'Enter the 6-digit code from your authenticator app.',
        code: '6-digit code',
        verify: 'Verify',
        back: 'Back to sign in',
        or: 'or',
        passkey: 'Sign in with a passkey',
        google: 'Sign in with Google',
        unavailable: 'Passkeys are not configured or are unsupported by this browser.',
        invalid: 'The code is invalid or expired. Please try again.',
        rate: 'Too many requests. Please try again later.',
        failed: 'Unable to sign in right now. Please try again.',
        googleFailed: 'Unable to sign in with Google.',
        expired: 'Your session expired. Reload the page and try again.',
    },
};

type ErrorKey = 'failed' | 'invalid' | 'rate' | 'expired' | 'googleFailed' | 'unavailable';

const focusOutline =
    'focus-visible:ring-0 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-auth-focus focus-visible:outline-solid';
const inputClass = `min-h-11.5 rounded-auth border border-auth-border bg-auth-bg px-3.25 text-sm text-auth-text shadow-none placeholder:text-auth-subtle focus:ring-0 ${focusOutline}`;
const labelClass = 'text-[13px] font-bold text-auth-text';
const actionClass = `min-h-12.5 gap-2 rounded-auth text-[13px] font-bold ${focusOutline}`;
const providerActionClass = `${actionClass} border border-auth-border bg-auth-bg text-auth-text enabled:hover:bg-auth-panel disabled:opacity-67`;

export default function Login(props: Props) {
    return <AuthLayout>{(language) => <SignIn {...props} language={language} />}</AuthLayout>;
}

function SignIn({
    googleEnabled,
    passkeyEnabled,
    stage: initialStage,
    googleError,
    language,
}: Props & { language: Language }) {
    const t = copy[language];
    const [stage, setStage] = useState<Stage>(initialStage);
    const [email, setEmail] = useState('');
    const [code, setCode] = useState('');
    const [busy, setBusy] = useState('');
    const [error, setError] = useState<ErrorKey | null>(googleError ? 'googleFailed' : null);
    const title = stage === 'email' ? t.title : stage === 'code' ? t.codeTitle : t.totpTitle;
    const [passkeySupported, setPasskeySupported] = useState(false);
    useEffect(() => {
        setPasskeySupported(
            globalThis.isSecureContext &&
                typeof PublicKeyCredential !== 'undefined' &&
                typeof PublicKeyCredential.parseRequestOptionsFromJSON === 'function' &&
                typeof PublicKeyCredential.prototype.toJSON === 'function',
        );
    }, []);
    const passkeyReady = passkeyEnabled && passkeySupported;

    async function run(action: string, work: () => Promise<void>) {
        if (busy) return;
        setBusy(action);
        setError(null);
        try {
            await work();
        } catch (failure) {
            if (failure instanceof AuthError) setError(failure.key);
            else if (!(failure instanceof DOMException && ['AbortError', 'NotAllowedError'].includes(failure.name)))
                setError('failed');
        } finally {
            setBusy('');
        }
    }

    function submit(event: FormEvent<HTMLFormElement>) {
        event.preventDefault();
        void run('form', async () => {
            if (stage === 'email') {
                await authRequest('/auth/email/request', { email: email.trim() });
                setStage('code');
                return;
            }
            const result = await authRequest<{ status: string }>(
                stage === 'code' ? '/auth/email/verify' : '/auth/totp/verify',
                { code },
            );
            if (result.status === 'totp_required') {
                setCode('');
                setStage('totp');
            } else {
                signedIn(result.status);
            }
        });
    }

    function passkey() {
        void run('passkey', async () => {
            const { publicKey } = await authRequest<{ publicKey: PublicKeyCredentialRequestOptionsJSON }>(
                '/auth/passkey/start',
            );
            const credential = await navigator.credentials.get({
                publicKey: PublicKeyCredential.parseRequestOptionsFromJSON(publicKey),
            });
            if (!(credential instanceof PublicKeyCredential)) return;
            const result = await authRequest<{ status: string }>('/auth/passkey/finish', credential.toJSON());
            signedIn(result.status);
        });
    }

    function google() {
        void run('google', async () => {
            const { url } = await authRequest<{ url: string }>('/auth/google/start');
            const target = new URL(url);
            if (target.origin !== 'https://accounts.google.com') throw new AuthError('googleFailed');
            window.location.assign(target.href);
        });
    }

    return (
        <section className="w-full text-auth-text" aria-labelledby="auth-login-title">
            <Head title={title} />
            <header className="mb-6.5">
                <p className="mb-2.25 text-[11px] font-[750] tracking-widest text-auth-accent uppercase">{t.account}</p>
                <h1 id="auth-login-title" className="mb-2 text-3xl leading-[1.23] font-[750] tracking-[-0.035em]">
                    {title}
                </h1>
                <p className="text-sm leading-[1.6] text-auth-muted">
                    {stage === 'email' ? t.intro : stage === 'code' ? t.codeIntro : t.totpIntro}
                </p>
            </header>
            <Form className="grid gap-4" validationBehavior="native" onSubmit={submit}>
                {stage === 'email' ? (
                    <TextField
                        key="email"
                        className="grid gap-2"
                        name="email"
                        type="email"
                        isRequired
                        value={email}
                        onChange={setEmail}
                    >
                        <Label className={labelClass}>{t.email}</Label>
                        <Input
                            fullWidth
                            className={inputClass}
                            autoComplete="email"
                            placeholder="ban@example.com"
                            maxLength={254}
                        />
                    </TextField>
                ) : (
                    <TextField
                        key={stage}
                        className="grid gap-2"
                        name="code"
                        isRequired
                        value={code}
                        onChange={(v) => setCode(v.replace(/[^0-9]/g, '').slice(0, 6))}
                    >
                        <Label className={labelClass}>{t.code}</Label>
                        <Input
                            fullWidth
                            className={`${inputClass} tracking-[0.35em] tabular-nums`}
                            autoFocus
                            inputMode="numeric"
                            autoComplete="one-time-code"
                            pattern="[0-9]{6}"
                            placeholder="000000"
                            maxLength={6}
                        />
                    </TextField>
                )}
                {error && (
                    <p className="text-[13px] text-auth-accent" role="alert">
                        {t[error]}
                    </p>
                )}
                <Button
                    type="submit"
                    fullWidth
                    className={`${actionClass} bg-auth-accent text-auth-on-accent enabled:hover:bg-auth-accent-hover`}
                    isPending={busy === 'form'}
                    isDisabled={!!busy && busy !== 'form'}
                >
                    {stage === 'email' ? t.send : t.verify} <Icon name="arrow" />
                </Button>
            </Form>
            {stage === 'email' ? (
                <>
                    <div className="mt-4.25 mb-5 flex items-center gap-3 text-[13px] text-auth-muted before:h-px before:flex-1 before:bg-auth-divider after:h-px after:flex-1 after:bg-auth-divider">
                        {t.or}
                    </div>
                    <div className="grid gap-4">
                        <Button
                            type="button"
                            variant="secondary"
                            fullWidth
                            className={providerActionClass}
                            onPress={passkey}
                            isPending={busy === 'passkey'}
                            isDisabled={!passkeyReady || (!!busy && busy !== 'passkey')}
                            aria-describedby={!passkeyReady ? 'passkey-unavailable' : undefined}
                        >
                            <Icon name="fingerprint" /> {t.passkey}
                        </Button>
                        {!passkeyReady && (
                            <p id="passkey-unavailable" className="sr-only">
                                {t.unavailable}
                            </p>
                        )}
                        {googleEnabled && (
                            <Button
                                type="button"
                                variant="secondary"
                                fullWidth
                                className={providerActionClass}
                                onPress={google}
                                isPending={busy === 'google'}
                                isDisabled={!!busy && busy !== 'google'}
                            >
                                <svg
                                    className="size-5 shrink-0"
                                    viewBox="0 0 48 48"
                                    aria-hidden="true"
                                    focusable="false"
                                >
                                    <path
                                        fill="#EA4335"
                                        d="M24 9.5c3.54 0 6.71 1.22 9.21 3.6l6.85-6.85C35.9 2.38 30.47 0 24 0 14.62 0 6.51 5.38 2.56 13.22l7.98 6.19C12.43 13.72 17.74 9.5 24 9.5Z"
                                    />
                                    <path
                                        fill="#4285F4"
                                        d="M46.98 24.55c0-1.57-.15-3.09-.38-4.55H24v9.02h12.94c-.58 2.96-2.25 5.48-4.76 7.18l7.73 6C44.42 38.04 46.98 31.9 46.98 24.55Z"
                                    />
                                    <path
                                        fill="#FBBC05"
                                        d="M10.53 28.59A14.4 14.4 0 0 1 9.77 24c0-1.6.27-3.14.76-4.59l-7.98-6.19A23.9 23.9 0 0 0 0 24c0 3.87.92 7.53 2.56 10.78l7.97-6.19Z"
                                    />
                                    <path
                                        fill="#34A853"
                                        d="M24 48c6.48 0 11.93-2.13 15.91-5.8l-7.73-6c-2.15 1.45-4.92 2.3-8.18 2.3-6.26 0-11.57-4.22-13.47-9.91l-7.98 6.19C6.51 42.62 14.62 48 24 48Z"
                                    />
                                </svg>
                                {t.google}
                            </Button>
                        )}
                    </div>
                </>
            ) : (
                <Button
                    type="button"
                    variant="ghost"
                    fullWidth
                    className={`mt-3 bg-transparent text-auth-muted enabled:hover:bg-auth-panel ${focusOutline}`}
                    isDisabled={!!busy}
                    onPress={() => {
                        setStage('email');
                        setCode('');
                        setError(null);
                    }}
                >
                    {t.back}
                </Button>
            )}
        </section>
    );
}

function signedIn(status: string) {
    if (status !== 'authenticated') throw new AuthError('failed');
    window.location.assign('/home');
}

class AuthError extends Error {
    constructor(readonly key: ErrorKey) {
        super(key);
    }
}

// The existing endpoints return JSON status codes, not Inertia redirects.
async function authRequest<T = unknown>(path: string, body?: unknown): Promise<T> {
    const token = document.cookie.split('; ').find((cookie) => cookie.startsWith('XSRF-TOKEN='));
    if (!token) throw new AuthError('expired');
    const response = await fetch(path, {
        method: 'POST',
        credentials: 'same-origin',
        headers: {
            Accept: 'application/json',
            'Content-Type': 'application/json',
            'X-XSRF-TOKEN': decodeURIComponent(token.slice('XSRF-TOKEN='.length)),
        },
        body: JSON.stringify(body ?? {}),
    });
    if (!response.ok) {
        if (response.status === 419) throw new AuthError('expired');
        if (response.status === 429) throw new AuthError('rate');
        if (response.status === 401 || response.status === 422) throw new AuthError('invalid');
        throw new AuthError('failed');
    }
    return (await response.json()) as T;
}

function Icon({ name }: { name: 'arrow' | 'fingerprint' }) {
    return (
        <svg
            width="16"
            height="16"
            viewBox="0 0 24 24"
            fill="none"
            stroke="currentColor"
            strokeWidth="1.7"
            strokeLinecap="round"
            strokeLinejoin="round"
            aria-hidden="true"
        >
            {name === 'arrow' ? (
                <path d="M4 12h15m-6-6 6 6-6 6" />
            ) : (
                <path d="M3 13v-2a9 9 0 0 1 15.5-6.2M21 11a9 9 0 0 1-1 4M6 19c.7-2 1-4.3 1-7a5 5 0 0 1 10 0c0 3-.4 5.7-1.2 8M3 17l.3-1.5M10 22c1.3-3 2-6.4 2-10m7.5 6-.6 1" />
            )}
        </svg>
    );
}
