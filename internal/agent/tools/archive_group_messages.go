package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
)

const ArchiveGroupMessagesName = "archive_group_messages"
const ArchiveRangeHelp = "请说清要归档的时间，例如「昨天和今天」或「近7天」。"

var archiveGroupSchema = json.RawMessage(`{
	"type":"object",
	"properties":{
		"range":{"type":"string","enum":["last_n_days","today","yesterday","today_and_yesterday"],
			"description":"最近 N 天使用 last_n_days。自然日使用对应选项。"},
		"days":{"type":"integer","minimum":1,"maximum":30,"description":"仅 last_n_days 时填入用户明确给出的天数。"}
	},
	"required":["range"],
	"additionalProperties":false
}`)

var archiveDaysPattern = regexp.MustCompile(`(?:最近|过去|近|前)\s*([0-9]{1,3}|[一二两三四五六七八九十]{1,3})\s*天`)

type archiveGroupMessagesTool struct {
	BaseTool
	query    string
	now      time.Time
	location *time.Location
	enqueue  func(context.Context, time.Time, time.Time) (string, error)
}

// NewArchiveGroupMessagesTool binds the job destination outside the model.
func NewArchiveGroupMessagesTool(query string, now time.Time, location *time.Location,
	enqueue func(context.Context, time.Time, time.Time) (string, error)) types.Tool {
	return &archiveGroupMessagesTool{
		BaseTool: NewBaseTool(ArchiveGroupMessagesName,
			"用户明确要求归档当前群的聊天文字并给出时间范围时调用。提交后台任务；不要用于查询历史、解释命令或时间不明确的请求。",
			archiveGroupSchema),
		query: query, now: now, location: location, enqueue: enqueue,
	}
}

func (t *archiveGroupMessagesTool) Execute(ctx context.Context, args json.RawMessage) (*types.ToolResult, error) {
	var input struct {
		Range string `json:"range"`
		Days  *int   `json:"days"`
	}
	decoder := json.NewDecoder(bytes.NewReader(args))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil || decoder.Decode(new(any)) != io.EOF {
		return &types.ToolResult{Output: ArchiveRangeHelp}, nil
	}
	since, until, label := t.archiveWindow(input.Range, input.Days)
	if since.IsZero() || until.Before(since) {
		return &types.ToolResult{Output: ArchiveRangeHelp}, nil
	}
	if until.Equal(since) {
		return &types.ToolResult{Success: true, Output: "这个时间范围内还没有可归档的时段。"}, nil
	}
	status, err := t.enqueue(ctx, since, until)
	if err != nil {
		return nil, err
	}
	output := ""
	switch status {
	case "queued":
		output = "已接收归档请求，正在处理" + label + "的群文字消息。"
	case "duplicate":
		output = "这条归档请求已处理过。"
	case "busy":
		output = "本群已有归档任务正在处理，请稍后再试。"
	default:
		return nil, errors.New("archive worker returned an unknown queue status")
	}
	return &types.ToolResult{Success: true, Output: output}, nil
}

func (t *archiveGroupMessagesTool) archiveWindow(scope string, days *int) (time.Time, time.Time, string) {
	if scope == "last_n_days" {
		matches := archiveDaysPattern.FindAllStringSubmatch(t.query, -1)
		if days == nil || *days < 1 || *days > 30 || len(matches) != 1 || chineseArchiveDays(matches[0][1]) != *days {
			return time.Time{}, time.Time{}, ""
		}
		return t.now.Add(-time.Duration(*days) * 24 * time.Hour), t.now, "近 " + strconv.Itoa(*days) + " 天"
	}
	if days != nil {
		return time.Time{}, time.Time{}, ""
	}
	today := strings.Contains(t.query, "今天") || strings.Contains(t.query, "今昨两天")
	yesterday := strings.Contains(t.query, "昨天") || strings.Contains(t.query, "今昨两天")
	local := t.now.In(t.location)
	midnight := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, t.location)
	switch {
	case scope == "today" && today && !yesterday:
		return midnight, t.now, "今天"
	case scope == "yesterday" && yesterday && !today:
		return midnight.AddDate(0, 0, -1), midnight, "昨天"
	case scope == "today_and_yesterday" && yesterday && today:
		return midnight.AddDate(0, 0, -1), t.now, "昨天和今天"
	default:
		return time.Time{}, time.Time{}, ""
	}
}

func chineseArchiveDays(value string) int {
	if n, err := strconv.Atoi(value); err == nil {
		return n
	}
	digit := func(word string) int {
		switch word {
		case "两":
			return 2
		case "":
			return 0
		}
		for i, char := range []rune("一二三四五六七八九") {
			if word == string(char) {
				return i + 1
			}
		}
		return -100
	}
	tens, ones, hasTen := strings.Cut(value, "十")
	if !hasTen {
		return digit(value)
	}
	if tens == "" {
		tens = "一"
	}
	return digit(tens)*10 + digit(ones)
}
