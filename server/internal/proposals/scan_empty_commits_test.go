package proposals

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// PRのコミット一覧が空だった後続案は、1時間あけてから読み直し、失敗の報告も初回だけにする。
// マージ後に枝が消えたPRでは毎回空で、走査が毎分すべて失敗し、本当の失敗が埋もれていたため。
func TestScanWaitsAfterEmptyWorkerCommits(t *testing.T) {
	s, api, restart := adoptFixture(t)
	_, posted, _ := trunkMergeFixture(api)
	p := v3()
	p["id"] = workerFixtureID(posted, "1")
	api.comments = []Object{proposalComment(p, 10)}
	api.issue["updated_at"], api.issue["comments"] = "2026-11-01T00:00:00Z", 1
	commitsRoute := "/repos/owner/repo/" + "pulls/2/commits?limit=50&page=1"
	api.commits[commitsRoute] = []Object{}
	reads := 0
	api.before = func(route string) {
		if strings.HasPrefix(route, "/repos/owner/repo/"+"pulls/2/commits?") {
			reads++
		}
	}
	now := time.Date(2026, 11, 1, 3, 0, 0, 0, time.UTC)
	s.o.Now = func() time.Time { return now }
	if err := s.Scan(context.Background()); !errors.Is(err, errWorkerCommits) || reads != 1 {
		t.Fatalf("初回: err=%v reads=%d", err, reads)
	}
	now = now.Add(59 * time.Minute)
	if err := s.Scan(context.Background()); err != nil || reads != 1 {
		t.Fatalf("1時間以内に読み直しました: err=%v reads=%d", err, reads)
	}
	// 再起動しても間隔は保たれ、1時間たてば読み直す。報告は初回だけ。
	restart()
	s = &Service{o: s.o, records: s.records}
	now = now.Add(2 * time.Minute)
	if err := s.Scan(context.Background()); err != nil || reads != 2 {
		t.Fatalf("1時間後: err=%v reads=%d", err, reads)
	}
	if api.posts != 0 {
		t.Fatalf("unexpected post: %d", api.posts)
	}
}
