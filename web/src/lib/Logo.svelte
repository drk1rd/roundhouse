<script>
  // The mark: a turntable on a tile, its bridge in signal red, tracks leaving it.
  let { size = 22 } = $props()
</script>

<svg width={size} height={size} viewBox="0 0 64 64" aria-hidden="true">
  <rect x="2" y="2" width="60" height="60" rx="14" fill="#0b0d0f" stroke="#3a4148" stroke-width="1.5" />
  <g stroke="#e9edf0" stroke-width="3.5" stroke-linecap="round"><path d="M44 32h12M42 23l10-7M42 41l10 7" /></g>
  <circle cx="28" cy="32" r="15" fill="none" stroke="#e9edf0" stroke-width="4" />
  <rect x="13" y="29.5" width="30" height="5" rx="2.5" fill="#e8251a" transform="rotate(-28 28 32)" />
  <circle cx="28" cy="32" r="3" fill="#e9edf0" />
</svg>
