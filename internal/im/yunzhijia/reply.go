package yunzhijia

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/im"
)

// Keep a conservative UTF-8 byte budget: the webhook can reject long content
// with HTTP 200 and errorCode 1401002. The limit is configurable per channel.
const (
	defaultMaxMessageBytes = 3000
	minMaxMessageBytes     = 256
	maxMaxMessageBytes     = 4000
)

func splitReplyContent(text string, limit int) []string {
	if limit < minMaxMessageBytes || limit > maxMaxMessageBytes {
		limit = defaultMaxMessageBytes
	}
	if len(text) <= limit {
		return []string{text}
	}
	// The number of parts cannot exceed the number of input bytes. Reserving
	// this worst-case header keeps the final numbered parts inside the limit.
	budget := limit - len(fmt.Sprintf("(%d/%d)\n", len(text), len(text)))
	var parts []string
	for len(text) > budget {
		cut := budget
		for !utf8.RuneStart(text[cut]) {
			cut--
		}
		// Prefer paragraph/line boundaries without creating tiny fragments.
		if newline := strings.LastIndexByte(text[:cut], '\n'); newline >= cut/2 {
			cut = newline + 1
		}
		parts = append(parts, text[:cut])
		text = text[cut:]
	}
	parts = append(parts, text)
	for i := range parts {
		parts[i] = fmt.Sprintf("(%d/%d)\n%s", i+1, len(parts), parts[i])
	}
	return parts
}

func (a *Adapter) sendReplyPayload(ctx context.Context, payload sendMessagePayload) error {
	jsonBody, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal reply: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.sendMsgURL, bytes.NewReader(jsonBody))
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("send reply: %w", err)
	}
	defer resp.Body.Close()
	body, err := im.ReadIMResponse(resp.Body)
	if err != nil {
		return fmt.Errorf("read yunzhijia sendMsgUrl response: %w", err)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return fmt.Errorf("yunzhijia sendMsgUrl returned %d: %.1024s", resp.StatusCode, body)
	}
	// Preserve compatibility with gateways that return an empty 204 response.
	if resp.StatusCode == http.StatusNoContent && len(bytes.TrimSpace(body)) == 0 {
		return nil
	}
	var result struct {
		Success   *bool           `json:"success"`
		ErrorCode *int            `json:"errorCode"`
		Error     json.RawMessage `json:"error"`
		Data      json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return fmt.Errorf("invalid yunzhijia sendMsgUrl response: %w", err)
	}
	hasError := len(result.Error) > 0 && string(result.Error) != "null" && string(result.Error) != `""`
	if (result.Success != nil && !*result.Success) || (result.ErrorCode != nil && *result.ErrorCode != 0) || hasError {
		code := 0
		if result.ErrorCode != nil {
			code = *result.ErrorCode
		}
		return fmt.Errorf("yunzhijia sendMsgUrl rejected message: errorCode=%d error=%.1024s", code, result.Error)
	}
	if result.Success == nil && result.ErrorCode == nil {
		var data struct {
			MsgID string `json:"msgId"`
		}
		if json.Unmarshal(result.Data, &data) != nil || data.MsgID == "" {
			return fmt.Errorf("yunzhijia sendMsgUrl response has no success acknowledgement")
		}
	}
	return nil
}
