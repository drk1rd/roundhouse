<script>
  import { api, qs } from '../lib/api.js'
  import { num, usd, pct, ms, ago, RANGES } from '../lib/format.js'
  import { fillBuckets, bucketLabel } from '../lib/buckets.js'
  import PageHeader from '../lib/PageHeader.svelte'
  import RangePicker from '../lib/RangePicker.svelte'
  import ChartCard from '../lib/ChartCard.svelte'
  import ColumnChart from '../lib/ColumnChart.svelte'
  import AreaChart from '../lib/AreaChart.svelte'
  import BarList from '../lib/BarList.svelte'
  import Stat from '../lib/Stat.svelte'
  import Status from '../lib/Status.svelte'

  let hours = $state(24 * 7)
  let loading = $state(true)
  let error = $state('')
  let total = $state(null)
  let prev = $state(null)
  let series = $state([])
  let byKey = $state([])
  let byModel = $state([])
  let byProvider = $state([])
  let recent = $state([])
  let fc = $state([])
  let unit = $derived(RANGES.find((r) => r[1] === hours)?.[2] ?? 'day')

  async function load() {
    loading = true
    error = ''
    const now = Date.now()
    const from = new Date(now - hours * 3600e3).toISOString()
    const prevFrom = new Date(now - 2 * hours * 3600e3).toISOString()
    try {
      const [t, p, s, k, m, pr] = await Promise.all([
        api('/admin/api/usage' + qs({ from })),
        api('/admin/api/usage' + qs({ from: prevFrom, to: from })),
        api('/admin/api/usage' + qs({ from, group_by: unit })),
        api('/admin/api/usage' + qs({ from, group_by: 'key' })),
        api('/admin/api/usage' + qs({ from, group_by: 'model' })),
        api('/admin/api/usage' + qs({ from, group_by: 'provider' })),
      ])
      recent = (await api('/admin/api/requests' + qs({ fallback: 'true', limit: 8 }))).data
      api('/admin/api/forecast').then((r) => (fc = r.data.filter((x) => x.projected_month_usd > 0 || x.monthly_budget_usd > 0).slice(0, 8))).catch(() => {})
      total = t.data[0] ?? null
      prev = p.data[0] ?? null
      series = fillBuckets(s.data, hours, unit, unit)
      byKey = k.data.slice(0, 8)
      byModel = m.data.slice(0, 8)
      byProvider = pr.data.slice(0, 8)
    } catch (e) {
      error = e.message
    } finally {
      loading = false
    }
  }
  $effect(() => {
    hours
    load()
  })

  const rate = (r, f) => (r?.requests ? r[f] / r.requests : 0)
  const change = (cur, before) => (before ? (cur - before) / before : null)
  let d = $derived({
    spend: change(total?.cost_usd ?? 0, prev?.cost_usd),
    requests: change(total?.requests ?? 0, prev?.requests),
    errors: change(rate(total, 'errors'), rate(prev, 'errors')),
    fallbacks: change(rate(total, 'fallbacks'), rate(prev, 'fallbacks')),
    latency: change(total?.avg_latency_ms ?? 0, prev?.avg_latency_ms),
    tokens: change((total?.prompt_tokens ?? 0) + (total?.completion_tokens ?? 0), prev ? prev.prompt_tokens + prev.completion_tokens : 0),
  })

  const ok = 'var(--series-1)'
  const bad = 'var(--series-2)'
  // The last bucket is still filling up; it is labelled and drawn as partial.
  const lbl = (t, i, n) => (i === n - 1 ? (unit === 'hour' ? 'Now' : 'Today') : bucketLabel(t, unit))
  let reqPoints = $derived(series.map(({ t, row }, i) => ({
    label: lbl(t, i, series.length), values: [(row?.requests ?? 0) - (row?.errors ?? 0), row?.errors ?? 0],
  })))
  let spendPoints = $derived(series.map(({ t, row }, i) => ({ label: lbl(t, i, series.length), value: row?.cost_usd ?? 0 })))
  const path = (r) => r.attempt_chain.map((a) => a.provider + (a.skipped ? ' (skipped)' : a.class ? ` (${a.status || a.class})` : '')).join('  >  ')
  const details = (r) => [
    { value: num(r.row.requests), label: 'requests' },
    { value: num(r.row.prompt_tokens + r.row.completion_tokens), label: 'tokens' },
    { value: pct(rate(r.row, 'errors')), label: 'errors' },
    { value: pct(rate(r.row, 'fallbacks')), label: 'needed a fallback' },
  ]
  const listCols = (name) => [
    { label: name, get: (r) => r.label },
    { label: 'Spend', right: true, get: (r) => usd(r.value) },
    { label: 'Requests', right: true, get: (r) => num(r.row.requests) },
    { label: 'Errors', right: true, get: (r) => pct(rate(r.row, 'errors')) },
  ]
  const rows = (list, g) => list.map((r) => ({ label: r.group[g] || '(none)', value: r.cost_usd, row: r }))
  let keyRows = $derived(rows(byKey, 'key'))
  let modelRows = $derived(rows(byModel, 'model'))
  let providerRows = $derived(rows(byProvider, 'provider'))
  let periodLabel = $derived(RANGES.find((r) => r[1] === hours)[0])
