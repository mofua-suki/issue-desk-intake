package consultations

import (
	"context"
	"database/sql"
	"encoding/json"
	"issue-desk-intake/server/internal/contract"
	"issue-desk-intake/server/internal/fleet"
	"reflect"
	"strings"
	"testing"

	"issue-desk-intake/server/internal/auth"
)

func TestConsultationTextLimits(t *testing.T) {
	s, _, _ := fixture(t)
	ctx := context.Background()
	p := auth.Principal{Kind: auth.Screen}
	good := strings.Repeat("あ", 7998) + "😀"
	bad := good + "あ"
	check := func(err error) {
		t.Helper()
		if err == nil || problem(err).Status != 400 || !strings.Contains(err.Error(), "UTF-16") || !strings.Contains(err.Error(), "リポジトリ相対パス") {
			t.Fatalf("超過案内: %v", err)
		}
	}
	input := Record{"id": todoID, "project": "owner/app", "tier": "light", "text": bad, "hold": true}
	_, err := s.AcceptIssue(ctx, input, p)
	check(err)
	if _, found, err := s.options.Records.Get(ctx, "drafts", todoID); err != nil || found {
		t.Fatalf("拒否した受付を保存: %v %v", found, err)
	}
	input["text"] = good
	if _, err := s.AcceptIssue(ctx, input, p); err != nil {
		t.Fatalf("受付: %v", err)
	}
	if _, err := s.CreateTodo(ctx, Record{"id": sendID, "project": "owner/app"}, p); err != nil {
		t.Fatal(err)
	}
	_, err = s.SaveTodo(ctx, sendID, Record{"revision": 0, "text": bad}, p)
	check(err)
	todo, found, err := s.options.Records.Get(ctx, "todos", sendID)
	if err != nil || !found || todo["text"] == bad {
		t.Fatal("拒否したTODOを保存")
	}
	if _, err := s.SaveTodo(ctx, sendID, Record{"revision": 0, "text": good}, p); err != nil {
		t.Fatalf("TODO: %v", err)
	}
	_, err = s.options.Records.Change(ctx, "drafts", todoID, func(_ *sql.Tx, _ Record) (Record, error) {
		return Record{"id": todoID, "project": "owner/app", "status": "error", "messages": []any{}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	before, _, _ := s.options.Records.Get(ctx, "drafts", todoID)
	_, err = s.Chat(ctx, todoID, Record{"text": bad}, p)
	check(err)
	after, _, _ := s.options.Records.Get(ctx, "drafts", todoID)
	if !reflect.DeepEqual(before, after) {
		t.Fatal("拒否した発言を保存")
	}
	if _, err := s.Chat(ctx, todoID, Record{"text": good}, p); err != nil {
		t.Fatalf("下書き: %v", err)
	}
}

func TestConversationLimitContract(t *testing.T) {
	s, _, _ := fixture(t)
	ctx := context.Background()
	p := auth.Principal{Kind: auth.Screen}
	reset := func(size int) {
		t.Helper()
		_, err := s.options.Records.Change(ctx, "drafts", todoID, func(_ *sql.Tx, _ Record) (Record, error) {
			return Record{"id": todoID, "project": "owner/app", "status": "error", "messages": []any{Record{"role": "user", "text": strings.Repeat("あ", size)}}}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	request := Record{"messageId": sendID, "text": "追😀"}
	reset(79000)
	queued, err := s.Chat(ctx, todoID, request, p)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(ConversationProjection{Messages: fleet.Items(queued["messages"]), Omitted: []OmittedConversationReference{}})
	if err != nil {
		t.Fatal(err)
	}
	boundary := 79000 + 80000 - contract.UTF16Length(string(encoded))
	reset(boundary)
	if _, err := s.Chat(ctx, todoID, request, p); err != nil {
		t.Fatalf("80000単位を拒否: %v", err)
	}
	reset(boundary + 1)
	before, _, _ := s.options.Records.Get(ctx, "drafts", todoID)
	_, err = s.Chat(ctx, todoID, request, p)
	if err == nil || problem(err).Status != 400 || !strings.Contains(err.Error(), "UTF-16") || !strings.Contains(err.Error(), "リポジトリ相対パス") {
		t.Fatalf("会話上限: %v", err)
	}
	after, _, _ := s.options.Records.Get(ctx, "drafts", todoID)
	if !reflect.DeepEqual(before, after) {
		t.Fatal("超過発言を保存")
	}
}
