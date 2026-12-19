import { describe, it, expect, afterEach, vi } from 'vitest';
import { mount, unmount, flushSync } from 'svelte';
import AdminUsersView from '../lib/views/admin/AdminUsersView.svelte';
import EmailSettingsView from '../lib/views/EmailSettingsView.svelte';
import { apiClient, type AdminUsersResponse, type AdminUser } from '../lib/api';
import { setLocale } from '../lib/i18n';

vi.mock('../lib/components/ui/toast', () => ({ toast: { success: vi.fn(), warning: vi.fn(), error: vi.fn() } }));

let instance: ReturnType<typeof mount> | null = null;

afterEach(() => {
  if (instance) unmount(instance);
  instance = null;
  document.body.innerHTML = '';
  vi.restoreAllMocks();
});

async function flush(): Promise<void> {
  for (let i = 0; i < 20; i++) await Promise.resolve();
  flushSync();
}

async function mountEmail(testAccount: boolean): Promise<void> {
  setLocale('zh-CN');
  vi.spyOn(apiClient, 'getEmailSettings').mockResolvedValue({
    email: 'tester@example.com', email_verified: false, mail_ready: true, test_account: testAccount,
  });
  vi.spyOn(apiClient, 'getNotificationPrefs').mockResolvedValue({
    groups: [], reminder_hour: null, default_reminder_hour: 19,
  } as never);
  const target = document.createElement('div');
  document.body.appendChild(target);
  instance = mount(EmailSettingsView, { target });
  await flush();
}

function user(id: string, username: string, role: string, testAccount: boolean): AdminUser {
  return {
    id, username, email: `${username}@example.com`, display_name: username, role, status: 'active',
    decks: 0, cards: 0, reviews: 0, is_self: false, media_quota_bytes: null, media_used_bytes: 0,
    test_account: testAccount,
  };
}

async function openAdminMenu(users: AdminUser[], id: string): Promise<void> {
  setLocale('zh-CN');
  const data: AdminUsersResponse = {
    users, page: 1, pages: 1, total: users.length, query: '', default_media_quota_bytes: 0,
  };
  const target = document.createElement('div');
  document.body.appendChild(target);
  instance = mount(AdminUsersView, { target, props: { initialLoading: false, initialData: data } });
  await flush();
  const trigger = document.body.querySelector(`[data-testid="admin-users-menu-${id}"]`) as HTMLElement;
  trigger.dispatchEvent(new PointerEvent('pointerdown', { bubbles: true, cancelable: true, button: 0, pointerType: 'mouse' }));
  await flush();
}

describe('test-account views', () => {
  it('hides the email change form and verification resend for a test account', async () => {
    await mountEmail(true);
    expect(document.querySelector('[data-testid="email-test-account"]')?.textContent).toContain('测试账号不接收账户安全邮件');
    expect(document.querySelector('#email-new')).toBeNull();
    expect(document.querySelector('[data-testid="email-change-test-account"]')).toBeNull();
  });

  it('keeps the email change form for a normal account', async () => {
    await mountEmail(false);
    expect(document.querySelector('#email-new')).not.toBeNull();
    expect(document.querySelector('[data-testid="email-test-account"]')).toBeNull();
  });

  it('offers neither promotion of a test account nor marking an administrator', async () => {
    await openAdminMenu([user('u1', 'boss', 'admin', false), user('u2', 'tester', 'user', true)], 'u2');
    expect(document.body.querySelector('[data-testid="admin-users-role-u2"]')).toBeNull();
    expect(document.body.querySelector('[data-testid="admin-users-test-account-u2"]')).not.toBeNull();

    unmount(instance!);
    instance = null;
    document.body.innerHTML = '';
    await openAdminMenu([user('u1', 'boss', 'admin', false), user('u2', 'tester', 'user', true)], 'u1');
    expect(document.body.querySelector('[data-testid="admin-users-role-u1"]')).not.toBeNull();
    expect(document.body.querySelector('[data-testid="admin-users-test-account-u1"]')).toBeNull();
  });
});
