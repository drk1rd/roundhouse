<script>
  import { api } from '../lib/api.js'
  import PageHeader from '../lib/PageHeader.svelte'
  import Icon from '../lib/Icon.svelte'

  let groups = $state([])
  let tiers = $state([])
  let canEdit = $state(false)
  let error = $state('')
  let loading = $state(true)
  let busy = $state(false)
  let form = $state(null) // group form
  let tform = $state(null) // tier form
  let formError = $state('')

  async function load() {
    loading = true
    try {
      const [g, t] = await Promise.all([api('/admin/api/groups'), api('/admin/api/tiers')])
      groups = g.data
      tiers = t.data
      canEdit = g.can_edit
      error = ''
    } catch (e) {
      error = e.message
    } finally {
      loading = false
    }
  }
  load()

  const customers = $derived(groups.filter((g) => g.kind === 'customer'))
  const blankLimits = { rpm: 0, tpm: 0, daily_budget_usd: 0, monthly_budget_usd: 0, budget_mode: 'hard' }

  function newGroup(kind) {
    formError = ''
    form = { create: true, kind, name: '', parent: '', tags: '', ...blankLimits }
  }
  function editGroup(g) {
    formError = ''
    form = { create: false, kind: g.kind, name: g.name, parent: g.parent || '', tags: Object.entries(g.tags || {}).map(([a, b]) => `${a}=${b}`).join(', '),
      rpm: g.limits.rpm, tpm: g.limits.tpm, daily_budget_usd: g.limits.daily_budget_usd || 0, monthly_budget_usd: g.limits.monthly_budget_usd || 0, budget_mode: g.limits.budget_mode || 'hard' }
  }
  function limits(f) {
    return { rpm: +f.rpm || 0, tpm: +f.tpm || 0, daily_budget_usd: +f.daily_budget_usd || 0, monthly_budget_usd: +f.monthly_budget_usd || 0, budget_mode: f.budget_mode }
  }
  async function saveGroup(e) {
    e.preventDefault()
    busy = true
    formError = ''
    const tags = {}
    for (const part of form.tags.split(',')) {
      const [k, ...v] = part.split('=')
      if (k.trim()) tags[k.trim()] = v.join('=').trim()
    }
    const body = { ...limits(form), tags, ...(form.kind === 'team' ? { parent: form.parent } : {}) }
    try {
      if (form.create) await api('/admin/api/groups', { method: 'POST', body: { name: form.name.trim(), kind: form.kind, ...body } })
      else await api('/admin/api/groups/' + encodeURIComponent(form.name), { method: 'PATCH', body })
      form = null
      await load()
    } catch (err) {
      formError = err.message
    } finally {
      busy = false
    }
  }
  async function removeGroup(g) {
    if (!confirm(`Remove the ${g.kind} "${g.name}"? Its applications${g.kind === 'customer' ? ' and teams' : ''} stay, without it.`)) return
    try {
      await api('/admin/api/groups/' + encodeURIComponent(g.name), { method: 'DELETE' })
      await load()
    } catch (e) {
      error = e.message
    }
  }

  function newTier() {
    formError = ''
    tform = { create: true, name: '', description: '', ...blankLimits }
  }
  function editTier(t) {
    formError = ''
    tform = { create: false, name: t.name, description: t.description, rpm: t.limits.rpm, tpm: t.limits.tpm,
      daily_budget_usd: t.limits.daily_budget_usd || 0, monthly_budget_usd: t.limits.monthly_budget_usd || 0, budget_mode: t.limits.budget_mode || 'hard' }
  }
  async function saveTier(e) {
    e.preventDefault()
    busy = true
    formError = ''
    const body = { description: tform.description, ...limits(tform) }
    try {
      if (tform.create) await api('/admin/api/tiers', { method: 'POST', body: { name: tform.name.trim(), ...body } })
      else await api('/admin/api/tiers/' + encodeURIComponent(tform.name), { method: 'PUT', body })
      tform = null
      await load()
    } catch (err) {
      formError = err.message
    } finally {
      busy = false
    }
  }
  async function removeTier(t) {
    if (!confirm(`Remove the tier "${t.name}"? Its applications keep only their own limits.`)) return
    try {
      await api('/admin/api/tiers/' + encodeURIComponent(t.name), { method: 'DELETE' })
      await load()
    } catch (e) {
      error = e.message
    }
  }

  const usd = (v) => (v ? '$' + (v >= 100 ? Math.round(v).toLocaleString() : v.toFixed(2)) : '')
  function limitText(l) {
    const parts = []
    if (l.rpm) parts.push(`${l.rpm.toLocaleString()} req/min`)
    if (l.tpm) parts.push(`${l.tpm.toLocaleString()} tok/min`)
    if (l.daily_budget_usd) parts.push(`${usd(l.daily_budget_usd)} a day`)
    if (l.monthly_budget_usd) parts.push(`${usd(l.monthly_budget_usd)} a month`)
    if ((l.daily_budget_usd || l.monthly_budget_usd) && l.budget_mode === 'soft') parts.push('soft')
    return parts.join(', ') || 'No limits'
  }
  function bar(spent, cap) {
    return cap ? Math.min(100, (spent / cap) * 100) : 0
  }
