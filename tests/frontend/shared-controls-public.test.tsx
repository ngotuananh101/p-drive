/// <reference types="node" />
import { readFileSync } from 'node:fs';
import { beforeAll, expect, test } from 'vitest';
import i18n from 'i18next';
import { renderToStaticMarkup } from 'react-dom/server';
import '../../resources/js/i18n';
import { AuthLayout } from '../../resources/js/layouts/AuthLayout';
import { AccountMenu } from '../../resources/js/components/AccountMenu';
import { WorkspaceLayout } from '../../resources/js/layouts/WorkspaceLayout';
import type { CloudConnection } from '../../resources/js/components/workspace';
import { LanguageToggle } from '../../resources/js/components/LanguageToggle';
import { ThemeToggle } from '../../resources/js/components/ThemeToggle';

// Group B layout contract: the public/auth/account/navigation surfaces use the
// shared pdrive controls. The page bodies are inline JSX without a render harness,
// so their class contract is asserted on the source, and reusable components are
// asserted on rendered markup.

function source(path: string) {
    return readFileSync(new URL(`../../resources/js/${path}`, import.meta.url), 'utf8');
}

function tokens(className: string) {
    return className.split(/\s+/u).filter(Boolean);
}

/** Reads the literal `className` of the first tag matching a source pattern. */
function tagClass(code: string, pattern: RegExp) {
    const tag = pattern.exec(code);
    expect(tag, `expected markup matching ${pattern}`).not.toBeNull();
    const className = /className="([^"]*)"/u.exec(tag![0]);
    expect(className, `expected a literal className in ${tag![0]}`).not.toBeNull();
    return className![1];
}

/** Reads the literal `className` that follows an attribute inside the same tag. */
function classAfter(code: string, anchor: string) {
    const at = code.indexOf(anchor);
    expect(at, `expected ${anchor}`).toBeGreaterThan(-1);
    const start = code.indexOf('className="', at);
    expect(start, `expected a literal className after ${anchor}`).toBeGreaterThan(-1);
    const valueStart = start + 'className="'.length;
    return code.slice(valueStart, code.indexOf('"', valueStart));
}

/** Reads the literal `className` of the tag that precedes an anchor inside it. */
function classBefore(code: string, anchor: string) {
    const at = code.indexOf(anchor);
    expect(at, `expected ${anchor}`).toBeGreaterThan(-1);
    const start = code.lastIndexOf('className="', at);
    expect(start, `expected a literal className before ${anchor}`).toBeGreaterThan(-1);
    const valueStart = start + 'className="'.length;
    return code.slice(valueStart, code.indexOf('"', valueStart));
}

function expectClasses(className: string, expected: readonly string[]) {
    const values = tokens(className);
    for (const token of expected) {
        expect(values, `expected "${token}" in "${className}"`).toContain(token);
    }
}

function expectNoClasses(className: string, rejected: readonly string[]) {
    const values = tokens(className);
    for (const token of rejected) {
        expect(values, `did not expect "${token}" in "${className}"`).not.toContain(token);
    }
}

const welcome = source('pages/Welcome.tsx');
const authLayout = source('layouts/AuthLayout.tsx');
const workspaceLayout = source('layouts/WorkspaceLayout.tsx');
const login = source('pages/Auth/Login.tsx');
const accountMenu = source('components/AccountMenu.tsx');
const viewer = source('pages/CloudFileViewer.tsx');
const errorPage = source('pages/Error.tsx');

const cloud: CloudConnection = { id: 12, provider: 's3', display_name: 'Team bucket', status: 'active' };

function workspace(selectedCloud: CloudConnection | null) {
    return renderToStaticMarkup(
        <WorkspaceLayout
            owner={{ name: 'Nathan Adams' }}
            clouds={[cloud]}
            selectedCloud={selectedCloud}
            onSelectCloud={() => undefined}
            onLogout={() => undefined}
            loggingOut={false}
            theme="light"
            toggleTheme={() => undefined}
        >
            <p>workspace</p>
        </WorkspaceLayout>,
    );
}

beforeAll(async () => {
    await i18n.changeLanguage('en');
});

test('renders the landing call to action as a shared primary pill', () => {
    const className = tagClass(welcome, /<InertiaLink[\s\S]*?>/u);

    expectClasses(className, ['pdrive-button', 'pdrive-button--primary', 'rounded-full', 'px-5']);
    expectNoClasses(className, ['button', 'bg-auth-accent', 'hover:bg-auth-accent-hover']);
});

