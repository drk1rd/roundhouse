<script>
  import { api } from '../lib/api.js'
  import PageHeader from '../lib/PageHeader.svelte'
  import Icon from '../lib/Icon.svelte'

  let list = $state([])
  let canEdit = $state(false)
  let error = $state('')
  let loading = $state(true)
  let busy = $state(false)
  let open = $state(null) // prompt name being viewed
  let form = $state(null) // { create, name, description, note, model, params, messages }
  let formError = $state('')

  async function load() {
    loading = true
    try {
      const r = await api('/admin/api/prompts')
      list = r.data
      canEdit = r.can_edit
      error = ''
    } catch (e) {
      error = e.message
    } finally {
      loading = false
    }
  }
  load()

  const current = $derived(list.find((p) => p.name === open))
  const versionOf = (p, v) => p.versions.find((x) => x.version === v)

  function newPrompt() {
    formError = ''
    form = { create: true, name: '', description: '', note: '', model: '', params: '', messages: [{ role: 'system', content: '' }, { role: 'user', content: '{{question}}' }] }
  }
  function newVersion(p) {
    formError = ''
    const base = versionOf(p, p.live_version)?.template || { messages: [] }
    form = { create: false, name: p.name, note: '', model: base.model || '', params: base.params ? JSON.stringify(base.params) : '',
      messages: base.messages.map((m) => ({ ...m })) }
  }
  async function save(e) {
    e.preventDefault()
    busy = true
    formError = ''
    let params
    if (form.params.trim()) {
      try {
        params = JSON.parse(form.params)
      } catch {
        formError = 'Parameters must be a JSON object, such as {"temperature": 0.2}.'
        busy = false
        return
      }
    }
    const template = { messages: form.messages.filter((m) => m.content.trim()), ...(form.model.trim() ? { model: form.model.trim() } : {}), ...(params ? { params } : {}) }
    try {
      if (form.create) await api('/admin/api/prompts', { method: 'POST', body: { name: form.name.trim(), description: form.description, template } })
      else await api('/admin/api/prompts/' + encodeURIComponent(form.name) + '/versions', { method: 'POST', body: { template, note: form.note } })
      open = form.name.trim()
      form = null
      await load()
    } catch (err) {
      formError = err.message
    } finally {
      busy = false
    }
  }
  async function release(p, live, canary, percent) {
    try {
      await api('/admin/api/prompts/' + encodeURIComponent(p.name) + '/release', { method: 'PUT', body: { live_version: live, canary_version: canary || 0, canary_percent: canary ? percent : 0 } })
      await load()
    } catch (e) {
      error = e.message
    }
  }
  async function remove(p) {
    if (!confirm(`Delete the prompt "${p.name}" and every version? Requests that use it will be refused.`)) return
    try {
      await api('/admin/api/prompts/' + encodeURIComponent(p.name), { method: 'DELETE' })
      open = null
      await load()
    } catch (e) {
      error = e.message
    }
  }
  let canaryPct = $state(10)
  const when = (t) => new Date(t).toLocaleString()
</script>

