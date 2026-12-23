package tools

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func TestArchiveGroupMessagesBoundsAndScope(t *testing.T) {
	zone := time.FixedZone("Asia/Shanghai", 8*3600)
	now := time.Date(2026, 12, 16, 15, 0, 0, 0, zone)
	for _, test := range []struct {
		name, query, args string
		start, end        time.Time
	}{
		{"calendar", "把昨天和今天的群聊存一下", `{"range":"today_and_yesterday"}`,
			time.Date(2026, 12, 15, 0, 0, 0, 0, zone), now},
		{"rolling", "把最近三天的群消息归档", `{"range":"last_n_days","days":3}`, now.Add(-72 * time.Hour), now},
		{"invented days", "把最近的群消息归档", `{"range":"last_n_days","days":7}`, time.Time{}, time.Time{}},
		{"extra target", "把今天的群消息归档", `{"range":"today","kb_id":"other"}`, time.Time{}, time.Time{}},
		{"wrong calendar", "把昨天的群消息归档", `{"range":"today_and_yesterday"}`, time.Time{}, time.Time{}},
	} {
		t.Run(test.name, func(t *testing.T) {
			called := false
			tool := NewArchiveGroupMessagesTool(test.query, now, zone, func(_ context.Context, start, end time.Time) (string, error) {
				called = true
				if !start.Equal(test.start) || !end.Equal(test.end) {
					t.Fatalf("window: %v to %v, want %v to %v", start, end, test.start, test.end)
				}
				return "queued", nil
			})
			result, err := tool.Execute(context.Background(), json.RawMessage(test.args))
			if err != nil || called != !test.start.IsZero() || result.Success != called {
				t.Fatalf("called=%v result=%+v error=%v", called, result, err)
			}
		})
	}
}
