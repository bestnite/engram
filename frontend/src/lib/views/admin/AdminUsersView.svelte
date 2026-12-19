<script lang="ts">
  import { askConfirm } from '../../components/ui/confirm';
  import Page from '../../components/ui/Page.svelte';
  import { onMount } from 'svelte';
  import { t, localeStore } from '../../i18n';
  import { formatBytes } from '../../format';
  import { apiClient, ApiClientError } from '../../api';
  import type { AdminUsersResponse, AdminUser } from '../../api';
  import AdminNav from './AdminNav.svelte';
  import Select from '../../components/ui/Select.svelte';
  import Skeleton from '../../components/ui/Skeleton.svelte';
  import Button from '../../components/ui/Button.svelte';
  import Badge from '../../components/ui/Badge.svelte';
  import Dialog from '../../components/ui/Dialog.svelte';
  import PageHeader from '../../components/ui/PageHeader.svelte';
  import Pager from '../../components/ui/Pager.svelte';
  import { listClasses, menuClasses } from '../../components/ui/variants';
  import { toast } from '../../components/ui/toast';
  import { DropdownMenu } from 'bits-ui';
  import { Ban, CheckCircle, Copy, FlaskConical, HardDrive, KeyRound, LogOut, MoreHorizontal, Plus, RefreshCw, Search, Shield, Trash2, User, Users, X } from '@lucide/svelte';
  import EmptyState from '../../components/ui/EmptyState.svelte';

  interface Props {
    initialLoading?: boolean;
    initialError?: ApiClientError | Error | null;
    initialData?: AdminUsersResponse | null;
  }

  let { initialLoading = true, initialError = null, initialData = null }: Props = $props();

  // svelte-ignore state_referenced_locally
  let loading = $state(initialLoading);
  // svelte-ignore state_referenced_locally
  let loadError = $state<ApiClientError | Error | null>(initialError);
  // svelte-ignore state_referenced_locally
  let data = $state<AdminUsersResponse | null>(initialData);
  // svelte-ignore state_referenced_locally
  let query = $state(initialData?.query ?? '');
  let notice = $state('');
  let actionError = $state('');
  let tempPassword = $state('');
  let creating = $state(false);
  let createOpen = $state(false);

  // Operation results are reported with a toast, not inserted as a banner at the top of the page. Errors from creating a user are shown in the dialog, and only go through toast while the dialog is closed.
  $effect(() => {
    if (notice) {
      toast.success($t(notice));
      notice = '';
    }
  });
  $effect(() => {
    if (actionError && !createOpen) {
      toast.error($t(actionError));
      actionError = '';
    }
  });

  async function copyTempPassword(): Promise<void> {
    try {
      await navigator.clipboard.writeText(tempPassword);
      toast.success($t('admin.users.temp_password_copied'));
    } catch {
      toast.error($t('notes.copy_failed'));
    }
  }

  let form = $state({ username: '', email: '', display_name: '', password: '', role: 'user' });

  /** Stable error code → localized key; unknown codes fall back to the generic hint. */
  function actionErrorKey(err: unknown): string {
    const code = err instanceof ApiClientError ? err.code : '';
    const map: Record<string, string> = {
      self_forbidden: 'admin.users.notice.self_forbidden',
      last_admin: 'admin.users.notice.last_admin',
      confirm_required: 'admin.users.notice.confirm_required',
      invalid_role: 'admin.users.notice.invalid_role',
      invalid_user: 'admin.users.notice.invalid_user',
      save_failed: 'admin.users.notice.save_failed',
      create_failed: 'admin.users.notice.create_failed',
      invalid_quota: 'admin.users.quota.invalid',
      test_account_admin: 'admin.users.test_account.admin_forbidden',
    };
    return map[code] || 'admin.users.notice.save_failed';
  }

  function roleLabel(role: string): string {
    return $t(role === 'admin' ? 'admin.users.role.admin' : 'admin.users.role.user');
  }

  function statusLabel(status: string): string {
    return $t(status === 'disabled' ? 'admin.users.status.disabled' : 'admin.users.status.active');
  }

  async function load(page = 1): Promise<void> {
    loading = true;
    loadError = null;
    try {
      data = await apiClient.getAdminUsers({ q: query, page });
    } catch (err) {
      loadError = err instanceof Error ? err : new Error(String(err));
    } finally {
      loading = false;
    }
  }

  function loadErrorKey(): string {
    if (loadError instanceof ApiClientError && (loadError.isUnauthorized || loadError.status === 403)) {
      return 'admin.error.forbidden';
    }
    return 'admin.users.load_failed';
  }

  /** Perform one action; reload the list on success, and map the stable code to a localized hint on failure. */
  async function run(fn: () => Promise<void>): Promise<void> {
    notice = '';
    actionError = '';
    try {
      await fn();
    } catch (err) {
      actionError = actionErrorKey(err);
      return;
    }
    await load(data?.page ?? 1);
  }

  /** Dangerous actions all go through one confirmation step; the server also refuses when confirm is missing. */
  async function confirmThen(messageKey: string, fn: () => Promise<void>): Promise<void> {
    if (!(await askConfirm({ title: $t(messageKey), destructive: true }))) return;
    await run(fn);
  }

  async function create(event: SubmitEvent): Promise<void> {
    event.preventDefault();
    notice = '';
    actionError = '';
    creating = true;
    try {
      await apiClient.createAdminUser(form);
      form = { username: '', email: '', display_name: '', password: '', role: 'user' };
      createOpen = false;
      notice = 'admin.users.notice.created';
      await load(1);
    } catch (err) {
      // The create validation error is a stable code from registerInputErrorCode, reusing the registration language pack's hints.
      const code = err instanceof ApiClientError ? err.code : '';
      actionError = ['username_required', 'email_required', 'email_invalid', 'password_required', 'password_too_short', 'password_too_long', 'password_too_common'].includes(code)
        ? 'auth.error.' + code
        : 'admin.users.notice.create_failed';
    } finally {
      creating = false;
    }
  }

  async function toggleStatus(u: AdminUser): Promise<void> {
    if (u.status === 'disabled') {
      await run(async () => {
        await apiClient.setAdminUserStatus(u.id, 'enable');
        notice = 'admin.users.notice.updated';
      });
      return;
    }
    await confirmThen('admin.users.confirm_disable', async () => {
      await apiClient.setAdminUserStatus(u.id, 'disable');
      notice = 'admin.users.notice.updated';
    });
  }

  async function changeRole(u: AdminUser, role: string): Promise<void> {
    await confirmThen('admin.users.confirm_role', async () => {
      await apiClient.setAdminUserRole(u.id, role);
      notice = 'admin.users.notice.updated';
    });
  }

  async function toggleTestAccount(u: AdminUser): Promise<void> {
    const enabling = !u.test_account;
    const confirmed = await askConfirm({
      title: $t(enabling ? 'admin.users.test_account.confirm_set' : 'admin.users.test_account.confirm_unset'),
      description: $t(enabling ? 'admin.users.test_account.confirm_set_desc' : 'admin.users.test_account.confirm_unset_desc'),
      destructive: enabling,
    });
    if (!confirmed) return;
    await run(async () => {
      await apiClient.setAdminUserTestAccount(u.id, enabling);
      notice = 'admin.users.notice.updated';
    });
  }

  async function resetPassword(u: AdminUser): Promise<void> {
    notice = '';
    actionError = '';
    tempPassword = '';
    if (!(await askConfirm({ title: $t('admin.users.confirm_reset') }))) return;
    try {
      const res = await apiClient.resetAdminUserPassword(u.id);
      tempPassword = res.temp_password;
    } catch (err) {
      actionError = actionErrorKey(err);
    }
  }

  async function forceLogout(u: AdminUser): Promise<void> {
    await confirmThen('admin.users.confirm_logout', async () => {
      await apiClient.forceLogoutAdminUser(u.id);
      notice = 'admin.users.notice.updated';
    });
  }

  async function remove(u: AdminUser): Promise<void> {
    await confirmThen('admin.users.confirm_delete', async () => {
      await apiClient.deleteAdminUser(u.id);
      notice = 'admin.users.notice.deleted';
    });
  }

  // Per-user media quota dialog. The limit is typed in MiB, the unit an administrator thinks in, and sent in bytes.
  const MIB = 1024 * 1024;
  type QuotaMode = 'default' | 'unlimited' | 'limit';
  let quotaUser = $state<AdminUser | null>(null);
  let quotaOpen = $state(false);
  let quotaMode = $state<QuotaMode>('default');
  let quotaMiB = $state('');
  let quotaError = $state('');
  let quotaSaving = $state(false);

  /** The quota that applies to the user, in bytes; 0 is unlimited. */
  function effectiveQuota(u: AdminUser): number {
    return u.media_quota_bytes ?? data?.default_media_quota_bytes ?? 0;
  }

  /** "used / limit" for the list; an unlimited quota shows the usage with the word for unlimited. */
  function quotaSummary(u: AdminUser): string {
    const used = formatBytes(u.media_used_bytes, $localeStore);
    const limit = effectiveQuota(u);
    return limit > 0
      ? `${used} / ${formatBytes(limit, $localeStore)}`
      : `${used} / ${$t('admin.users.quota.unlimited_short')}`;
  }

  function defaultQuotaLabel(): string {
    const bytes = data?.default_media_quota_bytes ?? 0;
    return bytes > 0 ? formatBytes(bytes, $localeStore) : $t('admin.users.quota.unlimited_short');
  }

  function openQuota(u: AdminUser): void {
    quotaUser = u;
    quotaError = '';
    if (u.media_quota_bytes === null) {
      quotaMode = 'default';
      quotaMiB = '';
    } else if (u.media_quota_bytes === 0) {
      quotaMode = 'unlimited';
      quotaMiB = '';
    } else {
      quotaMode = 'limit';
      quotaMiB = String(Math.round((u.media_quota_bytes / MIB) * 100) / 100);
    }
    quotaOpen = true;
  }

  async function saveQuota(event: SubmitEvent): Promise<void> {
    event.preventDefault();
    const target = quotaUser;
    if (!target || quotaSaving) return;
    let body: { mode: 'default' } | { mode: 'unlimited' } | { mode: 'limit'; bytes: number };
    if (quotaMode === 'limit') {
      const mib = Number(quotaMiB);
      const bytes = Math.round(mib * MIB);
      if (!Number.isFinite(mib) || bytes <= 0) {
        quotaError = 'admin.users.quota.invalid';
        return;
      }
      body = { mode: 'limit', bytes };
    } else {
      body = { mode: quotaMode };
    }
    quotaSaving = true;
    quotaError = '';
    try {
      await apiClient.setAdminUserMediaQuota(target.id, body);
      quotaOpen = false;
      notice = 'admin.users.notice.updated';
      await load(data?.page ?? 1);
    } catch (err) {
      quotaError = actionErrorKey(err);
    } finally {
      quotaSaving = false;
    }
  }

  onMount(() => {
    if (initialData === null && initialError === null) {
      load(1);
    }
  });
