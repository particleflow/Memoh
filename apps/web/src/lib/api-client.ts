import { client } from '@memohai/sdk/client'
import { getUsersMe } from '@memohai/sdk'
import { authSessionGeneration, onAuthSessionCleared, notifyAuthSessionCleared } from './auth-session'
import { refreshAccess, refreshToken } from './session-tokens'
import { clearFileNetwork, fileRequest, fileTarget, rememberFileNetwork, type FileConnectionIdentity } from './file-network'
import type { MediaTransferNetworkPolicy } from '@memohai/sdk'

export interface SetupApiClientOptions {
  baseUrl?: string
  fetch?: typeof fetch
  // An approved native host maps below its original logical identity guard.
  // Enable only when its existing fetch AND resource adapters own this route.
  fileRouting?: 'browser' | 'platform'
  // Called after the access token is cleared on a 401. Hosts decide what to
  // do — usually a router redirect to the login screen.
  onUnauthorized?: () => void
}

interface SdkUrlOptions {
  url: string
  path?: Record<string, unknown>
  query?: Record<string, unknown>
}

function fileIdentity(): FileConnectionIdentity {
  return { base: sdkApiBaseUrl(), token: authToken(), generation: authSessionGeneration() }
}

function checkFileIdentity(identity: FileConnectionIdentity) {
  const current = fileIdentity()
  if (!identity.token || identity.base !== current.base || identity.token !== current.token || identity.generation !== current.generation) throw new DOMException('File connection identity changed', 'AbortError')
}

const routedRequests = new WeakMap<Request, FileConnectionIdentity>()
let fileRouting: 'browser' | 'platform' = 'browser'
export function usesPlatformFileRouting() { return fileRouting === 'platform' }

export function sdkFileApiUrl(options: SdkUrlOptions): string {
  if (!options.url.startsWith('/') || options.url.startsWith('//')) throw new TypeError('File route must remain SDK-relative')
  if (options.query?.token !== undefined && options.query.token !== authToken()) throw new DOMException('File connection identity changed', 'AbortError')
  const logical = sdkApiUrl(options)
  if (usesPlatformFileRouting()) return logical
  return fileTarget(logical, fileIdentity()) ?? logical
}

// Direct Files fetches keep their original init/body instead of passing a whole
// file through the bounded media-chunk adapter. No new retries or queue exist.
export const fileApiFetch: typeof fetch = async (input, init) => {
  const identity = fileIdentity()
  const request = input instanceof Request && !init ? input : new Request(input, init)
  const url = new URL(request.url)
  if (/\/bots\/[^/]+\/(media\/|sessions\/|container\/fs(?:\/|$))/.test(url.pathname)) {
    const bearer = requestBearerToken(request)
    if (bearer && bearer !== identity.token || url.searchParams.has('token') && url.searchParams.get('token') !== identity.token) throw new DOMException('File connection identity changed', 'AbortError')
  }
  const target = usesPlatformFileRouting() ? undefined : fileTarget(request.url, identity)
  const transport = client.getConfig().fetch ?? globalThis.fetch
  if (!target) return await transport(input, init)
  checkFileIdentity(identity)
  if (request.headers.get('Authorization') !== `Bearer ${identity.token}` && new URL(request.url).searchParams.get('token') !== identity.token) throw new DOMException('File connection identity changed', 'AbortError')
  const dispatched = fileRequest(request, target, init?.body)
  routedRequests.set(dispatched, identity)
  return await transport(dispatched)
}

export function sdkAuthQuery(): { token?: string } {
  try {
    if (typeof localStorage === 'undefined') return {}
    const token = localStorage.getItem('token')?.trim()
    return token ? { token } : {}
  } catch {
    return {}
  }
}

export function sdkApiUrl(options: SdkUrlOptions): string {
  return client.buildUrl({
    ...client.getConfig(),
    ...options,
  })
}

function browserOrigin(): string {
  const { protocol, host, origin } = window.location
  return origin || `${protocol}//${host}`
}

/**
 * Return the configured HTTP API base as an absolute URL.
 *
 * The Remote Runtime CLI needs the same public base URL as the generated SDK:
 * hosted Web normally uses `/api`, while the desktop shell configures a direct
 * local-server URL. Keeping this derivation next to SDK setup prevents pages
 * from guessing which prefix the current host uses.
 */
