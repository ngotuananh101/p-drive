import { Button } from '@heroui/react';

interface Props {
    dark: boolean;
    label: string;
    onPress: () => void;
    className?: string;
}

export function ThemeToggle({ dark, label, onPress, className }: Props) {
    return (
        <Button type="button" variant="ghost" isIconOnly onPress={onPress} aria-label={label} className={className}>
            <svg
                className="m-0 size-[18px]"
                viewBox="0 0 24 24"
                fill="none"
                stroke="currentColor"
                strokeWidth="1.7"
                strokeLinecap="round"
                strokeLinejoin="round"
                aria-hidden="true"
            >
                {dark ? (
                    <>
                        <circle cx="12" cy="12" r="4" />
                        <path d="M12 2v2m0 16v2M2 12h2m16 0h2M4.9 4.9l1.4 1.4m11.4 11.4 1.4 1.4m0-14.2-1.4 1.4M6.3 17.7l-1.4 1.4" />
                    </>
                ) : (
                    <path d="M20.9 13.4A9 9 0 0 1 10.6 3.1 9 9 0 1 0 20.9 13.4Z" />
                )}
            </svg>
        </Button>
    );
}
