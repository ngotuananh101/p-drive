import { Button, Dropdown, FieldError, Form, Input, Label, Modal, TextField, toast } from '@heroui/react';
import { useState, type FormEvent } from 'react';
import { useTranslation } from 'react-i18next';
import { PendingButton } from './PendingButton';
import { WorkspaceIcon } from './workspace';

interface Props {
    name: string;
    theme: 'light' | 'dark';
    onLogout: () => void;
    loggingOut: boolean;
}

export function AccountMenu({ name, theme, onLogout, loggingOut }: Props) {
    const { t, i18n } = useTranslation();
    const [savedName, setSavedName] = useState(name);
    const [draft, setDraft] = useState(name);
    const [editing, setEditing] = useState(false);
    const [saving, setSaving] = useState(false);
    const [invalid, setInvalid] = useState(false);
    const initials = savedName
        .trim()
        .split(/\s+/u)
        .slice(0, 2)
        .map((word) => Array.from(word)[0])
        .join('')
        .toUpperCase();

    function edit() {
        setDraft(savedName);
        setInvalid(false);
        setEditing(true);
    }

    async function save(event: FormEvent<HTMLFormElement>) {
        event.preventDefault();
        if (saving) return;
        const displayName = draft.trim();
        if (!displayName || Array.from(displayName).length > 100) {
            setInvalid(true);
            return;
        }
        setSaving(true);
        try {
            const token = document.cookie.split('; ').find((cookie) => cookie.startsWith('XSRF-TOKEN='));
            if (!token) throw new Error('Missing CSRF token');
            const response = await fetch('/auth/settings/profile', {
                method: 'PATCH',
                credentials: 'same-origin',
                headers: {
                    Accept: 'application/json',
                    'Content-Type': 'application/json',
                    'X-XSRF-TOKEN': decodeURIComponent(token.slice('XSRF-TOKEN='.length)),
                },
                body: JSON.stringify({ name: displayName }),
            });
            if (response.status === 422) {
                setInvalid(true);
                return;
            }
            if (!response.ok) throw new Error('Profile update failed');
            const profile = (await response.json()) as { name: string };
            setSavedName(profile.name);
            setEditing(false);
            toast.success(i18n.t('profile.saved'));
        } catch {
            toast.danger(i18n.t('profile.failed'));
        } finally {
            setSaving(false);
        }
    }

    return (
        <>
            <Dropdown>
                <Dropdown.Trigger
                    aria-label={`${t('profile.menu')} — ${savedName}`}
                    className="grid size-[34px] shrink-0 cursor-pointer place-items-center rounded-full bg-auth-accent-soft text-[11px] font-bold text-auth-accent hover:ring-2 hover:ring-auth-accent/30 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-auth-focus"
                >
                    <span aria-hidden="true">{initials}</span>
                </Dropdown.Trigger>
                <Dropdown.Popover
                    placement="bottom end"
                    data-theme={theme}
                    data-auth-theme={theme}
                    className="w-56 rounded-workspace-panel border border-auth-divider bg-auth-surface text-auth-text"
                >
                    <p
                        className="truncate border-b border-auth-divider px-3 py-2 text-sm font-semibold"
                        title={savedName}
                    >
                        {savedName}
                    </p>
                    <Dropdown.Menu aria-label={t('profile.menu')}>
                        <Dropdown.Item id="profile" onAction={edit} className="rounded-workspace-inset">
                            <WorkspaceIcon name="settings" /> {t('profile.edit')}
                        </Dropdown.Item>
                        <Dropdown.Item
                            id="logout"
                            variant="danger"
                            isDisabled={loggingOut}
                            onAction={onLogout}
                            className="rounded-workspace-inset"
                        >
                            <WorkspaceIcon name="logout" /> {t('workspace.logout')}
                        </Dropdown.Item>
                    </Dropdown.Menu>
                </Dropdown.Popover>
            </Dropdown>
            <Modal
                isOpen={editing}
                onOpenChange={(open) => {
                    if (!saving) setEditing(open);
                }}
            >
                <Modal.Backdrop isDismissable={!saving} isKeyboardDismissDisabled={saving}>
                    <Modal.Container size="sm" placement="center">
                        <Modal.Dialog
                            data-theme={theme}
                            data-auth-theme={theme}
                            className="bg-auth-surface text-auth-text"
                        >
                            <Modal.Header>
                                <Modal.Heading>{t('profile.edit')}</Modal.Heading>
                            </Modal.Header>
                            <Form onSubmit={save} className="flex w-full flex-col">
                                <Modal.Body className="w-full">
                                    <p className="text-sm text-auth-muted">{t('profile.hint')}</p>
                                    <TextField
                                        isInvalid={invalid}
                                        isReadOnly={saving}
                                        value={draft}
                                        onChange={(value) => {
                                            setDraft(value);
                                            setInvalid(false);
                                        }}
                                    >
                                        <Label>{t('profile.name')}</Label>
                                        <Input className="pdrive-input" autoComplete="name" />
                                        <FieldError className="text-sm text-auth-accent">
                                            {t('profile.invalidName')}
                                        </FieldError>
                                    </TextField>
                                </Modal.Body>
                                <Modal.Footer className="w-full">
                                    <Button
                                        type="button"
                                        variant="secondary"
                                        isDisabled={saving}
                                        onPress={() => setEditing(false)}
                                        className="pdrive-button pdrive-button--secondary"
                                    >
                                        {t('profile.cancel')}
                                    </Button>
                                    <PendingButton
                                        type="submit"
                                        isPending={saving}
                                        className="pdrive-button pdrive-button--primary"
                                    >
                                        {t('profile.save')}
                                    </PendingButton>
                                </Modal.Footer>
                            </Form>
                        </Modal.Dialog>
                    </Modal.Container>
                </Modal.Backdrop>
            </Modal>
        </>
    );
}
