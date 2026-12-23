package im

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type archiveTestModelService struct {
	interfaces.ModelService
	chatModel chat.Chat
	t         *testing.T
}

func (s archiveTestModelService) GetModelByID(_ context.Context, id string) (*types.Model, error) {
	if id != "configured-model" {
		s.t.Fatalf("unexpected model %q", id)
	}
	return &types.Model{Type: types.ModelTypeKnowledgeQA}, nil
}

func (s archiveTestModelService) GetChatModel(_ context.Context, id string) (chat.Chat, error) {
	if id != "configured-model" {
		s.t.Fatalf("unexpected chat model %q", id)
	}
	return s.chatModel, nil
}

type archiveChatInterface = chat.Chat

type archiveTestChat struct {
	archiveChatInterface
	t     *testing.T
	calls int
}

func (m *archiveTestChat) Chat(_ context.Context, _ []chat.Message, opts *chat.ChatOptions) (*types.ChatResponse, error) {
	m.calls++
	if len(opts.Tools) != 1 || opts.Tools[0].Function.Name != tools.ArchiveGroupMessagesName ||
		len(opts.Tools[0].Function.Parameters) == 0 || opts.ToolChoice != "auto" {
		m.t.Fatalf("invalid tool invocation options %+v", opts)
	}
	return &types.ChatResponse{ToolCalls: []types.LLMToolCall{{
		Function: types.FunctionCall{Name: tools.ArchiveGroupMessagesName, Arguments: `{"range":"last_n_days","days":3}`},
	}}}, nil
}

func TestDispatchArchiveToolUsesChannelModelAndBindsRequest(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not installed")
	}
	dir := t.TempDir()
	worker := filepath.Join(dir, "worker.py")
	if err := os.WriteFile(worker, []byte(
		"import sys\nfrom pathlib import Path\nPath(__file__).with_suffix('.args').write_text('\\n'.join(sys.argv[1:]))\nprint('queued')\n",
	), 0600); err != nil {
		t.Fatal(err)
	}
	configFile := filepath.Join(dir, "bindings.json")
	raw, err := json.Marshal(archiveToolConfig{Python: python, Worker: worker, KnowledgeBases: map[string]archiveWorkerBinding{
		"bound-kb": {QueuePath: "test-queue", KeychainService: "test-key"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configFile, raw, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WEKNORA_YUNZHIJIA_ARCHIVE_CONFIG", configFile)
	model := &archiveTestChat{t: t}
	db, err := gorm.Open(sqlite.Open(filepath.Join(dir, "test.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&ArchiveGroup{}); err != nil {
		t.Fatal(err)
	}
	service := &Service{db: db, modelService: archiveTestModelService{chatModel: model, t: t}}
	group, err := service.CreateArchiveGroup(context.Background(), 1, "Group", "source-group")
	if err != nil {
		t.Fatal(err)
	}
	channel := &IMChannel{ID: "channel", Platform: "yunzhijia", AgentID: "agent", TenantID: 1,
		ArchiveGroupID: &group.ID, KnowledgeBaseID: "bound-kb", Credentials: types.JSON(`{"secret":"test-callback-secret"}`)}
	agent := &types.CustomAgent{ID: "agent", TenantID: 1, Config: types.CustomAgentConfig{
		ModelID: "configured-model", KBSelectionMode: "selected", KnowledgeBases: []string{"bound-kb"},
	}}
	msg := &IncomingMessage{MessageID: "signed-message", MessageType: MessageTypeText,
		ChatID: "bot", ChatType: ChatTypeGroup, Content: "把近三天的群消息归档",
		Extra: map[string]string{"robot_name": "bot", "time": strconv.FormatInt(time.Now().UnixMilli(), 10)},
	}
	if _, handled := service.dispatchArchiveTool(context.Background(), channel, msg, agent); handled || model.calls != 0 {
		t.Fatal("disabled channel made an archive model call")
	}
	channel.ArchiveEnabled = true
	otherGroup, err := service.CreateArchiveGroup(context.Background(), 2, "Other tenant", "group-2")
	if err != nil {
		t.Fatal(err)
	}
	channel.ArchiveGroupID = &otherGroup.ID
	if _, handled := service.dispatchArchiveTool(context.Background(), channel, msg, agent); !handled || model.calls != 0 {
		t.Fatal("another workspace's archive group made an archive model call")
	}
	channel.ArchiveGroupID = &group.ID
	receipt, handled := service.dispatchArchiveTool(context.Background(), channel, msg, agent)
	if !handled || receipt != "已接收归档请求，正在处理近 3 天的群文字消息。" || model.calls != 1 {
		t.Fatalf("handled=%v receipt=%q model calls=%d", handled, receipt, model.calls)
	}
	args, err := os.ReadFile(filepath.Join(dir, "worker.args"))
	if err != nil {
		t.Fatal(err)
	}
	now, _ := strconv.ParseInt(msg.Extra["time"], 10, 64)
	since := time.UnixMilli(now).Add(-72 * time.Hour)
	want := "--config\n" + configFile + "\n--channel\nchannel\n--message-id\nsigned-message\n" +
		"--group-id=source-group\n--kb-id=bound-kb\n--bot-name=bot\n--since\n" +
		archiveEpoch(since) + "\n--until\n" + archiveEpoch(time.UnixMilli(now))
	if string(args) != want {
		t.Fatalf("worker arguments: %q, want %q", args, want)
	}
}