<PageHeader title="Prompts" description="Versioned prompt templates your applications use by name. Release a version, or try a new one on a share of traffic first; requests are tagged with the prompt and version, so usage and feedback compare them.">
  {#if canEdit}<button class="btn primary" onclick={newPrompt}><Icon name="plus" size={14} />New prompt</button>{/if}
</PageHeader>

{#if error}<div class="error-box" role="alert"><Icon name="alert" />{error}</div>{/if}

<section class="card" class:loading>
  <div class="table-wrap">
    <table>
      <thead><tr><th>Prompt</th><th>Live</th><th>Canary</th><th>Versions</th><th>Variables</th><th>Changed</th></tr></thead>
      <tbody>
        {#each list as p (p.name)}
          <tr class="click" class:sel={open === p.name} tabindex="0" onclick={() => (open = open === p.name ? null : p.name)} onkeydown={(e) => e.key === 'Enter' && (open = open === p.name ? null : p.name)}>
            <td><div class="name">{p.name}</div>{#if p.description}<div class="faint small">{p.description}</div>{/if}</td>
            <td><span class="tag">v{p.live_version}</span></td>
            <td class="small">{#if p.canary_version}<span class="tag">v{p.canary_version}</span> {p.canary_percent}%{:else}<span class="faint">None</span>{/if}</td>
            <td class="small">{p.versions.length}</td>
            <td class="mono small">{p.variables.join(', ')}</td>
            <td class="small faint">{when(p.updated_at)}</td>
          </tr>
        {:else}
          <tr><td colspan="6" class="empty">No prompts yet. A prompt keeps instructions out of application code: change them here, and roll a new version out to a share of traffic before everyone.</td></tr>
        {/each}
      </tbody>
    </table>
  </div>
</section>

{#if current}
  <section class="card detail">
    <div class="card-head">
      <div><h2>{current.name}</h2> <span class="card-sub">Use it with <code>{`"prompt": {"id": "${current.name}", "variables": {${current.variables.map((v) => `"${v}": "..."`).join(', ')}}}`}</code></span></div>
      <div class="actions">{#if canEdit}<button class="btn" onclick={() => newVersion(current)}><Icon name="plus" size={14} />New version</button><button class="btn danger" onclick={() => remove(current)}>Delete</button>{/if}</div>
    </div>
    {#each [...current.versions].reverse() as v (v.version)}
      <div class="ver">
        <div class="vhead">
          <strong>Version {v.version}</strong>
          {#if v.version === current.live_version}<span class="status good small">Live</span>{/if}
          {#if v.version === current.canary_version}<span class="status warning small">Canary, {current.canary_percent}%</span>{/if}
          <span class="faint small">{v.created_by || 'admin'}, {when(v.created_at)}{v.note ? ': ' + v.note : ''}</span>
          <span class="spacer"></span>
          {#if canEdit && v.version !== current.live_version}
            <button class="btn sm" onclick={() => release(current, v.version, 0, 0)}>Make live</button>
            <span class="canary"><input class="input" type="number" min="1" max="100" bind:value={canaryPct} />%
              <button class="btn sm" onclick={() => release(current, current.live_version, v.version, +canaryPct)}>Try as canary</button></span>
          {/if}
          {#if canEdit && v.version === current.canary_version}<button class="btn sm" onclick={() => release(current, current.live_version, 0, 0)}>Stop canary</button>{/if}
        </div>
        {#if v.template.model || v.template.params}<div class="faint small mono">{v.template.model ? 'model ' + v.template.model : ''} {v.template.params ? JSON.stringify(v.template.params) : ''}</div>{/if}
        {#each v.template.messages as m}<div class="msg"><span class="role">{m.role}</span><pre>{m.content}</pre></div>{/each}
      </div>
    {/each}
  </section>
{/if}

{#if form}
  <div class="backdrop" onclick={() => (form = null)} role="presentation"></div>
  <form class="panel wide" onsubmit={save} aria-label="Prompt">
    <div class="panel-head">
      <h2>{form.create ? 'New prompt' : 'New version of ' + form.name}</h2>
      <button type="button" class="btn ghost sm" onclick={() => (form = null)} aria-label="Close"><Icon name="close" size={14} /></button>
    </div>
    <div class="panel-body">
      {#if form.create}
        <label class="field">Name<input class="input mono" bind:value={form.name} required maxlength="100" placeholder="support-reply" /></label>
        <label class="field">Description<input class="input" bind:value={form.description} placeholder="Answers support tickets" /></label>
      {:else}
        <label class="field">What changed<input class="input" bind:value={form.note} placeholder="Shorter answers" /></label>
      {/if}
      <div class="field">
        <span>Messages <span class="hint">Use {'{{name}}'} for variables. The request's own messages follow these.</span></span>
        {#each form.messages as m, i}
          <div class="mrow">
            <select class="input" bind:value={m.role}><option>system</option><option>developer</option><option>user</option><option>assistant</option></select>
            <textarea class="input" rows="3" bind:value={m.content}></textarea>
            <button type="button" class="btn ghost sm" aria-label="Remove" onclick={() => (form.messages = form.messages.filter((_, j) => j !== i))}><Icon name="x" size={13} /></button>
          </div>
        {/each}
        <div><button type="button" class="btn ghost sm" onclick={() => (form.messages = [...form.messages, { role: 'user', content: '' }])}><Icon name="plus" size={13} />Another message</button></div>
      </div>
      <div class="two">
        <label class="field">Model <span class="hint">Used when the request names none</span><input class="input mono" bind:value={form.model} placeholder="smart" /></label>
        <label class="field">Parameters <span class="hint">JSON; the request's own win</span><input class="input mono" bind:value={form.params} placeholder={'{"temperature": 0.2}'} /></label>
      </div>
      {#if formError}<div class="error-box" role="alert">{formError}</div>{/if}
      <div class="row"><button class="btn primary" disabled={busy}>{form.create ? 'Create prompt' : 'Save version'}</button><button type="button" class="btn ghost" onclick={() => (form = null)}>Cancel</button></div>
    </div>
  </form>
{/if}

<style>
  .name { font-weight: 600; color: var(--text-strong); }
  .click { cursor: pointer; }
  tr.sel td { background: var(--surface-2); }
  .detail { margin-top: 12px; }
  .actions { display: flex; gap: 6px; }
  .ver { border-top: 1px solid var(--border); padding: 12px 14px; display: flex; flex-direction: column; gap: 6px; }
  .vhead { display: flex; gap: 8px; align-items: center; flex-wrap: wrap; }
  .spacer { flex: 1; }
  .canary { display: inline-flex; gap: 4px; align-items: center; font-size: 12px; }
  .canary input { width: 56px; height: 26px; }
  .msg { display: grid; grid-template-columns: 80px minmax(0, 1fr); gap: 8px; }
  .role { font-family: var(--mono); font-size: 11.5px; color: var(--text-tertiary); padding-top: 2px; }
  .msg pre { margin: 0; white-space: pre-wrap; font-family: var(--mono); font-size: 12.5px; color: var(--text); }
  .mrow { display: grid; grid-template-columns: 120px minmax(0, 1fr) auto; gap: 6px; margin-top: 6px; align-items: start; }
  .two { display: grid; grid-template-columns: 1fr 1fr; gap: 12px; }
  .row { display: flex; gap: 8px; }
  .panel.wide { width: min(680px, 100vw); }
  code { font-family: var(--mono); font-size: 12px; }
</style>
