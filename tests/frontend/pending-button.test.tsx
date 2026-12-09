import { renderToStaticMarkup } from 'react-dom/server';
import { expect, test } from 'vitest';
import { PendingButton } from '../../resources/js/components/PendingButton';

function render(isPending: boolean) {
    return renderToStaticMarkup(
        <PendingButton type="submit" isPending={isPending} aria-label="Save changes">
            Save changes
        </PendingButton>,
    );
}

test('renders a decorative spinner only while pending', () => {
    const pending = render(true);
    expect(pending).toContain('data-pending="true"');
    expect(pending).toMatch(/<span(?=[^>]*aria-hidden="true")(?=[^>]*animate-spin)[^>]*>/);

    const idle = render(false);
    expect(idle).not.toContain('data-pending="true"');
    expect(idle).not.toContain('animate-spin');
});

test('keeps the button label, accessible name and pending semantics', () => {
    const pending = render(true);
    expect(pending).toContain('Save changes');
    expect(pending).toContain('aria-label="Save changes"');
    expect(pending).toContain('aria-disabled="true"');
});

test('keeps submit behavior when not pending', () => {
    expect(render(false)).toContain('type="submit"');
});
