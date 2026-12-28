import assert from 'node:assert/strict'
import test from 'node:test'
import { fixture, flush } from '../test-utils/vueFixture.ts'

function mountPanel(t: Parameters<typeof fixture>[0]) {
  const updates: any[] = []
  const creates: any[] = []
  const api = {
    listAllIMChannels: async () => ({ data: [] }),
    listIMChannels: async () => ({ data: [] }),
    listIMArchiveGroups: async () => ({ data: [] }),
    createIMChannel: async (_id: string, payload: any) => { creates.push(JSON.parse(JSON.stringify(payload))) },
    updateIMChannel: async (_id: string, payload: any) => { updates.push(JSON.parse(JSON.stringify(payload))) },
  }
  const logos = Object.fromEntries(
    ['wecom.svg', 'feishu.svg', 'lark.svg', 'slack.svg', 'telegram.svg', 'dingtalk.svg', 'mattermost.svg', 'wechat.svg', 'qqbot.png', 'yunzhijia.svg']
      .map(name => [`@/assets/img/im/${name}`, { default: name }]),
  )
  const { vm } = fixture(t).component(new URL('./IMChannelPanel.vue', import.meta.url), {
    ...logos,
    '@/api/agent': api,
    '@/stores/chatResources': { useChatResourcesStore: () => ({
      ensureAgents: async () => {}, ensureKnowledgeBases: async () => {}, agents: [], rawKnowledgeBases: [],
    }) },
    '@/stores/auth': { useAuthStore: () => ({ hasRole: () => true }) },
    '@/utils/clipboard': { copyWithToast: async () => true },
    '@/utils/optionalString': { normalizeOptionalString: (value: string) => value.trim() || undefined },
    'vue-i18n': { useI18n: () => ({ t: (key: string) => key }) },
    'tdesign-vue-next': { MessagePlugin: { success() {}, warning() {}, error() {} } },
  })
  return { vm, updates, creates }
}

test('new Yunzhijia channels save the default message byte limit', async t => {
  const { vm, creates } = mountPanel(t)
  await flush()
  vm.formData.platform = 'yunzhijia'
  vm.onPlatformChange('yunzhijia')
  vm.formData.target_agent_id = 'agent-1'
  vm.formData.credentials.send_msg_url = 'https://www.yunzhijia.com/send'
  await vm.handleSave()
  assert.equal(creates.length, 1)
  assert.equal(creates[0].credentials.max_message_bytes, 3000)
})

test('editing a legacy Yunzhijia channel supplies a default and persists a custom limit', async t => {
  const { vm, updates } = mountPanel(t)
  await flush()
  await vm.editChannel({
    id: 'channel-1', agent_id: 'agent-1', platform: 'yunzhijia', name: 'Robot',
    enabled: true, mode: 'webhook', output_mode: 'full', session_mode: 'user',
    credentials: { send_msg_url: 'https://www.yunzhijia.com/send', secret: 'keep-existing-secret' },
  })
  assert.equal(vm.formData.credentials.max_message_bytes, 3000)
  vm.formData.credentials.max_message_bytes = 1024
  await vm.handleSave()
  assert.equal(updates.length, 1)
  assert.equal(updates[0].credentials.max_message_bytes, 1024)
  assert.equal(updates[0].credentials.secret, 'keep-existing-secret')
})

test('existing custom limits survive reopening and other platforms do not gain the setting', async t => {
  const { vm } = mountPanel(t)
  await flush()
  await vm.editChannel({
    id: 'channel-1', agent_id: 'agent-1', platform: 'yunzhijia', name: 'Robot',
    enabled: true, mode: 'webhook', output_mode: 'full', session_mode: 'user',
    credentials: { max_message_bytes: 2048 },
  })
  assert.equal(vm.formData.credentials.max_message_bytes, 2048)
  vm.resetForm()
  vm.formData.platform = 'telegram'
  vm.onPlatformChange('telegram')
  assert.equal(vm.formData.credentials.max_message_bytes, undefined)
})
