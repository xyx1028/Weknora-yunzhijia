import assert from 'node:assert/strict'
import test from 'node:test'

import { fixture, flush } from '../../../test-utils/vueFixture.ts'
import * as repoWikiPrompt from '../../../utils/repoWikiPrompt.ts'

const FILE = new URL('./RepoWikiPromptSettings.vue', import.meta.url)
const MARKER = repoWikiPrompt.SYNC_COMMIT_MARKER
const BACKEND = 'https://git.kingdee.com/kwork/manage/kdmanage-backend.git'
const FRONTEND = 'https://git.kingdee.com/kwork/manage/kdmanage-frontend.git'
const SHA_A = 'a'.repeat(40)
const SHA_B = 'b'.repeat(40)

/** Vue 的响应式代理过不了 deepEqual 的原型比较，断言前先摊平成普通对象。 */
function plain<T>(value: T): T {
  return JSON.parse(JSON.stringify(value))
}

function memoryStorage(seed: Record<string, string> = {}) {
  const map = new Map(Object.entries(seed))
  return {
    map,
    getItem: (key: string) => (map.has(key) ? map.get(key)! : null),
    setItem: (key: string, value: string) => { map.set(key, value) },
    removeItem: (key: string) => { map.delete(key) },
  }
}

function mountPanel(
  t: Parameters<typeof fixture>[0],
  storage = memoryStorage(),
  kbId = 'kb-1',
  uiLocale = 'zh-CN',
) {
  const copied: string[] = []
  const f = fixture(t, storage)
  const { vm } = f.component(FILE, {
    'vue-i18n': {
      useI18n: () => ({
        t: (key: string, params?: Record<string, unknown>) =>
          key.endsWith('docLanguageDefault') ? '中文' : params ? `${key}:${JSON.stringify(params)}` : key,
        locale: { value: uiLocale },
      }),
    },
    '@/utils/clipboard': { copyWithToast: async (text: string) => { copied.push(text); return true } },
    '@/utils/repoWikiPrompt': repoWikiPrompt,
  }, { kbId })
  return { vm, copied, storage }
}

/** 提示词要求的那份 sync-metadata.txt：注释头 + 每仓库一行 + 明细块。 */
function metadataFile(entries: Array<{ url: string; branch: string; commit: string; documents?: number; changed?: string[] }>, generatedAt = '2026-12-24T16:33:00+08:00') {
  return [
    '# WeKnora Wiki 同步元数据',
    `# generated_at: ${generatedAt}`,
    '# mode: full',
    ...entries.map(entry => `${MARKER} ${entry.url}=${entry.commit}`),
    '',
    'weknora_sync:',
    '  repositories:',
    ...entries.flatMap(entry => [
      `    - repo: ${entry.url}`,
      `      branch: ${entry.branch}`,
      `      commit: ${entry.commit}`,
      '      base_commit: ""',
      '      mode: full',
      `      documents: ${entry.documents ?? 12}`,
      `      changed: [${(entry.changed ?? ['00-index.md']).join(', ')}]`,
    ]),
  ].join('\n')
}

test('the fixed repository list reaches the prompt with each branch', t => {
  const { vm } = mountPanel(t)
  assert.equal(vm.REPOSITORIES.length, repoWikiPrompt.DEFAULT_REPOSITORIES.length)
  for (const { url, branch } of repoWikiPrompt.DEFAULT_REPOSITORIES) {
    assert.ok(vm.prompt.includes(`| ${url} | ${branch} | 全量 |`), `${url} missing from the prompt`)
  }
  // The CI script repository tracks master, not release.
  assert.ok(vm.prompt.includes('kwork-ci-script.git | master |'))
  assert.deepEqual(plain(vm.form.runs), [])
  assert.ok(!vm.prompt.includes('git diff --name-status'))
})

test('each paste becomes one version record carrying the file details', async t => {
  const { vm } = mountPanel(t)
  vm.handback = metadataFile([
    { url: BACKEND, branch: 'release', commit: SHA_A, documents: 18, changed: ['00-index.md', '20-modules/agent.md'] },
    { url: FRONTEND, branch: 'release', commit: SHA_B, documents: 7 },
  ])
  await flush()
  assert.equal(vm.matchedCount, 2)

  vm.recordRun()
  await flush()
  assert.equal(vm.form.runs.length, 1, 'one paste is one event, not one row per repository')

  const run = plain(vm.form.runs[0])
  assert.equal(run.generatedAt, '2026-12-24T16:33:00+08:00')
  assert.ok(run.recordedAt, 'the record carries when it was taken')
  assert.deepEqual(run.repositories.map((r: { slug: string }) => r.slug), ['kdmanage-backend', 'kdmanage-frontend'])
  assert.deepEqual(run.repositories[0], {
    slug: 'kdmanage-backend',
    url: BACKEND,
    branch: 'release',
    commit: SHA_A,
    documents: 18,
    changed: ['00-index.md', '20-modules/agent.md'],
  })
  assert.equal(run.repositories[1].documents, 7)
  // Clearing the paste box avoids recording the same file as two events.
  assert.equal(vm.handback, '')
})

