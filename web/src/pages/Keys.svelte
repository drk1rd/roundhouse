<script>
  import { api } from '../lib/api.js'
  import { num, usd, when } from '../lib/format.js'
  import Status from '../lib/Status.svelte'
  import Meter from '../lib/Meter.svelte'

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

  const blank = { name: '', models: '', tags: '', rpm: 0, tpm: 0, daily_budget_usd: 0, monthly_budget_usd: 0, budget_mode: 'hard', expires_at: '', disabled: false }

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

<div class="row between">
  <h1>Keys</h1>
  <button class="primary" onclick={startCreate}>New key</button>
</div>
<p class="muted">One key per application. Keys from the config file are shown but can only be changed there.</p>

{#if error}<div class="error-box" role="alert">{error}</div>{/if}

{#if secret}
  <section class="card secret" role="alert">
    <h2>Key for “{secret.name}”</h2>
    <p>Copy it now: it is not shown again.</p>
    <div class="row"><code class="key">{secret.key}</code><button onclick={copy}>{copied ? 'Copied' : 'Copy'}</button></div>
    <button class="dismiss" onclick={() => (secret = null)}>I have stored it</button>
  </section>
{/if}

<section class="card" class:loading>
  <div class="table-wrap">
    <table>
      <thead><tr><th>Name</th><th>Status</th><th>Models</th><th>Limits</th><th>Spend</th><th></th></tr></thead>
      <tbody>
        {#each keys as k (k.name)}
          <tr>
            <td>
              <strong class="nowrap">{k.name}</strong>
              <div class="muted small nowrap mono">{k.source === 'config' ? 'config file' : k.prefix}</div>
              {#if Object.keys(k.tags || {}).length}<div class="muted small">{Object.entries(k.tags).map(([a, b]) => `${a}=${b}`).join(', ')}</div>{/if}
            </td>
            <td><Status state={keyState(k)} />{#if k.expires_at}<div class="muted small">expires {when(k.expires_at)}</div>{/if}</td>
            <td class="small">{k.models?.length ? k.models.join(', ') : 'all'}</td>
            <td class="small">
              {k.limits.rpm ? `${num(k.limits.rpm)} req/min` : ''}{k.limits.rpm && k.limits.tpm ? ' · ' : ''}{k.limits.tpm ? `${num(k.limits.tpm)} tokens/min` : ''}
              {#if !k.limits.rpm && !k.limits.tpm}<span class="muted">no rate limit</span>{/if}
              {#if k.limits.daily_budget_usd || k.limits.monthly_budget_usd}<div class="muted">{k.limits.budget_mode} budget</div>{/if}
            </td>
            <td><div class="spend">
              {#if k.limits.daily_budget_usd}<Meter label="Today" used={k.spend.today_usd} limit={k.limits.daily_budget_usd} />{/if}
              {#if k.limits.monthly_budget_usd}<Meter label="This month" used={k.spend.this_month_usd} limit={k.limits.monthly_budget_usd} />{/if}
              {#if !k.limits.daily_budget_usd && !k.limits.monthly_budget_usd}
                <div><span class="num">{usd(k.spend.today_usd)}</span> <span class="muted small">today</span></div>
                <div><span class="num">{usd(k.spend.this_month_usd)}</span> <span class="muted small">this month</span></div>
              {/if}
            </div></td>
            <td><div class="actions">
              {#if k.source === 'db'}
                <button onclick={() => startEdit(k)}>Edit</button>
                <button onclick={() => rotate(k)}>Rotate</button>
                <button class="danger" onclick={() => revoke(k)}>Revoke</button>
              {/if}
              <a href="#/requests" onclick={() => sessionStorage.setItem('rh.filter.key', k.name)} class="small">Requests</a>
            </div></td>
          </tr>
        {:else}
          <tr><td colspan="6" class="muted">No keys yet. Create one for each application that will call Roundhouse.</td></tr>
        {/each}
      </tbody>
    </table>
  </div>
</section>

{#if editing}
  <div class="backdrop" onclick={() => (editing = null)} role="presentation"></div>
  <form class="panel card" onsubmit={save} aria-label="{editing.mode === 'create' ? 'New key' : 'Edit key'}">
    <h2>{editing.mode === 'create' ? 'New key' : `Edit “${editing.original}”`}</h2>
    <label class="field">Name<input bind:value={editing.name} required maxlength="100" pattern="[^\/\?#%\s]+" title="No spaces, /, ?, # or %" /></label>
    <label class="field">Allowed models <span>comma-separated globs, e.g. smart, openrouter/*; empty for all</span><input bind:value={editing.models} /></label>
    <label class="field">Tags <span>key=value, comma-separated; added to all this key's usage</span><input bind:value={editing.tags} placeholder="team=payments, env=prod" /></label>
    <div class="two">
      <label class="field">Requests per minute <span>0 = unlimited</span><input type="number" min="0" bind:value={editing.rpm} /></label>
      <label class="field">Tokens per minute <span>0 = unlimited</span><input type="number" min="0" bind:value={editing.tpm} /></label>
      <label class="field">Daily budget, USD <span>0 = none</span><input type="number" min="0" step="any" bind:value={editing.daily_budget_usd} /></label>
      <label class="field">Monthly budget, USD <span>0 = none</span><input type="number" min="0" step="any" bind:value={editing.monthly_budget_usd} /></label>
    </div>
    <label class="field">When a budget is spent
      <select bind:value={editing.budget_mode}>
        <option value="hard">Refuse requests (hard)</option>
        <option value="soft">Allow, with a warning header (soft)</option>
      </select>
    </label>
    <label class="field">Expires <span>optional</span><input type="datetime-local" bind:value={editing.expires_at} /></label>
    <label class="check"><input type="checkbox" bind:checked={editing.disabled} /> Disabled</label>
    <div class="row">
      <button class="primary" disabled={busy}>{editing.mode === 'create' ? 'Create key' : 'Save'}</button>
      <button type="button" onclick={() => (editing = null)}>Cancel</button>
    </div>
  </form>
{/if}

<style>
  .between { justify-content: space-between; }
  section { margin: 12px 0 16px; }
  .secret { border-color: var(--status-good); }
  .key { font-family: ui-monospace, SFMono-Regular, Menlo, monospace; background: var(--surface-2); padding: 6px 8px; border-radius: 6px; overflow-wrap: anywhere; }
  .dismiss { margin-top: 10px; }
  .spend { display: flex; flex-direction: column; gap: 6px; min-width: 190px; }
  .nowrap { white-space: nowrap; }
  .mono { font-family: ui-monospace, SFMono-Regular, Menlo, monospace; font-size: 11px; }
  .actions { display: flex; flex-wrap: wrap; gap: 4px; align-items: center; min-width: 150px; }
  .actions button { padding: 3px 8px; }
  .backdrop { position: fixed; inset: 0; background: rgba(0, 0, 0, 0.25); z-index: 20; }
  .panel { position: fixed; top: 0; right: 0; bottom: 0; width: min(460px, 100vw); overflow-y: auto; z-index: 21; border-radius: 0; display: flex; flex-direction: column; gap: 12px; }
  .field span { font-size: 11px; }
  .two { display: grid; grid-template-columns: 1fr 1fr; gap: 12px; }
  .check { display: flex; gap: 6px; align-items: center; }
</style>
