package statistics

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"issue-desk-intake/server/internal/fleet"
	"issue-desk-intake/server/internal/pgtest"
)

func TestDraftUsageOutcomesReadEachRecord(t *testing.T) {
	ctx := t.Context()
	app := pgtest.New(t)
	for _, row := range [][2]string{{"withdrawn", "discard"}, {"filed", "discard"}, {"moved", "todo"}} {
		if _, err := app.ExecContext(ctx, bindSQL("INSERT INTO draft_withdrawals(draft,operation,at,via) VALUES(?,?,?,?)"), row[0], row[1], "2026-11-01T00:00:00Z", "screen"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := app.ExecContext(ctx, bindSQL("INSERT INTO todos(id,json) VALUES(?,?)"), "todo-1", `{"id":"todo-1","returnedAt":"2026-11-02T00:00:00Z"}`); err != nil {
		t.Fatal(err)
	}
	s := &Service{AppDB: app, Drafts: func(context.Context) ([]map[string]any, error) {
		return []map[string]any{{"id": "filed", "status": "submitted", "issue": map[string]any{"project": "o/r", "number": 3}}}, nil
	}}
	got, err := s.draftUsageOutcomes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"filed": "filed", "withdrawn": "discarded", "moved": "returned_to_todo", "todo-1": "returned_to_todo"}
	if len(got) != len(want) {
		t.Fatalf("結果 %v", got)
	}
	for id, outcome := range want {
		if got[id]["outcome"] != outcome {
			t.Errorf("%s: %v（期待 %s）", id, got[id]["outcome"], outcome)
		}
	}
}

// 相談の結果を読めないときは集計を続けず、Usage が失敗を返す。
func TestUsageFailsWhenDraftOutcomesCannotBeRead(t *testing.T) {
	db, ctx := testPostgres(t)
	at := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	q := Query{Before: Period{at, at.Add(24 * time.Hour)}, After: Period{at.Add(24 * time.Hour), at.Add(48 * time.Hour)}}
	usageWith := func(s *Service) error {
		s.DB, s.Assignments, s.Now = db, &fleet.Assignments{}, func() time.Time { return at.Add(72 * time.Hour) }
		_, err := s.Usage(ctx, q)
		return err
	}
	readFailure := errors.New("drafts unavailable")
	t.Run("相談の一覧", func(t *testing.T) {
		err := usageWith(&Service{Drafts: func(context.Context) ([]map[string]any, error) { return nil, readFailure }})
		if !errors.Is(err, readFailure) {
			t.Fatalf("相談の読取失敗を返さない: %v", err)
		}
	})
	t.Run("取り下げの行", func(t *testing.T) {
		app := pgtest.New(t)
		// 読めない行（draftがNULL）で Scan を失敗させる。
		if _, err := app.ExecContext(ctx, "ALTER TABLE draft_withdrawals ALTER COLUMN draft DROP NOT NULL"); err != nil {
			t.Fatal(err)
		}
		if _, err := app.ExecContext(ctx, bindSQL("INSERT INTO draft_withdrawals(draft,operation,at,via) VALUES(NULL,?,?,?)"), "discard", "2026-11-01T00:00:00Z", "screen"); err != nil {
			t.Fatal(err)
		}
		if err := usageWith(&Service{AppDB: app}); err == nil || !strings.Contains(err.Error(), "相談の取り下げ記録") {
			t.Fatalf("取り下げの行を読めないのに集計を続けた: %v", err)
		}
	})
	t.Run("閉じた接続", func(t *testing.T) {
		app := pgtest.New(t)
		if err := app.Close(); err != nil {
			t.Fatal(err)
		}
		if err := usageWith(&Service{AppDB: app}); err == nil || !strings.Contains(err.Error(), "相談の取り下げ記録") {
			t.Fatalf("取り下げ記録を読めないのに集計を続けた: %v", err)
		}
	})
	t.Run("要約では読まない", func(t *testing.T) {
		if err := usageWith(&Service{Summary: true, Drafts: func(context.Context) ([]map[string]any, error) { return nil, readFailure }}); err != nil {
			t.Fatal(err)
		}
	})
}
