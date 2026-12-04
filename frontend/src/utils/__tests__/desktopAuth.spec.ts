import { describe, expect, it } from 'vitest'
import {
  buildDesktopDenyRedirectUrl,
  isSafeDesktopCallbackRedirect,
  normalizeDesktopRedirectUri,
  parseDesktopAuthorizeQuery,
} from '../desktopAuth'

const VALID_CHALLENGE = 'E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM'
const VALID_STATE = 'state-token-1234567890'

describe('desktopAuth utils', () => {
  it('parses port-based query without :// into 127.0.0.1 callback', () => {
    const result = parseDesktopAuthorizeQuery({
      client: 'bestcodex',
      port: '54321',
      state: VALID_STATE,
      code_challenge: VALID_CHALLENGE,
      code_challenge_method: 'S256',
    })
    expect(result).toEqual({
      valid: true,
      client: 'bestcodex',
      redirectUri: 'http://127.0.0.1:54321/callback',
      state: VALID_STATE,
      codeChallenge: VALID_CHALLENGE,
      codeChallengeMethod: 'S256',
    })
  })

  it('accepts explicit loopback redirect_uri when port is omitted', () => {
    const result = parseDesktopAuthorizeQuery({
      redirect_uri: 'http://localhost:43123/callback',
      state: VALID_STATE,
      code_challenge: VALID_CHALLENGE,
      code_challenge_method: 'S256',
    })
    expect(result).toEqual({
      valid: true,
      client: 'bestcodex',
      redirectUri: 'http://localhost:43123/callback',
      state: VALID_STATE,
      codeChallenge: VALID_CHALLENGE,
      codeChallengeMethod: 'S256',
    })
  })

  it('rejects non-loopback redirects, invalid ports, plain method, and bad clients', () => {
    expect(normalizeDesktopRedirectUri('https://evil.example/callback')).toBeNull()
    expect(normalizeDesktopRedirectUri('http://127.0.0.1/callback')).toBeNull()
    expect(normalizeDesktopRedirectUri('http://127.0.0.1:70000/callback')).toBeNull()
    expect(normalizeDesktopRedirectUri('http://127.0.0.1:54321/other')).toBeNull()
    expect(normalizeDesktopRedirectUri('http://127.0.0.1:54321/callback?a=1')).toBeNull()

    expect(
      parseDesktopAuthorizeQuery({
        port: '0',
        state: VALID_STATE,
        code_challenge: VALID_CHALLENGE,
        code_challenge_method: 'S256',
      }),
    ).toEqual({ valid: false, reason: 'invalid_redirect_uri' })

    expect(
      parseDesktopAuthorizeQuery({
        client: 'evil',
        port: '54321',
        state: VALID_STATE,
        code_challenge: VALID_CHALLENGE,
        code_challenge_method: 'S256',
      }),
    ).toEqual({ valid: false, reason: 'invalid_client' })

    expect(
      parseDesktopAuthorizeQuery({
        port: '54321',
        state: 'short',
        code_challenge: VALID_CHALLENGE,
        code_challenge_method: 'S256',
      }),
    ).toEqual({ valid: false, reason: 'invalid_state' })

    expect(
      parseDesktopAuthorizeQuery({
        port: '54321',
        state: VALID_STATE,
        code_challenge: VALID_CHALLENGE,
        code_challenge_method: 'plain',
      }),
    ).toEqual({ valid: false, reason: 'invalid_challenge' })
  })

  it('validates callback redirect URLs against expected loopback URI', () => {
    const expected = 'http://127.0.0.1:54321/callback'
    expect(
      isSafeDesktopCallbackRedirect(
        'http://127.0.0.1:54321/callback?code=dac_abc&state=state-token-1234567890',
        expected,
      ),
    ).toBe(true)
    expect(
      isSafeDesktopCallbackRedirect(
        'http://127.0.0.1:54322/callback?code=dac_abc',
        expected,
      ),
    ).toBe(false)
    expect(
      isSafeDesktopCallbackRedirect(
        'https://evil.example/callback?code=dac_abc',
        expected,
      ),
    ).toBe(false)
  })

  it('builds deny redirect URL safely', () => {
    expect(buildDesktopDenyRedirectUrl('http://127.0.0.1:54321/callback', VALID_STATE)).toBe(
      `http://127.0.0.1:54321/callback?error=access_denied&state=${VALID_STATE}`,
    )
    expect(buildDesktopDenyRedirectUrl('https://evil.example/callback', VALID_STATE)).toBeNull()
  })
})
