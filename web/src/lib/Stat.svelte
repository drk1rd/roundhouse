<script>
  // Stat tile: label, value, optional note. Proportional figures.
  let { label, value, note = '', hero = false } = $props()
</script>

<div class="stat" class:hero>
  <div class="label muted">{label}</div>
  <div class="value">{value}</div>
  {#if note}<div class="note muted small">{note}</div>{/if}
</div>

<style>
  .stat { display: flex; flex-direction: column; gap: 2px; min-width: 120px; }
  .label { font-size: 12px; }
  .value { font-size: 22px; font-weight: 600; }
  .hero .value { font-size: 48px; line-height: 1.1; }
</style>
