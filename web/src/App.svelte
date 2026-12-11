<script>
  import { api, getToken, setToken, clearToken, setUnauthorizedHandler } from './lib/api.js'
  import Icon from './lib/Icon.svelte'
  import Logo from './lib/Logo.svelte'
  import Overview from './pages/Overview.svelte'
  import Usage from './pages/Usage.svelte'
  import Requests from './pages/Requests.svelte'
  import Providers from './pages/Providers.svelte'
  import Keys from './pages/Keys.svelte'
  import ProviderSettings from './pages/ProviderSettings.svelte'
  import ModelSettings from './pages/ModelSettings.svelte'
  import MCPSettings from './pages/MCPSettings.svelte'
  import Audit from './pages/Audit.svelte'
  import Groups from './pages/Groups.svelte'
  import Prompts from './pages/Prompts.svelte'
  import Experiments from './pages/Experiments.svelte'

  const nav = [
    { group: 'Monitoring', items: [['overview', 'Overview', Overview], ['usage', 'Usage and cost', Usage], ['requests', 'Request log', Requests], ['providers', 'Provider health', Providers], ['experiments', 'Experiments', Experiments]] },
    { group: 'Configuration', items: [['connections', 'Providers', ProviderSettings], ['models', 'Models', ModelSettings], ['tools', 'MCP servers', MCPSettings], ['prompts', 'Prompts', Prompts]] },
    { group: 'Access', items: [['keys', 'Applications', Keys], ['groups', 'Teams and customers', Groups], ['audit', 'Audit log', Audit]] },
  ]
  const pages = nav.flatMap((g) => g.items)

  let authed = $state(!!getToken())
  let me = $state(null) // { actor, email, via, role }
  let authCfg = $state({ sso: false, token: true, label: '' })
  let visible = $derived(nav.map((g) => ({ ...g, items: g.items.filter((i) => i[0] !== 'audit' || me?.role === 'admin') })).filter((g) => g.items.length))
  // Who is signed in: the admin token in this tab, or an SSO session cookie.
  // Plain fetch, so a first visit doesn't show a "session ended" message.
  async function whoami() {
    const t = getToken()
    try {
      const r = await fetch('/admin/api/me', { headers: t ? { Authorization: `Bearer ${t}` } : {}, cache: 'no-store' })
      if (r.ok) {
        me = await r.json()
        authed = true
      } else if (!t) {
        authed = false
      }
    } catch {
      me = null
    }
  }
  fetch('/admin/api/auth-config').then((r) => (r.ok ? r.json() : null)).then((c) => c && (authCfg = c)).catch(() => {})
  whoami()
  let tokenInput = $state('')
  let loginError = $state('')
  let checking = $state(false)
  let health = $state({ version: '', ready: null, database: '', redis: '' })
  let route = $state(parse(location.hash))

  function parse(h) {
    const [page, ...rest] = h.replace(/^#\/?/, '').split('/')
    return { page: pages.some((p) => p[0] === page) ? page : 'overview', arg: decodeURIComponent(rest.join('/')) }
  }
  async function checkHealth() {
    try {
      const [h, r] = await Promise.all([fetch('/healthz').then((x) => x.json()), fetch('/readyz')])
      const rd = await r.json()
      health = { version: h.version, ready: r.ok, database: rd.database, redis: rd.redis }
    } catch {
      health = { ...health, ready: false }
    }
  }
  $effect(() => {
    const on = () => (route = parse(location.hash))
    addEventListener('hashchange', on)
    checkHealth()
    const t = setInterval(checkHealth, 30000)
    return () => {
      removeEventListener('hashchange', on)
      clearInterval(t)
    }
  })
  setUnauthorizedHandler(() => {
    clearToken()
    authed = false
    loginError = 'Your session ended or the admin token changed. Sign in again.'
  })

  async function login(e) {
    e.preventDefault()
    checking = true
    loginError = ''
    try {
      await api('/admin/api/providers', { token: tokenInput.trim() })
      setToken(tokenInput.trim())
      tokenInput = ''
      authed = true
      whoami()
    } catch (err) {
      loginError = err.status === 401 ? 'That admin token was not accepted.' : err.message
    } finally {
      checking = false
    }
  }
  async function logout() {
    if (me?.via === 'sso') await fetch('/admin/sso/logout', { method: 'POST' }).catch(() => {})
    clearToken()
    me = null
    authed = false
  }
  let current = $derived(pages.find((p) => p[0] === route.page))
  let Current = $derived(current[2])
  let dbState = $derived(health.database === 'ok' ? 'good' : health.database === 'unreachable' ? 'critical' : 'neutral')
</script>

{#if !authed}
  <main class="login">
    <form onsubmit={login}>
      <div class="brand-lg"><Logo size={22} /><span>Roundhouse</span></div>
      <div class="box">
        <h1>Sign in to the console</h1>
        {#if authCfg.sso}
          <a class="btn primary wide" href="/admin/sso/login">{authCfg.label || 'Sign in with SSO'}</a>
          {#if authCfg.token}<div class="or faint small"><span>or with the admin token</span></div>{/if}
        {:else}
          <p class="faint">Enter this gateway's admin token (<code>server.admin_token</code>).</p>
        {/if}
        {#if authCfg.token}
          <label class="field">
            Admin token
            <input class="input" type="password" bind:value={tokenInput} autocomplete="current-password" required />
          </label>
        {/if}
        {#if loginError}<div class="error-box" role="alert">{loginError}</div>{/if}
        {#if authCfg.token}<button class="btn {authCfg.sso ? '' : 'primary'} wide" disabled={checking || !tokenInput}>{checking ? 'Checking' : 'Sign in with the token'}</button>{/if}
      </div>
      <p class="faint small center">The token is kept in this browser tab only.</p>
    </form>
  </main>
{:else}
  <div class="shell">
    <header class="top">
      <a class="brand" href="#/overview"><Logo size={18} /><span>Roundhouse</span></a>
      <span class="sep">/</span>
      <span class="crumb">{current[1]}</span>
      <div class="spacer"></div>
      <span class="status {health.ready === false ? 'critical' : health.ready ? 'good' : 'neutral'} small">Gateway {health.ready === false ? 'unreachable' : 'ready'}</span>
      <span class="status {dbState} small">Database {health.database === 'not_configured' ? 'not configured' : health.database || '...'}</span>
      {#if health.redis && health.redis !== 'not_configured'}<span class="status {health.redis === 'ok' ? 'good' : 'critical'} small">Redis {health.redis}</span>{/if}
      {#if health.version}<span class="faint small mono">{health.version}</span>{/if}
      {#if me}<span class="who small" title="Signed in {me.via === 'sso' ? 'with single sign-on' : 'with the admin token'}">{me.email || 'Admin token'} <span class="tag">{me.role}</span></span>{/if}
      <button class="btn ghost sm" onclick={logout}><Icon name="signout" size={13} />Sign out</button>
    </header>
    <aside>
      <nav aria-label="Main">
        {#each visible as g}
          <div class="group">{g.group}</div>
          {#each g.items as [id, label]}
            <a href="#/{id}" class:active={route.page === id} aria-current={route.page === id ? 'page' : undefined}>
              <Icon name={id} size={15} />{label}
            </a>
          {/each}
        {/each}
      </nav>
    </aside>
    <main>
      <div class="content">
        {#key route.page}
          <Current arg={route.arg} />
        {/key}
      </div>
    </main>
  </div>
{/if}

<style>
  .login { min-height: 100vh; display: grid; place-items: center; padding: 24px; }
  .login form { width: min(360px, 100%); display: flex; flex-direction: column; gap: 16px; }
  .box { background: var(--surface-1); border: 1px solid var(--border); border-radius: var(--radius); padding: 22px; display: flex; flex-direction: column; gap: 14px; }
  .box p { margin: -8px 0 0; font-size: 12.5px; }
  .brand-lg { display: flex; align-items: center; gap: 9px; font-weight: 600; font-size: 15px; color: var(--text-strong); justify-content: center; }
  .wide { width: 100%; justify-content: center; height: 32px; }
  .center { text-align: center; margin: 0; }
  .or { display: flex; align-items: center; gap: 8px; }
  .or::before, .or::after { content: ''; flex: 1; border-top: 1px solid var(--border); }
  .who { color: var(--text-secondary); display: inline-flex; gap: 6px; align-items: center; }

  .shell { display: grid; grid-template-columns: 208px minmax(0, 1fr); grid-template-rows: 44px minmax(0, 1fr); min-height: 100vh; }
  .top { grid-column: 1 / -1; display: flex; align-items: center; gap: 12px; padding: 0 12px 0 16px; border-bottom: 1px solid var(--border); background: var(--surface-1); position: sticky; top: 0; z-index: 10; }
  .brand { display: flex; align-items: center; gap: 8px; font-weight: 600; color: var(--text-strong); font-size: 13.5px; }
  .brand:hover { text-decoration: none; }
  .sep { color: var(--border-strong); }
  .crumb { color: var(--text-secondary); }
  .spacer { flex: 1; }
  aside { border-right: 1px solid var(--border); background: var(--surface-1); padding: 8px 0; position: sticky; top: 44px; height: calc(100vh - 44px); overflow-y: auto; }
  nav { display: flex; flex-direction: column; }
  .group { font-size: 11px; font-weight: 500; color: var(--text-tertiary); padding: 12px 16px 4px; }
  nav a { display: flex; align-items: center; gap: 9px; height: 30px; padding: 0 16px; color: var(--text-secondary); font-size: 12.5px; border-left: 2px solid transparent; }
  nav a:hover { background: var(--hover); color: var(--text-primary); text-decoration: none; }
  nav a.active { background: var(--accent-soft); color: var(--text-strong); border-left-color: var(--accent); }
  nav a.active :global(svg) { color: var(--accent-text); }
  main { min-width: 0; }
  .content { padding: 18px 20px 40px; max-width: 1480px; }
  @media (max-width: 900px) {
    .top .status, .top .mono { display: none; }
  }
  @media (max-width: 760px) {
    .shell { grid-template-columns: 1fr; grid-template-rows: 44px auto minmax(0, 1fr); }
    aside { position: static; height: auto; border-right: 0; border-bottom: 1px solid var(--border); padding: 0; overflow-x: auto; }
    nav { flex-direction: row; }
    .group { display: none; }
    nav a { border-left: 0; border-bottom: 2px solid transparent; height: 38px; padding: 0 12px; white-space: nowrap; }
    nav a.active { border-bottom-color: var(--accent); }
    .content { padding: 14px 12px 32px; }
  }
</style>