test('a recorded run makes those repositories incremental in the next prompt', async t => {
  const { vm } = mountPanel(t)
  vm.handback = metadataFile([{ url: BACKEND, branch: 'release', commit: SHA_A }])
  await flush()
  vm.recordRun()
  await flush()

  assert.ok(vm.prompt.includes(`| ${BACKEND} | release | 增量 | ${SHA_A} |`))
  // The repositories that were not in the file stay on a full run.
  assert.ok(vm.prompt.includes(`| ${FRONTEND} | release | 全量 |`))
  assert.match(vm.prompt, /git diff --name-status/)
  assert.deepEqual(plain(vm.promptModeCounts), { incremental: 1, full: repoWikiPrompt.DEFAULT_REPOSITORIES.length - 1 })
})

test('a newer run supersedes an older one as the current baseline', async t => {
  const { vm } = mountPanel(t)
  vm.handback = metadataFile([{ url: BACKEND, branch: 'release', commit: SHA_A }])
  await flush()
  vm.recordRun()
  await flush()
  vm.handback = metadataFile([{ url: BACKEND, branch: 'release', commit: SHA_B }])
  await flush()
  vm.recordRun()
  await flush()

  assert.equal(vm.form.runs.length, 2)
  assert.equal(vm.baselineOf('kdmanage-backend').commit, SHA_B, 'the newest record wins')
  assert.ok(vm.prompt.includes(`| 增量 | ${SHA_B} |`))
  // Only the row that is actually in effect is flagged as the current base.
  assert.equal(vm.isCurrentBaseline('kdmanage-backend', 0), true)
  assert.equal(vm.isCurrentBaseline('kdmanage-backend', 1), false)
})

test('deleting a run falls back to the previous record for that repository', async t => {
  const { vm } = mountPanel(t)
  vm.handback = metadataFile([{ url: BACKEND, branch: 'release', commit: SHA_A }])
  await flush()
  vm.recordRun()
  await flush()
  vm.handback = metadataFile([{ url: BACKEND, branch: 'release', commit: SHA_B }])
  await flush()
  vm.recordRun()
  await flush()

  vm.deleteRun(0)
  await flush()
  assert.equal(vm.form.runs.length, 1)
  assert.equal(vm.baselineOf('kdmanage-backend').commit, SHA_A)

  vm.deleteRun(0)
  await flush()
  assert.equal(vm.baselineOf('kdmanage-backend'), undefined)
  assert.ok(!vm.prompt.includes('git diff --name-status'), 'with no record left it is a full run again')
})

test('a run can be expanded and collapsed independently', async t => {
  const { vm } = mountPanel(t)
  vm.handback = metadataFile([{ url: BACKEND, branch: 'release', commit: SHA_A }])
  await flush()
  vm.recordRun()
  await flush()
  vm.handback = metadataFile([{ url: FRONTEND, branch: 'release', commit: SHA_B }])
  await flush()
  vm.recordRun()
  await flush()

  assert.equal(vm.isExpanded(0), false, 'records start collapsed')
  vm.toggleRun(1)
  await flush()
  assert.equal(vm.isExpanded(1), true)
  assert.equal(vm.isExpanded(0), false)
  vm.toggleRun(1)
  await flush()
  assert.equal(vm.isExpanded(1), false)
})

test('metadata naming a repository outside the list records nothing', async t => {
  const { vm } = mountPanel(t)
  vm.handback = `${MARKER} team/unrelated=${SHA_A}`
  await flush()
  assert.equal(vm.matchedCount, 0)
  vm.recordRun()
  await flush()
  assert.deepEqual(plain(vm.form.runs), [])
})

test('records are persisted per knowledge base', async t => {
  const storage = memoryStorage()
  const { vm } = mountPanel(t, storage, 'kb-1')
  vm.handback = metadataFile([{ url: BACKEND, branch: 'release', commit: SHA_A }])
  await flush()
  vm.recordRun()
  await flush()

  const saved = JSON.parse(storage.getItem('weknora:repo-wiki-prompt:kb-1') || '{}')
  assert.equal(saved.runs.length, 1)
  assert.equal(saved.runs[0].repositories[0].commit, SHA_A)
  assert.deepEqual([...storage.map.keys()], ['weknora:repo-wiki-prompt:kb-1'])
})

