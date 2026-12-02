package consultationai

import (
	"context"
	"issue-desk-intake/server/internal/completionplan"
	"issue-desk-intake/server/internal/fleet"
	"slices"
	"strings"
)

const questionlessRecoveryNotice = "前の回答は起票可否が未確定で具体的な質問もありません。保存済みの提示と回答を照合し、該当計画への有効な了承があっても自動で起票せず、未確認事項と担当者の次の確認や判断を示してください。個別承認を代行しないでください。重複候補があれば候補を示して統合を提案し、削除しないでください。起票できない場合は未確定事項と担当者が次に行う判断または根拠の確認を具体的に示してください。"

func questionlessInput(d Record) string {
	for _, item := range slices.Backward(fleet.Elements(d["messages"])) {
		if message := fleet.Object(item); message["role"] == "user" {
			if id := fleet.Text(message["id"]); id != "" {
				return id
			}
			return digest(string(marshal(message)))
		}
	}
	return ""
}

func (r *readBudget) saveQuestionlessRetry(ctx context.Context, count int, input string) error {
	r.value["questionlessRetries"] = count
	r.value["questionlessRetryInput"] = input
	return r.save(ctx)
}

func questionlessEligible(d, answer Record) bool {
	return answer["ready"] != true && !hasQuestion(answer["questions"]) && !questionlessRecoveryStopped(d, answer)
}

func questionlessRecoveryStopped(d, answer Record) bool {
	return d["hold"] == true || fleet.Text(d["parentSplit"]) != "" || fleet.Object(answer["newProject"])["needed"] == true
}

// suggestQuestionlessDuplicates uses only explicitly saved draft hints. A hint is
// not proof of duplication: re-read the candidate and leave both records intact.
func (s *Service) suggestQuestionlessDuplicates(ctx context.Context, d, answer Record) error {
	reply := fleet.Text(answer["reply"])
	seen := map[string]bool{}
	var candidates []string
	for _, item := range fleet.Elements(d["duplicateHints"]) {
		label := fleet.Text(fleet.Object(item)["label"])
		id, ok := strings.CutPrefix(label, "下書き ")
		if !ok || !uuid.MatchString(id) || id == fleet.Text(d["id"]) || seen[id] || strings.Contains(reply, id) {
			continue
		}
		seen[id] = true
		candidate, found, err := s.options.Records.Get(ctx, "drafts", id)
		if err != nil {
			return err
		}
		if !found || fleet.Text(d["project"]) == "" || fleet.Text(candidate["project"]) == "" {
			continue
		}
		candidates = append(candidates, fleet.Text(candidate["project"])+":"+id)
	}
	if len(candidates) > 0 {
		answer["reply"] = strings.TrimSpace(reply + "\n\n重複候補の相談 " + strings.Join(candidates, "、") + " と内容を照合し、同じ依頼であれば統合を検討してください。候補の記録は残します。")
	}
	return nil
}

// holdUnconfirmedRecoveryPlan validates the saved presentation before an AI
// continuation can treat it as an agreement. A plan receipt is not approval
// for an individual protected operation.
func holdUnconfirmedRecoveryPlan(d, answer Record) {
	if answer["ready"] != true {
		return
	}
	previous, err := completionplan.Parse(d["completionPlan"])
	if err != nil {
		controllerQuestion(answer, "受付担当は保存された計画を確認し、依頼者は対象と着手前の確認方法を判断してください。", "保存された計画を照合できません")
		return
	}
	after := 0
	if fleet.Text(d["completionReconfirmation"]) != "" {
		after = completionplan.PendingAfter(d["messages"], d["completionReconfirmationAfter"])
	}
	presented, receipt, ok := completionplan.PresentedAfter(previous, d["messages"], after)
	candidate, candidateErr := completionplan.Parse(answer["completionPlan"])
	if !ok || candidateErr != nil || presented.Fingerprint() != previous.Fingerprint() || candidate.Fingerprint() != presented.Fingerprint() {
		controllerQuestion(answer, "受付担当は保存された計画と回答を照合し、依頼者は対象の計画を了承するか判断してください。", "対象計画への有効な了承を確認できません")
		return
	}
	if _, err := completionplan.CheckPresented(presented.Record(), d["messages"], receipt, after); err != nil {
		controllerQuestion(answer, "受付担当は保存された計画と回答を再確認し、依頼者は対象の計画を了承するか判断してください。", "対象計画の了承を検証できません")
		return
	}
	if completionplan.HasUserGate(presented) {
		controllerQuestion(answer, "受付担当は個別承認の状態と対象操作を確認し、未了の場合は依頼者が承認するか判断してください。", "計画の了承は個別操作の承認を代替しません")
		return
	}
	controllerQuestion(answer, "受付担当は未確認事項と着手前に確認する資料を特定し、依頼者はその確認結果と食い違い時の停止・報告を含む進め方を判断してください。", "計画の了承を確認しましたが、未確認事項の起票条件は受付担当による確認が必要です")
}
