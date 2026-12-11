<script>
  // A state shown with icon + label + status color, never color alone.
  let { state } = $props()
  const map = {
    healthy: ['good', '✓', 'Healthy'],
    closed: ['good', '✓', 'Closed'],
    ok: ['good', '✓', 'OK'],
    active: ['good', '✓', 'Active'],
    cooling: ['warning', '◷', 'Cooling'],
    half_open: ['warning', '◐', 'Probing'],
    partial: ['serious', '!', 'Partial'],
    cancelled: ['neutral', '–', 'Cancelled'],
    dead: ['critical', '✕', 'Dead'],
    open: ['critical', '✕', 'Open'],
    error: ['critical', '✕', 'Error'],
    disabled: ['neutral', '–', 'Disabled'],
    expired: ['neutral', '–', 'Expired'],
  }
  let m = $derived(map[state] || ['neutral', '•', state])
</script>

<span class="status {m[0]}"><span class="icon" aria-hidden="true">{m[1]}</span>{m[2]}</span>

<style>
  .status { display: inline-flex; align-items: center; gap: 5px; font-size: 12px; white-space: nowrap; }
  .icon {
    width: 16px; height: 16px; border-radius: 50%; display: inline-flex; align-items: center; justify-content: center;
    font-size: 10px; font-weight: 700; color: #fff;
  }
  .good .icon { background: var(--status-good); }
  .warning .icon { background: var(--status-warning); color: #0b0b0b; }
  .serious .icon { background: var(--status-serious); color: #0b0b0b; }
  .critical .icon { background: var(--status-critical); }
  .neutral .icon { background: var(--axis); color: var(--text-primary); }
</style>
