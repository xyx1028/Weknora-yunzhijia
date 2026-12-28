import assert from 'node:assert/strict'
import test from 'node:test'
import { summarizeSyncError } from './syncErrorSummary'

const t = (key: string, params?: Record<string, unknown>) => `${key}${params ? ':' + JSON.stringify(params) : ''}`

test('tracebacks use a short model failure summary while ordinary errors retain their message', () => {
  const traceback = 'analyze stage failed: codewiki: exit status 4: Traceback\nFile "/Users/example/' + 'long/path/'.repeat(300) +
    'client.py", line 42\nopenai.InternalServerError: Error code: 502'
  assert.equal(summarizeSyncError(traceback, t), 'datasource.syncError.modelStatus:{"status":"502"}')
  assert.equal(summarizeSyncError('codewiki: Traceback\nFile "client.py"', t), 'datasource.syncFailed')
  assert.equal(summarizeSyncError('The selected branch does not exist.', t), 'The selected branch does not exist.')
  assert.equal(summarizeSyncError('x'.repeat(500), t).length, 161)
  assert.equal(summarizeSyncError('lookup git.example.com: no such host', t), 'datasource.syncError.dns')
})
