<script>
  // The mark: a turntable (ring), its bridge (bar) and pivot.
  let { size = 22 } = $props()
</script>

<svg width={size} height={size} viewBox="0 0 32 32" aria-hidden="true">
  <circle cx="16" cy="16" r="12.5" fill="none" stroke="currentColor" stroke-width="3" />
  <rect x="5" y="14" width="22" height="4" rx="1" fill="var(--accent)" transform="rotate(-24 16 16)" />
  <circle cx="16" cy="16" r="3" fill="currentColor" />
</svg>
