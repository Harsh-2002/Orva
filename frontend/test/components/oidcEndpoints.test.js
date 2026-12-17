import { beforeEach, describe, expect, it, vi } from 'vitest'

const client = vi.hoisted(() => ({
  get: vi.fn(),
  put: vi.fn(),
  post: vi.fn(),
}))
vi.mock('@/api/client', () => ({
  default: client,
  fnClient: {},
  getApiKey: () => '',
}))

import { getOIDCSettings, setOIDCSettings, testOIDCDiscovery } from '@/api/endpoints'

beforeEach(() => {
  vi.clearAllMocks()
})

describe('OIDC endpoint helpers', () => {
  it('uses cookie session auth for settings reads, writes, and discovery tests', async () => {
    client.get.mockResolvedValueOnce({ data: {} })
    client.put.mockResolvedValueOnce({ data: {} })
    client.post.mockResolvedValueOnce({ data: {} })
    client.post.mockResolvedValueOnce({ data: {} })

    await getOIDCSettings()
    expect(client.get).toHaveBeenCalledWith('/settings/oidc', { sessionOnly: true })

    const payload = {
      enabled: true,
      display_name: 'Pocket ID',
      issuer: 'https://auth.example.com',
      client_id: 'orva',
      scopes: ['openid', 'groups'],
      allowed_groups: ['admins'],
      expected_revision: 2,
    }
    await setOIDCSettings(payload)
    expect(client.put).toHaveBeenCalledWith('/settings/oidc', payload, { sessionOnly: true })

    await testOIDCDiscovery('  https://draft.example.com  ')
    expect(client.post).toHaveBeenCalledWith(
      '/settings/oidc/test',
      { issuer: 'https://draft.example.com' },
      { sessionOnly: true },
    )

    await testOIDCDiscovery('')
    expect(client.post).toHaveBeenLastCalledWith('/settings/oidc/test', {}, { sessionOnly: true })
  })
})
