import assert from 'node:assert/strict'
import test from 'node:test'

import {
  DEFAULT_BRANCH,
  DEFAULT_REPOSITORIES,
  DEFAULT_OUTPUT_DIR,
  SYNC_COMMIT_MARKER,
  activeRepositories,
  buildRepoWikiPrompt,
  sanitizeOutputDir,
  extractSyncCommit,
  extractSyncCommits,
  isIncrementalMode,
  matchSyncCommits,
  promptLanguageFromLocale,
  repoSlug,
  repoSlugs,
} from './repoWikiPrompt.ts'

const BACKEND = { url: 'https://git.example.com/team/backend.git', branch: 'release', baseCommit: '' }
const FRONTEND = { url: 'https://git.example.com/team/frontend.git', branch: 'feature_dev', baseCommit: '' }

const OPTIONS = { docLanguage: '中文', outputDir: 'weknora-wiki', language: 'zh' } as const

test('the default repository list is the one the team maintains, with its per-repo branch', () => {
  assert.equal(DEFAULT_BRANCH, 'release')
  assert.deepEqual(DEFAULT_REPOSITORIES.map(r => [r.url, r.branch]), [
    ['https://git.kingdee.com/kwork/manage/kdmanage-backend.git', 'release'],
    ['https://git.kingdee.com/kwork/manage/kdmanage-frontend.git', 'release'],
    ['https://git.kingdee.com/kwork/manage/tmanage-backend.git', 'release'],
    ['https://git.kingdee.com/kwork/manage/tmanage-frontend.git', 'release'],
    ['https://git.kingdee.com/kwork/harness.git', 'release'],
    ['https://git.kingdee.com/kwork/kwork-server.git', 'release'],
    // The CI script repository has no release branch.
    ['https://git.kingdee.com/kwork/kwork-ci-script.git', 'master'],
  ])
  // Repository names must stay unique, otherwise two of them share a document directory.
  const slugs = repoSlugs(DEFAULT_REPOSITORIES.map(r => r.url))
  assert.equal(new Set(slugs).size, slugs.length)
  assert.deepEqual(slugs, [
    'kdmanage-backend', 'kdmanage-frontend', 'tmanage-backend', 'tmanage-frontend',
    'harness', 'kwork-server', 'kwork-ci-script',
  ])
})

test('every configured repository reaches the prompt with its own branch and mode', () => {
  const prompt = buildRepoWikiPrompt({
    ...OPTIONS,
    repositories: [BACKEND, { ...FRONTEND, baseCommit: 'abc1234' }],
  })
  assert.match(prompt, /\| 1 \| https:\/\/git\.example\.com\/team\/backend\.git \| release \| 全量 \| 无 \|/)
  assert.match(prompt, /\| 2 \| https:\/\/git\.example\.com\/team\/frontend\.git \| feature_dev \| 增量 \| abc1234 \|/)
  assert.match(prompt, /扫描下面列出的 2 个代码仓库/)
})

test('rows with no URL are treated as unfilled and never reach the prompt', () => {
  const repositories = [BACKEND, { url: '', branch: 'release', baseCommit: '' }, { url: '   ', branch: 'release', baseCommit: 'abc1234' }]
  assert.equal(activeRepositories({ repositories }).length, 1)
  const prompt = buildRepoWikiPrompt({ ...OPTIONS, repositories })
  assert.ok(!prompt.includes('| 2 |'), 'an empty row must not become a repository entry')
  // The blank row carried a base commit, but an unfilled repository cannot drive the mode.
  assert.equal(isIncrementalMode({ repositories }), false)
  assert.ok(!prompt.includes('git diff --name-status'))
})

