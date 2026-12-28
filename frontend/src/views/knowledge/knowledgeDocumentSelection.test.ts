import assert from 'node:assert/strict'
import test from 'node:test'
import { collectKnowledgeDocuments } from './knowledgeDocumentSelection'

test('selects unloaded pages and subfolders without assuming the server page size', async () => {
  const pages: number[] = []
  const rows = [{ id: 'root', folder_path: '' }, { id: 'nested', folder_path: 'a/b' }, { id: 'last', folder_path: 'c' }]
  const result = await collectKnowledgeDocuments(async (page, size) => {
    pages.push(page)
    assert.equal(size, 200)
    return { data: rows.slice(page - 1, page), total: 3 }
  }, new AbortController().signal)
  assert.deepEqual(result, rows)
  assert.deepEqual(pages, [1, 2, 3])
})

test('deduplicates documents across pages', async () => {
  const result = await collectKnowledgeDocuments(async page => ({
    data: page === 1 ? [{ id: 'a' }] : [{ id: 'a' }, { id: 'b' }], total: 2,
  }), new AbortController().signal)
  assert.deepEqual(result.map(row => row.id), ['a', 'b'])
})

test('fails visibly if paging stops early instead of silently selecting a partial KB', async () => {
  await assert.rejects(collectKnowledgeDocuments(async page => ({
    data: page === 1 ? [{ id: 'a' }] : [], total: 2,
  }), new AbortController().signal), /incomplete/)
})

test('does not return a partial selection on request failure', async () => {
  await assert.rejects(collectKnowledgeDocuments(async page => {
    if (page === 2) throw new Error('Network failure')
    return { data: [{ id: 'a' }], total: 2 }
  }, new AbortController().signal), /Network failure/)
})

test('cancellation discards an in-flight response and stops paging', async () => {
  const controller = new AbortController()
  let calls = 0
  await assert.rejects(collectKnowledgeDocuments(async () => {
    calls++
    controller.abort()
    return { data: [{ id: 'old-kb' }], total: 2 }
  }, controller.signal), { name: 'AbortError' })
  assert.equal(calls, 1)
})
