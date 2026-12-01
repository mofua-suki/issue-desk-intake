package issueapi

import (
	"context"
	"testing"
)

type commentCounter struct {
	*fakeAPI
	comments int
}

func (c *commentCounter) Comments(ctx context.Context, repo string, n int64) ([]Object, error) {
	c.comments++
	return c.fakeAPI.Comments(ctx, repo, n)
}

// 終了済みの仕事の追跡に使う読取は、Detail と同じ開閉と終了理由を返し、コメントを読まない。
func TestCloseStateMatchesDetailWithoutCommentsPostgres(t *testing.T) {
	f := newFixture(t)
	f.api.issue["state"], f.api.issue["closed_at"] = "closed", "2026-11-01T01:00:00Z"
	// 追跡が closed の分岐に入るのは、仕事が closed のとき。
	if _, e := f.pg.ExecContext(f.ctx, "UPDATE jobs SET status='closed' WHERE id=$1", f.job); e != nil {
		t.Fatal(e)
	}
	if e := f.s.save(f.ctx, "close_reasons", "owner/repo#1", Object{"reason": "voluntary", "source": "token", "closedAt": f.api.issue["closed_at"]}); e != nil {
		t.Fatal(e)
	}
	counter := &commentCounter{fakeAPI: f.api}
	f.s.o.Gitea = counter
	state, e := f.s.CloseState(f.ctx, "owner/repo", 1)
	if e != nil || counter.comments != 0 {
		t.Fatalf("state=%v err=%v comments=%d", state, e, counter.comments)
	}
	reason, _ := state["closeReason"].(Object)
	if state["state"] != "closed" || reason["reason"] != "voluntary" || reason["source"] != "token" {
		t.Fatalf("state=%v", state)
	}
	detail, e := f.s.Detail(f.ctx, "owner/repo", 1, false, false)
	if e != nil {
		t.Fatal(e)
	}
	full, _ := detail["closeReason"].(Object)
	if detail["state"] != state["state"] || full["reason"] != reason["reason"] || full["source"] != reason["source"] || counter.comments == 0 {
		t.Fatalf("detail state=%v reason=%v / state=%v comments=%d", detail["state"], full, state, counter.comments)
	}
}
