<script>
  import { api } from '../lib/api.js'
  import PageHeader from '../lib/PageHeader.svelte'
  import Icon from '../lib/Icon.svelte'

  let list = $state([])
  let providers = $state([])
  let canEdit = $state(false)
  let error = $state('')
  let loading = $state(true)
  let busy = $state(false)
  let form = $state(null)
  let formError = $state('')
  let available = $state({}) // provider -> model ids it lists

  const strategies = {
    fallback: 'In order: the first target, then the next if it fails',
    weighted: 'Split traffic by weight, falling back to the others',
    lowest_latency: 'Fastest target first, by measured latency',
    lowest_cost: 'Cheapest target first, by token prices',
    adaptive: 'Best expected result first: latency and recent errors',
  }

  async function load() {
    loading = true
    try {
      const [m, p] = await Promise.all([api('/admin/api/settings/models'), api('/admin/api/settings/providers')])
      list = m.data
      canEdit = m.can_edit
      providers = p.data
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

  async function discover(name) {
    if (!name || available[name]) return
    available = { ...available, [name]: [] }
    try {
      const r = await api('/admin/api/settings/providers/' + encodeURIComponent(name) + '/test', { method: 'POST' })
      available = { ...available, [name]: r.models || [] }
    } catch {
      // the list is only a convenience
    }
  }

  function startCreate() {
    formError = ''
    form = { create: true, alias: '', strategy: 'fallback', targets: [{ provider: providers[0]?.name || '', model: '', weight: 1, context_window: '' }],
      max_attempts: '', ttft: '', idle: '', total: '', cache_ttl: '', cache_scope: 'key', hedge_after: '', empty_reply: false, invalid_json: false, cache_embedding_model: '', cache_threshold: '', shadow_model: '', shadow_percent: '' }
    discover(form.targets[0].provider)
  }
  function startEdit(m) {
    formError = ''
    form = {
      create: false, alias: m.alias, strategy: m.strategy || 'fallback',
      targets: m.targets.map((t) => ({ provider: t.provider, model: t.model, weight: t.weight ?? 1, context_window: t.context_window || '' })),
      max_attempts: m.max_attempts || '', ttft: m.ttft || '', idle: m.idle || '', total: m.total || '',
      cache_ttl: m.cache_ttl || '', cache_scope: m.cache_scope || 'key', hedge_after: m.hedge_after || '',
      cache_embedding_model: m.cache_embedding_model || '', cache_threshold: m.cache_threshold || '',
      shadow_model: m.shadow_model || '', shadow_percent: m.shadow_percent || '',
      empty_reply: (m.fail_over_on || []).includes('empty_reply'), invalid_json: (m.fail_over_on || []).includes('invalid_json'),
    }
    for (const t of form.targets) discover(t.provider)
  }

  function body(f) {
    const b = {
      strategy: f.strategy,
      targets: f.targets.map((t) => ({
        provider: t.provider, model: t.model.trim(),
        ...(f.strategy === 'weighted' ? { weight: +t.weight } : {}),
        ...(+t.context_window ? { context_window: +t.context_window } : {}),
      })),
    }
    if (+f.max_attempts) b.max_attempts = +f.max_attempts
    for (const k of ['ttft', 'idle', 'total']) if (f[k].trim()) b[k] = f[k].trim()
    if (f.cache_ttl.trim()) {
      b.cache_ttl = f.cache_ttl.trim()
      b.cache_scope = f.cache_scope
      if (f.cache_embedding_model.trim()) {
        b.cache_embedding_model = f.cache_embedding_model.trim()
        if (+f.cache_threshold) b.cache_threshold = +f.cache_threshold
      }
    }
    if (f.hedge_after.trim()) b.hedge_after = f.hedge_after.trim()
    if (f.shadow_model.trim() && +f.shadow_percent) {
      b.shadow_model = f.shadow_model.trim()
      b.shadow_percent = +f.shadow_percent
    }
    const fo = [f.empty_reply && 'empty_reply', f.invalid_json && 'invalid_json'].filter(Boolean)
    if (fo.length) b.fail_over_on = fo
    return b
  }

  async function save(e) {
    e.preventDefault()
    busy = true
    formError = ''
    try {
      if (form.create) {
        await api('/admin/api/settings/models', { method: 'POST', body: { alias: form.alias.trim(), ...body(form) } })
      } else {
        await api('/admin/api/settings/models/' + form.alias.split('/').map(encodeURIComponent).join('/'), { method: 'PUT', body: body(form) })
      }
      form = null
      await load()
    } catch (err) {
      formError = err.message
    } finally {
      busy = false
    }
  }

  async function remove(m) {
    if (!confirm(`Remove the model "${m.alias}"? Applications asking for it get an error immediately.`)) return
    try {
      await api('/admin/api/settings/models/' + m.alias.split('/').map(encodeURIComponent).join('/'), { method: 'DELETE' })
      await load()
    } catch (e) {
      error = e.message
    }
  }

  function move(i, d) {
    const t = [...form.targets]
    ;[t[i], t[i + d]] = [t[i + d], t[i]]
    form.targets = t
  }
</script>

<PageHeader title="Models" description="The model names your applications ask for, and where each one is sent. Targets are tried in strategy order; when one fails, the next takes over.">
  {#if canEdit}<button class="btn primary" onclick={startCreate} disabled={!providers.length}><Icon name="plus" size={14} />New model</button>{/if}
</PageHeader>

{#if error}<div class="error-box" role="alert"><Icon name="alert" />{error}</div>{/if}
{#if !loading && canEdit && !providers.length}
  <div class="notice"><Icon name="alert" size={14} /><span>Add a provider first on the <a href="#/connections">Providers</a> page.</span></div>
{/if}

<section class="card" class:loading>
  <div class="table-wrap">
    <table>
      <thead><tr><th>Model name</th><th>Strategy</th><th>Targets</th><th>Defined in</th><th></th></tr></thead>
      <tbody>
        {#each list as m (m.alias)}
          <tr>
            <td><div class="name mono">{m.alias}</div>{#if m.cache_ttl}<div class="faint small">Cached for {m.cache_ttl}</div>{/if}</td>
            <td class="small">{(m.strategy || 'fallback').replace('_', ' ')}</td>
            <td>
              <ol class="targets">
                {#each m.targets as t, i}
                  <li><span class="n">{i + 1}</span><span class="prov">{t.provider}</span><span class="faint">/</span><span class="mono">{t.model}</span>{#if m.strategy === 'weighted'}<span class="faint small">weight {t.weight ?? 1}</span>{/if}</li>
                {/each}
              </ol>
            </td>
            <td><span class="tag">{m.source === 'db' ? 'Console' : 'Config file'}</span></td>
            <td><div class="actions">
              {#if m.source === 'db'}
                <button class="btn sm" onclick={() => startEdit(m)}>Edit</button>
                <button class="btn sm danger" onclick={() => remove(m)}>Remove</button>
              {/if}
            </div></td>
          </tr>
        {:else}
          <tr><td colspan="5" class="empty">No models yet. A model is a name such as <span class="mono">smart</span> or <span class="mono">gpt-5</span> that your applications ask for.</td></tr>
        {/each}
      </tbody>
    </table>
  </div>
</section>

{#if form}
  <div class="backdrop" onclick={() => (form = null)} role="presentation"></div>
  <form class="panel wide" onsubmit={save} aria-label={form.create ? 'New model' : 'Edit model'}>
    <div class="panel-head">
      <h2>{form.create ? 'New model' : `Edit ${form.alias}`}</h2>
      <button type="button" class="btn ghost sm" onclick={() => (form = null)} aria-label="Close"><Icon name="close" size={14} /></button>
    </div>
    <div class="panel-body">
      {#if formError}<div class="error-box"><Icon name="alert" />{formError}</div>{/if}
      {#if form.create}
        <label class="field">Model name <span class="hint">What applications send as <span class="mono">model</span>. End with * to pass any name through, for example openrouter/*.</span>
          <input class="input mono" bind:value={form.alias} required maxlength="200" placeholder="smart" />
        </label>
      {/if}
      <label class="field">Strategy
        <select class="input" bind:value={form.strategy}>
          {#each Object.entries(strategies) as [id, text]}<option value={id}>{text}</option>{/each}
        </select>
      </label>

      <div class="field">
        <span>Targets <span class="hint">Provider and the provider's own model id.{form.alias.endsWith('*') ? ' Use $1 for the part matched by *.' : ''}</span></span>
        {#each form.targets as t, i}
          <div class="trow" class:weighted={form.strategy === 'weighted'}>
            <span class="n">{i + 1}</span>
            <select class="input" bind:value={t.provider} onchange={() => discover(t.provider)} required>
              {#each providers as p}<option value={p.name}>{p.name}</option>{/each}
            </select>
            <input class="input mono" bind:value={t.model} required placeholder="provider model id" list="models-{i}" />
            <datalist id="models-{i}">{#each available[t.provider] || [] as id}<option value={id}></option>{/each}</datalist>
            {#if form.strategy === 'weighted'}<input class="input" type="number" min="0" max="1000" bind:value={t.weight} title="Weight (0 = fallback only)" />{/if}
            <div class="tbtns">
              <button type="button" class="btn ghost sm" disabled={i === 0} onclick={() => move(i, -1)} aria-label="Move up"><Icon name="arrowUp" size={13} /></button>
              <button type="button" class="btn ghost sm" disabled={i === form.targets.length - 1} onclick={() => move(i, 1)} aria-label="Move down"><Icon name="arrowDown" size={13} /></button>
              <button type="button" class="btn ghost sm" disabled={form.targets.length === 1} onclick={() => (form.targets = form.targets.filter((_, j) => j !== i))} aria-label="Remove"><Icon name="x" size={13} /></button>
            </div>
          </div>
        {/each}
        <div><button type="button" class="btn ghost sm" onclick={() => { form.targets = [...form.targets, { provider: providers[0]?.name || '', model: '', weight: 1, context_window: '' }]; discover(providers[0]?.name) }}><Icon name="plus" size={13} />Add a fallback target</button></div>
      </div>

      <details>
        <summary>Timeouts, retries, hedging and caching</summary>
        <div class="two">
          <label class="field">Attempts per request <span class="hint">Default 4</span><input class="input" type="number" min="1" max="20" bind:value={form.max_attempts} /></label>
          <label class="field">Whole request timeout <span class="hint">Default 10m</span><input class="input" bind:value={form.total} placeholder="10m" /></label>
          <label class="field">First token timeout <span class="hint">Streams. Default 60s</span><input class="input" bind:value={form.ttft} placeholder="60s" /></label>
          <label class="field">Gap between tokens <span class="hint">Streams. Default 90s</span><input class="input" bind:value={form.idle} placeholder="90s" /></label>
          <label class="field">Cache answers for <span class="hint">Empty: no caching</span><input class="input" bind:value={form.cache_ttl} placeholder="1h" /></label>
          <label class="field">Share cached answers
            <select class="input" bind:value={form.cache_scope}><option value="key">Within each application</option><option value="global">Across applications</option></select>
          </label>
          <label class="field">Semantic cache: embedding model <span class="hint">A model name here that serves embeddings. Reuses answers for prompts that mean the same. Needs "Cache answers for"</span>
            <input class="input mono" bind:value={form.cache_embedding_model} placeholder="embed" list="aliases" />
            <datalist id="aliases">{#each list as m}<option value={m.alias}></option>{/each}</datalist>
          </label>
          <label class="field">Similarity needed <span class="hint">0 to 1. Default 0.95; lower reuses more</span><input class="input" type="number" min="0" max="1" step="0.01" bind:value={form.cache_threshold} placeholder="0.95" /></label>
          <label class="field">Shadow model <span class="hint">Copy a share of successful requests to this model in the background, to compare before switching</span><input class="input mono" bind:value={form.shadow_model} placeholder="candidate" list="aliases" /></label>
          <label class="field">Share to copy, % <span class="hint">Copies cost tokens and count toward budgets</span><input class="input" type="number" min="0" max="100" step="1" bind:value={form.shadow_percent} placeholder="5" /></label>
          <label class="field">Hedge after <span class="hint">If the first target is this slow, also call the next; the first answer wins. A duration or auto. Empty: off</span><input class="input" bind:value={form.hedge_after} placeholder="auto" /></label>
          <div class="field"><span>Fail over on <span class="hint">Successful replies that still try the next target. Non-streaming only</span></span>
            <label class="check"><input type="checkbox" bind:checked={form.empty_reply} /> Empty reply</label>
            <label class="check"><input type="checkbox" bind:checked={form.invalid_json} /> Not the JSON that was asked for</label>
          </div>
        </div>
      </details>

      <div class="row">
        <button class="btn primary" disabled={busy}>{form.create ? 'Create model' : 'Save changes'}</button>
        <button type="button" class="btn ghost" onclick={() => (form = null)}>Cancel</button>
      </div>
    </div>
  </form>
{/if}

<style>
  .name { font-weight: 600; color: var(--text-strong); }
  td { padding-top: 8px; padding-bottom: 8px; vertical-align: top; }
  .targets { list-style: none; margin: 0; padding: 0; display: flex; flex-direction: column; gap: 4px; }
  .targets li { display: flex; align-items: center; gap: 6px; font-size: 12.5px; }
  .n { width: 18px; height: 18px; display: inline-grid; place-items: center; border: 1px solid var(--border-strong); border-radius: 2px; font-family: var(--mono); font-size: 10.5px; color: var(--text-secondary); flex: none; }
  .prov { color: var(--text-strong); font-weight: 500; }
  .actions { display: flex; gap: 6px; justify-content: flex-end; }
  .trow { display: grid; grid-template-columns: 18px 150px minmax(0, 1fr) auto; gap: 6px; align-items: center; margin-top: 6px; }
  .trow.weighted { grid-template-columns: 18px 150px minmax(0, 1fr) 70px auto; }
  .tbtns { display: flex; gap: 2px; }
  .two { display: grid; grid-template-columns: 1fr 1fr; gap: 12px; margin-top: 12px; }
  details summary { cursor: pointer; font-size: 13px; color: var(--text-secondary); }
  .check { display: flex; align-items: center; gap: 6px; font-size: 13px; color: var(--text); }
  .panel.wide { width: min(640px, 100vw); }
  .notice { display: flex; gap: 8px; align-items: center; padding: 10px 12px; margin-bottom: 12px; border: 1px solid var(--border-strong); border-left: 3px solid var(--status-warning, #d29922); border-radius: var(--radius); background: var(--surface-1); font-size: 13px; color: var(--text-secondary); }
</style>
