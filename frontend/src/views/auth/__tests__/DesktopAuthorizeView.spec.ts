import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'

const routerReplace = vi.fn()
const approveDesktopAuthMock = vi.fn()
const navigateToDesktopCallbackMock = vi.fn()
const logoutMock = vi.fn()
const refreshUserMock = vi.fn()
const showSuccessMock = vi.fn()
const showErrorMock = vi.fn()

let currentRoute: {
  query: Record<string, string>
  fullPath: string
}

vi.mock('vue-router', () => ({
  useRoute: () => currentRoute,
  useRouter: () => ({
    replace: routerReplace,
  }),
}))

vi.mock('@/components/layout', () => ({
  AuthLayout: {
    template: '<div class="auth-layout"><slot /></div>',
  },
}))

vi.mock('@/api/auth', () => ({
  approveDesktopAuth: (...args: unknown[]) => approveDesktopAuthMock(...args),
}))

vi.mock('@/utils/desktopAuth', async (importOriginal) => {
  const actual = await importOriginal<typeof import('@/utils/desktopAuth')>()
  return {
    ...actual,
    navigateToDesktopCallback: (...args: unknown[]) => navigateToDesktopCallbackMock(...args),
  }
})

vi.mock('@/stores', () => ({
  useAuthStore: () => ({
    isAuthenticated: true,
    user: { id: 42, email: 'alice@example.com', username: 'alice' },
    logout: logoutMock,
    refreshUser: refreshUserMock,
  }),
  useAppStore: () => ({
    showSuccess: showSuccessMock,
    showError: showErrorMock,
  }),
}))

const VALID_CHALLENGE = 'E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM'
const VALID_STATE = 'state-token-1234567890'

async function mountView() {
  const { default: DesktopAuthorizeView } = await import('../DesktopAuthorizeView.vue')
  const wrapper = mount(DesktopAuthorizeView, {
    global: {
      stubs: {
        RouterLink: {
          template: '<a><slot /></a>',
        },
      },
    },
  })
  await flushPromises()
  return wrapper
}

describe('DesktopAuthorizeView', () => {
  beforeEach(() => {
    routerReplace.mockReset()
    approveDesktopAuthMock.mockReset()
    navigateToDesktopCallbackMock.mockReset()
    logoutMock.mockReset()
    refreshUserMock.mockReset()
    showSuccessMock.mockReset()
    showErrorMock.mockReset()
    currentRoute = {
      query: {
        client: 'bestcodex',
        port: '54321',
        state: VALID_STATE,
        code_challenge: VALID_CHALLENGE,
        code_challenge_method: 'S256',
      },
      fullPath: `/desktop/authorize?client=bestcodex&port=54321&state=${VALID_STATE}&code_challenge=${VALID_CHALLENGE}&code_challenge_method=S256`,
    }
  })

  it('rejects invalid query params without exposing approve button', async () => {
    currentRoute = {
      query: { redirect_uri: 'https://evil.example/callback', state: VALID_STATE },
      fullPath: '/desktop/authorize',
    }
    const wrapper = await mountView()
    expect(wrapper.text()).toContain('授权请求无效')
    expect(wrapper.find('[data-testid="desktop-auth-approve-btn"]').exists()).toBe(false)
  })

  it('approves request, redirects to loopback callback, and renders fallback code', async () => {
    approveDesktopAuthMock.mockResolvedValue({
      code: 'dac_testcode123',
      redirect_url: `http://127.0.0.1:54321/callback?code=dac_testcode123&state=${VALID_STATE}`,
      expires_in: 120,
    })

    const wrapper = await mountView()
    expect(wrapper.text()).toContain('alice@example.com')

    await wrapper.get('[data-testid="desktop-auth-approve-btn"]').trigger('click')
    await flushPromises()

    expect(approveDesktopAuthMock).toHaveBeenCalledWith({
      client: 'bestcodex',
      redirect_uri: 'http://127.0.0.1:54321/callback',
      state: VALID_STATE,
      code_challenge: VALID_CHALLENGE,
      code_challenge_method: 'S256',
    })
    expect(navigateToDesktopCallbackMock).toHaveBeenCalledWith(
      `http://127.0.0.1:54321/callback?code=dac_testcode123&state=${VALID_STATE}`,
    )
    expect(wrapper.get('[data-testid="desktop-auth-code"]').text()).toBe('dac_testcode123')
  })

  it('redirects with access_denied when cancelled', async () => {
    const wrapper = await mountView()
    await wrapper.get('[data-testid="desktop-auth-cancel-btn"]').trigger('click')
    await flushPromises()

    expect(navigateToDesktopCallbackMock).toHaveBeenCalledWith(
      `http://127.0.0.1:54321/callback?error=access_denied&state=${VALID_STATE}`,
    )
    expect(wrapper.text()).toContain('已取消授权')
  })
})
