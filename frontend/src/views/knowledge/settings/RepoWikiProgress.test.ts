import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import { fileURLToPath } from 'node:url'
import { runInNewContext } from 'node:vm'
import test from 'node:test'
import { compileScript, parse } from '@vue/compiler-sfc'
import ts from 'typescript'
import { createRenderer, h, nextTick, reactive, ref } from 'vue'

test('Wiki progress distinguishes generated drafts, published pages and elapsed time', async () => {
  const require = createRequire(import.meta.url)
  const filename = fileURLToPath(new URL('./RepoWikiProgress.vue', import.meta.url))
  const { descriptor } = parse(readFileSync(filename, 'utf8'), { filename })
  const script = compileScript(descriptor, { id: 'wiki-progress' }).content
    .replace('__expose();', '').replace('return __returned__', '__expose(__returned__); return __returned__')
  const compiled = ts.transpileModule(script, { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 } }).outputText
  let tick: (() => void) | undefined
  let cleared = false
  const exports: any = {}
  runInNewContext(compiled, {
    exports, Date,
    window: { setInterval(fn: () => void) { tick = fn; return 1 }, clearInterval() { cleared = true } },
    require(name: string) {
      if (name === 'vue') return require('vue')
      if (name === 'vue-i18n') return { useI18n: () => ({ t: (v: string) => v }) }
      return { default: {} }
    },
  })
  const log = reactive({ status: 'running', started_at: '2026-01-01T00:00:00Z', finished_at: null as string | null,
    result: { repo_wiki: { stage: 'analyze', progress: { phase: 'page_generation', generated_pages: 3, published_pages: 0 } } } })
  const component = exports.default
  component.render = () => null
  const renderer = createRenderer<any, any>({ createElement: () => ({}), createText: () => ({}), createComment: () => ({}), insert() {}, remove() {}, setElementText() {}, setText() {}, patchProp() {}, parentNode: () => null, nextSibling: () => null })
  const instance = ref<any>()
  const app = renderer.createApp({ render: () => h(component, { log, ref: instance }) })
  app.mount({})
  try {
    assert.equal(instance.value.phase, 'page_generation')
    assert.equal(instance.value.progress.generated_pages, 3)
    assert.equal(instance.value.progress.published_pages, 0)
    assert.equal(instance.value.activeStep, 2)
    log.status = 'failed'
    await nextTick()
    assert.equal(instance.value.phaseLabel, 'datasource.syncError.failedPhase')
    log.status = 'success'
    log.finished_at = '2026-01-01T00:02:03Z'
    log.result.repo_wiki.stage = 'done'
    log.result.repo_wiki.progress.phase = 'done'
    tick!()
    await nextTick()
    assert.equal(instance.value.elapsed, '2:03')
    assert.equal(instance.value.activeStep, 5)
  } finally { app.unmount() }
  assert.equal(cleared, true)
})
