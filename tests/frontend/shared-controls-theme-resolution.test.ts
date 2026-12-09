/// <reference types="node" />
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { compile } from '@tailwindcss/node';
import { expect, test } from 'vitest';

// The source-level contract in shared-controls-css.test.ts cannot see how a
// declaration resolves at runtime. This suite compiles app.css and resolves the
// emitted cascade the way a browser does: custom properties are substituted
// where they are declared, and the computed value is what inherits.
//
// That is why a :root alias such as --radius-auth: var(--auth-radius) cannot
// carry a themed token into [data-auth-theme]: --auth-radius only exists on the
// theme element, so the alias computes to the guaranteed-invalid value on :root,
// the control inherits that invalid value, and border-radius falls back to its 0
// initial value. Square controls are the visible result.

const source = readFileSync(new URL('../../resources/css/app.css', import.meta.url), 'utf8');
const root = fileURLToPath(new URL('../..', import.meta.url));

const INVALID = Symbol('invalid');
type Computed = string | typeof INVALID;
type Declaration = { name: string; value: string };

function matchingBrace(text: string, open: number) {
    let depth = 0;
    for (let index = open; index < text.length; index += 1) {
        if (text[index] === '{') depth += 1;
        else if (text[index] === '}') {
            depth -= 1;
            if (depth === 0) return index;
        }
    }
    throw new Error('unbalanced braces in compiled CSS');
}

function matchingParen(text: string, open: number) {
    let depth = 0;
    for (let index = open; index < text.length; index += 1) {
        if (text[index] === '(') depth += 1;
        else if (text[index] === ')') {
            depth -= 1;
            if (depth === 0) return index;
        }
    }
    throw new Error('unbalanced parentheses in compiled CSS');
}

function declarationsOf(body: string): Declaration[] {
    return body
        .split(';')
        .map((segment) => {
            const colon = segment.indexOf(':');
            if (colon === -1) return null;
            return {
                name: segment.slice(0, colon).trim(),
                value: segment
                    .slice(colon + 1)
                    .replace(/\s+/gu, ' ')
                    .trim(),
            };
        })
        .filter((declaration): declaration is Declaration => !!declaration?.name && !!declaration.value);
}

function splitSelectors(prelude: string) {
    const parts: string[] = [];
    let depth = 0;
    let start = 0;
    for (let index = 0; index < prelude.length; index += 1) {
        const character = prelude[index];
        if (character === '(' || character === '[') depth += 1;
        else if (character === ')' || character === ']') depth -= 1;
        else if (character === ',' && depth === 0) {
            parts.push(prelude.slice(start, index).trim());
            start = index + 1;
        }
    }
    parts.push(prelude.slice(start).trim());
    return parts.filter(Boolean);
}

/** Returns every emitted rule whose selector list contains the exact selector. */
function rulesFor(compiled: string, selector: string) {
    const rules: { selectors: string[]; declarations: Declaration[] }[] = [];
    let from = 0;

    for (;;) {
        const at = compiled.indexOf(selector, from);
        if (at === -1) return rules;
        from = at + selector.length;

        const cursor = compiled.indexOf('{', at);
        if (cursor === -1) return rules;
        const open = compiled.lastIndexOf('{', cursor);
        const preludeStart = Math.max(
            compiled.lastIndexOf('}', at),
            compiled.lastIndexOf('{', at),
            compiled.lastIndexOf(';', at),
        );
        const prelude = compiled.slice(preludeStart + 1, cursor).trim();
        const selectors = splitSelectors(prelude);
        if (!selectors.includes(selector)) continue;

        const close = matchingBrace(compiled, cursor);
        rules.push({ selectors, declarations: declarationsOf(compiled.slice(cursor + 1, close)) });
        from = close;
        void open;
    }
}

/** Shared control rules are single-level blocks with only .pdrive- selectors. */
function sharedRules(compiled: string) {
    return (compiled.match(/\.pdrive-[^{}]*\{[^{}]*\}/gu) ?? []).map((block) => {
        const open = block.indexOf('{');
        return {
            selectors: splitSelectors(block.slice(0, open).trim()),
            declarations: declarationsOf(block.slice(open + 1, block.lastIndexOf('}'))),
        };
    });
}

