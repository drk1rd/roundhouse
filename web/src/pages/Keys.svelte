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
  let secret = $state(null) // {name, key?, url?}: shown once
  let connecting = $state(null) // the application whose connection panel is open
  let connectMode = $state('off')
  let busy = $state(false)
  let copied = $state(false)
  let groupList = $state([])
  let tierList = $state([])

  async function load() {
    loading = true
    try {
      keys = (await api('/admin/api/keys')).data
      error = ''
      Promise.all([api('/admin/api/groups'), api('/admin/api/tiers')])
        .then(([g, t]) => { groupList = g.data; tierList = t.data })
        .catch(() => {})
    } catch (e) {
      error = e.message
    } finally {
      loading = false
    }
  }
  $effect(() => {
    load()
  })

  const blank = { name: '', models: '', tags: '', rpm: 0, tpm: 0, daily_budget_usd: 0, monthly_budget_usd: 0, budget_mode: 'hard', expires_at: '', disabled: false, allow_overrides: false, endpoint_mode: 'off', mcp_tools: '', group: '', tier: '' }
  const origin = location.origin
  const modes = [
    { id: 'off', title: 'Shared URL with an API key', text: 'Every application uses the same address and sends its own key. The default.' },
    { id: 'url_and_key', title: 'Private URL with an API key', text: 'The application gets its own address and must also send its key. A key for another application is refused on this URL.' },
    { id: 'url_only', title: 'Private URL only', text: 'The address itself is the credential, for tools that cannot send headers. Treat the URL like a password.' },
  ]
  const modeLabel = { off: 'Shared URL + key', url_and_key: 'Private URL + key', url_only: 'Private URL only' }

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
      mcp_tools: (k.mcp_tools || []).join(', '),
      group: k.group || '', tier: k.tier || '',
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
      mcp_tools: f.mcp_tools.split(',').map((s) => s.trim()).filter(Boolean),
      group: f.group,
      tier: f.tier,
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
        if (editing.endpoint_mode !== 'off') {
          const e2 = await api('/admin/api/keys/' + encodeURIComponent(r.name) + '/endpoint', { method: 'POST', body: { mode: editing.endpoint_mode } })
          secret = { ...secret, url: origin + e2.endpoint_path, mode: editing.endpoint_mode }
        }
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

  async function copy(text) {
    await navigator.clipboard.writeText(text)
    copied = text
    setTimeout(() => (copied = false), 1500)
  }

  function openConnect(k) {
    connecting = k
    connectMode = k.endpoint_mode || 'off'
  }

  async function applyConnect(regenerate = false) {
    const k = connecting
    if (regenerate && !confirm(`Make a new private URL for "${k.name}"? The current URL stops working immediately.`)) return
    if (connectMode === 'off' && k.endpoint_mode !== 'off' && !confirm(`Remove the private URL of "${k.name}"? Requests to it stop working immediately.`)) return
    busy = true
    try {
      const r = await api('/admin/api/keys/' + encodeURIComponent(k.name) + '/endpoint', { method: 'POST', body: { mode: connectMode, regenerate } })
      if (r.endpoint_path) secret = { name: k.name, url: origin + r.endpoint_path, mode: connectMode }
      connecting = null
      await load()
    } catch (e) {
      error = e.message
    } finally {
      busy = false
    }
  }

  const privateBase = (k) => `${origin}/e/${k.endpoint_hint || 'rhe_...'}/v1`

  const keyState = (k) => (k.disabled ? 'disabled' : k.expires_at && new Date(k.expires_at) < new Date() ? 'expired' : 'active')
</script>

<PageHeader title="Applications" description="One entry per application or tenant, each with its own API key and, if you want, its own private URL. Usage and cost are tracked per application.">
  <button class="btn primary" onclick={startCreate}><Icon name="plus" size={14} />New application</button>
</PageHeader>

