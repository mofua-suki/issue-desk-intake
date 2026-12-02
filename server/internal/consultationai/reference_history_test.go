package consultationai

import (
	"context"
	"database/sql"
	"fmt"
	"issue-desk-intake/server/internal/ai"
	"issue-desk-intake/server/internal/fleet"
	"issue-desk-intake/server/internal/references"
	"strings"
	"testing"
)

func TestUnreadClosedHistoryStopsReadyAndIsAskedOnlyOnce(t *testing.T) {
	calls := 0
	s, d := testService(t, func(context.Context, ai.Request) (ai.Answer, error) {
		calls++
		v := reply()
		v["ready"], v["title"], v["body"], v["questions"] = true, "題名", "資料を確認した実装内容", []any{}
		return measuredAnswer(v), nil
	})
	config, _ := s.options.Config(context.Background())
	fleet.Object(config["intake"])["proxy"] = map[string]any{"enabled": true}
	s.options.ResolveNumbers = func(context.Context, Record) (any, error) {
		return []map[string]any{{"desk": float64(12), "resolution": "resolved", "historyUnread": true}}, nil
	}
	answer, e := s.Turn(context.Background(), d)
	if e != nil || calls != 2 || answer["ready"] != false || !strings.Contains(fleet.Text(answer["reply"]), references.HistoryUnreadNotice) || len(fleet.Elements(answer["questions"])) == 0 {
		t.Fatal(answer, e)
	}
	saved, _, e := s.options.Records.Get(context.Background(), "drafts", draftID)
	if e != nil {
		t.Fatal(e)
	}
	messages := fleet.Elements(saved["messages"])
	if len(fleet.Elements(fleet.Object(messages[0])["references"])) != 1 {
		t.Fatal("user発言に参照を保存しない", saved)
	}
	saved["messages"] = append(messages, map[string]any{"id": "u2", "role": "user", "text": "その依頼は仕様変更で閉じました。失敗ではありません。"})
	saved["revision"] = float64(1)
	saved["run"] = "run2"
	saved["status"] = "thinking"
	_, e = s.options.Records.Change(context.Background(), "drafts", draftID, func(*sql.Tx, Record) (Record, error) { return saved, nil })
	if e != nil {
		t.Fatal(e)
	}
	answer, e = s.Turn(context.Background(), saved)
	if e != nil || answer["ready"] != true {
		t.Fatal("返答後にも同じ経緯を聞き直した", answer, e)
	}
}

func TestUnreadHistoryQuestionRemainsControllerOwnedWhenAIAlreadyAskedIt(t *testing.T) {
	d := Record{"messages": []any{map[string]any{"role": "user", "references": []any{map[string]any{"desk": float64(12), "historyUnread": true}}}}}
	q := references.HistoryQuestion([]int64{12})
	answer := Record{"ready": true, "questions": []any{q}, "reply": "確認を終えました"}
	holdUnreadHistory(d, answer)
	if answer["ready"] != false || len(fleet.Elements(answer["questionReasons"])) != 1 || fleet.Object(fleet.Elements(answer["questionReasons"])[0])["controller"] != true {
		t.Fatal(answer)
	}
}

