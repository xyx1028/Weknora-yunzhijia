import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import { fileURLToPath } from 'node:url'
import { runInNewContext } from 'node:vm'
import test from 'node:test'
import { compileScript, parse } from '@vue/compiler-sfc'
import ts from 'typescript'
import { createRenderer, h, nextTick, ref } from 'vue'

const require = createRequire(import.meta.url)
const filename = fileURLToPath(new URL('./DataSourceSettings.vue', import.meta.url))
const { descriptor } = parse(readFileSync(filename, 'utf8'), { filename })
const script = compileScript(descriptor, { id: 'datasource-settings-test' }).content
  .replace('__expose();', '')
  .replace('return __returned__', '__expose(__returned__); return __returned__')
const compiled = ts.transpileModule(script, {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
}).outputText

test('sync state keeps polling, hides past errors and prevents repeated submissions', async () => {
  let source: any = {
    id: 'source', type: 'gitlab_wiki', status: 'error', error_message: 'old codewiki error',
    latest_sync_log: { id: 'active', status: 'running' },
  }
  let submitted = 0
  let canceled = 0
  let failList = false
  let finishSubmission: (() => void) | undefined
  const timers = new Map<number, () => void>()
  let timerId = 0
  const exports: any = {}
  runInNewContext(compiled, {
    exports,
    console: { ...console, error() {} },
    window: {
      setTimeout(callback: () => void) { timers.set(++timerId, callback); return timerId },
      clearTimeout(id: number) { timers.delete(id) },
    },
    require(name: string) {
      if (name === 'vue') return require('vue')
      if (name === 'vue-i18n') return { useI18n: () => ({ t: (key: string) => key }) }
      if (name === 'tdesign-vue-next') return { MessagePlugin: { success() {}, error() {} } }
      if (name === '@/stores/auth') return { useAuthStore: () => ({ hasRole: () => true }) }
      if (name === '@/utils/assistantDataChange') return { useAssistantDataChange() {} }
      if (name === '@/composables/useConnectorLabel') return { useConnectorLabel: () => ({ connectorLabel: (v: string) => v }) }
      if (name === '@/utils/cronHumanize') return { humanizeCron: () => '', relativeTime: () => '' }
      if (name === '@/api/datasource') return {
        async listDataSources() {
          if (failList) throw new Error('temporary network failure')
          return { data: [source] }
        },
        triggerSync() { submitted++; return new Promise<void>(resolve => { finishSubmission = resolve }) },
        async cancelSync() {
          canceled++
          source = { ...source, latest_sync_log: { ...source.latest_sync_log, status: 'canceled' } }
        },
      }
      return { default: {} }
    },
  })
  const component = exports.default
  component.render = () => null
  const renderer = createRenderer<any, any>({
    createElement: () => ({}), createText: () => ({}), createComment: () => ({}),
    insert() {}, remove() {}, setElementText() {}, setText() {}, patchProp() {},
    parentNode: () => null, nextSibling: () => null,
  })
  const instance = ref<any>()
  const app = renderer.createApp({ render: () => h(component, { kbId: 'kb', ref: instance }) })
  app.mount({})
  try {
    await new Promise(resolve => setImmediate(resolve))
    await nextTick()
    const vm = instance.value
    assert.equal(vm.scheduleLabel(''), 'datasource.cardSync.manualOnly')
    assert.equal(vm.scheduleLabel('  '), 'datasource.cardSync.manualOnly')
    assert.equal(vm.lastSyncTime({ last_sync_at: null }), 'datasource.cardSync.noSuccess')
    assert.equal(vm.lastSyncStatusLabel({}), 'datasource.cardSync.notStarted')
    assert.equal(vm.displayStatus(source), 'running')
    assert.equal(vm.visibleSyncError(source), '')
    assert.equal(vm.isCancellableRepoWikiSync(source), true)
    await vm.handleCancelSync(source)
    assert.equal(canceled, 1)
    assert.equal(vm.isCancellableRepoWikiSync(source), false)
    source = { ...source, latest_sync_log: { id: 'active', status: 'running' } }
    await vm.loadList(true)
    assert.equal(timers.size, 1)
    await vm.handleSync(source)
    assert.equal(submitted, 0)
    failList = true
    await vm.loadList(true)
    assert.equal(timers.size, 1, 'a temporary request failure must not stop polling')
    failList = false

    source = { ...source, latest_sync_log: { id: 'failed', status: 'failed' } }
    await vm.loadList(true)
    assert.equal(timers.size, 0)
    assert.equal(vm.visibleSyncError(source), 'old codewiki error')
    const pending = vm.handleSync(source)
    await vm.handleSync(source)
    assert.equal(submitted, 1, 'a double click must enqueue once')
    assert.equal(vm.visibleSyncError(source), '')
    source = { ...source, latest_sync_log: { id: 'new-run', status: 'running' } }
    finishSubmission!()
    await pending
    assert.equal(vm.isSyncRunning(source), true)
    assert.equal(timers.size, 1)

    source = { ...source, status: 'active', error_message: '', latest_sync_log: { id: 'new-run', status: 'success' } }
    await vm.loadList(true)
    assert.equal(vm.isSyncRunning(source), false)
    assert.equal(vm.displayStatus(source), 'active')
    assert.equal(vm.visibleSyncError(source), '')
    assert.equal(timers.size, 0)
  } finally {
    app.unmount()
  }
})

test('running source-Wiki cancellation is placed in the overflow menu', () => {
  const template = descriptor.template?.content || ''
  const syncAction = template.indexOf("{{ isSyncRunning(ds) ? t('datasource.logStatus.running') : t('datasource.syncNow') }}")
  const cancelAction = template.indexOf('class="ds-dropdown-cancel-item"')
  assert.ok(syncAction >= 0, 'the existing sync action must remain in the menu')
  assert.ok(cancelAction > syncAction, 'cancel must appear directly after the running sync action')
  assert.ok(template.includes("{{ t('datasource.cancelSync') }}"))
  assert.equal(template.includes('ds-card__action-btn--cancel'), false)
})
