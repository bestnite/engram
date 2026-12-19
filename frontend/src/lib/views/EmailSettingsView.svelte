<script lang="ts">
  import SettingsNav from './SettingsNav.svelte';
  import NotificationPrefsView from './NotificationPrefsView.svelte';
  import Page from '../components/ui/Page.svelte';
  import PageHeader from '../components/ui/PageHeader.svelte';
  import SettingsSection from '../components/ui/SettingsSection.svelte';
  import Badge from '../components/ui/Badge.svelte';
  import Skeleton from '../components/ui/Skeleton.svelte';
  import { onMount } from 'svelte';
  import { t } from '../i18n';
  import { apiClient } from '../api';
  import { getAccountErrorMessageKey } from '../api/account-errors';
  import Button from '../components/ui/Button.svelte';
  import { toast } from '../components/ui/toast';

  // Account and email settings (after the server's GET /settings/email switched to the shell, the client router renders this page; when logged out the server redirects first).
  // Reads and submissions go through /api/v1/settings/email, resending verification through /api/v1/settings/verify-email.
  let email = $state('');
  let verified = $state(false);
  let mailReady = $state(true);
  let testAccount = $state(false);
  let loaded = $state(false);
  let loadErrorKey = $state<string | null>(null);

  let newEmail = $state('');
  let password = $state('');
  let submitting = $state(false);
  let resending = $state(false);

  onMount(async () => {
    try {
      const res = await apiClient.getEmailSettings();
      email = res.email;
      verified = res.email_verified;
      mailReady = res.mail_ready;
      testAccount = res.test_account;
    } catch (err) {
      loadErrorKey = getAccountErrorMessageKey(err);
    } finally {
      loaded = true;
    }
  });

  async function handleSubmit(e: SubmitEvent): Promise<void> {
    e.preventDefault();
    submitting = true;
    try {
      await apiClient.requestEmailChange({ email: newEmail.trim(), password });
      password = '';
      toast.success($t('account.email.change_sent'));
    } catch (err) {
      toast.error($t(getAccountErrorMessageKey(err)));
    } finally {
      submitting = false;
    }
  }

  async function handleResend(): Promise<void> {
    resending = true;
    try {
      await apiClient.resendVerification();
      toast.success($t('account.email.resent'));
    } catch (err) {
      toast.error($t(getAccountErrorMessageKey(err)));
    } finally {
      resending = false;
    }
  }
</script>

<Page>
  <SettingsNav />
  <PageHeader title={$t('settings.mail.heading')} description={$t('settings.mail.intro')} />

  {#if !loaded}
    <Skeleton testId="email-loading" label={$t('account.email.loading')} lines={2} />
  {:else if loadErrorKey}
    <p data-testid="email-load-error" role="alert" class="py-16 text-center text-sm text-destructive-foreground">{$t(loadErrorKey)}</p>
  {:else}
    <SettingsSection title={$t('account.email.current_label')} description={$t('account.email.intro')}>
      <div class="flex flex-wrap items-center gap-3">
        <span data-testid="email-current" class="break-all text-sm font-medium text-foreground">{email}</span>
        <Badge variant={verified ? 'success' : 'warning'}><span data-testid="email-status">{verified ? $t('account.email.verified') : $t('account.email.unverified')}</span></Badge>
      </div>
      {#if testAccount}
        <p data-testid="email-test-account" class="mt-4 text-[13px] text-muted-foreground">{$t('account.email.test_account_notice')}</p>
      {:else if !verified && mailReady}
        <Button variant="outline" size="lg" class="mt-4" onclick={handleResend} loading={resending}>
          {$t('account.email.resend')}
        </Button>
      {/if}
    </SettingsSection>

    <SettingsSection title={$t('account.email.change_heading')} description={$t('account.email.change_hint')}>
      {#if testAccount}
        <p data-testid="email-change-test-account" class="text-[13px] text-muted-foreground">{$t('account.email.test_account_notice')}</p>
      {:else if !mailReady}
        <p data-testid="email-not-configured" class="mb-4 text-[13px] text-warning">{$t('account.error.mail_not_configured')}</p>
      {/if}
      {#if !testAccount}
      <form onsubmit={handleSubmit} class="flex max-w-xl flex-wrap items-end gap-2">
        <div class="min-w-56 flex-1">
          <label for="email-new" class="block text-sm font-medium text-foreground">{$t('account.email.change_label')}</label>
          <input
            id="email-new"
            name="email"
            type="email"
            autocomplete="email"
            required
            bind:value={newEmail}
            disabled={submitting || !mailReady}
            class="field-input mt-1.5 w-full text-sm disabled:opacity-50"
          />
        </div>
        <div class="min-w-56 flex-1">
          <label for="email-password" class="block text-sm font-medium text-foreground">{$t('account.email.password_label')}</label>
          <input
            id="email-password"
            name="password"
            type="password"
            autocomplete="current-password"
            required
            bind:value={password}
            disabled={submitting || !mailReady}
            class="field-input mt-1.5 w-full text-sm disabled:opacity-50"
          />
        </div>
        <Button type="submit" loading={submitting} disabled={!mailReady || !newEmail.trim() || !password} variant="primary" size="lg">
          {$t('account.email.change_submit')}
        </Button>
      </form>
      {/if}
    </SettingsSection>
  {/if}

  <!-- Notification preferences come with their own read, save and error state, independent of the change-email form above. -->
  <NotificationPrefsView />
</Page>
