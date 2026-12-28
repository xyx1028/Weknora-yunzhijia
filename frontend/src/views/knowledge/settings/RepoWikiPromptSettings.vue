<template>
  <div class="repo-wiki-prompt">
    <div class="section-header">
      <h2>{{ t('kbSettings.repoWikiPrompt.title') }}</h2>
      <p class="section-description">{{ t('kbSettings.repoWikiPrompt.description') }}</p>
    </div>

    <ol class="flow-steps">
      <li v-for="key in FLOW_STEP_KEYS" :key="key">{{ t(key) }}</li>
    </ol>

    <div class="prompt-block">
      <div class="prompt-head">
        <div class="prompt-head-text">
          <label>{{ t('kbSettings.repoWikiPrompt.promptLabel') }}</label>
          <span class="prompt-meta">{{ t('kbSettings.repoWikiPrompt.promptChars', { count: prompt.length }) }}</span>
        </div>
        <t-button theme="primary" size="small" @click="copyPrompt">
          <template #icon><t-icon name="file-copy" /></template>
          {{ t('kbSettings.repoWikiPrompt.copy') }}
        </t-button>
      </div>
      <p class="desc prompt-mode">{{ t('kbSettings.repoWikiPrompt.promptModeSummary', promptModeCounts) }}</p>
      <pre class="prompt-preview">{{ prompt }}</pre>
    </div>

    <div class="handback-block">
      <label>{{ t('kbSettings.repoWikiPrompt.handbackLabel') }}</label>
      <p class="desc">{{ t('kbSettings.repoWikiPrompt.handbackDesc', { file: SYNC_METADATA_FILE }) }}</p>
      <t-textarea v-model="handback"
        :placeholder="t('kbSettings.repoWikiPrompt.handbackPlaceholder', { file: SYNC_METADATA_FILE })"
        :autosize="{ minRows: 3, maxRows: 6 }" />
      <div class="handback-foot">
        <span v-if="handback && !matchedCount" class="handback-miss">
          {{ t('kbSettings.repoWikiPrompt.handbackNotFound') }}
        </span>
        <span v-else-if="matchedCount" class="handback-matched">
          {{ t('kbSettings.repoWikiPrompt.handbackMatched', { count: matchedCount }) }}
        </span>
        <t-button theme="primary" variant="outline" size="small" :disabled="!matchedCount"
          @click="recordRun">
          {{ t('kbSettings.repoWikiPrompt.handbackApply') }}
        </t-button>
      </div>
    </div>

    <div class="runs-block">
      <label>{{ t('kbSettings.repoWikiPrompt.versionRunsLabel') }}</label>
      <p v-if="!form.runs.length" class="desc">{{ t('kbSettings.repoWikiPrompt.versionRunsEmpty') }}</p>

      <div v-for="(run, index) in form.runs" :key="run.recordedAt + index" class="run-item">
        <button type="button" class="run-head" @click="toggleRun(index)">
          <t-icon :name="isExpanded(index) ? 'chevron-down' : 'chevron-right'" class="run-caret" />
          <span class="run-title">
            {{ t('kbSettings.repoWikiPrompt.versionRunTitle', {
              time: formatTime(run.recordedAt),
              count: run.repositories.length,
            }) }}
          </span>
          <t-tag v-if="index === 0" size="small" theme="primary" variant="light">
            {{ t('kbSettings.repoWikiPrompt.versionRunLatest') }}
          </t-tag>
          <span v-if="run.generatedAt" class="run-generated">
            {{ t('kbSettings.repoWikiPrompt.versionRunGenerated', { time: run.generatedAt }) }}
          </span>
        </button>
        <div class="run-actions">
          <t-button theme="default" variant="text" size="small" @click="deleteRun(index)">
            {{ t('kbSettings.repoWikiPrompt.versionRunDelete') }}
          </t-button>
        </div>

        <table v-if="isExpanded(index)" class="run-table">
          <thead>
            <tr>
              <th>{{ t('kbSettings.repoWikiPrompt.versionRunRepo') }}</th>
              <th>{{ t('kbSettings.repoWikiPrompt.versionRunBranch') }}</th>
              <th>{{ t('kbSettings.repoWikiPrompt.versionRunCommit') }}</th>
              <th>{{ t('kbSettings.repoWikiPrompt.versionRunDocuments') }}</th>
              <th>{{ t('kbSettings.repoWikiPrompt.versionRunChanged') }}</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="entry in run.repositories" :key="entry.slug">
              <td>
                <span class="run-repo">{{ entry.slug }}</span>
                <t-tag v-if="isCurrentBaseline(entry.slug, index)" size="small" theme="success" variant="light">
                  {{ t('kbSettings.repoWikiPrompt.versionRunCurrent') }}
                </t-tag>
              </td>
              <td class="run-branch">{{ entry.branch || '--' }}</td>
              <td><code class="run-sha" :title="entry.commit">{{ entry.commit.slice(0, 12) }}</code></td>
              <td>{{ entry.documents ?? '--' }}</td>
              <td class="run-changed">
                <span v-if="!entry.changed?.length">--</span>
                <code v-for="path in entry.changed" :key="path" class="run-changed-item">{{ path }}</code>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { copyWithToast } from '@/utils/clipboard'
