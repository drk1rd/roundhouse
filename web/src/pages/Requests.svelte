<script>
  import { api, qs } from '../lib/api.js'
  import { num, usd, ms, when, ago } from '../lib/format.js'
  import Status from '../lib/Status.svelte'

  let { arg = '' } = $props()
  let filters = $state({ key: sessionStorage.getItem('rh.filter.key') || '', model: '', provider: '', status: '', fallback: false, tag: '' })
  sessionStorage.removeItem('rh.filter.key')
  let rows = $state([])
  let next = $state('')
  let loading = $state(false)
  let error = $state('')
  let selected = $state(null)

  async function load(more = false) {
    loading = true
    error = ''
    try {
      const r = await api('/admin/api/requests' + qs({ ...filters, fallback: filters.fallback ? 'true' : '', limit: 50, before: more ? next : '' }))
      rows = more ? [...rows, ...r.data] : r.data
      next = r.next_before || ''
    } catch (e) {
      error = e.message
    } finally {
      loading = false
    }
  }
  async function open(id) {
    try {
      selected = await api('/admin/api/requests/' + encodeURIComponent(id))
      location.hash = '#/requests/' + id
    } catch (e) {
      error = e.message
    }
  }
  $effect(() => {
    load()
    if (arg) open(arg)
  })
  function close() {
    selected = null
    history.replaceState(null, '', '#/requests')
  }
</script>

<h1>Requests</h1>
<p class="muted">Newest first. Click a request to see every attempt it took.</p>

<form class="card row controls" onsubmit={(e) => { e.preventDefault(); load() }}>
  <label class="field">Key<input bind:value={filters.key} placeholder="any" /></label>
  <label class="field">Model<input bind:value={filters.model} placeholder="any" /></label>
  <label class="field">Provider<input bind:value={filters.provider} placeholder="any" /></label>
  <label class="field">Tag<input bind:value={filters.tag} placeholder="team:search" /></label>
  <label class="field">Status
    <select bind:value={filters.status}>
      <option value="">any</option><option value="ok">ok</option><option value="error">error</option>
      <option value="partial">partial</option><option value="cancelled">cancelled</option>
    </select>
  </label>
  <label class="check"><input type="checkbox" bind:checked={filters.fallback} /> Needed a fallback</label>
  <button class="primary">Apply</button>
</form>

{#if error}<div class="error-box" role="alert">{error}</div>{/if}

<section class="card" class:loading>
  <div class="table-wrap">
    <table>
      <thead>
        <tr><th>When</th><th>Key</th><th>Model</th><th>Served by</th><th>Status</th><th class="r">Attempts</th><th class="r">Tokens</th><th class="r">Cost</th><th class="r">Latency</th></tr>
      </thead>
      <tbody>
        {#each rows as r (r.id)}
          <tr class="click" tabindex="0" onclick={() => open(r.id)} onkeydown={(e) => e.key === 'Enter' && open(r.id)}>
            <td title={when(r.created_at)}>{ago(r.created_at)}</td>
            <td>{r.key}</td>
            <td>{r.model}</td>
            <td>{r.provider ? `${r.provider} · ${r.upstream_model}` : '–'}</td>
            <td><Status state={r.status} /></td>
            <td class="r num">{r.attempts}{r.attempt_chain.length > 1 ? ' ↻' : ''}</td>
            <td class="r num">{num(r.prompt_tokens + r.completion_tokens)}</td>
            <td class="r num">{r.cost_usd == null ? '–' : usd(r.cost_usd)}</td>
            <td class="r num">{ms(r.latency_ms)}</td>
          </tr>
        {:else}
          <tr><td colspan="9" class="muted">No requests match.</td></tr>
        {/each}
      </tbody>
    </table>
  </div>
  {#if next}<button class="more" onclick={() => load(true)} disabled={loading}>Load older</button>{/if}
</section>

{#if selected}
  <div class="backdrop" onclick={close} role="presentation"></div>
  <aside class="panel card" aria-label="Request details">
    <div class="row between">
      <h2>Request</h2>
      <button onclick={close} aria-label="Close">✕</button>
    </div>
    <p class="muted small mono">{selected.id}</p>
    <dl>
      <dt>When</dt><dd>{when(selected.created_at)}</dd>
      <dt>Status</dt><dd><Status state={selected.status} /> <span class="muted">HTTP {selected.http_status}</span></dd>
      {#if selected.error_message}<dt>Error</dt><dd>{selected.error_class}: {selected.error_message}</dd>{/if}
      <dt>Key</dt><dd>{selected.key}</dd>
      <dt>Model</dt><dd>{selected.model} <span class="muted">(route {selected.route})</span></dd>
      <dt>Served by</dt><dd>{selected.provider ? `${selected.provider} · ${selected.upstream_model} · key ${selected.provider_key}` : '–'}</dd>
      <dt>Tokens</dt><dd>{num(selected.prompt_tokens)} in · {num(selected.completion_tokens)} out{selected.cached_tokens ? ` · ${num(selected.cached_tokens)} cached` : ''}{selected.reasoning_tokens ? ` · ${num(selected.reasoning_tokens)} reasoning` : ''}</dd>
      <dt>Cost</dt><dd>{selected.cost_usd == null ? '–' : usd(selected.cost_usd)} {#if selected.cost_source}<span class="muted">({selected.cost_source})</span>{/if}</dd>
      <dt>Latency</dt><dd>{ms(selected.latency_ms)}{selected.stream ? ` · first token ${ms(selected.ttft_ms)}` : ''}</dd>
      {#if Object.keys(selected.tags || {}).length}<dt>Tags</dt><dd>{Object.entries(selected.tags).map(([k, v]) => `${k}=${v}`).join(', ')}</dd>{/if}
      {#if selected.trace_id}<dt>Trace id</dt><dd class="mono">{selected.trace_id}</dd>{/if}
    </dl>
    <h3>Attempts</h3>
    <ol class="chain">
      {#each selected.attempt_chain as a}
        <li>
          <div><strong>{a.provider}</strong> · {a.model}{a.key ? ` · key ${a.key}` : ''}</div>
          <div class="muted small">
            {#if a.skipped}skipped: {a.skipped.replaceAll('_', ' ')}
            {:else if a.class}failed: {a.class.replaceAll('_', ' ')}{a.status ? ` (HTTP ${a.status})` : ''} after {ms(a.latency_ms)}
            {:else}served (HTTP {a.status}) in {ms(a.latency_ms)}{/if}
          </div>
        </li>
      {/each}
    </ol>
  </aside>
{/if}

<style>
  .controls { margin-bottom: 16px; align-items: end; }
  .check { display: flex; gap: 5px; align-items: center; padding-bottom: 7px; }
  tr.click { cursor: pointer; }
  .more { margin-top: 12px; }
  .between { justify-content: space-between; }
  .backdrop { position: fixed; inset: 0; background: rgba(0, 0, 0, 0.25); z-index: 20; }
  .panel { position: fixed; top: 0; right: 0; bottom: 0; width: min(520px, 100vw); overflow-y: auto; z-index: 21; border-radius: 0; }
  dl { display: grid; grid-template-columns: 110px 1fr; gap: 6px 12px; margin: 12px 0 18px; }
  dt { color: var(--text-secondary); }
  dd { margin: 0; overflow-wrap: anywhere; }
  .mono { font-family: ui-monospace, SFMono-Regular, Menlo, monospace; font-size: 12px; }
  .chain { padding-left: 20px; display: flex; flex-direction: column; gap: 10px; }
</style>
