<script>
  import { api, qs } from '../lib/api.js'
  import { num, usd, pct, ms, rangeFrom, toCSV, download } from '../lib/format.js'
  import PageHeader from '../lib/PageHeader.svelte'
  import RangePicker from '../lib/RangePicker.svelte'
  import Icon from '../lib/Icon.svelte'

  const dims = [
    ['key', 'Application'],
    ['model', 'Model'],
    ['provider', 'Provider'],
    ['upstream_model', 'Upstream model'],
    ['day', 'Day'],
    ['hour', 'Hour'],
  ]
  let hours = $state(24 * 7)
  let groups = $state({ key: true, model: true })
  let filters = $state({ key: '', model: '', provider: '' })
  let tagName = $state('')
  let rows = $state([])
  let tagRows = $state([])
  let loading = $state(false)
  let error = $state('')

  let groupBy = $derived(dims.map((d) => d[0]).filter((d) => groups[d]))

  async function load() {
    loading = true
    error = ''
    try {
      const from = rangeFrom(hours)
      rows = (await api('/admin/api/usage' + qs({ from, group_by: groupBy.join(','), ...filters }))).data
      tagRows = tagName ? (await api('/admin/api/usage/tags' + qs({ from, tag: tagName, group_by: 'key' }))).data : []
    } catch (e) {
      error = e.message
    } finally {
      loading = false
    }
  }
  $effect(() => {
    hours
    groupBy
    load()
  })

  const fmtGroup = (d, v) => (d === 'day' ? new Date(v).toISOString().slice(0, 10) : d === 'hour' ? new Date(v).toISOString().slice(0, 13).replace('T', ' ') + ':00' : v || '(none)')
  let cols = $derived([
    ...groupBy.map((d) => ({ label: dims.find((x) => x[0] === d)[1], get: (r) => fmtGroup(d, r.group[d]) })),
    { label: 'Requests', right: true, get: (r) => num(r.requests), raw: (r) => r.requests },
    { label: 'Errors', right: true, get: (r) => pct(r.requests ? r.errors / r.requests : 0), raw: (r) => r.errors },
    { label: 'Fallbacks', right: true, get: (r) => pct(r.requests ? r.fallbacks / r.requests : 0), raw: (r) => r.fallbacks },
    { label: 'Cache hits', right: true, get: (r) => num(r.cache_hits ?? 0), raw: (r) => r.cache_hits ?? 0 },
    { label: 'Input tokens', right: true, get: (r) => num(r.prompt_tokens), raw: (r) => r.prompt_tokens },
    { label: 'Output tokens', right: true, get: (r) => num(r.completion_tokens), raw: (r) => r.completion_tokens },
    { label: 'Spend', right: true, get: (r) => usd(r.cost_usd), raw: (r) => r.cost_usd },
    { label: 'Avg latency', right: true, get: (r) => ms(r.avg_latency_ms), raw: (r) => r.avg_latency_ms },
  ])
  let totalSpend = $derived(rows.reduce((a, r) => a + r.cost_usd, 0))

  function exportCSV() {
    const c = cols.map((x) => ({ label: x.label, get: x.raw ?? x.get }))
    download(`roundhouse-usage-${new Date().toISOString().slice(0, 10)}.csv`, toCSV(rows, c))
  }
</script>

<PageHeader title="Usage and cost" description="Totals from hourly rollups, grouped any way you need. Times are UTC.">
  <RangePicker bind:hours />
  <button class="btn" onclick={exportCSV} disabled={!rows.length}><Icon name="download" size={14} />Export CSV</button>
</PageHeader>

<section class="card filters">
  <div class="row grow">
    <label class="field">Application<input class="input" bind:value={filters.key} placeholder="Any" onchange={load} /></label>
    <label class="field">Model<input class="input" bind:value={filters.model} placeholder="Any" onchange={load} /></label>
    <label class="field">Provider<input class="input" bind:value={filters.provider} placeholder="Any" onchange={load} /></label>
    <label class="field">Split by tag<input class="input" bind:value={tagName} placeholder="e.g. team" onchange={load} /></label>
  </div>
  <div class="row group">
    <span class="faint small">Group by</span>
    {#each dims as [id, label]}
      <label class="chip" class:on={groups[id]}><input type="checkbox" bind:checked={groups[id]} />{label}</label>
    {/each}
  </div>
</section>

{#if error}<div class="error-box" role="alert"><Icon name="alert" />{error}</div>{/if}

<section class="card" class:loading>
  <div class="card-head"><h2>{num(rows.length)} row{rows.length === 1 ? '' : 's'}</h2><span class="muted small num">{usd(totalSpend)} total</span></div>
  <div class="table-wrap">
    <table>
      <thead><tr>{#each cols as c}<th class:r={c.right}>{c.label}</th>{/each}</tr></thead>
      <tbody>
        {#each rows as r}
          <tr>{#each cols as c}<td class:r={c.right}>{c.get(r)}</td>{/each}</tr>
        {:else}
          <tr><td colspan={cols.length} class="empty">No usage for this selection.</td></tr>
        {/each}
      </tbody>
    </table>
  </div>
</section>

{#if tagName}
  <section class="card tags" class:loading>
    <div class="card-head"><h2>By tag "{tagName}"</h2></div>
    <div class="table-wrap">
      <table>
        <thead><tr><th>{tagName}</th><th>Application</th><th class="r">Requests</th><th class="r">Errors</th><th class="r">Tokens</th><th class="r">Spend</th></tr></thead>
        <tbody>
          {#each tagRows as r}
            <tr><td>{r.value}</td><td>{r.key}</td><td class="r">{num(r.requests)}</td><td class="r">{num(r.errors)}</td><td class="r">{num(r.prompt_tokens + r.completion_tokens)}</td><td class="r">{usd(r.cost_usd)}</td></tr>
          {:else}
            <tr><td colspan="6" class="empty">No requests carried this tag in the period.</td></tr>
          {/each}
        </tbody>
      </table>
    </div>
  </section>
{/if}

<style>
  .filters { padding: 12px 14px; display: flex; flex-direction: column; gap: 10px; margin-bottom: 12px; }
  .grow > :global(.field) { flex: 1 1 160px; }
  .group { gap: 6px; }
  .chip { display: inline-flex; align-items: center; height: 24px; padding: 0 8px; border-radius: var(--radius); border: 1px solid var(--border-strong); background: var(--surface-2); font-size: 12px; color: var(--text-secondary); cursor: pointer; user-select: none; }
  .chip input { position: absolute; opacity: 0; pointer-events: none; }
  .chip.on { background: var(--accent-soft); border-color: rgba(59, 130, 246, 0.5); color: var(--accent-text); }
  .chip:focus-within { outline: 2px solid var(--focus); outline-offset: 2px; }
  .tags { margin-top: 16px; }
</style>
