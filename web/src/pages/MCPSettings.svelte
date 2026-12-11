<script>
  import { api } from '../lib/api.js'
  import PageHeader from '../lib/PageHeader.svelte'
  import Icon from '../lib/Icon.svelte'

  let list = $state([])
  let canEdit = $state(false)
  let canStore = $state(false)
  let error = $state('')
  let loading = $state(true)
  let busy = $state(false)
  let form = $state(null)
  let formTest = $state(null)
  let refreshing = $state({})

  async function load(refresh = false) {
    loading = true
    try {
      const r = await api('/admin/api/settings/mcp' + (refresh ? '?refresh=1' : ''))
      list = r.data
      canEdit = r.can_edit
      canStore = r.can_store_secrets
      error = ''
    } catch (e) {
      error = e.message
    } finally {
      loading = false
    }
  }
  load(true)

  function startAdd() {
    formTest = null
    form = { create: true, name: '', url: '', headers: [{ name: 'Authorization', value: '' }], tools: '' }
  }
  function startEdit(s) {
    formTest = null
    form = { create: false, name: s.name, url: s.url, headers: [], keepHeaders: true, hints: s.headers, tools: (s.allowed_tools || []).join(', ') }
  }

  function body(f) {
    const b = { url: f.url.trim(), tools: f.tools.split(',').map((x) => x.trim()).filter(Boolean) }
    if (f.create || !f.keepHeaders) {
      const h = {}
      for (const x of f.headers) if (x.name.trim() && x.value) h[x.name.trim()] = x.value
      b.headers = h
    }
    return b
  }

  async function testForm() {
    formTest = { running: true }
    try {
      formTest = await api('/admin/api/settings/test-mcp', { method: 'POST', body: body({ ...form, keepHeaders: false }) })
    } catch (e) {
      formTest = { ok: false, error: e.message }
    }
  }

  async function save(e) {
    e.preventDefault()
    busy = true
    try {
      if (form.create) {
        await api('/admin/api/settings/mcp', { method: 'POST', body: { name: form.name.trim(), ...body(form) } })
      } else {
        await api('/admin/api/settings/mcp/' + encodeURIComponent(form.name), { method: 'PUT', body: body(form) })
      }
      form = null
      await load(true)
    } catch (err) {
      formTest = { ok: false, error: err.message }
    } finally {
      busy = false
    }
  }

  async function refresh(s) {
    refreshing = { ...refreshing, [s.name]: true }
    try {
      await api('/admin/api/settings/mcp/' + encodeURIComponent(s.name) + '/refresh', { method: 'POST' })
      await load()
    } catch (e) {
      error = e.message
    } finally {
      refreshing = { ...refreshing, [s.name]: false }
    }
  }

  async function remove(s) {
    if (!confirm(`Remove the MCP server "${s.name}"? Applications lose its tools at once.`)) return
    try {
      await api('/admin/api/settings/mcp/' + encodeURIComponent(s.name), { method: 'DELETE' })
      await load()
    } catch (e) {
      error = e.message
    }
  }

  const endpoint = location.origin + '/mcp'
</script>

