<script>
  let { title, description = '', children } = $props()
</script>

<header class="ph">
  <div class="text">
    <h1>{title}</h1>
    {#if description}<p>{description}</p>{/if}
  </div>
  {#if children}<div class="actions">{@render children()}</div>{/if}
</header>

<style>
  .ph { display: flex; align-items: center; justify-content: space-between; gap: 16px; flex-wrap: wrap; margin-bottom: 14px; }
  .text { min-width: 0; }
  p { margin: 2px 0 0; color: var(--text-tertiary); font-size: 12.5px; }
  .actions { display: flex; gap: 8px; align-items: center; flex-wrap: wrap; }
</style>
