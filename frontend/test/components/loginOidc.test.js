import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createMemoryHistory, createRouter } from 'vue-router'

const transport = vi.hoisted(() => ({ get: vi.fn(), post: vi.fn() }))
vi.mock('axios', () => ({
  default: { create: vi.fn(() => transport) },
}))

const nav = vi.hoisted(() => ({ assigned: [], targets: [] }))
vi.mock('@/utils/authRedirect', async (importOriginal) => {
  const actual = await importOriginal()
  return {
    ...actual,
    navigateAfterLogin: (router, target) => {
      nav.targets.push(actual.sanitizeLocalRedirect(target))
      const location = { assign: (url) => nav.assigned.push(url) }
      return actual.navigateAfterLogin(router, target, location)
    },
  }
})

import Login from '@/views/Login.vue'

const wrappers = []
const status = (overrides = {}) => ({
  has_user: true,
  oidc_enabled: false,
  oidc_display_name: '',
  ...overrides,
})

async function mountLogin({ query = {}, statusOverrides = {} } = {}) {
  const pinia = createPinia()
  setActivePinia(pinia)
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/login', name: 'login', component: { render: () => null } },
      { path: '/onboarding', name: 'onboarding', component: { render: () => null } },
      { path: '/', name: 'dashboard', component: { render: () => null } },
      { path: '/settings', name: 'settings', component: { render: () => null } },
      { path: '/:pathMatch(.*)*', name: 'not-found', component: { render: () => null } },
    ],
  })
  await router.push({ name: 'login', query })
  await router.isReady()
  transport.get.mockResolvedValueOnce({ data: status(statusOverrides) })
  const wrapper = mount(Login, { global: { plugins: [pinia, router] } })
  wrappers.push(wrapper)
  await flushPromises()
  return { wrapper, router, pinia }
}

async function submitLogin(wrapper, router, { post }) {
  transport.post.mockImplementationOnce(post)
  await wrapper.get('#login-username').setValue('admin')
  await wrapper.get('#login-password').setValue('password')
  await wrapper.get('form').trigger('submit')
  await flushPromises()
  return router.currentRoute.value
}

beforeEach(() => {
  vi.clearAllMocks()
  transport.get.mockReset()
  transport.post.mockReset()
  nav.assigned.length = 0
  nav.targets.length = 0
})

afterEach(() => {
  while (wrappers.length) wrappers.pop().unmount()
})

