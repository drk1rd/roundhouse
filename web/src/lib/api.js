// The admin API client. The admin token lives in sessionStorage: it is gone
// when the tab closes and is never sent anywhere but this origin.

const KEY = 'roundhouse.admin_token'

export function getToken() {
  return sessionStorage.getItem(KEY) || ''
}
export function setToken(t) {
  sessionStorage.setItem(KEY, t)
}
export function clearToken() {
  sessionStorage.removeItem(KEY)
}

export class APIError extends Error {
  constructor(status, body) {
    super(body?.error?.message || `Request failed (${status})`)
    this.status = status
    this.code = body?.error?.code
  }
}

let onUnauthorized = () => {}
export function setUnauthorizedHandler(f) {
  onUnauthorized = f
}

export async function api(path, { method = 'GET', body, token } = {}) {
  const t = token ?? getToken()
  const res = await fetch(path, {
    method,
    headers: {
      // Without a token, a single sign-on session cookie is used instead.
      ...(t ? { Authorization: `Bearer ${t}` } : {}),
      ...(body ? { 'Content-Type': 'application/json' } : {}),
    },
    body: body ? JSON.stringify(body) : undefined,
    cache: 'no-store',
  })
  if (res.status === 204) return null
  let data = null
  try {
    data = await res.json()
  } catch {
    // non-JSON (e.g. a proxy error page)
  }
  if (!res.ok) {
    if (res.status === 401 && token === undefined) onUnauthorized()
    throw new APIError(res.status, data)
  }
  return data
}

export function qs(params) {
  const u = new URLSearchParams()
  for (const [k, v] of Object.entries(params)) {
    if (v !== undefined && v !== null && v !== '') u.set(k, String(v))
  }
  const s = u.toString()
  return s ? `?${s}` : ''
}