func TestReferenceNumberQuestionIdentity(t *testing.T) {
	calls := 0
	s, d := testService(t, func(_ context.Context, request ai.Request) (ai.Answer, error) {
		calls++
		v := reply()
		if calls == 1 {
			v["reply"] = "owner/app#7（共通番号7）の経緯を教えてください"
			v["questions"] = []any{"owner/app#7（共通番号7）の経緯を教えてください"}
		} else {
			if !strings.Contains(request.Input, `"desk":8`) || !strings.Contains(request.Input, `"number":7`) {
				t.Error("照合済み参照が再判断に渡らない")
			}
			v["reply"] = "owner/app#7は共通番号8の依頼として確認しました"
			v["questions"] = []any{"実装対象を教えてください"}
		}
		return measuredAnswer(v), nil
	})
	s.options.ResolveNumbers = func(context.Context, Record) (any, error) {
		return []map[string]any{
			{"desk": float64(7), "project": "owner/app", "number": float64(3), "resolution": "resolved"},
			{"desk": float64(8), "project": "owner/app", "number": float64(7), "resolution": "resolved"},
		}, nil
	}
	fleet.Object(fleet.Elements(d["messages"])[0])["text"] = "共通番号7 と owner/app#7 の対応を検討してください"
	answer, err := s.Turn(context.Background(), d)
	if err != nil || calls < 2 || !strings.Contains(fleet.Text(answer["reply"]), "共通番号8") || strings.Contains(fleet.Text(answer["reply"]), "共通番号7）の経緯") {
		t.Fatal(calls, answer, err)
	}
	for _, q := range fleet.Elements(answer["questions"]) {
		if strings.Contains(fleet.Text(q), "共通番号7）の経緯") {
			t.Fatal(answer)
		}
	}
	saved, _, err := s.options.Records.Get(context.Background(), "drafts", draftID)
	if err != nil {
		t.Fatal(err)
	}
	refs := fleet.Elements(fleet.Object(fleet.Elements(saved["messages"])[0])["references"])
	if len(refs) != 2 || fleet.Number(fleet.Object(refs[0])["desk"]) != 7 || fleet.Number(fleet.Object(refs[1])["number"]) != 7 || fleet.Number(fleet.Object(refs[1])["desk"]) != 8 {
		t.Fatal(refs)
	}
}

func TestReferenceNumberQuestionIdentityStatement(t *testing.T) {
	for _, split := range []bool{false, true} {
		t.Run(map[bool]string{false: "同じフィールド", true: "別フィールド"}[split], func(t *testing.T) {
			calls := 0
			s, d := testService(t, func(_ context.Context, request ai.Request) (ai.Answer, error) {
				calls++
				v := reply()
				if calls == 1 {
					v["reply"] = "owner/app#7は共通番号7です。経緯を教えてください"
					v["questions"] = []any{"owner/app#7は共通番号7です。経緯を教えてください"}
					if split {
						v["reply"] = "owner/app#7は共通番号7です。"
						v["questions"] = []any{"その経緯を教えてください"}
					}
				} else {
					if !strings.Contains(request.Input, `"desk":8`) || !strings.Contains(request.Input, `"number":7`) {
						t.Error("照合済み参照が再判断に渡らない")
					}
					v["reply"] = "owner/app#7は共通番号8の依頼として確認しました"
					v["questions"] = []any{"実装対象を教えてください"}
				}
				return measuredAnswer(v), nil
			})
			s.options.ResolveNumbers = func(context.Context, Record) (any, error) {
				return []map[string]any{
					{"desk": float64(7), "project": "owner/app", "number": float64(3), "resolution": "resolved"},
					{"desk": float64(8), "project": "owner/app", "number": float64(7), "resolution": "resolved"},
				}, nil
			}
			fleet.Object(fleet.Elements(d["messages"])[0])["text"] = "共通番号7 と owner/app#7 の対応を検討してください"
			answer, err := s.Turn(context.Background(), d)
			if err != nil || calls < 2 || !strings.Contains(fleet.Text(answer["reply"]), "共通番号8") || strings.Contains(fleet.Text(answer["reply"]), "共通番号7です") {
				t.Fatal(calls, answer, err)
			}
			for _, q := range fleet.Elements(answer["questions"]) {
				if strings.Contains(fleet.Text(q), "経緯を教えてください") {
					t.Fatal(answer)
				}
			}
			saved, _, err := s.options.Records.Get(context.Background(), "drafts", draftID)
			if err != nil {
				t.Fatal(err)
			}
			refs := fleet.Elements(fleet.Object(fleet.Elements(saved["messages"])[0])["references"])
			if len(refs) != 2 || fleet.Number(fleet.Object(refs[0])["desk"]) != 7 || fleet.Number(fleet.Object(refs[1])["number"]) != 7 || fleet.Number(fleet.Object(refs[1])["desk"]) != 8 {
				t.Fatal(refs)
			}
		})
	}
}

