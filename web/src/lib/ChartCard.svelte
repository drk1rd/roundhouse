<script>
  // A titled card whose chart can switch to a table view, so no value is
  // only reachable by hovering. `legend` lists series when there are two+.
  let { title, subtitle = '', legend = [], columns = [], rows = [], loading = false, empty = false, children } = $props()
  let table = $state(false)
</script>

<section class="card" class:loading>
  <div class="card-head">
    <div>
      <h2>{title}</h2>
      {#if subtitle}<div class="card-sub">{subtitle}</div>{/if}
    </div>
    <div class="row">
      {#if legend.length > 1 && !table}
        <ul class="legend">
          {#each legend as l}<li><span class="sw" style:background={l.color}></span>{l.name}</li>{/each}
        </ul>
      {/if}
      <div class="segmented" role="group" aria-label="View">
        <button type="button" aria-pressed={!table} onclick={() => (table = false)}>Chart</button>
        <button type="button" aria-pressed={table} onclick={() => (table = true)}>Table</button>
      </div>
    </div>
  </div>
  <div class="body">
    {#if empty}
      <div class="empty">No data for this period.</div>
    {:else if table}
      <div class="table-wrap scroll">
        <table>
          <thead><tr>{#each columns as c}<th class:r={c.right}>{c.label}</th>{/each}</tr></thead>
          <tbody>
            {#each rows as r}
              <tr>{#each columns as c}<td class:r={c.right}>{c.get(r)}</td>{/each}</tr>
            {/each}
          </tbody>
        </table>
      </div>
    {:else}
      {@render children()}
    {/if}
  </div>
</section>

<style>
  .body { padding: 12px 14px 12px; }
  .scroll { max-height: 300px; overflow-y: auto; margin: -12px -14px -12px; }
  h2 { display: inline; }
  .card-sub { display: inline; margin-left: 8px; }
  .legend { list-style: none; display: flex; gap: 12px; padding: 0; margin: 0 6px 0 0; font-size: 12px; color: var(--text-secondary); }
  .legend li { display: flex; align-items: center; gap: 6px; }
  .sw { width: 8px; height: 8px; border-radius: 2px; display: inline-block; }
  .segmented button { height: 22px; padding: 0 8px; font-size: 11.5px; }
</style>
