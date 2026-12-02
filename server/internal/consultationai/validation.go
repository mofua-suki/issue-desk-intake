package consultationai

import (
	"context"
	"errors"
	"issue-desk-intake/server/internal/fleet"
	"sort"
	"strings"
	"time"

	"issue-desk-intake/server/internal/contract"
	"issue-desk-intake/server/internal/jobs"
	"issue-desk-intake/server/internal/usage"
)

func validateScope(scope map[string]any) error {
	if scope == nil {
		return errors.New("変更範囲の宣言がありません")
	}
	known, valid := scope["known"].(bool)
	if !valid {
		return errors.New("変更範囲のknownは真偽値です")
	}
	if none, exists := scope["none"]; exists {
		flag, ok := none.(bool)
		if !ok {
			return errors.New("変更範囲のnoneは真偽値です")
		}
		if flag {
			if !known || len(fleet.Elements(scope["paths"])) != 0 {
				return errors.New("変更なしの宣言とknownまたはpathsが矛盾しています")
			}
			scope["paths"] = []any{}
			scope["reason"] = ""
			return nil
		}
	}
	if !known {
		scope["paths"] = []any{}
		if strings.TrimSpace(fleet.Text(scope["reason"])) == "" {
			scope["reason"] = "固定版資料から範囲を特定できません"
		}
		return nil
	}
	paths := fleet.Elements(scope["paths"])
	if len(paths) < 1 || len(paths) > 40 {
		return errors.New("変更範囲のパスは1〜40件です")
	}
	input := []string{}
	for _, value := range paths {
		if fleet.Text(value) == "*" {
			return errors.New("全体を特定済みの変更範囲にできません")
		}
		input = append(input, fleet.Text(value))
	}
	normalized, err := jobs.NormalizeScope(input)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	out := []any{}
	directory := false
	for _, p := range normalized {
		key := strings.ToUpper(p)
		if !seen[key] {
			out = append(out, p)
			seen[key] = true
		}
		directory = directory || strings.HasSuffix(p, "/")
	}
	if directory && strings.TrimSpace(fleet.Text(scope["reason"])) == "" {
		return errors.New("ディレクトリの変更範囲には具体的な理由が必要です")
	}
	if !directory {
		scope["reason"] = ""
	}
	scope["paths"] = out
	return nil
}
func controllerQuestion(answer Record, question, reason string) {
	questions := append([]any{}, fleet.Elements(answer["questions"])...)
	for _, item := range questions {
		if fleet.Text(item) == question {
			return
		}
	}
	answer["questions"] = append(questions, question)
	answer["ready"] = false
	reasons := append([]any{}, fleet.Elements(answer["questionReasons"])...)
	answer["questionReasons"] = append(reasons, Record{"question": question, "reason": reason, "controller": true})
}

type groupScopeError struct{ project string }

func (e *groupScopeError) Error() string {
	return "組の対象 " + e.project + " に対象範囲が必要です"
}

