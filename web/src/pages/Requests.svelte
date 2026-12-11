<script>
  import { api, qs } from '../lib/api.js'
  import { num, usd, ms, when, ago } from '../lib/format.js'
  import PageHeader from '../lib/PageHeader.svelte'
  import Status from '../lib/Status.svelte'
  import Icon from '../lib/Icon.svelte'
  import Payload from '../lib/Payload.svelte'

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
      history.replaceState(null, '', '#/requests/' + id)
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
  const tokens = (r) => r.prompt_tokens + r.completion_tokens
</script>

<PageHeader title="Request log" description="Every request, newest first. Open one to see each attempt it took and why.">
  <button class="btn" onclick={() => load()}><Icon name="refresh" size={14} />Refresh</button>
</PageHeader>

<form class="card filters" onsubmit={(e) => { e.preventDefault(); load() }}>
  <label class="field">Application<input class="input" bind:value={filters.key} placeholder="Any" /></label>
  <label class="field">Model<input class="input" bind:value={filters.model} placeholder="Any" /></label>
  <label class="field">Provider<input class="input" bind:value={filters.provider} placeholder="Any" /></label>
  <label class="field">Tag<input class="input" bind:value={filters.tag} placeholder="team:search" /></label>
  <label class="field">Status
    <select class="input" bind:value={filters.status}>
      <option value="">Any</option><option value="ok">Success</option><option value="error">Error</option>
      <option value="partial">Partial</option><option value="cancelled">Cancelled</option>
    </select>
  </label>
  <label class="check"><input type="checkbox" bind:checked={filters.fallback} />Needed a fallback</label>
  <button class="btn primary"><Icon name="search" size={14} />Apply</button>
</form>

