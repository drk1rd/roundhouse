<script>
  // A metric tile: label, value and change against the previous period.
  // The delta's colour says whether the change is good (upIsGood decides).
  let { label, value, delta = null, upIsGood = true } = $props()
  let dir = $derived(delta == null || !isFinite(delta) || Math.abs(delta) < 0.005 ? 0 : delta > 0 ? 1 : -1)
  let good = $derived(dir === 0 ? null : (dir > 0) === upIsGood)
</script>

<div class="stat">
  <div class="label">{label}</div>
  <div class="value num">{value}</div>
  <div class="foot num">
    {#if dir !== 0}
      <span class="delta" class:good={good === true} class:bad={good === false}>{dir > 0 ? '+' : '-'}{Math.abs(delta * 100).toFixed(Math.abs(delta) < 0.1 ? 1 : 0)}%</span>
      <span class="faint">vs prior period</span>
    {:else if delta != null}
      <span class="faint">No change vs prior period</span>
    {:else}
      <span class="faint">No prior data</span>
    {/if}
  </div>
</div>

<style>
  .stat { display: flex; flex-direction: column; gap: 3px; padding: 12px 14px; min-width: 0; }
  .label { font-size: 11.5px; color: var(--text-secondary); }
  .value { font-size: 21px; font-weight: 600; color: var(--text-strong); letter-spacing: -0.01em; line-height: 1.25; }
  .foot { display: flex; gap: 6px; align-items: center; font-size: 11.5px; white-space: nowrap; }
  .delta { font-weight: 600; color: var(--text-secondary); }
  .delta.good { color: var(--good-text); }
  .delta.bad { color: var(--crit-text); }
</style>
