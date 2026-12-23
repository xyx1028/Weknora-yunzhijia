<template>
  <section class="archive-groups">
    <header class="archive-groups__header">
      <div>
        <h2>{{ t('archiveGroups.title') }}</h2>
        <p>{{ t('archiveGroups.description') }}</p>
      </div>
      <t-button theme="primary" @click="openEditor()">
        <template #icon><t-icon name="add" /></template>
        {{ t('archiveGroups.add') }}
      </t-button>
    </header>

    <t-table row-key="id" :data="groups" :columns="columns" :loading="loading"
      :empty="loadError ? t('archiveGroups.loadFailed') : t('archiveGroups.empty')" hover>
      <template #platform>
        {{ t('agentEditor.im.yunzhijia') }}
      </template>
      <template #group_id="{ row }">
        <code class="archive-groups__group-id">{{ row.group_id }}</code>
      </template>
      <template #actions="{ row }">
        <div class="archive-groups__actions">
          <t-button variant="text" size="small" @click="openEditor(row)">{{ t('common.edit') }}</t-button>
          <t-button variant="text" theme="danger" size="small" @click="confirmDelete(row)">{{ t('common.delete') }}</t-button>
        </div>
      </template>
    </t-table>

    <t-dialog v-model:visible="editing" :header="selected ? t('archiveGroups.rename') : t('archiveGroups.add')"
      :width="selected ? undefined : 'min(560px, calc(100vw - 32px))'"
      :placement="selected ? 'top' : 'center'"
      :confirm-btn="{ content: t('common.save'), loading: saving, disabled: !canSave }" @confirm="save">
      <form v-if="selected" class="archive-groups__form" @submit.prevent="save">
        <label>
          <span>{{ t('archiveGroups.name') }}</span>
          <t-input v-model="name" :maxlength="120" autofocus />
        </label>
        <label>
          <span>{{ t('archiveGroups.groupID') }}</span>
          <t-input :model-value="selected.group_id" readonly />
        </label>
      </form>
      <div v-else class="archive-groups__picker">
        <t-input v-model="keyword" :placeholder="t('archiveGroups.searchPlaceholder')"
          :aria-label="t('archiveGroups.searchPlaceholder')" :maxlength="120" clearable autofocus>
          <template #prefix-icon><t-icon name="search" /></template>
        </t-input>
        <div ref="choiceList" class="archive-groups__choices" :aria-busy="discoveryLoading">
          <p v-if="!discoveryLoading && !choices.length && !discoveryError" class="archive-groups__picker-hint">
            {{ t(page > 1 || availablePages > 1 ? 'archiveGroups.pageEmpty' :
              keyword.trim() ? 'archiveGroups.noMatch' : 'archiveGroups.noRecent') }}
          </p>
          <t-radio-group v-model="pickedID" :aria-label="t('archiveGroups.source')" class="archive-groups__options">
            <t-radio v-for="choice in choices" :key="choice.group_id" :value="choice.group_id"
              :disabled="registeredIDs.has(choice.group_id)" class="archive-groups__option">
              <span>{{ choice.name }}</span>
              <small v-if="registeredIDs.has(choice.group_id)" class="archive-groups__picker-hint">
                {{ t('archiveGroups.registered') }}
              </small>
              <small v-else-if="repeatedNames.has(choice.name)" class="archive-groups__picker-hint">
                {{ choice.group_id }}
              </small>
            </t-radio>
          </t-radio-group>
          <div v-if="discoveryLoading || discoveryError" class="archive-groups__picker-status">
            <t-loading v-if="discoveryLoading" size="small" />
            <template v-else>
              <span role="alert">{{ t('archiveGroups.discoveryFailed') }}</span>
              <t-button size="small" variant="text" @click="loadChoices(requestedPage)">
                {{ t('archiveGroups.retry') }}
              </t-button>
            </template>
          </div>
        </div>
        <nav class="archive-groups__picker-footer" :aria-label="t('archiveGroups.source')">
          <div class="archive-groups__page-buttons">
            <t-button size="small" shape="square" variant="text"
              :aria-label="t('archiveGroups.previousPage')" :disabled="discoveryLoading || page === 1"
              @click="loadChoices(page - 1)">
              <template #icon><t-icon name="chevron-left" /></template>
            </t-button>
            <template v-for="number in visiblePages" :key="number">
              <span v-if="number === visiblePages[1] && number > 2" class="archive-groups__page-gap"
                aria-hidden="true">…</span>
              <t-button size="small" variant="outline" :theme="page === number ? 'primary' : 'default'"
                :aria-current="page === number ? 'page' : undefined"
                :aria-label="t('archiveGroups.pageNumber', { page: number })"
                :disabled="discoveryLoading" @click="number !== page && loadChoices(number)">
                {{ number }}
              </t-button>
            </template>
            <t-button size="small" shape="square" variant="text"
              :aria-label="t('archiveGroups.nextPage')" :disabled="discoveryLoading || page >= availablePages"
              @click="loadChoices(page + 1)">
              <template #icon><t-icon name="chevron-right" /></template>
            </t-button>
          </div>
          <t-select v-model="pageSize" class="archive-groups__page-size" size="small" auto-width
            :aria-label="t('archiveGroups.pageSize')" :options="pageSizeOptions" />
        </nav>
      </div>
    </t-dialog>
  </section>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { DialogPlugin, MessagePlugin } from 'tdesign-vue-next'
