package consultationai

import (
	"bytes"
	"context"
	"fmt"
	"issue-desk-intake/server/internal/fleet"
	"issue-desk-intake/server/internal/references"
	"regexp"
	"strconv"
	"strings"
)

var commonHistoryNumber = regexp.MustCompile(`共通番号\s*#?([1-9][0-9]*)`)
var mentionedDeskNumber = regexp.MustCompile(`(?:共通番号\s*#?|#)([1-9][0-9]{0,8})(?:[^0-9A-Za-z_]|$)`)
var nonDeskPrefix = regexp.MustCompile(`(?i)(?:PR|Gitea(?:番号)?)\s*$`)
var claimedReferenceIdentity = regexp.MustCompile(`(?i)([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)#([1-9][0-9]{0,8})\s*[（(]\s*共通番号\s*#?([1-9][0-9]{0,8})\s*[）)]`)
var statedReferenceIdentity = regexp.MustCompile(`(?i)([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)#([1-9][0-9]{0,8})\s*(?:は|が|=|＝)\s*共通番号\s*#?([1-9][0-9]{0,8})(?:です|である|だ|に該当|に対応|と同じ)`)
var negativeCorrespondence = regexp.MustCompile(`^\s*(?:しません|しない|していません|していない|せず|せぬ)`)
var doubleNegativeCorrespondence = regexp.MustCompile(`^\s*(?:しない|していない|せぬ)\s*(?:(?:わけ|訳)(?:では|じゃ)|ことは)\s*(?:ありません|ない|ないです)`)
var qualifiedHistoryNumber = regexp.MustCompile(`[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+#([1-9][0-9]{0,8})(?:[^0-9A-Za-z_]|$)`)
var historySubject = regexp.MustCompile(`経緯|閉じた理由|終了理由|失敗の理由|失敗理由|レビューの指摘|追加指示|後続の判断`)

// A collision alone does not invalidate a question about a separately mentioned
// common number, but an explicit conflicting identity does.
func mistakenHistoryQuestion(d, answer Record) bool {
	refs := []map[string]any{}
	mentioned := map[int64]bool{}
	qualified := map[int64]bool{}
	for _, raw := range fleet.Elements(d["messages"]) {
		m := fleet.Object(raw)
		if m["role"] == "user" {
			for _, line := range strings.Split(fleet.Text(m["text"]), "\n") {
				if strings.HasPrefix(strings.TrimSpace(line), ">") {
					continue
				}
				for _, match := range qualifiedHistoryNumber.FindAllStringSubmatch(line, -1) {
					if n, err := strconv.ParseInt(match[1], 10, 64); err == nil {
						qualified[n] = true
					}
				}
				for _, match := range mentionedDeskNumber.FindAllStringSubmatchIndex(line, -1) {
					before, token := line[:match[0]], line[match[0]:match[1]]
					if strings.HasPrefix(token, "#") && (nonDeskPrefix.MatchString(before) || before != "" && strings.ContainsRune("0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz_/#&.-", rune(before[len(before)-1]))) {
						continue
					}
					n, err := strconv.ParseInt(line[match[2]:match[3]], 10, 64)
					if err == nil {
						mentioned[n] = true
					}
				}
			}
			for _, ref := range fleet.Elements(m["references"]) {
				refs = append(refs, fleet.Object(ref))
			}
		}
	}
	texts := []string{fleet.Text(answer["reply"])}
	for _, q := range fleet.Elements(answer["questions"]) {
		texts = append(texts, fleet.Text(q))
	}
	text := strings.Join(texts, "\n")
	if !historySubject.MatchString(text) {
		return false
	}
	claims := claimedReferenceIdentity.FindAllStringSubmatch(text, -1)
	for _, match := range statedReferenceIdentity.FindAllStringSubmatchIndex(text, -1) {
		statement := text[match[0]:match[1]]
		if (strings.HasSuffix(statement, "に対応") || strings.HasSuffix(statement, "に該当")) && negativeCorrespondence.MatchString(text[match[1]:]) && !doubleNegativeCorrespondence.MatchString(text[match[1]:]) {
			continue
		}
		claims = append(claims, statedReferenceIdentity.FindStringSubmatch(statement))
	}
	for _, claim := range claims {
		issue, e1 := strconv.ParseInt(claim[2], 10, 64)
		desk, e2 := strconv.ParseInt(claim[3], 10, 64)
		if e1 != nil || e2 != nil {
			continue
		}
		for _, r := range refs {
			if r["resolution"] == "resolved" && strings.EqualFold(fleet.Text(r["project"]), claim[1]) && int64(fleet.Number(r["number"])) == issue && int64(fleet.Number(r["desk"])) != desk {
				return true
			}
		}
	}
	for _, match := range commonHistoryNumber.FindAllStringSubmatch(text, -1) {
		n, err := strconv.ParseInt(match[1], 10, 64)
		if err != nil {
			continue
		}
		collision, referenced := qualified[n], mentioned[n]
		for _, r := range refs {
			desk := int64(fleet.Number(r["desk"]))
			if desk == n {
				referenced = true
			}
			if int64(fleet.Number(r["number"])) == n && desk != n && r["resolution"] == "resolved" {
				collision = true
			}
		}
		if collision && !referenced {
			return true
		}
	}
	return false
}

// Keep reference facts on the user message that introduced them. Controller facts
// must not be mistaken for a fresh decision or an assistant's assessment.
func (s *Service) saveResolvedReferences(ctx context.Context, d Record, refs any) error {
	messages := append([]any{}, fleet.Elements(d["messages"])...)
	for i := len(messages) - 1; i >= 0; i-- {
		m := fleet.Object(messages[i])
		if m["role"] != "user" {
			continue
		}
		next := map[string]any{}
		for key, value := range m {
			next[key] = value
		}
		next["references"] = refs
		messages[i] = next
		break
	}
	return s.save(ctx, d, Record{"references": refs, "messages": messages})
}

// promptReferences keeps the fallback for old records whose current reference
// data differs from the references carried by the latest user message.
func promptReferences(d Record) any {
	refs := d["references"]
	if len(fleet.Elements(refs)) == 0 {
		return refs
	}
	messages := fleet.Elements(d["messages"])
	for i := len(messages) - 1; i >= 0; i-- {
		message := fleet.Object(messages[i])
		if message["role"] != "user" {
			continue
		}
		if bytes.Equal(marshal(refs), marshal(message["references"])) {
			return nil
		}
		break
	}
	return refs
}

func holdUnreadHistory(d, answer Record) {
	desks := references.UnreadHistoryDesks(map[string]any(d))
	if len(desks) == 0 {
		return
	}
	question := references.HistoryQuestion(desks)
	controllerQuestion(answer, question, references.HistoryUnreadNotice)
	answer["ready"] = false
	tagged := false
	for _, raw := range fleet.Elements(answer["questionReasons"]) {
		r := fleet.Object(raw)
		tagged = tagged || r["question"] == question && r["controller"] == true
	}
	if !tagged {
		answer["questionReasons"] = append(fleet.Elements(answer["questionReasons"]), map[string]any{"question": question, "reason": references.HistoryUnreadNotice, "controller": true})
	}
	if !strings.Contains(fleet.Text(answer["reply"]), references.HistoryUnreadNotice) {
		answer["reply"] = strings.TrimSpace(fleet.Text(answer["reply"]) + "\n\n" + references.HistoryUnreadNotice + "\n" + fmt.Sprintf("%d. %s", len(fleet.Elements(answer["questions"])), question))
	}
}
