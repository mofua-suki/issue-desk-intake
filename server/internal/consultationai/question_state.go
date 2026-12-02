package consultationai

import (
	"fmt"
	"strings"

	"issue-desk-intake/server/internal/fleet"
)

// resolvedByMessage only considers a transition validated in this turn, not a
// previously resolved question or an unverified model declaration.
func resolvedByMessage(d, answer Record, messageID string) bool {
	if messageID == "" {
		return false
	}
	previous := map[string]bool{}
	for _, raw := range fleet.Elements(d["questionState"]) {
		item := fleet.Object(raw)
		if item["resolved"] != true {
			previous[fleet.Text(item["id"])] = true
		}
	}
	for _, raw := range fleet.Elements(answer["questionState"]) {
		item := fleet.Object(raw)
		if previous[fleet.Text(item["id"])] && item["resolved"] == true && fleet.Text(item["messageId"]) == messageID {
			return true
		}
	}
	return false
}

// questionStateValid rejects incomplete persisted state without discarding it.
func questionStateValid(value any) bool {
	if value == nil {
		return true
	}
	items := fleet.Elements(value)
	if items == nil {
		return false
	}
	ids := map[string]bool{}
	for _, raw := range items {
		item := fleet.Object(raw)
		id := fleet.Text(item["id"])
		resolved, ok := item["resolved"].(bool)
		if item == nil || id == "" || ids[id] || strings.TrimSpace(fleet.Text(item["question"])) == "" || fleet.Elements(item["reasons"]) == nil || !ok {
			return false
		}
		if resolved && (fleet.Text(item["messageId"]) == "" || fleet.Text(item["answer"]) == "") {
			return false
		}
		ids[id] = true
	}
	return true
}

// reconcileQuestionState uses only explicit, message-bound resolutions. An omitted
// question is not evidence that the user answered it.
func reconcileQuestionState(d, answer Record) {
	_, enabled := answer["questionResolutions"]
	if !enabled && d["questionState"] == nil {
		return
	}
	if !questionStateValid(d["questionState"]) {
		answer["questionState"] = fleet.Clone(d["questionState"])
		answer["_questionStateInvalid"] = true
		for _, q := range fleet.Elements(d["questions"]) {
			found := false
			for _, current := range fleet.Elements(answer["questions"]) {
				if fleet.Text(current) == fleet.Text(q) {
					found = true
					break
				}
			}
			if !found {
				answer["questions"] = append(fleet.Elements(answer["questions"]), q)
			}
		}
		answer["questionReasons"] = append(fleet.Elements(answer["questionReasons"]), fleet.Elements(d["questionReasons"])...)
		controllerQuestion(answer, "保存された質問の状態を確認できません。相談の記録を復旧してください。", "保存された質問の状態が不完全なため、解決の判定を停止しました。")
		answer["ready"] = false
		return
	}
	state := []any{}
	latest := Record(nil)
	messages := fleet.Elements(d["messages"])
	if len(messages) > 0 {
		m := Record(fleet.Object(messages[len(messages)-1]))
		if m["role"] == "user" {
			latest = m
		}
	}
	resolutions := map[string]bool{}
	for _, raw := range fleet.Elements(answer["questionResolutions"]) {
		r := fleet.Object(raw)
		if latest != nil && fleet.Text(latest["id"]) != "" && fleet.Text(r["messageId"]) == fleet.Text(latest["id"]) && fleet.Text(r["answer"]) != "" && fleet.Text(r["answer"]) == fleet.Text(latest["text"]) && r["resolved"] == true {
			resolutions[fleet.Text(r["id"])+"\x00"+fleet.Text(r["question"])] = true
		}
	}
	known := map[string]bool{}
	unresolved := map[string]int{}
	questions := append([]any{}, fleet.Elements(answer["questions"])...)
	reasons := append([]any{}, fleet.Elements(answer["questionReasons"])...)
	for _, raw := range fleet.Elements(d["questionState"]) {
		item := Record(fleet.Object(fleet.Clone(raw)))
		q := fleet.Text(item["question"])
		if q == "" {
			continue
		}
		if item["resolved"] != true && fleet.Text(item["id"]) != "" && resolutions[fleet.Text(item["id"])+"\x00"+q] {
			item["resolved"], item["messageId"], item["answer"] = true, latest["id"], latest["text"]
		}
		state = append(state, item)
		known[q] = true
		if item["resolved"] == true {
			continue
		}
		unresolved[q]++
		for _, rawReason := range fleet.Elements(item["reasons"]) {
			present := false
			for _, r := range reasons {
				if string(marshal(r)) == string(marshal(rawReason)) {
					present = true
					break
				}
			}
			if !present {
				reasons = append(reasons, rawReason)
			}
		}
	}
	kept := []any{}
	for _, q := range questions {
		text := fleet.Text(q)
		if !known[text] {
			kept = append(kept, q)
			continue
		}
		if unresolved[text] > 0 {
			kept = append(kept, q)
			unresolved[text]--
		}
	}
	for _, raw := range state {
		item := fleet.Object(raw)
		q := fleet.Text(item["question"])
		if item["resolved"] != true && unresolved[q] > 0 {
			kept = append(kept, q)
			unresolved[q]--
		}
	}
	active := map[string]bool{}
	for _, q := range kept {
		active[fleet.Text(q)] = true
	}
	keptReasons := []any{}
	for _, r := range reasons {
		q := fleet.Text(fleet.Object(r)["question"])
		if !known[q] || active[q] {
			keptReasons = append(keptReasons, r)
		}
	}
	answer["questions"], answer["questionReasons"], answer["questionState"] = kept, keptReasons, state
	if len(kept) > 0 {
		answer["ready"] = false
	}
}

