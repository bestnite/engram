<script lang="ts">
  import { onMount } from 'svelte';
  import { t, localeStore } from '../../i18n';
  import { timeZoneStore } from '../../auth';
  import { formatDateTime } from '../../format';
  import { apiClient } from '../../api';
  import type { SessionsResponse, SessionInfo } from '../../api';
  import SettingsSection from '../ui/SettingsSection.svelte';
  import Button from '../ui/Button.svelte';
  import Badge from '../ui/Badge.svelte';
  import Skeleton from '../ui/Skeleton.svelte';
  import { toast } from '../ui/toast';
  import { askConfirm } from '../ui/confirm';
  import { LogOut, Monitor, RefreshCw } from '@lucide/svelte';

  /**
   * Active browser sessions on the security page: current session first, then the other devices
   * with their last-active time, IP and location. Test accounts arrive read-only with masked IPs.
   */
  let data = $state<SessionsResponse | null>(null);
  let loading = $state(true);
  let loadError = $state<Error | null>(null);
  let revokingId = $state<string | null>(null);
  let revokingOthers = $state(false);

  const hasOther = $derived((data?.sessions ?? []).some((s) => !s.current));

  async function load(): Promise<void> {
    loading = true;
    loadError = null;
    try {
      data = await apiClient.getSessions();
    } catch (err) {
      loadError = err instanceof Error ? err : new Error(String(err));
    } finally {
      loading = false;
    }
  }

  async function revoke(session: SessionInfo): Promise<void> {
    const confirmed = await askConfirm({
      title: $t('settings.sessions.confirm_revoke_title'),
      description: $t('settings.sessions.confirm_revoke_desc'),
      confirmLabel: $t('settings.sessions.revoke'),
      destructive: true,
    });
    if (!confirmed) return;
    revokingId = session.id;
    try {
      await apiClient.revokeSession(session.id);
      toast.success($t('settings.sessions.revoked'));
      await load();
    } catch {
      toast.error($t('settings.sessions.action_failed'));
    } finally {
      revokingId = null;
    }
  }

  async function revokeOthers(): Promise<void> {
    const confirmed = await askConfirm({
      title: $t('settings.sessions.confirm_revoke_others_title'),
      description: $t('settings.sessions.confirm_revoke_others_desc'),
      confirmLabel: $t('settings.sessions.revoke_others'),
      destructive: true,
    });
    if (!confirmed) return;
    revokingOthers = true;
    try {
      await apiClient.revokeOtherSessions();
      toast.success($t('settings.sessions.revoked_others'));
      await load();
    } catch {
      toast.error($t('settings.sessions.action_failed'));
    } finally {
      revokingOthers = false;
    }
  }

  onMount(() => {
    void load();
  });
</script>

<SettingsSection
  title={$t('settings.sessions.heading')}
  description={$t('settings.sessions.intro')}
  testId="settings-sessions"
>
  {#if loading}
    <Skeleton testId="sessions-loading" label={$t('common.loading')} lines={2} />
  {:else if loadError}
    <div data-testid="sessions-failed">
      <p role="alert" class="text-sm text-warning">{$t('settings.sessions.load_failed')}</p>
      <Button type="button" testId="sessions-retry" variant="outline" size="sm" class="mt-3" onclick={() => load()}>
        <RefreshCw class="size-4" aria-hidden="true" />
        <span>{$t('common.retry')}</span>
      </Button>
    </div>
  {:else if data}
    {#if data.test_account}
      <p data-testid="sessions-test-account" class="mb-3 text-[13px] text-muted-foreground">{$t('settings.sessions.test_account_note')}</p>
    {/if}
    {#if data.sessions.length === 0}
      <p data-testid="sessions-empty" class="text-sm text-muted-foreground">{$t('settings.sessions.empty')}</p>
    {:else}
      <ul class="divide-y divide-border">
        {#each data.sessions as session (session.id)}
          <li class="flex flex-col gap-3 py-3 first:pt-0 sm:flex-row sm:items-start sm:justify-between" data-testid="session-row-{session.id}">
            <div class="min-w-0 space-y-1.5">
              <div class="flex flex-wrap items-center gap-2">
                <Monitor class="size-4 shrink-0 text-muted-foreground" aria-hidden="true" />
                <span class="text-sm font-medium text-foreground">{session.device || $t('settings.sessions.unknown_device')}</span>
                {#if session.current}
                  <Badge variant="success" testId="session-current-{session.id}">{$t('settings.sessions.current')}</Badge>
                {/if}
              </div>
              {#if session.ip || session.location}
                <p class="flex flex-wrap items-center gap-x-2 gap-y-1 pl-6 text-[13px] text-muted-foreground">
                  {#if session.ip}<span class="break-all font-mono">{session.ip}</span>{/if}
                  {#if session.location}<span class="break-words">{session.location}</span>{/if}
                </p>
              {/if}
              <p class="pl-6 text-xs text-muted-foreground">
                {$t('settings.sessions.last_seen', { time: formatDateTime(session.last_seen_at ?? session.created_at, $localeStore, $timeZoneStore) })}
              </p>
            </div>
            {#if session.revocable}
              <Button
                testId="session-revoke-{session.id}"
                variant="outline"
                size="sm"
                loading={revokingId === session.id}
                onclick={() => revoke(session)}
              >
                <LogOut class="size-4" aria-hidden="true" />
                <span>{$t('settings.sessions.revoke')}</span>
              </Button>
            {/if}
          </li>
        {/each}
      </ul>
      {#if !data.test_account && hasOther}
        <div class="mt-4 border-t border-border pt-4">
          <Button
            testId="sessions-revoke-others"
            variant="outline"
            size="sm"
            loading={revokingOthers}
            onclick={() => revokeOthers()}
          >
            <LogOut class="size-4" aria-hidden="true" />
            <span>{$t('settings.sessions.revoke_others')}</span>
          </Button>
        </div>
      {/if}
    {/if}
  {/if}
</SettingsSection>
