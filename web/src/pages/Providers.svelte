<script>
  import { api } from '../lib/api.js'
  import { num, ms, until } from '../lib/format.js'
  import Status from '../lib/Status.svelte'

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
</script>

<h1>Providers</h1>
<p class="muted">Live state of every provider key and every (provider, model) circuit. Refreshes every 10 seconds{updated ? `; last at ${updated.toLocaleTimeString()}` : ''}.</p>

{#if error}<div class="error-box" role="alert">{error}</div>{/if}

{#if data}
  <section class="card">
    <h2>Provider keys</h2>
    <div class="table-wrap">
      <table>
        <thead><tr><th>Provider</th><th>Key</th><th>State</th><th class="r">In flight</th><th class="r">Succeeded</th><th class="r">Failed</th><th>Last error</th></tr></thead>
        <tbody>
          {#each data.providers as p}
            {#each p.keys as k}
              <tr>
                <td>{p.name}</td><td>{k.label}</td>
                <td><Status state={k.state} />{#if k.available_at}<span class="muted small hint">back {until(k.available_at)}</span>{/if}</td>
                <td class="r num">{num(k.in_flight)}</td><td class="r num">{num(k.successes)}</td><td class="r num">{num(k.failures)}</td>
                <td class="muted small err">{k.last_error || ''}</td>
              </tr>
            {/each}
          {/each}
        </tbody>
      </table>
    </div>
  </section>

  <section class="card">
    <h2>Circuits</h2>
    <p class="muted small">A circuit opens when a model keeps failing; Roundhouse then skips it and probes it again later. Only models that received traffic since start-up are listed.</p>
    <div class="table-wrap">
      <table>
        <thead><tr><th>Provider</th><th>Model</th><th>Circuit</th><th class="r">Recent OK</th><th class="r">Recent failures</th><th class="r">Latency</th><th class="r">First token</th><th>Last error</th></tr></thead>
        <tbody>
          {#each data.targets as t}
            <tr>
              <td>{t.provider}</td><td>{t.model}</td>
              <td><Status state={t.state} />{#if t.open_until}<span class="muted small hint">probe {until(t.open_until)}</span>{/if}</td>
              <td class="r num">{num(t.recent_ok)}</td><td class="r num">{num(t.recent_failures)}</td>
              <td class="r num">{ms(t.latency_ms)}</td><td class="r num">{ms(t.ttft_ms)}</td>
              <td class="muted small err">{t.last_error || ''}</td>
            </tr>
          {:else}
            <tr><td colspan="8" class="muted">No traffic yet.</td></tr>
          {/each}
        </tbody>
      </table>
    </div>
  </section>
{/if}

<style>
  section { margin-bottom: 16px; }
  h2 { margin-bottom: 8px; }
  .hint { margin-left: 6px; }
  .err { max-width: 360px; overflow-wrap: anywhere; }
</style>
