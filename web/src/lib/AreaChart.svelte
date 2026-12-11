<script>
  // One series over time: 2px line, ~10% area wash, hairline grid, an end
  // dot with a surface ring, and a crosshair that snaps to the nearest point.
  import { niceTicks } from './scale.js'
  import Tooltip from './Tooltip.svelte'

  let { points = [], format = String, color = 'var(--series-1)', wash = 'var(--series-1-wash)', name = '', height = 220, ariaLabel = '', partialLast = false } = $props()

  let width = $state(600)
  const pad = { top: 14, right: 16, bottom: 26, left: 52 }
  let hover = $state(-1)
  let ticks = $derived(niceTicks(Math.max(0, ...points.map((p) => p.value))))
  let top = $derived(ticks[ticks.length - 1] || 1)
  let plotW = $derived(Math.max(10, width - pad.left - pad.right))
  let plotH = $derived(height - pad.top - pad.bottom)
  let x = $derived((i) => pad.left + (points.length < 2 ? plotW / 2 : (i / (points.length - 1)) * plotW))
  let y = $derived((v) => pad.top + plotH - (v / top) * plotH)
  // With partialLast, the final (still filling) point is joined by a dashed segment.
  let solidN = $derived(partialLast && points.length > 2 ? points.length - 1 : points.length)
  let line = $derived(points.slice(0, solidN).map((p, i) => `${i ? 'L' : 'M'}${x(i).toFixed(1)},${y(p.value).toFixed(1)}`).join(''))
  let area = $derived(solidN ? `${line}L${x(solidN - 1)},${y(0)}L${x(0)},${y(0)}Z` : '')
  let tail = $derived(solidN < points.length ? `M${x(solidN - 1)},${y(points[solidN - 1].value)}L${x(points.length - 1)},${y(points[points.length - 1].value)}` : '')
  let every = $derived(Math.max(1, Math.ceil(points.length / Math.max(1, Math.floor(plotW / 72)))))

  function move(e) {
    const r = e.currentTarget.getBoundingClientRect()
    const px = e.clientX - r.left
    if (points.length < 2) return (hover = points.length - 1)
    hover = Math.max(0, Math.min(points.length - 1, Math.round(((px - pad.left) / plotW) * (points.length - 1))))
  }
  function key(e) {
    if (e.key === 'ArrowRight') hover = Math.min(points.length - 1, Math.max(0, hover) + 1)
    else if (e.key === 'ArrowLeft') hover = Math.max(0, (hover < 0 ? points.length : hover) - 1)
  }
</script>

<div class="wrap" bind:clientWidth={width}>
  <svg {width} {height} role="img" aria-label={ariaLabel}>
    {#each ticks as t}
      <line x1={pad.left} x2={width - pad.right} y1={y(t)} y2={y(t)} class={t === 0 ? 'base' : 'grid'} />
      <text x={pad.left - 10} y={y(t)} dy="0.32em" text-anchor="end" class="tick">{format(t)}</text>
    {/each}
    {#each points as p, i}
      {#if i % every === 0}<text x={x(i)} y={height - 6} text-anchor="middle" class="tick">{p.label}</text>{/if}
    {/each}
    <path d={area} fill={wash} />
    <path d={line} fill="none" stroke={color} stroke-width="2" stroke-linejoin="round" stroke-linecap="round" />
    {#if tail}<path d={tail} fill="none" stroke={color} stroke-width="2" stroke-dasharray="3 4" opacity="0.7" />{/if}
    {#if hover >= 0}
      <line x1={x(hover)} x2={x(hover)} y1={pad.top} y2={y(0)} class="cross" />
      <circle cx={x(hover)} cy={y(points[hover].value)} r="4.5" fill={color} stroke="var(--surface-1)" stroke-width="2" />
    {:else if points.length}
      <circle cx={x(points.length - 1)} cy={y(points[points.length - 1].value)} r="4.5" fill={color} stroke="var(--surface-1)" stroke-width="2" />
    {/if}
    <!-- svelte-ignore a11y_no_noninteractive_tabindex, a11y_no_noninteractive_element_interactions -->
    <rect x={pad.left - 8} y={pad.top} width={plotW + 16} height={plotH} fill="transparent" tabindex="0" role="graphics-symbol"
      aria-label="{ariaLabel}. Use the arrow keys to read values."
      onpointermove={move} onpointerleave={() => (hover = -1)} onkeydown={key} onblur={() => (hover = -1)} />
  </svg>
  <Tooltip visible={hover >= 0} x={hover >= 0 ? x(hover) : 0} y={hover >= 0 ? y(points[hover].value) : 0}
    title={hover >= 0 ? points[hover].label : ''}
    rows={hover >= 0 ? [{ color, value: format(points[hover].value), label: name }] : []} />
</div>

<style>
  .wrap { position: relative; width: 100%; }
  svg { display: block; overflow: visible; }
  .grid { stroke: var(--grid); }
  .base { stroke: var(--axis); }
  .cross { stroke: var(--axis); }
  .tick { fill: var(--text-tertiary); font-size: 11px; font-variant-numeric: tabular-nums; }
  rect[tabindex]:focus { outline: none; }
</style>
