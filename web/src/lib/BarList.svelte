<script>
  // Ranked horizontal bars in one hue (one measure). The value sits at the
  // bar's tip; hover/focus shows the row's extra details.
  import { barPath } from './scale.js'
  import Tooltip from './Tooltip.svelte'

  let { rows = [], format = String, color = 'var(--series-1)', details = () => [], ariaLabel = '' } = $props()

  let width = $state(400)
  const rowH = 32
  const barH = 12
  const labelW = 140
  const valueW = 64
  let hover = $state(-1)
  let max = $derived(Math.max(0, ...rows.map((r) => r.value)) || 1)
  let barMax = $derived(Math.max(10, width - labelW - valueW - 8))
  let height = $derived(rows.length * rowH)
</script>

<div class="wrap" bind:clientWidth={width}>
  <svg {width} {height} role="img" aria-label={ariaLabel}>
    {#each rows as r, i}
      {@const w = (r.value / max) * barMax}
      <text x={labelW - 10} y={i * rowH + rowH / 2} dy="0.32em" text-anchor="end" class="label">
        {r.label.length > 22 ? r.label.slice(0, 21) + '…' : r.label}
      </text>
      <line x1={labelW} x2={labelW} y1={i * rowH + 4} y2={i * rowH + rowH - 4} class="base" />
      <path d={barPath(labelW, i * rowH + (rowH - barH) / 2, w, barH)} fill={color} class:dim={hover >= 0 && hover !== i} />
      <text x={labelW + w + 6} y={i * rowH + rowH / 2} dy="0.32em" class="value num">{format(r.value)}</text>
      <!-- Focusable so keyboard users get the same tooltip as the pointer. -->
      <!-- svelte-ignore a11y_no_noninteractive_tabindex -->
      <rect
        x="0" y={i * rowH} {width} height={rowH} fill="transparent" tabindex="0" role="graphics-symbol"
        aria-label="{r.label}: {format(r.value)}"
        onpointerenter={() => (hover = i)} onpointerleave={() => (hover = -1)}
        onfocus={() => (hover = i)} onblur={() => (hover = -1)}
      />
    {/each}
  </svg>
  <Tooltip
    visible={hover >= 0 && details(rows[hover]).length > 0}
    x={labelW + barMax / 2}
    y={hover * rowH + 4}
    title={hover >= 0 ? rows[hover].label : ''}
    rows={hover >= 0 ? details(rows[hover]) : []}
  />
</div>

<style>
  .wrap { position: relative; width: 100%; }
  svg { display: block; overflow: visible; }
  .label { fill: var(--text-primary); font-size: 12.5px; }
  .value { fill: var(--text-secondary); font-size: 12px; font-variant-numeric: tabular-nums; }
  .base { stroke: var(--axis); }
  .dim { opacity: 0.55; }
  rect[tabindex]:focus { outline: none; }
  rect[tabindex]:focus-visible { stroke: var(--focus); stroke-width: 2; }
</style>
