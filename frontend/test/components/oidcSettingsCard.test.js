import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { KeepAlive, defineComponent, h, nextTick, ref } from 'vue'

const api = vi.hoisted(() => ({
  getOIDCSettings: vi.fn(),
  setOIDCSettings: vi.fn(),
  testOIDCDiscovery: vi.fn(),
}))
const clipboard = vi.hoisted(() => ({ copyText: vi.fn() }))
vi.mock('@/api/endpoints', () => api)
vi.mock('@/utils/clipboard', () => clipboard)

import OIDCSettingsCard from '@/components/settings/OIDCSettingsCard.vue'

const SETTINGS = {
  enabled: true,
  display_name: 'Pocket ID',
  issuer: 'https://auth.example.com',
  client_id: 'orva',
  scopes: ['openid', 'profile', 'email', 'groups'],
  allowed_groups: ['infrastructure-admins', 'operators'],
  has_client_secret: true,
  revision: 3,
  callback_url: 'https://orva.example.com/api/v1/auth/oidc/callback',
}

const wrappers = []
const mountCard = async (settings = SETTINGS) => {
  api.getOIDCSettings.mockResolvedValueOnce({ data: settings })
  const wrapper = mount(OIDCSettingsCard)
  wrappers.push(wrapper)
  await flushPromises()
  return wrapper
}

const buttonByText = (wrapper, text) =>
  wrapper.findAll('button').find((button) => button.text().includes(text))

beforeEach(() => {
  vi.clearAllMocks()
  api.getOIDCSettings.mockReset()
  api.setOIDCSettings.mockReset()
  api.testOIDCDiscovery.mockReset()
  clipboard.copyText.mockReset()
})

afterEach(() => {
  while (wrappers.length) wrappers.pop().unmount()
})

