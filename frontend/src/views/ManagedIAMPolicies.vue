<template>
  <div class="space-y-4">
    <IAMPolicies
      :policy-id="policyId"
      :api="api"
      :functions="directory.fresh.value ? directory.data.value : []"
      :policy-change="policyChange"
      @select="select"
    />
    <p
      v-if="directory.loading.value"
      class="text-sm text-foreground-muted"
      role="status"
    >
      Loading functions for policy attachments…
    </p>
    <LoadError
      v-else-if="directory.error.value"
      what="Functions for policy attachments"
      :message="directory.error.value"
      @retry="directory.refresh()"
    />
  </div>
</template>

<script setup>
import { onActivated, onBeforeUnmount, onDeactivated, ref, watch } from 'vue'
import { useRouter } from 'vue-router'
import { listManagedIAMFunctions, managedIAMAPI as api } from '@/api/managedPolicies.js'
import LoadError from '@/components/common/LoadError.vue'
import { useIAMResource } from '@/composables/useIAMResource.js'
import { useEventsStore } from '@/stores/events'
import IAMPolicies from './IAMPolicies.vue'

defineProps({ policyId: { type: String, default: '' } })
const router = useRouter()
const directory = useIAMResource(() => 'functions', (_, signal) => listManagedIAMFunctions(signal))
const events = useEventsStore()
const policyChange = ref(0)
let active = true
onActivated(() => { active = true })
onDeactivated(() => { active = false })
function policiesChanged() {
  if (active) policyChange.value += 1
}
function functionsChanged() {
  if (active) {
    policiesChanged()
    void directory.refresh()
  }
}
const unsubscribePolicy = events.subscribe('iam.policy', policiesChanged)
const unsubscribeFunction = events.subscribe('function', functionsChanged)
watch(() => events.connected, (connected) => { if (connected) functionsChanged() })
onBeforeUnmount(() => { unsubscribePolicy(); unsubscribeFunction() })
function select(policyId) {
  return router.push({ name: 'iam-policies', params: { policyId } })
}
</script>
