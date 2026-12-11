<script>
  // A state as a coloured dot and a label, never colour alone.
  let { state } = $props()
  const map = {
    healthy: ['good', 'Healthy'],
    closed: ['good', 'Closed'],
    ok: ['good', 'Success'],
    active: ['good', 'Active'],
    cooling: ['warning', 'Cooling down'],
    half_open: ['warning', 'Probing'],
    partial: ['serious', 'Partial'],
    cancelled: ['neutral', 'Cancelled'],
    dead: ['critical', 'Parked'],
    open: ['critical', 'Open'],
    error: ['critical', 'Error'],
    disabled: ['neutral', 'Disabled'],
    expired: ['neutral', 'Expired'],
  }
  let m = $derived(map[state] || ['neutral', state])
</script>

<span class="status {m[0]}">{m[1]}</span>