export function sdkApiBaseUrl(): string {
  const configured = client.getConfig().baseUrl?.trim() || '/api'
  const normalized = configured.endsWith('/') ? configured : `${configured}/`
  let url: URL
  try {
    url = new URL(normalized)
  } catch {
    url = new URL(normalized, `${browserOrigin()}/`)
  }
  return url.toString().replace(/\/$/, '')
}

export function sdkWebSocketUrl(options: SdkUrlOptions): string {
  const url = new URL(sdkApiUrl(options), browserOrigin())
  url.protocol = url.protocol === 'https:' ? 'wss:' : 'ws:'
  return url.toString()
}

let onUnauthorizedHook: (() => void) | undefined
let configuredBaseFetch: typeof fetch | undefined
let unauthorizedNotified = false

export function sdkRawFetch(): typeof fetch {
  return configuredBaseFetch ?? globalThis.fetch
}

interface ApiFetchContext {
  input: Parameters<typeof fetch>[0]
  init?: Parameters<typeof fetch>[1]
  requestToken: string
  sessionToken: string
  sessionGeneration: number
  base?: string
  // How the renewal triggered by this response's 401 ended, or undefined
  // when no renewal was attempted.
  renewal?: 'refreshed' | 'invalid' | 'unavailable' | 'replaced'
}

type ApiFetchResponseHandler = (
  response: Response,
  context: ApiFetchContext,
) => void | Promise<void>

function handleUnauthorized(requestToken?: string) {
  const currentToken = authToken()
  if (currentToken && requestToken && requestToken !== currentToken) return

  try {
    if (currentToken) {
      localStorage.removeItem('token')
    }
  } catch {
  }
  if (!currentToken && unauthorizedNotified) return
  unauthorizedNotified = true
  notifyAuthSessionCleared('unauthorized')
  onUnauthorizedHook?.()
}

export function createApiFetch(
  baseFetch: typeof fetch = globalThis.fetch,
  responseHandlers: ApiFetchResponseHandler[] = [handleAuthResponse, handleFileNetworkProfile],
  diagnosticIdentity?: DiagnosticIdentity,
): typeof fetch {
  return async (input, init) => {
    if (input instanceof Request) {
      const identity = routedRequests.get(input)
      if (identity) checkFileIdentity(identity)
    }
    const context: ApiFetchContext = {
      input,
      init,
      requestToken: requestBearerToken(input, init),
      sessionToken: authToken(),
      sessionGeneration: authSessionGeneration(),
    }
    const url = input instanceof Request ? input.url : String(input)
    if (/\/users\/me$/.test(url)) context.base = sdkApiBaseUrl()
    const request = diagnosticIdentity?.prepare(input, init)
    // The replay needs a copy of this request: its body is spent by the
    // time the 401 comes back. A diagnostic lease owns its own dispatch
    // and never replays.
    let spare: Request | undefined
    if (input instanceof Request && !request) {
      try { spare = input.clone() } catch { spare = undefined }
    }
    let response = await baseFetch(request ?? input, request ? undefined : init)
    diagnosticIdentity?.assertCurrent()
    if (response.status === 401 && !request && !authPath(url) && context.requestToken &&
      context.sessionGeneration === authSessionGeneration()) {
      const replayed = await renewAndReplay(baseFetch, input, init, spare, context)
      if (replayed) {
        response = replayed
        context.requestToken = authToken()
        context.sessionToken = context.requestToken
      }
    }
    for (const handler of responseHandlers) {
      await handler(response, context)
    }
    return response
  }
}

async function handleFileNetworkProfile(response: Response, context: ApiFetchContext) {
  if (response.status !== 200 || !context.base || !context.requestToken || context.requestToken !== context.sessionToken) return
  const identity = { base: context.base, token: context.requestToken, generation: context.sessionGeneration }
  const request = context.input instanceof Request ? context.input : new Request(context.input, context.init)
  if (request.method !== 'GET' || request.url !== `${identity.base}/users/me`) return
  const profile = await response.clone().json() as { id?: string, network_policy?: MediaTransferNetworkPolicy }
  checkFileIdentity(identity)
  if (profile.id) rememberFileNetwork(identity, profile.id, profile.network_policy)
}

