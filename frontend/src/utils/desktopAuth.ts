import type { LocationQuery } from 'vue-router'

export const DESKTOP_AUTH_DEFAULT_CLIENT = 'bestcodex'
export const DESKTOP_AUTH_CALLBACK_PATH = '/callback'

const ALLOWED_CLIENTS = new Set<string>([DESKTOP_AUTH_DEFAULT_CLIENT])
const RFC7636_UNRESERVED_RE = /^[A-Za-z0-9._~-]+$/
const BASE64URL_S256_CHALLENGE_RE = /^[A-Za-z0-9_-]{43}$/
const PORT_DIGITS_RE = /^[1-9][0-9]{0,4}$/

export interface ParsedDesktopAuthorizeRequest {
  valid: true
  client: string
  redirectUri: string
  state: string
  codeChallenge: string
  codeChallengeMethod: 'S256'
}

export interface InvalidDesktopAuthorizeRequest {
  valid: false
  reason: 'invalid_client' | 'invalid_redirect_uri' | 'invalid_state' | 'invalid_challenge'
}

export type DesktopAuthorizeParseResult =
  | ParsedDesktopAuthorizeRequest
  | InvalidDesktopAuthorizeRequest

function firstQueryValue(value: LocationQuery[string] | string | string[] | null | undefined): string {
  if (Array.isArray(value)) {
    return typeof value[0] === 'string' ? value[0] : ''
  }
  return typeof value === 'string' ? value : ''
}

export function normalizeDesktopRedirectUri(raw: string): string | null {
  const trimmed = raw.trim()
  if (!trimmed || trimmed.length > 256) {
    return null
  }
  let parsed: URL
  try {
    parsed = new URL(trimmed)
  } catch {
    return null
  }
  if (parsed.protocol !== 'http:' || parsed.username || parsed.password || parsed.search || parsed.hash) {
    return null
  }
  const host = parsed.hostname.toLowerCase()
  if (host !== '127.0.0.1' && host !== 'localhost') {
    return null
  }
  if (!parsed.port || !PORT_DIGITS_RE.test(parsed.port)) {
    return null
  }
  const port = Number(parsed.port)
  if (!Number.isInteger(port) || port < 1 || port > 65535) {
    return null
  }
  if (parsed.pathname !== DESKTOP_AUTH_CALLBACK_PATH) {
    return null
  }
  const canonical = `http://${host}:${port}${DESKTOP_AUTH_CALLBACK_PATH}`
  return canonical === trimmed ? canonical : null
}

export function parseDesktopAuthorizeQuery(
  query: LocationQuery | Record<string, string | string[] | null | undefined>,
): DesktopAuthorizeParseResult {
  const rawClient = firstQueryValue(query.client).trim().toLowerCase()
  const client = rawClient || DESKTOP_AUTH_DEFAULT_CLIENT
  if (!ALLOWED_CLIENTS.has(client)) {
    return { valid: false, reason: 'invalid_client' }
  }

  let redirectUri: string | null = null
  const rawPort = firstQueryValue(query.port).trim()
  if (rawPort) {
    if (PORT_DIGITS_RE.test(rawPort)) {
      const port = Number(rawPort)
      if (Number.isInteger(port) && port >= 1 && port <= 65535) {
        redirectUri = `http://127.0.0.1:${port}${DESKTOP_AUTH_CALLBACK_PATH}`
      }
    }
  } else {
    redirectUri = normalizeDesktopRedirectUri(firstQueryValue(query.redirect_uri))
  }
  if (!redirectUri) {
    return { valid: false, reason: 'invalid_redirect_uri' }
  }

  const state = firstQueryValue(query.state).trim()
  if (state.length < 16 || state.length > 128 || !RFC7636_UNRESERVED_RE.test(state)) {
    return { valid: false, reason: 'invalid_state' }
  }

  const method = firstQueryValue(query.code_challenge_method).trim()
  const codeChallenge = firstQueryValue(query.code_challenge).trim()
  if (method !== 'S256' || !BASE64URL_S256_CHALLENGE_RE.test(codeChallenge)) {
    return { valid: false, reason: 'invalid_challenge' }
  }

  return {
    valid: true,
    client,
    redirectUri,
    state,
    codeChallenge,
    codeChallengeMethod: 'S256',
  }
}

export function isSafeDesktopCallbackRedirect(url: string, expectedRedirectUri: string): boolean {
  const normalizedExpected = normalizeDesktopRedirectUri(expectedRedirectUri)
  if (!normalizedExpected || !url.startsWith(`${normalizedExpected}?`)) {
    return false
  }
  try {
    const parsed = new URL(url)
    const expected = new URL(normalizedExpected)
    return (
      parsed.protocol === expected.protocol &&
      parsed.host === expected.host &&
      parsed.pathname === expected.pathname &&
      !parsed.username &&
      !parsed.password
    )
  } catch {
    return false
  }
}

export function buildDesktopDenyRedirectUrl(redirectUri: string, state: string): string | null {
  const normalized = normalizeDesktopRedirectUri(redirectUri)
  if (!normalized) {
    return null
  }
  const params = new URLSearchParams({ error: 'access_denied', state })
  return `${normalized}?${params.toString()}`
}

export function navigateToDesktopCallback(url: string): void {
  window.location.assign(url)
}
