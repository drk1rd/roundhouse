<script>
  import { api, getToken, setToken, clearToken, setUnauthorizedHandler } from './lib/api.js'
  import Overview from './pages/Overview.svelte'
  import Usage from './pages/Usage.svelte'
  import Requests from './pages/Requests.svelte'
  import Providers from './pages/Providers.svelte'
  import Keys from './pages/Keys.svelte'

  const pages = [
    ['overview', 'Overview', Overview],
    ['usage', 'Usage', Usage],
    ['requests', 'Requests', Requests],
    ['providers', 'Providers', Providers],
    ['keys', 'Keys', Keys],
  ]

  let authed = $state(!!getToken())
  let tokenInput = $state('')
  let loginError = $state('')
  let checking = $state(false)
  let route = $state(parse(location.hash))

  function parse(h) {
    const [page, ...rest] = h.replace(/^#\/?/, '').split('/')
    return { page: pages.some((p) => p[0] === page) ? page : 'overview', arg: decodeURIComponent(rest.join('/')) }
  }
  $effect(() => {
    const on = () => (route = parse(location.hash))
    addEventListener('hashchange', on)
    return () => removeEventListener('hashchange', on)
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
    } catch (err) {
      loginError = err.status === 401 ? 'That admin token was not accepted.' : err.message
    } finally {
      checking = false
    }
  }
  function logout() {
    clearToken()
    authed = false
  }
  let Current = $derived(pages.find((p) => p[0] === route.page)[2])
</script>

{#if !authed}
  <main class="login">
    <form class="card" onsubmit={login}>
      <h1>Roundhouse</h1>
      <p class="muted">Sign in with the gateway's admin token (<code>server.admin_token</code>).</p>
      <label class="field">
        Admin token
        <input type="password" bind:value={tokenInput} autocomplete="current-password" required />
      </label>
      {#if loginError}<div class="error-box" role="alert">{loginError}</div>{/if}
      <button class="primary" disabled={checking || !tokenInput}>{checking ? 'Checking…' : 'Sign in'}</button>
      <p class="muted small">The token is kept in this browser tab only and is cleared when you close it.</p>
    </form>
  </main>
{:else}
  <div class="shell">
    <nav>
      <div class="brand">Roundhouse</div>
      {#each pages as [id, label]}
        <a href="#/{id}" class:active={route.page === id} aria-current={route.page === id ? 'page' : undefined}>{label}</a>
      {/each}
      <div class="spacer"></div>
      <button class="link" onclick={logout}>Sign out</button>
    </nav>
    <main>
      {#key route.page}
        <Current arg={route.arg} />
      {/key}
    </main>
  </div>
{/if}

<style>
  .login { min-height: 100vh; display: grid; place-items: center; padding: 16px; }
  .login form { width: min(400px, 100%); display: flex; flex-direction: column; gap: 14px; padding: 24px; }
  .shell { display: grid; grid-template-columns: 190px 1fr; min-height: 100vh; }
  nav { display: flex; flex-direction: column; gap: 2px; padding: 18px 12px; border-right: 1px solid var(--border); background: var(--surface-1); position: sticky; top: 0; height: 100vh; }
  .brand { font-weight: 700; font-size: 16px; padding: 0 10px 14px; }
  nav a { color: var(--text-primary); text-decoration: none; padding: 7px 10px; border-radius: 6px; }
  nav a:hover { background: var(--surface-2); }
  nav a.active { background: var(--surface-2); font-weight: 600; }
  .spacer { flex: 1; }
  .link { border: none; background: none; text-align: left; color: var(--text-secondary); }
  main { padding: 22px 26px 40px; min-width: 0; }
  @media (max-width: 760px) {
    .shell { grid-template-columns: 1fr; }
    nav { flex-direction: row; height: auto; position: static; overflow-x: auto; border-right: none; border-bottom: 1px solid var(--border); padding: 8px; }
    .brand { padding: 7px 10px; }
    .spacer { display: none; }
  }
</style>
