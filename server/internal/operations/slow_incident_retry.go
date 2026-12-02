package operations

import (
	"context"
	"errors"
	"fmt"
	"time"

	"issue-desk-intake/server/internal/fleet"
)

type slowIncidentRetrySender interface {
	RetrySlowIncident(context.Context, *SlowIncidentFiling, func(context.Context, *SlowIncidentFiling) error, func(context.Context) error) (map[string]any, bool, error)
}

// RetrySlowIncidentFiling claims only a recorded definite POST failure. The
// claim is durable before contacting the sender, so a crash becomes unknown.
func (a *IncidentActions) RetrySlowIncidentFiling(ctx context.Context, incidentID string, sender SlowIncidentSender) (map[string]any, error) {
	retry, ok := sender.(slowIncidentRetrySender)
	if !ok {
		return nil, errors.New("遅延有事の再送先がありません")
	}
	f, err := a.savedSlowIncidentFiling(ctx, incidentID)
	if err != nil {
		return nil, err
	}
	id := SlowIncidentSubmissionID(f.IncidentID, f.Cause)
	claimed := false
	var previousMessage any
	var sequence int
	err = a.Service.changeIncident(ctx, incidentID, func(row map[string]any) error {
		record := fleet.Object(row["slowFiling"])
		if record == nil || record["id"] != id || record["cause"] != f.Cause || record["directPR"] != f.DirectPR || !slowRowMatches(row, f) || row["slowJudgement"] != "problem" || row["slowCause"] != f.Cause || row["slowDirectPR"] != f.DirectPR {
			return errors.New("起票予約が一致しません")
		}
		failures := fleet.Number(record["failureCount"])
		if record["result"] != "failed" || record["failureKind"] != "post" || failures < 1 || failures >= 3 || failures != float64(int(failures)) {
			return nil
		}
		sequence = int(fleet.Number(record["retrySequence"])) + 1
		previousMessage = record["message"]
		record["result"], record["reported"], record["retrySequence"] = "unknown", false, sequence
		record["message"] = fmt.Sprintf("再送%d回目を照合中です。送信結果が不明な場合は再送しません。", int(fleet.Number(record["retryCount"]))+1)
		if f.DirectPR {
			record["message"] = fleet.Text(record["message"]) + " 直接PRが必要です。"
		}
		a.Service.incidentNote(row, "起票再照合", fleet.Text(record["message"]))
		claimed = true
		return nil
	})
	if err != nil || !claimed {
		return nil, err
	}
	validationFailed := false
	marked := false
	issue, attempted, sendErr := retry.RetrySlowIncident(ctx, f, func(ctx context.Context, current *SlowIncidentFiling) error {
		e := a.ValidateSlowIncidentFiling(ctx, current)
		if e != nil {
			validationFailed = true
		}
		return e
	}, func(ctx context.Context) error {
		e := a.Service.changeIncident(ctx, incidentID, func(row map[string]any) error {
			record := fleet.Object(row["slowFiling"])
			if record == nil || record["id"] != id || record["result"] != "unknown" || int(fleet.Number(record["retrySequence"])) != sequence {
				return errors.New("再送予約を確認できません")
			}
			record["retryCount"] = int(fleet.Number(record["retryCount"])) + 1
			return nil
		})
		marked = e == nil
		return e
	})
	var validationError *SlowIncidentValidationFailure
	validationFailed = validationFailed || errors.As(sendErr, &validationError)
	var notSent *SlowIncidentNotSent
	if errors.As(sendErr, &notSent) && !validationFailed {
		// Only an explicit pre-POST failure may restore the retry permission.
		saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		saveErr := a.Service.changeIncident(saveCtx, incidentID, func(row map[string]any) error {
			record := fleet.Object(row["slowFiling"])
			if record == nil || record["id"] != id {
				return errors.New("起票予約を確認できません")
			}
			if record["result"] == "unknown" && int(fleet.Number(record["retrySequence"])) == sequence {
				record["result"], record["reported"], record["message"] = "failed", true, previousMessage
			}
			return nil
		})
		return issue, errors.Join(sendErr, saveErr)
	}
	return a.saveSlowFilingResult(ctx, f, issue, sendErr, true, validationFailed, marked && !attempted)
}
