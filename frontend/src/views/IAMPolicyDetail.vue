<template>
  <section
    class="space-y-6"
    aria-label="Policy details"
  >
    <Button
      variant="ghost"
      @click="$emit('back')"
    >
      Back to Policies
    </Button>
    <template v-if="state.data.value">
      <header class="flex flex-wrap items-start justify-between gap-4">
        <div class="min-w-0 space-y-2">
          <h1
            ref="heading"
            tabindex="-1"
            class="wrap-anywhere text-xl font-semibold tracking-tight text-foreground-strong"
          >
            {{ state.data.value.policy.name }}
          </h1>
          <p class="text-sm text-foreground-muted">
            {{ state.fresh.value ? 'Latest version' : 'Last known version' }}: v{{ state.data.value.policy.latest_version }}
          </p>
          <p
            v-if="!state.data.value.can_manage"
            class="text-sm text-foreground-muted"
          >
            Read only. An administrator must change permissions.
          </p>
        </div>
      </header>
      <div
        v-if="state.data.value.policy.revoked"
        class="space-y-1 rounded-lg border border-border p-4"
      >
        <p class="font-semibold text-foreground-strong">
          Permanently revoked
        </p>
        <p class="text-sm text-foreground-muted">
          This policy no longer grants access. Functions may still have access through other policies or their own permissions.
        </p>
      </div>
      <p
        v-if="!state.fresh.value"
        role="status"
        class="text-sm text-warning-fg"
      >
        {{ state.loading.value || state.busy.value ? 'Checking the latest policy state…' : 'Showing last known policy details. Changes are unavailable until the policy loads.' }}
      </p>
      <p
        v-if="state.error.value"
        role="alert"
        class="text-sm text-danger-fg"
      >
        {{ state.error.value }}
      </p>
      <Button
        v-if="state.error.value && !state.fresh.value && !state.loading.value && !state.busy.value"
        variant="secondary"
        @click="state.refresh()"
      >
        Retry
      </Button>
      <p
        v-if="editing && staleDraft"
        role="status"
        class="text-sm text-warning-fg"
      >
        A newer version was saved. This draft is kept for reference. Cancel and reopen the editor to start from the latest version.
      </p>
      <ManagedPolicyDraft
        v-if="editing && canEdit"
        :initial="state.data.value.version.policy"
        :targets="targets"
        existing
        :disabled="!!changeReason"
        :save-disabled="staleDraft"
        @save="update"
        @cancel="editing = false"
      />
      <template v-else>
        <section
          class="space-y-3"
          aria-labelledby="policy-rules"
        >
          <div class="flex flex-wrap items-center justify-between gap-3">
            <h2
              id="policy-rules"
              class="text-base font-semibold text-foreground-strong"
            >
              {{ state.data.value.policy.revoked ? 'Former permissions' : 'Permissions' }}
            </h2>
            <Button
              v-if="canEdit"
              variant="secondary"
              :disabled="!!changeReason || !!mode || !!reviewed"
              @click="startEdit"
            >
              Edit permissions
            </Button>
          </div>
          <p class="text-sm text-foreground-muted">
            {{ state.data.value.policy.revoked ? 'These rules are retained for reference.' : 'These are the rules in the latest version. Each attached function keeps its own version until you update it.' }}
          </p>
          <h3 class="text-sm font-semibold">
            What the function can do
          </h3>
          <StatementList
            :statements="state.data.value.version.policy.allow"
            :targets="targets"
          />
          <h3 class="text-sm font-semibold">
            Which functions may call it
          </h3>
          <InboundCallers
            :callers="state.data.value.version.policy.inbound || []"
            :targets="targets"
          />
        </section>
        <section
          class="space-y-3 border-t border-border pt-5"
          aria-labelledby="policy-functions"
        >
          <div class="flex flex-wrap items-center justify-between gap-3">
            <h2
              id="policy-functions"
              class="text-base font-semibold text-foreground-strong"
            >
              Functions
            </h2>
            <div
              v-if="canEdit && !mode && !reviewed"
              class="flex flex-wrap gap-3"
            >
              <Button
                v-if="attachable.length"
                :variant="hasOlderPins ? 'secondary' : 'primary'"
                :disabled="!!changeReason"
                @click="start('attach')"
              >
                Attach to functions
              </Button>
              <Button
                v-if="attachedFunctions.length"
                :variant="hasOlderPins || !attachable.length ? 'primary' : 'secondary'"
                :disabled="!!changeReason"
                @click="start('rollout')"
              >
                Update attached functions
              </Button>
            </div>
          </div>
          <p
            v-if="!state.data.value.attachments.length"
            class="text-sm text-foreground-muted"
          >
            Not attached to a function.
          </p>
          <ul
            v-else
            class="divide-y divide-border rounded-lg border border-border text-sm"
          >
            <li
              v-for="owner in state.data.value.attachments"
              :key="owner.owner_id"
              class="flex flex-wrap items-center justify-between gap-2 px-3 py-2"
            >
              <RouterLink
                :to="`/functions/${owner.owner_id}/permissions`"
                class="min-w-0 wrap-anywhere text-link underline-offset-4 hover:underline"
              >
                {{ label(owner.owner_id) }}
              </RouterLink>
              <span class="text-foreground-muted">
                v{{ owner.version }} · {{ state.data.value.policy.revoked ? 'Revoked' : owner.enabled ? 'Attached' : 'Disabled attachment' }}
              </span>
            </li>
          </ul>
          <p
            v-if="state.data.value.attachments.length && !state.data.value.policy.revoked"
            class="text-sm text-foreground-muted"
          >
            Open a function to see which permissions are in force for its current deployment.
          </p>
          <template v-if="canEdit && mode && !reviewed">
            <div class="space-y-3 rounded-lg border border-border p-4">
              <h3
                ref="selectionHeading"
                tabindex="-1"
                class="text-sm font-semibold text-foreground-strong"
              >
                {{ mode === 'rollout' ? 'Update attached functions' : 'Attach to functions' }}
              </h3>
              <fieldset
                :disabled="!!changeReason"
                :aria-label="mode === 'rollout' ? 'Update attached functions' : 'Attach to functions'"
                :aria-describedby="selected.length ? undefined : attachHintId"
                class="space-y-2"
              >
                <p class="text-sm">
                  {{ olderVersion ? 'Choose an existing version.' : `Using the latest version (v${version}).` }}
                </p>
                <Button
                  variant="ghost"
                  size="sm"
                  :disabled="!!changeReason"
                  @click="toggleOlderVersion"
                >
                  {{ olderVersion ? 'Use latest version' : 'Choose another version' }}
                </Button>
                <Input
                  v-if="olderVersion"
                  v-model="version"
                  label="Policy version"
                  :hint="`Enter a version from 1 to ${state.data.value.policy.latest_version}.`"
                  @update:model-value="versionTouched = true"
                />
                <label
                  v-for="fn in candidates"
                  :key="fn.id"
                  class="flex min-h-[44px] items-center gap-3 text-sm"
                >
                  <input
                    v-model="selected"
                    type="checkbox"
                    :value="fn.id"
                    class="h-4 w-4 shrink-0 accent-primary"
                  >
                  <span class="min-w-0 wrap-anywhere">{{ fn.name }}<template v-if="mode === 'rollout'"> · currently v{{ pins.get(fn.id).version }}</template></span>
                </label>
                <Button
                  :disabled="!selected.length || !!changeReason"
                  :title="changeReason"
                  @click="prepare('attach')"
                >
                  Review changes
                </Button>
                <p
                  v-if="!selected.length"
                  :id="attachHintId"
                  class="text-sm text-foreground-muted"
                >
                  Select at least one function.
                </p>
              </fieldset>
              <p
                v-if="selectionError"
                role="alert"
                class="text-sm text-danger-fg"
              >
                {{ selectionError }}
              </p>
              <Button
                variant="ghost"
                :disabled="state.busy.value"
                @click="resetSelection"
              >
                Cancel
              </Button>
            </div>
          </template>
        </section>
        <p
          v-if="attached.length"
          role="status"
          class="text-sm text-success-fg"
        >
          Attached to <template
            v-for="(id, index) in attached"
            :key="id"
          >
            <RouterLink
              :to="`/functions/${id}/permissions`"
              class="text-link hover:underline underline-offset-4"
            >{{ label(id) }}</RouterLink>{{ index < attached.length - 1 ? ', ' : '' }}
          </template>. Check the Permissions page for current access and any required approval.
        </p>
        <details
          v-if="state.data.value.can_manage"
          v-show="!mode && !reviewed"
          class="group border-t border-border pt-4"
        >
          <summary
            ref="actionsSummary"
            class="touch-expand-row flex min-h-8 cursor-pointer list-none items-center gap-2 rounded-md text-sm font-semibold text-foreground-strong focus-visible:outline-2 focus-visible:outline-focus-ring [&::-webkit-details-marker]:hidden"
          >
            <ChevronRight
              aria-hidden="true"
              class="h-3.5 w-3.5 shrink-0 text-foreground-muted group-open:rotate-90"
            />
            Policy actions
          </summary>
          <div
            v-if="!state.data.value.policy.revoked || !state.data.value.attachments.length"
            class="mt-3 flex flex-wrap gap-3"
          >
            <Button
              v-if="!state.data.value.policy.revoked"
              variant="secondary"
              :disabled="!!changeReason"
              :title="changeReason"
              @click="prepare('revoke')"
            >
              Revoke policy…
            </Button>
            <Button
              v-if="!state.data.value.attachments.length"
              variant="secondary"
              :disabled="!!changeReason"
              :title="changeReason"
              @click="reviewDelete"
            >
              Delete policy…
            </Button>
          </div>
          <p
            v-if="state.data.value.attachments.length"
            class="mt-3 text-sm text-foreground-muted"
          >
            Detach this policy from every function before deleting it. Disabled attachments count too.
          </p>
        </details>
        <section
          v-if="reviewed && state.data.value.can_manage"
          class="space-y-4 rounded-lg border border-border p-4"
          aria-label="Review policy change"
        >
          <h2
            ref="reviewHeading"
            tabindex="-1"
            class="text-sm font-semibold text-foreground-strong"
          >
            {{ reviewed.operation === 'attach' ? 'Preview permission changes' : reviewed.operation === 'revoke' ? 'Review permanent revocation' : 'Review deletion' }}
          </h2>
          <p class="text-sm text-foreground-muted">
            {{ reviewed.operation === 'revoke' ? 'This policy will never grant access again. Other policies and function-specific permissions remain.' : reviewed.operation === 'attach' ? 'This preview does not approve any deployment. Check each function’s Permissions page after applying.' : 'This removes the policy and its versions. It has no attached functions.' }}
          </p>
          <div
            v-for="owner in reviewed.impact?.owners || []"
            :key="owner.function_id"
            class="space-y-2"
          >
            <p class="break-all text-sm">
              {{ label(owner.function_id) }}
              <template v-if="reviewed.operation === 'attach'">
                · {{ pins.has(owner.function_id) ? `v${pins.get(owner.function_id).version} → v${reviewed.body.version}` : `attach v${reviewed.body.version}` }}
              </template>
            </p>
            <h3 class="text-xs font-semibold text-foreground-muted">
              Combined permissions after this change
            </h3>
            <p
              v-if="!permissionChanges(owner).length"
              class="text-sm text-foreground-muted"
            >
              No change to the combined permissions.
            </p>
            <ul
              v-else
              class="space-y-1 text-sm"
            >
              <li
                v-for="change in permissionChanges(owner)"
                :key="change"
              >
                {{ change }}
              </li>
            </ul>
            <StatementList
              :statements="owner.after.allow"
              :targets="targets"
            />
            <InboundCallers
              :owner-id="owner.function_id"
              :callers="owner.after.inbound"
              :targets="targets"
            />
          </div>
          <div class="flex flex-wrap gap-3">
            <Button
              variant="ghost"
              :disabled="state.busy.value"
              @click="cancelReview"
            >
              {{ reviewed.operation === 'attach' ? 'Back to selection' : 'Cancel' }}
            </Button>
            <Button
              :variant="reviewed.operation === 'attach' ? 'primary' : 'danger'"
              :loading="state.busy.value"
              :disabled="!!changeReason"
              :title="changeReason"
              @click="apply"
            >
              {{ reviewed.operation === 'attach' ? mode === 'rollout' ? 'Update selected functions' : 'Attach selected functions' : reviewed.operation === 'revoke' ? 'Revoke policy permanently' : 'Delete unattached policy' }}
            </Button>
          </div>
        </section>
        <section
          class="space-y-3 border-t border-border pt-4"
          aria-labelledby="policy-history"
        >
          <h2
            id="policy-history"
            class="text-base font-semibold text-foreground-strong"
          >
            Recent history
          </h2>
          <ul
            v-if="state.data.value.history?.length"
            class="space-y-2 text-sm"
          >
            <li
              v-for="event in state.data.value.history"
              :key="event.sequence"
              class="flex flex-col gap-1 sm:flex-row sm:items-baseline sm:justify-between sm:gap-x-4"
            >
              <span>{{ historyLabels[event.operation] || 'Policy changed' }}</span>
              <time
                :datetime="event.changed_at"
                class="text-foreground-muted"
              >{{ formatTime(event.changed_at) }}</time>
            </li>
          </ul>
          <p
            v-else
            class="text-sm text-foreground-muted"
          >
            No history was returned for this policy.
          </p>
        </section>
        <details class="group border-t border-border pt-4">
          <summary class="touch-expand-row flex min-h-8 cursor-pointer list-none items-center gap-2 rounded-md text-sm font-semibold text-foreground-strong focus-visible:outline-2 focus-visible:outline-focus-ring [&::-webkit-details-marker]:hidden">
            <ChevronRight
              aria-hidden="true"
              class="h-3.5 w-3.5 shrink-0 text-foreground-muted group-open:rotate-90"
            />
            Policy ID
          </summary>
          <div class="mt-2 flex flex-wrap items-center gap-2">
            <code class="min-w-0 wrap-anywhere text-xs">{{ policyId }}</code>
            <Button
              size="xs"
              variant="secondary"
              @click="copyPolicyId"
            >
              {{ copied ? 'Copied' : 'Copy policy ID' }}
            </Button>
          </div>
        </details>
      </template>
    </template>
    <div v-else-if="state.error.value">
      <p
        role="alert"
        class="text-sm text-danger-fg"
      >
        {{ state.error.value }}
      </p>
      <Button
        variant="secondary"
        @click="state.refresh()"
      >
        Retry
      </Button>
    </div>
    <p
      v-else
      role="status"
      class="text-sm text-foreground-muted"
    >
      Loading policy…
    </p>
  </section>