</script>

<PageHeader title="Overview" description="Traffic, spend and reliability across every application and provider.">
  <RangePicker bind:hours />
</PageHeader>

{#if error}<div class="error-box" role="alert">{error}</div>{/if}

<section class="card metrics" class:loading>
  <Stat label="Spend" value={usd(total?.cost_usd ?? 0)} delta={d.spend} upIsGood={false} />
  <Stat label="Requests" value={num(total?.requests ?? 0)} delta={d.requests} />
  <Stat label="Error rate" value={pct(rate(total, 'errors'))} delta={d.errors} upIsGood={false} />
  <Stat label="Needed a fallback" value={pct(rate(total, 'fallbacks'))} delta={d.fallbacks} upIsGood={false} />
  <Stat label="Avg latency" value={ms(total?.avg_latency_ms)} delta={d.latency} upIsGood={false} />
  <Stat label="Tokens" value={num((total?.prompt_tokens ?? 0) + (total?.completion_tokens ?? 0))} delta={d.tokens} />
</section>

<div class="grid-2">
  <ChartCard title="Spend" subtitle="USD per {unit}, UTC" {loading} empty={!total}
    columns={[{ label: unit === 'hour' ? 'Hour' : 'Day', get: (p) => p.label }, { label: 'Spend', right: true, get: (p) => usd(p.value) }]}
    rows={spendPoints}>
    <AreaChart points={spendPoints} format={usd} name="spend" partialLast ariaLabel="Spend per {unit}" />
  </ChartCard>
  <ChartCard title="Requests" subtitle="Per {unit}, UTC" {loading} empty={!total}
    legend={[{ name: 'Succeeded', color: ok }, { name: 'Failed', color: bad }]}
    columns={[
      { label: unit === 'hour' ? 'Hour' : 'Day', get: (p) => p.label },
      { label: 'Succeeded', right: true, get: (p) => num(p.values[0]) },
      { label: 'Failed', right: true, get: (p) => num(p.values[1]) },
    ]}
    rows={reqPoints}>
    <ColumnChart points={reqPoints} series={[{ name: 'Succeeded', color: ok }, { name: 'Failed', color: bad }]} format={num} partialLast ariaLabel="Requests per {unit}" />
  </ChartCard>
</div>

<div class="grid-3">
  <ChartCard title="Applications" subtitle="By virtual key" {loading} empty={!keyRows.length} columns={listCols('Key')} rows={keyRows}>
    <BarList rows={keyRows} format={usd} {details} ariaLabel="Spend by application" />
  </ChartCard>
  <ChartCard title="Models" subtitle="By requested model" {loading} empty={!modelRows.length} columns={listCols('Model')} rows={modelRows}>
    <BarList rows={modelRows} format={usd} {details} ariaLabel="Spend by model" />
  </ChartCard>
  <ChartCard title="Providers" subtitle="By serving provider" {loading} empty={!providerRows.length} columns={listCols('Provider')} rows={providerRows}>
    <BarList rows={providerRows} format={usd} {details} ariaLabel="Spend by provider" />
  </ChartCard>
</div>

<section class="card recent" class:loading>
  <div class="card-head">
    <div><h2>Month-end forecast</h2> <span class="card-sub">At the last 7 days' pace, against monthly budgets</span></div>
  </div>
  <div class="table-wrap">
    <table>
      <thead><tr><th>Who</th><th class="r">So far</th><th class="r">A day</th><th class="r">Projected</th><th class="r">Budget</th><th>Outlook</th></tr></thead>
      <tbody>
        {#each fc as f (f.kind + f.name)}
          <tr>
            <td><span class="strong">{f.name}</span> <span class="faint small">{f.kind}</span></td>
            <td class="r">${f.month_to_date_usd.toFixed(2)}</td>
            <td class="r">${f.daily_rate_usd.toFixed(2)}</td>
            <td class="r strong">${f.projected_month_usd.toFixed(2)}</td>
            <td class="r faint">{f.monthly_budget_usd ? '$' + f.monthly_budget_usd.toFixed(2) : 'None'}</td>
            <td>{#if f.over_budget}<span class="status critical small">Over{f.runs_out_on ? ', runs out ' + new Date(f.runs_out_on).toLocaleDateString(undefined, { month: 'short', day: 'numeric', timeZone: 'UTC' }) : ''}</span>
              {:else if f.monthly_budget_usd}<span class="status good small">{Math.round((f.projected_share || 0) * 100)}% of budget</span>{:else}<span class="faint small">No budget</span>{/if}</td>
          </tr>
        {:else}
          <tr><td colspan="6" class="empty">No spend this month yet.</td></tr>
        {/each}
      </tbody>
    </table>
  </div>
</section>

<section class="card recent" class:loading>
  <div class="card-head">
    <div><h2>Recent failovers</h2> <span class="card-sub">Requests that needed more than their first choice</span></div>
    <a class="btn sm" href="#/requests">Open request log</a>
  </div>
  <div class="table-wrap">
    <table>
      <thead><tr><th>Time</th><th>Application</th><th>Model</th><th>Path taken</th><th>Result</th><th class="r">Latency</th></tr></thead>
      <tbody>
        {#each recent as r (r.id)}
          <tr class="click" onclick={() => (location.hash = '#/requests/' + r.id)}>
            <td class="faint">{ago(r.created_at)}</td>
            <td class="strong">{r.key}</td>
            <td>{r.model}</td>
            <td class="mono faint">{path(r)}</td>
            <td><Status state={r.status} /></td>
            <td class="r">{ms(r.latency_ms)}</td>
          </tr>
        {:else}
          <tr><td colspan="6" class="empty">No failovers. Every request was served by its first choice.</td></tr>
        {/each}
      </tbody>
    </table>
  </div>
</section>

<style>
  .recent { margin-top: 12px; }
  .click { cursor: pointer; }
  .strong { color: var(--text-strong); font-weight: 500; }
  .metrics {
    display: grid; grid-template-columns: repeat(6, minmax(0, 1fr));
    margin-bottom: 12px; overflow: hidden;
  }
  .metrics > :global(*) { border-left: 1px solid var(--border); }
  .metrics > :global(*:first-child) { border-left: 0; }
  .grid-3 { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(100%, 280px), 1fr)); gap: 12px; margin-top: 12px; }
  @media (max-width: 1100px) {
    .metrics { grid-template-columns: repeat(3, minmax(0, 1fr)); }
    .metrics > :global(*) { border-left: 0; border-top: 1px solid var(--border); }
    .metrics > :global(*:nth-child(-n + 3)) { border-top: 0; }
  }
  @media (max-width: 560px) {
    .metrics { grid-template-columns: repeat(2, minmax(0, 1fr)); }
    .metrics > :global(*:nth-child(3)) { border-top: 1px solid var(--border); }
  }
</style>
