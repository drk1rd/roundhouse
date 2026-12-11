<script>
  import { RANGES } from './format.js'
  let { hours = $bindable(24 * 7) } = $props()
</script>

<label class="field">
  Period
  <select bind:value={hours}>
    {#each RANGES as [label, h]}<option value={h}>{label}</option>{/each}
  </select>
</label>
