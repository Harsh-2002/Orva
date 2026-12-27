import test from 'node:test'
import assert from 'node:assert/strict'
import {
  isFullPageRedirect,
  navigateAfterLogin,
  oidcErrorMessage,
  oidcLoginUrl,
  sanitizeLocalRedirect,
} from '../src/utils/authRedirect.js'

test('accepts local targets and preserves their query and hash', () => {
  for (const target of [
    '/',
    '/settings',
    '/oauth/authorize?client_id=orva&state=abc',
    '/web/settings',
    '/functions/demo?mode=edit#logs',
  ]) {
    assert.equal(sanitizeLocalRedirect(target), target)
  }
})

test('rejects external, scheme-relative, backslash and control-character targets', () => {
  for (const target of [
    undefined,
    null,
    '',
    'https://evil.example/settings',
    'http://evil.example',
    '//evil.example',
    '///evil.example',
    'javascript:alert(1)',
    '/\\evil.example',
    '/settings\\..',
    '/settings\nX-Injected: 1',
    '/settings\r\n',
    '/settings\u0000',
    '/settings\u007f',
    'settings',
    '/' + 'a'.repeat(1024),
  ]) {
    assert.equal(sanitizeLocalRedirect(target), '/', `target should be rejected: ${String(target)}`)
  }
})

test('full-page targets cover MCP OAuth and /web paths but not lookalikes', () => {
  for (const target of ['/oauth/authorize?client_id=x', '/oauth', '/web/settings', '/web', '/web?x=1']) {
    assert.equal(isFullPageRedirect(target), true, target)
  }
  for (const target of ['/', '/settings', '/webhooks', '/oauthish', '/oauth2/authorize']) {
    assert.equal(isFullPageRedirect(target), false, target)
  }
})

test('navigateAfterLogin uses full-page navigation for oauth and web targets', () => {
  const pushed = []
  const assigned = []
  const router = { push: (target) => pushed.push(target) }
  const location = { assign: (target) => assigned.push(target) }
  navigateAfterLogin(router, '/oauth/authorize?client_id=x&state=y', location)
  navigateAfterLogin(router, '/web/settings', location)
  assert.deepEqual(assigned, ['/oauth/authorize?client_id=x&state=y', '/web/settings'])
  assert.deepEqual(pushed, [])
})

test('navigateAfterLogin uses the SPA router for local routes and sanitizes malicious targets', () => {
  const pushed = []
  const assigned = []
  const router = { push: (target) => pushed.push(target) }
  const location = { assign: (target) => assigned.push(target) }
  navigateAfterLogin(router, '/settings', location)
  navigateAfterLogin(router, '/', location)
  navigateAfterLogin(router, undefined, location)
  for (const target of ['//evil.example', 'https://evil.example', '/\\evil.example', '/x\ny']) {
    navigateAfterLogin(router, target, location)
  }
  assert.deepEqual(pushed, ['/settings', '/', '/', '/', '/', '/', '/'])
  assert.deepEqual(assigned, [])
})

test('oidcLoginUrl encodes the sanitized local target', () => {
  assert.equal(oidcLoginUrl('/settings'), '/api/v1/auth/oidc/login?redirect=%2Fsettings')
  assert.equal(
    oidcLoginUrl('/oauth/authorize?client_id=orva&state=abc'),
    '/api/v1/auth/oidc/login?redirect=%2Foauth%2Fauthorize%3Fclient_id%3Dorva%26state%3Dabc',
  )
  assert.equal(oidcLoginUrl('//evil.example'), '/api/v1/auth/oidc/login?redirect=%2F')
  assert.equal(oidcLoginUrl(undefined), '/api/v1/auth/oidc/login?redirect=%2F')
})

test('every fixed OIDC error code maps to a friendly message', () => {
  const codes = [
    'https_required',
    'not_configured',
    'denied',
    'provider_error',
    'state_invalid',
    'exchange_failed',
    'token_invalid',
    'not_allowed',
    'unavailable',
    'failed',
  ]
  for (const code of codes) {
    const message = oidcErrorMessage(code)
    assert.ok(message.length > 0, code)
    assert.notEqual(message, code)
  }
  assert.equal(oidcErrorMessage('unknown_code'), 'Single sign-on failed. Try again.')
  assert.equal(oidcErrorMessage(''), '')
})