import {
  DEFAULT_OUTPUT_DIR,
  DEFAULT_REPOSITORIES,
  SYNC_METADATA_FILE,
  buildRepoWikiPrompt,
  extractSyncMetadata,
  matchSyncCommits,
  promptLanguageFromLocale,
  repoSlug,
  type RepoWikiPromptLanguage,
  type RepoWikiRepository,
} from '@/utils/repoWikiPrompt'

const props = defineProps<{ kbId: string }>()
const { t, locale } = useI18n()

// 显式列出 key 而不是用 t() 取数组：vue-i18n 的 t 只返回字符串，数组要走 tm()，
// 而 localeKeyAudit 也更容易漏掉 tm() 引用的 key。
const FLOW_STEP_KEYS = [
  'kbSettings.repoWikiPrompt.flowStep1',
  'kbSettings.repoWikiPrompt.flowStep2',
  'kbSettings.repoWikiPrompt.flowStep3',
  'kbSettings.repoWikiPrompt.flowStep4',
  'kbSettings.repoWikiPrompt.flowStep5',
] as const

// 仓库清单与各自的分支都是固定的，界面上不再配置：要改就改
// DEFAULT_REPOSITORIES。slug 同时是提示词里的文档目录名，这里用它做展示。
const REPOSITORIES = DEFAULT_REPOSITORIES.map(entry => ({ ...entry, slug: repoSlug(entry.url) }))

/** 一次生成里某个仓库的产出信息。 */
interface RunRepository {
  slug: string
  url: string
  branch: string
  commit: string
  documents?: number
  changed?: string[]
}

/** 一次「粘贴元数据 → 记录」就是一条版本记录事件。 */
interface VersionRun {
  /** 记录时间（本地点下按钮的时刻），同时用作列表 key。 */
  recordedAt: string
  /** 元数据文件头里的生成时间，Agent 没写就为空。 */
  generatedAt: string
  repositories: RunRepository[]
}

interface FormState {
  /** 版本记录，最新的在前。某个仓库的基线取「最近一条包含它的记录」。 */
  runs: VersionRun[]
}

/** 本地只留最近这些条记录，够回溯又不至于把 localStorage 撑爆。 */
const MAX_RUNS = 20

function defaultForm(): FormState {
  return { runs: [] }
}

// 这份状态不进后端：提示词是一次性产物，但版本记录必须留下来，否则下一轮
// 就退回全量生成。按知识库存在本地，打开页签即可接着上一轮继续。
const storageKey = computed(() => `weknora:repo-wiki-prompt:${props.kbId}`)

const form = reactive<FormState>(defaultForm())
const handback = ref('')
// 展开状态按记录时间存，删除中间某条时不会把展开状态错位到别的记录上。
const expandedRuns = ref<Set<string>>(new Set())

function normalizeRun(value: unknown): VersionRun | null {
  if (!value || typeof value !== 'object') return null
  const raw = value as Record<string, unknown>
  if (!Array.isArray(raw.repositories)) return null
  const repositories = raw.repositories
    .map(item => {
      const entry = (item || {}) as Record<string, unknown>
      const commit = typeof entry.commit === 'string' ? entry.commit : ''
      const url = typeof entry.url === 'string' ? entry.url : ''
      if (!commit) return null
      const normalized: RunRepository = {
        slug: typeof entry.slug === 'string' && entry.slug ? entry.slug : repoSlug(url),
        url,
        branch: typeof entry.branch === 'string' ? entry.branch : '',
        commit,
      }
      if (typeof entry.documents === 'number') normalized.documents = entry.documents
      if (Array.isArray(entry.changed)) {
        normalized.changed = entry.changed.filter((path): path is string => typeof path === 'string')
      }
      return normalized
    })
    .filter((entry): entry is RunRepository => entry !== null)
  if (!repositories.length) return null
  return {
    recordedAt: typeof raw.recordedAt === 'string' ? raw.recordedAt : '',
    generatedAt: typeof raw.generatedAt === 'string' ? raw.generatedAt : '',
    repositories,
  }
}

