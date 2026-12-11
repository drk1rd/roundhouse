<script>
  import { api } from '../lib/api.js'
  import { num, usd, when } from '../lib/format.js'
  import PageHeader from '../lib/PageHeader.svelte'
  import Status from '../lib/Status.svelte'
  import Meter from '../lib/Meter.svelte'
  import Icon from '../lib/Icon.svelte'

  let keys = $state([])
  let error = $state('')
  let loading = $state(true)
  let editing = $state(null) // null | {mode: 'create'|'edit', ...form}
  let secret = $state(null) // {name, key, note}
  let busy = $state(false)
  let copied = $state(false)

  async function load() {
    loading = true
    try {
      keys = (await api('/admin/api/keys')).data
      error = ''
    } catch (e) {
      error = e.message
    } finally {
      loading = false
    }
  }
  $effect(() => {
    load()
  })

  const blank = { name: '', models: '', tags: '', rpm: 0, tpm: 0, daily_budget_usd: 0, monthly_budget_usd: 0, budget_mode: 'hard', expires_at: '', disabled: false, allow_overrides: false }

  function startCreate() {
    editing = { mode: 'create', ...blank }
  }
  function startEdit(k) {
    editing = {
      mode: 'edit', original: k.name, name: k.name,
      models: (k.models || []).join(', '),
      tags: Object.entries(k.tags || {}).map(([a, b]) => `${a}=${b}`).join(', '),
      rpm: k.limits.rpm, tpm: k.limits.tpm,
      daily_budget_usd: k.limits.daily_budget_usd || 0, monthly_budget_usd: k.limits.monthly_budget_usd || 0,
      budget_mode: k.limits.budget_mode, expires_at: k.expires_at ? k.expires_at.slice(0, 16) : '', disabled: k.disabled,
      allow_overrides: !!k.allow_overrides,
    }
  }

  function spec(f) {
    const tags = {}
    for (const part of f.tags.split(',')) {
      const [k, ...v] = part.split('=')
      if (k.trim()) tags[k.trim()] = v.join('=').trim()
    }
    return {
      name: f.name.trim(),
      models: f.models.split(',').map((s) => s.trim()).filter(Boolean),
      tags,
      rpm: +f.rpm || 0,
      tpm: +f.tpm || 0,
      daily_budget_usd: +f.daily_budget_usd || 0,
      monthly_budget_usd: +f.monthly_budget_usd || 0,
      budget_mode: f.budget_mode,
      ...(f.expires_at ? { expires_at: new Date(f.expires_at).toISOString() } : {}),
      disabled: f.disabled,
      allow_overrides: f.allow_overrides,
    }
  }

  async function save(e) {
    e.preventDefault()
    busy = true
    error = ''
    try {
      if (editing.mode === 'create') {
        const r = await api('/admin/api/keys', { method: 'POST', body: spec(editing) })
        secret = { name: r.name, key: r.key }
      } else {
        await api('/admin/api/keys/' + encodeURIComponent(editing.original), { method: 'PATCH', body: spec(editing) })
      }
      editing = null
      await load()
    } catch (e) {
      error = e.message
    } finally {
      busy = false
    }
  }

  async function rotate(k) {
    const grace = prompt(
      `Rotate "${k.name}"? A new secret is created.\n\nHow long should the old secret keep working? ` +
        `Enter a duration such as 24h, or 0 to stop it now.`, '24h')
    if (grace === null) return
    try {
      const r = await api('/admin/api/keys/' + encodeURIComponent(k.name) + '/rotate', { method: 'POST', body: grace === '0' ? {} : { grace_period: grace } })
      secret = { name: r.name, key: r.key }
      await load()
    } catch (e) {
      error = e.message
    }
  }

  async function revoke(k) {
    if (!confirm(`Revoke "${k.name}"? Applications using it stop working immediately. This cannot be undone (you can create a new key with the same name).`)) return
    try {
      await api('/admin/api/keys/' + encodeURIComponent(k.name), { method: 'DELETE' })
      await load()
    } catch (e) {
      error = e.message
    }
  }

  async function copy() {
    await navigator.clipboard.writeText(secret.key)
    copied = true
    setTimeout(() => (copied = false), 1500)
  }

  const keyState = (k) => (k.disabled ? 'disabled' : k.expires_at && new Date(k.expires_at) < new Date() ? 'expired' : 'active')
