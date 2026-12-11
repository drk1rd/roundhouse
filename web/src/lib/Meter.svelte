<script>
  // Spend against a budget. Fill carries severity (accent -> warning ->
  // critical); the track is a light step of the same ramp. Text states it.
  import { usd } from './format.js'
  let { used = 0, limit = 0, label = '' } = $props()
  let ratio = $derived(limit > 0 ? used / limit : 0)
  let level = $derived(ratio >= 1 ? 'critical' : ratio >= 0.8 ? 'warning' : 'ok')
</script>

<div class="meter" role="meter" aria-valuemin="0" aria-valuemax={limit} aria-valuenow={used} aria-label="{label} spend">
  <div class="text small"><span>{label}</span><span class="num">{usd(used)} of {usd(limit)}</span></div>
  <div class="track"><div class="fill {level}" style:width="{Math.min(100, ratio * 100)}%"></div></div>
</div>

<style>
  .meter { min-width: 150px; }
  .text { display: flex; justify-content: space-between; gap: 8px; color: var(--text-secondary); font-size: 12px; }
  .text .num { color: var(--text-primary); }
  .track { height: 5px; border-radius: 3px; background: var(--surface-3); overflow: hidden; margin-top: 5px; }
  .fill { height: 100%; border-radius: 3px; }
  .ok { background: var(--series-1); }
  .warning { background: var(--status-warning); }
  .critical { background: var(--status-critical); }
</style>
