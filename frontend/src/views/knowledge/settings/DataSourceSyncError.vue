<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { SyncLog } from '@/api/datasource'
import { summarizeSyncError } from './syncErrorSummary'

const props = defineProps<{ error: string; log?: SyncLog | null }>()
const { t } = useI18n()
const summary = computed(() => {
  const reason = summarizeSyncError(props.error, t)
  const detail = props.log?.result?.repo_wiki
  const phase = detail?.progress?.phase || detail?.stage
  return phase && props.log?.status === 'failed'
    ? t('datasource.syncError.atPhase', { phase: t(`datasource.repoWikiProgress.phase_${phase}`), reason })
    : reason
})
</script>

<template>
  <div class="sync-error" @click.stop @keydown.stop>
    <p class="sync-error__summary"><t-icon name="error-circle-filled" size="14px" /><span>{{ summary }}</span></p>
    <details class="sync-error__details">
      <summary>{{ t('datasource.syncError.details') }}</summary>
      <pre tabindex="0" :aria-label="t('datasource.syncError.details')">{{ error }}</pre>
    </details>
  </div>
</template>

<style scoped lang="less">
.sync-error {
  min-width: 0;
  max-width: 100%;
  margin-top: 8px;
  padding: 10px 12px;
  border-radius: var(--app-radius-sm);
  background: var(--td-error-color-1);
  color: var(--td-error-color);
  font-size: var(--app-text-sm);
  line-height: 1.5;
  cursor: default;
  &__summary {
    display: flex;
    gap: 6px;
    align-items: flex-start;
    margin: 0;
    overflow-wrap: anywhere;
    .t-icon { flex-shrink: 0; margin-top: 3px; }
    span { min-width: 0; }
  }
  &__details {
    min-width: 0;
    margin-top: 6px;
    summary { width: fit-content; max-width: 100%; cursor: pointer; overflow-wrap: anywhere; }
    pre {
      box-sizing: border-box;
      width: 100%;
      max-height: 180px;
      overflow: auto;
      margin: 8px 0 0;
      padding: 8px;
      border: 1px solid var(--td-error-color-3);
      border-radius: 4px;
      background: var(--td-bg-color-container);
      color: var(--td-text-color-secondary);
      font-family: monospace;
      font-size: var(--app-text-xs);
      white-space: pre-wrap;
      overflow-wrap: anywhere;
      word-break: break-word;
      user-select: text;
    }
  }
}
</style>
