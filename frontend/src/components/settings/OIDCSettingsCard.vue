<template>
  <section
    class="space-y-4 border-b border-border pb-8"
    aria-labelledby="oidc-settings-title"
  >
    <div>
      <h2
        id="oidc-settings-title"
        class="text-sm font-semibold text-foreground-strong tracking-tight flex items-center gap-2"
      >
        <ShieldCheck class="w-4 h-4 text-foreground-muted" />
        Single sign-on (OIDC)
      </h2>
      <p class="text-xs text-foreground-muted mt-1 measure">
        External provider sign-in for administrators. Local password sign-in stays available.
      </p>
    </div>
    <div
      v-if="loading"
      class="text-xs text-foreground-muted italic"
    >
      Loading single sign-on settings…
    </div>
    <template v-else-if="loadError">
      <div
        class="rounded-md border border-danger-ring bg-danger-tint p-3 text-xs text-danger-fg"
        role="alert"
      >
        <div class="font-semibold mb-1">
          Failed to load single sign-on settings
        </div>
        <div class="font-mono break-all">
          {{ loadError }}
        </div>
      </div>
      <Button
        variant="secondary"
        @click="loadSettings"
      >
        Retry
      </Button>
    </template>
    <form
      v-else
      class="space-y-4"
      novalidate
      @submit.prevent="saveSettings"
    >
      <div class="flex items-start gap-3">
        <input
          id="oidc-enabled"
          v-model="draft.enabled"
          type="checkbox"
          class="mt-0.5 h-4 w-4 shrink-0 accent-primary focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-focus-ring"
          :disabled="saving"
        >
        <div class="min-w-0">
          <label
            for="oidc-enabled"
            class="text-sm font-medium text-foreground cursor-pointer"
          >
            Enable single sign-on
          </label>
          <p class="text-xs text-foreground-muted mt-0.5 measure leading-snug">
            Requires an existing local password administrator.
          </p>
        </div>
      </div>
      <div class="grid grid-cols-1 sm:grid-cols-2 gap-4">
        <Input
          id="oidc-display-name"
          v-model="draft.display_name"
          label="Display name"
          placeholder="Single sign-on"
          hint="Shown on the login page."
          :disabled="saving"
        />
        <Input
          id="oidc-client-id"
          v-model="draft.client_id"
          label="Client ID"
          placeholder="orva"
          :disabled="saving"
        />
      </div>
      <Input
        id="oidc-issuer"
        v-model="draft.issuer"
        label="Issuer URL"
        type="url"
        placeholder="https://auth.example.com"
        hint="Exact issuer URL; discovered endpoints must match it."
        :disabled="saving"
      />
      <Input
        id="oidc-client-secret"
        v-model="clientSecret"
        label="Client secret"
        type="password"
        :placeholder="hasClientSecret ? 'Leave blank to keep the stored secret' : 'Enter client secret'"
        :hint="hasClientSecret ? 'A client secret is stored. Leave blank to keep it.' : 'No client secret is stored yet.'"
        :disabled="saving"
      />
      <Input
        id="oidc-scopes"
        v-model="draft.scopes"
        label="Scopes"
        placeholder="openid, profile, email, groups"
        hint="Comma or space separated. Include openid and groups."
        :disabled="saving"
      />
      <Input
        id="oidc-allowed-groups"
        v-model="draft.allowed_groups"
        label="Allowed groups"
        placeholder="infrastructure-admins, operators"
        hint="Comma separated. Every session is full admin, so the ID token groups claim must match one of these groups."
        :required="draft.enabled"
        :error="groupsError"
        :disabled="saving"
      />
      <div class="flex flex-col gap-1.5 w-full">
        <label
          for="oidc-callback-url"
          class="text-xs font-medium text-foreground-muted uppercase tracking-wide"
        >
          Callback URL
        </label>
        <div class="flex flex-col sm:flex-row gap-2">
          <input
            id="oidc-callback-url"
            :value="callbackUrl"
            type="text"
            readonly
            class="w-full h-10 min-w-0 bg-background border border-border rounded-md px-3 font-mono text-base sm:text-sm text-foreground-muted focus:outline-none focus:ring-1 focus:ring-focus-ring focus:border-focus-ring"
          >
          <Button
            type="button"
            variant="secondary"
            class="sm:shrink-0"
            :disabled="!callbackUrl"
            @click="copyCallback"
          >
            <Copy class="w-4 h-4" />
            {{ callbackCopied ? 'Copied' : 'Copy' }}
          </Button>
        </div>
        <p class="text-xs text-foreground-muted measure leading-snug">
          Copy this URL from the public origin you use to reach Orva. It must match the redirect URI registered with your identity provider.
        </p>
      </div>
      <div
        v-if="saveError"
        class="rounded-md border border-danger-ring bg-danger-tint p-3 text-xs text-danger-fg"
        role="alert"
      >
        {{ saveError }}
      </div>
      <div
        v-if="saveSuccess"
        class="rounded-md border border-success-ring bg-success-tint p-3 text-xs text-success-fg"
        role="status"
      >
        {{ saveSuccess }}
      </div>
      <div class="flex flex-col gap-2 sm:flex-row sm:items-center">
        <Button
          type="submit"
          variant="primary"
          :loading="saving"
          :disabled="testing"
        >
          Save
        </Button>
        <Button
          type="button"
          variant="secondary"
          :loading="testing"
          :disabled="saving"
          @click="runDiscovery"
        >
          Test discovery
        </Button>
        <Button
          type="button"
          variant="ghost"
          :disabled="saving || testing"
          @click="loadSettings()"
        >
          Reload
        </Button>
      </div>
      <div
        v-if="testError"
        class="rounded-md border border-danger-ring bg-danger-tint p-3 text-xs text-danger-fg"
        role="alert"
      >
        {{ testError }}
      </div>
      <div
        v-if="testSuccess"
        class="rounded-md border border-success-ring bg-success-tint p-3 text-xs text-success-fg space-y-2"
        role="status"
      >
        <div class="font-semibold">
          Discovery succeeded.
        </div>
        <dl
          v-if="discovery"
          class="grid grid-cols-[max-content_minmax(0,1fr)] gap-x-3 gap-y-1 [&>dd]:break-all"
        >
          <dt class="text-foreground-muted">
            Issuer
          </dt>
          <dd class="font-mono">
            {{ discovery.issuer }}
          </dd>
          <template v-if="discovery.authorization_endpoint">
            <dt class="text-foreground-muted">
              Authorization
            </dt>
            <dd class="font-mono">
              {{ discovery.authorization_endpoint }}
            </dd>
          </template>
          <template v-if="discovery.token_endpoint">
            <dt class="text-foreground-muted">
              Token
            </dt>
            <dd class="font-mono">
              {{ discovery.token_endpoint }}
            </dd>
          </template>
          <template v-if="discovery.jwks_uri">
            <dt class="text-foreground-muted">
              JWKS
            </dt>
            <dd class="font-mono">
              {{ discovery.jwks_uri }}
            </dd>
          </template>
          <template v-if="discovery.end_session_endpoint">
            <dt class="text-foreground-muted">
              End session
            </dt>
            <dd class="font-mono">
              {{ discovery.end_session_endpoint }}
            </dd>
          </template>
        </dl>
      </div>
    </form>
  </section>
