import { Button } from '@heroui/react';

interface Props {
    language: 'vi' | 'en';
    label: string;
    onPress: () => void;
    className?: string;
}

export function LanguageToggle({ language, label, onPress, className }: Props) {
    return (
        <Button type="button" variant="ghost" className={className} onPress={onPress} aria-label={label}>
            <svg
                className="m-0 size-[18px]"
                viewBox="0 0 24 24"
                fill="none"
                stroke="currentColor"
                strokeWidth="1.7"
                aria-hidden="true"
            >
                <circle cx="12" cy="12" r="9" />
                <ellipse cx="12" cy="12" rx="4" ry="9" />
                <path d="M3 12h18" />
            </svg>
            {language.toUpperCase()}
        </Button>
    );
}
