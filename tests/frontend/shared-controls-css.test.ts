/// <reference types="node" />
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { compile } from '@tailwindcss/node';
import { expect, test } from 'vitest';

const css = readFileSync(new URL('../../resources/css/app.css', import.meta.url), 'utf8');
const root = fileURLToPath(new URL('../..', import.meta.url));

function escapeRegExp(value: string) {
    return value.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
}

function matchingBrace(source: string, open: number) {
    let depth = 0;
    for (let index = open; index < source.length; index += 1) {
        if (source[index] === '{') depth += 1;
        else if (source[index] === '}') {
            depth -= 1;
            if (depth === 0) return index;
        }
    }
    throw new Error('unbalanced braces in resources/css/app.css');
}

function ruleBody(source: string, selector: string) {
    let from = 0;
    for (;;) {
        const at = source.indexOf(selector, from);
        expect(at, `expected a rule for ${selector}`).toBeGreaterThan(-1);
        let cursor = at + selector.length;
        while (/\s/u.test(source[cursor] ?? '')) cursor += 1;
        if (source[cursor] === ',' || source[cursor] === '{') {
            const open = source.indexOf('{', cursor);
            return source.slice(open + 1, matchingBrace(source, open));
        }
        from = at + 1;
    }
}

function declaration(body: string, property: string) {
    const match = new RegExp(`(?:^|;)\\s*${escapeRegExp(property)}\\s*:\\s*([^;]+);`).exec(body);
    expect(match, `expected the ${property} declaration`).not.toBeNull();
    return match![1].replace(/\s+/gu, ' ').trim();
}

function customLayer() {
    const marker = '@layer components {';
    const at = css.indexOf(marker);
    expect(at, 'expected a shared controls components layer').toBeGreaterThan(-1);
    const open = css.indexOf('{', at);
    return css.slice(open + 1, matchingBrace(css, open));
}

type Specificity = [number, number, number];

function matchingParen(source: string, open: number) {
    let depth = 0;
    for (let index = open; index < source.length; index += 1) {
        if (source[index] === '(') depth += 1;
        else if (source[index] === ')') {
            depth -= 1;
            if (depth === 0) return index;
        }
    }
    throw new Error(`unbalanced parentheses in ${source}`);
}

function splitTopLevel(value: string) {
    const parts: string[] = [];
    let depth = 0;
    let start = 0;
    for (let index = 0; index < value.length; index += 1) {
        if (value[index] === '(' || value[index] === '[') depth += 1;
        else if (value[index] === ')' || value[index] === ']') depth -= 1;
        else if (value[index] === ',' && depth === 0) {
            parts.push(value.slice(start, index));
            start = index + 1;
        }
    }
    parts.push(value.slice(start));
    return parts;
}

function maxSpecificity(values: Specificity[]) {
    return values.reduce((best, value) => (compareSpecificity(value, best) > 0 ? value : best), [
        0, 0, 0,
    ] as Specificity);
}

function compareSpecificity(a: Specificity, b: Specificity) {
    for (let index = 0; index < 3; index += 1) {
        if (a[index] !== b[index]) return a[index] - b[index];
    }
    return 0;
}

// Sufficient for the selectors in this file: :is/:not/:has take their most specific
// argument and :where contributes nothing, as in the CSS Selectors specification.
function specificity(selector: string): Specificity {
    const result: Specificity = [0, 0, 0];

    for (let index = 0; index < selector.length; index += 1) {
        const character = selector[index];
        if (character === '[') {
            result[1] += 1;
            index = selector.indexOf(']', index);
        } else if (character === '.') {
            result[1] += 1;
            const ident = /^[a-z0-9_-]+/iu.exec(selector.slice(index + 1))?.[0] ?? '';
            index += ident.length;
        } else if (character === '#') {
            result[0] += 1;
            const ident = /^[a-z0-9_-]+/iu.exec(selector.slice(index + 1))?.[0] ?? '';
            index += ident.length;
        } else if (character === ':') {
            if (selector[index + 1] === ':') {
                result[2] += 1;
                const ident = /^[a-z0-9-]+/iu.exec(selector.slice(index + 2))?.[0] ?? '';
                index += 1 + ident.length;
                continue;
            }

            const name = /^[a-z-]+/iu.exec(selector.slice(index + 1))?.[0] ?? '';
            index += name.length;
            if (['is', 'not', 'has', 'where'].includes(name)) {
                const open = selector.indexOf('(', index);
                const close = matchingParen(selector, open);
                if (name !== 'where') {
                    const inner = splitTopLevel(selector.slice(open + 1, close)).map((part) =>
                        specificity(part.trim()),
                    );
                    const [ids, classes, types] = maxSpecificity(inner);
                    result[0] += ids;
                    result[1] += classes;
                    result[2] += types;
                }
                index = close;
            } else {
                result[1] += 1;
                if (selector[index + 1] === '(') index = matchingParen(selector, index + 1);
            }
        } else if (/[a-z]/iu.test(character)) {
            result[2] += 1;
            const rest = /^[a-z0-9-]+/iu.exec(selector.slice(index))?.[0] ?? character;
            index += rest.length - 1;
        }
    }

    return result;
}

