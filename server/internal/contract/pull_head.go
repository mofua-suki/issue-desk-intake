package contract

import "fmt"

// PullHeadIs は、Gitea のPRの head が依頼の作業枝を指すかを返す。マージ後に作業枝を消すと、Gitea は
// head.ref を枝名ではなく refs/pull/<PR番号>/head にし、元の枝名は head.label に残す。枝名だけで比べると、
// 枝を片付けたマージ済みのPRをすべて「マージを確認できない」と扱っていた。
func PullHeadIs(head map[string]any, pr int64, branch string) bool {
	if branch == "" || head == nil {
		return false
	}
	ref, _ := head["ref"].(string)
	if ref == branch {
		return true
	}
	label, _ := head["label"].(string)
	return ref == fmt.Sprintf("refs/pull/%d/head", pr) && label == branch
}