func (s *Service) crossApproval(ctx context.Context, d, answer Record, m *materials) error {
	parent := fleet.Text(d["project"])
	targets := map[string]bool{}
	for _, item := range fleet.Elements(answer["splitIssues"]) {
		project := fleet.Text(fleet.Object(item)["project"])
		if project == "" {
			project = parent
		}
		targets[project] = true
	}
	if len(m.group) > 0 && len(fleet.Elements(answer["splitIssues"])) == 0 {
		targets[parent] = true
	}
	cross := fleet.Object(answer["crossProject"])
	// Work on a copy: the AI response is also retained for other processing.
	cleanCross := Record{}
	for key, value := range cross {
		cleanCross[key] = value
	}
	cleanCross["reason"] = withoutApprovalRecord(fleet.Text(cross["reason"]))
	cleanScopes := []any{}
	for _, raw := range fleet.Elements(cross["scopes"]) {
		entry := fleet.Object(raw)
		clean := Record{}
		for key, value := range entry {
			clean[key] = value
		}
		clean["scope"] = withoutApprovalRecord(fleet.Text(entry["scope"]))
		cleanScopes = append(cleanScopes, clean)
	}
	cleanCross["scopes"] = cleanScopes
	cross = cleanCross
	scopes, seen, exception, err := crossScopes(cross, m)
	if err != nil {
		return err
	}
	for repo := range seen {
		targets[repo] = true
	}
	if err := m.checkRepositoryGroup(answer, cross, scopes); err != nil {
		return err
	}
	requiresReceipt := len(m.group) > 0 || exception
	if requiresReceipt {
		if err := bindGroupReason(scopes, cross); err != nil {
			return err
		}
	}
	outside := false
	orderedTargets := make([]string, 0, len(targets))
	for target := range targets {
		if !m.allowed[target] {
			return errors.New("許可対象外のプロジェクトを提案しています")
		}
		orderedTargets = append(orderedTargets, target)
	}
	sort.Strings(orderedTargets)
	for _, target := range orderedTargets {
		outside = outside || target != parent
		if target != parent && !seen[target] {
			if len(m.group) > 0 {
				return &groupScopeError{project: target}
			}
			return errors.New("分割先が明示した変更対象の集合にありません")
		}
	}
	if !outside {
		return nil
	}
	if len(m.group) > 0 {
		for _, target := range orderedTargets {
			if !seen[target] {
				return &groupScopeError{project: target}
			}
		}
	}
	if strings.TrimSpace(fleet.Text(cross["reason"])) == "" || len(scopes) == 0 || len(scopes) > 25 {
		return errors.New("複数プロジェクトの理由と対象範囲が必要です")
	}
	sort.Slice(scopes, func(i, j int) bool { return scopes[i]["project"] < scopes[j]["project"] })
	canonical, err := usage.Compact(marshal(scopes))
	if err != nil {
		return err
	}
	fingerprint := digest(canonical)
	scopeRecords := []any{}
	for _, scope := range scopes {
		scopeRecords = append(scopeRecords, Record{"project": scope["project"], "scope": scope["scope"]})
	}
	proposal := Record{"fingerprint": fingerprint, "reason": cross["reason"], "scopes": scopeRecords, "approvalMessageId": cross["approvalMessageId"]}
	if len(m.group) > 0 {
		proposal["repositoryGroup"] = true
	}
	answer["crossProposal"] = proposal
	approvals := append([]any{}, fleet.Elements(d["crossApprovals"])...)
	previousProposal := fleet.Object(d["crossProposal"])
	previous := fleet.Text(previousProposal["fingerprint"])
	if previous != fingerprint && (requiresReceipt || hasCrossExclusion(previousProposal)) {
		kept := approvals[:0]
		for _, item := range approvals {
			if len(m.group) == 0 && fleet.Object(item)["exceptionExplicit"] != true {
				kept = append(kept, item)
			}
		}
		approvals = kept
	}
	approved := savedCrossApproval(approvals, previous, fingerprint, requiresReceipt, exception)
	if !approved {
		if approval := s.crossApprovalFromReply(d, cross, fingerprint, requiresReceipt, exception, scopeRecords); approval != nil {
			approved = true
			approvals = append(approvals, approval)
		}
	}
	proposal["approved"] = approved
	fields := Record{"crossProposal": proposal, "crossApprovals": approvals}
	if err := s.save(ctx, d, fields); err != nil {
		return err
	}
	answer["crossApprovals"] = approvals
	if !approved {
		askCrossApproval(answer, cross, scopes, len(m.group) > 0, exception)
	}
	return nil
}

// savedCrossApproval reports whether a saved approval covers this proposal fingerprint.
func savedCrossApproval(approvals []any, previous, fingerprint string, requiresReceipt, exception bool) bool {
	for _, item := range approvals {
		approval := fleet.Object(item)
		if approval["fingerprint"] == fingerprint && (!exception || approval["exceptionExplicit"] == true) &&
			(!requiresReceipt || previous == fingerprint && validGroupApprovalReceipt(approval["exceptionApproval"], fingerprint)) {
			return true
		}
	}
	return false
}

// askCrossApproval shows the reason and scopes and asks the user to approve them.
func askCrossApproval(answer, cross Record, scopes []map[string]string, grouped, exception bool) {
	description := []string{fleet.Text(cross["reason"])}
	for _, scope := range scopes {
		description = append(description, scope["project"]+": "+scope["scope"])
	}
	question := "上の理由・対象リポジトリ・変更範囲で複数プロジェクトへの変更を進めてよいか、返信で了承してください。修正は了承として扱いません。"
	if grouped || exception {
		question += "了承する場合は『了承します』または『承認します』と返信してください。除外対象がある場合はその理由と条件も了承の対象です。"
		if grouped || exception {
			question += "運用代行PCからは提示の指紋をapprovalFingerprint、利用者の承認発言をstatement、その日時をinstructionAtとして添えてください。"
		}
	}
	answer["reply"] = fleet.Text(answer["reply"]) + "\n\n" + strings.Join(description, "\n")
	controllerQuestion(answer, question, "複数プロジェクトの対象集合に対する利用者の了承が必要です")
}

