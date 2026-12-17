<template>
  <div class="min-h-dvh flex items-center justify-center bg-background p-4">
    <div class="w-full max-w-md">
      <!-- Logo & Branding -->
      <div class="text-center mb-8">
        <div class="flex items-center justify-center gap-3 mb-4">
          <OrvaLogo class="w-12 h-12" />
          <h1 class="text-3xl font-bold tracking-tight text-foreground">
            Orva
          </h1>
        </div>
        <p class="text-foreground-muted text-sm">
          Sign in to this instance
        </p>
      </div>
      <!-- Login Card -->
      <div class="bg-surface border border-border rounded-lg shadow-lg p-8">
        <h2 class="text-xl font-semibold text-foreground mb-6">
          Sign in
        </h2>
        <div
          v-if="expired"
          class="mb-5 bg-warning-tint border border-warning-ring rounded-md px-4 py-3 flex items-start gap-2"
          role="alert"
        >
          <AlertCircle class="w-5 h-5 text-warning-fg shrink-0 mt-0.5" />
          <p class="text-sm text-warning-fg">
            Your session expired. Sign in again to continue.
          </p>
        </div>
        <div
          v-if="oidcError"
          class="mb-5 bg-danger-tint border border-danger-ring rounded-md px-4 py-3 flex items-start gap-2"
          role="alert"
        >
          <AlertCircle class="w-5 h-5 text-danger-fg shrink-0 mt-0.5" />
          <p class="text-sm text-danger-fg">
            {{ oidcError }}
          </p>
        </div>
        <div
          v-if="auth.oidcEnabled"
          class="mb-5 space-y-4"
        >
          <a
            :href="ssoHref"
            class="inline-flex w-full items-center justify-center gap-2 whitespace-nowrap rounded-md font-medium transition-colors duration-150 h-10 px-4 text-sm touch-expand-md bg-secondary text-secondary-foreground hover:bg-secondary/80 border border-border shadow-sm focus:outline-none focus-visible:ring-2 focus-visible:ring-offset-2 focus-visible:ring-offset-background focus-visible:ring-focus-ring"
            data-testid="oidc-login-link"
          >
            <ShieldCheck class="w-4 h-4" />
            Continue with {{ oidcLabel }}
          </a>
          <div class="flex items-center gap-3 text-xs text-foreground-muted">
            <span class="h-px flex-1 bg-border" />
            <span>or sign in with password</span>
            <span class="h-px flex-1 bg-border" />
          </div>
        </div>
        <!-- The focus ring is white, not primary: it marks where the cursor is
             rather than accenting the field, and violet-on-card measures 2.06:1,
             under the 3:1 WCAG 1.4.11 floor for a focus indicator that has
             replaced the native outline. Onboarding's inputs already do this. -->
        <form
          class="space-y-5"
          @submit.prevent="handleLogin"
        >
          <div>
            <label
              for="login-username"
              class="text-xs font-medium text-foreground-muted uppercase tracking-wide block mb-2"
            >
              Username
            </label>
            <input
              id="login-username"
              v-model="form.username"
              type="text"
              required
              autocomplete="username"
              class="w-full bg-background border border-border rounded-md px-4 py-2.5 text-sm text-foreground placeholder-foreground-muted focus:outline-none focus:ring-1 focus:ring-focus-ring focus:border-focus-ring transition-colors"
              placeholder="Enter your username"
              :disabled="loading"
            >
          </div>
          <div>
            <label
              for="login-password"
              class="text-xs font-medium text-foreground-muted uppercase tracking-wide block mb-2"
            >
              Password
            </label>
            <input
              id="login-password"
              v-model="form.password"
              type="password"
              required
              autocomplete="current-password"
              class="w-full bg-background border border-border rounded-md px-4 py-2.5 text-sm text-foreground placeholder-foreground-muted focus:outline-none focus:ring-1 focus:ring-focus-ring focus:border-focus-ring transition-colors"
              placeholder="Enter your password"
              :disabled="loading"
            >
          </div>
          <div
            v-if="error"
            class="bg-danger-tint border border-danger-ring rounded-md px-4 py-3 flex items-start gap-2"
            role="alert"
          >
            <AlertCircle class="w-5 h-5 text-danger-fg shrink-0 mt-0.5" />
            <p class="text-sm text-danger-fg">
              {{ error }}
            </p>
          </div>
          <Button
            type="submit"
            class="w-full"
            :loading="loading"
            :disabled="!form.username || !form.password || loading"
          >
            <LogIn class="w-4 h-4" />
            Sign in
          </Button>
        </form>
      </div>
    </div>
  </div>
</template>
<script setup>
import { computed, ref, onMounted } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { LogIn, AlertCircle, ShieldCheck } from '@lucide/vue'
import Button from '@/components/common/Button.vue'
import OrvaLogo from '@/components/OrvaLogo.vue'
import { useAuthStore } from '@/stores/auth'
import {
  navigateAfterLogin,
  oidcErrorMessage,
  oidcLoginUrl,
} from '@/utils/authRedirect'
const route = useRoute()
const router = useRouter()
const auth = useAuthStore()
const form = ref({
  username: '',
  password: ''
})
const error = ref('')
const loading = ref(false)
const expired = computed(() => route.query.reason === 'expired')
const oidcError = computed(() => oidcErrorMessage(route.query.oidc_error))
const oidcLabel = computed(() => (auth.oidcDisplayName || '').trim() || 'Single sign-on')
const ssoHref = computed(() => oidcLoginUrl(route.query.redirect))
// Check if onboarding is needed and refresh SSO availability on mount.
onMounted(async () => {
  const hasUser = await auth.fetchAuthStatus({ force: true })
  if (hasUser === false) {
    router.replace('/onboarding')
  }
})
const handleLogin = async () => {
  error.value = ''
  loading.value = true
  const result = await auth.login(form.value.username, form.value.password)
  loading.value = false
  if (result.success) {
    navigateAfterLogin(router, route.query.redirect)
  } else if (result.code === 'ONBOARDING_REQUIRED') {
    router.push('/onboarding')
  } else {
    error.value = result.error
  }
}
</script>
