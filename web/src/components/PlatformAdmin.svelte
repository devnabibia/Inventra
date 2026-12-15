<script>
  import { onMount } from 'svelte';

  export let apiBase = '';
  export let token = '';

  let overview = null;
  let businesses = [];
  let subscriptions = [];
  let users = [];
  let supportTickets = [];
  let securityEvents = [];
  let announcements = [];
  let announcementForm = { title: '', body: '', is_published: false };
  let loading = true;
  let error = '';
  let busyUserId = null;
  let search = '';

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
    try {
      const [summary, businessRows, subscriptionRows, userRows, ticketRows, eventRows, announcementRows] = await Promise.all([
        request('/platform/overview'),
        request('/platform/businesses'),
        request('/platform/subscriptions'),
        request('/platform/users'),
        request('/platform/support-tickets'),
        request('/platform/security-events'),
        request('/platform/announcements')
      ]);
      overview = summary;
      businesses = businessRows || [];
      subscriptions = subscriptionRows || [];
      users = userRows || [];
      supportTickets = ticketRows || [];
      securityEvents = eventRows || [];
      announcements = announcementRows || [];
    } catch (err) {
      error = err.message || 'Could not load platform data.';
    } finally {
      loading = false;
    }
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

  async function updateTicketStatus(ticket, status) {
    busyUserId = 'ticket-' + ticket.id;
    error = '';
    try {
      await request('/platform/support-tickets/' + ticket.id, { method: 'PATCH', body: JSON.stringify({ status }) });
      await load();
    } catch (err) { error = err.message || 'Could not update support ticket.'; }
    finally { busyUserId = null; }
  }

  async function createAnnouncement(event) {
    event.preventDefault();
    error = '';
    try {
      await request('/platform/announcements', { method: 'POST', body: JSON.stringify(announcementForm) });
      announcementForm = { title: '', body: '', is_published: false };
      await load();
    } catch (err) { error = err.message || 'Could not create announcement.'; }
  }

  async function toggleAnnouncement(item) {
    error = '';
    try {
      await request('/platform/announcements/' + item.id, {
        method: 'PATCH',
        body: JSON.stringify({ is_published: !item.is_published })
      });
      await load();
    } catch (err) { error = err.message || 'Could not update announcement.'; }
  }

  const dateLabel = value => value ? new Date(value).toLocaleDateString('en-KE', { day: 'numeric', month: 'short', year: 'numeric' }) : '—';
  const money = value => new Intl.NumberFormat('en-KE', { style: 'currency', currency: 'KES', maximumFractionDigits: 0 }).format(Number(value) || 0);

  onMount(load);
</script>

