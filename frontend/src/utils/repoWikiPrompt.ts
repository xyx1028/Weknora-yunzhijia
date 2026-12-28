/**
 * 「代码仓库 Wiki 提示词」生成器。
 *
 * 背景：内置的 GitLab 源码 Wiki 连接器由 WeKnora 自己调模型逐模块分析，
 * 速度受模型吞吐限制，大仓库常常跑几十分钟甚至失败。另一条更快的路径是
 * 让使用者把提示词复制到自己手边的编码 Agent（Claude Code / Cursor /
 * Codex 等）里，由它在本地扫描代码并产出 Markdown，再把 Markdown 导入
 * 知识库，让 WeKnora 只负责抽取 Wiki 与知识图谱。
 *
 * 这个模块只做一件事：把界面上的仓库清单与几个选项拼成一段结构化提示词。
 * 没有副作用、不读时钟（generated_at 由 Agent 运行时自己填），因此输出
 * 可以直接断言。
 *
 * 提示词正文为什么不走 i18n：它是交给模型的「数据产物」而不是界面文案，
 * 一百多行文本翻六种语言既难保质量，也会让 localeKeyAudit 里多出大量
 * 永远没人读的 key。这里只保留中文 / 英文两套正文（中文使用者要能逐条
 * 审阅提示词，英文覆盖其余 locale 与大多数编码 Agent 的母语），而产出
 * 文档本身的语言由 docLanguage 单独控制。
 */

export type RepoWikiPromptLanguage = 'zh' | 'en'

export interface RepoWikiRepository {
  /** 仓库地址或 group/name 形式的路径。 */
  url: string
  /** 分支名。 */
  branch: string
  /** 该仓库的基线提交：留空=全量生成，填了=基于该提交做增量。 */
  baseCommit: string
}

export interface RepoWikiPromptOptions {
  /** 要分析的仓库清单；一次生成可以覆盖多个仓库。 */
  repositories?: RepoWikiRepository[]
  /** 产出文档使用的自然语言，直接写进提示词。 */
  docLanguage?: string
  /** 产出目录：在当前工作区下新建，不写进任何一个仓库里。 */
  outputDir?: string
  /** 使用者补充的额外要求，原样附在提示词末尾的专门小节里。 */
  extraInstructions?: string
  /** 提示词正文语言。 */
  language?: RepoWikiPromptLanguage
}

export const DEFAULT_OUTPUT_DIR = 'weknora-wiki'
/** 文档语言留空时的兜底：必须是人读的语言名，直接写进「使用 X 撰写」那句话。 */
export const DEFAULT_DOC_LANGUAGE: Record<RepoWikiPromptLanguage, string> = { zh: '中文', en: 'English' }

/** 大多数仓库的主干分支；kwork-ci-script 是例外，见 DEFAULT_REPOSITORIES。 */
export const DEFAULT_BRANCH = 'release'

/**
 * 固定分析的仓库清单（工具组当前在维护的几个仓库）与各自的分支。
 * 界面上不提供配置入口，要增删仓库或改分支就改这里。
 */
export const DEFAULT_REPOSITORIES: ReadonlyArray<{ url: string; branch: string }> = [
  { url: 'https://git.kingdee.com/kwork/manage/kdmanage-backend.git', branch: DEFAULT_BRANCH },
  { url: 'https://git.kingdee.com/kwork/manage/kdmanage-frontend.git', branch: DEFAULT_BRANCH },
  { url: 'https://git.kingdee.com/kwork/manage/tmanage-backend.git', branch: DEFAULT_BRANCH },
  { url: 'https://git.kingdee.com/kwork/manage/tmanage-frontend.git', branch: DEFAULT_BRANCH },
  { url: 'https://git.kingdee.com/kwork/harness.git', branch: DEFAULT_BRANCH },
  { url: 'https://git.kingdee.com/kwork/kwork-server.git', branch: DEFAULT_BRANCH },
  // CI 脚本仓库没有 release 分支，主干就是 master。
  { url: 'https://git.kingdee.com/kwork/kwork-ci-script.git', branch: 'master' },
]

/** 提交号回传标记：Agent 必须为每个仓库按这个格式打印 HEAD。 */
export const SYNC_COMMIT_MARKER = 'WEKNORA_SYNC_COMMIT'

/** 元数据文件名（落在输出目录下）：整份粘回面板即可记录各仓库的提交号。 */
export const SYNC_METADATA_FILE = 'sync-metadata.txt'

/** 中文正文覆盖 zh-CN / zh-TW，其余 locale 用英文。 */
export function promptLanguageFromLocale(locale: string | undefined | null): RepoWikiPromptLanguage {
  return String(locale || '').toLowerCase().startsWith('zh') ? 'zh' : 'en'
}

/** 填了地址的仓库才算数：空行在界面上是「待填」，不该进提示词。 */
export function activeRepositories(options: RepoWikiPromptOptions): RepoWikiRepository[] {
  return (options.repositories || []).filter(repository => (repository.url || '').trim())
}

/** 只要有任意一个仓库给了基线提交，这次生成就包含增量部分。 */
export function isIncrementalMode(options: RepoWikiPromptOptions): boolean {
  return activeRepositories(options).some(repository => (repository.baseCommit || '').trim())
}

/**
 * 从仓库地址取一个稳定的目录名：去掉协议、尾部 .git 和查询串，取最后一段。
 * 文档路径和 doc_id 都用它做前缀，所以必须对同一个地址恒定。
 */
