import type { ReactNode } from 'react';
import amazonS3Icon from '../../images/providers/amazon-s3.svg';
import dropboxIcon from '../../images/providers/dropbox.svg';
import googleDriveIcon from '../../images/providers/google-drive.svg';
import oneDriveIcon from '../../images/providers/onedrive.svg';

export type SampleCloud = {
    id: string;
    provider: 'google' | 'onedrive' | 'dropbox' | 's3';
    account: string;
    used: number;
    capacity: number;
};

type Provider = SampleCloud['provider'];

export const providerColors = {
    google: { icon: 'bg-cloud-google-soft text-cloud-google', progress: 'bg-cloud-google' },
    onedrive: { icon: 'bg-cloud-onedrive-soft text-cloud-onedrive', progress: 'bg-cloud-onedrive' },
    dropbox: { icon: 'bg-cloud-dropbox-soft text-cloud-dropbox', progress: 'bg-cloud-dropbox' },
    s3: { icon: 'bg-cloud-s3-soft text-cloud-s3', progress: 'bg-cloud-s3' },
} satisfies Record<Provider, { icon: string; progress: string }>;
export const providerNames = {
    google: 'Google Drive',
    onedrive: 'OneDrive',
    dropbox: 'Dropbox',
    s3: 'Amazon S3',
} as const;

const providerIcons: Partial<Record<Provider, string>> = {
    google: googleDriveIcon,
    onedrive: oneDriveIcon,
    dropbox: dropboxIcon,
    s3: amazonS3Icon,
};

export function ProviderIcon({
    provider,
    size = 'md',
}: {
    provider: Provider;
    size?: 'xs' | 'sm' | 'md' | 'lg' | number;
}) {
    const sizes = {
        xs: 'size-5 rounded-full text-[8px]',
        sm: 'size-8 rounded-lg text-xs',
        md: 'size-9 rounded-lg text-sm',
        lg: 'size-10 rounded-xl text-base',
    };
    const icon = providerIcons[provider];
    return (
        <span
            aria-hidden="true"
            className={`grid shrink-0 place-items-center font-bold ${typeof size === 'number' ? 'rounded-lg text-xs' : sizes[size]} ${icon ? '' : providerColors[provider].icon}`}
            style={typeof size === 'number' ? { width: size, height: size } : undefined}
        >
            {icon ? (
                <img src={icon} alt="" className="size-2/3 object-contain" />
            ) : provider === 's3' ? (
                'S3'
            ) : provider === 'dropbox' ? (
                '◆'
            ) : (
                <WorkspaceIcon name="cloud" className="size-1/2" />
            )}
        </span>
    );
}

const icons = {
    grid: (
        <>
            <rect x="3" y="3" width="7" height="7" rx="1" />
            <rect x="14" y="3" width="7" height="7" rx="1" />
            <rect x="3" y="14" width="7" height="7" rx="1" />
            <rect x="14" y="14" width="7" height="7" rx="1" />
        </>
    ),
    folder: <path d="M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v9a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2Z" />,
    cloud: <path d="M7 19a5 5 0 1 1 .9-9.9 6 6 0 0 1 11.3 1.9A4 4 0 0 1 18 19Z" />,
    drive: (
        <>
            <rect x="3" y="12" width="18" height="8" rx="2" />
            <path d="m3 14 3.2-7.1A1.5 1.5 0 0 1 7.6 6h8.8a1.5 1.5 0 0 1 1.4.9L21 14M7 16h.01M10 16h.01" />
        </>
    ),
    settings: (
        <>
            <path d="m10 3-.7 2.3-2 .9L5 5.3 3.1 8.6l1.7 1.7v2.4l-1.7 1.7L5 17.7l2.3-.8 2 .9.7 2.3h4l.7-2.3 2-.9 2.3.8 1.9-3.3-1.7-1.7v-2.4l1.7-1.7L19 5.3l-2.3.9-2-.9L14 3Z" />
            <circle cx="12" cy="11.5" r="2.7" />
        </>
    ),
    logout: <path d="M10 4H5a1 1 0 0 0-1 1v14a1 1 0 0 0 1 1h5m5-12 4 4-4 4m4-4H9" />,
    chevron: <path d="m9 5 7 7-7 7" />,
    menu: <path d="M4 6h16M4 12h16M4 18h16" />,
    close: <path d="m6 6 12 12M18 6 6 18" />,
    plus: <path d="M12 5v14m-7-7h14" />,
    upload: <path d="M4 14v5a1 1 0 0 0 1 1h14a1 1 0 0 0 1-1v-5m-8 2V4m-5 5 5-5 5 5" />,
    arrow: <path d="M7 17 17 7M7 7h10v10" />,
    file: <path d="M13 3H6a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V10Zm0 0v7h7M8 14h8m-8 3h6" />,
    image: (
        <>
            <rect x="3" y="3" width="18" height="18" rx="2" />
            <circle cx="8" cy="8" r="1.5" />
            <path d="m3 17 5-5 4 4 4-6 5 6" />
        </>
    ),
    archive: (
        <path d="M13 3H6a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V10Zm0 0v7h7M9 4v2m2 0v2m-2 0v2m2 0v2m-2 0v2m0 0h3v4H9Z" />
    ),
    more: (
        <>
            <circle cx="5" cy="12" r="1" />
            <circle cx="12" cy="12" r="1" />
            <circle cx="19" cy="12" r="1" />
        </>
    ),
} satisfies Record<string, ReactNode>;

export function WorkspaceIcon({ name, className = 'size-4' }: { name: keyof typeof icons; className?: string }) {
    return (
        <svg
            className={className}
            viewBox="0 0 24 24"
            fill="none"
            stroke="currentColor"
            strokeWidth="1.8"
            strokeLinecap="round"
            strokeLinejoin="round"
            aria-hidden="true"
        >
            {icons[name]}
        </svg>
    );
}