// A 401 does not by itself prove the session ended: the access token may
// only have expired. One renewal and one replay decide. A service that
// cannot be reached leaves both credentials in place, so an outage never
// signs a device out.
async function renewAndReplay(
  baseFetch: typeof fetch,
  input: Parameters<typeof fetch>[0],
  init: Parameters<typeof fetch>[1],
  spare: Request | undefined,
  context: ApiFetchContext,
): Promise<Response | null> {
  if (context.requestToken !== authToken()) {
    // Another holder already replaced the token; one replay settles it.
    context.renewal = 'replaced'
  } else if (refreshToken()) {
    context.renewal = await refreshAccess(sdkApiBaseUrl(), globalThis.fetch)
    if (context.renewal !== 'refreshed') return null
  } else {
    // No renewable half: the 401 stands as the session's answer.
    context.renewal = 'invalid'
    return null
  }
  const token = authToken()
  if (!token) return null
  if (spare) {
    const headers = new Headers(spare.headers)
    if (headers.has('Authorization')) headers.set('Authorization', `Bearer ${token}`)
    return await baseFetch(new Request(spare, { headers }))
  }
  if (input instanceof Request) return null
  const headers = new Headers(init?.headers)
  if (headers.has('Authorization')) headers.set('Authorization', `Bearer ${token}`)
  return await baseFetch(input, { ...init, headers })
}

const AUTH_PATHS = ['/auth/login', '/auth/refresh', '/auth/logout']

function authPath(url: string): boolean {
  const path = url.split('?')[0] ?? ''
  return AUTH_PATHS.some((suffix) => path.endsWith(suffix))
}

function handleAuthResponse(response: Response, context: ApiFetchContext) {
  if (response.status !== 401) return
  // A late response belongs to the identity that started the request.
  if (context.sessionGeneration !== authSessionGeneration() || context.sessionToken !== authToken()) return
  // The renewal never reached the service: the credential is not known to
  // be wrong, so the session stays and the caller handles its own 401.
  if (context.renewal === 'unavailable' || context.renewal === 'replaced') return
  handleUnauthorized(authToken())
}

function authToken(): string {
  try {
    return localStorage.getItem('token')?.trim() ?? ''
  } catch {
    return ''
  }
}

function requestBearerToken(input: Parameters<typeof fetch>[0], init?: Parameters<typeof fetch>[1]): string {
  const headers = input instanceof Request ? new Headers(input.headers) : new Headers()
  if (init?.headers) {
    new Headers(init.headers).forEach((value, key) => {
      headers.set(key, value)
    })
  }
  const authorization = headers.get('Authorization')?.trim() ?? ''
  const match = /^Bearer\s+(.+)$/i.exec(authorization)
  return match?.[1]?.trim() ?? ''
}

function addAuthorizationHeader(request: Request, options?: { body?: unknown, serializedBody?: unknown }): Request {
  const token = authToken()
  if (token) {
    unauthorizedNotified = false
    request.headers.set('Authorization', `Bearer ${token}`)
  }
  const identity = fileIdentity()
  if (usesPlatformFileRouting() && /\/bots\/[^/]+\/container\/fs(?:\/|$)/.test(new URL(request.url).pathname)) {
    routedRequests.set(request, identity)
  }
  const target = usesPlatformFileRouting() ? undefined : fileTarget(request.url, identity, true)
  if (target) {
    checkFileIdentity(identity)
    const body = options?.serializedBody !== undefined ? options.serializedBody : options?.body
    const dispatched = fileRequest(request, target, body as BodyInit | undefined)
    routedRequests.set(dispatched, identity)
    return dispatched
  }
  return request
}

function attachErrorResponseStatus(error: unknown, response?: Response, _request?: Request, options?: { throwOnError?: boolean }): unknown {
  if (!(options?.throwOnError ?? client.getConfig().throwOnError)) return error
  const status = response?.status
  if (typeof status !== 'number') return error
  if (error instanceof Error) {
    if (typeof (error as { status?: unknown }).status !== 'number') {
      ;(error as Error & { status?: number }).status = status
    }
    return error
  }
  if (error && typeof error === 'object' && !Array.isArray(error)) {
    if (typeof (error as { status?: unknown }).status === 'number') return error
    return { ...(error as Record<string, unknown>), status }
  }
  if (typeof error === 'string') {
    return error ? { status, message: error } : { status }
  }
  return { status }
}

function installAuthRequestInterceptor() {
  if (client.interceptors.request.exists(addAuthorizationHeader)) return
  client.interceptors.request.use(addAuthorizationHeader)
}

function installErrorStatusInterceptor() {
  if (client.interceptors.error.exists(attachErrorResponseStatus)) return
  client.interceptors.error.use(attachErrorResponseStatus)
}

/**
 * Configure the SDK client with base URL, auth interceptor, and 401 handling.
 * Call this once at app startup (main.ts).
 */