</script>

<PageHeader title="Teams and customers" description="Group applications under teams, and teams under customers. Limits and budgets apply at every level: a request must fit its application, its team and its customer. Requests are tagged team= and customer= for reports.">
  {#if canEdit}
    <button class="btn" onclick={() => newGroup('customer')}><Icon name="plus" size={14} />Customer</button>
    <button class="btn primary" onclick={() => newGroup('team')}><Icon name="plus" size={14} />Team</button>
  {/if}
</PageHeader>

{#if error}<div class="error-box" role="alert"><Icon name="alert" />{error}</div>{/if}

<section class="card" class:loading>
  <div class="table-wrap">
    <table>
      <thead><tr><th>Name</th><th>Belongs to</th><th>Members</th><th>Limits</th><th>Spend today</th><th>This month</th><th></th></tr></thead>
      <tbody>
        {#each groups as g (g.name)}
          <tr>
            <td><div class="name">{g.name}</div><span class="tag">{g.kind}</span></td>
            <td class="small">{g.parent || ''}</td>
            <td class="small">
              {#if g.teams.length}<div>{g.teams.length} team{g.teams.length === 1 ? '' : 's'}: {g.teams.join(', ')}</div>{/if}
              <div class:faint={!g.applications.length}>{g.applications.length ? g.applications.join(', ') : 'No applications'}</div>
            </td>
            <td class="small">{limitText(g.limits)}</td>
            <td class="small num">{usd(g.spend.today_usd) || '$0.00'}{#if g.limits.daily_budget_usd}<div class="meter"><i style="width:{bar(g.spend.today_usd, g.limits.daily_budget_usd)}%"></i></div>{/if}</td>
            <td class="small num">{usd(g.spend.this_month_usd) || '$0.00'}{#if g.limits.monthly_budget_usd}<div class="meter"><i style="width:{bar(g.spend.this_month_usd, g.limits.monthly_budget_usd)}%"></i></div>{/if}</td>
            <td><div class="actions">{#if canEdit}<button class="btn sm" onclick={() => editGroup(g)}>Edit</button><button class="btn sm danger" onclick={() => removeGroup(g)}>Remove</button>{/if}</div></td>
          </tr>
        {:else}
          <tr><td colspan="7" class="empty">No teams or customers yet. Create a customer for each tenant you serve, and teams inside your own company or inside a customer; then choose one for each application.</td></tr>
        {/each}
      </tbody>
    </table>
  </div>
</section>

<div class="sub">
  <div><h2>Tiers</h2><p class="faint small">Named limits for applications, such as free, pro and enterprise. An application's own limits win; its tier fills the rest.</p></div>
  {#if canEdit}<button class="btn" onclick={newTier}><Icon name="plus" size={14} />Tier</button>{/if}
</div>
<section class="card" class:loading>
  <div class="table-wrap">
    <table>
      <thead><tr><th>Tier</th><th>Limits</th><th>Applications</th><th></th></tr></thead>
      <tbody>
        {#each tiers as t (t.name)}
          <tr>
            <td><div class="name">{t.name}</div>{#if t.description}<div class="faint small">{t.description}</div>{/if}</td>
            <td class="small">{limitText(t.limits)}</td>
            <td class="small" class:faint={!t.applications.length}>{t.applications.join(', ') || 'None'}</td>
            <td><div class="actions">{#if canEdit}<button class="btn sm" onclick={() => editTier(t)}>Edit</button><button class="btn sm danger" onclick={() => removeTier(t)}>Remove</button>{/if}</div></td>
          </tr>
        {:else}
          <tr><td colspan="4" class="empty">No tiers yet.</td></tr>
        {/each}
      </tbody>
    </table>
  </div>
</section>

{#snippet limitFields(f)}
  <div class="two">
    <label class="field">Requests per minute<input class="input" type="number" min="0" bind:value={f.rpm} /></label>
    <label class="field">Tokens per minute<input class="input" type="number" min="0" bind:value={f.tpm} /></label>
    <label class="field">Daily budget, USD<input class="input" type="number" min="0" step="any" bind:value={f.daily_budget_usd} /></label>
    <label class="field">Monthly budget, USD<input class="input" type="number" min="0" step="any" bind:value={f.monthly_budget_usd} /></label>
  </div>
  <label class="field">When a budget is spent
    <select class="input" bind:value={f.budget_mode}><option value="hard">Refuse requests</option><option value="soft">Allow, with a warning header</option></select>
  </label>
  <p class="faint small" style="margin:-6px 0 0">Zero means no limit.</p>
{/snippet}

{#if form}
  <div class="backdrop" onclick={() => (form = null)} role="presentation"></div>
  <form class="panel" onsubmit={saveGroup} aria-label="Team or customer">
    <div class="panel-head">
      <h2>{form.create ? 'New ' + form.kind : 'Edit ' + form.name}</h2>
      <button type="button" class="btn ghost sm" onclick={() => (form = null)} aria-label="Close"><Icon name="close" size={14} /></button>
    </div>
    <div class="panel-body">
      {#if form.create}<label class="field">Name<input class="input" bind:value={form.name} required maxlength="100" placeholder={form.kind === 'team' ? 'support' : 'acme-corp'} /></label>{/if}
      {#if form.kind === 'team'}
        <label class="field">Customer <span class="hint">Optional. The team's spend also counts against it.</span>
          <select class="input" bind:value={form.parent}><option value="">None</option>{#each customers as c}<option value={c.name}>{c.name}</option>{/each}</select>
        </label>
      {/if}
      <label class="field">Tags <span class="hint">Added to every request from its applications.</span><input class="input" bind:value={form.tags} placeholder="cost_center=4410" /></label>
      {@render limitFields(form)}
      {#if formError}<div class="error-box" role="alert">{formError}</div>{/if}
      <div class="row"><button class="btn primary" disabled={busy}>{form.create ? 'Create' : 'Save changes'}</button><button type="button" class="btn ghost" onclick={() => (form = null)}>Cancel</button></div>
    </div>
  </form>
{/if}

{#if tform}
  <div class="backdrop" onclick={() => (tform = null)} role="presentation"></div>
  <form class="panel" onsubmit={saveTier} aria-label="Tier">
    <div class="panel-head">
      <h2>{tform.create ? 'New tier' : 'Edit ' + tform.name}</h2>
      <button type="button" class="btn ghost sm" onclick={() => (tform = null)} aria-label="Close"><Icon name="close" size={14} /></button>
    </div>
    <div class="panel-body">
      {#if tform.create}<label class="field">Name<input class="input" bind:value={tform.name} required maxlength="100" placeholder="pro" /></label>{/if}
      <label class="field">Description<input class="input" bind:value={tform.description} placeholder="For paying customers" /></label>
      {@render limitFields(tform)}
      {#if formError}<div class="error-box" role="alert">{formError}</div>{/if}
      <div class="row"><button class="btn primary" disabled={busy}>{tform.create ? 'Create' : 'Save changes'}</button><button type="button" class="btn ghost" onclick={() => (tform = null)}>Cancel</button></div>
    </div>
  </form>
{/if}

<style>
  .name { font-weight: 600; color: var(--text-strong); }
  td { padding-top: 8px; padding-bottom: 8px; vertical-align: top; }
  .actions { display: flex; gap: 6px; justify-content: flex-end; }
  .num { font-variant-numeric: tabular-nums; }
  .meter { height: 4px; background: var(--surface-2); border-radius: 2px; margin-top: 4px; width: 90px; overflow: hidden; }
  .meter i { display: block; height: 100%; background: var(--accent, #4c8dff); }
  .sub { display: flex; justify-content: space-between; align-items: flex-end; gap: 16px; margin: 24px 0 10px; }
  .sub h2 { margin: 0; font-size: 15px; color: var(--text-strong); }
  .sub p { margin: 2px 0 0; }
  .two { display: grid; grid-template-columns: 1fr 1fr; gap: 12px; }
  .row { display: flex; gap: 8px; }
</style>
