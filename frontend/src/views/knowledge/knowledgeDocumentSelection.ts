export interface KnowledgeSelectionPage<T> {
  success?: boolean;
  data: T[];
  total: number;
}

/** Read the entire KB without changing the folder currently being browsed. */
export async function collectKnowledgeDocuments<T extends { id: string }>(
  loadPage: (page: number, pageSize: number) => Promise<KnowledgeSelectionPage<T>>,
  signal: AbortSignal,
): Promise<T[]> {
  const documents = new Map<string, T>();
  const pageSize = 200;
  for (let page = 1; ; page++) {
    signal.throwIfAborted();
    const result = await loadPage(page, pageSize);
    signal.throwIfAborted();
    if (result.success === false || !Array.isArray(result.data)
      || !Number.isFinite(result.total) || result.total < 0) {
      throw new Error('Invalid knowledge document list');
    }
    const previousCount = documents.size;
    for (const document of result.data) {
      if (!document.id) throw new Error('Knowledge document has no ID');
      documents.set(document.id, document);
    }
    if (documents.size >= result.total) return [...documents.values()];
    if (documents.size === previousCount) {
      throw new Error('Knowledge document pagination is incomplete');
    }
  }
}