describe('OIDCSettingsCard', () => {
  it('shows a loading state, then loads settings and never renders a stored secret', async () => {
    let resolve
    api.getOIDCSettings.mockReturnValueOnce(new Promise((r) => { resolve = r }))
    const wrapper = mount(OIDCSettingsCard)
    wrappers.push(wrapper)
    expect(wrapper.text()).toContain('Loading single sign-on settings')
    resolve({
      data: {
        ...SETTINGS,
        client_secret: 'TOP-SECRET-VALUE',
        secret_ciphertext: 'CIPHERTEXT-VALUE',
      },
    })
    await flushPromises()
    expect(wrapper.get('#oidc-enabled').element.checked).toBe(true)
    expect(wrapper.get('#oidc-display-name').element.value).toBe('Pocket ID')
    expect(wrapper.get('#oidc-issuer').element.value).toBe('https://auth.example.com')
    expect(wrapper.get('#oidc-client-id').element.value).toBe('orva')
    expect(wrapper.get('#oidc-scopes').element.value).toBe('openid, profile, email, groups')
    expect(wrapper.get('#oidc-allowed-groups').element.value).toBe('infrastructure-admins, operators')
    expect(wrapper.get('#oidc-callback-url').element.value).toBe(SETTINGS.callback_url)
    const secret = wrapper.get('#oidc-client-secret')
    expect(secret.attributes('type')).toBe('password')
    expect(secret.element.value).toBe('')
    expect(secret.attributes('placeholder')).toContain('Leave blank')
    expect(wrapper.text()).toContain('A client secret is stored')
    expect(wrapper.html()).not.toContain('TOP-SECRET-VALUE')
    expect(wrapper.html()).not.toContain('CIPHERTEXT-VALUE')
  })

  it('shows a load error with Retry and reloads on click', async () => {
    api.getOIDCSettings.mockRejectedValueOnce({
      response: { data: { error: { message: 'Admin access required' } } },
    })
    const wrapper = mount(OIDCSettingsCard)
    wrappers.push(wrapper)
    await flushPromises()
    expect(wrapper.get('[role="alert"]').text()).toContain('Admin access required')
    const retry = buttonByText(wrapper, 'Retry')
    expect(retry).toBeTruthy()
    api.getOIDCSettings.mockResolvedValueOnce({ data: SETTINGS })
    await retry.trigger('click')
    await flushPromises()
    expect(api.getOIDCSettings).toHaveBeenCalledTimes(2)
    expect(wrapper.get('#oidc-display-name').element.value).toBe('Pocket ID')
  })

  it('requires a client secret when none is stored and allows saving without allowed groups', async () => {
    const disabled = {
      ...SETTINGS,
      enabled: false,
      allowed_groups: [],
      has_client_secret: false,
    }
    const wrapper = await mountCard(disabled)
    expect(wrapper.get('#oidc-enabled').element.checked).toBe(false)
    expect(wrapper.get('#oidc-client-secret').attributes('placeholder')).toBe('Enter client secret')
    expect(wrapper.text()).toContain('No client secret is stored yet')
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(api.setOIDCSettings).not.toHaveBeenCalled()
    expect(wrapper.get('[role="alert"]').text()).toContain('client secret is required')

    await wrapper.get('#oidc-client-secret').setValue('first-secret')
    api.setOIDCSettings.mockResolvedValueOnce({
      data: { ...disabled, revision: 4, has_client_secret: true },
    })
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(api.setOIDCSettings).toHaveBeenCalledWith({
      enabled: false,
      display_name: 'Pocket ID',
      issuer: 'https://auth.example.com',
      client_id: 'orva',
      client_secret: 'first-secret',
      scopes: ['openid', 'profile', 'email', 'groups'],
      allowed_groups: [],
      expected_revision: 3,
    })
    expect(wrapper.get('[role="status"]').text()).toContain('Single sign-on settings saved')
  })

  it('requires allowed groups before enabling sign-in', async () => {
    const wrapper = await mountCard()
    await wrapper.get('#oidc-allowed-groups').setValue('')
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(api.setOIDCSettings).not.toHaveBeenCalled()
    const alerts = wrapper.findAll('[role="alert"]').map((node) => node.text()).join(' ')
    expect(alerts).toContain('Add at least one allowed group')
  })

  it('parses comma and space separated lists, omits a blank secret, and updates the revision', async () => {
    const wrapper = await mountCard()
    await wrapper.get('#oidc-display-name').setValue('Company SSO')
    await wrapper.get('#oidc-issuer').setValue('https://sso.example.com')
    await wrapper.get('#oidc-client-id').setValue('orva-web')
    await wrapper.get('#oidc-scopes').setValue('openid groups, email openid')
    await wrapper.get('#oidc-allowed-groups').setValue('admins, ops, admins')
    api.setOIDCSettings.mockResolvedValueOnce({
      data: {
        ...SETTINGS,
        enabled: true,
        display_name: 'Company SSO',
        issuer: 'https://sso.example.com',
        client_id: 'orva-web',
        scopes: ['openid', 'groups', 'email'],
        allowed_groups: ['admins', 'ops'],
        revision: 4,
        has_client_secret: true,
      },
    })
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    const payload = api.setOIDCSettings.mock.calls[0][0]
    expect(payload).toEqual({
      enabled: true,
      display_name: 'Company SSO',
      issuer: 'https://sso.example.com',
      client_id: 'orva-web',
      scopes: ['openid', 'groups', 'email'],
      allowed_groups: ['admins', 'ops'],
      expected_revision: 3,
    })
    expect(payload).not.toHaveProperty('client_secret')
    expect(wrapper.get('#oidc-client-secret').element.value).toBe('')
    expect(wrapper.get('[role="status"]').text()).toContain('Single sign-on settings saved')

    api.setOIDCSettings.mockResolvedValueOnce({ data: { ...SETTINGS, revision: 5 } })
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(api.setOIDCSettings.mock.calls[1][0].expected_revision).toBe(4)
  })

  it('sends a new secret when entered, then clears the field and keeps it out of the DOM', async () => {
    const wrapper = await mountCard()
    await wrapper.get('#oidc-client-secret').setValue('brand-new-secret')
    api.setOIDCSettings.mockResolvedValueOnce({
      data: { ...SETTINGS, revision: 4, has_client_secret: true },
    })
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(api.setOIDCSettings.mock.calls[0][0].client_secret).toBe('brand-new-secret')
    expect(wrapper.get('#oidc-client-secret').element.value).toBe('')
    expect(wrapper.html()).not.toContain('brand-new-secret')
  })

  it('shows save failures as an alert and keeps the revision for retry', async () => {
    const wrapper = await mountCard()
    api.setOIDCSettings.mockRejectedValueOnce({
      response: { data: { error: { message: 'Single sign-on settings changed elsewhere' } } },
    })
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(wrapper.get('[role="alert"]').text()).toContain('settings changed elsewhere')
    api.setOIDCSettings.mockResolvedValueOnce({ data: { ...SETTINGS, revision: 4 } })
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(api.setOIDCSettings.mock.calls[1][0].expected_revision).toBe(3)
  })

  it('recovers from a revision conflict by reloading the current settings', async () => {
    const wrapper = await mountCard()
    api.setOIDCSettings.mockRejectedValueOnce({
      response: {
        status: 409,
        data: { error: { message: 'OIDC settings changed; reload and retry' } },
      },
    })
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(wrapper.get('[role="alert"]').text()).toContain('reload and retry')
    api.getOIDCSettings.mockResolvedValueOnce({
      data: { ...SETTINGS, display_name: 'Changed elsewhere', revision: 5 },
    })
    await buttonByText(wrapper, 'Reload').trigger('click')
    await flushPromises()
    expect(api.getOIDCSettings).toHaveBeenCalledTimes(2)
    expect(wrapper.get('#oidc-display-name').element.value).toBe('Changed elsewhere')
    expect(wrapper.find('[role="alert"]').exists()).toBe(false)
  })

  it('refreshes server state on keep-alive activation unless a draft is dirty', async () => {
    const show = ref(true)
    const Host = defineComponent({
      setup() {
        return () => h(
          KeepAlive,
          null,
          { default: () => (show.value ? h(OIDCSettingsCard) : h('div')) },
        )
      },
    })
    api.getOIDCSettings.mockResolvedValueOnce({ data: SETTINGS })
    const wrapper = mount(Host)
    wrappers.push(wrapper)
    await flushPromises()
    expect(api.getOIDCSettings).toHaveBeenCalledTimes(1)

    // Clean draft refreshes on return to the cached Settings view.
    api.getOIDCSettings.mockResolvedValueOnce({
      data: { ...SETTINGS, display_name: 'Updated elsewhere', revision: 4 },
    })
    show.value = false
    await nextTick()
    show.value = true
    await flushPromises()
    expect(api.getOIDCSettings).toHaveBeenCalledTimes(2)
    expect(wrapper.get('#oidc-display-name').element.value).toBe('Updated elsewhere')

    // Unsaved edits are preserved instead of silently refreshed away.
    await wrapper.get('#oidc-display-name').setValue('Unsaved draft')
    show.value = false
    await nextTick()
    show.value = true
    await flushPromises()
    expect(api.getOIDCSettings).toHaveBeenCalledTimes(2)
    expect(wrapper.get('#oidc-display-name').element.value).toBe('Unsaved draft')
  })

  it('tests discovery with the draft issuer and shows success or error', async () => {
    const wrapper = await mountCard()
    await wrapper.get('#oidc-issuer').setValue('https://draft.example.com')
    api.testOIDCDiscovery.mockResolvedValueOnce({
      data: {
        issuer: 'https://draft.example.com',
        authorization_endpoint: 'https://draft.example.com/authorize',
        token_endpoint: 'https://draft.example.com/token',
        jwks_uri: 'https://draft.example.com/jwks',
        end_session_endpoint: 'https://draft.example.com/logout',
      },
    })
    await buttonByText(wrapper, 'Test discovery').trigger('click')
    await flushPromises()
    expect(api.testOIDCDiscovery).toHaveBeenCalledWith('https://draft.example.com')
    const success = wrapper.findAll('[role="status"]').map((node) => node.text()).join(' ')
    expect(success).toContain('Discovery succeeded')
    expect(success).toContain('https://draft.example.com/authorize')
    expect(success).toContain('https://draft.example.com/jwks')

    api.testOIDCDiscovery.mockRejectedValueOnce({
      response: { data: { error: { message: 'Issuer discovery failed' } } },
    })
    await buttonByText(wrapper, 'Test discovery').trigger('click')
    await flushPromises()
    expect(wrapper.get('[role="alert"]').text()).toContain('Issuer discovery failed')
    expect(wrapper.findAll('[role="status"]')).toHaveLength(0)
  })

  it('disables actions while saving', async () => {
    const wrapper = await mountCard()
    let resolveSave
    api.setOIDCSettings.mockReturnValueOnce(new Promise((resolve) => { resolveSave = resolve }))
    await wrapper.get('form').trigger('submit')
    await nextTick()
    const save = buttonByText(wrapper, 'Save')
    const test = buttonByText(wrapper, 'Test discovery')
    expect(save.attributes('disabled')).toBeDefined()
    expect(test.attributes('disabled')).toBeDefined()
    resolveSave({ data: { ...SETTINGS, revision: 4 } })
    await flushPromises()
    expect(save.attributes('disabled')).toBeUndefined()
  })

  it('copies the read-only callback URL', async () => {
    const wrapper = await mountCard()
    clipboard.copyText.mockResolvedValue(true)
    const copy = buttonByText(wrapper, 'Copy')
    expect(copy).toBeTruthy()
    await copy.trigger('click')
    await flushPromises()
    expect(clipboard.copyText).toHaveBeenCalledWith(SETTINGS.callback_url)
    expect(wrapper.get('#oidc-callback-url').attributes('readonly')).toBeDefined()
    expect(buttonByText(wrapper, 'Copied')).toBeTruthy()
  })
})