func TestReferenceNumberQuestionIdentityCorrespondence(t *testing.T) {
	calls := 0
	s, d := testService(t, func(_ context.Context, request ai.Request) (ai.Answer, error) {
		calls++
		v := reply()
		if calls == 1 {
			v["reply"] = "owner/app#7は共通番号7に対応します。その経緯を教えてください"
			v["questions"] = []any{"その経緯を教えてください"}
		} else {
			if !strings.Contains(request.Input, `"desk":8`) || !strings.Contains(request.Input, `"number":7`) {
				t.Error("照合済み参照が再判断に渡らない")
			}
			v["reply"] = "owner/app#7は共通番号8の依頼として確認しました"
			v["questions"] = []any{"実装対象を教えてください"}
		}
		return measuredAnswer(v), nil
	})
	s.options.ResolveNumbers = func(context.Context, Record) (any, error) {
		return []map[string]any{
			{"desk": float64(7), "project": "owner/app", "number": float64(3), "resolution": "resolved"},
			{"desk": float64(8), "project": "owner/app", "number": float64(7), "resolution": "resolved"},
		}, nil
	}
	fleet.Object(fleet.Elements(d["messages"])[0])["text"] = "共通番号7 と owner/app#7 の対応を検討してください"
	answer, err := s.Turn(context.Background(), d)
	if err != nil || calls != 2 || !strings.Contains(fleet.Text(answer["reply"]), "共通番号8") || strings.Contains(fleet.Text(answer["reply"]), "その経緯") {
		t.Fatal(calls, answer, err)
	}
	for _, q := range fleet.Elements(answer["questions"]) {
		if strings.Contains(fleet.Text(q), "その経緯") {
			t.Fatal(answer)
		}
	}
}

func TestReferenceNumberQuestionIdentityDoubleNegativeCorrespondence(t *testing.T) {
	for _, wording := range []string{"しないわけではありません", "しないことはありません"} {
		t.Run(wording, func(t *testing.T) {
			calls := 0
			s, d := testService(t, func(context.Context, ai.Request) (ai.Answer, error) {
				calls++
				v := reply()
				if calls == 1 {
					v["reply"] = "owner/app#7は共通番号7に対応" + wording + "。共通番号7の経緯を教えてください"
					v["questions"] = []any{"共通番号7の経緯を教えてください"}
				} else {
					v["reply"] = "owner/app#7は共通番号8に対応します。"
					v["questions"] = []any{"実装対象を教えてください"}
				}
				return measuredAnswer(v), nil
			})
			s.options.ResolveNumbers = func(context.Context, Record) (any, error) {
				return []map[string]any{
					{"desk": float64(7), "project": "owner/app", "number": float64(3), "resolution": "resolved"},
					{"desk": float64(8), "project": "owner/app", "number": float64(7), "resolution": "resolved"},
				}, nil
			}
			fleet.Object(fleet.Elements(d["messages"])[0])["text"] = "共通番号7 と owner/app#7 の対応を検討してください"
			answer, err := s.Turn(context.Background(), d)
			if err != nil || calls != 2 || fleet.Text(answer["reply"]) != "owner/app#7は共通番号8に対応します。" || len(fleet.Elements(answer["questions"])) != 1 || fleet.Text(fleet.Elements(answer["questions"])[0]) != "実装対象を教えてください" {
				t.Fatal(calls, answer, err)
			}
		})
	}
}

