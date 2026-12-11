<script>
  import { api } from '../lib/api.js'
  import { num, ms, until } from '../lib/format.js'
  import PageHeader from '../lib/PageHeader.svelte'
  import Status from '../lib/Status.svelte'
  import Icon from '../lib/Icon.svelte'

  let data = $state(null)
  let error = $state('')
  let updated = $state(null)

  async function load() {
    try {
      data = await api('/admin/api/providers')
      updated = new Date()
      error = ''
    } catch (e) {
      error = e.message
    }
  }
  $effect(() => {
    load()
    const t = setInterval(load, 10000)
    return () => clearInterval(t)
  })
  let keys = $derived(data ? data.providers.flatMap((p) => p.keys.map((k) => ({ ...k, provider: p.name }))) : [])
  let counts = $derived({
    keys: keys.length,
    healthy: keys.filter((k) => k.state === 'healthy').length,
    open: data ? data.targets.filter((t) => t.state !== 'closed').length : 0,
    targets: data ? data.targets.length : 0,
  })
</script>

<PageHeader title="Provider health" description="Live health of every provider key and every model circuit on this instance. Refreshes every 10 seconds.">
  {#if updated}<span class="faint small">Updated {updated.toLocaleTimeString()}</span>{/if}
  <button class="btn" onclick={load}><Icon name="refresh" size={14} />Refresh</button>
</PageHeader>

{#if error}<div class="error-box" role="alert"><Icon name="alert" />{error}</div>{/if}

{#if data}
  <div class="summary">
    <div class="card sum"><div class="faint small">Provider keys healthy</div><div class="big num">{counts.healthy}<span class="faint">&nbsp;/&nbsp;{counts.keys}</span></div></div>
    <div class="card sum"><div class="faint small">Circuits open</div><div class="big num" class:bad={counts.open > 0}>{counts.open}<span class="faint">&nbsp;/&nbsp;{counts.targets}</span></div></div>
  </div>

  <section class="card">
    <div class="card-head"><div><h2>Provider keys</h2> <span class="card-sub">Rate-limited keys rest; rejected keys are parked and probed later.</span></div></div>
    <div class="table-wrap">
      <table>
        <thead><tr><th>Provider</th><th>Key</th><th>State</th><th class="r">In flight</th><th class="r">Succeeded</th><th class="r">Failed</th><th>Last error</th></tr></thead>
        <tbody>
          {#each keys as k}
            <tr>
              <td><strong>{k.provider}</strong></td><td class="mono">{k.label}</td>
              <td><span class="row"><Status state={k.state} />{#if k.available_at}<span class="faint small">back {until(k.available_at)}</span>{/if}</span></td>
              <td class="r">{num(k.in_flight)}</td><td class="r">{num(k.successes)}</td><td class="r">{num(k.failures)}</td>
              <td class="faint small err wrap">{k.last_error || ''}</td>
            </tr>
          {/each}
        </tbody>
      </table>
    </div>
  </section>

  <section class="card">
    <div class="card-head"><div><h2>Model circuits</h2> <span class="card-sub">A failing model is skipped until a probe succeeds.</span></div></div>
    <div class="table-wrap">
      <table>
        <thead><tr><th>Provider</th><th>Model</th><th>Circuit</th><th class="r">Recent OK</th><th class="r">Recent failures</th><th class="r" title="Recent share of failed calls, weighted toward the latest">Error rate</th><th class="r">Latency</th><th class="r">First token</th><th>Last error</th></tr></thead>
        <tbody>
          {#each data.targets as t}
            <tr>
              <td><strong>{t.provider}</strong></td><td>{t.model}</td>
              <td><span class="row"><Status state={t.state} />{#if t.open_until}<span class="faint small">probe {until(t.open_until)}</span>{/if}</span></td>
              <td class="r">{num(t.recent_ok)}</td><td class="r">{num(t.recent_failures)}</td><td class="r">{t.error_rate ? (t.error_rate * 100).toFixed(t.error_rate < 0.1 ? 1 : 0) + '%' : '0%'}</td>
              <td class="r">{ms(t.latency_ms)}</td><td class="r">{ms(t.ttft_ms)}</td>
              <td class="faint small err wrap">{t.last_error || ''}</td>
            </tr>
          {:else}
            <tr><td colspan="9" class="empty">No traffic since this instance started.</td></tr>
          {/each}
        </tbody>
      </table>
    </div>
  </section>
{/if}

<style>
  .summary { display: grid; grid-template-columns: repeat(auto-fit, minmax(200px, 1fr)); gap: 12px; margin-bottom: 12px; }
  .sum { padding: 12px 14px; }
  .big { font-size: 21px; font-weight: 600; color: var(--text-strong); margin-top: 2px; }
  .big.bad { color: var(--crit-text); }
  section { margin-bottom: 12px; }
  .err { max-width: 320px; overflow-wrap: anywhere; }
</style>
