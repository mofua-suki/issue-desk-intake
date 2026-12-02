package consultationai

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"issue-desk-intake/server/internal/ai"
	"issue-desk-intake/server/internal/auth"
	"issue-desk-intake/server/internal/completionplan"
	"issue-desk-intake/server/internal/consultations"
	"issue-desk-intake/server/internal/filing"
	"issue-desk-intake/server/internal/fleet"
)

func TestQuestionlessRecovery(t *testing.T) {
	const candidateID = "22222222-2222-4222-8222-222222222222"
	const candidateRef = "owner/app:" + candidateID
	saveCandidate := func(t *testing.T, s *Service, d Record) Record {
		t.Helper()
		ctx := context.Background()
		candidate := Record{"id": candidateID, "project": "owner/app", "status": "draft", "body": "保存済み候補本文"}
		if _, err := s.options.Records.Change(ctx, "drafts", candidateID, func(*sql.Tx, Record) (Record, error) { return candidate, nil }); err != nil {
			t.Fatal(err)
		}
		if err := s.save(ctx, d, Record{"duplicateHints": []any{Record{"label": "下書き " + candidateID}}}); err != nil {
			t.Fatal(err)
		}
		return candidate
	}

	t.Run("上限と根拠不足", func(t *testing.T) {
		calls := 0
		s, d := testService(t, func(_ context.Context, _ ai.Request) (ai.Answer, error) {
			calls++
			return measuredAnswer(map[string]any{"response": map[string]any{"ready": false, "reply": "根拠が不足しています", "questions": []any{}}}), nil
		})
		out, err := s.Turn(context.Background(), d)
		if err != nil {
			t.Fatal(err)
		}
		if calls != 3 {
			t.Fatalf("呼び出し回数 = %d", calls)
		}
		questions := fleet.Elements(out["questions"])
		reasons := fleet.Elements(out["questionReasons"])
		if len(reasons) != 1 || fleet.Object(reasons[0])["controller"] != true {
			t.Fatalf("質問の理由: %v", reasons)
		}
		if len(questions) != 1 || !strings.Contains(fleet.Text(questions[0]), "受付担当") || !strings.Contains(fleet.Text(questions[0]), "根拠") {
			t.Fatalf("質問: %v", questions)
		}
	})
	for _, reading := range []struct {
		name string
		read bool
	}{
		{name: "追加読取の記録あり", read: true},
		{name: "追加読取の入力記録なし"},
	} {
		t.Run(reading.name, func(t *testing.T) {
			for _, followup := range []struct {
				name  string
				ready bool
				calls int
			}{
				{name: "新しい発言で2回再処理できる", calls: 3},
				{name: "新しい発言の最初の起票可を維持する", ready: true, calls: 1},
			} {
				t.Run(followup.name, func(t *testing.T) {
					ctx := t.Context()
					calls, nextTurn := 0, false
					s, d := testService(t, func(_ context.Context, req ai.Request) (ai.Answer, error) {
						calls++
						if nextTurn && !strings.Contains(req.Input, "新しい発言") {
							t.Error("新しい発言が入力にありません")
						}
						answer := reply()
						answer["questions"] = []any{}
						answer["ready"] = nextTurn && followup.ready
						answer["reply"] = "対象が未確定です"
						if reading.read && !nextTurn && calls == 1 {
							answer["readFiles"] = []any{Record{"file": "README.md", "mode": "lines", "start": 2, "end": 2}}
						}
						if answer["ready"] == true {
							answer["reply"], answer["title"], answer["body"] = "起票できます", "設定の変更", "実装内容"
						}
						return measuredAnswer(answer), nil
					})
					s.options.Reference = nil
					firstCalls := 3
					if reading.read {
						firstCalls++ // 追加読取を要求する回答
					}
					first, err := s.Turn(ctx, d)
					if err != nil || calls != firstCalls || !hasQuestion(first["questions"]) {
						t.Fatalf("最初の発言で再処理を2回使い切れません: 呼び出し=%d 回答=%v エラー=%v", calls, first, err)
					}
					saved, found, err := s.options.Records.Get(ctx, "drafts", draftID)
					if err != nil || !found {
						t.Fatalf("最初の回答後の相談を読めません: %v", err)
					}
					resumed, err := s.Turn(ctx, saved)
					if err != nil || calls != firstCalls || !hasQuestion(resumed["questions"]) {
						t.Fatalf("同じ発言での再開: 呼び出し=%d 回答=%v エラー=%v", calls, resumed, err)
					}
					d, err = s.options.Records.Change(ctx, "drafts", draftID, func(_ *sql.Tx, current Record) (Record, error) {
						if !reading.read {
							// 回答保存は読取なしでも inputs を作るため、入力記録が欠けた状態を作る。
							reads := fleet.Object(fleet.Object(current["consultationBudget"])["contextRead"])
							delete(reads, "inputs")
							reads["answerPending"] = false
						}
						current["messages"] = append(fleet.Elements(current["messages"]), Record{"role": "user", "id": "u2", "text": "新しい発言"})
						return current, nil
					})
					if err != nil {
						t.Fatal(err)
					}
					calls, nextTurn = 0, true
					out, err := s.Turn(ctx, d)
					if err != nil || calls != followup.calls || out["ready"] != followup.ready {
						t.Fatalf("新しい発言への回答: 呼び出し=%d（期待=%d） ready=%v（期待=%v） エラー=%v", calls, followup.calls, out["ready"], followup.ready, err)
					}
				})
			}
		})
	}
	t.Run("失敗後に同じ発言で再開しても再処理は合計2回まで", func(t *testing.T) {
		ctx := t.Context()
		calls := 0
		callErr := errors.New("再処理の呼び出しに失敗")
		s, d := testService(t, func(context.Context, ai.Request) (ai.Answer, error) {
			calls++
			answer := measuredAnswer(Record{"ready": false, "reply": "対象が未確定", "questions": []any{}})
			if calls == 2 {
				return answer, callErr
			}
			return answer, nil
		})
		oldInputs := []any{digest(fleet.Text(fleet.Object(fleet.Elements(d["messages"])[0])["text"]))}
		d, err := s.options.Records.Change(ctx, "drafts", draftID, func(_ *sql.Tx, current Record) (Record, error) {
			current["consultationBudget"] = Record{"contextRead": Record{
				"inputs": oldInputs, "questionlessRetries": 2, "questionlessRetryInput": "u",
			}}
			current["messages"] = append(fleet.Elements(current["messages"]), Record{"role": "user", "id": "u2", "text": "新しい発言"})
			return current, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Turn(ctx, d); !errors.Is(err, callErr) || calls != 2 {
			t.Fatalf("再処理の失敗: 呼び出し=%d エラー=%v", calls, err)
		}
		d, err = s.options.Records.Change(ctx, "drafts", draftID, func(_ *sql.Tx, current Record) (Record, error) {
			// 回答保存で更新される inputs だけを、前の発言しか含まない状態に戻す。
			reads := fleet.Object(fleet.Object(current["consultationBudget"])["contextRead"])
			reads["inputs"] = oldInputs
			return current, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		out, err := s.Turn(ctx, d)
		if err != nil || calls != 4 || !hasQuestion(out["questions"]) {
			t.Fatalf("同じ発言での再開: 呼び出し=%d（期待=4） 回答=%v エラー=%v", calls, out, err)
		}
	})
	t.Run("再処理後に起票可で新規プロジェクトが必要でも質問を足さない", func(t *testing.T) {
		calls := 0
		s, d := testService(t, func(context.Context, ai.Request) (ai.Answer, error) {
			calls++
			answer := Record{"ready": false, "reply": "対象が未確定", "questions": []any{}}
			if calls == 2 {
				answer["ready"] = true
				answer["title"], answer["body"] = "新規プロジェクト", "実装内容"
				answer["newProject"] = Record{"needed": true}
			}
			return measuredAnswer(Record{"response": answer}), nil
		})
		out, err := s.Turn(t.Context(), d)
		if err != nil || calls != 2 || fleet.Object(out["newProject"])["needed"] != true ||
			out["ready"] != false || len(fleet.Elements(out["questions"])) != 0 {
			t.Fatalf("新規プロジェクトでの停止: 呼び出し=%d 回答=%v エラー=%v", calls, out, err)
		}
	})
	t.Run("再処理後に新規プロジェクトで停止したときは重複候補を提示しない", func(t *testing.T) {
		ctx := context.Background()
		calls := 0
		s, d := testService(t, func(context.Context, ai.Request) (ai.Answer, error) {
			calls++
			answer := Record{"ready": false, "reply": "対象が未確定", "questions": []any{}}
			if calls == 2 {
				answer["newProject"] = Record{"needed": true}
			}
			return measuredAnswer(Record{"response": answer}), nil
		})
		candidate := saveCandidate(t, s, d)
		out, err := s.Turn(ctx, d)
		if err != nil {
			t.Fatal(err)
		}
		if calls != 2 || fleet.Object(out["newProject"])["needed"] != true {
			t.Fatalf("呼び出し=%d 回答=%v", calls, out)
		}
		if strings.Contains(fleet.Text(out["reply"]), candidateID) {
			t.Fatalf("候補が提示されました: %v", out)
		}
		stored, found, err := s.options.Records.Get(ctx, "drafts", candidateID)
		if err != nil || !found || stored["body"] != candidate["body"] || stored["status"] != candidate["status"] {
			t.Fatalf("候補が保持されない: %v %v", stored, err)
		}
	})
	t.Run("再処理で具体的な質問を返す", func(t *testing.T) {
		calls := 0
		s, d := testService(t, func(_ context.Context, _ ai.Request) (ai.Answer, error) {
			calls++
			value := map[string]any{"ready": false, "reply": "対象版が未確定", "questions": []any{}}
			if calls == 2 {
				value["questions"] = []any{"依頼者は対象の版をどれにしますか"}
			}
			return measuredAnswer(map[string]any{"response": value}), nil
		})
		out, err := s.Turn(context.Background(), d)
		if err != nil {
			t.Fatal(err)
		}
		questions := fleet.Elements(out["questions"])
		if calls != 2 || len(questions) != 1 || questions[0] != "依頼者は対象の版をどれにしますか" {
			t.Fatalf("呼び出し=%d 回答=%v", calls, out)
		}
	})
	t.Run("読取枠終了後の未確定回答", func(t *testing.T) {
		calls := 0
		s, d := testService(t, func(_ context.Context, _ ai.Request) (ai.Answer, error) {
			calls++
			return measuredAnswer(map[string]any{"response": map[string]any{"ready": false, "reply": "対象版の根拠が不足", "questions": []any{}}}), nil
		})
		d["consultationBudget"] = Record{"contextRead": Record{"rounds": float64(12), "ended": true, "inputs": []any{}}}
		out, err := s.Turn(context.Background(), d)
		if err != nil {
			t.Fatal(err)
		}
		questions := fleet.Elements(out["questions"])
		if calls > 3 || out["ready"] == true || len(questions) != 1 || !strings.Contains(fleet.Text(questions[0]), "受付担当") {
			t.Fatalf("読取枠終了: calls=%d out=%v", calls, out)
		}
	})
	t.Run("保存済み重複候補", func(t *testing.T) {
		ctx := context.Background()
		s, d := testService(t, func(_ context.Context, _ ai.Request) (ai.Answer, error) {
			return measuredAnswer(map[string]any{"response": map[string]any{"ready": false, "reply": "対象が未確定", "questions": []any{}}}), nil
		})
		const candidateID = "22222222-2222-4222-8222-222222222222"
		candidate := Record{"id": candidateID, "project": "owner/app", "status": "draft", "body": "保存済み候補本文"}
		if _, err := s.options.Records.Change(ctx, "drafts", candidateID, func(*sql.Tx, Record) (Record, error) { return candidate, nil }); err != nil {
			t.Fatal(err)
		}
		const foreignID = "33333333-3333-4333-8333-333333333333"
		foreign := Record{"id": foreignID, "project": "owner/other", "status": "submitted"}
		if _, err := s.options.Records.Change(ctx, "drafts", foreignID, func(*sql.Tx, Record) (Record, error) { return foreign, nil }); err != nil {
			t.Fatal(err)
		}
		d["duplicateHints"] = []any{Record{"label": "下書き " + candidateID}, Record{"label": "下書き " + foreignID}}
		if _, err := s.options.Records.Change(ctx, "drafts", draftID, func(_ *sql.Tx, current Record) (Record, error) {
			current["duplicateHints"] = d["duplicateHints"]
			return current, nil
		}); err != nil {
			t.Fatal(err)
		}
		out, err := s.Turn(ctx, d)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(fleet.Text(out["reply"]), candidateID) || !strings.Contains(fleet.Text(out["reply"]), "統合") || !strings.Contains(fleet.Text(out["reply"]), foreignID) {
			t.Fatalf("候補の提案: %v", out)
		}
		foreignStored, found, err := s.options.Records.Get(ctx, "drafts", foreignID)
		if err != nil || !found || fleet.Text(foreignStored["project"]) != "owner/other" {
			t.Fatalf("別プロジェクトの候補が保持されない: %v %v", foreignStored, err)
		}
		stored, found, err := s.options.Records.Get(ctx, "drafts", candidateID)
		if err != nil || !found || stored["body"] != candidate["body"] || stored["status"] != candidate["status"] {
			t.Fatalf("候補が保持されない: %v %v", stored, err)
		}
	})

	t.Run("再処理の呼び出し枠がないときも保存済み重複候補を提案する", func(t *testing.T) {
		ctx := context.Background()
		calls := 0
		s, d := testService(t, func(_ context.Context, _ ai.Request) (ai.Answer, error) {
			calls++
			return measuredAnswer(map[string]any{"response": map[string]any{"ready": false, "reply": "対象が未確定", "questions": []any{}}}), nil
		})
		config, err := s.options.Config(ctx)
		if err != nil {
			t.Fatal(err)
		}
		fleet.Object(config["intake"])["consultationBudget"] = Record{"calls": 2}
		candidate := saveCandidate(t, s, d)
		out, err := s.Turn(ctx, d)
		if err != nil {
			t.Fatal(err)
		}
		if calls != 1 {
			t.Fatalf("呼び出し回数 = %d", calls)
		}
		got := fleet.Text(out["reply"])
		if !strings.Contains(got, "owner/app:"+candidateID) || !strings.Contains(got, "統合") {
			t.Fatalf("候補の提案: %s", got)
		}
		stored, found, err := s.options.Records.Get(ctx, "drafts", candidateID)
		if err != nil || !found || stored["body"] != candidate["body"] || stored["status"] != candidate["status"] {
			t.Fatalf("候補が保持されない: %v %v", stored, err)
		}
	})

	t.Run("読取枠終了時の保存済み重複候補", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			readMore bool
			reply    string
		}{
			{name: "再処理枠のない最終回答", reply: "対象が未確定"},
			{name: "最終回答で追加資料を要求", readMore: true, reply: "対象が未確定"},
			{name: "回答に記載済みの候補", readMore: true, reply: "下書き " + candidateID + " との統合を検討してください。"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				ctx := context.Background()
				calls := 0
				s, d := testService(t, func(_ context.Context, req ai.Request) (ai.Answer, error) {
					calls++
					if !strings.Contains(req.Input, "追加読取の枠は終了しました") {
						t.Error("最終回答の指示がありません")
					}
					v := Record{"ready": false, "reply": tc.reply, "questions": []any{}}
					if tc.readMore {
						v["readFiles"] = []any{Record{"file": "README.md", "mode": "lines", "start": 1, "end": 1}}
					}
					return measuredAnswer(map[string]any{"response": v}), nil
				})
				config, err := s.options.Config(ctx)
				if err != nil {
					t.Fatal(err)
				}
				fleet.Object(config["intake"])["consultationBudget"] = Record{"calls": 2}
				d["consultationBudget"] = Record{"contextRead": Record{"rounds": 12, "ended": true, "inputs": []any{}}}
				candidate := saveCandidate(t, s, d)
				out, err := s.Turn(ctx, d)
				if err != nil {
					t.Fatal(err)
				}
				got := fleet.Text(out["reply"])
				if calls != 1 || out["ready"] == true || !hasQuestion(out["questions"]) || len(fleet.Elements(out["readFiles"])) != 0 {
					t.Fatalf("呼び出し=%d 回答=%v", calls, out)
				}
				if tc.readMore && !strings.Contains(got, "追加資料の確認枠を終了しました") {
					t.Fatalf("資料要求が終了していません: %s", got)
				}
				if strings.Count(got, candidateID) != 1 || !strings.Contains(got, "統合") ||
					(!strings.Contains(tc.reply, candidateID) && !strings.Contains(got, candidateRef)) {
					t.Fatalf("候補の提案: %s", got)
				}
				stored, found, err := s.options.Records.Get(ctx, "drafts", candidateID)
				if err != nil || !found || stored["body"] != candidate["body"] || stored["status"] != candidate["status"] {
					t.Fatalf("候補が保持されない: %v %v", stored, err)
				}
			})
		}
	})

	t.Run("読取終了時の既存質問と停止例外", func(t *testing.T) {
		for _, kind := range []string{"既存質問", "保留", "分割の子", "新規プロジェクト"} {
			t.Run(kind, func(t *testing.T) {
				calls := 0
				s, d := testService(t, func(context.Context, ai.Request) (ai.Answer, error) {
					calls++
					v := map[string]any{"ready": false, "questions": []any{}, "readFiles": []any{Record{"file": "README.md", "mode": "lines", "start": 1, "end": 1}}}
					if kind == "既存質問" {
						v["questions"] = []any{"対象版はどれですか"}
					}
					if kind == "新規プロジェクト" {
						v["newProject"] = Record{"needed": true}
					}
					return measuredAnswer(map[string]any{"response": v}), nil
				})
				if kind == "保留" {
					d["hold"] = true
				}
				if kind == "分割の子" {
					d["parentSplit"] = "parent"
				}
				d["consultationBudget"] = Record{"contextRead": Record{"rounds": float64(12), "ended": true, "inputs": []any{}}}
				saveCandidate(t, s, d)
				out, err := s.Turn(context.Background(), d)
				if err != nil {
					t.Fatal(err)
				}
				questions := fleet.Elements(out["questions"])
				if calls != 1 || out["ready"] == true {
					t.Fatalf("calls=%d result=%v", calls, out)
				}
				if strings.Contains(fleet.Text(out["reply"]), candidateID) {
					t.Fatalf("候補が提示されました: %v", out)
				}
				if kind == "既存質問" {
					if len(questions) != 1 || questions[0] != "対象版はどれですか" {
						t.Fatal(out)
					}
				} else if len(questions) != 0 {
					t.Fatal(out)
				}
			})
		}
	})

	t.Run("質問なし回答で未了承の計画を起票しない", func(t *testing.T) {
		ctx := context.Background()
		p := approvalFixture()
		p.Steps[0].Prerequisite = "実装担当が着手前に未確認事項を確認し、食い違えば停止・報告する"
		s, d := testService(t, func(context.Context, ai.Request) (ai.Answer, error) {
			v := reply()
			v["ready"], v["questions"], v["completionPlan"] = false, []any{}, p.Record()
			return measuredAnswer(v), nil
		})
		s.options.Reference = nil
		d["completionPlan"], d["completionPlanVersion"] = p.Record(), 1
		d["messages"] = []any{presentation(p)}
		if _, err := s.options.Records.Change(ctx, "drafts", draftID, func(*sql.Tx, Record) (Record, error) { return copyRecord(d), nil }); err != nil {
			t.Fatal(err)
		}
		out, err := s.Turn(ctx, d)
		if err != nil {
			t.Fatal(err)
		}
		if out["ready"] != false || len(fleet.Elements(out["questions"])) == 0 || out["completionApproval"] != nil {
			t.Fatalf("未了承の計画: %v", out)
		}
		current := copyRecord(d)
		for k, v := range out {
			current[k] = v
		}
		current["title"], current["body"] = "対象設定の変更", "確認する条件"
		current["changeScope"] = Record{"known": true, "paths": []any{"a.go"}, "reason": ""}
		_, err = filing.Prepare(ctx, filing.BuildConfig{Config: map[string]any{"model": "test-model"}}, current)
		if err == nil || !strings.Contains(err.Error(), "明示確認") {
			t.Fatalf("未了承の起票を拒否できません: %v", err)
		}
	})

	t.Run("再処理後の了承と個別承認", func(t *testing.T) {
		for _, state := range []string{"計画なし", "未了承", "個別承認待ち"} {
			t.Run(state, func(t *testing.T) {
				p := completionFixture()
				if state == "個別承認待ち" {
					p.Approvals = []completionplan.Approval{{ID: "protected", Category: "permission", Phase: "after_diff", Target: "設定", Operation: "変更", Condition: "差分の確認"}}
				}
				calls := 0
				s, d := testService(t, func(context.Context, ai.Request) (ai.Answer, error) {
					calls++
					v := reply()
					v["ready"], v["questions"], v["completionPlan"] = calls > 1, []any{}, p.Record()
					v["title"], v["body"] = "設定の変更", "実装内容"
					if state == "計画なし" {
						delete(v, "completionPlan")
					}
					return measuredAnswer(v), nil
				})
				s.options.Reference = nil
				if state != "計画なし" {
					d["completionPlan"] = p.Record()
					d["messages"] = []any{presentation(p)}
				}
				if state == "個別承認待ち" {
					d["messages"] = append(fleet.Elements(d["messages"]), explicitReply("u", "A"))
				}
				if _, err := s.options.Records.Change(context.Background(), "drafts", draftID, func(*sql.Tx, Record) (Record, error) { return copyRecord(d), nil }); err != nil {
					t.Fatal(err)
				}
				out, err := s.Turn(context.Background(), d)
				if err != nil {
					t.Fatal(err)
				}
				if calls < 2 || out["ready"] == true || !hasQuestion(out["questions"]) {
					t.Fatalf("calls=%d result=%v", calls, out)
				}
				want := map[string]string{"計画なし": "保存された計画", "未了承": "計画と回答", "個別承認待ち": "個別承認"}[state]
				found := false
				for _, q := range fleet.Elements(out["questions"]) {
					found = found || strings.Contains(fleet.Text(q), want)
				}
				if !found {
					t.Fatalf("必要な確認がありません: %v", out)
				}
			})
		}
	})

	t.Run("了承済み計画も自動起票せず保存する", func(t *testing.T) {
		ctx := context.Background()
		p := completionFixture()
		calls := 0
		s, d := testService(t, func(_ context.Context, request ai.Request) (ai.Answer, error) {
			calls++
			v := gateReply()
			v["ready"], v["questions"], v["completionPlan"] = calls > 1, []any{}, p.Record()
			v["title"] = "設定の変更"
			schema, err := ai.Compile(request.SchemaFile)
			if err != nil {
				return ai.Answer{}, err
			}
			value, err := ai.Validate(schema, marshal(Record{"response": v}))
			if err != nil {
				return ai.Answer{}, err
			}
			return measuredAnswer(value), nil
		})
		s.options.Reference = nil
		d["completionPlan"], d["messages"] = p.Record(), []any{presentation(p), explicitReply("accepted", "A")}
		if _, ok := completionplan.Confirmed(p, d["messages"]); !ok {
			t.Fatal("保存された計画への回答を照合できません")
		}
		if _, err := s.options.Records.Change(ctx, "drafts", draftID, func(*sql.Tx, Record) (Record, error) { return copyRecord(d), nil }); err != nil {
			t.Fatal(err)
		}
		service, err := consultations.New(consultations.Options{Records: s.options.Records, Auth: &auth.Authenticator{}, Now: s.options.Now, Project: func(string) error { return nil }})
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 2)
		submitted := make(chan Record, 1)
		engine, err := consultations.NewEngine(ctx, consultations.EngineOptions{
			Service: service, Turn: s.Turn,
			Submit: func(_ context.Context, d Record) (Record, error) { submitted <- d; return nil, nil },
			Report: func(err error) { done <- err },
			Publish: func(Record) {
				saved, found, err := s.options.Records.Get(ctx, "drafts", draftID)
				if err != nil {
					done <- err
				} else if found && saved["status"] != "thinking" {
					done <- nil
				}
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer engine.Close()
		if _, err = engine.Start(ctx, draftID, d, auth.Principal{Kind: auth.Screen}); err != nil {
			t.Fatal(err)
		}
		if err = <-done; err != nil {
			t.Fatal(err)
		}
		for engine.Busy(draftID) {
			time.Sleep(10 * time.Millisecond)
		}
		select {
		case v := <-submitted:
			t.Fatalf("了承済み計画を自動起票しました: %v", v)
		default:
		}
		saved, found, err := s.options.Records.Get(ctx, "drafts", draftID)
		if err != nil || !found || saved["ready"] != false || saved["status"] != "draft" || !hasQuestion(saved["questions"]) || calls != 2 {
			t.Fatalf("保存状態 calls=%d saved=%v err=%v", calls, saved, err)
		}
		q := fleet.Text(fleet.Elements(saved["questions"])[0])
		if !strings.Contains(q, "受付担当") || !strings.Contains(q, "食い違い") {
			t.Fatalf("確認すべき事項: %v", saved["questions"])
		}
	})

}