// crossScopes validates the declared change scopes of a cross-project answer.
func crossScopes(cross Record, m *materials) ([]map[string]string, map[string]bool, bool, error) {
	scopes := []map[string]string{}
	seen := map[string]bool{}
	exception := false
	for _, item := range fleet.Elements(cross["scopes"]) {
		entry := fleet.Object(item)
		repo, scope := fleet.Text(entry["project"]), strings.Join(strings.Fields(fleet.Text(entry["scope"])), " ")
		if !m.allowed[repo] || scope == "" || contract.UTF16Length(scope) > 2000 || seen[repo] {
			return nil, nil, false, errors.New("複数プロジェクトの対象範囲が不正です")
		}
		seen[repo] = true
		exception = exception || isCrossExclusion(scope)
		scopes = append(scopes, map[string]string{"project": repo, "scope": scope})
	}
	return scopes, seen, exception, nil
}

func isCrossExclusion(scope string) bool {
	return strings.HasPrefix(scope, "除外理由: ") || strings.HasPrefix(scope, "除外:") || strings.HasPrefix(scope, "除外：")
}

func hasCrossExclusion(proposal Record) bool {
	for _, item := range fleet.Elements(proposal["scopes"]) {
		if isCrossExclusion(fleet.Text(fleet.Object(item)["scope"])) {
			return true
		}
	}
	return false
}

// crossApprovalFromReply returns the approval given by the user's latest reply to the
// proposal with this fingerprint, or nil when that reply does not approve it.
func (s *Service) crossApprovalFromReply(d, cross Record, fingerprint string, requiresReceipt, exception bool, scopeRecords []any) Record {
	reply := crossApprovalReply(d, fingerprint, requiresReceipt)
	if reply == nil {
		return nil
	}
	messageID := fleet.Text(reply["id"])
	if !requiresReceipt && messageID != fleet.Text(cross["approvalMessageId"]) {
		return nil
	}
	approval := Record{"fingerprint": fingerprint, "reason": cross["reason"], "scopes": scopeRecords, "messageId": messageID, "approvedAt": s.options.Now().UTC().Format(time.RFC3339Nano), "exceptionExplicit": exception}
	if requiresReceipt {
		approval["exceptionApproval"] = reply["groupExceptionApproval"]
	}
	return approval
}

// crossApprovalReply finds the latest user reply to the assistant's matching proposal
// and verifies the intake receipt when the proposal requires one.
func crossApprovalReply(d Record, fingerprint string, requiresReceipt bool) Record {
	if requiresReceipt && (fingerprint == "" || fleet.Text(fleet.Object(d["crossProposal"])["fingerprint"]) != fingerprint) {
		return nil
	}
	messages := fleet.Elements(d["messages"])
	lastUser := len(messages) - 1
	for ; lastUser >= 0; lastUser-- {
		message := fleet.Object(messages[lastUser])
		if message["role"] == "user" {
			break
		}
		if requiresReceipt && message["role"] == "assistant" {
			return nil
		}
	}
	if lastUser < 0 {
		return nil
	}
	reply := fleet.Object(messages[lastUser])
	if fleet.Text(reply["id"]) == "" {
		return nil
	}
	if requiresReceipt && (!explicitGroupExceptionReply(fleet.Text(reply["text"])) || !validGroupApprovalReceipt(reply["groupExceptionApproval"], fingerprint)) {
		return nil
	}
	for index := lastUser - 1; index >= 0; index-- {
		shown := fleet.Object(messages[index])
		if shown["role"] != "assistant" {
			if requiresReceipt {
				return nil
			}
			continue
		}
		if shown["crossProposal"] != fingerprint {
			return nil
		}
		return reply
	}
	return nil
}

func explicitGroupExceptionReply(reply string) bool {
	switch strings.TrimSpace(reply) {
	case "了承します", "承認します":
		return true
	}
	return false
}

func validGroupApprovalReceipt(raw any, fingerprint string) bool {
	receipt := fleet.Object(raw)
	if fleet.Text(receipt["fingerprint"]) != fingerprint {
		return false
	}
	return receipt["via"] == "screen" || receipt["via"] == "chat" && fleet.Text(receipt["pc"]) != "" && fleet.Text(receipt["statement"]) != "" && fleet.Text(receipt["instructionAt"]) != ""
}
