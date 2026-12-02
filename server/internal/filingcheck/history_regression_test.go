package filingcheck

import (
	"issue-desk-intake/server/internal/fleet"
	"strings"
	"testing"
)

func TestFilingHistoryDecisionPersistence(t *testing.T) {
	cases := []struct {
		name, body, first, second, reason string
		proceed                           bool
	}{
		{"訂正反映済み", "受入条件: 開始前に経路を確認する", "開始後に経路を確認する", "訂正: 開始前に経路を確認する", "訂正は本文に反映済み", true},
		{"後の指示が未反映", "受入条件: 経路を確認する", "経路を確認する", "食い違えば実装前に停止して報告する", "受入条件に停止・報告がなく、実装開始の条件に影響する", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newSiblingCheckFixture(t)
			f.d["body"] = tc.body
			f.d["messages"] = []any{
				Record{"role": "user", "at": "2026-12-01T00:00:00Z", "text": tc.first},
				Record{"role": "assistant", "at": "2026-12-01T00:01:00Z", "text": "参謀の報告"},
				Record{"role": "user", "at": "2026-12-01T00:02:00Z", "text": tc.second},
			}
			f.persist(t)
			f.answer = func(m Record) map[string]any {
				target := obj(m["target"])
				messages := fleet.Elements(obj(target["decisionContext"])["messages"])
				if target["body"] != tc.body || len(messages) != 3 {
					t.Fatalf("判定資料: %v", target)
				}
				for i, want := range []struct{ role, at, text string }{
					{"user", "2026-12-01T00:00:00Z", tc.first},
					{"assistant", "2026-12-01T00:01:00Z", "参謀の報告"},
					{"user", "2026-12-01T00:02:00Z", tc.second},
				} {
					got := obj(messages[i])
					if fleet.WholeNumber(got["order"]) != int64(i+1) || got["draftId"] != f.d["id"] || got["role"] != want.role || got["at"] != want.at || got["text"] != want.text || got["source"] != "conversation" {
						t.Fatalf("発言 %d: %v", i, got)
					}
				}
				out := allowed()
				out["proceed"], out["reason"] = tc.proceed, tc.reason
				return out
			}
			err := f.s.Check(t.Context(), f.d)
			saved := f.saved(t)
			if len(f.sent) != 1 {
				t.Fatalf("判定回数: %d", len(f.sent))
			}
			if tc.proceed {
				if err != nil || saved["filingCheckHold"] != nil || obj(saved["filingCheckCalls"])["outcome"] != "allowed" {
					t.Fatalf("許可: %v %v", err, saved)
				}
			} else {
				if err == nil || !strings.Contains(err.Error(), tc.reason) || obj(saved["filingCheckHold"])["reason"] != tc.reason || obj(saved["filingCheckCalls"])["outcome"] != "refused" {
					t.Fatalf("停止: %v %v", err, saved)
				}
			}
		})
	}
}
