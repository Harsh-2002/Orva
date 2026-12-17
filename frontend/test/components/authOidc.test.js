import { beforeEach, describe, expect, it, vi } from 'vitest'
import { createPinia, setActivePinia } from 'pinia'

const transport = vi.hoisted(() => ({ get: vi.fn(), post: vi.fn() }))
vi.mock('axios', () => ({
  default: { create: vi.fn(() => transport) },
}))

import { useAuthStore } from '@/stores/auth.js'

beforeEach(() => {
  setActivePinia(createPinia())
  vi.clearAllMocks()
})

describe('auth store OIDC status and errors', () => {
  it('stores and refreshes oidc_enabled and oidc_display_name from /auth/status', async () => {
    transport.get.mockResolvedValueOnce({
      data: { has_user: true, oidc_enabled: true, oidc_display_name: 'Pocket ID' },
    })
    const auth = useAuthStore()
    expect(await auth.fetchAuthStatus()).toBe(true)
    expect(auth.hasUser).toBe(true)
    expect(auth.oidcEnabled).toBe(true)
    expect(auth.oidcDisplayName).toBe('Pocket ID')

    transport.get.mockClear()
    await auth.fetchAuthStatus()
    expect(transport.get).not.toHaveBeenCalled()

    transport.get.mockResolvedValueOnce({
      data: { has_user: true, oidc_enabled: false, oidc_display_name: '' },
    })
    await auth.fetchAuthStatus({ force: true })
    expect(transport.get).toHaveBeenCalledWith('/api/v1/auth/status')
    expect(auth.oidcEnabled).toBe(false)
    expect(auth.oidcDisplayName).toBe('')
  })

  it('keeps local login usable when /auth/status fails', async () => {
    transport.get.mockRejectedValueOnce(new Error('network down'))
    const auth = useAuthStore()
    expect(await auth.fetchAuthStatus()).toBe(true)
    expect(auth.oidcEnabled).toBe(false)
    expect(auth.oidcDisplayName).toBe('')
  })

  it('returns the server error code from login alongside the message', async () => {
    transport.post.mockRejectedValueOnce({
      response: { data: { error: { code: 'ONBOARDING_REQUIRED', message: 'Setup is required' } } },
    })
    const auth = useAuthStore()
    const result = await auth.login('admin', 'password')
    expect(result).toEqual({
      success: false,
      code: 'ONBOARDING_REQUIRED',
      error: 'Setup is required',
    })
    expect(auth.isAuthenticated).toBe(false)
  })

  it('keeps the successful local login result unchanged', async () => {
    transport.post.mockResolvedValueOnce({ data: { user: { username: 'admin' } } })
    const auth = useAuthStore()
    expect(await auth.login('admin', 'password')).toEqual({ success: true })
    expect(auth.isAuthenticated).toBe(true)
    expect(auth.user).toEqual({ username: 'admin' })
  })

  it('exposes password_usable from /auth/me and skips session refresh for OIDC users', async () => {
    const soon = new Date(Date.now() + 2 * 3600 * 1000).toISOString()
    transport.get.mockResolvedValueOnce({
      data: { username: 'oidc-user', password_usable: false, expires_at: soon },
    })
    const auth = useAuthStore()
    expect(await auth.checkAuth()).toBe(true)
    expect(auth.user.password_usable).toBe(false)
    expect(auth.passwordUsable).toBe(false)
    expect(auth.shouldShowExpiryToast).toBe(false)

    transport.post.mockClear()
    const refreshed = await auth.refreshSession()
    expect(refreshed.success).toBe(false)
    expect(transport.post).not.toHaveBeenCalled()
  })

  it('keeps expiry refresh behavior for local password users', async () => {
    const soon = new Date(Date.now() + 2 * 3600 * 1000).toISOString()
    transport.get.mockResolvedValueOnce({
      data: { username: 'local', password_usable: true, expires_at: soon },
    })
    const auth = useAuthStore()
    expect(await auth.checkAuth()).toBe(true)
    expect(auth.passwordUsable).toBe(true)
    expect(auth.shouldShowExpiryToast).toBe(true)

    transport.post.mockResolvedValueOnce({ data: { expires_at: soon } })
    expect((await auth.refreshSession()).success).toBe(true)
    expect(transport.post).toHaveBeenCalledWith('/api/v1/auth/refresh')
  })
})
