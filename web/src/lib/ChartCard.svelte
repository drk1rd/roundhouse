<script>
  // A titled card whose chart can switch to a table view, so no value is
  // only reachable by hovering. `legend` lists series when there are two+.
  let { title, subtitle = '', legend = [], columns = [], rows = [], loading = false, empty = false, children } = $props()
  let table = $state(false)
</script>

<section class="card" class:loading>
  <header>
    <div>
      <h2>{title}</h2>
      {#if subtitle}<div class="muted small">{subtitle}</div>{/if}
    </div>
    <button class="toggle small" onclick={() => (table = !table)} aria-pressed={table}>
      {table ? 'Chart' : 'Table'}
    </button>
  </header>
  {#if legend.length > 1 && !table}
    <ul class="legend">
      {#each legend as l}<li><span class="sw" style:background={l.color}></span>{l.name}</li>{/each}
    </ul>
  {/if}
  {#if empty}
    <p class="muted">No data for this period.</p>
  {:else if table}
    <div class="table-wrap">
      <table>
        <thead><tr>{#each columns as c}<th class:r={c.right}>{c.label}</th>{/each}</tr></thead>
        <tbody>
          {#each rows as r}
            <tr>{#each columns as c}<td class:r={c.right} class:num={c.right}>{c.get(r)}</td>{/each}</tr>
          {/each}
        </tbody>
      </table>
    </div>
  {:else}
    {@render children()}
  {/if}
</section>

<style>
  header { display: flex; justify-content: space-between; align-items: start; margin-bottom: 12px; gap: 8px; }
  .toggle { padding: 3px 8px; }
  .legend { list-style: none; display: flex; gap: 14px; padding: 0; margin: -4px 0 8px; font-size: 12px; color: var(--text-secondary); }
  .legend li { display: flex; align-items: center; gap: 6px; }
  .sw { width: 10px; height: 10px; border-radius: 2px; display: inline-block; }
</style>