</template>
<script setup>
import { computed, onActivated, onBeforeUnmount, onMounted, reactive, ref } from 'vue'
import { Copy, ShieldCheck } from '@lucide/vue'
import Button from '@/components/common/Button.vue'
import Input from '@/components/common/Input.vue'
import { copyText } from '@/utils/clipboard'
import { getOIDCSettings, setOIDCSettings, testOIDCDiscovery } from '@/api/endpoints'

const loading = ref(true)
const loadError = ref('')
const saving = ref(false)
const saveError = ref('')
const saveSuccess = ref('')
const testing = ref(false)
const testError = ref('')
const testSuccess = ref('')
const discovery = ref(null)
const groupsError = ref('')
const revision = ref(0)
const hasClientSecret = ref(false)
const callbackUrl = ref('')
const callbackCopied = ref(false)
const clientSecret = ref('')
const draft = reactive({
  enabled: false,
  display_name: '',
  issuer: '',
  client_id: '',
  scopes: '',
  allowed_groups: '',
})
const baseline = ref('')
let copyTimer = null
let mounted = false
let activating = false

function parseScopes(value) {
  const out = []
  const seen = new Set()
  for (const token of String(value || '').split(/[\s,]+/)) {
    const trimmed = token.trim()
    if (trimmed && !seen.has(trimmed)) {
      seen.add(trimmed)
      out.push(trimmed)
    }
  }
  return out
}

function parseGroups(value) {
  const out = []
  const seen = new Set()
  for (const part of String(value || '').split(',')) {
    const trimmed = part.trim()
    if (trimmed && !seen.has(trimmed)) {
      seen.add(trimmed)
      out.push(trimmed)
    }
  }
  return out
}

function errorMessage(err, fallback) {
  return err?.response?.data?.error?.message || err?.message || fallback
}