test('a single repository keeps the flat layout, several repositories get per-repo directories', () => {
  const single = buildRepoWikiPrompt({ ...OPTIONS, repositories: [BACKEND] })
  assert.match(single, /\| weknora-wiki\/ \|/)
  assert.ok(!single.includes('05-cross-repo.md'), 'cross-repo notes are pointless for one repository')

  const many = buildRepoWikiPrompt({ ...OPTIONS, repositories: [BACKEND, FRONTEND] })
  assert.match(many, /\| weknora-wiki\/backend\/ \|/)
  assert.match(many, /\| weknora-wiki\/frontend\/ \|/)
  assert.match(many, /05-cross-repo\.md/)
  assert.match(many, /逐个仓库处理，不要混着写/)
})

test('one incremental repository switches on the diff rules without hiding the full ones', () => {
  const prompt = buildRepoWikiPrompt({
    ...OPTIONS,
    repositories: [BACKEND, { ...FRONTEND, baseCommit: 'abc1234' }],
  })
  assert.match(prompt, /git diff --name-status <基线提交>\.\.HEAD/)
  assert.match(prompt, /## 6\. 增量仓库的额外规则/)
  assert.match(prompt, /模式为「全量」的仓库按首次生成处理/)
})

test('with no incremental repository the prompt asks for no diff at all', () => {
  const prompt = buildRepoWikiPrompt({ ...OPTIONS, repositories: [BACKEND, FRONTEND] })
  assert.ok(!prompt.includes('git diff --name-status'))
  assert.match(prompt, /## 6\. 为下一次增量做准备/)
})

test('the prompt demands one commit line per repository', () => {
  for (const language of ['zh', 'en'] as const) {
    const prompt = buildRepoWikiPrompt({ ...OPTIONS, language, repositories: [BACKEND, FRONTEND] })
    assert.match(prompt, new RegExp(`${SYNC_COMMIT_MARKER} https://git\\.example\\.com/team/backend\\.git=`))
    assert.match(prompt, new RegExp(`${SYNC_COMMIT_MARKER} https://git\\.example\\.com/team/frontend\\.git=`))
    assert.match(prompt, /weknora_sync:/)
    assert.match(prompt, /repositories:/)
    assert.match(prompt, /git rev-parse HEAD/)
    assert.match(prompt, /doc_id:/)
  }
})

test('an empty repository list still renders a readable prompt with a placeholder row', () => {
  const zh = buildRepoWikiPrompt({ language: 'zh' })
  assert.match(zh, /<仓库名称或地址>/)
  assert.match(zh, new RegExp(`${DEFAULT_OUTPUT_DIR}/`))
  const en = buildRepoWikiPrompt({ language: 'en' })
  assert.match(en, /<repository name or URL>/)
})

test('a blank branch tells the agent to read it from git instead of writing a literal', () => {
  const prompt = buildRepoWikiPrompt({ ...OPTIONS, repositories: [{ ...BACKEND, branch: '' }] })
  assert.match(prompt, /<用 git 读取当前分支>/)
})

test('a trailing slash on the output directory does not double up in paths', () => {
  const prompt = buildRepoWikiPrompt({ ...OPTIONS, outputDir: 'docs/wiki/', repositories: [BACKEND] })
  assert.match(prompt, /docs\/wiki\//)
  assert.ok(!prompt.includes('docs/wiki//'), 'paths must not contain a doubled separator')
})

test('the output directory is stripped of anything that is not a path', () => {
  // It ends up inside a git pathspec the agent is told to run, so quoting and
  // command separators must never survive into the prompt.
  assert.equal(sanitizeOutputDir("wiki'; rm -rf / #"), 'wikirm-rf')
  assert.equal(sanitizeOutputDir('docs//wiki///'), 'docs/wiki')
  assert.equal(sanitizeOutputDir('  /docs/wiki  '), 'docs/wiki')
  assert.equal(sanitizeOutputDir('$(whoami)'), 'whoami')
  assert.equal(sanitizeOutputDir(''), DEFAULT_OUTPUT_DIR)
  assert.equal(sanitizeOutputDir('；；'), DEFAULT_OUTPUT_DIR)
  const prompt = buildRepoWikiPrompt({ ...OPTIONS, outputDir: "wiki'; echo hi", repositories: [BACKEND] })
  assert.ok(!prompt.includes("'; echo"), 'shell metacharacters must not reach the prompt')
})

test('the output directory is created in the workspace, not inside a repository', () => {
  const zh = buildRepoWikiPrompt({ ...OPTIONS, repositories: [BACKEND, FRONTEND] })
  assert.match(zh, /在\*\*当前工作区\*\*下新建 `weknora-wiki\/`（不要写进任何一个仓库目录里）/)
  assert.ok(!zh.includes('仓库根目录'), 'the output must not be described as living in a repository')
  const en = buildRepoWikiPrompt({ ...OPTIONS, language: 'en', repositories: [BACKEND] })
  assert.match(en, /Create `weknora-wiki\/` in the \*\*current workspace\*\* \(not inside any repository\)/)
  assert.ok(!en.includes('repository root'))
})

test('the incremental diff covers the repository as-is', () => {
  const prompt = buildRepoWikiPrompt({ ...OPTIONS, repositories: [{ ...BACKEND, baseCommit: 'abc1234' }] })
  // Nothing to exclude now that the generated documents live outside the repository.
  assert.match(prompt, /git diff --name-status <基线提交>\.\.HEAD\n/)
  assert.ok(!prompt.includes(':(exclude)'))
})

test('the prompt tells the agent to switch to the listed branch first', () => {
  const zh = buildRepoWikiPrompt({ ...OPTIONS, repositories: [{ ...BACKEND, branch: 'master' }] })
  assert.match(zh, /\| master \| 全量 \|/, 'the table carries the branch this repository actually uses')
  assert.match(zh, /当前分支和上表不一致时，先切到上表指定的分支再分析/)
  assert.match(zh, /git checkout <上表里该仓库的分支>/)
  // A dirty working copy must stop the run instead of being wiped.
  assert.match(zh, /不要强行 stash 或丢弃/)

  const en = buildRepoWikiPrompt({ ...OPTIONS, language: 'en', repositories: [BACKEND] })
  assert.match(en, /switch to the one in the table before analysing/)
  assert.match(en, /git checkout <the branch listed for that repository>/)
  assert.match(en, /do not stash or discard anything/)
})

test('the prompt pins the content focus to the modules this team owns', () => {
  const zh = buildRepoWikiPrompt({ ...OPTIONS, repositories: [BACKEND] })
  assert.match(zh, /## 2\. 内容聚焦：工具组负责的模块/)
  for (const module of ['智能体', '技能', 'MCP 与 MCPApp（业务组件）', '工作流', '内置工具与连接器', 'CI/CD 与资源导入', '跨模块公共机制']) {
    assert.ok(zh.includes(`| ${module} |`), `${module} missing from the focus table`)
  }
  // Focus must not turn into invention: the "only what the sources contain" guard stays.
  assert.match(zh, /只写资料里真实存在的部分/)
  assert.match(zh, /解决什么问题 → 2\. 谁会使用/)
  assert.match(zh, /凭证与敏感配置一律用脱敏值/)

  const en = buildRepoWikiPrompt({ ...OPTIONS, language: 'en', repositories: [BACKEND] })
  assert.match(en, /## 2\. What to focus on: the modules this team owns/)
  assert.match(en, /only what the sources actually contain/)
  assert.match(en, /Redact credentials and[\s]+sensitive configuration/)
})

test('the prompt never claims WeKnora consumes the front matter', () => {
  for (const language of ['zh', 'en'] as const) {
    const prompt = buildRepoWikiPrompt({ ...OPTIONS, language, repositories: [{ ...BACKEND, baseCommit: 'abc1234' }] })
    // The backend does not parse front matter on ingest, so the prompt must not
    // promise that doc_id or status drive anything inside WeKnora.
    assert.ok(!/WeKnora 靠它判断/.test(prompt))
    assert.ok(!/WeKnora uses it to recognise/.test(prompt))
    assert.ok(!/WeKnora 下线对应 Wiki 页/.test(prompt))
    assert.ok(!/WeKnora can retire the wiki page/.test(prompt))
  }
})

test('the metadata file is specified as a txt the user can paste straight back', () => {
  const repositories = [BACKEND, { ...FRONTEND, baseCommit: 'abc1234' }]
  const zh = buildRepoWikiPrompt({ ...OPTIONS, repositories })
  assert.match(zh, /## 7\. 结束时写出元数据文件/)
  assert.match(zh, /weknora-wiki\/sync-metadata\.txt/)
  assert.match(zh, /纯文本 UTF-8，不要加 Markdown 代码围栏/)
  // One marker line per repository, so the panel can match each commit to its row.
  for (const repository of repositories) {
    assert.ok(zh.includes(`${SYNC_COMMIT_MARKER} ${repository.url}=`), `${repository.url} has no marker line`)
  }
  assert.match(zh, /changed: \[本次新增或重写的文档相对路径/)
  assert.match(zh, /按\*\*内容\*\*去重、不认\n文件名/)

  const en = buildRepoWikiPrompt({ ...OPTIONS, language: 'en', repositories })
  assert.match(en, /## 7\. Write the metadata file when you finish/)
  assert.match(en, /weknora-wiki\/sync-metadata\.txt/)
  assert.match(en, /changed: \[relative paths added or rewritten/)
})

test('the agent must verify the metadata file before handing it over', () => {
  const zh = buildRepoWikiPrompt({ ...OPTIONS, repositories: [BACKEND, FRONTEND] })
  assert.match(zh, /### 写完后必须逐条自检/)
  // The checks that keep the file parseable: one line per repo, verbatim URL, real 40-hex shas.
  assert.match(zh, /正好等于上表的仓库数（2 个）/)
  assert.match(zh, /逐字一致/)
  assert.match(zh, /40 位小写十六进制/)
  assert.match(zh, /没有残留的 `<\.\.\.>` 占位符/)
  assert.match(zh, /任何一条不成立就先修好文件/)

  const en = buildRepoWikiPrompt({ ...OPTIONS, language: 'en', repositories: [BACKEND, FRONTEND] })
  assert.match(en, /### Check the file before you hand it over/)
  assert.match(en, /exactly as many `WEKNORA_SYNC_COMMIT` lines as repositories in the table\n\s+\(2\)/)
  assert.match(en, /40 lowercase hex characters/)
  assert.match(en, /No `<\.\.\.>` placeholder is left/)
})

test('a blank document language falls back to a language name, not a locale code', () => {
  assert.match(buildRepoWikiPrompt({ repositories: [BACKEND], language: 'zh' }), /使用 \*\*中文\*\* 撰写/)
  assert.match(buildRepoWikiPrompt({ repositories: [BACKEND], language: 'en' }), /prose in \*\*English\*\*/)
})

test('slugs come from the repository name and survive URL decoration', () => {
  assert.equal(repoSlug('https://git.example.com/team/backend.git'), 'backend')
  assert.equal(repoSlug('git@git.example.com:team/Backend.git'), 'backend')
  assert.equal(repoSlug('team/my repo'), 'my-repo')
  assert.equal(repoSlug('https://git.example.com/team/backend/'), 'backend')
  assert.equal(repoSlug(''), 'repo')
})

test('repositories sharing a name get distinct directories', () => {
  const slugs = repoSlugs([
    'https://git.example.com/alpha/backend.git',
    'https://git.example.com/beta/backend.git',
    'https://git.example.com/team/frontend.git',
  ])
  assert.deepEqual(slugs, ['alpha-backend', 'beta-backend', 'frontend'])
  assert.equal(new Set(slugs).size, slugs.length)
  // Identical URLs cannot be disambiguated by path, so fall back to a counter.
  assert.deepEqual(repoSlugs(['team/backend', 'team/backend']), ['team-backend', 'team-backend-2'])
})

test('the per-repository commit lines are parsed back out of the agent reply', () => {
  const reply = [
    'All done.',
    `${SYNC_COMMIT_MARKER} https://git.example.com/team/backend.git=A1B2C3D4E5F6A7B8C9D0E1F2A3B4C5D6E7F8A9B0`,
    `${SYNC_COMMIT_MARKER} https://git.example.com/team/frontend.git=9f8e7d6`,
  ].join('\n')
  assert.deepEqual(extractSyncCommits(reply), [
    { repo: 'https://git.example.com/team/backend.git', commit: 'a1b2c3d4e5f6a7b8c9d0e1f2a3b4c5d6e7f8a9b0' },
    { repo: 'https://git.example.com/team/frontend.git', commit: '9f8e7d6' },
  ])
})

test('the sync block and the single-repository shorthand are both understood', () => {
  const block = [
    'weknora_sync:',
    '  repositories:',
    '    - repo: team/backend',
    '      commit: 1111111',
    '    - repo: team/frontend',
    '      commit: 2222222',
  ].join('\n')
  assert.deepEqual(extractSyncCommits(block), [
    { repo: 'team/backend', commit: '1111111' },
    { repo: 'team/frontend', commit: '2222222' },
  ])
  assert.equal(extractSyncCommit(`${SYNC_COMMIT_MARKER}=9f8e7d6`), '9f8e7d6')
  // An over-long hex blob is rejected rather than silently cut down to 40 chars.
  assert.deepEqual(extractSyncCommits(`${SYNC_COMMIT_MARKER}=${'a'.repeat(64)}`), [])
  assert.deepEqual(extractSyncCommits(`${SYNC_COMMIT_MARKER}=abc123`), [], 'too short to be a sha')
  assert.deepEqual(extractSyncCommits('no sha here'), [])
  assert.deepEqual(extractSyncCommits(''), [])
  assert.deepEqual(extractSyncCommits(undefined), [])
})

test('a repository reported twice keeps the later commit', () => {
  const reply = `${SYNC_COMMIT_MARKER} team/backend=1111111\n${SYNC_COMMIT_MARKER} team/backend=2222222`
  assert.deepEqual(extractSyncCommits(reply), [{ repo: 'team/backend', commit: '2222222' }])
})

test('reported commits are matched to the configured rows however the agent names them', () => {
  const repositories = [BACKEND, FRONTEND]
  const matched = matchSyncCommits(repositories, extractSyncCommits([
    // Bare name, group/name and full URL all identify the same repository.
    `${SYNC_COMMIT_MARKER} frontend=2222222`,
    `${SYNC_COMMIT_MARKER} https://git.example.com/team/backend.git=1111111`,
  ].join('\n')))
  assert.equal(matched.get(0), '1111111')
  assert.equal(matched.get(1), '2222222')
})

test('an unlabelled commit only lands when exactly one repository could own it', () => {
  const single = matchSyncCommits([BACKEND], extractSyncCommits(`${SYNC_COMMIT_MARKER}=1111111`))
  assert.equal(single.get(0), '1111111')

  // Two candidates and no label: refuse to guess which repository it belongs to.
  const ambiguous = matchSyncCommits([BACKEND, FRONTEND], extractSyncCommits(`${SYNC_COMMIT_MARKER}=1111111`))
  assert.equal(ambiguous.size, 0)

  // Labelled commits still fill their own row, and the leftover row stays untouched.
  const partial = matchSyncCommits([BACKEND, FRONTEND], extractSyncCommits(`${SYNC_COMMIT_MARKER} backend=1111111`))
  assert.deepEqual([...partial.entries()], [[0, '1111111']])
})

test('an unknown repository name is reported but matched to nothing', () => {
  const matched = matchSyncCommits([BACKEND], extractSyncCommits(`${SYNC_COMMIT_MARKER} team/unrelated=1111111`))
  assert.equal(matched.size, 0)
})
