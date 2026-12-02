package operations

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"time"

	"issue-desk-intake/server/internal/fleet"
	"issue-desk-intake/server/internal/jobs"
)

func (r *JobRecovery) observedRecoveryKeys(ctx context.Context) (map[string]bool, error) {
	observed := map[string]bool{}
	if !r.SkipObserved {
		return observed, nil
	}
	tracked, err := r.Service.StoppedWorkRecords(ctx)
	if err != nil {
		return nil, err
	}
	for _, item := range tracked {
		observed[stoppedWorkKey(item.Project, item.Number)] = true
	}
	return observed, nil
}

// RecheckStoppedWork processes only observed, due work. The reservation is
// durable before any external request; an interrupted attempt is not resent.
func (a *RecoveryActions) RecheckStoppedWork(ctx context.Context) error {
	_, err := a.RecheckStoppedWorkCount(ctx)
	return err
}

func (a *RecoveryActions) RecheckStoppedWorkCount(ctx context.Context) (int, error) {
	r := a.Recovery
	if r == nil || r.Service == nil || r.Service.PostgreSQL == nil || a.ReadTarget == nil {
		return 0, errors.New("停止対象の再確認先がありません")
	}
	records, err := r.Service.StoppedWorkRecords(ctx)
	if err != nil {
		return 0, err
	}
	configured, waits, abandoned, err := r.recoveryContext(ctx)
	if err != nil {
		return 0, err
	}
	var problems []error
	limit := r.Limit
	if limit <= 0 {
		limit = 3
	}
	attempts := 0
	for _, record := range records {
		if record.Deadline.After(r.Service.now()) || !configured[record.Project] || record.Status == "stopped" || record.Status == "queued" {
			continue
		}
		var reserved bool
		if err := r.Service.PostgreSQL.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM settings WHERE key=$1)`, stoppedReservationKey(record)).Scan(&reserved); err != nil {
			return attempts, errors.Join(append(problems, err)...)
		}
		if reserved {
			continue
		}
		itemCtx, cancel := context.WithTimeout(ctx, r.ReservationTTL()/2)
		err := a.recheckStoppedItem(itemCtx, record, waits, abandoned)
		cancel()
		if err != nil {
			problems = append(problems, err)
		}
		if err := r.Service.PostgreSQL.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM settings WHERE key=$1)`, stoppedReservationKey(record)).Scan(&reserved); err != nil {
			return attempts, errors.Join(append(problems, err)...)
		}
		if reserved {
			attempts++
		}
		if attempts >= limit {
			break
		}
	}
	return attempts, errors.Join(problems...)
}

func stoppedReservationKey(record StoppedWorkRecord) string {
	hash := sha256.Sum256([]byte(fmt.Sprintf("%s#%d:%v:%s", record.Project, record.Number, record.GenerationValue(), record.Deadline.UTC().Format(time.RFC3339Nano))))
	return fmt.Sprintf("stopped-work-recheck:%x", hash)
}

func (r StoppedWorkRecord) GenerationValue() string {
	if r.Generation == nil {
		return "untracked"
	}
	return fmt.Sprint(*r.Generation)
}

