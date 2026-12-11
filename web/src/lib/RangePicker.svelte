<script>
  import { RANGES } from './format.js'
  let { hours = $bindable(24 * 7) } = $props()
  const short = { 24: '24h', 168: '7d', 720: '30d', 2160: '90d' }
</script>

<div class="segmented" role="group" aria-label="Period">
  {#each RANGES as [label, h]}
    <button type="button" aria-pressed={hours === h} title={label} onclick={() => (hours = h)}>{short[h]}</button>
  {/each}
</div>
