package proposals

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"issue-desk-intake/server/internal/gitea"
)

// コメント一覧が読取の上限（8MiB）を超えるIssueは、Issueが更新されるまで読み直さず、失敗も初回だけ
// 返す。流し直しても同じ応答で、毎分8MiBを読んで捨て、周期の失敗のログが毎分出ていたため。
func TestScanSkipsTooLargeCommentsUntilIssueChanges(t *testing.T) {
	s, _, _ := adoptFixture(t)
	reads := 0
	stamp := "2026-11-01T00:00:00Z"
	huge := `[{"id":1,"body":"` + strings.Repeat("x", (8<<20)+16) + `"}]`
	issues := "/api/v1/repos/owner/repo/" + "issues"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case issues:
			_ = json.NewEncoder(w).Encode([]Object{{"number": 1, "state": "open", "updated_at": stamp, "comments": 1}})
		case issues + "/1/comments":
			reads++
			_, _ = w.Write([]byte(huge))
		default:
			t.Errorf("予期しない経路: %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	token := filepath.Join(t.TempDir(), "fixture-token")
	if err := os.WriteFile(token, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	client, err := gitea.New(server.URL, token, nil)
	if err != nil {
		t.Fatal(err)
	}
	s.o.Gitea, s.o.Issues, s.o.Comments = client, client.Issues, client.Comments
	err = s.Scan(context.Background())
	if err == nil || !strings.Contains(err.Error(), "上限") || reads != 1 {
		t.Fatalf("初回: err=%v reads=%d", err, reads)
	}
	if err = s.Scan(context.Background()); err != nil || reads != 1 {
		t.Fatalf("未更新のIssueを読み直しました: err=%v reads=%d", err, reads)
	}
	stamp = "2026-11-01T00:01:00Z"
	if err = s.Scan(context.Background()); err == nil || reads != 2 {
		t.Fatalf("更新されたIssueを読み直していません: err=%v reads=%d", err, reads)
	}
}
