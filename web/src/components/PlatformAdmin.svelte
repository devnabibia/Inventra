<script>
  import { onMount } from 'svelte';

  export let apiBase = '';
  export let token = '';

  let overview = null;
  let businesses = [];
  let users = [];
  let admin = null;
  let health = null;
  let runtime = null;
  let loading = true;
  let error = '';
  let healthError = '';
  let runtimeError = '';
  let busyUserId = null;
  let search = '';
  let plans = [];
  let subscriptions = [];
  let announcements = [];
  let tickets = [];
  let planDrafts = {};
  let announcementForm = { title: '', body: '', published: true };


  $: filteredUsers = users.filter(user => {
    const query = search.trim().toLowerCase();
    return !query || [user.full_name, user.email].some(value => String(value || '').toLowerCase().includes(query));
  });

  async function request(path, options = {}) {
    const response = await fetch(`${apiBase}${path}`, {
      ...options,
      headers: {
        ...(options.body ? { 'Content-Type': 'application/json' } : {}),
        Authorization: `Bearer ${token}`,
        ...options.headers
      }
    });
    const payload = response.status === 204 ? null : await response.json().catch(() => ({}));
    if (!response.ok) throw new Error(payload?.error || `Request failed (${response.status})`);
    return payload;
  }

  async function load() {
    loading = true;
    error = '';
    healthError = '';
    runtimeError = '';
    try {
      const [summary, businessRows, userRows, adminResult] = await Promise.all([
        request('/platform/overview'),
        request('/platform/businesses'),
        request('/platform/users'),
        request('/platform/me')
      ]);
      overview = summary;
      businesses = businessRows || [];
      users = userRows || [];
      admin = adminResult;
      [plans, subscriptions, announcements, tickets] = await Promise.all([request('/platform/plans'), request('/platform/subscriptions'), request('/platform/announcements'), request('/platform/support/tickets')]);
      planDrafts = Object.fromEntries(plans.map(plan => [plan.slug, String(plan.monthly_price_kes)]));
    } catch (err) {
      error = err.message || 'Could not load platform data.';
    }
    const [healthResult, runtimeResult] = await Promise.allSettled([
      request('/health'),
      request('/platform/runtime')
    ]);
    if (healthResult.status === 'fulfilled') health = healthResult.value;
    else { health = null; healthError = healthResult.reason?.message || 'Health check unavailable.'; }
    if (runtimeResult.status === 'fulfilled') runtime = runtimeResult.value;
    else { runtime = null; runtimeError = runtimeResult.reason?.message || 'Runtime configuration unavailable.'; }
    loading = false;
  }

  async function savePlan(plan) {
    const price = Number(planDrafts[plan.slug]);
    if (!Number.isSafeInteger(price) || price < 0) { error = 'Enter a valid whole-number KSh price.'; return; }
    try { await request('/platform/plans/' + plan.slug, { method: 'PATCH', body: JSON.stringify({ monthly_price_kes: price, active: plan.active }) });
      plans = await request('/platform/plans'); planDrafts = Object.fromEntries(plans.map(item => [item.slug, String(item.monthly_price_kes)]));
    } catch (err) { error = err.message; }
  }
  async function publishAnnouncement(event) {
    event.preventDefault();
    try { await request('/platform/announcements', { method: 'POST', body: JSON.stringify(announcementForm) }); announcementForm = { title: '', body: '', published: true }; announcements = await request('/platform/announcements'); }
    catch (err) { error = err.message; }
  }
  async function updateTicket(ticket, status) {
    try { await request('/platform/support/tickets/' + ticket.id, { method: 'PATCH', body: JSON.stringify({ status }) }); tickets = await request('/platform/support/tickets'); }
    catch (err) { error = err.message; }
  }

  async function toggleUser(user) {
    const nextActive = !user.is_active;
    const action = nextActive ? 'activate' : 'deactivate';
    if (!confirm(`Are you sure you want to ${action} ${user.email}?${nextActive ? '' : ' Their active sessions will be revoked.'}`)) return;
    busyUserId = user.id;
    error = '';
    try {
      await request(`/platform/users/${user.id}/status`, {
        method: 'PATCH',
        body: JSON.stringify({ is_active: nextActive })
      });
      await load();
    } catch (err) {
      error = err.message || `Could not ${action} this account.`;
    } finally {
      busyUserId = null;
    }
  }

  const dateLabel = value => value ? new Date(value).toLocaleDateString('en-KE', { day: 'numeric', month: 'short', year: 'numeric' }) : '—';
  const uptimeLabel = seconds => {
    const value = Math.max(0, Number(seconds) || 0);
    const days = Math.floor(value / 86400);
    const hours = Math.floor((value % 86400) / 3600);
    const minutes = Math.floor((value % 3600) / 60);
    return days ? `${days}d ${hours}h` : hours ? `${hours}h ${minutes}m` : `${minutes}m`;
  };

  onMount(load);