test('keeps the reference light and dark theme tokens', () => {
    const light = ruleBody(css, '[data-auth-theme]');
    const dark = ruleBody(css, "[data-auth-theme='dark']");

    for (const [property, value] of [
        ['--auth-radius', '9px'],
        ['--auth-accent', '#cc0714'],
        ['--auth-accent-hover', '#b30611'],
        ['--auth-on-accent', '#fff'],
        ['--auth-surface', '#fff'],
        ['--auth-bg', '#fdfdfd'],
        ['--auth-border', '#d9d9df'],
        ['--auth-divider', '#eceaeb'],
        ['--auth-focus', '#c50715'],
        ['--auth-text', '#222429'],
        ['--auth-muted', '#636773'],
    ]) {
        expect(declaration(light, property), property).toBe(value);
    }

    expect(declaration(dark, '--auth-accent')).toBe('#ff7a85');
    expect(declaration(dark, '--auth-accent-hover')).toBe('#ff9ba4');
    expect(declaration(dark, '--auth-focus')).toBe('#ff8d98');
    expect(declaration(dark, '--auth-surface')).toBe('#27252b');
    expect(declaration(dark, '--auth-bg')).toBe('#17171b');
});

test('exposes the reference radius and surfaces to Tailwind utilities', () => {
    const theme = ruleBody(css, '@theme inline');

    expect(declaration(theme, '--radius-auth')).toBe('var(--auth-radius)');
    expect(declaration(theme, '--color-auth-accent')).toBe('var(--auth-accent)');
    expect(declaration(theme, '--color-auth-accent-hover')).toBe('var(--auth-accent-hover)');
    expect(declaration(theme, '--color-auth-surface')).toBe('var(--auth-surface)');
    expect(declaration(theme, '--color-auth-bg')).toBe('var(--auth-bg)');
    expect(declaration(theme, '--color-auth-divider')).toBe('var(--auth-divider)');
    expect(declaration(theme, '--color-auth-border')).toBe('var(--auth-border)');
    expect(declaration(theme, '--color-auth-focus')).toBe('var(--auth-focus)');
    expect(declaration(theme, '--color-auth-text')).toBe('var(--auth-text)');
    expect(declaration(theme, '--color-auth-muted')).toBe('var(--auth-muted)');
});

test('defines a 40px standard button on the reference radius and surface', () => {
    const button = ruleBody(css, '.pdrive-button');

    expect(declaration(button, 'display')).toBe('inline-flex');
    expect(declaration(button, 'align-items')).toBe('center');
    expect(declaration(button, 'justify-content')).toBe('center');
    expect(declaration(button, 'gap')).toBe('0.5rem');
    expect(declaration(button, 'height')).toBe('var(--pdrive-button-height, 2.5rem)');
    expect(declaration(button, 'padding-inline')).toBe('var(--pdrive-button-padding, 1rem)');
    expect(declaration(button, 'border')).toBe('1px solid transparent');
    // The runtime token, not the :root --radius-auth alias: only --auth-radius
    // exists on the [data-auth-theme] element that the control is rendered in.
    expect(declaration(button, 'border-radius')).toBe('var(--auth-radius)');
    expect(declaration(button, 'background-color')).toBe('var(--auth-surface)');
    expect(declaration(button, 'color')).toBe('var(--auth-text)');
    expect(declaration(button, 'font-size')).toBe('0.75rem');
    expect(declaration(button, 'font-weight')).toBe('600');
    expect(declaration(button, 'white-space')).toBe('nowrap');
    expect(declaration(button, 'text-decoration')).toBe('none');
    expect(declaration(button, 'cursor')).toBe('pointer');
    expect(declaration(button, '--pdrive-button-height')).toBe('2.5rem');
    expect(declaration(button, '--pdrive-button-padding')).toBe('1rem');
});