function substitute(value: string, lookup: (name: string) => Computed): Computed {
    let result = '';
    let index = 0;

    while (index < value.length) {
        const at = value.indexOf('var(', index);
        if (at === -1) {
            result += value.slice(index);
            break;
        }
        result += value.slice(index, at);

        const open = at + 3;
        const close = matchingParen(value, open);
        const args = value.slice(open + 1, close);
        const comma = args.indexOf(',');
        const name = (comma === -1 ? args : args.slice(0, comma)).trim();

        let resolved = lookup(name);
        if (resolved === INVALID && comma !== -1) {
            resolved = substitute(args.slice(comma + 1).trim(), lookup);
        }
        if (resolved === INVALID) return INVALID;

        result += resolved;
        index = close + 1;
    }

    return result;
}

/**
 * Computes custom properties for one element scope. Declarations written in this
 * scope resolve against this scope; anything else inherits the parent's computed
 * value, which may already be the guaranteed-invalid value.
 */
function computeScope(scope: Declaration[], parent: (name: string) => Computed = () => INVALID) {
    const own = new Map<string, string>();
    for (const declaration of scope) own.set(declaration.name, declaration.value);

    const computed = new Map<string, Computed>();
    const lookup = (name: string): Computed => {
        if (!own.has(name)) return parent(name);
        return computeOwn(name);
    };
    function computeOwn(name: string): Computed {
        const cached = computed.get(name);
        if (cached !== undefined) return cached;
        computed.set(name, INVALID);
        const result = substitute(own.get(name)!, lookup);
        computed.set(name, result);
        return result;
    }

    for (const name of own.keys()) computeOwn(name);
    return lookup;
}

function resolve(scope: (name: string) => Computed, value: string) {
    const result = substitute(value.replace(/\s+/gu, ' ').trim(), scope);
    return result === INVALID ? null : result;
}

let compiled = '';
let shared: { selectors: string[]; declarations: Declaration[] }[] = [];
let themeDeclarations: Declaration[] = [];
let darkDeclarations: Declaration[] = [];

test('compiles app.css once for the resolution checks', async () => {
    const compiler = await compile(source, { base: root, onDependency() {} });
    compiled = compiler.build(['rounded-auth', 'border-auth-border', 'border-auth-divider', 'bg-auth-surface']);

    shared = sharedRules(compiled);
    themeDeclarations = rulesFor(compiled, '[data-auth-theme]').flatMap((rule) => rule.declarations);
    darkDeclarations = rulesFor(compiled, "[data-auth-theme='dark']").flatMap((rule) => rule.declarations);

    expect(shared.length).toBeGreaterThan(0);
    expect(themeDeclarations.length).toBeGreaterThan(0);
    expect(darkDeclarations.length).toBeGreaterThan(0);
}, 30000);

function scopes() {
    // The layouts put data-auth-theme and data-theme on the same wrapper, so the
    // light and dark theme rules both apply to that element.
    const light = computeScope(themeDeclarations);
    const dark = computeScope([...themeDeclarations, ...darkDeclarations]);
    return { light, dark };
}

function sharedDeclarations(selector: string) {
    const rule = shared.find((candidate) => candidate.selectors.includes(selector));
    expect(rule, `expected a compiled rule for ${selector}`).toBeDefined();
    return new Map(rule!.declarations.map((declaration) => [declaration.name, declaration.value]));
}

test('only resolves the reference radius token inside the auth theme scope', () => {
    const { light, dark } = scopes();

    expect(resolve(light, 'var(--auth-radius)')).toBe('9px');
    expect(resolve(dark, 'var(--auth-radius)')).toBe('9px');

    // The alias is still defined in the source theme, because the rounded-auth
    // utility key must stay. It can never resolve for the control though, since
    // the referenced token does not exist on :root.
    expect(source).toContain('--radius-auth: var(--auth-radius)');
    expect(resolve(light, 'var(--radius-auth)')).toBeNull();
});

test('gives every shared control the reference rounded-auth corner', () => {
    const { light, dark } = scopes();
    const utility = /\.rounded-auth\s*\{([^}]*)\}/u.exec(compiled);
    const reference = utility ? declarationsOf(utility[1]).find((value) => value.name === 'border-radius') : undefined;

    expect(reference, 'expected the compiled rounded-auth utility').toBeDefined();
    expect(resolve(light, reference!.value)).toBe('9px');
    expect(resolve(dark, reference!.value)).toBe('9px');

    for (const selector of ['.pdrive-button', '.pdrive-field', '.pdrive-input']) {
        const declared = sharedDeclarations(selector).get('border-radius');
        expect(declared, `${selector} must declare border-radius`).toBeDefined();
        expect(resolve(light, declared!), `${selector} light radius`).toBe('9px');
        expect(resolve(dark, declared!), `${selector} dark radius`).toBe('9px');
    }
});

