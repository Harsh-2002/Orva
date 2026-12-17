import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, shallowMount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createMemoryHistory, createRouter } from 'vue-router'

vi.mock('@/api/endpoints', async (importOriginal) => {
  const actual = await importOriginal()
  return {
    ...actual,
    uploadRestore: vi.fn(),
    getStorage: vi.fn(),
    runVacuum: vi.fn(),
    listConnectedApps: vi.fn(),
    revokeConnectedApp: vi.fn(),
    removeOAuthApplication: vi.fn(),
    listSessions: vi.fn(),
    getSessionLifetime: vi.fn(),
    setSessionLifetime: vi.fn(),
    revokeSession: vi.fn(),
    getOIDCSettings: vi.fn(),
    setOIDCSettings: vi.fn(),
    testOIDCDiscovery: vi.fn(),
  }
})

import * as endpoints from '@/api/endpoints'
import Settings from '@/views/Settings.vue'
import OIDCSettingsCard from '@/components/settings/OIDCSettingsCard.vue'
import { useAuthStore } from '@/stores/auth.js'

const wrappers = []

async function mountSettings(user) {
  const pinia = createPinia()
  setActivePinia(pinia)
  const auth = useAuthStore()
  auth.isAuthenticated = true
  auth.user = user
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/settings', name: 'settings', component: { render: () => null } },
      { path: '/login', name: 'login', component: { render: () => null } },
      { path: '/docs', name: 'docs', component: { render: () => null } },
      { path: '/:pathMatch(.*)*', component: { render: () => null } },
    ],
  })
  await router.push('/settings')
  await router.isReady()
  const wrapper = shallowMount(Settings, { global: { plugins: [pinia, router] } })
  wrappers.push(wrapper)
  await flushPromises()
  return { wrapper, auth }
}

beforeEach(() => {
  vi.clearAllMocks()
  endpoints.getStorage.mockResolvedValue({
    data: {
      db_bytes: 0,
      wal_bytes: 0,
      functions_bytes: 0,
      total_bytes: 0,
      db_free_pages: 0,
      db_page_size: 0,
    },
  })
  endpoints.listConnectedApps.mockResolvedValue({ data: { apps: [] } })
  endpoints.listSessions.mockResolvedValue({ data: { sessions: [] } })
  endpoints.getSessionLifetime.mockResolvedValue({ data: { days: 7 } })
})

afterEach(() => {
  while (wrappers.length) wrappers.pop().unmount()
})

describe('Settings account section', () => {
  it('hides change-password and shows the managed identity note for OIDC users', async () => {
    const { wrapper } = await mountSettings({ username: 'oidc-admin', password_usable: false })
    expect(wrapper.find('#settings-current-password').exists()).toBe(false)
    expect(wrapper.find('#settings-new-password').exists()).toBe(false)
    expect(wrapper.text()).toContain('Managed by your identity provider')
    expect(wrapper.text()).toContain('single sign-on')
    expect(wrapper.text()).toContain('Change your password with your identity provider')
  })

  it('keeps the change-password form for local password users', async () => {
    const { wrapper } = await mountSettings({ username: 'admin', password_usable: true })
    expect(wrapper.find('#settings-current-password').exists()).toBe(true)
    expect(wrapper.find('#settings-new-password').exists()).toBe(true)
    expect(wrapper.find('#settings-confirm-password').exists()).toBe(true)
    expect(wrapper.text()).not.toContain('Managed by your identity provider')
  })

  it('treats an older /auth/me response without password_usable as a local user', async () => {
    const { wrapper } = await mountSettings({ username: 'legacy-admin' })
    expect(wrapper.find('#settings-current-password').exists()).toBe(true)
    expect(wrapper.text()).not.toContain('Managed by your identity provider')
  })

  it('embeds the OIDC settings card in Settings', async () => {
    const { wrapper } = await mountSettings({ username: 'admin', password_usable: true })
    expect(wrapper.findComponent(OIDCSettingsCard).exists()).toBe(true)
  })
})
