package store

import (
	"context"
	"testing"
	"time"

	"issue-desk-intake/server/internal/auth"
	"issue-desk-intake/server/internal/pgtest"
)

// ReplacePCToken は名前の古いトークンを新しいものに置き換えて運用の代行を引き継ぎ、途中で失敗すれば何も変えない。
func TestReplacePCTokenCarriesDelegationAndRollsBack(t *testing.T) {
	ctx := context.Background()
	s := openPostgresApplication(t, pgtest.NewIsolated(t))
	now := time.UnixMilli(1793490000123)
	for _, token := range []PCTokenRecord{{ID: "old-id", Name: "strategy-officer", Hash: auth.Hash("old"), IssuedAt: now}, {ID: "other-id", Name: "other-pc", Hash: auth.Hash("other"), IssuedAt: now}} {
		if added, err := s.AddPCToken(ctx, token); err != nil || !added {
			t.Fatal(added, err)
		}
	}
	if _, err := s.SetDelegated(ctx, "old-id", true, now); err != nil {
		t.Fatal(err)
	}
	// 新しいトークンの id がほかのトークンと重なり、古いものを消した後の挿入で主キーの違反になる。
	if err := s.ReplacePCToken(ctx, PCTokenRecord{ID: "other-id", Name: "strategy-officer", Hash: auth.Hash("new"), IssuedAt: now}); err == nil {
		t.Fatal("主キーの違反で成功した")
	}
	if token, found, err := s.PCToken(ctx, auth.Hash("old")); err != nil || !found || token.ID != "old-id" || !token.Delegated {
		t.Fatal("失敗した置き換えが古いトークンか代行を消した", token, found, err)
	}
	if err := s.ReplacePCToken(ctx, PCTokenRecord{ID: "new-id", Name: "strategy-officer", Hash: auth.Hash("new"), IssuedAt: now}); err != nil {
		t.Fatal(err)
	}
	if _, found, err := s.PCToken(ctx, auth.Hash("old")); err != nil || found {
		t.Fatal("古いトークンが残った", found, err)
	}
	if token, found, err := s.PCToken(ctx, auth.Hash("new")); err != nil || !found || token.ID != "new-id" || !token.Delegated {
		t.Fatal("新しいトークンが代行を引き継いでいない", token, found, err)
	}
	if err := s.ReplacePCToken(ctx, PCTokenRecord{ID: "bad-id", Name: "a b", Hash: auth.Hash("bad"), IssuedAt: now}); err != ErrInvalidPCName {
		t.Fatal("不正な名前を受け付けた", err)
	}
}