</script>

<section class="platform-admin">
  <div class="page-heading">
    <div>
      <span class="eyebrow">INVENTRA · SUPER ADMIN</span>
      <h1>Super Admin</h1>
      <p>Platform-wide business access, user administration and system health.</p>
      {#if admin?.email}<p class="platform-admin-identity">Signed in as <strong>{admin.email}</strong></p>{/if}
    </div>
    <button class="btn secondary" onclick={load} disabled={loading}>↻ {loading ? 'Refreshing…' : 'Refresh Super Admin'}</button>
  </div>

  {#if error}<div class="alert error">{error}</div>{/if}

  {#if loading && !overview}
    <section class="panel platform-loading">Loading Super Admin…</section>
  {:else}
    <section class="metric-grid platform-metrics">
      <article class="metric-card"><div class="metric-top"><span>Registered businesses</span><span class="metric-icon blue">⌂</span></div><strong>{overview?.businesses ?? 0}</strong><small>All registered businesses</small></article>
      <article class="metric-card"><div class="metric-top"><span>Total users</span><span class="metric-icon violet">♙</span></div><strong>{overview?.users ?? 0}</strong><small>Registered accounts</small></article>
      <article class="metric-card"><div class="metric-top"><span>Active users</span><span class="metric-icon green">✓</span></div><strong>{overview?.active_users ?? 0}</strong><small>Accounts allowed to sign in</small></article>
      <article class="metric-card"><div class="metric-top"><span>Business memberships</span><span class="metric-icon orange">⌘</span></div><strong>{overview?.memberships ?? 0}</strong><small>User-to-business access links</small></article>
    </section>

    <section class="platform-system-grid">
      <article class="panel platform-health-panel">
        <div class="panel-heading">
          <div><h3>Live system health</h3><p>API and database status from the running Inventra service.</p></div>
          <span class:success={health?.status === 'ok'} class:warning={!health || health.status !== 'ok'} class="status-pill">{health?.status === 'ok' ? 'Operational' : 'Check required'}</span>
        </div>
        {#if health}
          <div class="platform-health-stats">
            <div><span>API status</span><strong>{health.status || 'Unknown'}</strong></div>
            <div><span>Database</span><strong>{health.database || 'Unknown'}</strong></div>
            <div><span>DB response</span><strong>{health.database_latency_ms ?? '—'} ms</strong></div>
            <div><span>API uptime</span><strong>{uptimeLabel(health.uptime_seconds)}</strong></div>
          </div>
          <small class="platform-checked-at">Last checked: {health.checked_at ? new Date(health.checked_at).toLocaleString('en-KE') : '—'}</small>
        {:else}
          <p class="platform-inline-error">{healthError || 'Waiting for health check…'}</p>
        {/if}
      </article>

      <article class="panel platform-runtime-panel">
        <div class="panel-heading"><div><h3>Runtime configuration</h3><p>Safe readiness checks. Secret values are never displayed here.</p></div></div>
        {#if runtime}
          <div class="platform-config-list">
            <div><span>Application environment</span><strong>{runtime.app_environment}</strong></div>
            <div><span>Database engine</span><strong>{runtime.database_mode}</strong></div>
            <div><span>Resend email</span><span class:success={runtime.resend_configured} class:warning={!runtime.resend_configured} class="status-pill">{runtime.resend_configured ? 'Configured' : 'Missing'}</span></div>
            <div><span>Password reset</span><span class:success={runtime.password_reset_configured} class:warning={!runtime.password_reset_configured} class="status-pill">{runtime.password_reset_configured ? 'Configured' : 'Missing'}</span></div>
            <div><span>Developer allowlist</span><span class:success={runtime.platform_admin_allowlist_configured} class:warning={!runtime.platform_admin_allowlist_configured} class="status-pill">{runtime.platform_admin_allowlist_configured ? 'Configured' : 'Missing'}</span></div>
            <div><span>API key protection</span><span class:success={runtime.api_key_configured} class:warning={!runtime.api_key_configured} class="status-pill">{runtime.api_key_configured ? 'Enabled' : 'Not set'}</span></div>
          </div>
        {:else}
          <p class="platform-inline-error">{runtimeError || 'Waiting for runtime status…'}</p>
        {/if}
      </article>
    </section>

    <section class="panel platform-links-panel">
      <div class="panel-heading"><div><h3>Infrastructure consoles</h3><p>Open the provider dashboards to manage hosting, data and email delivery.</p></div></div>
      <div class="platform-provider-links">
        <a href="https://dashboard.render.com/" target="_blank" rel="noreferrer"><strong>Render</strong><span>Deployments, logs and environment variables ↗</span></a>
        <a href="https://supabase.com/dashboard" target="_blank" rel="noreferrer"><strong>Supabase</strong><span>Database, authentication and storage ↗</span></a>
        <a href="https://resend.com/" target="_blank" rel="noreferrer"><strong>Resend</strong><span>Email delivery and domain configuration ↗</span></a>
        <a href="https://github.com/devnabibia/Inventra" target="_blank" rel="noreferrer"><strong>GitHub</strong><span>Source code, reviews and releases ↗</span></a>
      </div>
    </section>

    <section class="panel platform-business-panel">
      <div class="panel-heading"><div><h3>All businesses</h3><p>{businesses.length} registered businesses · {overview?.memberships ?? 0} memberships</p></div></div>
      {#if businesses.length}
        <div class="table-wrap"><table>
          <thead><tr><th>Business</th><th>Business ID</th><th>Members</th><th>Owners</th><th>Created</th></tr></thead>
          <tbody>{#each businesses as business}
            <tr><td class="strong">{business.name}<small class="sub-cell">{business.slug}</small></td><td>#{business.id}</td><td>{business.members}</td><td>{business.owners}</td><td>{dateLabel(business.created_at)}</td></tr>
          {/each}</tbody>
        </table></div>
      {:else}
        <div class="empty-state small"><strong>No businesses found</strong></div>
      {/if}
    </section>

    <section class="panel platform-users-panel">
      <div class="panel-heading platform-users-heading">
        <div><h3>Registered users</h3><p>Activate or suspend access across the platform. Deactivation revokes active sessions.</p></div>
        <input class="platform-search" type="search" bind:value={search} placeholder="Search name or email…" aria-label="Search registered users" />
      </div>
      {#if filteredUsers.length}
        <div class="table-wrap"><table>
          <thead><tr><th>User</th><th>Businesses</th><th>Joined</th><th>Account status</th><th>Access</th></tr></thead>
          <tbody>{#each filteredUsers as account}
            <tr>
              <td class="strong">{account.full_name}<small class="sub-cell">{account.email}</small></td>
              <td>{account.business_count}</td>
              <td>{dateLabel(account.created_at)}</td>
              <td><span class:success={account.is_active} class:warning={!account.is_active} class="status-pill">{account.is_active ? 'Active' : 'Inactive'}</span></td>
              <td><button class:danger={!account.is_active} class="btn compact" disabled={busyUserId === account.id || account.id === admin?.user_id} onclick={() => toggleUser(account)}>{busyUserId === account.id ? 'Saving…' : account.is_active ? 'Deactivate' : 'Activate'}</button></td>
            </tr>
          {/each}</tbody>
        </table></div>
      {:else}
        <div class="empty-state small"><strong>No users match this search</strong><p>Try another name or email address.</p></div>
      {/if}
    </section>
    <p class="platform-admin-note">This console is protected by a server-side email allowlist. User status changes are restricted to authorized platform administrators. Manage provider secrets only in the respective provider dashboards.</p>
  {/if}
</section>
