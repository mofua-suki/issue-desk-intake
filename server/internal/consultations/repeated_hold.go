package consultations

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"

	"issue-desk-intake/server/internal/contract"
	"issue-desk-intake/server/internal/fleet"
)

// repeatHeldAnswer records the actual question and reason presented with an answer.
// Old messages without that evidence are deliberately not considered matches.
func repeatHeldAnswer(next, current, data Record, body, now string) (bool, error) {
	for key := range data {
		switch key {
		case "text", "id", "messageId", "expectedRevision", "revision":
		case "images":
			if len(fleet.Items(data[key])) != 0 {
				return false, nil
			}
		default:
			return false, nil
		}
	}
	if !is(text(current["status"]), "draft", "intake_waiting") || current["ready"] == true || len(fleet.Items(data["images"])) != 0 || data["readEvidence"] != nil || data["approvalFingerprint"] != nil || data["tier"] != nil {
		return false, nil
	}
	questions, reasons := fleet.Items(current["questions"]), fleet.Items(current["questionReasons"])
	if len(questions) == 0 || len(reasons) == 0 {
		return false, nil
	}
	for _, raw := range reasons {
		r := record(raw)
		if strings.TrimSpace(text(r["question"])) == "" || strings.TrimSpace(text(r["reason"])) == "" {
			return false, nil
		}
	}
	encoded, err := json.Marshal([]any{questions, reasons})
	if err != nil {
		return false, nil
	}
	hold := fmt.Sprintf("%x", sha256.Sum256(encoded))
	messages := fleet.Items(next["messages"])
	last := record(messages[len(messages)-1])
	last["answeredHold"] = hold
	previous := fleet.Items(current["messages"])
	// Assistant and proxy messages may occur between successive user answers.
	var presentation Record
	count := 1
	for i := len(previous) - 1; i >= 0; i-- {
		m := record(previous[i])
		switch m["role"] {
		case "assistant":
			if presentation == nil {
				presentation = m
			}
		case "proxy":
		case "user":
			if text(m["text"]) != body || text(m["answeredHold"]) != hold {
				i = -1
				break
			}
			count++
		default:
			i = -1
		}
	}

	if count < 2 {
		return false, nil
	}
	reply := text(presentation["text"])
	if i := strings.Index(reply, "\n\n要対応: 同じ保留が3回続いています。未解決事項と担当:\n"); i >= 0 {
		reply = reply[:i]
	}
	if reply == "" {
		return false, nil
	}
	if count >= 3 {
		reply += "\n\n要対応: 同じ保留が3回続いています。未解決事項と担当:\n"
		for _, raw := range reasons {
			r := record(raw)
			reply += fmt.Sprintf("- %s: %s（担当: 利用者）\n", text(r["question"]), text(r["reason"]))
		}
	}
	id, err := newID()
	if err != nil {
		return false, nil
	}
	message := Record{"id": id, "role": "assistant", "text": reply, "at": now}
	for _, key := range []string{"completionProposal", "completionPlan", "crossProposal"} {
		if v, ok := presentation[key]; ok {
			message[key] = v
		}
	}
	candidate := append(messages, message)
	if _, err := projectConversation(candidate, contract.ConversationLimit); err != nil {
		return false, refuse(400, "会話全体の上限80000 UTF-16コード単位を超えています（絵文字などは2単位）。長いファイル本文は貼らず、リポジトリ相対パスで指してください。")
	}
	next["messages"] = candidate
	revision, _ := integer(current["revision"])
	next["revision"], next["updatedAt"], next["status"], next["ready"], next["queued"] = revision+1, now, current["status"], false, false
	return true, nil
}