function formSignature() {
  return JSON.stringify({
    enabled: draft.enabled,
    display_name: draft.display_name,
    issuer: draft.issuer,
    client_id: draft.client_id,
    scopes: draft.scopes,
    allowed_groups: draft.allowed_groups,
    has_client_secret: hasClientSecret.value,
    revision: revision.value,
    secret_pending: clientSecret.value !== '',
  })
}

const isDirty = computed(() => formSignature() !== baseline.value)

function markClean() {
  baseline.value = formSignature()
}

function applySettings(data) {
  if (!data || typeof data !== 'object') return
  draft.enabled = !!data.enabled
  draft.display_name = typeof data.display_name === 'string' ? data.display_name : ''
  draft.issuer = typeof data.issuer === 'string' ? data.issuer : ''
  draft.client_id = typeof data.client_id === 'string' ? data.client_id : ''
  draft.scopes = Array.isArray(data.scopes) ? data.scopes.join(', ') : ''
  draft.allowed_groups = Array.isArray(data.allowed_groups) ? data.allowed_groups.join(', ') : ''
  if (typeof data.has_client_secret === 'boolean') hasClientSecret.value = data.has_client_secret
  if (typeof data.callback_url === 'string') callbackUrl.value = data.callback_url
  if (data.revision !== undefined && data.revision !== null) revision.value = Number(data.revision) || 0
}

async function loadSettings({ silent = false } = {}) {
  if (!silent) loading.value = true
  loadError.value = ''
  if (!silent) {
    saveError.value = ''
    saveSuccess.value = ''
    testError.value = ''
    testSuccess.value = ''
    discovery.value = null
    groupsError.value = ''
  }
  try {
    const res = await getOIDCSettings()
    applySettings(res.data || {})
    clientSecret.value = ''
    markClean()
    if (silent) {
      saveError.value = ''
      saveSuccess.value = ''
      testError.value = ''
      testSuccess.value = ''
      discovery.value = null
      groupsError.value = ''
    }
  } catch (err) {
    if (!silent) loadError.value = errorMessage(err, 'Could not load single sign-on settings.')
  } finally {
    loading.value = false
  }
}

async function saveSettings() {
  saveError.value = ''
  saveSuccess.value = ''
  groupsError.value = ''
  const scopes = parseScopes(draft.scopes)
  const allowedGroups = parseGroups(draft.allowed_groups)
  if (!hasClientSecret.value && !clientSecret.value.trim()) {
    saveError.value = 'A client secret is required before saving OIDC settings.'
    return
  }
  if (draft.enabled && allowedGroups.length === 0) {
    groupsError.value = 'Add at least one allowed group.'
    saveError.value = 'Add at least one allowed group before enabling single sign-on.'
    return
  }
  const payload = {
    enabled: draft.enabled,
    display_name: draft.display_name.trim(),
    issuer: draft.issuer.trim(),
    client_id: draft.client_id.trim(),
    scopes,
    allowed_groups: allowedGroups,
    expected_revision: revision.value,
  }
  if (clientSecret.value) payload.client_secret = clientSecret.value
  saving.value = true
  try {
    const res = await setOIDCSettings(payload)
    applySettings(res.data || {})
    clientSecret.value = ''
    markClean()
    callbackCopied.value = false
    saveSuccess.value = 'Single sign-on settings saved.'
  } catch (err) {
    if (err?.response?.status === 409) {
      saveError.value = errorMessage(err, 'Single sign-on settings changed. Reload and try again.')
    } else {
      saveError.value = errorMessage(err, 'Could not save single sign-on settings.')
    }
  } finally {
    saving.value = false
  }
}

async function runDiscovery() {
  testError.value = ''
  testSuccess.value = ''
  discovery.value = null
  testing.value = true
  try {
    const res = await testOIDCDiscovery(draft.issuer)
    discovery.value = res.data || {}
    testSuccess.value = 'Discovery succeeded.'
  } catch (err) {
    testError.value = errorMessage(err, 'Discovery failed.')
  } finally {
    testing.value = false
  }
}

async function copyCallback() {
  if (!callbackUrl.value) return
  if (await copyText(callbackUrl.value)) {
    callbackCopied.value = true
    clearTimeout(copyTimer)
    copyTimer = setTimeout(() => { callbackCopied.value = false }, 1500)
  }
}

onMounted(async () => {
  await loadSettings()
  mounted = true
})
onActivated(() => {
  // Settings is keep-alive cached: refresh server state on return unless the
  // user has an unsaved draft, and avoid a duplicate fetch on initial mount.
  if (!mounted || activating || isDirty.value) return
  activating = true
  loadSettings({ silent: true }).finally(() => { activating = false })
})
onBeforeUnmount(() => clearTimeout(copyTimer))
</script>
