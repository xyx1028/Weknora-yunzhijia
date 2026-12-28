import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import { fileURLToPath } from 'node:url'
import { runInNewContext } from 'node:vm'
import test from 'node:test'
import { compileScript, parse } from '@vue/compiler-sfc'
import ts from 'typescript'
import { createRenderer, h, nextTick, reactive, ref } from 'vue'

const require = createRequire(import.meta.url)
const filename = fileURLToPath(new URL('./DataSourceSyncLogs.vue', import.meta.url))
const { descriptor } = parse(readFileSync(filename, 'utf8'), { filename })
const script = compileScript(descriptor, { id: 'datasource-sync-logs-test' }).content
  .replace('__expose();', '')
  .replace('return __returned__', '__expose(__returned__); return __returned__')
const compiled = ts.transpileModule(script, {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
}).outputText

const flush = async () => {
  await new Promise(resolve => setImmediate(resolve))
  await nextTick()
}

test('DataSourceSyncLogs surfaces deleted_items with titles and external IDs across sync rounds', async () => {
  const logs = [
    {
      id: 'log-round-3',
      data_source_id: 'ds-feishu',
      status: 'success',
      started_at: '2026-11-18T09:05:00Z',
      finished_at: '2026-11-18T09:05:02Z',
      items_total: 1,
      items_created: 0,
      items_updated: 0,
      items_deleted: 0,
      items_skipped: 1,
      items_failed: 0,
      error_message: '',
      result: {
        deleted_items: [{
          external_id: 'Ut8Gw3GsbiNIAnkNp2kcaZTpnAe',
          source_resource_id: '7701598185524874545:Ut8Gw3GsbiNIAnkNp2kcaZTpnAe',
          title: '文档 A',
        }],
      },
    },
    {
      id: 'log-round-2',
      data_source_id: 'ds-feishu',
      status: 'success',
      started_at: '2026-11-18T09:00:00Z',
      finished_at: '2026-11-18T09:00:03Z',
      items_total: 2,
      items_created: 0,
      items_updated: 1,
      items_deleted: 1,
      items_skipped: 0,
      items_failed: 0,
      error_message: '',
      result: {
        deleted_items: [{
          external_id: 'Ut8Gw3GsbiNIAnkNp2kcaZTpnAe',
          source_resource_id: '7701598185524874545:Ut8Gw3GsbiNIAnkNp2kcaZTpnAe',
          title: '',
        }],
      },
    },
  ]

  const props = reactive({ visible: false, dataSourceId: 'ds-feishu', dataSourceName: '飞书知识库' })
  const exports: any = {}
  runInNewContext(compiled, {
    exports,
    require(name: string) {
      if (name === 'vue') return require('vue')
      if (name === 'vue-i18n') return { useI18n: () => ({ t: (key: string) => key }) }
      if (name === '@/api/datasource') return { async getSyncLogs() { return { data: logs } } }
      return { default: {} }
    },
    Date, Math, JSON, setTimeout, clearTimeout,
  })
  const component = exports.default
  component.render = () => null
  const renderer = createRenderer<any, any>({
    createElement: () => ({}), createText: () => ({}), createComment: () => ({}),
    insert() {}, remove() {}, setElementText() {}, setText() {}, patchProp() {},
    parentNode: () => null, nextSibling: () => null,
  })
  const instance = ref<any>()
  const app = renderer.createApp({ render: () => h(component, { ...props, ref: instance }) })
  app.mount({})
  try {
    props.visible = true
    await flush()
    const vm = instance.value
    assert.equal(vm.logs.length, 2)

    // Round 3 (items_deleted=0, items_skipped=1, deleted_items has title):
    assert.equal(vm.deletedItemsCount(vm.logs[0]), 1)
    assert.equal(
      vm.formatDeletedItem(vm.deletedItems(vm.logs[0])[0]),
      '文档 A (Ut8Gw3GsbiNIAnkNp2kcaZTpnAe)',
    )

    // Round 2 fallback when title is empty: falls back cleanly to external_id.
    assert.equal(vm.deletedItemsCount(vm.logs[1]), 1)
    assert.equal(
      vm.formatDeletedItem(vm.deletedItems(vm.logs[1])[0]),
      'Ut8Gw3GsbiNIAnkNp2kcaZTpnAe',
    )

    // Over-cap (>50) deleted_items with items_deleted=0 preserves true count for deletedItemsMore.
    const manyDeletedLog = {
      ...vm.logs[0],
      items_deleted: 0,
      result: {
        deleted_items: Array.from({ length: 65 }, (_, idx) => ({
          external_id: `tok-${idx}`,
          title: `文档 ${idx}`,
        })),
      },
    }
    assert.equal(vm.deletedItems(manyDeletedLog).length, 50)
    assert.equal(vm.deletedItemsCount(manyDeletedLog), 65)

    // Coded ingest errors format with path-qualified title and fallback message when key is absent.
    assert.equal(
      vm.formatSyncError({
        title: '云盘目录/目录一/源码管理流程.png',
        code: 'prerequisite_not_configured',
        message: '上传图片文件需要设置VLM模型',
      }),
      '云盘目录/目录一/源码管理流程.png — 上传图片文件需要设置VLM模型',
    )
  } finally {
    app.unmount()
  }
})