test('keeps the landing toggles as 40px pills on the shared surface', () => {
    const language = tagClass(welcome, /<LanguageToggle[\s\S]*?\/>/u);
    const theme = tagClass(welcome, /<ThemeToggle[\s\S]*?\/>/u);

    expectClasses(language, ['pdrive-button', 'pdrive-button--secondary', 'rounded-full', 'px-3']);
    expectClasses(theme, ['pdrive-button', 'pdrive-button--secondary', 'pdrive-button--icon', 'rounded-full']);

    for (const className of [language, theme]) {
        expectClasses(className, ['rounded-full']);
        expectNoClasses(className, ['h-10', 'size-10', 'data-[hovered]:bg-auth-accent-soft']);
    }
});

test('uses shared ghost toolbar controls in the auth layout', () => {
    expect(authLayout).not.toContain('toolbarButtonClasses');
    expect(authLayout).not.toContain('rounded-lg');

    const theme = tagClass(authLayout, /<ThemeToggle[\s\S]*?\/>/u);
    const language = tagClass(authLayout, /<LanguageToggle[\s\S]*?\/>/u);

    expectClasses(theme, ['pdrive-button', 'pdrive-button--ghost', 'pdrive-button--dense', 'pdrive-button--icon']);
    expectClasses(language, ['pdrive-button', 'pdrive-button--ghost', 'pdrive-button--dense']);
    expectNoClasses(language, ['pdrive-button--icon']);
});

test('renders the auth toolbar toggles with the shared dense ghost controls', () => {
    const markup = renderToStaticMarkup(
        <AuthLayout>
            <p>form</p>
        </AuthLayout>,
    );
    const classes = [...markup.matchAll(/class="([^"]*)"/gu)].map((match) => tokens(match[1]));

    expect(classes.filter((value) => value.includes('pdrive-button--dense'))).toHaveLength(2);
    expect(classes.some((value) => value.includes('pdrive-button--icon'))).toBe(true);
});

test('keeps the workspace brand and preview chip exceptions intact', () => {
    expect(authLayout).toContain('bg-auth-brand');
    expect(authLayout).toContain('bg-auth-badge-bg');
    expect(authLayout).toContain("t('auth.preview')");
});

