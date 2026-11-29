import { AUTH_SESSION_CLEARED_EVENT, type AuthSessionClearedDetail } from './auth-session'

// Device trust for the ArkWeb client. A stable install identifier travels with
// the login so the server keeps one live session per device, and the session's
// refresh token keeps the access token renewable without another password. The
// values live in the same Web Storage the existing token uses: the reviewed
// design leaves native credential storage for a later hardening step, so a
// cleared WebView profile still means one sign-in, never a silent half-state.

export const DEVICE_ID_KEY = 'memoh:device-id'
export const REFRESH_KEY = 'refresh_token'
export const TOKEN_EXPIRES_KEY = 'token_expires_at'
export const API_BASE_KEY = 'memoh:api-base'
export const DEVICE_NAME = 'Garnet Assistant'

export interface LoginTokens {
  access_token?: string
  refresh_token?: string
  expires_at?: string
}

export type RefreshOutcome = 'refreshed' | 'invalid' | 'unavailable'

function storage(): Storage | null {
  try {
    return typeof localStorage === 'undefined' ? null : localStorage
  } catch {
    return null
  }
}

function read(key: string): string {
  try {
    return storage()?.getItem(key)?.trim() ?? ''
  } catch {
    return ''
  }
}

function write(key: string, value: string): void {
  try {
    storage()?.setItem(key, value)
  } catch {
    /* A full or blocked store keeps this run's in-memory token working. */
  }
}

function drop(key: string): void {
  try {
    storage()?.removeItem(key)
  } catch {
    /* Nothing to clear. */
  }
}

function randomId(): string {
  try {
    const value = globalThis.crypto?.randomUUID?.()
    if (value) return value
  } catch {
    /* Fall through to the manual form. */
  }
  const bytes = new Uint8Array(16)
  try {
    globalThis.crypto?.getRandomValues?.(bytes)
  } catch {
    for (let index = 0; index < 16; index++) bytes[index] = Math.floor(Math.random() * 256)
  }
  bytes[6] = ((bytes[6] ?? 0) & 0x0f) | 0x40
  bytes[8] = ((bytes[8] ?? 0) & 0x3f) | 0x80
  let text = ''
  for (let index = 0; index < 16; index++) {
    const byte = bytes[index] ?? 0
    text += byte.toString(16).padStart(2, '0')
    if (index === 3 || index === 5 || index === 7 || index === 9) text += '-'
  }
  return text
}

// The install's identity: stable across restarts and logins, so a re-login
// replaces this device's previous session instead of piling up new ones.
export function deviceId(): string {
  const existing = read(DEVICE_ID_KEY)
  if (existing) return existing
  const created = randomId()
  write(DEVICE_ID_KEY, created)
  return created
}

export function deviceName(): string {
  return DEVICE_NAME
}

export function accessToken(): string {
  return read('token')
}

export function refreshToken(): string {
  return read(REFRESH_KEY)
}

// A scheme or port change on the same server keeps the session (the signed
// seed only migrates its own origin); another host never inherits it.
function serverOf(value: string): string {
  try {
    return new URL(value, 'http://local').hostname
  } catch {
    return ''
  }
}

export function bindBase(baseUrl: string): void {
  if (!baseUrl) return
  const previous = read(API_BASE_KEY)
  write(API_BASE_KEY, baseUrl)
  if (previous && serverOf(previous) !== serverOf(baseUrl)) clearSession()
}

export function sameServer(baseUrl: string): boolean {
  const previous = read(API_BASE_KEY)
  return !previous || !baseUrl || serverOf(previous) === serverOf(baseUrl)
}

export function rememberLogin(data: LoginTokens, baseUrl: string): void {
  if (baseUrl) write(API_BASE_KEY, baseUrl)
  if (data.refresh_token) write(REFRESH_KEY, data.refresh_token)
  else drop(REFRESH_KEY)
  if (data.expires_at) write(TOKEN_EXPIRES_KEY, data.expires_at)
  else drop(TOKEN_EXPIRES_KEY)
}

export function clearSession(): void {
  drop('token')
  drop(REFRESH_KEY)
  drop(TOKEN_EXPIRES_KEY)
}

let inflight: Promise<RefreshOutcome> | null = null

async function exchange(baseUrl: string, fetcher: typeof fetch): Promise<RefreshOutcome> {
  const token = refreshToken()
  if (!token || !baseUrl) return 'invalid'
  if (!sameServer(baseUrl)) return 'invalid'
  let response: Response
  try {
    response = await fetcher(`${baseUrl.replace(/\/+$/, '')}/auth/refresh`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ refresh_token: token }),
    })
  } catch {
    // The service was unreachable: neither credential is wrong, so nothing is
    // cleared and the next request tries again.
    return 'unavailable'
  }
  if (response.status === 400 || response.status === 401) return 'invalid'
  if (!response.ok) return 'unavailable'
  let data: LoginTokens | null = null
  try {
    data = (await response.json()) as LoginTokens
  } catch {
    return 'unavailable'
  }
  if (!data?.access_token) return 'unavailable'
  write('token', data.access_token)
  if (data.expires_at) write(TOKEN_EXPIRES_KEY, data.expires_at)
  if (data.refresh_token) write(REFRESH_KEY, data.refresh_token)
  return 'refreshed'
}

// One renewal at a time: every request that hit its 401 shares this exchange
// instead of racing parallel renewals against one session.
export async function refreshAccess(baseUrl: string, fetcher: typeof fetch): Promise<RefreshOutcome> {
  if (inflight) return await inflight
  const pending = exchange(baseUrl, fetcher)
  inflight = pending
  try {
    return await pending
  } finally {
    if (inflight === pending) inflight = null
  }
}

// Renew ahead of the first request after a cold start, and when the app comes
// back to the foreground. Purely an optimisation: a missed renewal only means
// the first request takes the 401 path.
export function renewIfStale(baseUrl: string, fetcher: typeof fetch): void {
  if (!refreshToken() || !sameServer(baseUrl)) return
  const expiry = read(TOKEN_EXPIRES_KEY)
  if (expiry) {
    const at = Date.parse(expiry)
    if (Number.isFinite(at) && at - Date.now() > 10 * 60 * 1000) return
  }
  void refreshAccess(baseUrl, fetcher)
}

// Signing out retires the session on the server too; the local keys are cleared
// either way, so an unreachable service still signs this device out.
export function revokeSession(fetcher: typeof fetch): void {
  const token = refreshToken()
  const base = read(API_BASE_KEY)
  if (!token || !base) return
  try {
    void fetcher(`${base.replace(/\/+$/, '')}/auth/logout`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ refresh_token: token }),
    }).catch(() => {})
  } catch { /* The local sign-out stands on its own. */ }
}

// Signing out and a rejected session both retire the renewable half; the next
// login replaces it.
export function watchSessionCleared(): void {
  if (typeof window === 'undefined') return
  window.addEventListener(AUTH_SESSION_CLEARED_EVENT, (event: Event): void => {
    const detail = (event as CustomEvent<AuthSessionClearedDetail>).detail
    if (!detail || detail.reason === 'login') return
    if (detail.reason === 'logout') revokeSession(globalThis.fetch)
    drop(REFRESH_KEY)
    drop(TOKEN_EXPIRES_KEY)
  })
}