<section class="platform-admin">
  <div class="page-heading">
    <div>
      <span class="eyebrow">NABIBIA SYSTEMS · RESTRICTED ACCESS</span>
      <h1>Super Admin</h1>
      <p>Monitor Inventra businesses, subscriptions, revenue, security and support.</p>
    </div>
    <button class="btn secondary" onclick={load} disabled={loading}>↻ {loading ? 'Refreshing…' : 'Refresh data'}</button>
  </div>

  {#if error}<div class="alert error">{error}</div>{/if}

  {#if loading && !overview}
    <section class="panel platform-loading">Loading platform data…</section>
  {:else}
    <section class="metric-grid platform-metrics">
      <article class="metric-card"><div class="metric-top"><span>Registered businesses</span><span class="metric-icon blue">⌂</span></div><strong>{overview?.businesses ?? 0}</strong><small>All registered businesses</small></article>
      <article class="metric-card"><div class="metric-top"><span>Total users</span><span class="metric-icon violet">♙</span></div><strong>{overview?.users ?? 0}</strong><small>Registered accounts</small></article>
      <article class="metric-card"><div class="metric-top"><span>Active users</span><span class="metric-icon green">✓</span></div><strong>{overview?.active_users ?? 0}</strong><small>Accounts allowed to sign in</small></article>
      <article class="metric-card"><div class="metric-top"><span>Inactive users</span><span class="metric-icon orange">!</span></div><strong>{overview?.inactive_users ?? 0}</strong><small>Accounts currently disabled</small></article>
      <article class="metric-card"><div class="metric-top"><span>Active subscriptions</span><span class="metric-icon blue">↻</span></div><strong>{overview?.active_subscriptions ?? 0}</strong><small>Currently active plans</small></article>
      <article class="metric-card"><div class="metric-top"><span>Subscription revenue</span><span class="metric-icon green">KES</span></div><strong>{money(overview?.total_revenue_kes ?? 0)}</strong><small>Recorded paid subscription payments</small></article>
      <article class="metric-card"><div class="metric-top"><span>Suspended businesses</span><span class="metric-icon orange">!</span></div><strong>{overview?.suspended_businesses ?? 0}</strong><small>Businesses restricted by platform status</small></article>
      <article class="metric-card"><div class="metric-top"><span>Open support tickets</span><span class="metric-icon violet">?</span></div><strong>{overview?.open_support_tickets ?? 0}</strong><small>Tickets awaiting resolution</small></article>
      <article class="metric-card"><div class="metric-top"><span>Failed security events</span><span class="metric-icon orange">⌁</span></div><strong>{overview?.failed_security_events ?? 0}</strong><small>Recorded events with failure status</small></article>
      <article class="metric-card"><div class="metric-top"><span>Published announcements</span><span class="metric-icon blue">▣</span></div><strong>{overview?.published_announcements ?? 0}</strong><small>Visible platform notices</small></article>
      <article class="metric-card"><div class="metric-top"><span>Database health</span><span class="metric-icon green">✓</span></div><strong>{overview?.database_status === 'ok' ? 'Healthy' : 'Check'}</strong><small>API database connectivity check</small></article>
      <article class="metric-card"><div class="metric-top"><span>Database latency</span><span class="metric-icon blue">⌁</span></div><strong>{overview?.database_latency_ms ?? 0} ms</strong><small>Latest database ping</small></article>
      <article class="metric-card"><div class="metric-top"><span>API uptime</span><span class="metric-icon green">◷</span></div><strong>{Math.floor((overview?.api_uptime_seconds ?? 0) / 3600)}h</strong><small>Time since API process started</small></article>
    </section>

    <section class="panel platform-business-panel">
      <div class="panel-heading">
        <div><h3>All businesses</h3><p>{businesses.length} registered businesses</p></div>
      </div>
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

    <section class="panel platform-business-panel">
      <div class="panel-heading"><div><h3>Subscriptions</h3><p>{subscriptions.length} latest business subscriptions</p></div></div>
      {#if subscriptions.length}
        <div class="table-wrap"><table>
          <thead><tr><th>Business</th><th>Plan</th><th>Status</th><th>Amount</th><th>Renewal</th></tr></thead>
          <tbody>{#each subscriptions as subscription}
            <tr>
              <td class="strong">{subscription.business_name || ('Business #' + subscription.tenant_id)}</td>
              <td>{subscription.plan_slug}</td>
              <td><span class="status-pill">{subscription.status}</span></td>
              <td>{money(subscription.amount_kes)}</td>
              <td>{dateLabel(subscription.renews_at)}</td>
            </tr>
          {/each}</tbody>
        </table></div>
      {:else}<div class="empty-state small"><strong>No subscriptions recorded yet</strong></div>{/if}
    </section>

    <section class="panel platform-users-panel">
      <div class="panel-heading platform-users-heading">
        <div><h3>Registered users</h3><p>Activate or suspend access across the platform.</p></div>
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
              <td><button class:danger={!account.is_active} class="btn compact" disabled={busyUserId === account.id} onclick={() => toggleUser(account)}>{busyUserId === account.id ? 'Saving…' : account.is_active ? 'Deactivate' : 'Activate'}</button></td>
            </tr>
          {/each}</tbody>
        </table></div>
      {:else}
        <div class="empty-state small"><strong>No users match this search</strong><p>Try another name or email address.</p></div>
      {/if}
    </section>
        <section class="panel platform-business-panel">
      <div class="panel-heading"><div><h3>Support tickets</h3><p>{supportTickets.length} latest support requests</p></div></div>
      {#if supportTickets.length}
        <div class="table-wrap"><table>
          <thead><tr><th>Business / requester</th><th>Subject</th><th>Message</th><th>Status</th><th>Action</th></tr></thead>
          <tbody>{#each supportTickets as ticket}
            <tr>
              <td>{ticket.business_name || ('Business #' + ticket.tenant_id)}<small class="sub-cell">{ticket.user_email || 'Unknown requester'}</small></td>
              <td class="strong">{ticket.subject}</td>
              <td>{ticket.message}</td>
              <td><span class="status-pill">{ticket.status}</span></td>
              <td><button class="btn compact" disabled={busyUserId === 'ticket-' + ticket.id} onclick={() => updateTicketStatus(ticket, ticket.status === 'closed' || ticket.status === 'resolved' ? 'open' : 'resolved')}>{ticket.status === 'closed' || ticket.status === 'resolved' ? 'Reopen' : 'Resolve'}</button></td>
            </tr>
          {/each}</tbody>
        </table></div>
      {:else}<div class="empty-state small"><strong>No support tickets</strong></div>{/if}
    </section>

    <section class="panel platform-users-panel">
      <div class="panel-heading"><div><h3>Security events</h3><p>Recent authentication and security activity</p></div></div>
      {#if securityEvents.length}
        <div class="table-wrap"><table>
          <thead><tr><th>Email</th><th>Event</th><th>IP address</th><th>Date</th></tr></thead>
          <tbody>{#each securityEvents as event}
            <tr><td class="strong">{event.email}</td><td>{event.event_type}</td><td>{event.ip_address || '—'}</td><td>{dateLabel(event.created_at)}</td></tr>
          {/each}</tbody>
        </table></div>
      {:else}<div class="empty-state small"><strong>No security events recorded yet</strong></div>{/if}
    </section>

    <section class="panel platform-users-panel">
      <div class="panel-heading"><div><h3>Platform announcements</h3><p>Publish notices for Inventra businesses</p></div></div>
      <form class="platform-announcement-form" onsubmit={createAnnouncement}>
        <input bind:value={announcementForm.title} maxlength="160" placeholder="Announcement title" required />
        <textarea bind:value={announcementForm.body} maxlength="5000" rows="3" placeholder="Write the announcement" required></textarea>
        <label><input type="checkbox" bind:checked={announcementForm.is_published} /> Publish immediately</label>
        <button class="btn" type="submit">Create announcement</button>
      </form>
      {#if announcements.length}
        <div class="table-wrap"><table>
          <thead><tr><th>Title</th><th>Message</th><th>Status</th><th>Action</th></tr></thead>
          <tbody>{#each announcements as item}
            <tr><td class="strong">{item.title}</td><td>{item.body}</td><td>{item.is_published ? 'Published' : 'Draft'}</td><td><button class="btn compact" onclick={() => toggleAnnouncement(item)}>{item.is_published ? 'Unpublish' : 'Publish'}</button></td></tr>
          {/each}</tbody>
        </table></div>
      {:else}<div class="empty-state small"><strong>No announcements created</strong></div>{/if}
    </section>
<p class="platform-admin-note">Platform controls are restricted to server-authorized administrators. Deactivating an account revokes its active sessions immediately.</p>
  {/if}
</section>
