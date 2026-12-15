<script>
  import { onMount } from 'svelte';

  export let apiBase = '';
  export let token = '';

  let overview = null;
  let businesses = [];
  let users = [];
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
      const [summary, businessRows, userRows] = await Promise.all([
        request('/platform/overview'),
        request('/platform/businesses'),
        request('/platform/users')
      ]);
      overview = summary;
      businesses = businessRows || [];
      users = userRows || [];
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

  const dateLabel = value => value ? new Date(value).toLocaleDateString('en-KE', { day: 'numeric', month: 'short', year: 'numeric' }) : '—';

  onMount(load);
</script>

<section class="platform-admin">
  <div class="page-heading">
    <div>
      <span class="eyebrow">NEXORA · PLATFORM CONTROL</span>
      <h1>Platform administration</h1>
      <p>Monitor every Inventra business and manage registered user access.</p>
    </div>
    <button class="btn secondary" onclick={load} disabled={loading}>↻ {loading ? 'Refreshing…' : 'Refresh data'}</button>
  </div>

  {#if error}<div class="alert error">{error}</div>{/if}

  {#if loading && !overview}
    <section class="panel platform-loading">Loading platform data…</section>
  {:else}
    <section class="metric-grid platform-metrics">
      <article class="metric-card"><div class="metric-top"><span>Registered businesses</span><span class="metric-icon blue">⌂</span></div><strong>{overview?.businesses ?? 0}</strong><small>All workspaces on Inventra</small></article>
      <article class="metric-card"><div class="metric-top"><span>Total users</span><span class="metric-icon violet">♙</span></div><strong>{overview?.users ?? 0}</strong><small>Registered accounts</small></article>
      <article class="metric-card"><div class="metric-top"><span>Active users</span><span class="metric-icon green">✓</span></div><strong>{overview?.active_users ?? 0}</strong><small>Accounts allowed to sign in</small></article>
      <article class="metric-card"><div class="metric-top"><span>Inactive users</span><span class="metric-icon orange">!</span></div><strong>{overview?.inactive_users ?? 0}</strong><small>Accounts currently disabled</small></article>
    </section>

    <section class="panel platform-business-panel">
      <div class="panel-heading">
        <div><h3>All businesses</h3><p>{businesses.length} registered workspaces</p></div>
      </div>
      {#if businesses.length}
        <div class="table-wrap"><table>
          <thead><tr><th>Business</th><th>Workspace ID</th><th>Members</th><th>Owners</th><th>Created</th></tr></thead>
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
    <p class="platform-admin-note">Platform controls are restricted to server-authorized administrators. Deactivating an account revokes its active sessions immediately.</p>
  {/if}
</section>
