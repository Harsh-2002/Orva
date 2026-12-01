<template>
  <div class="space-y-6">
    <IAMPolicyDetail
      v-if="policyId"
      :key="policyId"
      :policy-id="policyId"
      :api="api"
      :functions="functions"
      :policy-change="policyChange"
      @back="$emit('select', '')"
      @changed="list.refresh()"
      @deleted="$emit('select', ''); list.refresh()"
    />
    <template v-else>
      <header class="flex flex-wrap items-start justify-between gap-4">
        <div>
          <h1 class="text-xl font-semibold tracking-tight text-foreground-strong">
            Policies
          </h1>
          <p class="mt-1.5 measure text-sm leading-body text-foreground-muted">
            Define reusable permissions and attach them to functions.
          </p>
        </div>
        <Button
          v-if="list.data.value?.can_manage && !creating"
          :disabled="!list.fresh.value || list.loading.value || list.busy.value"
          @click="creating = true"
        >
          New policy
        </Button>
      </header>
      <p
        v-if="list.error.value"
        role="alert"
        class="text-sm text-danger-fg"
      >
        {{ list.error.value }}
      </p>
      <Button
        v-if="list.error.value && !list.fresh.value && !list.loading.value"
        variant="secondary"
        @click="list.refresh()"
      >
        Retry
      </Button>
      <p
        v-if="list.loading.value"
        role="status"
        class="text-sm text-foreground-muted"
      >
        Loading policies…
      </p>
      <ManagedPolicyDraft
        v-if="creating && list.data.value?.can_manage"
        :targets="targets"
        :disabled="list.busy.value || !list.fresh.value"
        @save="create"
        @cancel="creating = false"
      />
      <div v-if="!creating && list.data.value?.items.some((item) => item.revoked)">
        <Button
          variant="secondary"
          :aria-pressed="showRevoked"
          @click="showRevoked = !showRevoked"
        >
          Revoked policies
        </Button>
      </div>
      <ul
        v-if="!creating && visiblePolicies.length"
        class="divide-y divide-border rounded-lg border border-border"
      >
        <li
          v-for="item in visiblePolicies"
          :key="item.id"
          class="flex cursor-pointer flex-wrap items-center justify-between gap-3 px-4 py-3"
          @click="rowAction(() => $emit('select', item.id))($event)"
        >
          <button
            type="button"
            class="inline-flex min-h-[1.5rem] touch-expand-xs max-w-full items-center truncate rounded-md text-left text-sm font-medium text-foreground-strong hover:underline underline-offset-4 focus:outline-none focus-visible:ring-2 focus-visible:ring-focus-ring"
            @click="$emit('select', item.id)"
          >
            {{ item.name }}
          </button>
          <span class="text-xs text-foreground-muted">v{{ item.latest_version }}<template v-if="item.revoked"> · Permanently revoked</template></span>
        </li>
      </ul>
      <p
        v-else-if="list.fresh.value && !creating"
        class="text-sm text-foreground-muted"
      >
        {{ showRevoked ? 'No revoked policies.' : 'No current policies. Create a policy to define reusable permissions.' }}
      </p>
    </template>
  </div>
</template>

<script setup>
import { computed, ref, watch } from 'vue'
import Button from '@/components/common/Button.vue'
import ManagedPolicyDraft from '@/components/permissions/ManagedPolicyDraft.vue'
import { rowAction } from '@/utils/rowNav'
import IAMPolicyDetail from './IAMPolicyDetail.vue'
import { useIAMResource } from '@/composables/useIAMResource.js'
const props = defineProps({
  policyId: { type: String, default: '' },
  api: { type: Object, required: true },
  functions: { type: Array, default: () => [] },
  policyChange: { type: Number, default: 0 },
})
const emit = defineEmits(['select'])
const creating = ref(false)
const showRevoked = ref(false)
const targets = computed(() => props.functions.map((f) => ({ id: f.id, label: f.name, state: 'resolved' })))
const list = useIAMResource(() => 'policies', (_, signal) => props.api.list(signal))
watch(() => props.policyChange, () => { void list.refresh() })
const visiblePolicies = computed(() => (list.data.value?.items || []).filter((item) => !!item.revoked === showRevoked.value))
async function create(value) {
  if (!list.data.value?.can_manage || !list.fresh.value || list.loading.value || list.busy.value) return
  const result = await list.mutate((signal) => props.api.create(value, signal))
  if (result) { creating.value = false; emit('select', result.policy.id) }
}
</script>