</script>

<PageHeader title="API keys" description="One virtual key per application. Keys from the config file are listed but can only be changed there.">
  <button class="btn primary" onclick={startCreate}><Icon name="plus" size={14} />New key</button>
</PageHeader>

{#if error}<div class="error-box" role="alert"><Icon name="alert" />{error}</div>{/if}

{#if secret}
  <section class="card secret" role="alert">
    <div class="row"><span class="status good">Key created</span><span class="faint">{secret.name}</span></div>
    <p class="muted small">Copy it now. It is not shown again.</p>
    <div class="secret-row"><code class="key">{secret.key}</code><button class="btn" onclick={copy}><Icon name="copy" size={14} />{copied ? 'Copied' : 'Copy'}</button></div>
    <div><button class="btn ghost sm" onclick={() => (secret = null)}>I have stored it</button></div>
  </section>
{/if}

<section class="card" class:loading>
  <div class="table-wrap">
    <table>
      <thead><tr><th>Application</th><th>Status</th><th>Models</th><th>Limits</th><th>Spend</th><th></th></tr></thead>
      <tbody>
        {#each keys as k (k.name)}
          <tr>
            <td>
              <div class="name">{k.name}</div>
              <div class="faint mono">{k.source === 'config' ? 'config file' : k.prefix}</div>
              {#if Object.keys(k.tags || {}).length}<div class="tags">{#each Object.entries(k.tags) as [a, b]}<span class="tag">{a}={b}</span>{/each}</div>{/if}
            </td>
            <td><Status state={keyState(k)} />{#if k.expires_at}<div class="faint small">expires {when(k.expires_at)}</div>{/if}</td>
            <td class="small">{k.models?.length ? k.models.join(', ') : 'All models'}</td>
            <td class="small">
              {#if k.limits.rpm}<div>{num(k.limits.rpm)} req/min</div>{/if}
              {#if k.limits.tpm}<div>{num(k.limits.tpm)} tokens/min</div>{/if}
              {#if !k.limits.rpm && !k.limits.tpm}<div class="faint">No rate limit</div>{/if}
              {#if k.limits.daily_budget_usd || k.limits.monthly_budget_usd}<div class="faint">{k.limits.budget_mode === 'soft' ? 'Soft' : 'Hard'} budget</div>{/if}
            </td>
            <td><div class="spend">
              {#if k.limits.daily_budget_usd}<Meter label="Today" used={k.spend.today_usd} limit={k.limits.daily_budget_usd} />{/if}
              {#if k.limits.monthly_budget_usd}<Meter label="This month" used={k.spend.this_month_usd} limit={k.limits.monthly_budget_usd} />{/if}
              {#if !k.limits.daily_budget_usd && !k.limits.monthly_budget_usd}
                <div class="small"><span class="num">{usd(k.spend.today_usd)}</span> <span class="faint">today</span></div>
                <div class="small"><span class="num">{usd(k.spend.this_month_usd)}</span> <span class="faint">this month</span></div>
              {/if}
            </div></td>
            <td><div class="actions">
              {#if k.source === 'db'}
                <button class="btn sm" onclick={() => startEdit(k)}>Edit</button>
                <button class="btn sm" onclick={() => rotate(k)}>Rotate</button>
                <button class="btn sm danger" onclick={() => revoke(k)}>Revoke</button>
              {/if}
              <a class="btn ghost sm" href="#/requests" onclick={() => sessionStorage.setItem('rh.filter.key', k.name)}>Requests</a>
            </div></td>
          </tr>
        {:else}
          <tr><td colspan="6" class="empty">No keys yet. Create one for each application that will call Roundhouse.</td></tr>
        {/each}
      </tbody>
    </table>
  </div>
</section>

{#if editing}
  <div class="backdrop" onclick={() => (editing = null)} role="presentation"></div>
  <form class="panel" onsubmit={save} aria-label={editing.mode === 'create' ? 'New key' : 'Edit key'}>
    <div class="panel-head">
      <h2>{editing.mode === 'create' ? 'New key' : `Edit ${editing.original}`}</h2>
      <button type="button" class="btn ghost sm" onclick={() => (editing = null)} aria-label="Close"><Icon name="close" size={14} /></button>
    </div>
    <div class="panel-body">
      <label class="field">Name<input class="input" bind:value={editing.name} required maxlength="100" pattern="[^\/\?#%\s]+" title="No spaces, /, ?, # or %" /></label>
      <label class="field">Allowed models <span class="hint">Comma-separated globs, such as smart, openrouter/*. Empty allows all.</span><input class="input" bind:value={editing.models} /></label>
      <label class="field">Tags <span class="hint">key=value pairs added to all of this key's usage.</span><input class="input" bind:value={editing.tags} placeholder="team=payments, env=prod" /></label>
      <div class="two">
        <label class="field">Requests per minute<input class="input" type="number" min="0" bind:value={editing.rpm} /></label>
        <label class="field">Tokens per minute<input class="input" type="number" min="0" bind:value={editing.tpm} /></label>
        <label class="field">Daily budget, USD<input class="input" type="number" min="0" step="any" bind:value={editing.daily_budget_usd} /></label>
        <label class="field">Monthly budget, USD<input class="input" type="number" min="0" step="any" bind:value={editing.monthly_budget_usd} /></label>
      </div>
      <p class="faint small" style="margin:-6px 0 0">Zero means no limit.</p>
      <label class="field">When a budget is spent
        <select class="input" bind:value={editing.budget_mode}>
          <option value="hard">Refuse requests</option>
          <option value="soft">Allow, with a warning header</option>
        </select>
      </label>
      <label class="field">Expires <span class="hint">Optional</span><input class="input" type="datetime-local" bind:value={editing.expires_at} /></label>
      <label class="check"><input type="checkbox" bind:checked={editing.allow_overrides} />Allow routing overrides per request (X-Gateway-Route, X-Gateway-No-Fallback)</label>
      <label class="check"><input type="checkbox" bind:checked={editing.disabled} />Disabled</label>
      <div class="row">
        <button class="btn primary" disabled={busy}>{editing.mode === 'create' ? 'Create key' : 'Save changes'}</button>
        <button type="button" class="btn" onclick={() => (editing = null)}>Cancel</button>
      </div>
    </div>
  </form>
{/if}

<style>
  .secret { padding: 14px 16px; margin-bottom: 12px; display: flex; flex-direction: column; gap: 10px; border-left: 3px solid var(--status-good); }
  .secret p { margin: 0; }
  .secret-row { display: flex; gap: 8px; align-items: center; flex-wrap: wrap; }
  .key { font-family: var(--mono); font-size: 12.5px; background: var(--page); border: 1px solid var(--border-strong); padding: 5px 8px; border-radius: var(--radius); overflow-wrap: anywhere; color: var(--text-strong); }
  .name { font-weight: 600; color: var(--text-strong); }
  td { padding-top: 8px; padding-bottom: 8px; }
  .tags { display: flex; gap: 4px; flex-wrap: wrap; margin-top: 5px; }
  .spend { display: flex; flex-direction: column; gap: 8px; min-width: 190px; }
  .actions { display: flex; flex-wrap: wrap; gap: 6px; justify-content: flex-end; }
  .two { display: grid; grid-template-columns: 1fr 1fr; gap: 12px; }
</style>