<PageHeader title="MCP servers" description="Tool servers your applications reach through one MCP endpoint. Roundhouse adds each server's credentials, lists only the tools an application may use, and records every call.">
  {#if canEdit}<button class="btn primary" onclick={startAdd} disabled={!canStore}><Icon name="plus" size={14} />Add MCP server</button>{/if}
</PageHeader>

{#if error}<div class="error-box" role="alert"><Icon name="alert" />{error}</div>{/if}
<div class="notice info"><Icon name="key" size={14} /><span>Applications connect to <code>{endpoint}</code> with their own API key (or at <code>&lt;private URL&gt;/mcp</code>). Tools are named <code>server__tool</code>; limit them per application under Applications.</span></div>
{#if !loading && !canEdit}
  <div class="notice"><Icon name="alert" size={14} />MCP servers are read-only here because no database is configured. Add them under <code>mcp_servers</code> in the config file, or set <code>database.url</code>.</div>
{/if}

<section class="card" class:loading>
  <div class="table-wrap">
    <table>
      <thead><tr><th>Server</th><th>Address</th><th>Credentials</th><th>Tools</th><th>Defined in</th><th></th></tr></thead>
      <tbody>
        {#each list as s (s.name)}
          <tr>
            <td><div class="name">{s.name}</div>
              {#if s.last_error}<div class="status critical small">{s.last_error}</div>{:else if s.connected}<div class="status good small">Connected{s.protocol ? ', ' + s.protocol : ''}</div>{:else}<div class="faint small">Not called yet</div>{/if}
            </td>
            <td class="mono small addr">{s.url}</td>
            <td><div class="chips">{#each Object.entries(s.headers || {}) as [h, hint]}<span class="chip"><span>{h}</span><span class="mono faint">{hint}</span></span>{:else}<span class="faint small">None</span>{/each}</div></td>
            <td>
              <div class="chips">{#each s.tools as t}<span class="chip mono">{s.name}__{t}</span>{:else}<span class="faint small">{s.last_error ? 'Unavailable' : 'None listed'}</span>{/each}</div>
              {#if s.allowed_tools?.length}<div class="faint small">Offered: {s.allowed_tools.join(', ')}</div>{/if}
            </td>
            <td><span class="tag">{s.source === 'db' ? 'Console' : 'Config file'}</span></td>
            <td><div class="actions">
              <button class="btn sm" onclick={() => refresh(s)} disabled={refreshing[s.name]}>{refreshing[s.name] ? 'Checking' : 'Refresh'}</button>
              {#if s.source === 'db'}<button class="btn sm" onclick={() => startEdit(s)}>Edit</button><button class="btn sm danger" onclick={() => remove(s)}>Remove</button>{/if}
            </div></td>
          </tr>
        {:else}
          <tr><td colspan="6" class="empty">No MCP servers yet. Add one to offer its tools to your applications through Roundhouse.</td></tr>
        {/each}
      </tbody>
    </table>
  </div>
</section>

{#if form}
  <div class="backdrop" onclick={() => (form = null)} role="presentation"></div>
  <form class="panel" onsubmit={save} aria-label={form.create ? 'Add MCP server' : 'Edit MCP server'}>
    <div class="panel-head">
      <h2>{form.create ? 'Add MCP server' : 'Edit ' + form.name}</h2>
      <button type="button" class="btn ghost sm" onclick={() => (form = null)} aria-label="Close"><Icon name="close" size={14} /></button>
    </div>
    <div class="panel-body">
      {#if form.create}
        <label class="field">Name <span class="hint">Prefixes its tools: name__tool.</span>
          <input class="input" bind:value={form.name} required pattern="[a-z0-9][a-z0-9_\-]*" maxlength="63" placeholder="github" />
        </label>
      {/if}
      <label class="field">URL <span class="hint">The server's Streamable HTTP endpoint.</span>
        <input class="input mono" bind:value={form.url} required placeholder="https://mcp.example.com/mcp" />
      </label>
      <div class="field">
        <span>Headers <span class="hint">Sent on every call, for example Authorization. Stored encrypted; applications never see them.</span></span>
        {#if !form.create && form.keepHeaders}
          <div class="chips">{#each Object.entries(form.hints || {}) as [h, hint]}<span class="chip"><span>{h}</span><span class="mono faint">{hint}</span></span>{:else}<span class="faint small">None</span>{/each}</div>
          <div><button type="button" class="btn ghost sm" onclick={() => { form.keepHeaders = false; form.headers = [{ name: 'Authorization', value: '' }] }}>Replace headers</button></div>
        {:else}
          {#each form.headers as h, i}
            <div class="hrow">
              <input class="input" bind:value={h.name} placeholder="Header" />
              <input class="input mono" type="password" bind:value={h.value} placeholder="Value" autocomplete="off" />
              <button type="button" class="btn ghost sm" aria-label="Remove" onclick={() => (form.headers = form.headers.filter((_, j) => j !== i))}><Icon name="x" size={13} /></button>
            </div>
          {/each}
          <div><button type="button" class="btn ghost sm" onclick={() => (form.headers = [...form.headers, { name: '', value: '' }])}><Icon name="plus" size={13} />Another header</button></div>
        {/if}
      </div>
      <label class="field">Offer only these tools <span class="hint">Comma-separated names or globs, such as search_*. Empty: every tool.</span>
        <input class="input mono" bind:value={form.tools} placeholder="search_*, get_issue" />
      </label>
      {#if formTest}
        <div class="probe box">
          {#if formTest.running}<span class="faint small">Connecting</span>
          {:else if formTest.ok}<span class="status good small">Connected{formTest.protocol ? ', protocol ' + formTest.protocol : ''}.</span>
            <span class="faint small">{formTest.tools.length} tools{formTest.tools.length ? ': ' + formTest.tools.slice(0, 8).join(', ') + (formTest.tools.length > 8 ? ', ...' : '') : ''}</span>
          {:else}<span class="status critical small">{formTest.error}</span>{/if}
        </div>
      {/if}
      <div class="row">
        <button class="btn primary" disabled={busy}>{form.create ? 'Add MCP server' : 'Save changes'}</button>
        <button type="button" class="btn" disabled={busy} onclick={testForm}>Test connection</button>
        <button type="button" class="btn ghost" onclick={() => (form = null)}>Cancel</button>
      </div>
    </div>
  </form>
{/if}

<style>
  .name { font-weight: 600; color: var(--text-strong); }
  td { padding-top: 8px; padding-bottom: 8px; vertical-align: top; }
  .addr { max-width: 260px; white-space: normal; overflow-wrap: anywhere; color: var(--text-secondary); }
  .chips { display: flex; flex-wrap: wrap; gap: 4px; max-width: 420px; }
  .chip { display: inline-flex; align-items: center; gap: 6px; height: 22px; padding: 0 6px; border: 1px solid var(--border-strong); border-radius: var(--radius); background: var(--surface-2); font-size: 12px; }
  .actions { display: flex; flex-wrap: wrap; gap: 6px; justify-content: flex-end; }
  .hrow { display: grid; grid-template-columns: 160px minmax(0, 1fr) auto; gap: 6px; margin-top: 6px; }
  .probe.box { padding: 10px 12px; border: 1px solid var(--border); border-radius: var(--radius); background: var(--surface-2); display: flex; flex-direction: column; gap: 3px; }
  .row { display: flex; gap: 8px; align-items: center; }
  .notice { display: flex; gap: 8px; align-items: center; padding: 10px 12px; margin-bottom: 12px; border: 1px solid var(--border-strong); border-left: 3px solid var(--status-warning, #d29922); border-radius: var(--radius); background: var(--surface-1); font-size: 13px; color: var(--text-secondary); }
  .notice.info { border-left-color: var(--accent, #4c8dff); }
  .notice code { font-family: var(--mono); font-size: 12px; color: var(--text-primary); }
</style>