</template>

<script setup>
import { computed, nextTick, ref, useId, watch } from 'vue'
import { RouterLink } from 'vue-router'
import { ChevronRight } from '@lucide/vue'
import Button from '@/components/common/Button.vue'
import Input from '@/components/common/Input.vue'
import StatementList from '@/components/permissions/StatementList.vue'
import InboundCallers from '@/components/permissions/InboundCallers.vue'
import ManagedPolicyDraft from '@/components/permissions/ManagedPolicyDraft.vue'
import { sourceExpectation } from '@/api/managedPolicies.js'
import { useIAMResource } from '@/composables/useIAMResource.js'
import { parseCounter, statementSummary } from '@/utils/permissionsModel.js'
import { copyText } from '@/utils/clipboard'
const props = defineProps({
  policyId: { type: String, required: true },
  api: { type: Object, required: true },
  functions: { type: Array, default: () => [] },
  policyChange: { type: Number, default: 0 },
})
const emit = defineEmits(['deleted', 'changed', 'back'])
const state = useIAMResource(() => props.policyId, (id, signal) => props.api.get(id, signal))
const heading = ref()
watch(heading, (element) => element?.focus(), { flush: 'post' })
const canEdit = computed(() => state.data.value?.can_manage === true && !state.data.value.policy.revoked)
const targets = computed(() => props.functions.map(({ id, name }) => ({ id, label: name, state: 'resolved' })))
const pins = computed(() => new Map((state.data.value?.attachments || []).map((item) => [item.owner_id, item])))
const attachable = computed(() => props.functions.filter((fn) => !pins.value.has(fn.id)))
const attachedFunctions = computed(() => props.functions.filter((fn) => pins.value.has(fn.id)))
const hasOlderPins = computed(() => attachedFunctions.value.some((fn) => (
  pins.value.get(fn.id).version !== String(state.data.value.policy.latest_version)
)))
const mode = ref('')
const candidates = computed(() => mode.value === 'rollout' ? attachedFunctions.value : attachable.value)
const changeReason = computed(() => {
  if (!state.data.value?.can_manage) return 'Read only. An administrator must change this policy.'
  if (state.busy.value || state.loading.value) return 'A permissions operation is in progress. Wait for the current revision.'
  if (!state.fresh.value) return 'Current policy state is unverified.'
  return ''
})
const selected = ref([])
const version = ref('')
const versionTouched = ref(false)
const olderVersion = ref(false)
const selectionError = ref('')
// Prefill the verified latest version for convenience; once edited, the
// operator's explicit pin wins and no read ever overwrites it (no follow-latest).
watch(
  () => state.data.value?.policy.latest_version,
  (latest) => {
    if (latest != null && !versionTouched.value) version.value = String(latest)
  },
  { immediate: true }
)
const reviewed = ref(null)
watch(() => props.policyChange, () => {
  if (!state.busy.value && reviewed.value) void cancelReview()
  void state.refresh()
})
const actionsSummary = ref()
const reviewHeading = ref()
const selectionHeading = ref()
watch(reviewHeading, (element) => element?.focus(), { flush: 'post' })
watch(selectionHeading, (element) => element?.focus(), { flush: 'post' })
function reviewDelete() {
  if (changeReason.value || pins.value.size) return
  const { definition_revision, membership_revision } = state.data.value.policy
  reviewed.value = { operation: 'delete', body: { definition_revision, membership_revision, confirm: true }, impact: null }
}
async function cancelReview() {
  const operation = reviewed.value?.operation
  reviewed.value = null
  if (operation !== 'attach') {
    await nextTick()
    actionsSummary.value?.focus()
  }
}
const editing = ref(false)
const editingRevision = ref('')
const staleDraft = computed(() => editingRevision.value !== state.data.value?.policy.definition_revision)
const copied = ref(false)
async function copyPolicyId() { copied.value = await copyText(props.policyId) }
const attached = ref([])
const attachHintId = useId()
function resetSelection() {
  selected.value = []
  mode.value = ''
  selectionError.value = ''
}
function start(operation) {
  if (changeReason.value || !canEdit.value) return
  resetSelection()
  attached.value = []
  olderVersion.value = false
  versionTouched.value = false
  version.value = String(state.data.value.policy.latest_version)
  mode.value = operation
}
function toggleOlderVersion() {
  olderVersion.value = !olderVersion.value
  selectionError.value = ''
  if (!olderVersion.value) {
    versionTouched.value = false
    version.value = String(state.data.value.policy.latest_version)
  }
}
const historyLabels = {
  create: 'Policy created',
  update: 'New version created',
  attach: 'Attachment changed',
  detach: 'Policy detached',
  revoke: 'Policy permanently revoked',
}
const timeFormat = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'short' })
function formatTime(value) {
  const time = new Date(value)
  return Number.isNaN(time.getTime()) ? 'Time unavailable' : timeFormat.format(time)
}
const triggerLabels = { f2f: 'direct calls', job: 'background jobs', cron: 'schedules' }
function permissionEntries(policy) {
  const entries = new Map()
  for (const rule of policy?.allow || []) {
    for (const action of rule.actions) {
      const context = rule.context ? ` (${rule.context})` : ''
      entries.set(JSON.stringify([action, rule.context, rule.resource]), statementSummary({ ...rule, actions: [action] }) + context)
    }
  }
  for (const rule of policy?.inbound || []) {
    for (const trigger of rule.triggers) {
      entries.set(JSON.stringify([rule.caller_id, trigger]), `${label(rule.caller_id)} can call via ${triggerLabels[trigger] || trigger}`)
    }
  }
  return entries
}
function permissionChanges(owner) {
  const before = permissionEntries(owner.before)
  const after = permissionEntries(owner.after)
  return [
    ...[...after].filter(([key]) => !before.has(key)).map(([, text]) => `Added: ${text}`),
    ...[...before].filter(([key]) => !after.has(key)).map(([, text]) => `Removed: ${text}`),
  ]
}
function startEdit() {
  if (changeReason.value) return
  editingRevision.value = state.data.value.policy.definition_revision
  editing.value = true
}
const label = (id) => props.functions.find((f) => f.id === id)?.name || id
watch(() => props.policyId, () => { resetSelection(); reviewed.value = null; editing.value = false; copied.value = false; attached.value = [] })
async function update({ policy }) {
  if (changeReason.value || staleDraft.value) return
  const result = await state.mutate((signal) => props.api.mutate(props.policyId, 'update', { definition_revision: editingRevision.value, policy }, signal))
  if (result) { editing.value = false; emit('changed') }
}
async function prepare(operation) {
  if (changeReason.value || !canEdit.value) return
  reviewed.value = null
  attached.value = []
  selectionError.value = ''
  const p = state.data.value.policy
  const change = props.policyChange
  const chosen = version.value
  const ids = operation === 'revoke' ? state.data.value.attachments.map((a) => a.owner_id) : [...selected.value]
  if (operation === 'attach') {
    const parsed = parseCounter(chosen)
    if (parsed === null || parsed > BigInt(p.latest_version)) {
      selectionError.value = 'Choose an existing policy version.'
      return
    }
    if (!ids.length || !ids.every((id) => candidates.value.some((fn) => fn.id === id))) {
      selectionError.value = 'Select functions from the current list.'
      return
    }
  }
  const result = await state.mutate(async (signal) => {
    const owners = await Promise.all(ids.map(async (id) => {
      const owner = sourceExpectation(await props.api.permissions(id, signal))
      if (owner.function_id !== id) throw new Error('The function details changed. Refresh and try again.')
      return owner
    }))
    const body = { membership_revision: p.membership_revision, owners }
    if (operation === 'attach') body.version = chosen
    else { body.definition_revision = p.definition_revision; body.confirm = true }
    const impact = await props.api.mutate(props.policyId, 'impact', { operation, ...body }, signal)
    return { operation, body, impact }
  })
  if (result && state.fresh.value && change === props.policyChange) {
    reviewed.value = result
  }
}
async function apply() {
  if (changeReason.value || !reviewed.value) return
  const plan = reviewed.value
  reviewed.value = null
  const result = await state.mutate((signal) => props.api.mutate(props.policyId, plan.operation, plan.body, signal))
  if (result) {
    if (plan.operation === 'attach') {
      attached.value = plan.body.owners.map((owner) => owner.function_id)
      resetSelection()
    }
    emit('changed')
  }
  if (result && plan.operation === 'delete') emit('deleted')
}
</script>
