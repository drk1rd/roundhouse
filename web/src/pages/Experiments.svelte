<script>
  import { api } from '../lib/api.js'
  import PageHeader from '../lib/PageHeader.svelte'
  import Icon from '../lib/Icon.svelte'

  const groups = [['model', 'Model name'], ['upstream_model', 'Provider and model'], ['prompt_version', 'Prompt version'], ['application', 'Application']]
  let by = $state('model')
  let rows = $state([])
  let shadow = $state([])
  let error = $state('')
  let loading = $state(true)

  async function load() {
    loading = true
    try {
      const from = new Date(Date.now() - 30 * 86400e3).toISOString()
      const [f, s] = await Promise.all([
        api('/admin/api/feedback?group_by=' + by),
        api('/admin/api/usage/tags?' + new URLSearchParams({ from, tag: 'shadow', group_by: 'key' })).catch(() => ({ data: [] })),
      ])
      rows = f.data
      shadow = s.data
      error = ''
    } catch (e) {
      error = e.message
    } finally {
      loading = false
    }
  }
  $effect(() => {
    by
    load()
  })
  const ms = (v) => (v >= 1000 ? (v / 1000).toFixed(1) + ' s' : Math.round(v) + ' ms')
</script>

<PageHeader title="Experiments" description="Compare models, providers and prompt versions by outcome. Applications report a score for a request with POST /v1/feedback; shadow traffic sends a copy of real requests to a candidate model.">
  <button class="btn" onclick={load}><Icon name="refresh" size={14} />Refresh</button>
</PageHeader>

{#if error}<div class="error-box" role="alert"><Icon name="alert" />{error}</div>{/if}

<section class="card" class:loading>
  <div class="card-head">
    <div><h2>Feedback</h2> <span class="card-sub">Last 30 days, scored requests only</span></div>
    <div class="seg">{#each groups as [id, label]}<button class:on={by === id} onclick={() => (by = id)}>{label}</button>{/each}</div>
  </div>
  <div class="table-wrap">
    <table>
      <thead><tr><th>{groups.find((g) => g[0] === by)[1]}</th><th class="r">Scored</th><th class="r">Average score</th><th class="r">Range</th><th class="r">Average cost</th><th class="r">Average latency</th></tr></thead>
      <tbody>
        {#each rows as r (r.group)}
          <tr><td class="strong">{r.group || '(none)'}</td><td class="r">{r.count}</td><td class="r strong">{r.avg_score.toFixed(2)}</td><td class="r faint">{r.min_score} to {r.max_score}</td><td class="r">${r.avg_cost_usd.toFixed(5)}</td><td class="r">{ms(r.avg_latency_ms)}</td></tr>
        {:else}
          <tr><td colspan="6" class="empty">No feedback yet. Send <code>{'{"request_id": "<X-Request-Id>", "score": 1}'}</code> to <code>POST /v1/feedback</code> with the application's key.</td></tr>
        {/each}
      </tbody>
    </table>
  </div>
</section>

<section class="card" class:loading style="margin-top:12px">
  <div class="card-head"><div><h2>Shadow traffic</h2> <span class="card-sub">Copies sent to candidate models, last 30 days. Set shadow on a model to start.</span></div></div>
  <div class="table-wrap">
    <table>
      <thead><tr><th>Candidate model</th><th>Application</th><th class="r">Requests</th><th class="r">Error rate</th><th class="r">Tokens</th><th class="r">Spend</th></tr></thead>
      <tbody>
        {#each shadow as s}
          <tr><td class="strong">{s.value}</td><td>{s.key}</td><td class="r">{s.requests}</td><td class="r">{s.requests ? ((s.errors / s.requests) * 100).toFixed(1) : 0}%</td><td class="r">{(s.prompt_tokens + s.completion_tokens).toLocaleString()}</td><td class="r">${(s.cost_usd || 0).toFixed(4)}</td></tr>
        {:else}
          <tr><td colspan="6" class="empty">No shadow traffic yet.</td></tr>
        {/each}
      </tbody>
    </table>
  </div>
</section>

<style>
  .strong { color: var(--text-strong); font-weight: 500; }
  .seg { display: inline-flex; border: 1px solid var(--border-strong); border-radius: var(--radius); overflow: hidden; }
  .seg button { all: unset; cursor: pointer; padding: 4px 10px; font-size: 12px; color: var(--text-secondary); }
  .seg button.on { background: var(--surface-2); color: var(--text-strong); }
  code { font-family: var(--mono); font-size: 12px; }
</style>
