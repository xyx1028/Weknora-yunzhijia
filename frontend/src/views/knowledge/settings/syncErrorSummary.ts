// Card summaries are deliberately short. Preserve the diagnostic verbatim in
// the expandable details instead of rendering a traceback as the card title.
export function summarizeSyncError(error: string, t: (key: string, params?: Record<string, unknown>) => string): string {
  const status = error.match(/(?:Error code:|status code[:=]?|HTTP)\s*(\d{3})\b/i)?.[1]
  if (status && /codewiki|openai|module clustering/i.test(error)) {
    return t('datasource.syncError.modelStatus', { status })
  }
  if (/executable file not found|ENOENT/i.test(error)) return t('datasource.syncError.missingCommand')
  if (/no such host|ENOTFOUND|name resolution/i.test(error)) return t('datasource.syncError.dns')
  if (/timed? out|timeout|deadline exceeded/i.test(error)) return t('datasource.syncError.timeout')
  if (/Traceback|\bFile "|exit status|signal:|\bat \S+\s*\(/i.test(error)) return t('datasource.syncFailed')
  const firstLine = error.split(/\r?\n/, 1)[0].trim()
  return firstLine.length > 160 ? `${firstLine.slice(0, 160)}…` : firstLine || t('datasource.syncFailed')
}
