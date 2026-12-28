<script setup lang="ts">
import { computed, onBeforeUnmount, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import type { SyncLog } from '@/api/datasource'

const props = defineProps<{ log: SyncLog }>()
const { t } = useI18n()
const now = ref(Date.now())
const timer = window.setInterval(() => { now.value = Date.now() }, 1000)
onBeforeUnmount(() => window.clearInterval(timer))
const detail = computed(() => props.log.result?.repo_wiki)
const progress = computed(() => detail.value?.progress)
const phases = ['connect', 'fetch', 'analyze', 'validate', 'publish', 'done']
const activeStep = computed(() => phases.indexOf(detail.value?.stage || 'connect'))
const phase = computed(() => progress.value?.phase || detail.value?.stage || 'connect')
const phaseLabel = computed(() => {
  const label = t(`datasource.repoWikiProgress.phase_${phase.value}`)
  return props.log.status === 'failed' ? t('datasource.syncError.failedPhase', { phase: label }) : label
})
const elapsed = computed(() => {
  const end = props.log.finished_at ? new Date(props.log.finished_at).getTime() : now.value
  const seconds = Math.max(0, Math.floor((end - new Date(props.log.started_at).getTime()) / 1000))
  if (!Number.isFinite(seconds)) return '--'
  const minutes = Math.floor(seconds / 60)
  return `${minutes}:${String(seconds % 60).padStart(2, '0')}`
})
</script>

<template>
  <div class="repo-progress" :class="{ 'repo-progress--failed': log.status === 'failed' }" @click.stop>
    <div class="repo-progress__header">
      <strong>{{ phaseLabel }}</strong>
      <span>{{ t('datasource.repoWikiProgress.elapsed') }} {{ elapsed }}</span>
    </div>
    <div class="repo-progress__steps" aria-hidden="true">
      <span v-for="(step, index) in phases" :key="step"
        :class="{ complete: index < activeStep || (step === 'done' && log.status === 'success'), current: index === activeStep }" />
    </div>
    <div v-if="progress" class="repo-progress__counts">
      <span v-if="detail?.stage === 'analyze' && progress.batch_total">{{ t('datasource.repoWikiProgress.batches', { done: progress.batches_done || 0, total: progress.batch_total }) }}</span>
      <span v-if="detail?.stage === 'analyze' && progress.stream_events">{{ t('datasource.repoWikiProgress.streamEvents', { n: progress.stream_events }) }}</span>
      <span>{{ t('datasource.repoWikiProgress.generated', { n: progress.generated_pages }) }}</span>
      <span>{{ t('datasource.repoWikiProgress.published', { n: progress.published_pages }) }}</span>
      <span v-if="progress.total_pages">{{ t('datasource.repoWikiProgress.processed', { n: progress.processed_pages, total: progress.total_pages }) }}</span>
    </div>
    <p v-if="log.status === 'running' && detail?.stage !== 'publish' && detail?.stage !== 'done'">
      {{ t('datasource.repoWikiProgress.stagingHint') }}
    </p>
    <p v-else-if="detail?.stage === 'publish' || detail?.stage === 'done'">
      {{ t('datasource.repoWikiProgress.wikiHint') }}
    </p>
  </div>
</template>

<style scoped lang="less">
.repo-progress {
  margin-top: 12px;
  padding: 12px;
  border-radius: 8px;
  background: var(--td-bg-color-secondarycontainer);
  color: var(--td-text-color-secondary);
  font-size: var(--app-text-sm);
  &__header, &__counts { display: flex; flex-wrap: wrap; gap: 8px 16px; justify-content: space-between; }
  &__header strong { color: var(--td-text-color-primary); font-weight: 500; }
  &__steps { display: flex; gap: 4px; margin: 10px 0; }
  &__steps span { height: 4px; flex: 1; border-radius: 4px; background: var(--td-component-stroke); }
  &__steps .complete { background: var(--td-success-color); }
  &__steps .current { background: var(--td-brand-color); }
  &--failed &__steps .current { background: var(--td-error-color); }
  &--failed &__header strong { color: var(--td-error-color); }
  &__header > * { min-width: 0; overflow-wrap: anywhere; }
  &__counts { justify-content: flex-start; }
  p { margin: 8px 0 0; line-height: 1.5; color: var(--td-text-color-placeholder); }
}
</style>