test('DataSourceSyncLogs exposes the source-code Wiki run detail of a gitlab_wiki round', async () => {
  const logs = [
    {
      id: 'log-repo-wiki',
      data_source_id: 'ds-repo-wiki',
      status: 'partial',
      started_at: '2026-11-19T02:00:00Z',
      finished_at: '2026-11-19T02:14:31Z',
      items_total: 9,
      items_created: 0,
      items_updated: 2,
      items_deleted: 0,
      items_skipped: 7,
      items_failed: 0,
      error_message: '1 page(s) kept their manually edited version',
      result: {
        total: 9,
        updated: 2,
        skipped: 7,
        repo_wiki: {
          stage: 'done',
          trigger: 'schedule',
          commit: 'b72d610cafebabe',
          mode: 'incremental',
          published_commit: 'b72d610cafebabe',
          project: 'platform/harness-go',
          ref: 'main',
          conflicts: ['concept/repo-71b83506-modules-tools'],
        },
      },
    },
    {
      id: 'log-document-sync',
      data_source_id: 'ds-repo-wiki',
      status: 'success',
      started_at: '2026-11-19T01:00:00Z',
      finished_at: '2026-11-19T01:00:04Z',
      items_total: 1,
      items_created: 1,
      items_updated: 0,
      items_deleted: 0,
      items_skipped: 0,
      items_failed: 0,
      error_message: '',
      result: { total: 1, created: 1 },
    },
  ]

  const props = reactive({ visible: false, dataSourceId: 'ds-repo-wiki', dataSourceName: 'harness-go 源码 Wiki' })
  const timers = new Map<number, () => void>()
  let timerID = 0
  const exports: any = {}
  runInNewContext(compiled, {
    exports,
    require(name: string) {
      if (name === 'vue') return require('vue')
      if (name === 'vue-i18n') return { useI18n: () => ({ t: (key: string) => key }) }
      if (name === '@/api/datasource') return { async getSyncLogs() { return { data: logs } } }
      return { default: {} }
    },
    Date, Math, JSON,
    setTimeout(fn: () => void) { timers.set(++timerID, fn); return timerID },
    clearTimeout(id: number) { timers.delete(id) },
  })
  const component = exports.default
  component.render = () => null
  const renderer = createRenderer<any, any>({
    createElement: () => ({}), createText: () => ({}), createComment: () => ({}),
    insert() {}, remove() {}, setElementText() {}, setText() {}, patchProp() {},
    parentNode: () => null, nextSibling: () => null,
  })
  const instance = ref<any>()
  const app = renderer.createApp({ render: () => h(component, { ...props, ref: instance }) })
  app.mount({})
  try {
    props.visible = true
    await flush()
    const vm = instance.value

    const detail = vm.repoWiki(vm.logs[0])
    assert.ok(detail, 'a source-code Wiki round must expose its detail')
    assert.equal(detail.trigger, 'schedule')
    assert.equal(detail.mode, 'incremental')
    assert.equal(detail.stage, 'done')
    assert.equal(detail.project, 'platform/harness-go')
    assert.equal(detail.conflicts.length, 1)
    assert.equal(vm.shortCommit(detail.commit), 'b72d610c')

    // A document sync has no such detail, so the section stays hidden.
    assert.equal(vm.repoWiki(vm.logs[1]), undefined)

    logs[0].status = 'running'
    await vm.fetchLogs(true, true)
    assert.equal(timers.size, 1, 'running history refreshes automatically')
    assert.equal(vm.loading, false, 'background refresh does not show a loading overlay')
    logs[0].status = 'success'
    const refresh = [...timers.values()][0]
    refresh()
    await flush()
    assert.equal(timers.size, 0, 'polling stops once the task finishes')
    logs[0].status = 'running'
    await vm.fetchLogs(true, true)
    props.visible = false
    await flush()
    assert.equal(timers.size, 0, 'closing history stops polling')
  } finally {
    app.unmount()
  }
})
