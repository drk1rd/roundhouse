<script>
  import { api } from '../lib/api.js'
  import PageHeader from '../lib/PageHeader.svelte'
  import Icon from '../lib/Icon.svelte'

  let list = $state([])
  let canEdit = $state(false)
  let canStoreKeys = $state(false)
  let error = $state('')
  let loading = $state(true)
  let busy = $state(false)
  let form = $state(null) // new provider
  let keyFor = $state(null) // { provider, label, value }
  let tests = $state({}) // provider name -> probe result
  let formTest = $state(null)
  let added = $state('')

  const presets = [
    { id: 'openai', label: 'OpenAI', type: 'openai_compat', base_url: 'https://api.openai.com/v1' },
    { id: 'anthropic', label: 'Anthropic', type: 'anthropic', base_url: 'https://api.anthropic.com' },
    { id: 'openrouter', label: 'OpenRouter', type: 'openai_compat', base_url: 'https://openrouter.ai/api/v1' },
    { id: 'gemini', label: 'Google Gemini', type: 'openai_compat', base_url: 'https://generativelanguage.googleapis.com/v1beta/openai' },
    { id: 'groq', label: 'Groq', type: 'openai_compat', base_url: 'https://api.groq.com/openai/v1' },
    { id: 'mistral', label: 'Mistral', type: 'openai_compat', base_url: 'https://api.mistral.ai/v1' },
    { id: 'deepseek', label: 'DeepSeek', type: 'openai_compat', base_url: 'https://api.deepseek.com/v1' },
    { id: 'together', label: 'Together AI', type: 'openai_compat', base_url: 'https://api.together.xyz/v1' },
    { id: 'xai', label: 'xAI', type: 'openai_compat', base_url: 'https://api.x.ai/v1' },
    { id: 'cohere', label: 'Cohere', type: 'openai_compat', base_url: 'https://api.cohere.ai/compatibility/v1' },
    { id: 'fireworks', label: 'Fireworks AI', type: 'openai_compat', base_url: 'https://api.fireworks.ai/inference/v1' },
    { id: 'cerebras', label: 'Cerebras', type: 'openai_compat', base_url: 'https://api.cerebras.ai/v1' },
    { id: 'perplexity', label: 'Perplexity', type: 'openai_compat', base_url: 'https://api.perplexity.ai' },
    { id: 'huggingface', label: 'Hugging Face Inference', type: 'openai_compat', base_url: 'https://router.huggingface.co/v1' },
    { id: 'azure', label: 'Azure OpenAI', type: 'azure_openai', base_url: 'https://YOUR-RESOURCE.openai.azure.com' },
    { id: 'bedrock', label: 'Amazon Bedrock', type: 'bedrock', base_url: '' },
    { id: 'vertex', label: 'Google Vertex AI', type: 'vertex', base_url: '' },
    { id: 'vllm', label: 'vLLM (self-hosted)', type: 'openai_compat', base_url: 'http://vllm:8000/v1', local: true },
    { id: 'ollama', label: 'Ollama (self-hosted)', type: 'openai_compat', base_url: 'http://ollama:11434/v1', local: true },
    { id: 'lmstudio', label: 'LM Studio (local)', type: 'openai_compat', base_url: 'http://localhost:1234/v1', local: true },
    { id: 'custom', label: 'Other OpenAI-compatible API', type: 'openai_compat', base_url: '' },
  ]
  const typeLabel = { openai_compat: 'OpenAI-compatible', anthropic: 'Anthropic', azure_openai: 'Azure OpenAI', bedrock: 'Amazon Bedrock', vertex: 'Google Vertex AI' }

  async function load() {
    loading = true
    try {
      const r = await api('/admin/api/settings/providers')
      list = r.data
      canEdit = r.can_edit
      canStoreKeys = r.can_store_keys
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

  function startAdd() {
    added = ''
    formTest = null
    pick(presets[0])
  }
  function pick(p) {
    const taken = new Set(list.map((x) => x.name))
    let name = p.id === 'custom' ? '' : p.id
    if (taken.has(name)) name = name + '-2'
    form = {
      preset: p.id, name, type: p.type, base_url: p.base_url, api_version: '', region: p.type === 'vertex' ? 'us-central1' : 'us-east-1',
      auth_mode: 'iam_role', auth_profile: '', aws_id: '', aws_secret: '', project: '',
      keys: [{ label: '', value: p.local ? 'local' : '' }],
    }
    formTest = null
  }

  function body(f) {
    const b = { name: f.name.trim(), type: f.type }
    if (f.type === 'vertex') {
      b.project = f.project.trim()
      b.region = f.region.trim()
      b.keys = f.keys.filter((k) => k.value.trim()).map((k) => ({ label: k.label.trim(), value: k.value.trim() }))
    } else if (f.type !== 'bedrock') {
      b.base_url = f.base_url.trim()
      b.keys = f.keys.filter((k) => k.value.trim()).map((k) => ({ label: k.label.trim(), value: k.value.trim() }))
    } else {
      b.region = f.region.trim()
      b.auth_mode = f.auth_mode
      if (f.auth_mode === 'profile') b.auth_profile = f.auth_profile.trim()
      if (f.auth_mode === 'static') b.aws = { access_key_id: f.aws_id.trim(), secret_access_key: f.aws_secret.trim() }
    }
    if (f.type === 'azure_openai' && f.api_version) b.api_version = f.api_version.trim()
    return b
  }

  async function testForm() {
    busy = true
    formTest = null
    try {
      const b = body(form)
      delete b.aws
      formTest = await api('/admin/api/settings/test-provider', { method: 'POST', body: b })
    } catch (e) {
      formTest = { error: e.message }
    } finally {
      busy = false
    }
  }

  async function save(e) {
    e.preventDefault()
    busy = true
    error = ''
    try {
      await api('/admin/api/settings/providers', { method: 'POST', body: body(form) })
      added = form.name.trim()
      form = null
      await load()
    } catch (err) {
      formTest = { error: err.message }
    } finally {
      busy = false
    }
  }

  async function test(p) {
    tests = { ...tests, [p.name]: { running: true } }
    try {
      tests = { ...tests, [p.name]: await api('/admin/api/settings/providers/' + encodeURIComponent(p.name) + '/test', { method: 'POST' }) }
    } catch (e) {
      tests = { ...tests, [p.name]: { error: e.message } }
    }
  }

  async function addKey(e) {
    e.preventDefault()
    busy = true
    try {
      await api('/admin/api/settings/providers/' + encodeURIComponent(keyFor.provider) + '/keys', { method: 'POST', body: { label: keyFor.label.trim(), value: keyFor.value.trim() } })
      keyFor = null
      await load()
    } catch (err) {
      keyFor = { ...keyFor, error: err.message }
    } finally {
      busy = false
    }
  }

  async function removeKey(p, k) {
    if (!confirm(`Remove key "${k.label}" from ${p.name}? Requests stop using it immediately.`)) return
    try {
      await api('/admin/api/settings/providers/' + encodeURIComponent(p.name) + '/keys/' + encodeURIComponent(k.label), { method: 'DELETE' })
      await load()
    } catch (e) {
      error = e.message
    }
  }

  async function remove(p) {
    if (!confirm(`Remove provider "${p.name}" and its keys?`)) return
    try {
      await api('/admin/api/settings/providers/' + encodeURIComponent(p.name), { method: 'DELETE' })
      await load()
    } catch (e) {
      error = e.message
    }
  }

  const where = (p) => (p.type === 'bedrock' ? `${p.region || ''}, ${p.auth_mode || 'iam_role'}` : p.type === 'vertex' ? `${p.project || ''}, ${p.region || ''}` : p.base_url)
</script>

<PageHeader title="Providers" description="Your accounts with model providers and their keys. Changes take effect immediately, without a restart. Keys are stored encrypted and never shown again.">
  {#if canEdit}<button class="btn primary" onclick={startAdd} disabled={!canStoreKeys}><Icon name="plus" size={14} />Add provider</button>{/if}
</PageHeader>

{#if error}<div class="error-box" role="alert"><Icon name="alert" />{error}</div>{/if}
{#if !loading && !canEdit}
  <div class="notice"><Icon name="alert" size={14} />Providers are read-only here because no database is configured. Set <code>database.url</code> to add them from the console.</div>
{:else if !loading && !canStoreKeys}
  <div class="notice"><Icon name="alert" size={14} />Set <code>server.secret_key</code> (at least 32 random characters, for example from <code>openssl rand -hex 32</code>) so provider keys can be stored encrypted. Then add providers here.</div>
{/if}
{#if added}
  <div class="notice good"><Icon name="check" size={14} /><span>Provider <strong>{added}</strong> added. Next, <a href="#/models">create a model</a> that sends requests to it.</span></div>
{/if}

<section class="card" class:loading>
  <div class="table-wrap">
    <table>
      <thead><tr><th>Provider</th><th>Address</th><th>Keys</th><th>Used by models</th><th>Defined in</th><th></th></tr></thead>
      <tbody>
        {#each list as p (p.name)}
          <tr>
            <td><div class="name">{p.name}</div><div class="faint small">{typeLabel[p.type] || p.type}</div></td>
            <td class="mono small addr">{where(p)}</td>
            <td>
              <div class="keys">
                {#each p.keys as k}
                  <span class="keychip"><span>{k.label}</span><span class="mono faint">{k.hint}</span>
                    {#if p.source === 'db' && canStoreKeys && p.keys.length > 1}<button class="x" title="Remove key" aria-label="Remove key {k.label}" onclick={() => removeKey(p, k)}><Icon name="x" size={11} /></button>{/if}
                  </span>
                {:else}<span class="faint small">{p.type === 'bedrock' ? 'AWS credentials' : 'None'}</span>{/each}
              </div>
              {#if tests[p.name]}
                <div class="probe">
                  {#if tests[p.name].running}<span class="faint small">Testing</span>
                  {:else if tests[p.name].error}<span class="status critical small">{tests[p.name].error}</span>
                  {:else if !tests[p.name].supported}<span class="faint small">Bedrock credentials are checked on the first request.</span>
                  {:else}
                    {#each tests[p.name].keys as r}<div class="small"><span class="status {r.ok ? 'good' : 'critical'}">{r.label}</span> <span class="faint">{r.message}</span></div>{/each}
                    {#if tests[p.name].models.length}<div class="faint small">{tests[p.name].models.length} models available</div>{/if}
                  {/if}
                </div>
              {/if}
            </td>
            <td class="small">{#if p.used_by.length}{p.used_by.join(', ')}{:else}<span class="faint">None yet</span>{/if}</td>
            <td><span class="tag">{p.source === 'db' ? 'Console' : 'Config file'}</span></td>
            <td><div class="actions">
              <button class="btn sm" onclick={() => test(p)}>Test</button>
              {#if p.source === 'db' && canStoreKeys && p.type !== 'bedrock'}<button class="btn sm" onclick={() => (keyFor = { provider: p.name, label: '', value: '' })}>Add key</button>{/if}
              {#if p.source === 'db'}<button class="btn sm danger" onclick={() => remove(p)} disabled={p.used_by.length > 0} title={p.used_by.length ? 'Remove it from its models first' : ''}>Remove</button>{/if}
            </div></td>
          </tr>
        {:else}
          <tr><td colspan="6" class="empty">No providers yet. Add the provider accounts you have keys for: one key or several per provider.</td></tr>
        {/each}
      </tbody>
    </table>
  </div>
</section>

{#if form}
  <div class="backdrop" onclick={() => (form = null)} role="presentation"></div>
  <form class="panel" onsubmit={save} aria-label="Add provider">
    <div class="panel-head">
      <h2>Add provider</h2>
      <button type="button" class="btn ghost sm" onclick={() => (form = null)} aria-label="Close"><Icon name="close" size={14} /></button>
    </div>
    <div class="panel-body">
      <label class="field">Provider
        <select class="input" value={form.preset} onchange={(e) => pick(presets.find((p) => p.id === e.currentTarget.value))}>
          {#each presets as p}<option value={p.id}>{p.label}</option>{/each}
        </select>
      </label>
      <label class="field">Name <span class="hint">Used in model targets and reports.</span>
        <input class="input" bind:value={form.name} required pattern="[a-z0-9][a-z0-9_\-]*" maxlength="63" title="Lowercase letters, digits, - and _" placeholder="openai" />
      </label>
      {#if form.type === 'vertex'}
        <div class="two">
          <label class="field">Project ID<input class="input mono" bind:value={form.project} required placeholder="my-gcp-project" /></label>
          <label class="field">Region <span class="hint">or global</span><input class="input" bind:value={form.region} required placeholder="us-central1" /></label>
        </div>
        <div class="field">
          <span>Service accounts <span class="hint">Paste a service account's JSON key; add several to spread load. Leave empty to use this machine's Google credentials (workload identity, GOOGLE_APPLICATION_CREDENTIALS).</span></span>
          {#each form.keys as k, i}
            <div class="keyrow">
              <input class="input" bind:value={k.label} placeholder="Label (optional)" maxlength="63" />
              <textarea class="input mono" rows="2" bind:value={k.value} placeholder={'{"type": "service_account", ...}'} autocomplete="off"></textarea>
              {#if form.keys.length > 1}<button type="button" class="btn ghost sm" aria-label="Remove" onclick={() => (form.keys = form.keys.filter((_, j) => j !== i))}><Icon name="x" size={13} /></button>{/if}
            </div>
          {/each}
          <div><button type="button" class="btn ghost sm" onclick={() => (form.keys = [...form.keys, { label: '', value: '' }])}><Icon name="plus" size={13} />Another service account</button></div>
          <p class="faint small" style="margin:0">Model ids look like google/gemini-2.5-pro.</p>
        </div>
      {:else if form.type !== 'bedrock'}
        <label class="field">Base URL<input class="input mono" bind:value={form.base_url} required placeholder="https://api.example.com/v1" /></label>
        {#if form.type === 'azure_openai'}<label class="field">API version <span class="hint">Default 2024-10-21</span><input class="input" bind:value={form.api_version} /></label>{/if}
        <div class="field">
          <span>API keys <span class="hint">Add several to spread load; a rate-limited or rejected key is skipped automatically.</span></span>
          {#each form.keys as k, i}
            <div class="keyrow">
              <input class="input" bind:value={k.label} placeholder="Label (optional)" maxlength="63" />
              <input class="input mono" type="password" bind:value={k.value} placeholder="Key" autocomplete="off" required={i === 0} />
              {#if form.keys.length > 1}<button type="button" class="btn ghost sm" aria-label="Remove" onclick={() => (form.keys = form.keys.filter((_, j) => j !== i))}><Icon name="x" size={13} /></button>{/if}
            </div>
          {/each}
          <div><button type="button" class="btn ghost sm" onclick={() => (form.keys = [...form.keys, { label: '', value: '' }])}><Icon name="plus" size={13} />Another key</button></div>
        </div>
      {:else}
        <label class="field">Region<input class="input" bind:value={form.region} required placeholder="us-east-1" /></label>
        <label class="field">Credentials
          <select class="input" bind:value={form.auth_mode}>
            <option value="iam_role">IAM role of the machine or task</option>
            <option value="env">Environment variables</option>
            <option value="profile">Named profile</option>
            <option value="static">Access key</option>
          </select>
        </label>
        {#if form.auth_mode === 'profile'}<label class="field">Profile<input class="input" bind:value={form.auth_profile} required /></label>{/if}
        {#if form.auth_mode === 'static'}
          <label class="field">Access key ID<input class="input mono" bind:value={form.aws_id} required autocomplete="off" /></label>
          <label class="field">Secret access key<input class="input mono" type="password" bind:value={form.aws_secret} required autocomplete="off" /></label>
        {/if}
      {/if}

      {#if formTest}
        <div class="probe box">
          {#if formTest.error}<span class="status critical">{formTest.error}</span>
          {:else if !formTest.supported}<span class="faint small">Bedrock credentials are checked on the first request.</span>
          {:else}
            {#each formTest.keys as r}<div class="small"><span class="status {r.ok ? 'good' : 'critical'}">{r.label}</span> <span class="faint">{r.message}</span></div>{/each}
            {#if formTest.models.length}<div class="faint small">{formTest.models.length} models available, for example {formTest.models.slice(0, 3).join(', ')}</div>{/if}
          {/if}
        </div>
      {/if}

      <div class="row">
        <button class="btn primary" disabled={busy}>Add provider</button>
        {#if form.type !== 'bedrock'}<button type="button" class="btn" disabled={busy} onclick={testForm}>Test keys</button>{/if}
        <button type="button" class="btn ghost" onclick={() => (form = null)}>Cancel</button>
      </div>
    </div>
  </form>
{/if}

{#if keyFor}
  <div class="backdrop" onclick={() => (keyFor = null)} role="presentation"></div>
  <form class="panel" onsubmit={addKey} aria-label="Add key">
    <div class="panel-head">
      <h2>Add a key to {keyFor.provider}</h2>
      <button type="button" class="btn ghost sm" onclick={() => (keyFor = null)} aria-label="Close"><Icon name="close" size={14} /></button>
    </div>
    <div class="panel-body">
      {#if keyFor.error}<div class="error-box"><Icon name="alert" />{keyFor.error}</div>{/if}
      <label class="field">Label <span class="hint">Shown in health and logs instead of the key.</span><input class="input" bind:value={keyFor.label} maxlength="63" placeholder="{keyFor.provider}-2" /></label>
      <label class="field">Key<input class="input mono" type="password" bind:value={keyFor.value} required autocomplete="off" /></label>
      <div class="row">
        <button class="btn primary" disabled={busy}>Add key</button>
        <button type="button" class="btn ghost" onclick={() => (keyFor = null)}>Cancel</button>
      </div>
    </div>
  </form>
{/if}

<style>
  .name { font-weight: 600; color: var(--text-strong); }
  td { padding-top: 8px; padding-bottom: 8px; vertical-align: top; }
  .addr { max-width: 280px; white-space: normal; overflow-wrap: anywhere; color: var(--text-secondary); }
  .keys { display: flex; flex-wrap: wrap; gap: 4px; }
  .keychip { display: inline-flex; align-items: center; gap: 6px; height: 22px; padding: 0 6px; border: 1px solid var(--border-strong); border-radius: var(--radius); background: var(--surface-2); font-size: 12px; }
  .x { border: 0; background: none; color: var(--text-tertiary); padding: 0; display: inline-flex; cursor: pointer; }
  .x:hover { color: var(--crit-text); }
  .probe { margin-top: 6px; display: flex; flex-direction: column; gap: 3px; }
  .probe.box { padding: 10px 12px; border: 1px solid var(--border); border-radius: var(--radius); background: var(--surface-2); margin: 0; }
  .actions { display: flex; flex-wrap: wrap; gap: 6px; justify-content: flex-end; }
  .keyrow { display: grid; grid-template-columns: 140px minmax(0, 1fr) auto; gap: 6px; margin-top: 6px; }
  .two { display: grid; grid-template-columns: 1fr 1fr; gap: 12px; }
  .notice { display: flex; gap: 8px; align-items: center; padding: 10px 12px; margin-bottom: 12px; border: 1px solid var(--border-strong); border-left: 3px solid var(--status-warning, #d29922); border-radius: var(--radius); background: var(--surface-1); font-size: 13px; color: var(--text-secondary); }
  .notice.good { border-left-color: var(--status-good); }
  .notice code { font-family: var(--mono); font-size: 12px; color: var(--text-primary); }
</style>