export function repoSlug(url: string): string {
  const cleaned = String(url || '')
    .trim()
    .replace(/[?#].*$/, '')
    .replace(/\.git$/i, '')
    .replace(/\/+$/, '')
  const segments = cleaned.split(/[/:]/).filter(Boolean)
  const last = segments[segments.length - 1] || ''
  const slug = last.toLowerCase().replace(/[^a-z0-9._-]+/g, '-').replace(/^-+|-+$/g, '')
  return slug || 'repo'
}

/**
 * 多个仓库可能重名（group 不同但仓库名相同），文档目录撞了会互相覆盖，
 * 所以重名时往前多取一段路径，仍然重复就加序号兜底。
 */
export function repoSlugs(urls: string[]): string[] {
  const counts = new Map<string, number>()
  const base = urls.map(repoSlug)
  for (const slug of base) counts.set(slug, (counts.get(slug) || 0) + 1)

  const used = new Set<string>()
  return base.map((slug, index) => {
    let candidate = slug
    if ((counts.get(slug) || 0) > 1) {
      const segments = String(urls[index] || '')
        .trim()
        .replace(/[?#].*$/, '')
        .replace(/\.git$/i, '')
        .replace(/\/+$/, '')
        .split(/[/:]/)
        .filter(Boolean)
      const parent = segments[segments.length - 2]
      if (parent) candidate = `${repoSlug(parent)}-${slug}`
    }
    let unique = candidate
    let suffix = 2
    while (used.has(unique)) unique = `${candidate}-${suffix++}`
    used.add(unique)
    return unique
  })
}

export interface SyncCommitHandback {
  /** Agent 报出的仓库标识；单仓库的简写形式下为空。 */
  repo: string
  commit: string
  /** 下面这些只在元数据文件里有 weknora_sync 明细块时才有值。 */
  branch?: string
  baseCommit?: string
  mode?: string
  documents?: number
  changed?: string[]
}

export interface SyncMetadata {
  /** 文件头 `# generated_at:` 或明细块里的生成时间。 */
  generatedAt: string
  entries: SyncCommitHandback[]
}

function mergeEntry(into: SyncCommitHandback, from: Partial<SyncCommitHandback>) {
  if (from.commit) into.commit = from.commit
  if (from.branch) into.branch = from.branch
  if (from.baseCommit !== undefined) into.baseCommit = from.baseCommit
  if (from.mode) into.mode = from.mode
  if (from.documents !== undefined) into.documents = from.documents
  if (from.changed) into.changed = from.changed
}

/**
 * 解析 Agent 写出的 sync-metadata.txt（或它结尾输出的同一段内容）。
 *
 * 认这几种写法：
 *   WEKNORA_SYNC_COMMIT <repo>=<sha>   每仓库一行，提示词要求的格式
 *   WEKNORA_SYNC_COMMIT=<sha>          单仓库简写
 *   weknora_sync 明细块                 repo / branch / commit / base_commit / mode /
 *                                      documents / changed 分行写，按 repo 归组
 * 两部分都在时按仓库合并：标记行给 sha，明细块补齐其余字段。
 */
export function extractSyncMetadata(text: string | undefined | null): SyncMetadata {
  const source = String(text || '')
  const byRepo = new Map<string, SyncCommitHandback>()
  const order: string[] = []
  let generatedAt = ''

  const take = (repo: string): SyncCommitHandback => {
    const existing = byRepo.get(repo)
    if (existing) return existing
    const created: SyncCommitHandback = { repo, commit: '' }
    byRepo.set(repo, created)
    order.push(repo)
    return created
  }

  // 仓库标识允许带协议和冒号（完整 URL），所以只能靠 '=' 当分隔符；
  // 单仓库简写 MARKER=<sha> / MARKER: <sha> 没有标识，整段标识可选。
  const marker = new RegExp(`${SYNC_COMMIT_MARKER}[ \\t]*(?:\\[([^\\]]*)\\][ \\t]*)?(?:([^\\s=]+)[ \\t]*)?[=:][ \\t]*([0-9a-f]{7,40})(?![0-9a-f])`, 'gi')
  for (const match of source.matchAll(marker)) {
    mergeEntry(take((match[1] || match[2] || '').trim()), { commit: match[3].toLowerCase() })
  }

  // 明细块：字段分行写，就近归到上一个 repo: 下面。
  let currentRepo: string | null = null
  for (const line of source.split(/\r?\n/)) {
    const generated = line.match(/^\s*#?\s*generated_at:\s*(.+?)\s*$/i)
    if (generated && !generatedAt) {
      generatedAt = generated[1].replace(/^["']|["']$/g, '')
      continue
    }
    const repoLine = line.match(/^\s*(?:-\s*)?repo:\s*(.+?)\s*$/i)
    if (repoLine) {
      currentRepo = repoLine[1].replace(/^["']|["']$/g, '')
      take(currentRepo)
      continue
    }
    if (!currentRepo) continue
    // 注释行（模板里「同样的 branch(...) / commit ...」那种）不是字段值。
    if (/^\s*#/.test(line)) continue

    const field = line.match(/^\s*(branch|commit|base_commit|mode|documents|changed):\s*(.*?)\s*$/i)
    if (!field) continue
    const value = field[2].replace(/^["']|["']$/g, '')
    switch (field[1].toLowerCase()) {
      case 'commit':
        if (/^[0-9a-f]{7,40}$/i.test(value)) mergeEntry(take(currentRepo), { commit: value.toLowerCase() })
        break
      case 'branch':
        mergeEntry(take(currentRepo), { branch: value })
        break
      case 'base_commit':
        mergeEntry(take(currentRepo), { baseCommit: value })
        break
      case 'mode':
        mergeEntry(take(currentRepo), { mode: value })
        break
      case 'documents': {
        const count = Number(value)
        if (Number.isFinite(count)) mergeEntry(take(currentRepo), { documents: count })
        break
      }
      case 'changed': {
        const items = value
          .replace(/^\[|\]$/g, '')
          .split(',')
          .map(item => item.trim().replace(/^["']|["']$/g, ''))
          .filter(Boolean)
        if (items.length) mergeEntry(take(currentRepo), { changed: items })
        break
      }
    }
  }

  // 没有 sha 的条目是解析噪音（例如只出现在注释里的 repo），丢掉。
  const entries = order
    .map(repo => byRepo.get(repo)!)
    .filter(entry => entry.commit)
  return { generatedAt, entries }
}

/** 只要仓库与 sha 的对应关系时用这个；匹配仓库行用的就是它。 */
export function extractSyncCommits(text: string | undefined | null): SyncCommitHandback[] {
  return extractSyncMetadata(text).entries
}

/** 单仓库场景的便捷读法：取第一个识别到的 sha。 */
export function extractSyncCommit(text: string | undefined | null): string {
  return extractSyncCommits(text)[0]?.commit || ''
}

/**
 * 把回传的 sha 对上界面里配置的仓库。Agent 报的标识可能是全地址、
 * group/name 或裸仓库名，所以先按 slug 对，再退回「只有一个仓库 / 只有
 * 一个 sha」的情况直接套用。返回仓库下标到 sha 的映射。
 */
export function matchSyncCommits(
  repositories: RepoWikiRepository[],
  handbacks: SyncCommitHandback[],
): Map<number, string> {
  const matched = new Map<number, string>()
  const slugs = repositories.map(repository => repoSlug(repository.url))

  for (const entry of handbacks) {
    if (!entry.commit) continue
    if (!entry.repo) continue
    const wanted = repoSlug(entry.repo)
    const index = slugs.findIndex((slug, i) => slug === wanted && !matched.has(i))
    if (index >= 0) matched.set(index, entry.commit)
  }

  // 没有标识的简写形式：只有在不会产生歧义时才落到某个仓库上。
  const unlabelled = handbacks.filter(entry => entry.commit && !entry.repo)
  if (unlabelled.length === 1) {
    const candidates = repositories
      .map((repository, index) => ({ index, url: (repository.url || '').trim() }))
      .filter(item => item.url && !matched.has(item.index))
    if (candidates.length === 1) matched.set(candidates[0].index, unlabelled[0].commit)
  }

  return matched
}

/**
 * 输出目录会被拼进提示词里让 Agent 执行的 git pathspec，所以只保留路径字符，
 * 引号、分号、$ 之类一律去掉 —— 这个字段可以手输，也可能从 localStorage 恢复。
 */
export function sanitizeOutputDir(value: string | undefined): string {
  const cleaned = String(value || '')
    .trim()
    .replace(/[^A-Za-z0-9._/-]+/g, '')
    .replace(/\/{2,}/g, '/')
    .replace(/^\/+|\/+$/g, '')
  return cleaned || DEFAULT_OUTPUT_DIR
}

function fallback(value: string | undefined, placeholder: string): string {
  const trimmed = (value || '').trim()
  return trimmed || placeholder
}

interface ResolvedRepo {
  url: string
  branch: string
  baseCommit: string
  slug: string
  incremental: boolean
}

interface Resolved {
  repos: ResolvedRepo[]
  multi: boolean
  anyIncremental: boolean
  docLanguage: string
  outputDir: string
  extra: string
}

function resolve(options: RepoWikiPromptOptions, lang: RepoWikiPromptLanguage): Resolved {
  const zh = lang === 'zh'
  const active = activeRepositories(options)
  // 一个仓库都没填时仍要产出可读的提示词，用占位撑住表格，避免空表。
  const entries: RepoWikiRepository[] = active.length
    ? active
    : [{ url: zh ? '<仓库名称或地址>' : '<repository name or URL>', branch: DEFAULT_BRANCH, baseCommit: '' }]
  const slugs = repoSlugs(entries.map(entry => entry.url))

  const repos: ResolvedRepo[] = entries.map((entry, index) => {
    const baseCommit = (entry.baseCommit || '').trim()
    return {
      url: entry.url.trim(),
      // 分支留空不是错误：提示词第 1 步本来就要 Agent 用 git 读一次。
      branch: fallback(entry.branch, zh ? '<用 git 读取当前分支>' : '<read the current branch with git>'),
      baseCommit,
      slug: slugs[index],
      incremental: baseCommit.length > 0,
    }
  })

  return {
    repos,
    multi: repos.length > 1,
    anyIncremental: repos.some(repo => repo.incremental),
    docLanguage: fallback(options.docLanguage, DEFAULT_DOC_LANGUAGE[lang]),
    outputDir: sanitizeOutputDir(options.outputDir),
    extra: (options.extraInstructions || '').trim(),
  }
}

const DOC_PLAN = [
  { file: '00-index.md', zh: '本仓库总览与文档导航', en: 'Repository overview and document index' },
  { file: '10-architecture.md', zh: '整体架构、分层与模块边界', en: 'Architecture, layering and module boundaries' },
  { file: '20-modules/<module>.md', zh: '每个业务模块一篇（见第 2 节的模块清单）：职责、入口、配置、核心流程、依赖', en: 'One file per business module (see section 2): responsibility, entries, configuration, core flow, dependencies' },
  { file: '30-data-model.md', zh: '数据模型、表结构、持久化与迁移', en: 'Data model, schema, persistence and migrations' },
  { file: '40-interfaces.md', zh: '对外接口：HTTP/RPC 路由、CLI、事件与消息', en: 'External interfaces: HTTP/RPC routes, CLI, events and messages' },
  { file: '50-workflows.md', zh: '关键业务流程的端到端链路（用 mermaid 时序图）', en: 'End-to-end flows for key use cases (mermaid sequence diagrams)' },
  { file: '60-config-ops.md', zh: '配置项、环境变量、构建与部署、运维注意事项', en: 'Configuration, environment variables, build and deploy, operational notes' },
  { file: '99-changelog.md', zh: '每次生成追加一节变更记录', en: 'Append one section per generation run' },
]

function docPlanBlock(r: Resolved, lang: RepoWikiPromptLanguage): string {
  const zh = lang === 'zh'
  const indent = r.multi ? '    ' : '  '
  // 注释统一对齐到最长那行，否则多仓库时缩进差一级看起来像没对齐。
  const width = Math.max(
    ...DOC_PLAN.map(item => item.file.length + indent.length),
    ...(r.multi ? r.repos.map(repo => repo.slug.length + 3) : [0]),
    18,
  )
  const row = (text: string, comment: string) => `${text}${' '.repeat(Math.max(2, width - text.length + 2))}# ${comment}`
  const plan = DOC_PLAN.map(item => row(`${indent}${item.file}`, zh ? item.zh : item.en))

  if (!r.multi) return [`${r.outputDir}/`, ...plan].join('\n')

  const sameShape = zh ? '结构与上面的仓库相同' : 'same structure as the repository above'
  const lines = [`${r.outputDir}/`]
  lines.push(row('  00-index.md', zh ? '全部仓库的总入口，列出每个仓库及其文档路径' : 'Top-level entry listing every repository and its documents'))
  lines.push(row('  05-cross-repo.md', zh ? '仓库之间的调用关系、共享契约与数据流' : 'Cross-repository calls, shared contracts and data flow'))
  r.repos.forEach((repo, index) => {
    lines.push(row(`  ${repo.slug}/`, index === 0 ? repo.url : `${repo.url}　${sameShape}`))
    // 文档规划只在第一个仓库下面展开一次，其余仓库同构，重复八行只会变成噪音。
    if (index === 0) lines.push(...plan)
  })
  return lines.join('\n')
}

function repoTable(r: Resolved, lang: RepoWikiPromptLanguage): string {
  const zh = lang === 'zh'
  const header = zh
    ? ['#', '仓库', '分支', '模式', '基线提交', '文档目录']
    : ['#', 'Repository', 'Branch', 'Mode', 'Base commit', 'Document directory']
  const rows = r.repos.map((repo, index) => [
    String(index + 1),
    repo.url,
    repo.branch,
    repo.incremental ? (zh ? '增量' : 'incremental') : (zh ? '全量' : 'full'),
    repo.baseCommit || (zh ? '无' : 'none'),
    r.multi ? `${r.outputDir}/${repo.slug}/` : `${r.outputDir}/`,
  ])
  return [
    `| ${header.join(' | ')} |`,
    `| ${header.map(() => '---').join(' | ')} |`,
    ...rows.map(row => `| ${row.join(' | ')} |`),
  ].join('\n')
}

function frontMatterBlock(r: Resolved, lang: RepoWikiPromptLanguage): string {
  const zh = lang === 'zh'
  const c = (zhText: string, enText: string) => (zh ? zhText : enText)
  return [
    '```yaml',
    '---',
    `doc_id: ${c('<仓库 slug>/<文档 slug>，同一篇文档跨次生成必须保持一致', '<repo slug>/<document slug>, must stay identical across runs')}`,
    `title: ${c('<文档标题>', '<document title>')}`,
    `repo: ${c('<该文档所属仓库的地址，照抄上表>', '<repository of this document, copied from the table above>')}`,
    `repo_slug: ${c('<上表里的文档目录名>', '<document directory name from the table above>')}`,
    `branch: ${c('<该仓库的分支>', '<branch of that repository>')}`,
    `commit: ${c('<第 1 步读到的该仓库 HEAD 完整 sha>', '<full HEAD sha of that repository, read in step 1>')}`,
    `base_commit: ${c('<该仓库的基线提交，全量生成留空字符串>', '<base commit of that repository, empty string for a full run>')}`,
    `generated_at: ${c('<生成时刻，ISO 8601>', '<generation time, ISO 8601>')}`,
    `scope: ${c('[本文档覆盖的仓库内相对路径, ...]', '[repository-relative paths covered by this document, ...]')}`,
    `status: ${'new | updated | unchanged | removed'}`,
    '---',
    '```',
  ].join('\n')
}

/**
 * 元数据文件的模板。前半截是每仓库一行的提交号（使用者整份粘回面板就能被解析），
 * 后半截是给人看的明细。注释行以 # 开头，面板的解析器会忽略。
 */
function metadataFileBlock(r: Resolved, lang: RepoWikiPromptLanguage): string {
  const zh = lang === 'zh'
  const lines = ['```text']
  lines.push(zh ? '# WeKnora Wiki 同步元数据' : '# WeKnora wiki sync metadata')
  lines.push('# generated_at: <ISO 8601>')
  lines.push(`# mode: ${r.repos.every(repo => repo.incremental) ? 'incremental' : r.anyIncremental ? 'mixed' : 'full'}`)
  lines.push(zh
    ? '# 用法：整份复制，粘贴到 WeKnora 的「元数据与版本记录」，再点「记录提交号」'
    : '# Usage: copy this whole file into WeKnora\'s metadata box, then click "Record commits"')
  for (const repo of r.repos) {
    lines.push(`${SYNC_COMMIT_MARKER} ${repo.url}=${zh ? `<${repo.slug} 的 HEAD 完整 sha>` : `<full HEAD sha of ${repo.slug}>`}`)
  }
  lines.push('')
  lines.push('weknora_sync:')
  lines.push('  repositories:')
  // 明细块只展开第一个仓库，其余用一行注释交代「同样七个字段各写一段」：
  // 七个仓库全展开要五十行，提示词会被这段模板撑爆，对模型也没有额外信息。
  const [first, ...rest] = r.repos
  lines.push(`    - repo: ${first.url}`)
  lines.push(`      branch: ${first.branch}`)
  lines.push(`      commit: ${zh ? '<该仓库 HEAD 完整 sha，与上面同一行的值一致>' : '<full HEAD sha, identical to the line above>'}`)
  lines.push(`      base_commit: ${first.baseCommit || '""'}`)
  lines.push(`      mode: ${first.incremental ? 'incremental' : 'full'}`)
  lines.push(`      documents: ${zh ? '<本次为该仓库写入的文档数>' : '<documents written for this repository>'}`)
  lines.push(`      changed: ${zh ? '[本次新增或重写的文档相对路径, ...]' : '[relative paths added or rewritten in this run, ...]'}`)
  for (const repo of rest) {
    lines.push(`    - repo: ${repo.url}`)
    lines.push(zh
      ? `      # 同样的 branch(${repo.branch}) / commit / base_commit(${repo.baseCommit || '""'}) / mode(${repo.incremental ? 'incremental' : 'full'}) / documents / changed 六个字段`
      : `      # same six fields: branch(${repo.branch}) / commit / base_commit(${repo.baseCommit || '""'}) / mode(${repo.incremental ? 'incremental' : 'full'}) / documents / changed`)
  }
  lines.push('```')
  return lines.join('\n')
}

function buildZh(r: Resolved): string {
  const sections: string[] = []


  sections.push(`# 任务：扫描代码仓库，生成 WeKnora Wiki 源文档

你是代码分析助手。请扫描下面列出的${r.repos.length > 1 ? ` ${r.repos.length} 个` : ''}代码仓库，产出一套结构化的 Markdown 文档。
这些 Markdown 会被导入 WeKnora 知识库，由 WeKnora 负责抽取 Wiki 页面与知识图谱，
因此你的目标是**写准确、可定位、结构稳定的事实性文档**，不是写推广文案。`)

  sections.push(`## 0. 本次要分析的仓库

${repoTable(r, 'zh')}

文档语言：${r.docLanguage}　|　输出目录：当前工作区下新建的 \`${r.outputDir}/\`${r.multi ? '（按上表的文档目录分仓库存放）' : ''}

${r.multi
    ? `逐个仓库处理，不要混着写。每个仓库的 git 命令都必须在该仓库自己的工作副本里执行。
如果某个仓库不在当前工作区，先问使用者要路径，**不要猜，也不要跳过**。`
    : '所有 git 命令都在该仓库的工作副本里执行。'}`)

  sections.push(`## 1. 动手前先读 git

${r.multi ? '对上表里的每一个仓库，在它自己的工作副本里' : '在该仓库的工作副本里'}执行并记下结果，后面每个文档的 front matter 都要用：

\`\`\`bash
git rev-parse --abbrev-ref HEAD    # 当前分支，与上表核对
git rev-parse HEAD                 # 完整 sha，记为该仓库的 HEAD_SHA
git log -1 --format=%cI            # HEAD 的提交时间
\`\`\`

**当前分支和上表不一致时，先切到上表指定的分支再分析**（各仓库的分支不同，
\`kwork-ci-script\` 是 \`master\`，其余是 \`release\`）：

\`\`\`bash
git fetch --all --prune
git checkout <上表里该仓库的分支>
\`\`\`

切完之后重新读一遍上面三条命令，HEAD_SHA 以切换后的为准。如果工作副本有未提交改动导致
切不过去，**不要强行 stash 或丢弃**，停下来告诉使用者。
${r.anyIncremental
    ? `
上表里**模式为「增量」**的仓库，先算出改动面再决定重写哪些文档。下面命令里的
\`<基线提交>\` 换成上表中**该仓库那一行**的基线提交，不同仓库的基线不一样，不要混用：

\`\`\`bash
git diff --name-status <基线提交>..HEAD
git log --oneline <基线提交>..HEAD
\`\`\`

如果基线提交在该仓库里不存在（历史被重写、浅克隆等），**不要猜**，
停下来告诉使用者这个仓库需要改回全量生成。`
    : `
本次所有仓库都是全量生成，不需要 diff。`}`)

  sections.push(`## 2. 内容聚焦：工具组负责的模块

读者是工具组的开发、测试与维护人员，目标是「理解业务、定位实现、完成接入、排查问题」。
请优先覆盖下面这些模块，**只写资料里真实存在的部分**，资料没覆盖到的不要编：

| 模块 | 重点提取 |
| --- | --- |
| 智能体 | 定义、模板、实例、配置、发布与运行；与技能 / 工具 / MCP / 工作流 / 连接器之间的绑定、依赖与调用关系 |
| 技能 | 定义、技能包、元数据、版本、依赖、参数、输入输出；上传、校验、安装、部署、执行、升级、下架等**实际存在**的生命周期流程 |
| MCP 与 MCPApp（业务组件） | MCP 服务与客户端、工具发现、注册、连接配置、鉴权与调用；MCPApp 的定义、资源、交互方式与运行过程。两者的职责、关联与差异要分别写清 |
| 工作流 | 定义、节点、变量、输入输出映射、条件分支、执行上下文、运行实例与状态；节点间依赖，以及与智能体 / 技能 / 工具 / 外部服务的衔接 |
| 内置工具与连接器 | 内置工具的注册方式、能力定义、参数结构、执行入口与返回结果；连接器类型、连接配置、凭证引用、操作定义与外部系统适配 |
| CI/CD 与资源导入 | 流水线、构建、测试、制品、部署环境与发布流程；资源包、清单、资源类型、依赖解析、格式校验、版本兼容、冲突处理、导入任务与处理结果。跨环境流转与失败处理规则是重点 |
| 跨模块公共机制 | 租户与权限、版本管理、资源标识、状态机、缓存、事件、异步任务、重试、超时、错误码、日志追踪等**实际出现**的机制，以及它们影响哪些模块 |

每个模块文档优先回答这几个问题，再谈实现：

1. 解决什么问题 → 2. 谁会使用 → 3. 从哪里进入 → 4. 如何配置 → 5. 核心流程是什么 → 6. 依赖哪些模块

写的时候注意：

- **区分入口类型**：用户操作入口、对外 API、内部服务、后台任务要分开讲，不要只堆类名和方法清单。
- **串调用链**：围绕关键业务场景把入口、核心服务、数据存储、外部调用与异步处理串起来，说明重要状态变化、
  业务约束、异常分支与重试行为；跨仓库或跨服务时讲清职责边界和调用方向。
- **给接入示例**：资料充分时给最小可用的配置、请求响应、资源包结构或操作步骤，标明必填项、前置条件与预期结果。
  区分真实示例和说明性示例，不要把测试数据写成生产配置。
- **写开发与排障**：扩展一个能力需要改哪些位置；常见故障的现象、检查入口、日志线索与处理方式；
  某处代码变更会影响哪些关联模块、接口、配置与数据。
- **划清内容边界**：当前实现、历史行为、设计方案、待实现能力要分开标注；资料不足或互相冲突时直接写明，
  不要补造接口、业务规则和运行结论；凭证与敏感配置一律用脱敏值。
- **建立实体与关系**：同一概念的中文名、英文名与代码名要关联起来；同名但职责不同的实体按模块或服务区分；
  保留「属于、依赖、调用、实现、存储、触发、发布、导入」这类关系。无业务含义的局部变量、普通辅助方法
  和一带而过的通用名词不要当成重点。`)

  sections.push(`## 3. 产出什么

在**当前工作区**下新建 \`${r.outputDir}/\`（不要写进任何一个仓库目录里），按下面的规划写文件：

\`\`\`text
${docPlanBlock(r, 'zh')}
\`\`\`

模块文档按第 2 节的模块清单走，一个模块一篇，文件名用模块的稳定 slug（例如
\`20-modules/skill-package.md\`）；仓库里没有的模块不要建空文件，仓库里有但清单没列到的
重要模块也照样写。不要为了凑数拆分，也不要把十几个模块塞进一篇。${r.multi
    ? `

\`05-cross-repo.md\` 只写**跨仓库**的事实：谁调用谁、共享哪些接口契约与数据结构、
同一个概念在不同仓库里的对应实现。单个仓库内部的细节留在各自目录里，不要重复。`
    : ''}`)

  sections.push(`## 4. 每个文件必须以 YAML front matter 开头

${frontMatterBlock(r, 'zh')}

front matter 是跟着文档走的台账：WeKnora 目前**不解析**它，导入后它只是正文开头的一段
YAML。它的作用是让使用者和下一轮生成的你能对上同一篇文档 —— \`doc_id\` 就是这个对照用的
稳定标识，一旦某篇文档用过某个 doc_id，之后每次生成都必须沿用，不得改名或重排；
${r.multi ? '多仓库时务必带上仓库 slug 前缀，避免不同仓库的同名文档互相覆盖。' : '仓库 slug 前缀也要保持不变。'}`)

  sections.push(`## 5. 正文写法

每篇文档建议包含：职责概述 → 关键入口 → 内部结构 → 对外依赖 → 边界与约束。

硬性要求：

1. **只写代码里能验证的事实。** 不确定就不写，不要用「可能」「应该」填充。
2. **给定位。** 提到类型、函数、路由、配置时附上 \`相对路径:行号\`，例如
   \`internal/service/user.go:142\`。行号按该仓库 HEAD 的内容写。${r.multi
    ? '跨仓库引用时写成 `<仓库 slug>:<相对路径>:<行号>`。'
    : ''}
3. **讲清楚为什么。** 能从注释、提交信息、测试里看出设计意图的，写进「边界与约束」。
4. 架构与流程用 mermaid 图（\`flowchart\` / \`sequenceDiagram\` / \`erDiagram\`）。
5. 代码块一律标注语言；贴代码控制在 20 行以内，长逻辑改为描述 + 定位。
6. 不要出现 TODO、占位段落、空标题，也不要把整个文件原样粘进文档。
7. 全部正文使用 **${r.docLanguage}** 撰写；标识符、路径、命令保持原样不翻译。`)

  if (r.anyIncremental) {
    sections.push(`## 6. 增量仓库的额外规则

对上表里模式为「增量」的仓库：

1. 先把 \`<基线提交>..HEAD\` 的改动文件映射到受影响的 \`doc_id\`。
2. **只重写受影响的文档**，并把 \`status\` 写成 \`updated\`；新增模块写 \`new\`。
3. 没受影响的文档不要动，也不要重新输出。
4. 模块被删除时，保留该文档、\`status\` 改为 \`removed\`，正文第一行写明
   「本文档描述的模块已在 <sha> 删除」，便于使用者在知识库里手动下线对应文档。
5. 在该仓库的 \`99-changelog.md\` 顶部追加一节：

\`\`\`markdown
## <HEAD_SHA 前 8 位> · <HEAD 提交时间>
- base: <基线提交>
- 影响文档：<doc_id 列表>
- 改动摘要：<一句话说明这批提交改了什么>
\`\`\`

模式为「全量」的仓库按首次生成处理，\`99-changelog.md\` 写第一节即可。`)
  } else {
    sections.push(`## 6. 为下一次增量做准备

在每个仓库的 \`99-changelog.md\` 写入第一节：

\`\`\`markdown
## <HEAD_SHA 前 8 位> · <HEAD 提交时间>
- base: 无（全量生成）
- 文档数：<N>
\`\`\``)
  }

  sections.push(`## 7. 结束时写出元数据文件

全部文档写完后，把本次各仓库的拉取信息写进 \`${r.outputDir}/${SYNC_METADATA_FILE}\`，
内容严格按下面的格式（纯文本 UTF-8，不要加 Markdown 代码围栏）：

${metadataFileBlock(r, 'zh')}

使用者会把整份文件粘回 WeKnora 的「元数据与版本记录」，面板据此记录每个仓库的基线提交，
下一轮就只生成增量。\`changed\` 列表同样重要：WeKnora 导入 Markdown 时按**内容**去重、不认
文件名，重写过的文档不会覆盖上一轮的旧版本，使用者要照着这个列表先删掉旧文档再导入。

### 写完后必须逐条自检

把文件重新读一遍，确认下面每一条都成立，然后在回复里报告检查结果：

1. \`${SYNC_COMMIT_MARKER}\` 行的数量**正好等于上表的仓库数（${r.repos.length} 个）**，一个仓库一行，不重不漏。
2. 每个仓库地址与上表**逐字一致**（含 \`https://\` 与 \`.git\` 后缀），不要简写成仓库名。
3. 每个 sha 是 **40 位小写十六进制**；重新跑一次 \`git rev-parse HEAD\` 核对，确保与文件里的值相同。
4. \`weknora_sync\` 块里每个仓库的 \`commit\` 与上面 \`${SYNC_COMMIT_MARKER}\` 行的值完全一致。
5. 文件里**没有残留的 \`<...>\` 占位符**，\`documents\` 是真实数字，\`generated_at\` 是真实时间。
6. \`changed\` 里列出的每个路径在 \`${r.outputDir}/\` 下都真实存在。

任何一条不成立就先修好文件，不要把没对上的元数据交出去。最后在回复里把这份文件的内容原样贴出来，
方便使用者直接复制。`)

  if (r.extra) {
    sections.push(`## 8. 使用者补充的要求

${r.extra}`)
  }

  return sections.join('\n\n')
}

function buildEn(r: Resolved): string {
  const sections: string[] = []

  sections.push(`# Task: scan the repositories below and generate WeKnora wiki source documents

You are a code analysis assistant. Scan the ${r.repos.length > 1 ? `${r.repos.length} repositories` : 'repository'} listed
below and produce a set of structured Markdown documents. These documents are imported into a
WeKnora knowledge base, which extracts the wiki pages and the knowledge graph from them. So the
goal is **accurate, traceable, structurally stable factual documentation**, not marketing copy.`)

  sections.push(`## 0. Repositories in scope

${repoTable(r, 'en')}

Document language: ${r.docLanguage}　|　Output directory: a new \`${r.outputDir}/\` in the current workspace${r.multi ? ' (one subdirectory per repository, per the table)' : ''}

${r.multi
    ? `Work through the repositories one at a time; do not interleave them. Every git command must run
inside that repository's own working copy. If a repository is not present in the current workspace,
ask the user for its path — **do not guess and do not skip it**.`
    : 'All git commands run inside that repository\'s working copy.'}`)

  sections.push(`## 1. Read git before writing anything

For each repository, run these in its working copy and keep the results — every document's front
matter needs them:

\`\`\`bash
git rev-parse --abbrev-ref HEAD    # current branch; cross-check the table
git rev-parse HEAD                 # full sha, the HEAD_SHA of that repository
git log -1 --format=%cI            # commit time of HEAD
\`\`\`

**When the current branch differs from the table, switch to the one in the table before analysing**
(the branch differs per repository: \`kwork-ci-script\` uses \`master\`, the others use \`release\`):

\`\`\`bash
git fetch --all --prune
git checkout <the branch listed for that repository>
\`\`\`

Re-run the three commands above afterwards; HEAD_SHA is the one after the switch. If uncommitted
changes block the checkout, **do not stash or discard anything** — stop and tell the user.
${r.anyIncremental
    ? `
For repositories marked **incremental** in the table, work out the change surface first. Replace
\`<base commit>\` with the value on **that repository's row** in the table — the base commit differs
per repository, so never reuse one across repositories:

\`\`\`bash
git diff --name-status <base commit>..HEAD
git log --oneline <base commit>..HEAD
\`\`\`

If the base commit does not exist in that repository (rewritten history, shallow clone),
**do not guess**: stop and tell the user that this repository needs a full run.`
    : `
Every repository in this run is a full run, so no diff is needed.`}`)

  sections.push(`## 2. What to focus on: the modules this team owns

The readers are the developers, testers and maintainers of this tooling team. Their goal is to
understand the business, locate the implementation, complete an integration and troubleshoot.
Cover the modules below first, and **only what the sources actually contain** — never invent
what is not there:

| Module | What to extract |
| --- | --- |
| Agents | Definitions, templates, instances, configuration, publishing and runtime; how they bind to and call skills, tools, MCP, workflows and connectors |
| Skills | Definitions, skill packages, metadata, versions, dependencies, parameters, input/output; the lifecycle steps that **actually exist** (upload, validate, install, deploy, execute, upgrade, retire) |
| MCP and MCPApp (business components) | MCP servers and clients, tool discovery, registration, connection configuration, authentication and invocation; MCPApp definitions, resources, interaction model and runtime. Spell out the responsibilities, the relationship and the differences between the two |
| Workflows | Definitions, nodes, variables, input/output mapping, conditional branches, execution context, run instances and their states; node dependencies and the hand-off to agents, skills, tools and external services |
| Built-in tools and connectors | How built-in tools are registered, their capability definitions, parameter structures, execution entry points and return values; connector types, connection configuration, credential references, operation definitions and external system adapters |
| CI/CD and resource import | Pipelines, builds, tests, artifacts, deployment environments and the release flow; resource packages, manifests, resource types, dependency resolution, format validation, version compatibility, conflict handling, import jobs and their results. Cross-environment promotion and failure handling matter most |
| Cross-cutting mechanisms | Tenancy and permissions, versioning, resource identity, state machines, caching, events, async jobs, retries, timeouts, error codes and log tracing — whichever **actually exist** — and which modules they affect |

Each module document answers these before discussing implementation:

1. Which problem it solves → 2. Who uses it → 3. Where it is entered → 4. How it is configured →
5. What the core flow is → 6. Which modules it depends on

While writing:

- **Separate the entry points.** User-facing entries, public APIs, internal services and background
  jobs are different things; do not reduce them to a list of class and method names.
- **Follow the call chain.** For each key scenario, connect the entry point, core services, data
  storage, external calls and async processing, and state the important status transitions,
  business constraints, error branches and retry behaviour. Across repositories or services, make
  the responsibility boundary and the direction of calls explicit.
- **Give integration examples.** Where the sources allow, show the minimal working configuration,
  request/response, resource package layout or click-through steps, and state the required fields,
  preconditions and expected result. Mark illustrative examples as such; never present test data
  as production configuration.
- **Cover development and troubleshooting.** Where to change code to extend a capability; for common
  failures the symptom, where to check, the log evidence and the fix; and which modules, APIs,
  configuration and data a change ripples into.
- **Draw the content boundary.** Label current behaviour, historical behaviour, design proposals and
  unimplemented capability separately. Say so plainly when sources are missing or contradict each
  other; do not fabricate APIs, business rules or runtime conclusions. Redact credentials and
  sensitive configuration.
- **Record entities and relationships.** Tie the Chinese name, the English name and the code name of
  one concept together; distinguish same-named entities by module or service when their
  responsibilities differ; keep relationships such as belongs-to, depends-on, calls, implements,
  stores, triggers, publishes and imports. Local variables, plain helper methods and generic nouns
  mentioned in passing are not focus points.`)

  sections.push(`## 3. What to produce

Create \`${r.outputDir}/\` in the **current workspace** (not inside any repository) and write files following this plan:

\`\`\`text
${docPlanBlock(r, 'en')}
\`\`\`

Module documents follow the list in section 2: one file per module, named with the module's stable
slug (e.g. \`20-modules/skill-package.md\`). Do not create empty files for modules the repository
does not have, and do write up an important module the repository has even if section 2 missed it.
Do not split modules to inflate the count, and do not cram a dozen modules into one file.${r.multi
    ? `

\`05-cross-repo.md\` holds **cross-repository** facts only: who calls whom, which interface
contracts and data structures are shared, and how one concept maps across repositories. Keep
per-repository detail in the repository's own directory instead of repeating it.`
    : ''}`)

  sections.push(`## 4. Every file starts with YAML front matter

${frontMatterBlock(r, 'en')}

The front matter is a ledger that travels with the document: WeKnora does **not** parse it, so
after import it is just a YAML header at the top of the body. Its job is to let the user and the
next run line up the same document — \`doc_id\` is that stable identifier. Once a document has
been given a doc_id, every later run must reuse it, and the repository slug prefix must stay
stable so documents from different repositories never overwrite each other.`)

  sections.push(`## 5. How to write the body

Suggested shape per document: responsibility → entry points → internal structure →
external dependencies → constraints and edge cases.

Hard requirements:

1. **Only state facts you can verify in the code.** If you are unsure, leave it out; do not
   pad with "probably" or "should".
2. **Cite locations.** When naming a type, function, route or setting, append
   \`relative/path:line\`, e.g. \`internal/service/user.go:142\`. Line numbers refer to that
   repository's HEAD.${r.multi ? ' Across repositories write `<repo slug>:<relative/path>:<line>`.' : ''}
3. **Explain intent.** When comments, commit messages or tests reveal why something is the
   way it is, record it under constraints.
4. Use mermaid (\`flowchart\` / \`sequenceDiagram\` / \`erDiagram\`) for architecture and flows.
5. Always tag code fences with a language; keep snippets under 20 lines and replace long
   logic with prose plus a citation.
6. No TODOs, no placeholder sections, no empty headings, and never paste a whole file.
7. Write all prose in **${r.docLanguage}**; keep identifiers, paths and commands untranslated.`)

  if (r.anyIncremental) {
    sections.push(`## 6. Extra rules for incremental repositories

For every repository marked incremental in the table:

1. Map the files changed in \`<base commit>..HEAD\` to the affected \`doc_id\`s.
2. **Rewrite only the affected documents** with \`status: updated\`; use \`new\` for new modules.
3. Leave unaffected documents untouched and do not re-emit them.
4. When a module is deleted, keep its document, set \`status: removed\`, and start the body with
   "The module described here was deleted in <sha>" so the user can retire that document by hand.
5. Prepend one section to that repository's \`99-changelog.md\`:

\`\`\`markdown
## <first 8 chars of HEAD_SHA> · <HEAD commit time>
- base: <base commit>
- affected documents: <doc_id list>
- summary: <one line on what these commits changed>
\`\`\`

Repositories marked full are treated as first runs; their \`99-changelog.md\` gets its first section.`)
  } else {
    sections.push(`## 6. Prepare for the next incremental run

Write the first section of each repository's \`99-changelog.md\`:

\`\`\`markdown
## <first 8 chars of HEAD_SHA> · <HEAD commit time>
- base: none (full run)
- documents: <N>
\`\`\``)
  }

  sections.push(`## 7. Write the metadata file when you finish

Once every document is written, record this run's per-repository information in
\`${r.outputDir}/${SYNC_METADATA_FILE}\`, in exactly this format (plain UTF-8 text, no Markdown
code fences):

${metadataFileBlock(r, 'en')}

The user pastes the whole file back into WeKnora's metadata box, which records the base commit of
each repository so the next run only generates the delta. The \`changed\` list matters just as
much: WeKnora deduplicates imported Markdown by **content**, not by file name, so a rewritten
document does not replace its previous version — the user has to delete the old ones from that
list before importing.

### Check the file before you hand it over

Read the file back and confirm every item below, then report the result in your reply:

1. There are **exactly as many \`${SYNC_COMMIT_MARKER}\` lines as repositories in the table
   (${r.repos.length})** — one per repository, none missing, none duplicated.
2. Every repository address matches the table **character for character** (including \`https://\`
   and the \`.git\` suffix); do not shorten it to the repository name.
3. Every sha is **40 lowercase hex characters**; re-run \`git rev-parse HEAD\` and confirm it equals
   the value in the file.
4. For each repository the \`commit\` inside \`weknora_sync\` is identical to its
   \`${SYNC_COMMIT_MARKER}\` line.
5. **No \`<...>\` placeholder is left**, \`documents\` is a real number and \`generated_at\` is a real
   timestamp.
6. Every path listed under \`changed\` actually exists under \`${r.outputDir}/\`.

Fix the file before handing it over if any item fails. Finally, print the file's contents verbatim
in your reply so the user can copy it directly.`)

  if (r.extra) {
    sections.push(`## 8. Additional requirements from the user

${r.extra}`)
  }

  return sections.join('\n\n')
}

export function buildRepoWikiPrompt(options: RepoWikiPromptOptions): string {
  const lang: RepoWikiPromptLanguage = options.language === 'en' ? 'en' : 'zh'
  const resolved = resolve(options, lang)
  return (lang === 'zh' ? buildZh(resolved) : buildEn(resolved)).trim() + '\n'
}
