import { describe, it, expect, afterEach, vi } from 'vitest';
import { mount, unmount, flushSync } from 'svelte';
import SessionsSection from '../lib/components/settings/SessionsSection.svelte';
import { apiClient, type SessionsResponse } from '../lib/api';
import { setLocale } from '../lib/i18n';

/**
 * Active sessions section on the security page: normal accounts see device, IP and location with
 * revoke controls for other sessions; test accounts get the read-only notice, masked IPs, country
 * locations and no revoke controls at all.
 */
describe('active sessions section', () => {
  let instance: ReturnType<typeof mount> | null = null;
  let target: HTMLElement;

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

  async function setup(data: SessionsResponse): Promise<void> {
    setLocale('zh-CN');
    vi.spyOn(apiClient, 'getSessions').mockResolvedValue(data);
    target = document.createElement('div');
    document.body.appendChild(target);
    instance = mount(SessionsSection, { target });
    await flush();
  }

  function row(overrides: Partial<SessionsResponse['sessions'][number]>) {
    return {
      id: 'handle',
      current: false,
      device: 'Firefox · Windows',
      ip: '198.51.100.20',
      location: '美国 · 加利福尼亚 · 洛杉矶',
      created_at: '2026-12-19T01:00:00Z',
      last_seen_at: '2026-12-19T02:00:00Z',
      expires_at: '2027-01-18T01:00:00Z',
      revocable: true,
      ...overrides,
    };
  }

  it('renders device, IP, location and revoke controls for a normal account', async () => {
    await setup({
      test_account: false,
      sessions: [
        row({
          id: 'h1', current: true, device: 'Chrome · macOS', ip: '203.0.113.10',
          location: '中国 · 广东 · 深圳', revocable: false,
        }),
        row({ id: 'h2' }),
      ],
    });

    expect(target.querySelector('[data-testid="settings-sessions"]')).not.toBeNull();
    expect(target.querySelector('[data-testid="session-current-h1"]')?.textContent).toContain('当前会话');
    expect(target.textContent).toContain('Chrome · macOS');
    expect(target.textContent).toContain('203.0.113.10');
    expect(target.textContent).toContain('中国 · 广东 · 深圳');
    expect(target.textContent).toContain('Firefox · Windows');
    expect(target.querySelector('[data-testid="session-revoke-h1"]')).toBeNull();
    expect(target.querySelector('[data-testid="session-revoke-h2"]')).not.toBeNull();
    expect(target.querySelector('[data-testid="sessions-revoke-others"]')).not.toBeNull();
    expect(target.querySelector('[data-testid="sessions-test-account"]')).toBeNull();
  });

  it('renders a test account read-only with masked IP and country-only location', async () => {
    await setup({
      test_account: true,
      sessions: [
        row({
          id: 'h1', current: true, device: 'Chrome · macOS', ip: '203.0.113.*',
          location: '中国', revocable: false,
        }),
        row({ id: 'h2', device: 'Firefox · Windows', ip: '198.51.100.*', location: '美国', revocable: false }),
      ],
    });

    expect(target.querySelector('[data-testid="sessions-test-account"]')?.textContent).toContain('测试账号');
    expect(target.textContent).toContain('203.0.113.*');
    expect(target.textContent).toContain('中国');
    expect(target.textContent).not.toContain('203.0.113.10');
    expect(target.textContent).not.toContain('深圳');
    expect(target.querySelector('[data-testid="session-revoke-h2"]')).toBeNull();
    expect(target.querySelector('[data-testid="sessions-revoke-others"]')).toBeNull();
  });
});