/**
 * 旧缓存里版本记录是「仓库 → 历史 sha 列表」的平铺结构，没有事件维度。
 * 按记录时间把同一时刻的条目归成一条事件，时间缺失的归到一条无时间的记录里，
 * 这样升级后已经跑过的仓库不会回退成全量生成。
 */
function migrateBaselines(value: unknown): VersionRun[] {
  if (!value || typeof value !== 'object') return []
  const byTime = new Map<string, RunRepository[]>()
  for (const [slug, entries] of Object.entries(value as Record<string, unknown>)) {
    if (!Array.isArray(entries)) continue
    for (const item of entries) {
      const entry = (item || {}) as Record<string, unknown>
      const commit = typeof entry.commit === 'string' ? entry.commit : ''
      if (!commit) continue
      const recordedAt = typeof entry.recordedAt === 'string' ? entry.recordedAt : ''
      const known = REPOSITORIES.find(repository => repository.slug === slug)
      const list = byTime.get(recordedAt) || []
      list.push({ slug, url: known?.url || '', branch: known?.branch || '', commit })
      byTime.set(recordedAt, list)
    }
  }
  return [...byTime.entries()]
    .map(([recordedAt, repositories]) => ({ recordedAt, generatedAt: '', repositories }))
    .sort((a, b) => b.recordedAt.localeCompare(a.recordedAt))
}

function loadForm(key: string) {
  Object.assign(form, defaultForm())
  handback.value = ''
  expandedRuns.value = new Set()
  try {
    const raw = localStorage.getItem(key)
    if (!raw) return
    const saved = JSON.parse(raw) as Record<string, unknown>
    const runs = Array.isArray(saved.runs)
      ? saved.runs.map(normalizeRun).filter((run): run is VersionRun => run !== null)
      : migrateBaselines(saved.baselines)
    form.runs = runs.slice(0, MAX_RUNS)
  } catch { /* 坏掉的本地缓存不该挡住页面，回退到默认值即可 */ }
}

loadForm(storageKey.value)
watch(storageKey, key => loadForm(key))

watch(form, state => {
  try {
    localStorage.setItem(storageKey.value, JSON.stringify(state))
  } catch { /* 隐私模式 / 配额用尽时静默跳过，功能本身不依赖持久化 */ }
}, { deep: true })

function isExpanded(index: number): boolean {
  return expandedRuns.value.has(runKey(index))
}

function runKey(index: number): string {
  const run = form.runs[index]
  return `${run?.recordedAt || ''}#${index}`
}

function toggleRun(index: number) {
  const key = runKey(index)
  const next = new Set(expandedRuns.value)
  if (next.has(key)) next.delete(key)
  else next.add(key)
  expandedRuns.value = next
}

function deleteRun(index: number) {
  form.runs.splice(index, 1)
  expandedRuns.value = new Set()
}

/** 某个仓库当前的基线：最近一条记录里它的 sha；没有就是全量生成。 */
function baselineOf(slug: string): RunRepository | undefined {
  for (const run of form.runs) {
    const entry = run.repositories.find(repository => repository.slug === slug)
    if (entry) return entry
  }
  return undefined
}

/** 这一行是否就是当前生效的基线（同一仓库在更早的记录里不算）。 */
function isCurrentBaseline(slug: string, index: number): boolean {
  return form.runs.findIndex(run => run.repositories.some(entry => entry.slug === slug)) === index
}

function formatTime(value: string): string {
  if (!value) return '--'
  const date = new Date(value)
  return Number.isNaN(date.getTime()) ? value : date.toLocaleString()
}

// 提示词里的仓库条目：基线提交来自版本记录，使用者改不了，也就不会和
// 实际生成过的版本对不上。
const promptRepositories = computed<RepoWikiRepository[]>(() =>
  REPOSITORIES.map(repository => ({
    url: repository.url,
    branch: repository.branch,
    baseCommit: baselineOf(repository.slug)?.commit || '',
  })))

const promptModeCounts = computed(() => {
  const incremental = promptRepositories.value.filter(repository => repository.baseCommit).length
  return { incremental, full: promptRepositories.value.length - incremental }
})

// 输出目录、文档语言与提示词语言不暴露在界面上：它们对使用者是固定选择，
// 多一个输入框只会让这个页签变复杂。文档语言跟界面语言走。
const promptLanguage = computed<RepoWikiPromptLanguage>(() => promptLanguageFromLocale(String(locale.value)))
const prompt = computed(() => buildRepoWikiPrompt({
  repositories: promptRepositories.value,
  outputDir: DEFAULT_OUTPUT_DIR,
  docLanguage: t('kbSettings.repoWikiPrompt.docLanguageDefault'),
  language: promptLanguage.value,
}))

