package consultations

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"issue-desk-intake/server/internal/auth"
	"issue-desk-intake/server/internal/completionplan"
	"issue-desk-intake/server/internal/fleet"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRepeatedHeldAnswer(t *testing.T) {
	for _, scenario := range []string{"repeat", "changed-answer", "changed-reason"} {
		t.Run(scenario, func(t *testing.T) {
			s, _, calls := fixture(t)
			ctx := context.Background()
			p := auth.Principal{Kind: auth.Screen}
			if _, err := s.CreateDraft(ctx, Record{"tier": "light", "id": todoID, "project": "owner/app"}, p, false); err != nil {
				t.Fatal(err)
			}
			setHold := func(reason string, addReply bool) {
				t.Helper()
				_, err := s.options.Records.Change(ctx, "drafts", todoID, func(_ *sql.Tx, d Record) (Record, error) {
					d["status"], d["ready"] = "draft", false
					d["questions"] = []any{"未解決の質問"}
					d["questionReasons"] = []any{Record{"question": "未解決の質問", "reason": reason}}
					if addReply {
						d["messages"] = append(fleet.Items(d["messages"]), Record{"role": "assistant", "text": "確認が必要です"})
					}
					return d, nil
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			setHold("情報不足", true)
			if _, err := s.Chat(ctx, todoID, Record{"text": "同じ回答"}, p); err != nil {
				t.Fatal(err)
			}
			setHold("情報不足", true)
			if scenario == "changed-reason" {
				setHold("別の不足", false)
			}
			answer := "同じ回答"
			if scenario == "changed-answer" {
				answer = "新しい回答"
			}
			second, err := s.Chat(ctx, todoID, Record{"text": answer, "images": []any{}}, p)
			if err != nil {
				t.Fatal(err)
			}
			if scenario != "repeat" {
				if calls.Load() != 2 || second["status"] != "thinking" {
					t.Fatalf("changed input was not processed: %d %v", calls.Load(), second)
				}
				return
			}
			if calls.Load() != 1 || second["status"] != "draft" {
				t.Fatalf("repeat called AI: %d %v", calls.Load(), second)
			}
			secondMessages := fleet.Items(second["messages"])
			if text(record(secondMessages[len(secondMessages)-1])["text"]) != "確認が必要です" {
				t.Fatalf("previous hold was not shown: %v", secondMessages)
			}
			third, err := s.Chat(ctx, todoID, Record{"text": answer}, p)
			if err != nil {
				t.Fatal(err)
			}
			saved, err := s.Draft(ctx, todoID, p)
			if err != nil {
				t.Fatal(err)
			}
			messages := fleet.Items(saved["messages"])
			reply := text(record(messages[len(messages)-1])["text"])
			if calls.Load() != 1 || third["status"] != "draft" || !strings.Contains(reply, "未解決の質問") || !strings.Contains(reply, "情報不足") || !strings.Contains(reply, "担当: 利用者") {
				t.Fatalf("third hold: %d %s", calls.Load(), reply)
			}
		})
	}
}

func TestRepeatedHeldAnswerWithLegacyHistory(t *testing.T) {
	s, _, starts := fixture(t)
	ctx := context.Background()
	p := auth.Principal{Kind: auth.Screen}
	if _, err := s.CreateDraft(ctx, Record{"tier": "light", "id": todoID, "project": "owner/app"}, p, false); err != nil {
		t.Fatal(err)
	}
	_, err := s.options.Records.Change(ctx, "drafts", todoID, func(_ *sql.Tx, d Record) (Record, error) {
		d["status"], d["ready"] = "draft", false
		d["questions"] = []any{"未解決の質問"}
		d["questionReasons"] = []any{Record{"question": "未解決の質問", "reason": "情報不足"}}
		d["messages"] = []any{
			Record{"id": sendID, "role": "user", "text": "同じ回答", "at": "2026-11-01T02:59:00Z", "images": []any{}, "source": "screen-session"},
			Record{"id": photoID, "role": "assistant", "text": "確認が必要です", "at": "2026-11-01T02:59:01Z"},
		}
		return d, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	first, err := s.Chat(ctx, todoID, Record{"text": "同じ回答", "images": []any{}}, p)
	if err != nil || starts.Load() != 1 || first["status"] != "thinking" {
		t.Fatalf("legacy answer was not queued: %v %d %v", err, starts.Load(), first)
	}
	saved, err := s.Draft(ctx, todoID, p)
	if err != nil {
		t.Fatal(err)
	}
	messages := fleet.Items(saved["messages"])
	if text(record(messages[len(messages)-1])["answeredHold"]) == "" {
		t.Fatal("the new answer's hold fingerprint was not saved")
	}
	turns := 0
	engine, err := NewEngine(ctx, EngineOptions{Service: s, Turn: func(context.Context, Record) (Record, error) {
		turns++
		return Record{"reply": "確認が必要です", "ready": false, "questions": []any{"未解決の質問"}, "questionReasons": []any{Record{"question": "未解決の質問", "reason": "情報不足"}}}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	engine.attempt(ctx, todoID)
	second, err := s.Chat(ctx, todoID, Record{"text": "同じ回答", "images": []any{}}, p)
	if err != nil {
		t.Fatal(err)
	}
	messages = fleet.Items(second["messages"])
	if turns != 1 || starts.Load() != 1 || second["status"] != "draft" || text(record(messages[len(messages)-1])["text"]) != "確認が必要です" {
		t.Fatalf("repeat after legacy answer: turns=%d starts=%d draft=%v", turns, starts.Load(), second)
	}
}

func TestRepeatedHoldProxyAndCompletionPresentation(t *testing.T) {
	s, _, calls := fixture(t)
	ctx := context.Background()
	principal := auth.Principal{Kind: auth.Screen}
	if _, err := s.CreateDraft(ctx, Record{"tier": "light", "id": todoID, "project": "owner/app"}, principal, false); err != nil {
		t.Fatal(err)
	}
	plan := consultationCompletionPlanFixture()
	_, err := s.options.Records.Change(ctx, "drafts", todoID, func(_ *sql.Tx, d Record) (Record, error) {
		d["status"], d["ready"] = "intake_waiting", false
		d["questions"] = []any{"計画の確認"}
		d["questionReasons"] = []any{Record{"question": "計画の確認", "reason": "確認待ち"}}
		d["messages"] = []any{Record{"role": "assistant", "text": "計画を了承するならAと返信", "completionPlan": plan.Record(), "completionProposal": plan.Fingerprint()}, Record{"role": "proxy", "text": "代理回答"}}
		return d, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Chat(ctx, todoID, Record{"text": "同じ回答"}, principal); err != nil {
		t.Fatal(err)
	}
	_, err = s.options.Records.Change(ctx, "drafts", todoID, func(_ *sql.Tx, d Record) (Record, error) {
		d["status"] = "intake_waiting"
		d["messages"] = append(fleet.Items(d["messages"]), Record{"role": "assistant", "text": "計画を了承するならAと返信", "completionPlan": plan.Record(), "completionProposal": plan.Fingerprint()}, Record{"role": "proxy", "text": "代理回答"})
		return d, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		result, e := s.Chat(ctx, todoID, Record{"text": "同じ回答"}, principal)
		if e != nil || result["status"] != "intake_waiting" || calls.Load() != 1 {
			t.Fatalf("repeat %d: %v %v", i, result, e)
		}
	}
	saved, err := s.Draft(ctx, todoID, principal)
	if err != nil {
		t.Fatal(err)
	}
	messages := fleet.Items(saved["messages"])
	last := record(messages[len(messages)-1])
	if strings.Count(text(last["text"]), "要対応:") != 1 {
		t.Fatal(last)
	}
	if _, err = s.Chat(ctx, todoID, Record{"text": "A"}, principal); err != nil {
		t.Fatal(err)
	}
	saved, err = s.Draft(ctx, todoID, principal)
	if err != nil {
		t.Fatal(err)
	}
	receipt, ok := completionplan.Confirmed(plan, saved["messages"])
	if !ok || receipt.Quote != "A" {
		t.Fatal(receipt, ok)
	}
}

func TestRepeatedHoldDoesNotOverflowConversation(t *testing.T) {
	s, _, _ := fixture(t)
	ctx := context.Background()
	p := auth.Principal{Kind: auth.Screen}
	if _, err := s.CreateDraft(ctx, Record{"tier": "light", "id": todoID, "project": "owner/app"}, p, false); err != nil {
		t.Fatal(err)
	}
	_, err := s.options.Records.Change(ctx, "drafts", todoID, func(_ *sql.Tx, d Record) (Record, error) {
		d["status"] = "draft"
		d["ready"] = false
		d["questions"] = []any{"質問"}
		d["questionReasons"] = []any{Record{"question": "質問", "reason": "不足"}}
		d["messages"] = []any{Record{"role": "assistant", "text": strings.Repeat("x", 39000)}}
		return d, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Chat(ctx, todoID, Record{"text": "回答"}, p); err != nil {
		t.Fatal(err)
	}
	_, err = s.options.Records.Change(ctx, "drafts", todoID, func(_ *sql.Tx, d Record) (Record, error) {
		d["status"] = "draft"
		d["messages"] = append(fleet.Items(d["messages"]), Record{"role": "assistant", "text": strings.Repeat("x", 39000)})
		return d, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Chat(ctx, todoID, Record{"text": "回答"}, p); err == nil || problem(err).Status != 400 {
		t.Fatalf("overflow accepted: %v", err)
	}
	saved, err := s.Draft(ctx, todoID, p)
	if err != nil || len(fleet.Items(saved["messages"])) != 3 {
		t.Fatal(saved, err)
	}
	if _, err = s.Chat(ctx, todoID, Record{"text": "訂正"}, p); err != nil {
		t.Fatal(err)
	}
}

func TestChatExpectedRevision(t *testing.T) {
	s, _, calls := fixture(t)
	ctx := context.Background()
	p := auth.Principal{Kind: auth.PC, TokenID: "one"}
	if _, err := s.CreateDraft(ctx, Record{"tier": "light", "id": todoID, "project": "owner/app"}, p, false); err != nil {
		t.Fatal(err)
	}
	first := Record{"messageId": sendID, "text": "回答", "expectedRevision": 0}
	if _, err := s.Chat(ctx, todoID, first, p); err != nil {
		t.Fatal(err)
	}
	before, err := s.Draft(ctx, todoID, p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Chat(ctx, todoID, first, p); err != nil {
		t.Fatal(err)
	}
	_, err = s.Chat(ctx, todoID, Record{"text": "古い回答", "expectedRevision": json.Number("0.0")}, p)
	if err == nil || problem(err).Status != 409 {
		t.Fatalf("decimal revision: %v", err)
	}
	stale := Record{"text": "古い回答", "expectedRevision": 0, "tier": "heavy"}
	_, err = s.Chat(ctx, todoID, stale, p)
	if problem(err).Status != 409 {
		t.Fatalf("stale: %v", err)
	}
	after, err := s.Draft(ctx, todoID, p)
	if err != nil {
		t.Fatal(err)
	}
	if len(fleet.Items(after["messages"])) != 1 || after["revision"] != before["revision"] || text(record(after["tier"])["level"]) != text(record(before["tier"])["level"]) {
		t.Fatalf("stale changed draft: %+v", after)
	}
	if calls.Load() != 2 {
		t.Fatalf("stale started AI: %d", calls.Load())
	}
	for _, v := range []any{nil, -1, 1.5, "0", int64(9007199254740992)} {
		_, err = s.Chat(ctx, todoID, Record{"text": "x", "expectedRevision": v}, p)
		if err == nil || problem(err).Status != 400 {
			t.Fatalf("invalid %v: %v", v, err)
		}
	}
}

func TestStaleChatDoesNotBindImageOrRecordReply(t *testing.T) {
	s, db, _ := fixture(t)
	ctx := context.Background()
	p := auth.Principal{Kind: auth.Screen}
	if _, err := s.CreateDraft(ctx, Record{"tier": "light", "id": todoID, "project": "owner/app"}, p, false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Chat(ctx, todoID, Record{"messageId": sendID, "text": "先の回答", "expectedRevision": 0}, p); err != nil {
		t.Fatal(err)
	}
	if _, err := s.options.Records.Change(ctx, "drafts", todoID, func(_ *sql.Tx, d Record) (Record, error) {
		d["status"] = "draft"
		return d, nil
	}); err != nil {
		t.Fatal(err)
	}
	const imageMessage = "44444444-4444-4444-8444-444444444444"
	meta := `{"id":"` + photoID + `","messageId":"` + imageMessage + `","mime":"image/png","width":1,"height":1}`
	if _, err := db.DB().ExecContext(ctx, bindSQL("INSERT INTO images(id,scope,message,json,bytes) VALUES(?,?,?,?,?)"), photoID, "draft:"+todoID, imageMessage, meta, []byte{1, 2}); err != nil {
		t.Fatal(err)
	}
	check := func(bound, replies, messages int) {
		t.Helper()
		var gotBound, gotReplies int
		if err := db.DB().QueryRowContext(ctx, bindSQL("SELECT bound FROM images WHERE id=? AND scope=? AND message=?"), photoID, "draft:"+todoID, imageMessage).Scan(&gotBound); err != nil {
			t.Fatal(err)
		}
		if err := db.DB().QueryRowContext(ctx, bindSQL("SELECT count(*) FROM reply_decisions WHERE draft=?"), todoID).Scan(&gotReplies); err != nil {
			t.Fatal(err)
		}
		draft, err := s.Draft(ctx, todoID, p)
		if err != nil {
			t.Fatal(err)
		}
		if gotBound != bound || gotReplies != replies || len(fleet.Items(draft["messages"])) != messages {
			t.Fatalf("bound=%d replies=%d messages=%d", gotBound, gotReplies, len(fleet.Items(draft["messages"])))
		}
	}
	check(0, 1, 1)
	answer := Record{"messageId": imageMessage, "text": "画像付き回答", "images": []any{photoID}, "expectedRevision": 0}
	if _, err := s.Chat(ctx, todoID, answer, p); err == nil || problem(err).Status != 409 {
		t.Fatalf("stale image answer: %v", err)
	}
	check(0, 1, 1)
	answer["expectedRevision"] = 1
	if _, err := s.Chat(ctx, todoID, answer, p); err != nil {
		t.Fatal(err)
	}
	check(1, 2, 2)
}

func TestChatWhileAnotherReplyIsUncommitted(t *testing.T) {
	s, _, _ := fixture(t)
	ctx := context.Background()
	p := auth.Principal{Kind: auth.PC, TokenID: "one"}
	if _, err := s.CreateDraft(ctx, Record{"tier": "light", "id": todoID, "project": "owner/app"}, p, false); err != nil {
		t.Fatal(err)
	}
	tx, err := s.options.Records.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, bindSQL("INSERT INTO reply_decisions(id,project,draft,at,json) VALUES(?,?,?,?,?)"), "other", "owner/app", "other", "now", "{}"); err != nil {
		t.Fatal(err)
	}
	chatCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, err := s.Chat(chatCtx, todoID, Record{"text": "回答", "expectedRevision": 0}, p); err != nil {
		t.Fatalf("chat blocked by an unrelated reply: %v", err)
	}
	draft, err := s.Draft(ctx, todoID, p)
	if err != nil || len(fleet.Items(draft["messages"])) != 1 {
		t.Fatalf("saved conversation: %+v %v", draft, err)
	}
}

func TestConcurrentChatExpectedRevision(t *testing.T) {
	s, _, _ := fixture(t)
	ctx := context.Background()
	p := auth.Principal{Kind: auth.PC, TokenID: "one"}
	if _, err := s.CreateDraft(ctx, Record{"tier": "light", "id": todoID, "project": "owner/app"}, p, false); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for _, body := range []string{"回答A", "回答B"} {
		wg.Add(1)
		go func(body string) {
			defer wg.Done()
			_, err := s.Chat(ctx, todoID, Record{"text": body, "expectedRevision": 0}, p)
			results <- err
		}(body)
	}
	wg.Wait()
	close(results)
	success := 0
	for err := range results {
		if err == nil {
			success++
		} else if problem(err).Status != 409 {
			t.Fatal(err)
		}
	}
	if success != 1 {
		t.Fatalf("accepted %d", success)
	}
	d, err := s.Draft(ctx, todoID, p)
	if err != nil || len(fleet.Items(d["messages"])) != 1 {
		t.Fatalf("draft: %+v %v", d, err)
	}
}

func TestAIQuestionUpdateRejectsOldRevision(t *testing.T) {
	s, _, _ := fixture(t)
	ctx := context.Background()
	p := auth.Principal{Kind: auth.Screen}
	if _, err := s.CreateDraft(ctx, Record{"tier": "light", "id": todoID, "project": "owner/app"}, p, false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Chat(ctx, todoID, Record{"text": "依頼"}, p); err != nil {
		t.Fatal(err)
	}
	before, err := s.Draft(ctx, todoID, p)
	if err != nil {
		t.Fatal(err)
	}
	engine, err := NewEngine(ctx, EngineOptions{Service: s, Turn: func(context.Context, Record) (Record, error) {
		return Record{"questions": []any{"新しい質問"}}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	engine.attempt(ctx, todoID)
	after, err := s.Draft(ctx, todoID, p)
	if err != nil {
		t.Fatal(err)
	}
	if after["revision"] == before["revision"] || len(fleet.Items(after["questions"])) != 1 || len(fleet.Items(after["messages"])) != len(fleet.Items(before["messages"])) {
		t.Fatalf("AI update: %+v", after)
	}
	_, err = s.Chat(ctx, todoID, Record{"text": "古い回答", "expectedRevision": before["revision"]}, p)
	if err == nil || problem(err).Status != 409 {
		t.Fatalf("stale: %v", err)
	}
}

func TestChatAcceptsCurrentAndOmittedRevision(t *testing.T) {
	for _, withRevision := range []bool{true, false} {
		t.Run(fmt.Sprint(withRevision), func(t *testing.T) {
			s, _, _ := fixture(t)
			ctx := context.Background()
			p := auth.Principal{Kind: auth.Screen}
			if _, err := s.CreateDraft(ctx, Record{"tier": "light", "id": todoID, "project": "owner/app"}, p, false); err != nil {
				t.Fatal(err)
			}
			input := Record{"text": "回答"}
			if withRevision {
				input["expectedRevision"] = 0
			}
			d, err := s.Chat(ctx, todoID, input, p)
			if err != nil || len(fleet.Items(d["messages"])) != 1 {
				t.Fatalf("chat: %+v %v", d, err)
			}
		})
	}
}

// An unrelated writer must not prevent a chat or proxy save from using the
// already initialized history tables. PostgreSQL holds this lock until commit.
func TestConcurrentHistoryWritersDoNotBlockConsultation(t *testing.T) {
	s, db, _ := fixture(t)
	ctx := context.Background()
	p := auth.Principal{Kind: auth.Screen}
	if _, err := s.CreateDraft(ctx, Record{"tier": "light", "id": todoID, "project": "owner/app"}, p, false); err != nil {
		t.Fatal(err)
	}
	tx, err := db.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `LOCK TABLE reply_decisions, proxy_answers IN ROW EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	bounded, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err = s.Chat(bounded, todoID, Record{"text": "回答", "expectedRevision": 0}, p); err != nil {
		t.Fatalf("chat blocked by unrelated writer: %v", err)
	}
	_, err = s.options.Records.Change(ctx, "drafts", todoID, func(_ *sql.Tx, d Record) (Record, error) { next := clone(d); next["run"] = "run"; return next, nil })
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.options.Records.SaveProxy(bounded, todoID, "run", Record{"title": "保存済み"}, []Record{{"id": sendID, "project": "owner/app", "at": "2026-11-01T03:00:00.000Z"}})
	if err != nil {
		t.Fatalf("proxy save blocked by unrelated writer: %v", err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	d, err := s.Draft(ctx, todoID, p)
	if err != nil || text(d["title"]) != "保存済み" || len(fleet.Items(d["messages"])) != 1 {
		t.Fatalf("draft=%v err=%v", d, err)
	}
	decisions, err := s.options.Records.ProxyDecisions(ctx, "owner/app")
	if err != nil || len(decisions) != 1 {
		t.Fatalf("decisions=%v err=%v", decisions, err)
	}
}