test('keeps the original subtle control border on the shared controls', () => {
    const { light, dark } = scopes();

    // Reference: standalone fields and outline buttons used border-auth-border
    // (#d9d9df light / #56505b dark); the grouped search field used
    // border-auth-divider (#eceaeb light / #423941 dark).
    const buttonBorder = sharedDeclarations('.pdrive-button--secondary').get('border-color');
    expect(resolve(light, buttonBorder!), 'secondary light border').toBe('#d9d9df');
    expect(resolve(dark, buttonBorder!), 'secondary dark border').toBe('#56505b');

    const inputBorder = sharedDeclarations('.pdrive-input').get('border');
    expect(resolve(light, inputBorder!), 'input light border').toBe('1px solid #d9d9df');
    expect(resolve(dark, inputBorder!), 'input dark border').toBe('1px solid #56505b');

    const fieldBorder = sharedDeclarations('.pdrive-field').get('border');
    expect(resolve(light, fieldBorder!), 'grouped field light border').toBe('1px solid #eceaeb');
    expect(resolve(dark, fieldBorder!), 'grouped field dark border').toBe('1px solid #423941');
});

test('resolves every theme token the shared controls reference', () => {
    const { light, dark } = scopes();

    // App tokens are declared on the theme element and must resolve there. HeroUI
    // base tokens (--danger, --disabled-opacity, ...) are inherited from :root and
    // only have to exist; they are not part of the theme alias chain.
    const declaredTokens = new Set(
        (compiled.match(/--[a-z0-9-]+\s*:/gu) ?? []).map((match) => match.slice(0, match.indexOf(':')).trim()),
    );
    const themed = new Set(themeDeclarations.map((declaration) => declaration.name));

    for (const rule of shared) {
        const selector = rule.selectors[0];
        for (const declaration of rule.declarations) {
            const referenced = [...declaration.value.matchAll(/var\((--[a-z0-9-]+)/gu)]
                .map((match) => match[1])
                .filter((token) => token !== declaration.name);

            for (const token of referenced) {
                expect(declaredTokens.has(token), `${selector} references undeclared ${token}`).toBe(true);
            }

            if (!declaration.name.startsWith('--') && !declaration.value.includes('var(')) continue;
            if (!referenced.every((token) => themed.has(token))) continue;
            expect(resolve(light, declaration.value), `${selector} { ${declaration.name} } light`).not.toBeNull();
            expect(resolve(dark, declaration.value), `${selector} { ${declaration.name} } dark`).not.toBeNull();
        }
    }
});

test('does not reference the :root-only radius alias', () => {
    const values = shared.flatMap((rule) => rule.declarations.map((declaration) => declaration.value)).join('\n');

    expect(values).not.toMatch(/var\(--radius-auth\)/u);
    expect(values).toMatch(/var\(--auth-radius\)/u);
});

test('keeps the semantic state tokens resolving too', () => {
    const { light } = scopes();

    expect(resolve(light, sharedDeclarations('.pdrive-button--primary').get('background-color')!)).toBe('#cc0714');
    expect(resolve(light, sharedDeclarations('.pdrive-button--primary').get('color')!)).toBe('#fff');
    expect(resolve(light, sharedDeclarations('.pdrive-button--ghost').get('color')!)).toBe('#636773');
    expect(resolve(light, sharedDeclarations('.pdrive-button--secondary').get('background-color')!)).toBe('#fff');
    expect(resolve(light, sharedDeclarations('.pdrive-input').get('--input-bg-hover')!)).toBe('#fdfdfd');
    expect(resolve(light, '2px solid var(--auth-focus)')).toBe('2px solid #c50715');
    expect(sharedDeclarations('.pdrive-field').has('outline-color')).toBe(false);
    // Semantic HeroUI tokens are inherited from :root, so they only have to exist.
    for (const token of ['--danger', '--danger-foreground', '--danger-hover', '--disabled-opacity']) {
        expect(compiled, token).toContain(`${token}:`);
    }
});