// 粘贴框 → 解析出的元数据。匹配不上清单的仓库不会被记录，避免把 A 仓库的
// 提交号记到 B 仓库名下。
const parsedMetadata = computed(() => extractSyncMetadata(handback.value))
const matchedCommits = computed(() =>
  [...matchSyncCommits(promptRepositories.value, parsedMetadata.value.entries).entries()])
const matchedCount = computed(() => matchedCommits.value.length)

function copyPrompt() {
  void copyWithToast(prompt.value, 'common.copySuccess')
}

function recordRun() {
  if (!matchedCount.value) return
  const detail = new Map(parsedMetadata.value.entries.map(entry => [entry.commit, entry]))
  const repositories: RunRepository[] = matchedCommits.value.map(([index, commit]) => {
    const repository = REPOSITORIES[index]
    const entry = detail.get(commit)
    return {
      slug: repository.slug,
      url: repository.url,
      branch: entry?.branch || repository.branch,
      commit,
      documents: entry?.documents,
      changed: entry?.changed,
    }
  })
  form.runs = [{
    recordedAt: new Date().toISOString(),
    generatedAt: parsedMetadata.value.generatedAt,
    repositories,
  }, ...form.runs].slice(0, MAX_RUNS)
  // 清空粘贴框，避免同一份元数据被重复记成两条事件。
  handback.value = ''
}
</script>

<style scoped lang="less">
.section-header { margin-bottom: 16px; }
.section-header h2 { font-size: var(--app-text-3xl); margin: 0 0 6px; }
.section-description, .desc { color: var(--td-text-color-secondary); }
.desc { font-size: var(--app-text-sm); margin: 4px 0 0; }

.flow-steps {
  margin: 0 0 20px;
  padding: 12px 16px 12px 32px;
  border-radius: 6px;
  background: var(--td-bg-color-container-hover);
  color: var(--td-text-color-secondary);
  font-size: var(--app-text-md);
  line-height: 22px;
}

.prompt-block { margin-bottom: 24px; }
.prompt-head { display: flex; align-items: flex-end; justify-content: space-between; gap: 16px; }
.prompt-head-text label { font-weight: 500; margin-right: 8px; }
.prompt-meta { color: var(--td-text-color-placeholder); font-size: var(--app-text-sm); }
.prompt-mode { margin: 4px 0 8px; }

.prompt-preview {
  margin: 0;
  padding: 12px 14px;
  max-height: 420px;
  overflow: auto;
  white-space: pre-wrap;
  word-break: break-word;
  border: 1px solid var(--td-component-border);
  border-radius: 6px;
  background: var(--td-bg-color-container-hover);
  color: var(--td-text-color-primary);
  font-family: var(--app-font-mono, monospace);
  font-size: var(--app-text-sm);
  line-height: 20px;
}

.handback-block { margin-bottom: 24px; }
.handback-block label, .runs-block > label { font-weight: 500; }
.handback-block .desc { margin-bottom: 8px; }
.handback-foot { display: flex; align-items: center; gap: 10px; margin-top: 8px; }
.handback-matched { color: var(--td-text-color-secondary); font-size: var(--app-text-sm); }
.handback-miss { color: var(--td-text-color-placeholder); font-size: var(--app-text-sm); }

.run-item {
  position: relative;
  margin-top: 8px;
  border: 1px solid var(--td-component-border);
  border-radius: 6px;
}
.run-head {
  display: flex;
  align-items: center;
  gap: 8px;
  width: 100%;
  padding: 10px 96px 10px 12px;
  border: 0;
  background: transparent;
  color: inherit;
  font: inherit;
  text-align: left;
  cursor: pointer;
}
.run-head:hover { background: var(--td-bg-color-container-hover); }
.run-caret { flex-shrink: 0; color: var(--td-text-color-placeholder); }
.run-title { font-weight: 500; }
.run-generated { color: var(--td-text-color-placeholder); font-size: var(--app-text-sm); }
.run-actions { position: absolute; top: 6px; right: 8px; }

.run-table { width: 100%; border-collapse: collapse; font-size: var(--app-text-sm); }
.run-table th, .run-table td {
  padding: 6px 12px;
  text-align: left;
  vertical-align: top;
  border-top: 1px solid var(--td-component-stroke);
}
.run-table th { color: var(--td-text-color-secondary); font-weight: 400; }
.run-repo { margin-right: 6px; font-family: var(--app-font-mono, monospace); }
.run-branch { color: var(--td-text-color-secondary); }
.run-sha { font-family: var(--app-font-mono, monospace); color: var(--td-brand-color); }
.run-changed { max-width: 360px; }
.run-changed-item { display: block; color: var(--td-text-color-secondary); word-break: break-all; }
</style>
