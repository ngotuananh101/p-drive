import type { ReactNode } from 'react';
import amazonS3Icon from '../../images/providers/amazon-s3.svg';
import dropboxIcon from '../../images/providers/dropbox.svg';
import googleDriveIcon from '../../images/providers/google-drive.svg';
import oneDriveIcon from '../../images/providers/onedrive.svg';

export type CloudProvider = 'google' | 'onedrive' | 'dropbox' | 's3';

export type CloudConnection = {
    id: number;
    provider: CloudProvider;
    display_name: string;
    status: string;
};

export const providerColors = {
    google: { icon: 'bg-cloud-google-soft text-cloud-google' },
    onedrive: { icon: 'bg-cloud-onedrive-soft text-cloud-onedrive' },
    dropbox: { icon: 'bg-cloud-dropbox-soft text-cloud-dropbox' },
    s3: { icon: 'bg-cloud-s3-soft text-cloud-s3' },
} satisfies Record<CloudProvider, { icon: string }>;
export const providerNames = {
    google: 'Google Drive',
    onedrive: 'OneDrive',
    dropbox: 'Dropbox',
    s3: 'Amazon S3',
} as const;

const providerIcons: Record<CloudProvider, string> = {
    google: googleDriveIcon,
    onedrive: oneDriveIcon,
    dropbox: dropboxIcon,
    s3: amazonS3Icon,
};

export function ProviderIcon({
    provider,
    size = 'md',
}: {
    provider: CloudProvider;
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
    home: <path d="m3 10 9-7 9 7v10a1 1 0 0 1-1 1h-5v-7H9v7H4a1 1 0 0 1-1-1Z" />,
    refresh: <path d="M20 7v5h-5M4 17v-5h5m-4-2a7 7 0 0 1 12-4l3 4m-16 4 3 4a7 7 0 0 0 12-4" />,
    folderPlus: <path d="M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v9a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2Zm9 3v7m-3-3.5h6" />,
    search: <path d="m16 16 4 4m-3-8a5 5 0 1 1-10 0 5 5 0 0 1 10 0Z" />,
    list: <path d="M8 6h12M8 12h12M8 18h12M4 6h.01M4 12h.01M4 18h.01" />,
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
    back: <path d="m12 19-7-7 7-7M5 12h14" />,
    forward: <path d="m12 5 7 7-7 7M5 12h14" />,
    check: <path d="m5 12 4 4L19 6" />,
    success: (
        <>
            <circle cx="12" cy="12" r="9" />
            <path d="m8 12 3 3 5-5" />
        </>
    ),
    info: (
        <>
            <circle cx="12" cy="12" r="9" />
            <path d="M12 11v5m0-8h.01" />
        </>
    ),
    shield: <path d="M12 22s7-3.5 7-10V6l-7-3-7 3v6c0 6.5 7 10 7 10Zm-3-10 2 2 4-4" />,
    eye: (
        <>
            <path d="M2 12s3.6-6 10-6 10 6 10 6-3.6 6-10 6-10-6-10-6Z" />
            <circle cx="12" cy="12" r="2.5" />
        </>
    ),
    eyeOff: (
        <>
            <path d="M3 3l18 18M10.6 6.1 12 6c6.4 0 10 6 10 6a15 15 0 0 1-3.6 3.7M6.2 7.8A15 15 0 0 0 2 12s3.6 6 10 6a11 11 0 0 0 4-.7" />
            <path d="M10.2 10.2a2.5 2.5 0 0 0 3.6 3.6" />
        </>
    ),
    file: <path d="M13 3H6a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V10Zm0 0v7h7M8 14h8m-8 3h6" />,
    pdf: (
        <>
            <path d="M13 3H6a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V10Zm0 0v7h7" />
            <path d="M9 17v-4h2a2 2 0 0 1 0 4H9" />
        </>
    ),
    word: (
        <>
            <path d="M13 3H6a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V10Zm0 0v7h7" />
            <path d="m8.5 13 1.25 4 1.25-3 1.25 3 1.25-4" />
        </>
    ),
    excel: (
        <>
            <path d="M13 3H6a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V10Zm0 0v7h7" />
            <path d="M8 12h8v7H8Zm8 2.3H8m8 2.4H8M10.7 12v7m2.6 0v-7" />
        </>
    ),
    powerpoint: (
        <>
            <path d="M13 3H6a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V10Zm0 0v7h7" />
            <path d="M9 17v-3m3 3v-5m3 5v-2" />
        </>
    ),
    video: (
        <>
            <rect x="3" y="5" width="18" height="14" rx="2" />
            <path d="m10 9.5 5 2.5-5 2.5Z" />
        </>
    ),
    audio: (
        <>
            <path d="M10 19V8l7-4v9m-7-3h7" />
            <circle cx="7.5" cy="19" r="2.5" />
        </>
    ),
    code: <path d="m9 7-5 5 5 5m6-10 5 5-5 5" />,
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
    trash: (
        <>
            <path d="M3 6h18M8 6V4a1 1 0 0 1 1-1h6a1 1 0 0 1 1 1v2M19 6l-1 14a2 2 0 0 1-2 2H8a2 2 0 0 1-2-2L5 6" />
            <path d="M10 11v6M14 11v6" />
        </>
    ),
    more: (
        <>
            <circle cx="5" cy="12" r="1" />
            <circle cx="12" cy="12" r="1" />
            <circle cx="19" cy="12" r="1" />
        </>
    ),
    moreVertical: (
        <>
            <circle cx="12" cy="5" r="1" />
            <circle cx="12" cy="12" r="1" />
            <circle cx="12" cy="19" r="1" />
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
