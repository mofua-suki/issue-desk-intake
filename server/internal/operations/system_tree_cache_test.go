package operations

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"issue-desk-intake/server/internal/fleet"
)

type countingTreeGitea struct {
	sha   string
	trees int
}

func (g *countingTreeGitea) Do(_ context.Context, method, endpoint string, _ any, out any) error {
	result := out.(*map[string]any)
	switch {
	case endpoint == "/repos/"+fleet.SystemProject:
		(*result)["default_branch"] = "trunk"
	case endpoint == "/repos/"+fleet.SystemProject+"/branches/trunk":
		(*result)["commit"] = map[string]any{"id": g.sha}
	case strings.HasPrefix(endpoint, "/repos/"+fleet.SystemProject+"/git/trees/"+g.sha):
		g.trees++
		(*result)["tree"] = []any{map[string]any{"path": "api/openapi/spec.yaml", "type": "blob", "mode": "100644", "size": float64(81001)}}
	default:
		return fmt.Errorf("unexpected %s %s", method, endpoint)
	}
	return nil
}

// 受付のリポジトリの同じコミットのファイル一覧は、要対応を読むたびに読み直さない。先頭が変われば読み直す。
func TestDesignDocAlertsReuseTreeOfSameCommit(t *testing.T) {
	g := &countingTreeGitea{sha: strings.Repeat("a", 40)}
	s := &Service{Gitea: g, Repositories: func() ([]string, error) { return []string{fleet.SystemProject}, nil }}
	s.InitSystemTreeCache()
	copied := *s // 要対応の読取は Service の写しで動く。
	for i, svc := range []*Service{s, &copied, s} {
		rows, err := svc.designDocAlerts(t.Context())
		if err != nil || len(rows) != 1 {
			t.Fatalf("read %d: alerts=%v err=%v", i, rows, err)
		}
	}
	if g.trees != 1 {
		t.Fatalf("tree reads = %d, want 1", g.trees)
	}
	g.sha = strings.Repeat("b", 40)
	if rows, err := s.designDocAlerts(t.Context()); err != nil || len(rows) != 1 || g.trees != 2 {
		t.Fatalf("after new commit: alerts=%v err=%v trees=%d", rows, err, g.trees)
	}
}

// 要求ごとに作る Service（画面の要対応の一覧）も、共有のキャッシュを受け取れば読み直さない。
func TestDesignDocAlertsShareTreeAcrossRequestServices(t *testing.T) {
	g := &countingTreeGitea{sha: strings.Repeat("c", 40)}
	holder := &Service{}
	holder.InitSystemTreeCache()
	for i := 0; i < 3; i++ {
		s := &Service{Gitea: g, Repositories: func() ([]string, error) { return []string{fleet.SystemProject}, nil }}
		s.ShareSystemTreeCache(holder)
		if rows, err := s.designDocAlerts(t.Context()); err != nil || len(rows) != 1 {
			t.Fatalf("request %d: alerts=%v err=%v", i, rows, err)
		}
	}
	if g.trees != 1 {
		t.Fatalf("tree reads = %d, want 1", g.trees)
	}
}