func TestReferenceNumberQuestionIdentityNegativeCorrespondence(t *testing.T) {
	calls := 0
	s, d := testService(t, func(context.Context, ai.Request) (ai.Answer, error) {
		calls++
		v := reply()
		v["reply"] = "owner/app#7は共通番号7に対応しません。共通番号7の経緯を教えてください"
		v["questions"] = []any{"共通番号7の経緯を教えてください"}
		return measuredAnswer(v), nil
	})
	s.options.ResolveNumbers = func(context.Context, Record) (any, error) {
		return []map[string]any{
			{"desk": float64(7), "project": "owner/app", "number": float64(3), "resolution": "resolved"},
			{"desk": float64(8), "project": "owner/app", "number": float64(7), "resolution": "resolved"},
		}, nil
	}
	fleet.Object(fleet.Elements(d["messages"])[0])["text"] = "共通番号7 と owner/app#7 の対応を検討してください"
	answer, err := s.Turn(context.Background(), d)
	if err != nil || calls != 1 || fleet.Text(answer["reply"]) != "owner/app#7は共通番号7に対応しません。共通番号7の経緯を教えてください" || len(fleet.Elements(answer["questions"])) != 1 || fleet.Text(fleet.Elements(answer["questions"])[0]) != "共通番号7の経緯を教えてください" {
		t.Fatal(calls, answer, err)
	}
}

func TestReferenceNumberQuestionIdentityPreservesReferencedQuestion(t *testing.T) {
	calls := 0
	s, d := testService(t, func(context.Context, ai.Request) (ai.Answer, error) {
		calls++
		v := reply()
		v["reply"] = "共通番号7の経緯を教えてください"
		v["questions"] = []any{"共通番号7の経緯を教えてください"}
		return measuredAnswer(v), nil
	})
	fleet.Object(fleet.Elements(d["messages"])[0])["text"] = "共通番号7 と owner/app#7 を検討してください"
	s.options.ResolveNumbers = func(context.Context, Record) (any, error) {
		return []map[string]any{{"desk": float64(7), "number": float64(3), "project": "owner/app", "resolution": "resolved"}, {"desk": float64(8), "number": float64(7), "project": "owner/app", "resolution": "resolved"}}, nil
	}
	answer, err := s.Turn(context.Background(), d)
	if err != nil || calls != 1 || !strings.Contains(fleet.Text(answer["reply"]), "共通番号7の経緯") {
		t.Fatal(calls, answer, err)
	}
}

func TestReferenceNumberQuestionIdentityFailedRepairStops(t *testing.T) {
	calls := 0
	s, d := testService(t, func(context.Context, ai.Request) (ai.Answer, error) {
		calls++
		v := reply()
		v["reply"] = "共通番号 #7 の閉じた理由を教えてください"
		v["questions"] = []any{"共通番号 #7 の閉じた理由を教えてください"}
		return measuredAnswer(v), nil
	})
	fleet.Object(fleet.Elements(d["messages"])[0])["text"] = "owner/app#7 の対応を検討してください"
	s.options.ResolveNumbers = func(context.Context, Record) (any, error) {
		return []map[string]any{{"desk": float64(8), "number": float64(7), "project": "owner/app", "resolution": "resolved"}}, nil
	}
	answer, err := s.Turn(context.Background(), d)
	if err == nil || answer != nil || calls != 2 {
		t.Fatal(calls, answer, err)
	}
}

func TestReferenceNumberQuestionIdentityReadLimitStops(t *testing.T) {
	calls := 0
	s, d := testService(t, func(context.Context, ai.Request) (ai.Answer, error) {
		calls++
		v := reply()
		v["reply"] = "共通番号7の経緯を教えてください"
		v["questions"] = []any{"共通番号7の経緯を教えてください"}
		v["readFiles"] = []any{"repo-search"}
		return measuredAnswer(v), nil
	})
	fleet.Object(fleet.Elements(d["messages"])[0])["text"] = "owner/app#7 の対応を検討してください"
	s.options.ResolveNumbers = func(context.Context, Record) (any, error) {
		return []map[string]any{{"desk": float64(8), "number": float64(7), "project": "owner/app", "resolution": "resolved"}}, nil
	}
	answer, err := s.Turn(context.Background(), d)
	if err == nil || answer != nil || calls != 3 {
		t.Fatal(calls, answer, err)
	}
}