export function setupApiClient(options: SetupApiClientOptions = {}) {
  for (const retire of diagnosticLeases) retire()
  diagnosticBaseFetch = options.fetch ?? globalThis.fetch
  if (options.fileRouting === 'platform' && !options.fetch) throw new TypeError('Platform file routing requires its approved transport')
  fileRouting = options.fileRouting ?? 'browser'
  clearFileNetwork()
  const apiBaseUrl = options.baseUrl?.trim() || import.meta.env.VITE_API_URL?.trim() || '/api'

  onUnauthorizedHook = options.onUnauthorized
  configuredBaseFetch = options.fetch

  client.setConfig({
    baseUrl: apiBaseUrl,
    fetch: createApiFetch(options.fetch),
  })

  installAuthRequestInterceptor()
  installErrorStatusInterceptor()
}

export interface DiagnosticLease {
  readonly scope: string
  readonly botId: string
  assertCurrent(): void
  retire(): void
  sdkOptions(): { fetch: typeof fetch, signal: AbortSignal, redirect: RequestRedirect }
}
interface DiagnosticIdentity {
  assertCurrent(): void
  prepare(input: Parameters<typeof fetch>[0], init?: Parameters<typeof fetch>[1]): Request
}
const diagnosticLeases = new Set<() => void>()
let diagnosticBaseFetch: typeof fetch = globalThis.fetch
export async function openDiagnosticLease(botId: string): Promise<DiagnosticLease> {
  if (!/^[a-f0-9-]{36}$/i.test(botId)) throw new Error('DIAGNOSTIC_BOT')
  const token = authToken(), base = sdkApiBaseUrl(), generation = authSessionGeneration()
  if (!token) throw new Error('DIAGNOSTIC_IDENTITY')
  const controller = new AbortController()
  let offAuth = () => {}, offStorage = () => {}
  const retire = () => { controller.abort(); offAuth(); offStorage(); diagnosticLeases.delete(retire) }
  const assertCurrent = () => {
    if (controller.signal.aborted || generation !== authSessionGeneration() || token !== authToken() || base !== sdkApiBaseUrl()) {
      retire(); throw new Error('DIAGNOSTIC_IDENTITY_CHANGED')
    }
  }
  const identity: DiagnosticIdentity = {
    assertCurrent,
    prepare(input, init) {
      assertCurrent()
      const request = new Request(input, init), target = new URL(request.url), owner = new URL(base)
      const prefix = owner.pathname.replace(/\/+$/, '')
      const suffix = target.pathname.slice(prefix.length)
      if (target.origin !== owner.origin || !target.pathname.startsWith(prefix + '/') ||
        requestBearerToken(request) !== token ||
        !(suffix === '/users/me' && request.method === 'GET' ||
          suffix === `/bots/${botId}/container/fs/download` && request.method === 'GET' ||
          suffix === `/bots/${botId}/container/fs/upload` && request.method === 'POST')) {
        retire(); throw new Error('DIAGNOSTIC_DISPATCH_DENIED')
      }
      if (request.signal.aborted) retire()
      request.signal.addEventListener('abort', retire, { once: true, signal: controller.signal })
      assertCurrent()
      // Preserve the assembled SDK header. Never replace it with a saved token.
      return new Request(request, { signal: controller.signal, redirect: 'error' })
    },
  }
  offAuth = onAuthSessionCleared(retire)
  if (typeof window !== 'undefined') {
    const invalidate = () => retire()
    window.addEventListener('storage', invalidate)
    offStorage = () => window.removeEventListener('storage', invalidate)
  }
  diagnosticLeases.add(retire)
  const fetch = createApiFetch(diagnosticBaseFetch, [handleAuthResponse], identity)
  const sdkOptions = () => { assertCurrent(); return { fetch, signal: controller.signal, redirect: 'error' as RequestRedirect } }
  try {
    const { data } = await getUsersMe({ ...sdkOptions(), throwOnError: true })
    assertCurrent()
    if (!data.id) throw new Error('DIAGNOSTIC_PRINCIPAL')
    const bytes = new TextEncoder().encode(JSON.stringify([base, data.id, botId]))
    const digest = await crypto.subtle.digest('SHA-256', bytes)
    assertCurrent()
    const scope = Array.from(new Uint8Array(digest), x => x.toString(16).padStart(2, '0')).join('')
    return { scope, botId, assertCurrent, retire, sdkOptions }
  } catch (error) { retire(); throw error }
}