test('defines the primary, secondary, danger, ghost and text button variants', () => {
    const primary = ruleBody(css, '.pdrive-button--primary');
    expect(declaration(primary, 'background-color')).toBe('var(--auth-accent)');
    expect(declaration(primary, 'color')).toBe('var(--auth-on-accent)');
    expect(declaration(primary, 'font-weight')).toBe('700');

    const secondary = ruleBody(css, '.pdrive-button--secondary');
    expect(declaration(secondary, 'border-color')).toBe('var(--auth-border)');
    expect(declaration(secondary, 'background-color')).toBe('var(--auth-surface)');
    expect(declaration(secondary, 'color')).toBe('var(--auth-text)');

    const danger = ruleBody(css, '.pdrive-button--danger');
    expect(declaration(danger, 'background-color')).toBe('var(--danger)');
    expect(declaration(danger, 'color')).toBe('var(--danger-foreground)');

    const ghost = ruleBody(css, '.pdrive-button--ghost');
    expect(declaration(ghost, 'border-color')).toBe('transparent');
    expect(declaration(ghost, 'background-color')).toBe('transparent');
    expect(declaration(ghost, 'color')).toBe('var(--auth-muted)');

    const text = ruleBody(css, '.pdrive-button--text');
    expect(declaration(text, 'height')).toBe('auto');
    expect(declaration(text, 'padding-inline')).toBe('0');
    expect(declaration(text, 'background-color')).toBe('transparent');
    expect(declaration(text, 'color')).toBe('var(--auth-accent)');
    expect(declaration(text, 'font-size')).toBe('0.875rem');
});

test('keeps compact sizes behind modifiers instead of shrinking every button', () => {
    const dense = ruleBody(css, '.pdrive-button--dense');
    expect(declaration(dense, '--pdrive-button-height')).toBe('2.25rem');
    expect(declaration(dense, '--pdrive-button-padding')).toBe('0.75rem');

    const compact = ruleBody(css, '.pdrive-button--compact');
    expect(declaration(compact, '--pdrive-button-height')).toBe('2rem');
    expect(declaration(compact, '--pdrive-button-padding')).toBe('0.625rem');

    const icon = ruleBody(css, '.pdrive-button--icon');
    expect(declaration(icon, 'width')).toBe('var(--pdrive-button-height)');
    expect(declaration(icon, 'min-width')).toBe('var(--pdrive-button-height)');
    expect(declaration(icon, 'padding-inline')).toBe('0');
    expect(declaration(icon, 'gap')).toBe('0');

    expect(declaration(ruleBody(css, '.pdrive-button--block'), 'width')).toBe('100%');
    expect(declaration(ruleBody(css, '.pdrive-button--start'), 'justify-content')).toBe('flex-start');
    expect(declaration(ruleBody(css, '.pdrive-button--start'), 'text-align')).toBe('left');
});

test('keeps HeroUI-compatible hover, focus-visible and disabled button states', () => {
    const primaryHover = ruleBody(css, "\n    .pdrive-button--primary:is(:hover, [data-hovered='true'])");
    expect(declaration(primaryHover, 'background-color')).toBe('var(--auth-accent-hover)');

    const secondaryHover = ruleBody(css, "\n    .pdrive-button--secondary:is(:hover, [data-hovered='true'])");
    expect(declaration(secondaryHover, 'background-color')).toBe('var(--auth-bg)');

    const ghostHover = ruleBody(css, "\n    .pdrive-button--ghost:is(:hover, [data-hovered='true'])");
    expect(declaration(ghostHover, 'background-color')).toBe('var(--auth-bg)');
    expect(declaration(ghostHover, 'color')).toBe('var(--auth-text)');

    const dangerHover = ruleBody(css, "\n    .pdrive-button--danger:is(:hover, [data-hovered='true'])");
    expect(declaration(dangerHover, 'background-color')).toBe('var(--danger-hover)');

    const focus = ruleBody(css, '.pdrive-button.pdrive-button:focus-visible');
    expect(declaration(focus, 'outline')).toBe('2px solid var(--auth-focus)');
    expect(declaration(focus, 'outline-offset')).toBe('2px');
    expect(declaration(focus, 'box-shadow')).toBe('none');

    const focusData = ruleBody(css, "\n    .pdrive-button[data-focus-visible='true']");
    expect(declaration(focusData, 'outline')).toBe('2px solid var(--auth-focus)');

    const disabled = ruleBody(css, ".pdrive-button:is(:disabled, [aria-disabled='true'], [data-disabled='true'])");
    expect(declaration(disabled, 'opacity')).toBe('var(--disabled-opacity, 0.5)');
    expect(declaration(disabled, 'cursor')).toBe('not-allowed');
    expect(declaration(ruleBody(css, ".pdrive-button[aria-disabled='true']"), 'pointer-events')).toBe('none');
});

