package yunzhijia

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/types"
)

func TestSplitReplyContent(t *testing.T) {
	for _, limit := range []int{256, 3000, 4000} {
		for _, text := range []string{
			"short answer", strings.Repeat("a", limit), strings.Repeat("a", limit+1),
			strings.Repeat("技能👩🏽‍💻与智能体设计\n", 800), strings.Repeat("中", 4000),
			strings.Repeat("paragraph\n\n", 800),
		} {
			parts := splitReplyContent(text, limit)
			var restored strings.Builder
			for i, part := range parts {
				if len(part) > limit || !utf8.ValidString(part) {
					t.Fatalf("invalid part %d: bytes=%d limit=%d", i, len(part), limit)
				}
				if len(parts) > 1 {
					header := fmt.Sprintf("(%d/%d)\n", i+1, len(parts))
					if !strings.HasPrefix(part, header) {
						t.Fatalf("missing part header %q", header)
					}
					part = strings.TrimPrefix(part, header)
				}
				restored.WriteString(part)
			}
			if restored.String() != text {
				t.Fatal("splitting lost or duplicated content")
			}
			if len(text) <= limit && (len(parts) != 1 || parts[0] != text) {
				t.Fatal("short answer changed")
			}
		}
	}
	text := strings.Repeat("a", 1700) + "\n" + strings.Repeat("b", 1700)
	if got := splitReplyContent(text, 3000); !strings.HasSuffix(got[0], "\n") {
		t.Fatal("expected a line boundary")
	}
}

func TestSendReplyBusinessResponse(t *testing.T) {
	for _, tc := range []struct {
		name, body, wantError string
		status                int
	}{
		{"success", `{"success":true,"errorCode":0,"error":null,"data":{"msgId":"BOT-1"}}`, "", 200},
		{"legacy id", `{"data":{"msgId":"BOT-1"}}`, "", 200},
		{"empty 204", "", "", 204},
		{"too long", `{"success":false,"errorCode":1401002,"error":"消息内容太长","data":null}`, "1401002", 200},
		{"false only", `{"success":false}`, "rejected", 200},
		{"nonzero code", `{"success":true,"errorCode":1401002,"error":"too long"}`, "1401002", 200},
		{"error only", `{"error":"permission denied"}`, "permission denied", 200},
		{"invalid json", "<html>upstream error</html>", "invalid", 200},
		{"no acknowledgement", `{}`, "no success acknowledgement", 200},
		{"empty 200", "", "invalid", 200},
		{"http failure", `{"error":"unavailable"}`, "503", 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
			adapter := NewAdapter("https://www.yunzhijia.com/send", "", "", "", 10, "yunzhijia.com")
			adapter.httpClient.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body)), Header: make(http.Header)}, nil
			})
			err := adapter.SendReply(t.Context(), &im.IncomingMessage{}, &im.ReplyMessage{Content: "answer"})
			if tc.wantError == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("error = %v, want %q", err, tc.wantError)
			}
		})
	}
}

func TestSendReplyPartsKeepReferenceAndStopOnFailure(t *testing.T) {
	for _, failAt := range []int{0, 2} {
		t.Run(fmt.Sprintf("fail_at_%d", failAt), func(t *testing.T) {
			adapter := NewAdapter("https://www.yunzhijia.com/send", "", "", "", 10, "yunzhijia.com")
			adapter.maxMessageBytes = 1024
			var sent []sendMessagePayload
			adapter.httpClient.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
				var part sendMessagePayload
				if err := json.NewDecoder(req.Body).Decode(&part); err != nil {
					t.Fatal(err)
				}
				sent = append(sent, part)
				body := `{"success":true,"errorCode":0}`
				if len(sent) == failAt {
					body = `{"success":false,"errorCode":1401002,"error":"消息内容太长"}`
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
			})
			incoming := &im.IncomingMessage{UserID: "user", UserName: "Alice", MessageID: "question-1", Content: "question"}
			reply := &im.ReplyMessage{Content: strings.Repeat("长回答\n", 1000)}
			err := adapter.SendReply(t.Context(), incoming, reply)
			if failAt > 0 {
				if len(sent) != failAt || err == nil || !strings.Contains(err.Error(), "1 parts sent") {
					t.Fatalf("sent=%d err=%v", len(sent), err)
				}
			} else if err != nil || len(sent) < 3 {
				t.Fatalf("sent=%d err=%v", len(sent), err)
			}
			for i, part := range sent {
				if len(part.Content) > 1024 || part.ParamType != 3 || part.Param.ReplyMsgID != "question-1" || !part.Param.IsReference || part.Param.FormatType != "markdown" {
					t.Fatalf("part %d lost size limit or reference", i)
				}
				if (i == 0 && len(part.NotifyParams) != 1) || (i > 0 && len(part.NotifyParams) != 0) {
					t.Fatalf("part %d has incorrect notifications", i)
				}
			}
		})
	}
}

func TestFactoryMessageByteLimit(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  int
	}{
		{"", 3000}, {`,"max_message_bytes":1024`, 1024}, {`,"max_message_bytes":"2048"`, 2048},
		{`,"max_message_bytes":0`, 0}, {`,"max_message_bytes":4001`, 0},
		{`,"max_message_bytes":3000.5`, 0}, {`,"max_message_bytes":"invalid"`, 0},
	} {
		t.Run(tc.value, func(t *testing.T) {
			channel := &im.IMChannel{Platform: "yunzhijia", Mode: "webhook", Credentials: types.JSON(`{"send_msg_url":"https://www.yunzhijia.com/send","allowed_webhook_host_suffix":"yunzhijia.com"` + tc.value + `}`)}
			adapter, _, err := NewFactory()(t.Context(), channel, nil)
			if tc.want == 0 {
				if err == nil {
					t.Fatal("expected invalid limit to be rejected")
				}
			} else if err != nil {
				t.Fatal(err)
			} else if got := adapter.(*Adapter).maxMessageBytes; got != tc.want {
				t.Fatalf("limit=%d, want %d", got, tc.want)
			}
		})
	}
}