</script>

<Page testId="admin-users">
  <AdminNav />

  <PageHeader title={$t('admin.users.heading')} testId="admin-users-title">
    {#snippet actions()}
      <Button testId="admin-users-create-open" variant="primary" size="lg" onclick={() => { actionError = ''; createOpen = true; }}>
        <Plus class="size-4" aria-hidden="true" />
        {$t('admin.users.create_heading')}
      </Button>
    {/snippet}
  </PageHeader>

  <form onsubmit={(e) => { e.preventDefault(); load(1); }} data-testid="admin-users-search" class="mb-3 flex items-center gap-2">
    <label class="relative flex w-full items-center sm:w-80">
      <Search class="pointer-events-none absolute left-2.5 size-4 text-muted-foreground" aria-hidden="true" />
      <input
        type="search"
        data-testid="admin-users-search-input"
        bind:value={query}
        aria-label={$t('admin.users.search_label')}
        placeholder={$t('admin.users.search_placeholder')}
        class="field-input w-full pl-8 text-sm"
      />
    </label>
    <Button type="submit" testId="admin-users-search-submit" variant="outline" size="lg"><Search class="size-4" aria-hidden="true" /><span>{$t('admin.users.search_submit')}</span></Button>
  </form>

  {#if tempPassword}
    <!-- The temporary password is shown only this once: placed above the list, with a copy button. -->
    <div data-testid="admin-users-temp-password" class="mb-3 flex flex-wrap items-center gap-3 rounded-lg border border-warning/40 bg-warning/5 px-4 py-2.5 text-sm animate-in fade-in-0 slide-in-from-top-1 duration-200" role="status">
      <span class="text-muted-foreground">{$t('admin.users.temp_password_label')}</span>
      <span class="select-all font-mono font-semibold text-foreground">{tempPassword}</span>
      <span class="flex-1"></span>
      <Button variant="outline" size="sm" onclick={copyTempPassword}><Copy class="size-3.5" aria-hidden="true" />{$t('deck.sharing.copy')}</Button>
      <Button variant="ghost" size="icon" label={$t('deck.sharing.dismiss')} onclick={() => (tempPassword = '')}><X class="size-4" aria-hidden="true" /></Button>
    </div>
  {/if}

  {#if loading}
    <Skeleton testId="admin-users-loading" label={$t('common.loading')} lines={3} />
  {:else if loadError}
    <div data-testid="admin-users-failed" class="py-16 text-center">
      <p role="alert" class="font-medium text-foreground">{$t(loadErrorKey())}</p>
      <Button type="button" testId="admin-users-retry" onclick={() => load(1)} variant="outline" size="lg" class="mt-4"><RefreshCw class="size-4" aria-hidden="true" /><span>{$t('common.retry')}</span></Button>
    </div>
  {:else if data}
    {@const view = data}
    {#if view.users.length === 0}
      <EmptyState testId="admin-users-empty" icon={Users} text={$t('admin.users.empty')} />
    {:else}
      <div class="{listClasses.root} overflow-x-auto">
        <table class="w-full min-w-[860px] text-left text-sm">
          <thead class="border-b border-border bg-surface text-xs text-muted-foreground">
            <tr>
              <th class="px-4 py-2.5 font-medium">{$t('admin.users.col.user')}</th>
              <th class="px-4 py-2.5 font-medium">{$t('admin.users.col.role')}</th>
              <th class="px-4 py-2.5 font-medium">{$t('admin.users.col.status')}</th>
              <th class="px-4 py-2.5 text-right font-medium">{$t('admin.users.col.decks')}</th>
              <th class="px-4 py-2.5 text-right font-medium">{$t('admin.users.col.cards')}</th>
              <th class="px-4 py-2.5 text-right font-medium">{$t('admin.users.col.reviews')}</th>
              <th class="px-4 py-2.5 text-right font-medium">{$t('admin.users.col.media')}</th>
              <th class="w-14 px-4 py-2.5"><span class="sr-only">{$t('admin.users.col.actions')}</span></th>
            </tr>
          </thead>
          <tbody class="divide-y divide-border">
            {#each view.users as u (u.id)}
              <tr data-testid="admin-users-row-{u.id}" class="transition-colors hover:bg-muted/40">
                <td class="px-4 py-2.5">
                  <div class="flex flex-wrap items-center gap-2">
                    <span class="font-medium text-foreground">{u.username}</span>
                    {#if u.test_account}
                      <Badge variant="warning" testId="admin-users-test-badge-{u.id}">{$t('admin.users.test_account.badge')}</Badge>
                    {/if}
                  </div>
                  <div class="text-[13px] text-muted-foreground">{u.email}</div>
                </td>
                <td class="px-4 py-2.5"><Badge variant={u.role === 'admin' ? 'info' : 'neutral'}>{roleLabel(u.role)}</Badge></td>
                <td class="px-4 py-2.5"><Badge variant={u.status === 'disabled' ? 'danger' : 'success'}>{statusLabel(u.status)}</Badge></td>
                <td class="px-4 py-2.5 text-right tabular-nums text-muted-foreground">{u.decks}</td>
                <td class="px-4 py-2.5 text-right tabular-nums text-muted-foreground">{u.cards}</td>
                <td class="px-4 py-2.5 text-right tabular-nums text-muted-foreground">{u.reviews}</td>
                <td class="px-4 py-2.5 text-right tabular-nums text-muted-foreground" data-testid="admin-users-media-{u.id}">
                  <div class="whitespace-nowrap">{quotaSummary(u)}</div>
                  {#if u.media_quota_bytes !== null}
                    <div class="text-[11px] text-brand">{$t('admin.users.quota.custom_badge')}</div>
                  {/if}
                </td>
                <td class="px-4 py-2.5 text-right">
                  <DropdownMenu.Root>
                    <DropdownMenu.Trigger
                      data-testid="admin-users-menu-{u.id}"
                      class="inline-flex size-8 items-center justify-center rounded-md text-muted-foreground transition hover:bg-muted hover:text-foreground data-[state=open]:bg-muted cursor-pointer"
                      aria-label={$t('admin.users.col.actions')}
                    >
                      <MoreHorizontal class="size-4" aria-hidden="true" />
                    </DropdownMenu.Trigger>
                    <DropdownMenu.Portal>
                      <DropdownMenu.Content class={menuClasses.content} align="end" sideOffset={4}>
                        <DropdownMenu.Item class={menuClasses.item} data-testid="admin-users-status-{u.id}" onSelect={() => toggleStatus(u)}>
                          {#if u.status === 'disabled'}<CheckCircle aria-hidden="true" />{$t('admin.users.enable')}{:else}<Ban aria-hidden="true" />{$t('admin.users.disable')}{/if}
                        </DropdownMenu.Item>
                        {#if u.role === 'admin' || !u.test_account}
                          <DropdownMenu.Item class={menuClasses.item} data-testid="admin-users-role-{u.id}" onSelect={() => changeRole(u, u.role === 'admin' ? 'user' : 'admin')}>
                            {#if u.role === 'admin'}<User aria-hidden="true" />{$t('admin.users.make_user')}{:else}<Shield aria-hidden="true" />{$t('admin.users.make_admin')}{/if}
                          </DropdownMenu.Item>
                        {/if}
                        {#if u.role !== 'admin'}
                          <DropdownMenu.Item class={menuClasses.item} data-testid="admin-users-test-account-{u.id}" onSelect={() => toggleTestAccount(u)}>
                            <FlaskConical aria-hidden="true" />
                            {#if u.test_account}{$t('admin.users.test_account.unset')}{:else}{$t('admin.users.test_account.set')}{/if}
                          </DropdownMenu.Item>
                        {/if}
                        <DropdownMenu.Item class={menuClasses.item} data-testid="admin-users-password-{u.id}" onSelect={() => resetPassword(u)}>
                          <KeyRound aria-hidden="true" />{$t('admin.users.reset_password')}
                        </DropdownMenu.Item>
                        <DropdownMenu.Item class={menuClasses.item} data-testid="admin-users-quota-{u.id}" onSelect={() => openQuota(u)}>
                          <HardDrive aria-hidden="true" />{$t('admin.users.quota.open')}…
                        </DropdownMenu.Item>
                        <DropdownMenu.Item class={menuClasses.item} data-testid="admin-users-logout-{u.id}" onSelect={() => forceLogout(u)}>
                          <LogOut aria-hidden="true" />{$t('admin.users.force_logout')}
                        </DropdownMenu.Item>
                        <DropdownMenu.Separator class={menuClasses.separator} />
                        <DropdownMenu.Item class={menuClasses.destructiveItem} data-testid="admin-users-delete-{u.id}" onSelect={() => remove(u)}>
                          <Trash2 aria-hidden="true" />{$t('admin.users.delete')}…
                        </DropdownMenu.Item>
                      </DropdownMenu.Content>
                    </DropdownMenu.Portal>
                  </DropdownMenu.Root>
                </td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>

      <Pager page={view.page} pages={view.pages} onPage={(n) => load(n)} testIdPrefix="admin-users" />
    {/if}
  {/if}
</Page>

<Dialog bind:open={createOpen} title={$t('admin.users.create_heading')} size="lg" testId="admin-users-create-dialog">
  <form onsubmit={create} data-testid="admin-users-create" class="grid gap-4 sm:grid-cols-2">
    <label class="block text-sm font-medium text-foreground">{$t('admin.users.field.username')}
      <input data-testid="admin-users-create-username" bind:value={form.username} class="field-input mt-1.5 w-full text-sm font-normal" />
    </label>
    <label class="block text-sm font-medium text-foreground">{$t('admin.users.field.display_name')}
      <input data-testid="admin-users-create-display" bind:value={form.display_name} class="field-input mt-1.5 w-full text-sm font-normal" />
    </label>
    <label class="block text-sm font-medium text-foreground sm:col-span-2">{$t('admin.users.field.email')}
      <input data-testid="admin-users-create-email" type="email" bind:value={form.email} class="field-input mt-1.5 w-full text-sm font-normal" />
    </label>
    <label class="block text-sm font-medium text-foreground">{$t('admin.users.field.password')}
      <input data-testid="admin-users-create-password" type="password" bind:value={form.password} class="field-input mt-1.5 w-full text-sm font-normal" />
    </label>
    <div>
      <span class="block text-sm font-medium text-foreground">{$t('admin.users.field.role')}</span>
      <Select
        class="mt-1.5"
        bind:value={form.role}
        testId="admin-users-create-role"
        ariaLabel={$t('admin.users.field.role')}
        options={[{ value: 'user', label: $t('admin.users.role.user') }, { value: 'admin', label: $t('admin.users.role.admin') }]}
      />
    </div>
    {#if actionError}
      <p data-testid="admin-users-error" role="alert" class="text-sm text-destructive-foreground sm:col-span-2">{$t(actionError)}</p>
    {/if}
    <div class="mt-2 flex justify-end gap-2 sm:col-span-2">
      <Button variant="outline" size="lg" onclick={() => (createOpen = false)}>{$t('common.cancel')}</Button>
      <Button type="submit" testId="admin-users-create-submit" loading={creating} variant="primary" size="lg">
        {$t('admin.users.create_submit')}
      </Button>
    </div>
  </form>
</Dialog>

<Dialog
  bind:open={quotaOpen}
  title={$t('admin.users.quota.title', { name: quotaUser?.username ?? '' })}
  description={$t('admin.users.quota.description')}
  testId="admin-users-quota-dialog"
>
  <form onsubmit={saveQuota} data-testid="admin-users-quota-form" class="space-y-4">
    {#if quotaUser}
      <p class="text-sm text-muted-foreground" data-testid="admin-users-quota-usage">
        {$t('admin.users.quota.used', { used: formatBytes(quotaUser.media_used_bytes, $localeStore) })}
      </p>
    {/if}
    <div>
      <span class="block text-sm font-medium text-foreground">{$t('admin.users.quota.mode')}</span>
      <Select
        class="mt-1.5 w-full"
        value={quotaMode}
        onValueChange={(next) => {
          quotaMode = next as QuotaMode;
          quotaError = '';
        }}
        testId="admin-users-quota-mode"
        ariaLabel={$t('admin.users.quota.mode')}
        options={[
          { value: 'default', label: $t('admin.users.quota.mode.default', { quota: defaultQuotaLabel() }) },
          { value: 'unlimited', label: $t('admin.users.quota.mode.unlimited') },
          { value: 'limit', label: $t('admin.users.quota.mode.limit') },
        ]}
      />
    </div>
    {#if quotaMode === 'limit'}
      <label class="block text-sm font-medium text-foreground">{$t('admin.users.quota.limit_mib')}
        <input
          data-testid="admin-users-quota-mib"
          type="number"
          min="0.01"
          step="any"
          inputmode="decimal"
          bind:value={quotaMiB}
          class="field-input mt-1.5 w-full text-sm font-normal"
        />
      </label>
      <p class="text-xs text-muted-foreground">{$t('admin.users.quota.limit_hint')}</p>
    {/if}
    {#if quotaError}
      <p data-testid="admin-users-quota-error" role="alert" class="text-sm text-destructive-foreground">{$t(quotaError)}</p>
    {/if}
    <div class="flex justify-end gap-2">
      <Button variant="outline" size="lg" onclick={() => (quotaOpen = false)}>{$t('common.cancel')}</Button>
      <Button type="submit" testId="admin-users-quota-submit" loading={quotaSaving} variant="primary" size="lg">
        {$t('admin.users.quota.save')}
      </Button>
    </div>
  </form>
</Dialog>