test('leaves the pending state to HeroUI', () => {
    expect(customLayer()).not.toMatch(/\[data-pending/u);
});

test('defines the grouped field with one whole-field focus ring', () => {
    const field = ruleBody(css, '.pdrive-field');
    expect(declaration(field, 'display')).toBe('flex');
    expect(declaration(field, 'align-items')).toBe('center');
    expect(declaration(field, 'gap')).toBe('0.5rem');
    expect(declaration(field, 'min-height')).toBe('2.5rem');
    expect(declaration(field, 'padding-inline')).toBe('0.75rem');
    expect(declaration(field, 'border')).toBe('1px solid var(--auth-divider)');
    expect(declaration(field, 'border-radius')).toBe('var(--auth-radius)');
    expect(declaration(field, 'background-color')).toBe('var(--auth-bg)');
    expect(declaration(field, 'color')).toBe('var(--auth-text)');
    expect(declaration(field, 'font-size')).toBe('0.75rem');

    const focus = ruleBody(css, '.pdrive-field:focus-within');
    expect(declaration(focus, 'outline')).toBe('2px solid var(--auth-focus)');
    expect(declaration(focus, 'outline-offset')).toBe('2px');
    expect(declaration(focus, 'outline-style')).toBe('solid');

    expect(declaration(ruleBody(css, "\n    .pdrive-field[data-focus-within='true']"), 'outline')).toBe(
        '2px solid var(--auth-focus)',
    );

    const compact = ruleBody(css, '.pdrive-field--compact');
    expect(declaration(compact, 'min-height')).toBe('2.25rem');
    expect(declaration(compact, 'padding-inline')).toBe('0.625rem');
    expect(declaration(ruleBody(css, '.pdrive-field--block'), 'width')).toBe('100%');
});

test('suppresses the nested input ring only inside the grouped field wrapper', () => {
    const nested = ruleBody(css, '.pdrive-field.pdrive-field.pdrive-field :is(input, textarea, select)');
    expect(declaration(nested, 'padding')).toBe('0');
    expect(declaration(nested, 'border')).toBe('0');
    expect(declaration(nested, 'background-color')).toBe('transparent');
    expect(declaration(nested, 'color')).toBe('inherit');
    expect(declaration(nested, 'font')).toBe('inherit');
    expect(declaration(nested, 'outline')).toBe('none');
    expect(declaration(nested, 'box-shadow')).toBe('none');

    const hoverState = '.pdrive-field.pdrive-field.pdrive-field.pdrive-field :is(input, textarea, select):hover';
    const hovered = ruleBody(css, hoverState);
    expect(declaration(hovered, 'border')).toBe('0');
    expect(declaration(hovered, 'background-color')).toBe('transparent');
    expect(declaration(hovered, 'outline')).toBe('none');
    expect(declaration(hovered, 'box-shadow')).toBe('none');

    for (const state of [
        ':focus',
        ':focus-visible',
        "[data-hovered='true']",
        "[data-focused='true']",
        "[data-focus-visible='true']",
        "[data-invalid='true']",
        "[aria-invalid='true']",
    ]) {
        expect(customLayer(), state).toContain(
            `.pdrive-field.pdrive-field.pdrive-field.pdrive-field :is(input, textarea, select)${state}`,
        );
    }

    const layer = customLayer();
    expect(layer).not.toMatch(/(?:^|\n)\s*(?:input|textarea|select|button|a|\*)\s*\{/u);
    expect(layer).not.toMatch(/(?:^|\n)\s*\.input[\s,{]/u);
});

test('defines standalone input surfaces with invalid and disabled states', () => {
    const input = ruleBody(css, '.pdrive-input');
    expect(declaration(input, 'width')).toBe('100%');
    expect(declaration(input, 'min-height')).toBe('2.5rem');
    expect(declaration(input, 'padding-inline')).toBe('0.75rem');
    expect(declaration(input, 'border')).toBe('1px solid var(--auth-border)');
    expect(declaration(input, 'border-radius')).toBe('var(--auth-radius)');
    expect(declaration(input, 'background-color')).toBe('var(--auth-bg)');
    expect(declaration(input, 'color')).toBe('var(--auth-text)');
    expect(declaration(input, 'font-size')).toBe('0.75rem');
    expect(declaration(input, 'outline')).toBe('none');
    expect(declaration(input, 'box-shadow')).toBe('none');
    expect(declaration(input, '--input-bg')).toBe('var(--auth-bg)');
    expect(declaration(input, '--input-bg-hover')).toBe('var(--auth-bg)');
    expect(declaration(input, '--input-bg-focus')).toBe('var(--auth-bg)');

    expect(declaration(ruleBody(css, '.pdrive-input::placeholder'), 'color')).toBe('var(--auth-muted)');

    const focus = ruleBody(css, '.pdrive-input:is(:focus, :focus-visible)');
    expect(declaration(focus, 'outline')).toBe('2px solid var(--auth-focus)');
    expect(declaration(focus, 'outline-offset')).toBe('2px');
    expect(declaration(focus, 'box-shadow')).toBe('none');
    expect(declaration(focus, 'border-color')).toBe('var(--auth-border)');

    const invalid = ruleBody(css, ".pdrive-input:is([data-invalid='true'], [aria-invalid='true'])");
    expect(declaration(invalid, 'border-color')).toBe('var(--danger)');

    const fieldInvalid = ruleBody(css, '.pdrive-field--invalid');
    expect(declaration(fieldInvalid, 'border-color')).toBe('var(--danger)');

    const disabled = ruleBody(
        css,
        ".pdrive-input:is(:disabled, [disabled], [aria-disabled='true'], [data-disabled='true'])",
    );
    expect(declaration(disabled, 'opacity')).toBe('var(--disabled-opacity, 0.5)');
    expect(declaration(disabled, 'cursor')).toBe('not-allowed');
});

test('keeps standalone hover neutral against HeroUI state rules', () => {
    const hover = ruleBody(
        css,
        ".pdrive-input.pdrive-input.pdrive-input.pdrive-input:is(:hover, [data-hovered='true'])",
    );
    expect(declaration(hover, 'background-color')).toBe('var(--auth-bg)');
    expect(declaration(hover, 'border-color')).toBe('var(--auth-border)');
    expect(declaration(hover, 'box-shadow')).toBe('none');

    const invalidHover = ruleBody(
        css,
        ".pdrive-input.pdrive-input.pdrive-input.pdrive-input[data-invalid='true']:hover",
    );
    expect(declaration(invalidHover, 'background-color')).toBe('var(--auth-bg)');
    expect(declaration(invalidHover, 'border-color')).toBe('var(--danger)');

    const invalidClassHover = ruleBody(css, '.pdrive-input.pdrive-input.pdrive-input.pdrive-input--invalid:hover');
    expect(declaration(invalidClassHover, 'border-color')).toBe('var(--danger)');
});

test('keeps invalid class and grouped data/aria focus rings danger', () => {
    const invalidClassFocus = ruleBody(css, '.pdrive-input.pdrive-input.pdrive-input--invalid:focus');
    expect(declaration(invalidClassFocus, 'outline-color')).toBe('var(--danger)');
    expect(declaration(invalidClassFocus, 'box-shadow')).toBe('none');

    const invalidDataFocus = ruleBody(
        css,
        ".pdrive-input.pdrive-input.pdrive-input:is([data-invalid='true'], [aria-invalid='true']):focus",
    );
    expect(declaration(invalidDataFocus, 'outline-color')).toBe('var(--danger)');
    expect(declaration(invalidDataFocus, 'box-shadow')).toBe('none');

    for (const selector of [
        '.pdrive-field--invalid:focus-within',
        ".pdrive-field[data-invalid='true']:focus-within",
        ".pdrive-field[aria-invalid='true']:focus-within",
        ".pdrive-field:has([data-invalid='true']):focus-within",
        ".pdrive-field:has([aria-invalid='true']):focus-within",
    ]) {
        expect(declaration(ruleBody(css, selector), 'outline-color'), selector).toBe('var(--danger)');
    }

    expect(declaration(ruleBody(css, ".pdrive-field[data-invalid='true']"), 'border-color')).toBe('var(--danger)');
    expect(declaration(ruleBody(css, ".pdrive-field[aria-invalid='true']"), 'border-color')).toBe('var(--danger)');

    const fieldDisabled = ruleBody(css, '.pdrive-field:has(:disabled)');
    expect(declaration(fieldDisabled, 'opacity')).toBe('var(--disabled-opacity, 0.5)');
    expect(declaration(fieldDisabled, 'cursor')).toBe('not-allowed');
});

test('keeps every shared control opt-in and token-based', () => {
    const layer = customLayer();
    const selectors = [...layer.matchAll(/(?:^|\n)\s*([^{};\n]+?)\s*\{/gu)].map((match) => match[1].trim());

    expect(selectors.length).toBeGreaterThan(0);
    for (const selector of selectors) {
        expect(selector, selector).toMatch(/^\.pdrive-/u);
    }

    expect(layer).not.toMatch(/#[0-9a-f]{3,8}\b/iu);
    expect(layer).not.toMatch(/\bdark:/u);
    expect(layer).not.toContain('!important');
    expect(layer).not.toMatch(/\.file-preview|\.office-viewer|react-file-preview/u);
});

test('places the shared utilities in the components layer after HeroUI', () => {
    const herouiImport = css.indexOf("@import '@heroui/styles'");
    const layer = css.indexOf('@layer components {');

    expect(herouiImport).toBeGreaterThan(-1);
    expect(layer).toBeGreaterThan(herouiImport);

    for (const token of [
        "[data-hovered='true']",
        "[data-focus-visible='true']",
        "[data-disabled='true']",
        "[aria-disabled='true']",
        "[data-invalid='true']",
        "[data-focus-within='true']",
    ]) {
        expect(customLayer(), token).toContain(token);
    }
});

test('keeps shared selectors more specific than competing HeroUI state rules', () => {
    const groupedHover = '.pdrive-field.pdrive-field.pdrive-field.pdrive-field :is(input, textarea, select):hover';
    const groupedBase = '.pdrive-field.pdrive-field.pdrive-field :is(input, textarea, select)';
    const standaloneHover = ".pdrive-input.pdrive-input.pdrive-input.pdrive-input:is(:hover, [data-hovered='true'])";
    const invalidClassFocus = '.pdrive-input.pdrive-input.pdrive-input--invalid:focus';
    const invalidDataFocus =
        ".pdrive-input.pdrive-input.pdrive-input:is([data-invalid='true'], [aria-invalid='true']):focus";

    const hoverCompetitors = [
        '.input:hover:not(:focus):not(:focus-visible)',
        '.input--secondary:hover:not(:focus):not(:focus-visible)',
    ];
    const invalidCompetitors = ['.input[data-invalid="true"]:focus', '.input--secondary[data-invalid="true"]:focus'];

    for (const competitor of hoverCompetitors) {
        expect(compareSpecificity(specificity(groupedHover), specificity(competitor)), competitor).toBeGreaterThan(0);
        expect(compareSpecificity(specificity(standaloneHover), specificity(competitor)), competitor).toBeGreaterThan(
            0,
        );
    }
    for (const competitor of invalidCompetitors) {
        expect(compareSpecificity(specificity(groupedBase), specificity(competitor)), competitor).toBeGreaterThan(0);
        expect(compareSpecificity(specificity(invalidClassFocus), specificity(competitor)), competitor).toBeGreaterThan(
            0,
        );
        expect(compareSpecificity(specificity(invalidDataFocus), specificity(competitor)), competitor).toBeGreaterThan(
            0,
        );
    }
});

test('compiles the shared rules into the components layer after HeroUI', async () => {
    const compiler = await compile(css, { base: root, onDependency() {} });
    const output = compiler.build([]);

    expect(output).toContain('@layer theme, base, components, utilities;');

    const heroButton = output.indexOf('.button {');
    const heroInput = output.indexOf('.input {');
    const sharedButton = output.indexOf('.pdrive-button {');
    const sharedInput = output.indexOf('.pdrive-input {');

    expect(heroButton).toBeGreaterThan(-1);
    expect(heroInput).toBeGreaterThan(-1);
    expect(sharedButton).toBeGreaterThan(heroButton);
    expect(sharedInput).toBeGreaterThan(heroInput);
    expect(output.indexOf('.pdrive-')).toBeGreaterThan(heroInput);

    expect(output).toContain('.pdrive-field.pdrive-field.pdrive-field :is(input, textarea, select)');
    expect(output).toContain('.pdrive-field.pdrive-field.pdrive-field.pdrive-field :is(input, textarea, select):hover');
    expect(output).toContain(".pdrive-input.pdrive-input.pdrive-input.pdrive-input:is(:hover, [data-hovered='true'])");
    expect(output).toContain(".pdrive-field[aria-invalid='true']:focus-within");
    expect(output).toContain('.pdrive-input.pdrive-input.pdrive-input--invalid:focus');
}, 30000);
