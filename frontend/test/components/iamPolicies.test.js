import { afterEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import IAMPolicies from '@/views/IAMPolicies.vue'
import IAMPolicyDetail from '@/views/IAMPolicyDetail.vue'

const FN_A = '11111111-1111-4111-8111-111111111111'
const FN_B = '22222222-2222-4222-8222-222222222222'
const functions = [{ id: FN_A, name: 'reader' }, { id: FN_B, name: 'sender' }]
const empty = { schema_version: 1, allow: [], inbound: [] }
const wrappers = []
afterEach(() => { while (wrappers.length) wrappers.pop().unmount() })

function mountView(component, props) {
  const wrapper = mount(component, {
    props,
    global: { stubs: { RouterLink: { props: ['to'], template: '<a :href="to"><slot /></a>' } } },
  })
  wrappers.push(wrapper)
  return wrapper
}

const button = (view, label) => view.findAll('button').find((item) => item.text() === label)
function fixture(overrides = {}) {
  const policy = { id: 'policy-a', name: 'Read reports', latest_version: '2', revoked: false, definition_revision: '2', membership_revision: '1', ...overrides }
  const snapshot = { policy, version: { policy: empty }, history: [], attachments: [], can_manage: true }
  return {
    snapshot,
    api: {
      list: vi.fn(async () => ({ can_manage: true, items: [policy, { ...policy, id: 'policy-b', name: 'Old import', revoked: true }] })),
      get: vi.fn(async () => snapshot),
      permissions: vi.fn(async (id) => ({ function: { id }, host: { revision: '7' } })),
      mutate: vi.fn(async (_, operation, body) => operation === 'impact'
        ? { preview_only: true, owners: body.owners.map(({ function_id }) => ({ function_id, before: empty, after: empty })) }
        : { policy }),
    },
  }
}

describe('saved policy navigation', () => {
  it('opens a policy once from the name, and puts revoked policies in a separate view', async () => {
    const { api } = fixture()
    const view = mountView(IAMPolicies, { api, functions })
    await flushPromises()
    expect(button(view, 'New policy')).toBeDefined()
    expect(button(view, 'Old import')).toBeUndefined()
    await button(view, 'Read reports').trigger('click')
    expect(view.emitted('select')).toEqual([['policy-a']])
    await button(view, 'Revoked policies').trigger('click')
    expect(button(view, 'Old import')).toBeDefined()
    expect(button(view, 'Read reports')).toBeUndefined()
  })

  it('shows selected details in place of the list', async () => {
    const { api } = fixture()
    const view = mountView(IAMPolicies, { policyId: 'policy-a', api, functions })
    await flushPromises()
    expect(view.get('h1').text()).toBe('Read reports')
    expect(button(view, 'Refresh policies')).toBeUndefined()
    await button(view, 'Back to Policies').trigger('click')
    expect(view.emitted('select')).toEqual([['']])
  })
})

describe('saved policy detail', () => {
  it('explains revocation, shows accepted callers and retains function links and history', async () => {
    const { api, snapshot } = fixture({ revoked: true })
    snapshot.attachments = [{ owner_id: FN_A, version: '1', enabled: false }]
    snapshot.history = [{ sequence: '1', operation: 'revoke', changed_at: '2026-12-01T00:00:00Z' }]
    snapshot.version = { policy: { ...empty, inbound: [{ caller_id: FN_B, triggers: ['f2f'] }] } }
    const view = mountView(IAMPolicyDetail, { policyId: 'policy-a', api, functions })
    await flushPromises()
    expect(view.text()).toContain('This policy no longer grants access')
    expect(view.text()).toContain('Former permissions')
    expect(view.text()).toContain('sender may start this function')
    expect(view.text()).toContain('Policy permanently revoked')
    expect(view.get('a').attributes('href')).toBe(`/functions/${FN_A}/permissions`)
    expect(button(view, 'Attach to functions')).toBeUndefined()
    expect(button(view, 'Delete policy…')).toBeUndefined()
    expect(view.text()).toContain('Disabled attachments count too.')
  })

  it('offers Retry when the initial detail read fails', async () => {
    const { api } = fixture()
    api.get.mockRejectedValueOnce(new Error('Could not load policy'))
    const view = mountView(IAMPolicyDetail, { policyId: 'policy-a', api, functions })
    await flushPromises()
    expect(view.get('[role=alert]').text()).toBe('Could not load policy')
    await button(view, 'Retry').trigger('click')
    await flushPromises()
    expect(view.get('h1').text()).toBe('Read reports')
  })

  it('previews the chosen older pin for new attachments and clears the selection on success', async () => {
    const { api, snapshot } = fixture()
    snapshot.attachments = [{ owner_id: FN_A, version: '1', enabled: true }]
    const view = mountView(IAMPolicyDetail, { policyId: 'policy-a', api, functions })
    await flushPromises()
    await button(view, 'Attach to functions').trigger('click')
    expect(view.text()).toContain('Using the latest version (v2)')
    expect(view.findAll('input[type=checkbox]').map((item) => item.element.value)).toEqual([FN_B])
    expect(button(view, 'Review changes').attributes('disabled')).toBeDefined()
    await view.get('input[type=checkbox]').setValue(true)
    await button(view, 'Choose another version').trigger('click')
    await view.get('input:not([type=checkbox])').setValue('3')
    await button(view, 'Review changes').trigger('click')
    expect(api.mutate).not.toHaveBeenCalled()
    expect(view.text()).toContain('Choose an existing policy version')
    await view.get('input:not([type=checkbox])').setValue('1')
    await button(view, 'Review changes').trigger('click')
    await flushPromises()
    expect(api.mutate).toHaveBeenCalledTimes(1)
    expect(api.mutate.mock.calls[0][2]).toMatchObject({ operation: 'attach', version: '1', owners: [{ function_id: FN_B }] })
    await button(view, 'Attach selected functions').trigger('click')
    await flushPromises()
    expect(api.mutate.mock.calls[1][2]).toMatchObject({ version: '1', owners: [{ function_id: FN_B }] })
    expect(view.text()).toContain('Attached to sender')
    expect(view.find('input[type=checkbox]').exists()).toBe(false)
  })

  it('keeps selected rollout functions after conflict and requires a new preview', async () => {
    const { api, snapshot } = fixture()
    snapshot.attachments = [{ owner_id: FN_A, version: '1', enabled: true }]
    const view = mountView(IAMPolicyDetail, { policyId: 'policy-a', api, functions })
    await flushPromises()
    await button(view, 'Update attached functions').trigger('click')
    expect(view.findAll('input[type=checkbox]').map((item) => item.element.value)).toEqual([FN_A])
    await view.get('input[type=checkbox]').setValue(true)
    await button(view, 'Review changes').trigger('click')
    await flushPromises()
    expect(view.text()).toContain('v1 → v2')
    api.mutate.mockRejectedValueOnce(Object.assign(new Error('stale'), { status: 409 }))
    await button(view, 'Update selected functions').trigger('click')
    await flushPromises()
    expect(view.get('input[type=checkbox]').element.checked).toBe(true)
    expect(view.get('[role=alert]').text()).toContain('Review the latest state')
    expect(button(view, 'Update selected functions')).toBeUndefined()
    expect(button(view, 'Review changes').attributes('disabled')).toBeUndefined()
    await button(view, 'Review changes').trigger('click')
    await flushPromises()
    expect(button(view, 'Update selected functions')).toBeDefined()
  })

  it('refetches the list and open detail when the live event changes', async () => {
    const { api, snapshot } = fixture()
    const view = mountView(IAMPolicies, { api, functions })
    await flushPromises()
    expect(button(view, 'Refresh policies')).toBeUndefined()
    await view.setProps({ policyChange: 1 })
    await flushPromises()
    expect(api.list).toHaveBeenCalledTimes(2)
    await view.setProps({ policyId: 'policy-a' })
    await flushPromises()
    expect(button(view, 'Refresh policy')).toBeUndefined()
    await button(view, 'Edit permissions').trigger('click')
    await button(view, 'Review and save').trigger('click')
    api.get.mockResolvedValue({ ...snapshot, policy: { ...snapshot.policy, latest_version: '3', definition_revision: '3' } })
    await view.setProps({ policyChange: 2 })
    await flushPromises()
    expect(view.text()).toContain('Latest version: v3')
    expect(view.text()).toContain('This draft is kept for reference')
    expect(button(view, 'Save policy').attributes('disabled')).toBeDefined()
    expect(button(view, 'Cancel').attributes('disabled')).toBeUndefined()
  })
})