import { useAuthStore } from '@/stores/auth'
import {
  createIMArchiveGroup, deleteIMArchiveGroup, discoverIMArchiveGroups, listIMArchiveGroups, renameIMArchiveGroup,
  type IMArchiveGroup, type IMArchiveGroupChoice,
} from '@/api/agent'

const { t } = useI18n()
const auth = useAuthStore()
const groups = ref<IMArchiveGroup[]>([])
const loading = ref(false)
const loadError = ref(false)
const editing = ref(false)
const saving = ref(false)
const selected = ref<IMArchiveGroup>()
const name = ref('')
const keyword = ref('')
const choices = ref<IMArchiveGroupChoice[]>([])
const pickedID = ref('')
const discoveryLoading = ref(false)
const discoveryError = ref(false)
const page = ref(1)
const pageSize = ref(10)
const availablePages = ref(1)
const pageSizeOptions = computed(() => [10, 20].map(value => ({
  label: t('archiveGroups.itemsPerPage', { count: value }),
  value,
})))
const visiblePages = computed(() => {
  const start = Math.max(1, Math.min(page.value - 2, availablePages.value - 4))
  const end = Math.min(start + 4, availablePages.value)
  const pages = Array.from({ length: end - start + 1 }, (_, index) => start + index)
  if (start > 1) pages.unshift(1)
  return pages
})
const choiceList = ref<HTMLElement>()
let requestedPage = 1
let discoveryGeneration = 0
const registeredIDs = computed(() => new Set(groups.value.map(group => group.group_id)))
const picked = computed(() => choices.value.find(group => group.group_id === pickedID.value))
const repeatedNames = computed(() => {
  const seen = new Set<string>()
  const repeated = new Set<string>()
  for (const group of choices.value) {
    if (seen.has(group.name)) repeated.add(group.name)
    seen.add(group.name)
  }
  return repeated
})
const canSave = computed(() => selected.value ? !!name.value.trim() : !discoveryLoading.value && !!picked.value &&
  !registeredIDs.value.has(picked.value.group_id))
let loadGeneration = 0

const columns = computed(() => [
  { colKey: 'name', title: t('archiveGroups.name'), minWidth: 125 },
  { colKey: 'platform', title: t('archiveGroups.platform'), width: 90 },
  { colKey: 'group_id', title: t('archiveGroups.groupID'), minWidth: 130 },
  { colKey: 'actions', title: t('archiveGroups.actions'), width: 110 },
])

async function load() {
  const generation = ++loadGeneration
  loading.value = true
  loadError.value = false
  try {
    const response = await listIMArchiveGroups()
    if (generation === loadGeneration) groups.value = response.data
  } catch {
    if (generation === loadGeneration) loadError.value = true
  } finally {
    if (generation === loadGeneration) loading.value = false
  }
}

function openEditor(group?: IMArchiveGroup) {
  selected.value = group
  name.value = group?.name || ''
  keyword.value = ''
  editing.value = true
}

async function loadChoices(targetPage: number) {
  if (targetPage < 1 || discoveryLoading.value || !editing.value || selected.value) return
  const generation = discoveryGeneration
  requestedPage = targetPage
  discoveryLoading.value = true
  discoveryError.value = false
  try {
    const { data } = await discoverIMArchiveGroups(keyword.value.trim(), targetPage, pageSize.value)
    if (generation !== discoveryGeneration) return
    choices.value = data.groups
    pickedID.value = ''
    availablePages.value = data.more ? Math.max(availablePages.value, targetPage + 1) : targetPage
    page.value = targetPage
    if (choiceList.value) choiceList.value.scrollTop = 0
  } catch {
    if (generation === discoveryGeneration) discoveryError.value = true
  } finally {
    if (generation === discoveryGeneration) discoveryLoading.value = false
  }
}

