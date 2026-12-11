<script>
  // A small tooltip. Values lead (strong), labels follow (secondary).
  // Text is rendered by Svelte, which escapes it: data never becomes markup.
  let { x = 0, y = 0, title = '', rows = [], visible = false } = $props()
</script>

{#if visible}
  <div class="tip" style:left="{x}px" style:top="{y}px" role="status">
    {#if title}<div class="t">{title}</div>{/if}
    {#each rows as r}
      <div class="r">
        {#if r.color}<span class="key" style:background={r.color}></span>{/if}
        <strong class="num">{r.value}</strong>
        <span class="muted">{r.label}</span>
      </div>
    {/each}
  </div>
{/if}

<style>
  .tip {
    position: absolute;
    transform: translate(-50%, calc(-100% - 10px));
    background: var(--surface-1);
    border: 1px solid var(--border);
    box-shadow: var(--shadow-pop);
    border-radius: 9px;
    padding: 8px 11px;
    pointer-events: none;
    white-space: nowrap;
    z-index: 10;
    font-size: 12px;
  }
  .t { color: var(--text-tertiary); margin-bottom: 3px; font-size: 11.5px; }
  .r { display: flex; gap: 6px; align-items: center; }
  .key { width: 12px; height: 2px; border-radius: 1px; display: inline-block; }
  strong { font-size: 13px; }
</style>