test('uses shared ghost navigation rows in the workspace sidebar', () => {
    expect(workspaceLayout).not.toContain('navRowClasses');
    expect(workspaceLayout).not.toContain('iconButtonClasses');
    expect(workspaceLayout).not.toContain('focusClasses');

    const start = workspaceLayout.indexOf('function navClasses');
    expect(start).toBeGreaterThan(-1);
    const end = workspaceLayout.indexOf('\n}', start);
    const nav = workspaceLayout.slice(start, end).replace(/['+`]/gu, ' ');

    expectClasses(nav, [
        'pdrive-button',
        'pdrive-button--ghost',
        'pdrive-button--start',
        'pdrive-button--block',
        'min-h-[43px]',
        'gap-3',
        'px-3',
        'text-sm',
        'bg-auth-accent-soft',
        'text-auth-accent',
    ]);
    expect(nav).toContain('hover:bg-auth-accent-soft');
    expect(nav).toContain('hover:text-auth-text');
});

test('keeps workspace header icon buttons at 36px and the language caret variant', () => {
    const theme = tagClass(workspaceLayout, /<ThemeToggle[\s\S]*?\/>/u);
    const language = tagClass(workspaceLayout, /<LanguageToggle[\s\S]*?\/>/u);

    expectClasses(theme, ['pdrive-button', 'pdrive-button--ghost', 'pdrive-button--icon', 'pdrive-button--dense']);
    expectClasses(language, ['pdrive-button', 'pdrive-button--ghost', 'pdrive-button--dense', '[&>svg]:hidden']);
    expectNoClasses(language, ['pdrive-button--icon']);
    expectClasses(language, ['after:rotate-45', 'after:border-current', 'pr-2.5']);

    const trigger = tagClass(workspaceLayout, /<Drawer\.Trigger[\s\S]*?>/u);
    const close = tagClass(workspaceLayout, /<Drawer\.CloseTrigger[\s\S]*?>/u);
    for (const className of [trigger, close]) {
        expectClasses(className, [
            'pdrive-button',
            'pdrive-button--ghost',
            'pdrive-button--icon',
            'pdrive-button--dense',
        ]);
    }
});

test('preserves visible hover feedback on auth and workspace navigational controls', () => {
    // The ghost hover surface equals the layout background, so navigation keeps the accent-soft cue.
    const authToggles = [
        tagClass(authLayout, /<ThemeToggle[\s\S]*?\/>/u),
        tagClass(authLayout, /<LanguageToggle[\s\S]*?\/>/u),
    ];
    for (const className of authToggles) {
        expectClasses(className, ['hover:bg-auth-accent-soft', 'hover:text-auth-text']);
    }

    const workspaceControls = [
        tagClass(workspaceLayout, /<ThemeToggle[\s\S]*?\/>/u),
        tagClass(workspaceLayout, /<LanguageToggle[\s\S]*?\/>/u),
        tagClass(workspaceLayout, /<Drawer\.Trigger[\s\S]*?>/u),
        tagClass(workspaceLayout, /<Drawer\.CloseTrigger[\s\S]*?>/u),
    ];
    for (const className of workspaceControls) {
        expectClasses(className, ['hover:bg-auth-accent-soft', 'hover:text-auth-text']);
    }

    const markup = workspace(null);
    const classes = [...markup.matchAll(/class="([^"]*)"/gu)].map((match) => tokens(match[1]));
    const hoverRows = classes.filter(
        (value) => value.includes('pdrive-button--start') && value.includes('hover:bg-auth-accent-soft'),
    );
    expect(hoverRows).toHaveLength(1);
    expect(hoverRows[0]).not.toContain('bg-auth-accent-soft');
});

test('preserves visible hover feedback on the landing and login navigation controls', () => {
    // Previously: landing pills hovered accent-soft, login providers/back used the auth panel tone.
    for (const className of [
        tagClass(welcome, /<LanguageToggle[\s\S]*?\/>/u),
        tagClass(welcome, /<ThemeToggle[\s\S]*?\/>/u),
    ]) {
        expectClasses(className, ['hover:bg-auth-accent-soft']);
    }

    const provider = classBefore(login, "isPending={busy === 'passkey'}");
    expectClasses(provider, ['hover:bg-auth-panel']);

    const google = classBefore(login, "isPending={busy === 'google'}");
    expectClasses(google, ['hover:bg-auth-panel']);

    const back = classBefore(login, "t('login.back')");
    expectClasses(back, ['hover:bg-auth-panel']);
});

test('keeps the compact language toggle geometry inside the auth and workspace toolbars', () => {
    expectClasses(tagClass(authLayout, /<LanguageToggle[\s\S]*?\/>/u), ['px-2']);

    const workspaceLanguage = tagClass(workspaceLayout, /<LanguageToggle[\s\S]*?\/>/u);
    expectClasses(workspaceLanguage, ['pl-2', 'pr-2.5']);
});

test('renders the workspace navigation rows and header controls with shared classes', () => {
    const markup = workspace(null);
    const classes = [...markup.matchAll(/class="([^"]*)"/gu)].map((match) => tokens(match[1]));

    const rows = classes.filter(
        (value) => value.includes('pdrive-button--start') && value.includes('pdrive-button--block'),
    );
    expect(rows.length).toBeGreaterThanOrEqual(2);
    expect(rows[0]).toEqual(expect.arrayContaining(['min-h-[43px]', 'gap-3', 'px-3', 'text-sm']));
    expect(markup).toContain('aria-current="page"');

    const cloudRow = classes.find((value) => value.includes('min-h-[54px]'));
    expect(cloudRow).toEqual(expect.arrayContaining(['h-auto', 'gap-2.5', 'px-2', 'text-left']));
    expect(cloudRow!.some((value) => value.startsWith('bg-auth-accent-soft'))).toBe(false);

    expect(classes.filter((value) => value.includes('pdrive-button--dense')).length).toBeGreaterThanOrEqual(3);
    expect(markup).toContain('after:rotate-45');
    expect(markup).toContain('size-[34px]');
});

test('marks the selected workspace destination with the active navigation style', () => {
    const markup = workspace(cloud);
    const classes = [...markup.matchAll(/class="([^"]*)"/gu)].map((match) => tokens(match[1]));

    // The account avatar trigger is an intentional accent-soft exception, so only nav rows count here.
    const active = classes.filter(
        (value) => value.includes('bg-auth-accent-soft') && value.includes('pdrive-button--start'),
    );
    expect(active).toHaveLength(1);
    expect(active[0]).toEqual(expect.arrayContaining(['pdrive-button--block', 'text-auth-accent']));
    expect(markup.match(/aria-current="page"/gu)).toHaveLength(1);
});

test('migrates the account settings modal to shared actions and field', () => {
    expectClasses(classAfter(accountMenu, '<Input'), ['pdrive-input']);

    const cancel = classAfter(accountMenu, 'variant="secondary"');
    expectClasses(cancel, ['pdrive-button', 'pdrive-button--secondary']);

    const save = classAfter(accountMenu, 'isPending={saving}');
    expectClasses(save, ['pdrive-button', 'pdrive-button--primary']);
    expect(accountMenu).toContain('<PendingButton');
});

test('keeps the account avatar trigger and menu primitives as intentional exceptions', () => {
    const trigger = tagClass(accountMenu, /<Dropdown\.Trigger[\s\S]*?>/u);
    expectClasses(trigger, ['size-[34px]', 'rounded-full', 'bg-auth-accent-soft', 'text-auth-accent']);

    expect(accountMenu).toContain('rounded-workspace-inset');
    expect(accountMenu).toContain('variant="danger"');
});

test('renders the account avatar trigger with its initials and accessible name', () => {
    const markup = renderToStaticMarkup(
        <AccountMenu name="Nathan Adams" theme="light" onLogout={() => undefined} loggingOut={false} />,
    );

    expect(markup).toContain('aria-label="');
    expect(markup).toContain('size-[34px]');
    expect(markup).toContain('>NA</span>');
});

test('migrates the login fields and actions onto shared controls at the taller auth geometry', () => {
    expect(login).not.toContain('inputClass');
    expect(login).not.toContain('actionClass');
    expect(login).not.toContain('providerActionClass');
    expect(login).not.toContain('focusOutline');

    expectClasses(classBefore(login, 'autoComplete="email"'), ['pdrive-input', 'min-h-11.5']);
    expectClasses(classBefore(login, 'autoComplete="one-time-code"'), [
        'pdrive-input',
        'min-h-11.5',
        'tracking-[0.35em]',
    ]);

    const submit = classBefore(login, "isPending={busy === 'form'}");
    expectClasses(submit, ['pdrive-button', 'pdrive-button--primary', 'min-h-12.5', 'w-full']);

    const provider = classBefore(login, "isPending={busy === 'passkey'}");
    expectClasses(provider, ['pdrive-button', 'pdrive-button--secondary', 'min-h-12.5', 'w-full']);

    const google = classBefore(login, "isPending={busy === 'google'}");
    expectClasses(google, ['pdrive-button', 'pdrive-button--secondary', 'min-h-12.5', 'w-full']);

    const back = classBefore(login, "t('login.back')");
    expectClasses(back, ['pdrive-button', 'pdrive-button--ghost', 'w-full']);
});

test('preserves the login behavior wiring while migrating the look', () => {
    expect(login).toContain('isInvalid={fieldError');
    expect(login).toContain('<FieldError');
    expect(login).toContain("isPending={busy === 'form'}");
    expect(login).toContain("isDisabled={!passkeyReady || (!!busy && busy !== 'passkey')}");
    expect(login).toContain('<PendingButton');
});

test('migrates the preview header actions to compact shared buttons', () => {
    const retry = classAfter(viewer, 'size="sm"');
    expectClasses(retry, ['pdrive-button', 'pdrive-button--secondary', 'pdrive-button--compact']);

    const download = classAfter(viewer, 'download={download.download}');
    expectClasses(download, ['pdrive-button', 'pdrive-button--secondary', 'pdrive-button--compact']);

    const close = tagClass(viewer, /<Link[\s\S]*?>/u);
    expectClasses(close, ['pdrive-button', 'pdrive-button--text', 'hover:underline', 'h-8', 'px-2', 'text-xs']);

    const theme = tagClass(viewer, /<ThemeToggle[\s\S]*?\/>/u);
    expectClasses(theme, ['pdrive-button', 'pdrive-button--ghost', 'pdrive-button--icon', 'pdrive-button--compact']);
});

test('keeps the renderer-owned preview appearance and error page out of scope', () => {
    const surface = source('components/FilePreviewSurface.tsx');
    expect(surface).not.toContain('pdrive-');
    expect(errorPage).not.toContain('pdrive-');
    expect(errorPage).not.toContain('data-auth-theme');
});

test('keeps toggles as pass-through controls with the shared classes from the call site', () => {
    const theme = renderToStaticMarkup(
        <ThemeToggle
            dark={false}
            label="Dark"
            onPress={() => undefined}
            className="pdrive-button pdrive-button--ghost pdrive-button--icon pdrive-button--dense"
        />,
    );
    const language = renderToStaticMarkup(
        <LanguageToggle
            language="en"
            label="Language"
            onPress={() => undefined}
            className="pdrive-button pdrive-button--ghost pdrive-button--dense"
        />,
    );

    expect(theme).toContain('aria-label="Dark"');
    expect(theme).toContain('pdrive-button pdrive-button--ghost pdrive-button--icon pdrive-button--dense');
    expect(language).toContain('aria-label="Language"');
    expect(language).toContain('pdrive-button pdrive-button--ghost pdrive-button--dense');
    expect(language).toContain('EN');
});