watch([editing, selected, keyword, pageSize], ([visible, current, query], previous, onCleanup) => {
  ++discoveryGeneration
  pickedID.value = ''
  choices.value = []
  availablePages.value = 1
  discoveryError.value = false
  discoveryLoading.value = false
  page.value = 1
  requestedPage = 1
  if (!visible || current) return
  // Give name searches a short debounce; initial recent groups load immediately.
  discoveryLoading.value = true
  const timer = setTimeout(() => {
    discoveryLoading.value = false
    void loadChoices(1)
  }, query.trim() && query !== previous[2] ? 300 : 0)
  onCleanup(() => clearTimeout(timer))
})

async function save() {
  if (saving.value || !canSave.value) return
  saving.value = true
  try {
    if (selected.value) await renameIMArchiveGroup(selected.value.id, name.value.trim())
    else if (picked.value) await createIMArchiveGroup({ name: picked.value.name, group_id: picked.value.group_id })
    editing.value = false
    await load()
  } catch (error) {
    MessagePlugin.error(error instanceof Error ? error.message : t('common.operationFailed'))
  } finally {
    saving.value = false
  }
}

function confirmDelete(group: IMArchiveGroup) {
  const dialog = DialogPlugin.confirm({
    header: t('common.delete'),
    body: t('archiveGroups.deleteConfirm', { name: group.name }),
    theme: 'danger',
    onConfirm: async () => {
      dialog.destroy()
      try {
        await deleteIMArchiveGroup(group.id)
        await load()
      } catch (error) {
        MessagePlugin.error(error instanceof Error ? error.message : t('common.operationFailed'))
      }
    },
    onCancel: () => dialog.destroy(),
  })
}

watch(() => auth.currentTenantId, () => {
  groups.value = []
  editing.value = false
  void load()
}, { immediate: true })
</script>

<style scoped>
.archive-groups {
  padding: 24px;
}
.archive-groups__header {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 16px;
  margin-bottom: 24px;
}
.archive-groups__header h2 {
  font-size: 20px;
  line-height: 1.4;
  margin: 0 0 6px;
}
.archive-groups__header p {
  margin: 0;
  color: var(--td-text-color-secondary);
}
.archive-groups__actions {
  display: flex;
  gap: 4px;
}
.archive-groups__group-id {
  color: var(--td-text-color-secondary);
  overflow-wrap: anywhere;
}
.archive-groups__form,
.archive-groups__form label {
  display: grid;
  gap: 8px;
}
.archive-groups__form {
  gap: 16px;
}
.archive-groups__picker {
  display: grid;
  gap: 12px;
}
.archive-groups__choices {
  min-height: 88px;
  max-height: min(49vh, 400px);
  overflow-y: auto;
  border: 1px solid var(--td-component-stroke);
  border-radius: var(--td-radius-default);
}
.archive-groups__picker .archive-groups__options {
  display: flex;
  flex-direction: column;
  align-items: stretch;
  row-gap: 0;
  width: 100%;
}
.archive-groups__options .archive-groups__option {
  display: flex;
  align-items: center;
  width: 100%;
  box-sizing: border-box;
  min-height: 36px;
  padding: 7px 12px;
  margin-inline: 0;
  overflow-wrap: anywhere;
}
.archive-groups__option + .archive-groups__option {
  border-top: 1px solid var(--td-component-stroke);
}
.archive-groups__option:hover:not(.t-is-disabled) {
  background: var(--td-bg-color-container-hover);
}
.archive-groups__option.t-is-checked {
  background: var(--td-brand-color-light);
}
.archive-groups__picker-hint {
  color: var(--td-text-color-secondary);
}
p.archive-groups__picker-hint {
  padding: 8px 12px;
}
small.archive-groups__picker-hint {
  margin-inline-start: 8px;
}
.archive-groups__picker-status {
  display: flex;
  align-items: center;
  justify-content: center;
  gap: 8px;
  padding: 8px 12px;
}
.archive-groups__picker-footer,
.archive-groups__page-buttons {
  display: flex;
  align-items: center;
  justify-content: flex-end;
  flex-wrap: wrap;
  gap: 4px;
}
.archive-groups__picker-footer {
  gap: 8px 12px;
}
.archive-groups__page-buttons :deep(.t-button) {
  min-width: 28px;
  padding-inline: 5px;
  border-radius: var(--td-radius-default);
}
.archive-groups__page-buttons :deep([aria-current="page"]) {
  background: var(--td-brand-color-light);
}
.archive-groups__page-gap {
  color: var(--td-text-color-secondary);
  padding-inline: 3px;
}
.archive-groups__picker-footer .archive-groups__page-size {
  width: auto;
  min-width: 96px;
}
@media (max-width: 640px) {
  .archive-groups {
    padding: 16px;
  }
  .archive-groups__header {
    flex-wrap: wrap;
  }
}
</style>