func (a *RecoveryActions) recheckStoppedItem(ctx context.Context, observed StoppedWorkRecord, waits, abandoned map[string]bool) error {
	r := a.Recovery
	var reserved bool
	if err := r.Service.PostgreSQL.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM settings WHERE key=$1)`, stoppedReservationKey(observed)).Scan(&reserved); err != nil {
		return err
	}
	if reserved {
		return nil
	}
	var original string
	err := r.Service.PostgreSQL.QueryRowContext(ctx, `SELECT to_jsonb(j)::text FROM jobs j WHERE repo=$1 AND issue=$2`, observed.Project, observed.Number).Scan(&original)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	detail, err := a.ReadTarget(ctx, observed.Project, observed.Number)
	if err != nil {
		return err
	}
	if detail == nil || detail["project"] != observed.Project || int64(fleet.Number(detail["number"])) != observed.Number || detail["state"] != "open" || detail["stopped"] == true {
		return nil
	}
	repositories, err := r.Service.Repositories()
	if err != nil {
		return err
	}
	configured := map[string]bool{}
	for _, repo := range repositories {
		configured[repo] = true
	}
	if !configured[observed.Project] {
		return nil
	}
	tx, err := r.Service.PostgreSQL.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var raw []byte
	err = tx.QueryRowContext(ctx, `SELECT value FROM settings WHERE key=$1 FOR UPDATE`, stoppedWorkKey(observed.Project, observed.Number)).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var current StoppedWorkRecord
	if err = json.Unmarshal(raw, &current); err != nil {
		return err
	}
	if !reflect.DeepEqual(current, observed) || current.Deadline.After(r.Service.now()) {
		return nil
	}
	j := jobs.Job{Repo: current.Project, Issue: current.Number}
	var view, result []byte
	var latest string
	var leaseExpiry *time.Time
	err = tx.QueryRowContext(ctx, `SELECT id,title,kind,status,hold_reason,generation,lease_host,view,result,head_sha,scope,scope_source,to_jsonb(j)::text,lease_expires_at FROM jobs j WHERE repo=$1 AND issue=$2 FOR UPDATE`, j.Repo, j.Issue).Scan(&j.ID, &j.Title, &j.Kind, &j.Status, &j.HoldReason, &j.Generation, &j.LeaseHost, &view, &result, &j.HeadSHA, &j.Scope, &j.ScopeSource, &latest, &leaseExpiry)
	untracked := errors.Is(err, sql.ErrNoRows)
	if err != nil && !untracked {
		return err
	}
	if untracked {
		if original != "" || current.JobID != nil || current.Generation != nil || current.Status != "untracked" {
			return nil
		}
	} else {
		if original != latest || current.JobID == nil || *current.JobID != j.ID || current.Generation == nil || *current.Generation != j.Generation || current.Status != j.Status || !reflect.DeepEqual(current.HoldReason, j.HoldReason) {
			return nil
		}
		if err = json.Unmarshal(view, &j.View); err != nil {
			return err
		}
		j.Result = jobs.StoredResult(j.ID, result)
		if j.Status == "running" && j.LeaseHost != nil && *j.LeaseHost != "" && leaseExpiry != nil && leaseExpiry.After(r.Service.now()) {
			return nil
		}
		if j.Status == "stopped" || j.HoldReason != nil && *j.HoldReason == "deletions" {
			return nil
		}
		pending, e := jobs.PendingFinalApprovals(&j)
		if e != nil {
			return e
		}
		if len(pending) != 0 {
			return nil
		}
		runLimit := r.RunLimit
		if runLimit <= 0 {
			runLimit = 4
		}
		excluded, e := r.recoveryExcludedTx(ctx, &j, recoveryCause(&j), configured, waits, abandoned, runLimit, tx)
		if e != nil {
			return e
		}
		if excluded {
			return nil
		}
	}
	key := stoppedReservationKey(current)
	res, err := tx.ExecContext(ctx, `INSERT INTO settings(key,value,updated_by) VALUES($1,jsonb_build_object('state','reserved','record',$2::jsonb),'stopped-work-recheck') ON CONFLICT(key) DO NOTHING`, key, string(raw))
	if err != nil {
		return err
	}
	count, err := res.RowsAffected()
	if err != nil || count == 0 {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	// Without a current recovery candidate, retain a concrete handoff in the
	// existing stopped-work record. The compare prevents overwriting observation.
	if untracked || !(j.Status == "failed" || j.Status == "held" && j.HoldReason != nil && (*j.HoldReason == "question" || *j.HoldReason == "review_held")) || recoveryCause(&j) == "" {
		action := "Issue本文の実施内容と依存先を照合し、担当と着手方法を決める"
		if !untracked && j.Status == "running" {
			action = "Workerのlease期限・ホストと実行履歴を照合し、担当と復旧方法を決める"
		}
		return a.stoppedHandoff(ctx, key, current, raw, "受付", action)
	}
	candidate := RecoveryCandidate{Job: j, Cause: recoveryCause(&j)}
	valid, err := r.Recheck(ctx, candidate)
	if err != nil {
		return err
	}
	if !valid {
		return a.stoppedHandoff(ctx, key, current, raw, "受付", "現在のジョブ状態と停止原因を再照合し、再開条件を確認する")
	}
	guarded := *a
	guarded.Judge = func(ctx context.Context, items []any) (map[string]any, error) {
		if a.Judge == nil {
			return nil, errors.New("復旧判断がありません")
		}
		decision, err := a.Judge(ctx, items)
		if err != nil {
			return nil, err
		}
		actions, ok := decision["actions"].([]any)
		if ok && len(actions) == 1 {
			item := fleet.Object(actions[0])
			if item != nil && item["action"] != "notify" && (item["action"] != "retry" || item["resolved"] != true) {
				item["action"] = "notify"
				item["requiresUser"] = false
			}
		}
		return decision, nil
	}
	guarded.recheck = func(ctx context.Context, c RecoveryCandidate) (bool, error) {
		valid, err := r.Recheck(ctx, c)
		if err != nil || !valid {
			return valid, err
		}
		var raw []byte
		var current jobs.Job
		err = r.Service.PostgreSQL.QueryRowContext(ctx, `SELECT view,head_sha,scope,scope_source,status,hold_reason FROM jobs WHERE id=$1 AND generation=$2`, c.Job.ID, c.Job.Generation).Scan(&raw, &current.HeadSHA, &current.Scope, &current.ScopeSource, &current.Status, &current.HoldReason)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if err = json.Unmarshal(raw, &current.View); err != nil {
			return false, err
		}
		pending, err := jobs.PendingFinalApprovals(&current)
		return len(pending) == 0 && err == nil, err
	}
	outcome, err := guarded.Act(ctx, candidate)
	if err != nil {
		return err
	}
	if outcome == Skipped || outcome == NeedsUser || outcome == Abandoned || outcome == SendRejected {
		return a.stoppedHandoff(ctx, key, current, raw, "受付", "前回の失敗・レビュー・実装回数と復旧判断を照合し、再試行できない原因と不足する承認を確認する")
	}
	_, err = r.Service.PostgreSQL.ExecContext(ctx, `UPDATE settings SET value=jsonb_set(value,'{state}','"sent"'::jsonb),updated_at=now() WHERE key=$1`, key)
	return err
}

func (a *RecoveryActions) stoppedHandoff(ctx context.Context, key string, record StoppedWorkRecord, raw []byte, actor, action string) error {
	tx, err := a.Recovery.Service.PostgreSQL.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `UPDATE settings SET value=value || jsonb_build_object('actor',$2::text,'action',$3::text),updated_at=now() WHERE key=$1 AND value=$4::jsonb`, stoppedWorkKey(record.Project, record.Number), actor, action, string(raw))
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE settings SET value=value || jsonb_build_object('state','handoff','actor',$2::text,'action',$3::text),updated_at=now() WHERE key=$1`, key, actor, action)
	if err != nil {
		return err
	}
	return tx.Commit()
}