{#if error}<div class="error-box" role="alert"><Icon name="alert" />{error}</div>{/if}

<section class="card" class:loading>
  <div class="table-wrap">
    <table>
      <thead>
        <tr><th>Time</th><th>Application</th><th>Model</th><th>Served by</th><th>Status</th><th class="r">Attempts</th><th class="r">Tokens</th><th class="r">Cost</th><th class="r">Latency</th></tr>
      </thead>
      <tbody>
        {#each rows as r (r.id)}
          <tr class="click" tabindex="0" onclick={() => open(r.id)} onkeydown={(e) => e.key === 'Enter' && open(r.id)}>
            <td class="faint" title={when(r.created_at)}>{ago(r.created_at)}</td>
            <td><strong class="key">{r.key}</strong></td>
            <td>{r.model}</td>
            <td>{#if r.cache_hit}<span class="tag">cache</span>{:else if r.provider}<span class="served">{r.provider}<span class="faint"> / {r.upstream_model}</span></span>{:else}<span class="faint">None</span>{/if}</td>
            <td><Status state={r.status} /></td>
            <td class="r">{r.attempts}{#if r.attempt_chain.length > 1}<span class="flag fb" title="Needed a fallback">fallback</span>{/if}</td>
            <td class="r">{num(tokens(r))}</td>
            <td class="r">{r.cost_usd == null ? '-' : usd(r.cost_usd)}</td>
            <td class="r">{ms(r.latency_ms)}</td>
          </tr>
        {:else}
          <tr><td colspan="9" class="empty">No requests match.</td></tr>
        {/each}
      </tbody>
    </table>
  </div>
  {#if next}<div class="more"><button class="btn" onclick={() => load(true)} disabled={loading}>Load older</button></div>{/if}
</section>

{#if selected}
  <div class="backdrop" onclick={close} role="presentation"></div>
  <aside class="panel" aria-label="Request details">
    <div class="panel-head">
      <div><h2>Request</h2><div class="mono faint">{selected.id}</div></div>
      <button class="btn ghost sm" onclick={close} aria-label="Close"><Icon name="close" size={14} /></button>
    </div>
    <div class="panel-body">
      <div class="summary">
        <Status state={selected.status} />
        <span class="faint small">HTTP {selected.http_status}, {when(selected.created_at)}</span>
      </div>
      {#if selected.error_message}<div class="error-box"><Icon name="alert" /><span><strong>{selected.error_class}</strong>: {selected.error_message}</span></div>{/if}
      <dl>
        <dt>Application</dt><dd>{selected.key}</dd>
        <dt>Model</dt><dd>{selected.model} <span class="faint">(route {selected.route})</span></dd>
        <dt>Served by</dt><dd>{selected.cache_hit ? 'Response cache' : selected.provider ? `${selected.provider} / ${selected.upstream_model}` : 'None'}</dd>
        <dt>Endpoint</dt><dd>{selected.endpoint}{selected.stream ? ', streamed' : ''}</dd>
        <dt>Tokens</dt><dd class="num">{num(selected.prompt_tokens)} in, {num(selected.completion_tokens)} out{selected.cached_tokens ? `, ${num(selected.cached_tokens)} cached` : ''}{selected.reasoning_tokens ? `, ${num(selected.reasoning_tokens)} reasoning` : ''}</dd>
        <dt>Cost</dt><dd class="num">{selected.cost_usd == null ? 'Unknown' : usd(selected.cost_usd)} {#if selected.cost_source}<span class="faint">({selected.cost_source})</span>{/if}</dd>
        <dt>Latency</dt><dd class="num">{ms(selected.latency_ms)}{selected.stream && selected.ttft_ms ? `, first token ${ms(selected.ttft_ms)}` : ''}</dd>
        {#if Object.keys(selected.tags || {}).length}<dt>Tags</dt><dd class="row">{#each Object.entries(selected.tags) as [k, v]}<span class="tag">{k}={v}</span>{/each}</dd>{/if}
      </dl>
      <div>
        <h3 class="section-title">Attempt chain</h3>
        <ol class="chain">
          {#each selected.attempt_chain as a, i}
            <li class:ok={!a.skipped && !a.class} class:fail={a.class} class:skip={a.skipped}>
              <span class="node">{i + 1}</span>
              <div>
                <div><strong>{a.provider}</strong> <span class="muted">/ {a.model}</span></div>
                <div class="faint small">
                  {#if a.skipped}Skipped: {a.skipped.replaceAll('_', ' ')}
                  {:else if a.class}Failed: {a.class.replaceAll('_', ' ')}{a.status ? `, HTTP ${a.status}` : ''}{a.key ? `, key ${a.key}` : ''}
                  {:else}Served, HTTP {a.status}, key {a.key}, {ms(a.latency_ms || 1)}{/if}
                </div>
              </div>
            </li>
          {/each}
        </ol>
      </div>
      <Payload id={selected.id} />
    </div>
  </aside>
{/if}

<style>
  .filters { display: flex; gap: 10px; align-items: flex-end; flex-wrap: wrap; padding: 12px 14px; margin-bottom: 12px; }
  .filters .field { flex: 1 1 140px; }
  .filters .check { height: 28px; }
  tr.click { cursor: pointer; }
  .key { font-weight: 500; color: var(--text-strong); }
  .served { white-space: nowrap; }
  .fb { margin-left: 6px; }
  .more { padding: 12px 14px; border-top: 1px solid var(--border); }
  .summary { display: flex; align-items: center; gap: 10px; }
  dl { display: grid; grid-template-columns: 96px minmax(0, 1fr); gap: 9px 14px; margin: 0; font-size: 13px; }
  dt { color: var(--text-tertiary); }
  dd { margin: 0; overflow-wrap: anywhere; }
  .chain { list-style: none; margin: 0; padding: 0; display: flex; flex-direction: column; }
  .chain li { display: grid; grid-template-columns: 26px minmax(0, 1fr); gap: 10px; padding-bottom: 14px; position: relative; font-size: 13px; }
  .chain li:not(:last-child)::after { content: ''; position: absolute; left: 12px; top: 26px; bottom: 2px; width: 1px; background: var(--border-strong); }
  .node { width: 26px; height: 26px; border-radius: 2px; display: grid; place-items: center; font-family: var(--mono); font-size: 11.5px; font-weight: 600; background: var(--surface-3); color: var(--text-secondary); border: 1px solid var(--border-strong); }
  .ok .node { color: var(--good-text); border-color: rgba(63, 185, 80, 0.5); }
  .fail .node { color: var(--crit-text); border-color: rgba(248, 81, 73, 0.5); }
</style>