// Capture explicit independent questions before the plan-only question filter.
func captureDeclaredIndependentQuestions(answer Record) {
	if answer["questionState"] == nil || answer["_questionStateInvalid"] == true {
		return
	}
	declared := []any{}
	for _, q := range fleet.Elements(answer["independentQuestions"]) {
		for _, shown := range fleet.Elements(answer["questions"]) {
			if fleet.Text(q) != "" && fleet.Text(q) == fleet.Text(shown) {
				declared = append(declared, q)
				break
			}
		}
	}
	temporary := Record{"questionState": answer["questionState"], "questions": declared, "questionReasons": answer["questionReasons"]}
	captureQuestionState(temporary)
	answer["questionState"] = temporary["questionState"]
}

// Plan processing may remove model-written approval questions. Restore every
// independently tracked item afterwards without suppressing new controller holds.
func restoreOutstandingQuestions(answer Record) {
	counts := map[string]int{}
	for _, raw := range fleet.Elements(answer["questions"]) {
		counts[fleet.Text(raw)]++
	}
	needed := map[string]int{}
	for _, raw := range fleet.Elements(answer["questionState"]) {
		item := fleet.Object(raw)
		if item["resolved"] == true {
			continue
		}
		q := fleet.Text(item["question"])
		if q == "" {
			continue
		}
		needed[q]++
		if needed[q] > counts[q] {
			answer["questions"] = append(fleet.Elements(answer["questions"]), q)
		}
		for _, reason := range fleet.Elements(item["reasons"]) {
			found := false
			for _, current := range fleet.Elements(answer["questionReasons"]) {
				if string(marshal(current)) == string(marshal(reason)) {
					found = true
					break
				}
			}
			if !found {
				answer["questionReasons"] = append(fleet.Elements(answer["questionReasons"]), reason)
			}
		}
		answer["ready"] = false
	}
}

// captureQuestionState snapshots newly raised questions after controller checks.
// The plan confirmation is managed separately by its presentation receipt.
func captureQuestionState(answer Record) {
	if answer["questionState"] == nil || answer["_questionStateInvalid"] == true {
		return
	}
	state := append([]any{}, fleet.Elements(answer["questionState"])...)
	known := map[string]int{}
	usedIDs := map[string]bool{}
	for _, raw := range state {
		item := fleet.Object(raw)
		q := fleet.Text(item["question"])
		known[q]++
		usedIDs[fleet.Text(item["id"])] = true
		if item["resolved"] == true {
			continue
		}
		reasons := append([]any{}, fleet.Elements(item["reasons"])...)
		for _, candidate := range fleet.Elements(answer["questionReasons"]) {
			if fleet.Text(fleet.Object(candidate)["question"]) != q {
				continue
			}
			found := false
			for _, reason := range reasons {
				if string(marshal(reason)) == string(marshal(candidate)) {
					found = true
					break
				}
			}
			if !found {
				reasons = append(reasons, fleet.Clone(candidate))
			}
		}
		item["reasons"] = reasons
	}
	seen := map[string]int{}
	for _, raw := range fleet.Elements(answer["questions"]) {
		q := fleet.Text(raw)
		seen[q]++
		if strings.TrimSpace(q) == "" || seen[q] <= known[q] {
			continue
		}
		reasons := []any{}
		planQuestion := false
		for _, rawReason := range fleet.Elements(answer["questionReasons"]) {
			r := fleet.Object(rawReason)
			if fleet.Text(r["question"]) != q {
				continue
			}
			if r["controller"] == true && fleet.Text(r["reason"]) == completionQuestionReason {
				planQuestion = true
			}
			reasons = append(reasons, fleet.Clone(rawReason))
		}
		if planQuestion {
			continue
		}
		id := fmt.Sprintf("q-%d", len(state)+1)
		for usedIDs[id] {
			id += "-next"
		}
		state = append(state, Record{"id": id, "question": q, "reasons": reasons, "resolved": false})
		usedIDs[id] = true
	}
	answer["questionState"] = state
}

// Proxy answers are saved with their own message and must not revive as holds.
func resolveProxyQuestionState(answer Record, questions, answered []any, messageID string) {
	if answer["_questionStateInvalid"] == true {
		return
	}
	for _, a := range answered {
		row := fleet.Object(a)
		index := int(fleet.Number(row["index"]))
		if index <= 0 || index > len(questions) {
			continue
		}
		for _, raw := range fleet.Elements(answer["questionState"]) {
			item := fleet.Object(raw)
			if item["resolved"] != true && fleet.Text(item["question"]) == fleet.Text(questions[index-1]) {
				item["resolved"], item["messageId"], item["answer"] = true, messageID, row["answer"]
				break
			}
		}
	}
}

// proxyRemainder retains any tracked item the proxy did not answer, even when
// the proxy grouped two identical question texts into one request.
func proxyRemainder(answer Record, reasons []any) ([]any, []any) {
	remaining := []any{}
	counts := map[string]int{}
	for _, entry := range reasons {
		q := fleet.Text(fleet.Object(entry)["question"])
		remaining = append(remaining, q)
		counts[q]++
	}
	needed := map[string]int{}
	for _, raw := range fleet.Elements(answer["questionState"]) {
		item := fleet.Object(raw)
		if item["resolved"] == true {
			continue
		}
		q := fleet.Text(item["question"])
		if q == "" {
			continue
		}
		needed[q]++
		if needed[q] <= counts[q] {
			continue
		}
		remaining = append(remaining, q)
		for _, reason := range fleet.Elements(item["reasons"]) {
			found := false
			for _, existing := range reasons {
				if string(marshal(existing)) == string(marshal(reason)) {
					found = true
					break
				}
			}
			if !found {
				reasons = append(reasons, reason)
			}
		}
	}
	return remaining, reasons
}
