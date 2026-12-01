package issueapi

import "context"

// CloseState は、Issue の開閉と保存済みの終了理由だけを返す。依頼の追跡が終了済みの仕事を確かめる
// ときに使い、Detail と違ってコメント・依存・履歴を読まない。終了済みは毎周期すべて確かめるので、
// Detail ではコメント一覧の読取が終了済みの件数だけ毎周期増えていた。
func (s *Service) CloseState(ctx context.Context, repo string, n int64) (Object, error) {
	issue, e := s.detailIssue(ctx, repo, n)
	if e != nil {
		return nil, e
	}
	reason, e := s.closeReason(ctx, repo, issue)
	if e != nil {
		return nil, e
	}
	return Object{"state": issue["state"], "closeReason": reason}, nil
}
