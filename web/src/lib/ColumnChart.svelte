<script>
  // Time-series columns, optionally stacked (one or two series).
  // Spec: <=24px columns, 4px rounded top, square base, 2px surface gap
  // between stacked segments, hairline grid, per-column hover/focus tooltip.
  import { niceTicks, columnPath } from './scale.js'
  import Tooltip from './Tooltip.svelte'

  /** @type {{ points: {label: string, values: number[]}[], series: {name: string, color: string}[], format: (n:number)=>string, height?: number }} */
  let { points = [], series = [], format = String, height = 220, ariaLabel = '', partialLast = false } = $props()

  let width = $state(600)
  const pad = { top: 14, right: 8, bottom: 26, left: 52 }
  let hover = $state(-1)

  let totals = $derived(points.map((p) => p.values.reduce((a, b) => a + b, 0)))
  let ticks = $derived(niceTicks(Math.max(0, ...totals)))
  let top = $derived(ticks[ticks.length - 1] || 1)
  let plotW = $derived(Math.max(10, width - pad.left - pad.right))
  let plotH = $derived(height - pad.top - pad.bottom)
  let band = $derived(points.length ? plotW / points.length : plotW)
  let colW = $derived(Math.min(24, Math.max(2, band * 0.62)))
  let y = $derived((v) => pad.top + plotH - (v / top) * plotH)
  // Label every Nth column so x labels never collide.
  let every = $derived(Math.max(1, Math.ceil(points.length / Math.max(1, Math.floor(plotW / 64)))))

  function segments(i) {
    const out = []
    let base = 0
    const vals = points[i].values
    for (let s = 0; s < vals.length; s++) {
      const v = vals[s]
      if (v <= 0) continue
      const y0 = y(base)
      const y1 = y(base + v)
      // 2px surface gap above any lower segment.
      const gap = base > 0 ? 2 : 0
      const isTop = vals.slice(s + 1).every((n) => n <= 0)
      out.push({ s, x: pad.left + i * band + (band - colW) / 2, yTop: y1, h: y0 - y1 - gap, isTop })
      base += v
    }
    return out
  }
</script>

<div class="wrap" bind:clientWidth={width}>
  <svg {width} {height} role="img" aria-label={ariaLabel}>
    {#each ticks as t}
      <line x1={pad.left} x2={width - pad.right} y1={y(t)} y2={y(t)} class={t === 0 ? 'base' : 'grid'} />
      <text x={pad.left - 8} y={y(t)} dy="0.32em" text-anchor="end" class="tick num">{format(t)}</text>
    {/each}
    {#each points as p, i}
      {#each segments(i) as seg}
        {#if seg.isTop}
          <path d={columnPath(seg.x, seg.yTop, colW, seg.h)} fill={series[seg.s].color} class:dim={(hover >= 0 && hover !== i) || (partialLast && i === points.length - 1 && hover !== i)} />
        {:else}
          <rect x={seg.x} y={seg.yTop} width={colW} height={Math.max(0, seg.h)} fill={series[seg.s].color} class:dim={(hover >= 0 && hover !== i) || (partialLast && i === points.length - 1 && hover !== i)} />
        {/if}
      {/each}
      {#if i % every === 0}
        <text x={pad.left + i * band + band / 2} y={height - 8} text-anchor="middle" class="tick">{p.label}</text>
      {/if}
      <!-- Hit target: the whole band, bigger than the mark. -->
      <!-- Focusable so keyboard users get the same tooltip as the pointer. -->
      <!-- svelte-ignore a11y_no_noninteractive_tabindex -->
      <rect
        x={pad.left + i * band} y={pad.top} width={band} height={plotH}
        fill="transparent" tabindex="0" role="graphics-symbol"
        aria-label="{p.label}: {series.map((s, k) => `${s.name} ${format(p.values[k])}`).join(', ')}"
        onpointerenter={() => (hover = i)} onpointerleave={() => (hover = -1)}
        onfocus={() => (hover = i)} onblur={() => (hover = -1)}
      />
    {/each}
  </svg>
  <Tooltip
    visible={hover >= 0}
    x={hover >= 0 ? pad.left + hover * band + band / 2 : 0}
    y={hover >= 0 ? y(totals[hover]) : 0}
    title={hover >= 0 ? points[hover].label : ''}
    rows={hover >= 0 ? series.map((s, k) => ({ color: s.color, value: format(points[hover].values[k]), label: s.name })) : []}
  />
</div>

<style>
  .wrap { position: relative; width: 100%; }
  svg { display: block; overflow: visible; }
  .grid { stroke: var(--grid); stroke-width: 1; }
  .base { stroke: var(--axis); stroke-width: 1; }
  .tick { fill: var(--text-tertiary); font-size: 11px; font-variant-numeric: tabular-nums; }
  .dim { opacity: 0.55; }
  path, rect { transition: opacity 0.12s; }
  rect[tabindex]:focus { outline: none; }
  rect[tabindex]:focus-visible { stroke: var(--focus); stroke-width: 2; }
</style>