describe('Login OIDC action and redirect handling', () => {
  it('hides the SSO link when OIDC is disabled and keeps the password form', async () => {
    const { wrapper } = await mountLogin()
    expect(wrapper.find('[data-testid="oidc-login-link"]').exists()).toBe(false)
    expect(wrapper.find('#login-username').exists()).toBe(true)
    expect(wrapper.find('#login-password').exists()).toBe(true)
  })

  it('shows the SSO link when enabled and preserves the target', async () => {
    const { wrapper } = await mountLogin({
      query: { redirect: '/oauth/authorize?client_id=abc&state=xyz' },
      statusOverrides: { oidc_enabled: true, oidc_display_name: 'Pocket ID' },
    })
    const link = wrapper.get('[data-testid="oidc-login-link"]')
    expect(link.element.tagName).toBe('A')
    expect(link.text()).toContain('Continue with Pocket ID')
    expect(link.attributes('href')).toBe(
      '/api/v1/auth/oidc/login?redirect=%2Foauth%2Fauthorize%3Fclient_id%3Dabc%26state%3Dxyz',
    )
    expect(wrapper.find('#login-username').exists()).toBe(true)
    expect(wrapper.find('#login-password').exists()).toBe(true)
  })

  it('falls back to a generic SSO label when the display name is blank', async () => {
    const { wrapper } = await mountLogin({
      statusOverrides: { oidc_enabled: true, oidc_display_name: '' },
    })
    expect(wrapper.get('[data-testid="oidc-login-link"]').text()).toContain('Continue with Single sign-on')
  })

  it('sanitizes a malicious target in the SSO href', async () => {
    const { wrapper } = await mountLogin({
      query: { redirect: '//evil.example/steal' },
      statusOverrides: { oidc_enabled: true, oidc_display_name: 'Pocket ID' },
    })
    expect(wrapper.get('[data-testid="oidc-login-link"]').attributes('href'))
      .toBe('/api/v1/auth/oidc/login?redirect=%2F')
  })

  it('shows the expired session notice', async () => {
    const { wrapper } = await mountLogin({ query: { reason: 'expired' } })
    expect(wrapper.get('[role="alert"]').text()).toContain('Your session expired')
  })

  it.each([
    ['not_configured', 'Single sign-on is not configured on this instance.'],
    ['denied', 'Sign-in was cancelled or denied by your identity provider.'],
    ['provider_error', 'Your identity provider returned an error while signing you in.'],
    ['state_invalid', 'The sign-in request expired or was already used. Try again.'],
    ['exchange_failed', 'Could not complete the sign-in exchange with your identity provider.'],
    ['token_invalid', 'Your identity provider returned an invalid sign-in response.'],
    ['not_allowed', 'Your account is not allowed to sign in to this instance.'],
    ['unavailable', 'Your identity provider is unavailable right now. Try again later.'],
    ['failed', 'Single sign-on failed. Try again.'],
  ])('maps oidc_error=%s to a friendly alert', async (code, message) => {
    const { wrapper } = await mountLogin({ query: { oidc_error: code } })
    expect(wrapper.get('[role="alert"]').text()).toBe(message)
  })

  it('uses the generic message for an unknown oidc_error code', async () => {
    const { wrapper } = await mountLogin({ query: { oidc_error: 'something_new' } })
    expect(wrapper.get('[role="alert"]').text()).toBe('Single sign-on failed. Try again.')
  })

  it('routes local login to an SPA target', async () => {
    const { wrapper, router } = await mountLogin({ query: { redirect: '/settings' } })
    const route = await submitLogin(wrapper, router, {
      post: async () => ({ data: { user: { username: 'admin' } } }),
    })
    expect(route.path).toBe('/settings')
    expect(nav.assigned).toEqual([])
  })

  it.each(['/oauth/authorize?client_id=abc&state=xyz', '/web/settings'])(
    'uses full-page navigation for %s after local login',
    async (target) => {
      const { wrapper, router } = await mountLogin({ query: { redirect: target } })
      const route = await submitLogin(wrapper, router, {
        post: async () => ({ data: { user: { username: 'admin' } } }),
      })
      expect(nav.assigned).toEqual([target])
      expect(route.path).toBe('/login')
    },
  )

  it.each([
    '//evil.example/settings',
    'https://evil.example/settings',
    'javascript:alert(1)',
    '/\\evil.example',
    '/settings\nX-Injected: 1',
  ])('defaults malicious redirect %s to the local dashboard', async (target) => {
    const { wrapper, router } = await mountLogin({ query: { redirect: target } })
    const route = await submitLogin(wrapper, router, {
      post: async () => ({ data: { user: { username: 'admin' } } }),
    })
    expect(route.path).toBe('/')
    expect(nav.assigned).toEqual([])
  })

  it('routes to onboarding when login returns ONBOARDING_REQUIRED', async () => {
    const { wrapper, router } = await mountLogin()
    const route = await submitLogin(wrapper, router, {
      post: async () => {
        throw {
          response: {
            data: { error: { code: 'ONBOARDING_REQUIRED', message: 'Setup is required' } },
          },
        }
      },
    })
    expect(route.path).toBe('/onboarding')
    expect(nav.assigned).toEqual([])
  })

  it('shows the server login error message for other failures', async () => {
    const { wrapper, router } = await mountLogin()
    const route = await submitLogin(wrapper, router, {
      post: async () => {
        throw {
          response: {
            data: { error: { code: 'INVALID_CREDENTIALS', message: 'Invalid username or password' } },
          },
        }
      },
    })
    expect(route.path).toBe('/login')
    expect(wrapper.get('[role="alert"]').text()).toBe('Invalid username or password')
  })
})