test('reopening a knowledge base restores its records and stays incremental', t => {
  const storage = memoryStorage({
    'weknora:repo-wiki-prompt:kb-1': JSON.stringify({
      runs: [{
        recordedAt: '2026-12-24T10:00:00.000Z',
        generatedAt: '2026-12-24T09:59:00+08:00',
        repositories: [{ slug: 'kdmanage-backend', url: BACKEND, branch: 'release', commit: SHA_A, documents: 9 }],
      }],
    }),
  })
  const { vm } = mountPanel(t, storage, 'kb-1')
  assert.equal(vm.form.runs.length, 1)
  assert.equal(vm.baselineOf('kdmanage-backend').commit, SHA_A)
  assert.ok(vm.prompt.includes(`| 增量 | ${SHA_A} |`))
})

test('the flat per-repository cache from the older version becomes version records', t => {
  const storage = memoryStorage({
    'weknora:repo-wiki-prompt:kb-1': JSON.stringify({
      baselines: {
        'kdmanage-backend': [
          { commit: SHA_B, recordedAt: '2026-12-24T12:00:00.000Z' },
          { commit: SHA_A, recordedAt: '2026-12-24T10:00:00.000Z' },
        ],
        'kdmanage-frontend': [{ commit: SHA_A, recordedAt: '2026-12-24T10:00:00.000Z' }],
      },
    }),
  })
  const { vm } = mountPanel(t, storage, 'kb-1')
  // Same-timestamp entries are one event; newest first.
  assert.deepEqual(plain(vm.form.runs).map((run: { recordedAt: string }) => run.recordedAt), [
    '2026-12-24T12:00:00.000Z',
    '2026-12-24T10:00:00.000Z',
  ])
  assert.equal(vm.form.runs[1].repositories.length, 2)
  // The migrated baseline still drives the prompt, so nothing regresses to a full run.
  assert.equal(vm.baselineOf('kdmanage-backend').commit, SHA_B)
  assert.equal(vm.baselineOf('kdmanage-frontend').commit, SHA_A)
})

test('a corrupt cache falls back to no records instead of breaking the panel', t => {
  const storage = memoryStorage({ 'weknora:repo-wiki-prompt:kb-1': '{not json' })
  const { vm } = mountPanel(t, storage, 'kb-1')
  assert.deepEqual(plain(vm.form.runs), [])
  assert.equal(vm.REPOSITORIES.length, repoWikiPrompt.DEFAULT_REPOSITORIES.length)
})

test('pointing the panel at another knowledge base reloads that one\'s records', async t => {
  const storage = memoryStorage({
    'weknora:repo-wiki-prompt:kb-2': JSON.stringify({
      runs: [{
        recordedAt: '2026-12-24T10:00:00.000Z',
        generatedAt: '',
        repositories: [{ slug: 'kdmanage-frontend', url: FRONTEND, branch: 'release', commit: SHA_B }],
      }],
    }),
  })
  const { vm } = mountPanel(t, storage, 'kb-1')
  vm.handback = metadataFile([{ url: BACKEND, branch: 'release', commit: SHA_A }])
  await flush()

  // What the kbId watcher calls when the editor switches knowledge base.
  vm.loadForm('weknora:repo-wiki-prompt:kb-2')
  await flush()
  assert.equal(vm.form.runs.length, 1)
  assert.equal(vm.baselineOf('kdmanage-frontend').commit, SHA_B)
  assert.equal(vm.baselineOf('kdmanage-backend'), undefined)
  assert.equal(vm.handback, '')
})

test('a storage that refuses writes does not break recording', async t => {
  const storage = { ...memoryStorage(), setItem: () => { throw new Error('QuotaExceededError') } }
  const { vm } = mountPanel(t, storage as ReturnType<typeof memoryStorage>, 'kb-1')
  vm.handback = metadataFile([{ url: BACKEND, branch: 'release', commit: SHA_A }])
  await flush()
  vm.recordRun()
  await flush()
  assert.equal(vm.form.runs[0].repositories[0].commit, SHA_A)
})

test('the prompt body follows the interface language', t => {
  const { vm } = mountPanel(t, memoryStorage(), 'kb-1', 'ja-JP')
  assert.match(vm.prompt, /# Task: scan the repositories below/)
})

test('the documents go to the fixed output directory, one subdirectory per repository', t => {
  const { vm } = mountPanel(t)
  assert.match(vm.prompt, new RegExp(`${repoWikiPrompt.DEFAULT_OUTPUT_DIR}/kdmanage-backend/`))
  assert.match(vm.prompt, new RegExp(`${repoWikiPrompt.DEFAULT_OUTPUT_DIR}/kwork-ci-script/`))
})

test('copy hands the rendered prompt to the clipboard', async t => {
  const { vm, copied } = mountPanel(t)
  vm.copyPrompt()
  await flush()
  assert.equal(copied.length, 1)
  assert.equal(copied[0], vm.prompt)
})