{#if error}<div class="error-box" role="alert"><Icon name="alert" />{error}</div>{/if}

{#if secret}
  <section class="card secret" role="alert">
    <div class="row"><span class="status good">{secret.key ? 'Application created' : 'Private URL created'}</span><span class="faint">{secret.name}</span></div>
    <p class="muted small">Copy {secret.key && secret.url ? 'both' : 'it'} now. {secret.key && secret.url ? 'They are' : 'It is'} not shown again.</p>
    {#if secret.key}
      <div class="secret-label">API key</div>
      <div class="secret-row"><code class="key">{secret.key}</code><button class="btn" onclick={() => copy(secret.key)}><Icon name="copy" size={14} />{copied === secret.key ? 'Copied' : 'Copy'}</button></div>
    {/if}
    {#if secret.url}
      <div class="secret-label">Private URL ({modeLabel[secret.mode]})</div>
      <div class="secret-row"><code class="key">{secret.url}</code><button class="btn" onclick={() => copy(secret.url)}><Icon name="copy" size={14} />{copied === secret.url ? 'Copied' : 'Copy'}</button></div>
    {/if}
    <div><button class="btn ghost sm" onclick={() => (secret = null)}>I have stored {secret.key && secret.url ? 'them' : 'it'}</button></div>
  </section>
{/if}

<section class="card" class:loading>
  <div class="table-wrap">
    <table>
      <thead><tr><th>Application</th><th>Status</th><th>Connects with</th><th>Models</th><th>Limits</th><th>Spend</th><th></th></tr></thead>
      <tbody>
        {#each keys as k (k.name)}
          <tr>
            <td>
              <div class="name">{k.name}</div>
              <div class="faint mono">{k.source === 'config' ? 'config file' : k.prefix}</div>
              {#if k.group || k.tier}<div class="faint small">{[k.group, k.tier && k.tier + ' tier'].filter(Boolean).join(', ')}</div>{/if}
              {#if Object.keys(k.tags || {}).length}<div class="tags">{#each Object.entries(k.tags) as [a, b]}<span class="tag">{a}={b}</span>{/each}</div>{/if}
            </td>
            <td><Status state={keyState(k)} />{#if k.expires_at}<div class="faint small">expires {when(k.expires_at)}</div>{/if}</td>
            <td class="small">
              <div>{modeLabel[k.endpoint_mode || 'off']}</div>
              {#if k.endpoint_hint}<div class="faint mono">/e/{k.endpoint_hint}</div>{/if}
            </td>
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
                <button class="btn sm" onclick={() => openConnect(k)}>Connect</button>
                <button class="btn sm" onclick={() => startEdit(k)}>Edit</button>
                <button class="btn sm" onclick={() => rotate(k)}>Rotate</button>
                <button class="btn sm danger" onclick={() => revoke(k)}>Revoke</button>
              {/if}
              <a class="btn ghost sm" href="#/requests" onclick={() => sessionStorage.setItem('rh.filter.key', k.name)}>Requests</a>
            </div></td>
          </tr>
        {:else}
          <tr><td colspan="7" class="empty">No applications yet. Create one for each application or team that will call Roundhouse.</td></tr>
        {/each}
      </tbody>
    </table>
  </div>
</section>

{#if editing}
  <div class="backdrop" onclick={() => (editing = null)} role="presentation"></div>
  <form class="panel" onsubmit={save} aria-label={editing.mode === 'create' ? 'New application' : 'Edit application'}>
    <div class="panel-head">
      <h2>{editing.mode === 'create' ? 'New application' : `Edit ${editing.original}`}</h2>
      <button type="button" class="btn ghost sm" onclick={() => (editing = null)} aria-label="Close"><Icon name="close" size={14} /></button>
    </div>
    <div class="panel-body">
      <label class="field">Name<input class="input" bind:value={editing.name} required maxlength="100" pattern="[^\/\?#%\s]+" title="No spaces, /, ?, # or %" placeholder="billing-service" /></label>
      {#if editing.mode === 'create'}
        <fieldset class="modes">
          <legend>How it connects</legend>
          {#each modes as m}
            <label class="mode" class:on={editing.endpoint_mode === m.id}>
              <input type="radio" name="create-mode" value={m.id} bind:group={editing.endpoint_mode} />
              <span><strong>{m.title}</strong><span class="faint small">{m.text}</span></span>
            </label>
          {/each}
        </fieldset>
      {/if}
      <div class="two">
        <label class="field">Team or customer <span class="hint">Its limits and budget apply too</span>
          <select class="input" bind:value={editing.group}><option value="">None</option>{#each groupList as g}<option value={g.name}>{g.name} ({g.kind}{g.parent ? ', ' + g.parent : ''})</option>{/each}</select>
        </label>
        <label class="field">Tier <span class="hint">Fills limits left at zero</span>
          <select class="input" bind:value={editing.tier}><option value="">None</option>{#each tierList as t}<option value={t.name}>{t.name}</option>{/each}</select>
        </label>
      </div>
      <label class="field">Allowed models <span class="hint">Comma-separated globs, such as smart, openrouter/*. Empty allows all.</span><input class="input" bind:value={editing.models} /></label>
      <label class="field">Allowed MCP tools <span class="hint">Comma-separated globs on server__tool, such as github__get_*. Empty allows every tool.</span><input class="input mono" bind:value={editing.mcp_tools} placeholder="github__*, search__query" /></label>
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
        <button class="btn primary" disabled={busy}>{editing.mode === 'create' ? 'Create application' : 'Save changes'}</button>
        <button type="button" class="btn" onclick={() => (editing = null)}>Cancel</button>
      </div>
    </div>
  </form>
{/if}

{#if connecting}
  <div class="backdrop" onclick={() => (connecting = null)} role="presentation"></div>
  <aside class="panel" aria-label="Connect {connecting.name}">
    <div class="panel-head">
      <div><h2>Connect {connecting.name}</h2><div class="faint small">Choose how this application reaches Roundhouse.</div></div>
      <button class="btn ghost sm" onclick={() => (connecting = null)} aria-label="Close"><Icon name="close" size={14} /></button>
    </div>
    <div class="panel-body">
      <fieldset class="modes">
        <legend class="sr-only">Connection</legend>
        {#each modes as m}
          <label class="mode" class:on={connectMode === m.id}>
            <input type="radio" name="connect-mode" value={m.id} bind:group={connectMode} />
            <span><strong>{m.title}</strong><span class="faint small">{m.text}</span></span>
          </label>
        {/each}
      </fieldset>

      <div>
        <h3 class="section-title">Client settings</h3>
        {#if connectMode === 'off'}
          <pre class="snippet">base_url = "{origin}/v1"
api_key  = "{connecting.prefix}"   # this application's key</pre>
          <p class="faint small">Anthropic clients and Claude Code: base URL <code>{origin}</code> with the same key.</p>
        {:else}
          <pre class="snippet">base_url = "{privateBase(connecting)}"
{connectMode === 'url_and_key' ? `api_key  = "${connecting.prefix}"   # this application's key` : 'api_key  = "unused"   # any value; the URL is the credential'}</pre>
          <p class="faint small">
            {#if connecting.endpoint_mode === 'off'}A private URL is created when you save, and shown once.
            {:else}The full URL was shown once when it was created. Make a new one if it was lost.{/if}
            Anthropic clients use the same URL without <code>/v1</code>.
          </p>
        {/if}
      </div>

      <div class="row">
        <button class="btn primary" disabled={busy || connectMode === connecting.endpoint_mode} onclick={() => applyConnect(false)}>
          {connecting.endpoint_mode === 'off' && connectMode !== 'off' ? 'Create private URL' : 'Save'}
        </button>
        {#if connecting.endpoint_mode !== 'off' && connectMode !== 'off'}
          <button class="btn" disabled={busy} onclick={() => applyConnect(true)}>Make a new URL</button>
        {/if}
        <button class="btn ghost" onclick={() => (connecting = null)}>Cancel</button>
      </div>
      <p class="faint small">Whichever you choose, requests are counted against {connecting.name}, with its limits, budgets and tags.</p>
    </div>
  </aside>
{/if}

<style>
  .modes { border: 0; padding: 0; margin: 0; display: flex; flex-direction: column; gap: 8px; }
  .modes legend { font-size: 12px; color: var(--text-secondary); margin-bottom: 6px; padding: 0; }
  .mode { display: grid; grid-template-columns: 18px minmax(0, 1fr); gap: 8px; align-items: start; padding: 10px 12px; border: 1px solid var(--border-strong); border-radius: var(--radius); cursor: pointer; background: var(--surface-2); }
  .mode.on { border-color: var(--accent); background: var(--accent-soft); }
  .mode input { margin: 2px 0 0; accent-color: var(--accent); }
  .mode span { display: flex; flex-direction: column; gap: 3px; }
  .mode strong { font-weight: 600; color: var(--text-strong); font-size: 13px; }
  .snippet { margin: 0 0 8px; padding: 10px 12px; font-family: var(--mono); font-size: 12px; line-height: 1.6; background: var(--page); border: 1px solid var(--border); border-radius: var(--radius); white-space: pre-wrap; overflow-wrap: anywhere; color: var(--text-primary); }
  code { font-family: var(--mono); font-size: 12px; color: var(--text-secondary); }
  .secret-label { font-size: 12px; color: var(--text-tertiary); margin-bottom: -4px; }
  .sr-only { position: absolute; width: 1px; height: 1px; overflow: hidden; clip: rect(0 0 0 0); }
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
