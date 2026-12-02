package operations

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"time"

	"issue-desk-intake/server/internal/fleet"
)

// AttentionForList supplies records only to the list snapshot, not the alerts API.
func (s *Service) AttentionForList(ctx context.Context, report func(string, time.Duration)) ([]any, error) {
	visible, err := s.AttentionWithTiming(ctx, report)
	if err != nil {
		return nil, err
	}
	records, err := s.StoppedWorkRecords(ctx)
	if err != nil {
		return nil, err
	}
	for _, r := range records {
		var generation any
		if r.Generation != nil {
			generation = *r.Generation
		}
		visible = append(visible, map[string]any{"kind": "stopped_work_record", "project": r.Project, "number": r.Number, "status": r.Status, "generation": generation, "nextActor": r.Actor, "nextAction": r.Action, "recheckAt": r.Deadline.UTC().Format(time.RFC3339Nano)})
	}
	reservations, err := s.PostgreSQL.QueryContext(ctx, `SELECT key,value FROM settings WHERE key LIKE 'stopped-work-recheck:%'`)
	if err != nil {
		return nil, err
	}
	defer reservations.Close()
	type reservation struct {
		State  string            `json:"state"`
		Record StoppedWorkRecord `json:"record"`
		Action string            `json:"action"`
	}
	states := map[string]reservation{}
	for reservations.Next() {
		var key string
		var raw []byte
		var value reservation
		if err := reservations.Scan(&key, &raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &value); err != nil {
			return nil, err
		}
		states[key] = value
	}
	if err := reservations.Err(); err != nil {
		return nil, err
	}
	resolved := map[string]bool{}
	changedTargets := map[string]bool{}
	for _, r := range records {
		reservation := states[stoppedReservationKey(r)]
		if reservation.State != "" && (r.Status == "failed" || r.Status == "held") && (r.Status != reservation.Record.Status || !reflect.DeepEqual(r.HoldReason, reservation.Record.HoldReason)) {
			changedTargets[fmt.Sprintf("%s#%d", r.Project, r.Number)] = true
		}
	}
	for _, item := range visible {
		v := fleet.Object(item)
		target := fmt.Sprintf("%s#%d", fleet.Text(v["project"]), int64(fleet.Number(v["number"])))
		if changedTargets[target] && (v["recoveryState"] == "send_unknown" || v["recoveryState"] == "send_rejected") {
			continue
		}
		if v["kind"] == "job_recovery" && (v["handoff"] == true || v["requiresUser"] == true || v["recoveryState"] == "send_unknown" || v["recoveryState"] == "send_rejected" || v["recoveryState"] == "abandoned") {
			resolved[target] = true
		}
	}
	suppress := map[string]bool{}
	handoffs := []any{}
	for _, r := range records {
		reservation := states[stoppedReservationKey(r)]
		state := reservation.State
		changed := r.Status != reservation.Record.Status || !reflect.DeepEqual(r.HoldReason, reservation.Record.HoldReason)
		if state != "reserved" && state != "handoff" && !(state == "sent" && changed) {
			continue
		}
		if changed && r.Status != "failed" && r.Status != "held" {
			continue
		}
		target := fmt.Sprintf("%s#%d", r.Project, r.Number)
		if resolved[target] {
			continue
		}
		suppress[target] = true
		reason := r.Action
		if state == "handoff" && reservation.Action != "" {
			reason = reservation.Action
		}
		if state == "reserved" {
			reason = "受付担当が再確認の送信結果と現在の状態を確認する。結果不明の要求は再送しない。"
		}
		if changed {
			reason = "現在の失敗理由と実行履歴を確認し、再開条件を決める。前回の送信結果も確認し、結果不明の要求は再送しない。"
			if r.Status == "held" {
				reason = "現在の保留理由を確認し、回答または解除に必要な対応と担当を決める。前回の送信結果も確認し、結果不明の要求は再送しない。"
				if r.HoldReason != nil && *r.HoldReason == "question" {
					reason = "保留中の質問と回答待ちの相手を確認し、回答と再開条件を決める。前回の送信結果も確認し、結果不明の要求は再送しない。"
				}
			}
		}
		handoffs = append(handoffs, map[string]any{"key": "stopped-work-handoff:" + target, "kind": "stopped_work_handoff", "project": r.Project, "number": r.Number, "state": "notify", "handoff": true, "reason": reason, "nextActor": "受付", "nextAction": reason})
	}
	filtered := visible[:0]
	for _, item := range visible {
		v := fleet.Object(item)
		target := fmt.Sprintf("%s#%d", fleet.Text(v["project"]), int64(fleet.Number(v["number"])))
		if suppress[target] && changedTargets[target] && v["kind"] == "job_recovery" && v["recoveryState"] == "send_unknown" {
			continue
		}
		if suppress[target] && v["kind"] == "job_recovery" && v["recoveryState"] == "skipped" && v["requiresUser"] != true && v["handoff"] != true {
			continue
		}
		filtered = append(filtered, item)
	}
	return append(filtered, handoffs...), nil
}
