import { Button, type ButtonProps } from '@heroui/react';
import type { ReactNode } from 'react';

type PendingButtonProps = Omit<ButtonProps, 'children' | 'isPending'> & {
    isPending?: boolean;
    children: ReactNode;
};

export function PendingButton({ isPending = false, children, ...props }: PendingButtonProps) {
    return (
        <Button {...props} isPending={isPending}>
            {isPending && (
                <span
                    aria-hidden="true"
                    className="size-3.5 shrink-0 animate-spin rounded-full border-2 border-current border-t-transparent motion-reduce:animate-none"
                />
            )}
            {children}
        </Button>
    );
}
