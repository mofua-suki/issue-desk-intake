package consultationai

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"testing"

	"issue-desk-intake/server/internal/ai"
	"issue-desk-intake/server/internal/auth"
	"issue-desk-intake/server/internal/consultations"
	"issue-desk-intake/server/internal/fleet"
)

func TestIndependentQuestionsSurviveRevisionAndResolvePostgres(t *testing.T) {
	ctx := context.Background()
	p := approvalFixture()
	const first = "対象はAかBか"
	const held = "計画の記録には A / 1-A / 承認します / この計画を承認します のどの文字列が含まれますか？"
	const why = "利用者の判断が必要な分類、または代理が転送した質問です。"
	var saved Record
	turn := 0
	var s *Service
	s, _ = testService(t, func(_ context.Context, req ai.Request) (ai.Answer, error) {
		if filepath.Base(req.SchemaFile) == "proxy.schema.json" {
			value := Record{"readFiles": []any{}, "answers": []any{
				Record{"index": 1, "decision": "forward", "category": "quality", "answer": "", "evidence": []any{}, "forwardReason": "確認"},
				Record{"index": 2, "decision": "forward", "category": "quality", "answer": "", "evidence": []any{}, "forwardReason": "確認"},
			}}
			schema, err := ai.Compile(req.SchemaFile)
			if err != nil {
				t.Fatal(err)
			}
			validated, err := ai.Validate(schema, marshal(value))
			if err != nil {
				t.Fatal(err)
			}
			return measuredAnswer(validated), nil
		}
		value := Record{}
		if err := json.Unmarshal([]byte(completeResponseFixture), &value); err != nil {
			t.Fatal(err)
		}
		value["executionPlan"] = gateReply()["executionPlan"]
		value["reviewedFiles"] = []any{"README.md"}
		plan := p.Record()
		approval := fleet.Object(fleet.Elements(plan["approvals"])[0])
		approval["children"], approval["evidence"], approval["gate"] = nil, nil, nil
		value["title"], value["body"], value["completionPlan"] = "接続設定を調整する", "## 受入条件\n- 内容", plan
		value["changeScope"] = Record{"known": true, "paths": []any{"src/connection.go"}, "reason": "", "none": false}
		value["reply"], value["questions"], value["questionResolutions"] = "確認を続けます。", []any{}, []any{}
		value["ready"] = turn >= 4
		if turn == 1 {
			value["questions"] = []any{first, held}
			value["independentQuestions"] = []any{first, held}
		}
		if turn == 5 {
			value["questions"] = []any{held}
		}
		if turn == 3 || turn == 4 {
			// The queued input is received by the service after the stored draft.
			q, text := first, "A"
			if turn == 4 {
				q, text = held, "1-A"
			}
			current, found, err := sRecord(ctx, s, "22222222-2222-4222-8222-222222222222")
			if err != nil || !found {
				t.Fatal(err)
			}
			rows := fleet.Elements(current["messages"])
			m := fleet.Object(rows[len(rows)-1])
			var itemID any
			for _, raw := range fleet.Elements(saved["questionState"]) {
				item := fleet.Object(raw)
				if item["question"] == q {
					itemID = item["id"]
				}
			}
			value["questionResolutions"] = []any{Record{"id": itemID, "question": q, "messageId": m["id"], "answer": text, "resolved": true}}
			if turn == 3 {
				value["questionResolutions"] = append(value["questionResolutions"].([]any), Record{"id": "unknown", "question": held, "messageId": "別の発言", "answer": text, "resolved": true})
			}
		}
		schema, err := ai.Compile(req.SchemaFile)
		if err != nil {
			t.Fatal(err)
		}
		validated, err := ai.Validate(schema, marshal(Record{"response": value}))
		if err != nil {
			t.Fatal(err)
		}
		return measuredAnswer(validated), nil
	})
	s.options.Reference = nil
	config, _ := s.options.Config(ctx)
	fleet.Object(fleet.Object(config["intake"])["proxy"])["enabled"] = true
	principal := auth.Principal{Kind: auth.Screen}
	svc, err := consultations.New(consultations.Options{Records: s.options.Records, Auth: &auth.Authenticator{}, Now: s.options.Now, Project: func(string) error { return nil }, Start: func(_ context.Context, _ string, d Record, _ auth.Principal) (Record, error) { return d, nil }})
	if err != nil {
		t.Fatal(err)
	}
	const id = "22222222-2222-4222-8222-222222222222"
	saved, err = svc.CreateDraft(ctx, Record{"tier": "light", "id": id, "project": "owner/app", "hold": true}, principal, false)
	if err != nil {
		t.Fatal(err)
	}
	run := func(input string) {
		t.Helper()
		turn++
		queued, err := svc.Chat(ctx, id, Record{"revision": saved["revision"], "text": input}, principal)
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 2)
		engine, err := consultations.NewEngine(ctx, consultations.EngineOptions{Service: svc, Turn: s.Turn, Report: func(err error) { done <- err }, Publish: func(Record) {
			fresh, e := svc.Draft(ctx, id, principal)
			if e != nil || fresh["status"] != "thinking" {
				done <- e
			}
		}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = engine.Start(ctx, id, queued, principal); err != nil {
			t.Fatal(err)
		}
		if err = <-done; err != nil {
			t.Fatal(err)
		}
		engine.Close()
		reopened, e := consultations.OpenRecords(ctx, s.options.Records.DB)
		if e != nil {
			t.Fatal(e)
		}
		var found bool
		saved, found, e = reopened.Get(ctx, "drafts", id)
		if e != nil || !found || saved["status"] != "draft" {
			t.Fatal(saved, e)
		}
	}
	has := func(q string) bool {
		for _, v := range fleet.Elements(saved["questions"]) {
			if fleet.Text(v) == q {
				return true
			}
		}
		return false
	}
	run("接続設定を調整したい")
	fleet.Object(fleet.Object(config["intake"])["proxy"])["enabled"] = false
	run("B: 修正")
	if !has(first) || !has(held) {
		t.Fatal("修正提示で質問が失われた", saved)
	}
	if saved["completionProposal"] == nil {
		t.Fatal("計画が提示されていない", saved)
	}
	run("A")
	if has(first) || !has(held) || saved["ready"] == true {
		t.Fatal("独立した保留の保持または解決に失敗", saved)
	}
	if saved["completionApproval"] != nil || saved["completionReconfirmation"] == nil {
		t.Fatal("質問への回答が計画の了承として記録された", saved)
	}
	foundReason := false
	for _, v := range fleet.Elements(saved["questionReasons"]) {
		r := fleet.Object(v)
		if r["question"] == held && r["reason"] == why {
			foundReason = true
		}
	}
	if !foundReason {
		t.Fatal("理由が失われた", saved)
	}

	// A split persists each child independently; the unresolved item must still
	// block a child's next model reply after reloading it from PostgreSQL.
	parent := copyRecord(saved)
	parent["_ephemeral"] = true
	split, err := s.SplitChildren(ctx, parent, []string{"子A", "子B"})
	if err != nil {
		t.Fatal(err)
	}
	turn = 0
	for _, rawID := range fleet.Elements(split["consultationChildren"]) {
		childID := fleet.Text(rawID)
		child, found, err := s.options.Records.Get(ctx, "drafts", childID)
		if err != nil || !found {
			t.Fatal(err)
		}
		done := make(chan error, 2)
		engine, err := consultations.NewEngine(ctx, consultations.EngineOptions{Service: svc, Turn: s.Turn, Report: func(err error) { done <- err }, Publish: func(Record) {
			fresh, err := svc.Draft(ctx, childID, principal)
			if err != nil || fresh["status"] != "thinking" {
				done <- err
			}
		}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := engine.Start(ctx, childID, child, principal); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		engine.Close()
		child, found, err = s.options.Records.Get(ctx, "drafts", childID)
		if err != nil || !found {
			t.Fatal(err)
		}
		heldInChild := false
		for _, q := range fleet.Elements(child["questions"]) {
			if q == held {
				heldInChild = true
			}
		}
		if !heldInChild || child["ready"] == true {
			t.Fatal("子相談で保留が失われた", child)
		}
	}
	turn = 3
	run("1-A")
	if has(held) || saved["completionApproval"] != nil || saved["ready"] == true {
		t.Fatal("解決した保留が残った", saved)
	}
	run("A")
	if has(first) || has(held) || saved["ready"] != true || saved["completionApproval"] == nil {
		t.Fatal("了承後に保留が復活した、または起票可にならない", saved)
	}
}

func sRecord(ctx context.Context, s *Service, id string) (Record, bool, error) {
	return s.options.Records.Get(ctx, "drafts", id)
}

func TestLegacyQuestionStateAbsentThroughEnginePostgres(t *testing.T) {
	ctx := context.Background()
	s, d := testService(t, func(_ context.Context, req ai.Request) (ai.Answer, error) {
		value := Record{}
		if err := json.Unmarshal([]byte(completeResponseFixture), &value); err != nil {
			t.Fatal(err)
		}
		value["questions"] = []any{"新しい質問"}
		schema, err := ai.Compile(req.SchemaFile)
		if err != nil {
			t.Fatal(err)
		}
		validated, err := ai.Validate(schema, marshal(Record{"response": value}))
		if err != nil {
			t.Fatal(err)
		}
		return measuredAnswer(validated), nil
	})
	s.options.Reference = nil
	d["questions"] = []any{"旧形式の質問"}
	d["questionReasons"] = []any{Record{"question": "旧形式の質問", "reason": "旧形式の理由"}}
	_, err := s.options.Records.Change(ctx, "drafts", draftID, func(_ *sql.Tx, _ Record) (Record, error) { return d, nil })
	if err != nil {
		t.Fatal(err)
	}
	svc, err := consultations.New(consultations.Options{Records: s.options.Records, Auth: &auth.Authenticator{}, Now: s.options.Now, Project: func(string) error { return nil }, Start: func(_ context.Context, _ string, d Record, _ auth.Principal) (Record, error) { return d, nil }})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 2)
	engine, err := consultations.NewEngine(ctx, consultations.EngineOptions{Service: svc, Turn: s.Turn, Report: func(err error) { done <- err }, Publish: func(Record) {
		fresh, err := svc.Draft(ctx, draftID, auth.Principal{Kind: auth.Screen})
		if err != nil || fresh["status"] != "thinking" {
			done <- err
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = engine.Start(ctx, draftID, d, auth.Principal{Kind: auth.Screen}); err != nil {
		t.Fatal(err)
	}
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	engine.Close()
	records, err := consultations.OpenRecords(ctx, s.options.Records.DB)
	if err != nil {
		t.Fatal(err)
	}
	saved, found, err := records.Get(ctx, "drafts", draftID)
	if err != nil || !found {
		t.Fatal(err)
	}
	questions := fleet.Elements(saved["questions"])
	if len(questions) != 1 || questions[0] != "新しい質問" {
		t.Fatal("旧形式の質問が従来と異なる扱いになった", saved)
	}
}

func TestIdenticalQuestionsResolveSeparatelyThroughEnginePostgres(t *testing.T) {
	ctx := context.Background()
	const q = "対象を確認してください"
	s, d := testService(t, func(_ context.Context, req ai.Request) (ai.Answer, error) {
		value := Record{}
		if err := json.Unmarshal([]byte(completeResponseFixture), &value); err != nil {
			t.Fatal(err)
		}
		value["questions"] = []any{}
		value["questionResolutions"] = []any{Record{"id": "q-1", "question": q, "messageId": "u", "answer": "依頼", "resolved": true}}
		schema, err := ai.Compile(req.SchemaFile)
		if err != nil {
			t.Fatal(err)
		}
		validated, err := ai.Validate(schema, marshal(Record{"response": value}))
		if err != nil {
			t.Fatal(err)
		}
		return measuredAnswer(validated), nil
	})
	s.options.Reference = nil
	d["questions"] = []any{q, q}
	d["questionState"] = []any{Record{"id": "q-1", "question": q, "reasons": []any{}, "resolved": false}, Record{"id": "q-2", "question": q, "reasons": []any{}, "resolved": false}}
	_, err := s.options.Records.Change(ctx, "drafts", draftID, func(_ *sql.Tx, _ Record) (Record, error) { return d, nil })
	if err != nil {
		t.Fatal(err)
	}
	svc, err := consultations.New(consultations.Options{Records: s.options.Records, Auth: &auth.Authenticator{}, Now: s.options.Now, Project: func(string) error { return nil }, Start: func(_ context.Context, _ string, d Record, _ auth.Principal) (Record, error) { return d, nil }})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 2)
	engine, err := consultations.NewEngine(ctx, consultations.EngineOptions{Service: svc, Turn: s.Turn, Report: func(err error) { done <- err }, Publish: func(Record) {
		fresh, err := svc.Draft(ctx, draftID, auth.Principal{Kind: auth.Screen})
		if err != nil || fresh["status"] != "thinking" {
			done <- err
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = engine.Start(ctx, draftID, d, auth.Principal{Kind: auth.Screen}); err != nil {
		t.Fatal(err)
	}
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	engine.Close()
	records, err := consultations.OpenRecords(ctx, s.options.Records.DB)
	if err != nil {
		t.Fatal(err)
	}
	saved, found, err := records.Get(ctx, "drafts", draftID)
	if err != nil || !found {
		t.Fatal(err)
	}
	items := fleet.Elements(saved["questionState"])
	questions := fleet.Elements(saved["questions"])
	if len(items) != 2 || fleet.Object(items[0])["resolved"] != true || fleet.Object(items[1])["resolved"] != false || len(questions) != 1 || questions[0] != q || saved["ready"] == true {
		t.Fatal("一つの回答が別項目まで解決した", saved)
	}
}

func TestIncompleteQuestionStateStopsAndPreservesRecordPostgres(t *testing.T) {
	ctx := context.Background()
	s, d := testService(t, func(_ context.Context, req ai.Request) (ai.Answer, error) {
		value := Record{}
		if err := json.Unmarshal([]byte(completeResponseFixture), &value); err != nil {
			t.Fatal(err)
		}
		value["questions"] = []any{}
		schema, err := ai.Compile(req.SchemaFile)
		if err != nil {
			t.Fatal(err)
		}
		validated, err := ai.Validate(schema, marshal(Record{"response": value}))
		if err != nil {
			t.Fatal(err)
		}
		return measuredAnswer(validated), nil
	})
	s.options.Reference = nil
	d["questions"] = []any{"保存済みの質問"}
	d["questionState"] = []any{Record{"id": "q-1", "question": "保存済みの質問", "resolved": false}}
	_, err := s.options.Records.Change(ctx, "drafts", draftID, func(_ *sql.Tx, _ Record) (Record, error) { return d, nil })
	if err != nil {
		t.Fatal(err)
	}
	svc, err := consultations.New(consultations.Options{Records: s.options.Records, Auth: &auth.Authenticator{}, Now: s.options.Now, Project: func(string) error { return nil }, Start: func(_ context.Context, _ string, d Record, _ auth.Principal) (Record, error) { return d, nil }})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 2)
	engine, err := consultations.NewEngine(ctx, consultations.EngineOptions{Service: svc, Turn: s.Turn, Report: func(err error) { done <- err }, Publish: func(Record) {
		fresh, err := svc.Draft(ctx, draftID, auth.Principal{Kind: auth.Screen})
		if err != nil || fresh["status"] != "thinking" {
			done <- err
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = engine.Start(ctx, draftID, d, auth.Principal{Kind: auth.Screen}); err != nil {
		t.Fatal(err)
	}
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	engine.Close()
	records, err := consultations.OpenRecords(ctx, s.options.Records.DB)
	if err != nil {
		t.Fatal(err)
	}
	saved, found, err := records.Get(ctx, "drafts", draftID)
	if err != nil || !found {
		t.Fatal(err)
	}
	items := fleet.Elements(saved["questionState"])
	questions := fleet.Elements(saved["questions"])
	if len(items) != 1 || fleet.Object(items[0])["id"] != "q-1" || fleet.Object(items[0])["reasons"] != nil || len(questions) < 2 || saved["ready"] == true {
		t.Fatal("不完全な状態を失うか、判断を継続した", saved)
	}
}
