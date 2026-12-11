<script>
  import { api } from '../lib/api.js'
  import PageHeader from '../lib/PageHeader.svelte'
  import Icon from '../lib/Icon.svelte'

  let list = $state([])
  let next = $state(null)
  let error = $state('')
  let loading = $state(true)
  let filters = $state({ actor: '', action: '' })
  let open = $state(null)

  async function load(more = false) {
    loading = true
    try {
      const q = new URLSearchParams()
      if (filters.actor.trim()) q.set('actor', filters.actor.trim())
      if (filters.action.trim()) q.set('action', filters.action.trim())
      if (more && next) q.set('before', next)
      const r = await api('/admin/api/audit?' + q)
      list = more ? [...list, ...r.data] : r.data
      next = r.next || null
      error = ''
    } catch (e) {
      error = e.message
    } finally {
      loading = false
    }
  }
  load()

  const when = (t) => new Date(t).toLocaleString()
  const ok = (s) => (s < 300 ? 'good' : s < 500 ? 'warning' : 'critical')
</script>

<PageHeader title="Audit log" description="Every change made through the console or the admin API, and every sign-in. Secrets in request bodies are not kept.">
  <button class="btn" onclick={() => load()}><Icon name="refresh" size={14} />Refresh</button>
</PageHeader>

{#if error}<div class="error-box" role="alert"><Icon name="alert" />{error}</div>{/if}

<form class="card filters" onsubmit={(e) => { e.preventDefault(); load() }}>
  <label class="field">Who<input class="input" bind:value={filters.actor} placeholder="email, or admin token" /></label>
  <label class="field">Action contains<input class="input" bind:value={filters.action} placeholder="keys, sso.login, DELETE" /></label>
  <button class="btn primary"><Icon name="search" size={14} />Apply</button>
</form>

<section class="card" class:loading>
  <div class="table-wrap">
    <table>
      <thead><tr><th>When</th><th>Who</th><th>Role</th><th>Action</th><th>Result</th><th>From</th></tr></thead>
      <tbody>
        {#each list as a (a.id)}
          <tr class="click" tabindex="0" onclick={() => (open = open === a.id ? null : a.id)} onkeydown={(e) => e.key === 'Enter' && (open = open === a.id ? null : a.id)}>
            <td class="small faint nowrap">{when(a.at)}</td>
            <td><strong>{a.actor}</strong> <span class="faint small">{a.via === 'sso' ? 'SSO' : 'token'}</span></td>
            <td class="small">{a.role}</td>
            <td class="mono small">{a.action}</td>
            <td><span class="status {ok(a.status)} small">{a.status}</span></td>
            <td class="mono small faint">{a.ip}</td>
          </tr>
          {#if open === a.id && a.detail}
            <tr><td colspan="6"><pre class="detail">{JSON.stringify(a.detail, null, 2)}</pre></td></tr>
          {/if}
        {:else}
          <tr><td colspan="6" class="empty">{loading ? 'Loading' : 'Nothing recorded yet.'}</td></tr>
        {/each}
      </tbody>
    </table>
  </div>
  {#if next}<div class="more"><button class="btn" onclick={() => load(true)} disabled={loading}>Load older</button></div>{/if}
</section>

<style>
  .filters { display: flex; gap: 10px; align-items: flex-end; flex-wrap: wrap; padding: 12px 14px; margin-bottom: 12px; }
  .detail { margin: 0; padding: 10px 12px; background: var(--surface-2); border: 1px solid var(--border); border-radius: var(--radius); font-family: var(--mono); font-size: 12px; white-space: pre-wrap; overflow-wrap: anywhere; max-height: 320px; overflow: auto; }
  .nowrap { white-space: nowrap; }
  .more { display: flex; justify-content: center; padding: 12px; }
</style>
