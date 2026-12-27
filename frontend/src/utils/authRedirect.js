// Shared by the login screen for local sign-in and for carrying the original
// local target through the OIDC start endpoint.
export function sanitizeLocalRedirect(raw) {
  if (typeof raw !== 'string') return '/'
  if (!raw || raw.length > 1024) return '/'
  if (!raw.startsWith('/') || raw.startsWith('//')) return '/'
  // Backslashes and control characters are treated as URL separators by some
  // browsers, so a local-looking path can otherwise become an external URL.
  for (let i = 0; i < raw.length; i++) {
    const code = raw.charCodeAt(i)
    if (code === 0x5c || code < 0x20 || code === 0x7f) return '/'
  }
  return raw
}

export function isFullPageRedirect(target) {
  return (
    target === '/oauth' ||
    target.startsWith('/oauth/') ||
    target.startsWith('/oauth?') ||
    target.startsWith('/oauth#') ||
    target === '/web' ||
    target.startsWith('/web/') ||
    target.startsWith('/web?') ||
    target.startsWith('/web#')
  )
}

export function navigateAfterLogin(router, rawTarget, location = window.location) {
  const target = sanitizeLocalRedirect(rawTarget)
  if (isFullPageRedirect(target)) {
    location.assign(target)
    return
  }
  router.push(target)
}

export function oidcLoginUrl(rawRedirect) {
  const redirect = sanitizeLocalRedirect(rawRedirect)
  return `/api/v1/auth/oidc/login?redirect=${encodeURIComponent(redirect)}`
}

const OIDC_ERROR_MESSAGES = {
  https_required: 'Open this instance over HTTPS to use single sign-on.',
  not_configured: 'Single sign-on is not configured on this instance.',
  denied: 'Sign-in was cancelled or denied by your identity provider.',
  provider_error: 'Your identity provider returned an error while signing you in.',
  state_invalid: 'The sign-in request expired or was already used. Try again.',
  exchange_failed: 'Could not complete the sign-in exchange with your identity provider.',
  token_invalid: 'Your identity provider returned an invalid sign-in response.',
  not_allowed: 'Your account is not allowed to sign in to this instance.',
  unavailable: 'Your identity provider is unavailable right now. Try again later.',
  failed: 'Single sign-on failed. Try again.',
}

export function oidcErrorMessage(code) {
  if (typeof code !== 'string' || !code) return ''
  return OIDC_ERROR_MESSAGES[code] || 'Single sign-on failed. Try again.'
}
