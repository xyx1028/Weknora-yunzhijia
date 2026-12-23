# 云之家群消息归档工具

归档脚本在 WeKnora 仓库的 `scripts/yunzhijia_archive/` 下维护，IM 接入代码在 `internal/im/` 和 `internal/agent/tools/`。

已启用的群通过 WeKnora IM 回调触发 `archive_group_messages`。在群里 @ 机器人并说清时间范围，例如「帮我把昨天和今天的群聊归档一下」。归档在独立的一轮模型调用中处理，使用渠道所绑定智能体的对话模型。普通问答继续使用智能体原有的运行模式。

在「设置 → 群资料 → 添加群」中，从本机云之家 CLI 账号可见的群里选择。可以查看最近群或按群名搜索，保存时自动带上群名和群 ID。同一个群可以被多个渠道选择。然后编辑云之家 IM 渠道，在「文件存储」中打开「启用群聊归档」并选定来源群。归档目标使用渠道的「文件保存知识库」，也需要包含在该智能体的「指定知识库」中。启用归档的渠道需配置回调签名密钥。

在运行 WeKnora 的机器上安装并登录云之家 CLI（Python 需要 3.9 或更高版本）。将 `WEKNORA_YUNZHIJIA_ARCHIVE_CONFIG` 设为绝对路径，指向本机归档服务的 JSON 配置：

```json
{
  "python": "/usr/bin/python3",
  "worker": "/absolute/path/to/WeKnora/scripts/yunzhijia_archive/archive_worker.py",
  "cli": "/absolute/path/to/yzj-cli",
  "group_discovery_tenant_id": 1,
  "base_url": "http://127.0.0.1:8080",
  "state": "/absolute/path/to/sync-state.sqlite3",
  "knowledge_bases": {
    "<WeKnora 知识库 ID>": {
      "queue_path": "/absolute/path/to/group-archive-queue.sqlite3",
      "keychain_service": "<保存此知识库入库 API Key 的 macOS 钥匙串服务名>"
    }
  }
}
```

把 `group_discovery_tenant_id` 设为使用此 CLI 账号的工作空间数字 ID。只有此空间在网页上登录的管理员可以查询群列表。

本机配置为每个知识库提供入库凭证和队列，多个渠道使用同一知识库时可共用。中继将回调原样转发至 `/api/v1/im/callback/:channel_id`，并在启动时调用 `archive_worker.start_workers(config_path)`。同一队列路径只可配置一次。变更本机队列或钥匙串配置后重启中继。

已有部署升级时，先处理完待办任务，再在界面把原 `group_id` 登记为群资料，给渠道选择它并保留原 `kb_id`。将原 `channels` 下的队列路径和钥匙串服务按目标知识库迁到 `knowledge_bases`，保留原队列和去重台账。没有迁完的队列仍可用旧 `channels` 配置处理此前已入队的记录。新任务在入队时记录来源群和目标知识库。

本机配置、钥匙串凭证、SQLite 文件及群聊文档均留在本机。模型只提供时间范围。

## 本机安装与可选定时同步

从 WeKnora 仓库根目录执行 `npm ci --prefix scripts/yunzhijia_archive`（需要 Node.js 18 或更高版本）。将归档配置的 `cli` 指向本目录的 `node_modules/.bin/yzj-cli`，将 `state` 指向仓库下的 `data/yunzhijia_archive/sync-state.sqlite3`，均使用绝对路径。首次部署需先创建数据目录。已有部署继续使用同一份去重台账；仅在台账还位于独立的旧目录时，先备份再迁移同步数据库。

定时同步读取本机文件 `data/yunzhijia_archive/schedule.json`。

```json
{"base_url":"http://127.0.0.1:8080","group_id":"<群 ID>","kb_id":"<知识库 ID>"}
```

用 `python3 schedule.py status` 查看状态。仅需每分钟同步时才执行 `python3 schedule.py install`，安装后会立即运行。
