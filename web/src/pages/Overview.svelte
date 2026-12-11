<script>
  import { api, qs } from '../lib/api.js'
  import { num, usd, pct, ms, RANGES, rangeFrom } from '../lib/format.js'
  import { fillBuckets, bucketLabel } from '../lib/buckets.js'
  import RangePicker from '../lib/RangePicker.svelte'
  import ChartCard from '../lib/ChartCard.svelte'
  import ColumnChart from '../lib/ColumnChart.svelte'
  import BarList from '../lib/BarList.svelte'
  import Stat from '../lib/Stat.svelte'

  let hours = $state(24 * 7)
  let loading = $state(true)
  let error = $state('')
  let total = $state(null)
  let series = $state([])
  let byKey = $state([])
  let byModel = $state([])
  let unit = $derived(RANGES.find((r) => r[1] === hours)?.[2] ?? 'day')

  async function load() {
    loading = true
    error = ''
    const from = rangeFrom(hours)
    try {
      const [t, s, k, m] = await Promise.all([
        api('/admin/api/usage' + qs({ from })),
        api('/admin/api/usage' + qs({ from, group_by: unit })),
        api('/admin/api/usage' + qs({ from, group_by: 'key' })),
        api('/admin/api/usage' + qs({ from, group_by: 'model' })),
      ])
      total = t.data[0] ?? null
      series = fillBuckets(s.data, hours, unit, unit)
      byKey = k.data.slice(0, 10)
      byModel = m.data.slice(0, 10)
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

  const ok = 'var(--series-1)'
  const bad = 'var(--series-2)'
  let reqPoints = $derived(
    series.map(({ t, row }) => ({
      label: bucketLabel(t, unit),
      values: [(row?.requests ?? 0) - (row?.errors ?? 0), row?.errors ?? 0],
    })),
  )
  let spendPoints = $derived(series.map(({ t, row }) => ({ label: bucketLabel(t, unit), values: [row?.cost_usd ?? 0] })))
  const details = (r) => [
    { value: num(r.requests), label: 'requests' },
    { value: num(r.prompt_tokens + r.completion_tokens), label: 'tokens' },
    { value: pct(r.requests ? r.errors / r.requests : 0), label: 'errors' },
    { value: pct(r.requests ? r.fallbacks / r.requests : 0), label: 'needed a fallback' },
  ]
  const usageCols = (name) => [
    { label: name, get: (r) => r.label },
    { label: 'Cost', right: true, get: (r) => usd(r.value) },
    { label: 'Requests', right: true, get: (r) => num(r.row.requests) },
    { label: 'Tokens', right: true, get: (r) => num(r.row.prompt_tokens + r.row.completion_tokens) },
  ]
  let keyRows = $derived(byKey.map((r) => ({ label: r.group.key, value: r.cost_usd, row: r, ...r })))
  let modelRows = $derived(byModel.map((r) => ({ label: r.group.model, value: r.cost_usd, row: r, ...r })))
</script>

<div class="head row">
  <h1>Overview</h1>
</div>
<div class="filters row"><RangePicker bind:hours /></div>

{#if error}<div class="error-box" role="alert">{error}</div>{/if}

<section class="card stats" class:loading>
  <Stat hero label="Spend" value={usd(total?.cost_usd ?? 0)} note={RANGES.find((r) => r[1] === hours)[0]} />
  <div class="tiles">
    <Stat label="Requests" value={num(total?.requests ?? 0)} />
    <Stat label="Error rate" value={pct(total?.requests ? total.errors / total.requests : 0)} />
    <Stat label="Needed a fallback" value={pct(total?.requests ? total.fallbacks / total.requests : 0)} />
    <Stat label="Avg latency" value={ms(total?.avg_latency_ms)} />
    <Stat label="Avg time to first token" value={ms(total?.avg_ttft_ms)} note="streams" />
    <Stat label="Tokens" value={num((total?.prompt_tokens ?? 0) + (total?.completion_tokens ?? 0))} />
  </div>
</section>

<div class="grid-2">
  <ChartCard
    title="Requests" subtitle="Per {unit}, UTC" {loading} empty={!total}
    legend={[{ name: 'Succeeded', color: ok }, { name: 'Failed', color: bad }]}
    columns={[
      { label: unit === 'hour' ? 'Hour' : 'Day', get: (p) => p.label },
      { label: 'Succeeded', right: true, get: (p) => num(p.values[0]) },
      { label: 'Failed', right: true, get: (p) => num(p.values[1]) },
    ]}
    rows={reqPoints}
  >
    <ColumnChart points={reqPoints} series={[{ name: 'Succeeded', color: ok }, { name: 'Failed', color: bad }]} format={num} ariaLabel="Requests per {unit}" />
  </ChartCard>
  <ChartCard
    title="Spend" subtitle="USD per {unit}, UTC" {loading} empty={!total}
    columns={[{ label: unit === 'hour' ? 'Hour' : 'Day', get: (p) => p.label }, { label: 'Spend', right: true, get: (p) => usd(p.values[0]) }]}
    rows={spendPoints}
  >
    <ColumnChart points={spendPoints} series={[{ name: 'Spend', color: ok }]} format={usd} ariaLabel="Spend per {unit}" />
  </ChartCard>
  <ChartCard title="Top applications by spend" subtitle="Virtual keys" {loading} empty={!keyRows.length} columns={usageCols('Key')} rows={keyRows}>
    <BarList rows={keyRows} format={usd} {details} ariaLabel="Spend by application" />
  </ChartCard>
  <ChartCard title="Top models by spend" subtitle="As requested by applications" {loading} empty={!modelRows.length} columns={usageCols('Model')} rows={modelRows}>
    <BarList rows={modelRows} format={usd} {details} ariaLabel="Spend by model" />
  </ChartCard>
</div>

<style>
  .head { justify-content: space-between; margin-bottom: 12px; }
  .filters { margin-bottom: 16px; }
  .stats { display: flex; gap: 28px; flex-wrap: wrap; align-items: center; margin-bottom: 16px; }
  .tiles { display: grid; grid-template-columns: repeat(auto-fit, minmax(140px, 1fr)); gap: 16px 24px; flex: 1; }
</style>
