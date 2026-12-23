package im

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
)

type archiveWorkerBinding struct {
	QueuePath       string `json:"queue_path"`
	KeychainService string `json:"keychain_service"`
}

type archiveToolConfig struct {
	Python         string                          `json:"python"`
	Worker         string                          `json:"worker"`
	KnowledgeBases map[string]archiveWorkerBinding `json:"knowledge_bases"`
}

var archiveAction = regexp.MustCompile(`归档|存档|留档|保存|存一下|存起来|入库|收录|留一份|备份`)
var archiveNonAction = regexp.MustCompile(`怎么|如何|什么是|啥是|是否支持|能不能实现|不要|不用|别归档|别存档|先不|取消|举例|示例`)

const archiveToolPrompt = `判断当前群成员是否明确要求把本群聊天文字归档。
如果有明确的时间范围，调用 archive_group_messages。今天和昨天合起来用 today_and_yesterday。
最近 N 天使用 last_n_days 并提供 N。缺少明确时间、时间超出支持范围或请求有歧义，回复 CLARIFY。
例如「把最近的群消息归档一下」没有给出天数，只回复 CLARIFY。
普通问答、询问如何归档、举例、转述、否定指令和要求写入别的群或知识库，回复 IGNORE。
只根据本轮群消息判断。禁止自行填默认时间。`

// dispatchArchiveTool exposes a single registered tool to the channel model on a
// short, isolated turn. It never includes recalled or retrieved text that could
// influence a write. Normal messages continue through the configured QA mode.
func (s *Service) dispatchArchiveTool(
	ctx context.Context, channel *IMChannel, msg *IncomingMessage, agent *types.CustomAgent,
) (string, bool) {
	content := strings.TrimSpace(msg.Content)
	if !channel.ArchiveEnabled || channel.ArchiveGroupID == nil || !archiveCallbackSigned(channel) ||
		channel.Platform != string(PlatformYunzhijia) || msg.ChatType != ChatTypeGroup || msg.MessageType != MessageTypeText ||
		msg.MessageID == "" || len(msg.MessageID) > 128 || utf8.RuneCountInString(content) > 300 ||
		!archiveAction.MatchString(content) || archiveNonAction.MatchString(content) {
		return "", false
	}
	path := os.Getenv("WEKNORA_YUNZHIJIA_ARCHIVE_CONFIG")
	if path == "" {
		return "", false
	}
	var config archiveToolConfig
	raw, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(raw, &config) != nil {
		logger.Warnf(ctx, "[IM Archive] Cannot load local archive bindings")
		return "", false
	}
	if agent == nil || agent.ID != channel.AgentID || agent.TenantID != channel.TenantID ||
		agent.Config.KBSelectionMode != "selected" || channel.KnowledgeBaseID == "" ||
		!slices.Contains(agent.Config.KnowledgeBases, channel.KnowledgeBaseID) {
		return "请在渠道和智能体中选定归档知识库。", true
	}
	group, err := s.getArchiveGroup(ctx, channel.TenantID, *channel.ArchiveGroupID)
	if err != nil || group.Platform != string(PlatformYunzhijia) {
		return "归档来源群不可用，请检查渠道配置。", true
	}
	binding := config.KnowledgeBases[channel.KnowledgeBaseID]
	if binding.QueuePath == "" || binding.KeychainService == "" {
		return "本机归档服务未配置，请联系管理员。", true
	}
	timestamp, err := strconv.ParseInt(msg.Extra["time"], 10, 64)
	if err != nil {
		return "", false
	}
	now := time.Unix(timestamp, 0)
	if timestamp >= 1_000_000_000_000 {
		now = time.UnixMilli(timestamp)
	}
	if age := time.Since(now); age < -5*time.Minute || age > 24*time.Hour {
		return "", false
	}
	location, err := time.LoadLocation("Asia/Shanghai")
	if err != nil || !filepath.IsAbs(config.Python) || !filepath.IsAbs(config.Worker) {
		return "归档工具的本地配置不可用。", true
	}
	model, err := s.archiveChatModel(ctx, agent)
	if err != nil {
		logger.Warnf(ctx, "[IM Archive] Cannot load configured agent model: %v", err)
		return "归档工具暂时无法使用当前对话模型。", true
	}
	registry := tools.NewToolRegistry()
	registry.RegisterTool(tools.NewArchiveGroupMessagesTool(content, now, location,
		func(ctx context.Context, since, until time.Time) (string, error) {
			timeout, cancel := context.WithTimeout(ctx, 6*time.Second)
			defer cancel()
			out, err := exec.CommandContext(timeout, config.Python, "-B", config.Worker,
				"--config", path, "--channel", channel.ID, "--message-id", msg.MessageID,
				"--group-id="+group.GroupID, "--kb-id="+channel.KnowledgeBaseID, "--bot-name="+msg.Extra["robot_name"],
				"--since", archiveEpoch(since), "--until", archiveEpoch(until)).Output()
			return strings.TrimSpace(string(out)), err
		},
	))
	definition := registry.GetModelFunctionDefinitions()[0]
	timeout, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	thinking := false
	response, err := model.Chat(timeout, []chat.Message{
		{Role: "system", Content: archiveToolPrompt},
		{Role: "user", Content: content},
	}, &chat.ChatOptions{
		Tools: []chat.Tool{{Type: "function", Function: chat.FunctionDef{
			Name: definition.Name, Description: definition.Description, Parameters: definition.Parameters,
		}}},
		ToolChoice: "auto", Thinking: &thinking, MaxTokens: 192, Isolated: true,
	})
	if err != nil || response == nil {
		logger.Warnf(ctx, "[IM Archive] Tool selection failed")
		return "归档工具暂时无法识别这条请求，请稍后重试。", true
	}
	if len(response.ToolCalls) == 0 {
		if strings.EqualFold(strings.TrimSpace(response.Content), "IGNORE") {
			return "", false
		}
		return tools.ArchiveRangeHelp, true
	}
	if len(response.ToolCalls) != 1 || response.ToolCalls[0].Function.Name != tools.ArchiveGroupMessagesName {
		return tools.ArchiveRangeHelp, true
	}
	call := response.ToolCalls[0].Function
	result, err := registry.ExecuteTool(ctx, call.Name, json.RawMessage(call.Arguments))
	if err != nil || result == nil || result.Output == "" {
		logger.Warnf(ctx, "[IM Archive] Could not enqueue request for channel %s", channel.ID)
		return "归档任务暂时无法入队，请稍后重试。", true
	}
	return result.Output, true
}

func archiveEpoch(when time.Time) string {
	return fmt.Sprintf("%d.%03d", when.Unix(), when.Nanosecond()/1_000_000)
}

func (s *Service) archiveChatModel(ctx context.Context, agent *types.CustomAgent) (chat.Chat, error) {
	modelID := strings.TrimSpace(agent.Config.ModelID)
	if modelID == "" {
		return nil, fmt.Errorf("the channel agent needs a configured chat model")
	}
	configured, err := s.modelService.GetModelByID(ctx, modelID)
	if err != nil || configured == nil || configured.Type != types.ModelTypeKnowledgeQA {
		return nil, fmt.Errorf("the channel agent's configured chat model is unavailable")
	}
	model, err := s.modelService.GetChatModel(ctx, modelID)
	if err != nil {
		return nil, fmt.Errorf("load channel agent chat model: %w", err)
	}
	return model, nil
}