func TestReferenceNumberQuestionIdentityForeignReference(t *testing.T) {
	calls := 0
	s, d := testService(t, func(context.Context, ai.Request) (ai.Answer, error) {
		calls++
		v := reply()
		if calls == 1 {
			v["reply"] = "共通番号7の経緯を教えてください"
			v["questions"] = []any{"共通番号7の経緯を教えてください"}
		} else {
			v["reply"] = "別リポジトリの参照を確認しました"
			v["questions"] = []any{"対象の作業を教えてください"}
		}
		return measuredAnswer(v), nil
	})
	fleet.Object(fleet.Elements(d["messages"])[0])["text"] = "other/repo#7 を参照してください"
	s.options.ResolveNumbers = func(context.Context, Record) (any, error) { return []map[string]any{}, nil }
	answer, err := s.Turn(context.Background(), d)
	if err != nil || calls != 2 || strings.Contains(fleet.Text(answer["reply"]), "共通番号7の経緯") {
		t.Fatal(calls, answer, err)
	}
}

func TestLongReferenceHistoryEvidence(t *testing.T) {
	for _, missing := range []bool{false, true} {
		t.Run(map[bool]string{false: "確認可能", true: "出典不足"}[missing], func(t *testing.T) {
			comments := []references.Record{}
			for i := 1; i <= 12; i++ {
				comments = append(comments, references.Record{"id": i, "body": fmt.Sprintf("検討経過 %d を確認しました", i), "created_at": "2026-11-02T00:00:00Z", "updated_at": "2026-11-02T00:00:00Z", "user": references.Record{"id": float64(2), "login": "fixture-author"}})
			}
			decision := references.Record{"id": 101, "body": "周期短縮は取り下げ、即時反映を維持する", "created_at": "2026-11-02T00:00:00Z", "updated_at": "2026-11-02T00:00:00Z", "user": references.Record{"id": float64(2), "login": "fixture-author"}}
			if missing {
				delete(decision, "created_at")
			}
			comments = append(comments, decision)
			history, complete := references.HistoryFromRecords(references.Record{"closeReason": "仕様変更"}, comments, func(u references.Record) bool { return u["id"] == float64(2) })
			s, d := testService(t, func(_ context.Context, request ai.Request) (ai.Answer, error) {
				if !missing && (!strings.Contains(request.Input, "周期短縮は取り下げ") || !strings.Contains(request.Input, "ID=101") || !strings.Contains(request.Input, "検討経過 12") || !strings.Contains(request.Input, "T1=2026-11-02T00:00:00Z")) {
					t.Error("判断と出典が受付AIへ渡らない")
				}
				v := reply()
				v["ready"], v["title"], v["body"], v["questions"] = true, "題名", "即時反映を実装する", []any{}
				return measuredAnswer(v), nil
			})
			s.options.ResolveNumbers = func(context.Context, Record) (any, error) {
				return references.LimitHistories([]references.Record{{"desk": float64(12), "resolution": "resolved", "history": history, "historyUnread": !complete}}), nil
			}
			answer, err := s.Turn(context.Background(), d)
			if err != nil {
				t.Fatal(err)
			}
			if !missing && answer["ready"] != true {
				t.Fatal(answer)
			}
			if missing {
				text := fleet.Text(answer["reply"])
				if answer["ready"] != false || !strings.Contains(text, "取得できなかった箇所") || !strings.Contains(text, "担当者") || !strings.Contains(text, "再確認方法") {
					t.Fatal(answer)
				}
			}
		})
	}
}
