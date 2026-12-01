package operations

import (
	"context"
	"strings"
	"testing"
	"time"

	"issue-desk-intake/server/internal/contract"
	"issue-desk-intake/server/internal/jobs"
)

// 追跡の通知は、届け先の端末が無ければ配信の失敗にせず、端末があるのに届かないときだけ失敗にする。
// 本文は通知で送れる300文字（UTF-16）に切る。どちらも、毎周期全件を失敗として送り直していたため。
func TestIssueTrackingNoticeDeliveryOutcome(t *testing.T) {
	hold := "question"
	reason := strings.Repeat("長い理由", 200)
	for _, tc := range []struct {
		name   string
		result map[string]any
		fail   bool
	}{
		{"届け先なし", map[string]any{"sent": 0, "failed": 0, "subscriptions": 0}, false},
		{"届いた", map[string]any{"sent": 1, "failed": 0, "subscriptions": 1}, false},
		{"届かない", map[string]any{"sent": 0, "failed": 1, "subscriptions": 1}, true},
		{"送る前の失敗", map[string]any{"sent": 0, "failed": 1, "subscriptions": 0}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			job := &jobs.Job{ID: 1, Repo: "owner/repo", Issue: 7, Title: "作業", Status: "held", HoldReason: &hold, View: map[string]any{}, Result: map[string]any{}, UpdatedAt: "1"}
			var body string
			tracker := &IssueTracking{
				Service: &Service{Now: func() time.Time { return time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC) }},
				List: func(context.Context, string, []string, int, int) ([]*jobs.Job, int, error) {
					return []*jobs.Job{job}, 1, nil
				},
				ReadJob: func(context.Context, string, int64) (*jobs.Job, error) { j := *job; return &j, nil },
				Detail: func(context.Context, string, int64) (map[string]any, error) {
					return map[string]any{"error": reason}, nil
				},
				Pull:    func(context.Context, string, int64) (map[string]any, error) { return nil, nil },
				Reserve: func(context.Context, *jobs.Job, []byte) (bool, error) { return true, nil },
				Notify: func(_ context.Context, n map[string]any) (map[string]any, error) {
					body, _ = n["body"].(string)
					return tc.result, nil
				},
			}
			err := tracker.Reconcile(t.Context())
			if (err != nil) != tc.fail {
				t.Fatalf("err=%v", err)
			}
			if tc.fail && !strings.Contains(err.Error(), "失敗1") {
				t.Fatalf("件数が誤りにありません: %v", err)
			}
			if body == "" || contract.UTF16Length(body) > 300 {
				t.Fatalf("本文の長さ: %d", contract.UTF16Length(body))
			}
		})
	}
}
