<script>
  import { api, qs } from '../lib/api.js'
  import { num, usd, pct, ms, rangeFrom, toCSV, download } from '../lib/format.js'
  import RangePicker from '../lib/RangePicker.svelte'

  const dims = [
    ['key', 'Application key'],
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
      const r = await api('/admin/api/usage' + qs({ from, group_by: groupBy.join(','), ...filters }))
      rows = r.data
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

  const fmtGroup = (d, v) => (d === 'day' ? new Date(v).toISOString().slice(0, 10) : d === 'hour' ? new Date(v).toISOString().slice(0, 13) + ':00Z' : v || '–')
  let cols = $derived([
    ...groupBy.map((d) => ({ label: dims.find((x) => x[0] === d)[1], get: (r) => fmtGroup(d, r.group[d]) })),
    { label: 'Requests', right: true, get: (r) => num(r.requests), raw: (r) => r.requests },
    { label: 'Errors', right: true, get: (r) => pct(r.requests ? r.errors / r.requests : 0), raw: (r) => r.errors },
    { label: 'Fallbacks', right: true, get: (r) => pct(r.requests ? r.fallbacks / r.requests : 0), raw: (r) => r.fallbacks },
    { label: 'Prompt tokens', right: true, get: (r) => num(r.prompt_tokens), raw: (r) => r.prompt_tokens },
    { label: 'Completion tokens', right: true, get: (r) => num(r.completion_tokens), raw: (r) => r.completion_tokens },
    { label: 'Cost', right: true, get: (r) => usd(r.cost_usd), raw: (r) => r.cost_usd },
    { label: 'Avg latency', right: true, get: (r) => ms(r.avg_latency_ms), raw: (r) => r.avg_latency_ms },
  ])

  function exportCSV() {
    const c = cols.map((x) => ({ label: x.label, get: x.raw ?? x.get }))
    download(`roundhouse-usage-${new Date().toISOString().slice(0, 10)}.csv`, toCSV(rows, c))
  }
</script>

<h1>Usage</h1>
<p class="muted">Totals from hourly rollups. Times are UTC.</p>

<div class="card controls">
  <div class="row">
    <RangePicker bind:hours />
    <label class="field">Key<input bind:value={filters.key} placeholder="any" onchange={load} /></label>
    <label class="field">Model<input bind:value={filters.model} placeholder="any" onchange={load} /></label>
    <label class="field">Provider<input bind:value={filters.provider} placeholder="any" onchange={load} /></label>
    <label class="field">Split by tag<input bind:value={tagName} placeholder="e.g. team" onchange={load} /></label>
  </div>
  <fieldset class="row">
    <legend class="muted small">Group by</legend>
    {#each dims as [id, label]}
      <label class="check"><input type="checkbox" bind:checked={groups[id]} /> {label}</label>
    {/each}
  </fieldset>
</div>

{#if error}<div class="error-box" role="alert">{error}</div>{/if}

<section class="card" class:loading>
  <div class="row between">
    <h2>{rows.length} row{rows.length === 1 ? '' : 's'}</h2>
    <button onclick={exportCSV} disabled={!rows.length}>Export CSV</button>
  </div>
  <div class="table-wrap">
    <table>
      <thead><tr>{#each cols as c}<th class:r={c.right}>{c.label}</th>{/each}</tr></thead>
      <tbody>
        {#each rows as r}
          <tr>{#each cols as c}<td class:r={c.right} class:num={c.right}>{c.get(r)}</td>{/each}</tr>
        {:else}
          <tr><td colspan={cols.length} class="muted">No usage for this selection.</td></tr>
        {/each}
      </tbody>
    </table>
  </div>
</section>

{#if tagName}
  <section class="card tags" class:loading>
    <h2>By tag “{tagName}”</h2>
    <div class="table-wrap">
      <table>
        <thead><tr><th>{tagName}</th><th>Key</th><th class="r">Requests</th><th class="r">Errors</th><th class="r">Tokens</th><th class="r">Cost</th></tr></thead>
        <tbody>
          {#each tagRows as r}
            <tr><td>{r.value}</td><td>{r.key}</td><td class="r num">{num(r.requests)}</td><td class="r num">{num(r.errors)}</td><td class="r num">{num(r.prompt_tokens + r.completion_tokens)}</td><td class="r num">{usd(r.cost_usd)}</td></tr>
          {:else}
            <tr><td colspan="6" class="muted">No requests carried this tag in the period.</td></tr>
          {/each}
        </tbody>
      </table>
    </div>
  </section>
{/if}

<style>
  .controls { display: flex; flex-direction: column; gap: 12px; margin-bottom: 16px; }
  fieldset { border: none; padding: 0; margin: 0; gap: 14px; }
  legend { padding: 0; margin-right: 6px; float: left; }
  .check { display: flex; gap: 5px; align-items: center; }
  .between { justify-content: space-between; margin-bottom: 8px; }
  .tags { margin-top: 16px; }
</style>
