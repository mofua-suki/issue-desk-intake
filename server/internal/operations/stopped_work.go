package operations

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"issue-desk-intake/server/internal/fleet"
	"issue-desk-intake/server/internal/jobs"
)

// StoppedWork observes without sending or authorizing actions.
type StoppedWork struct {
	Service      *Service
	Issues       func(context.Context, string, string) ([]map[string]any, error)
	Job          func(context.Context, string, int64) (*jobs.Job, error)
	Coordination func(string, map[string]any) bool
}

type StoppedWorkRecord struct {
	Project        string    `json:"project"`
	Number         int64     `json:"number"`
	Status         string    `json:"status"`
	Generation     *int64    `json:"generation,omitempty"`
	JobID          *int64    `json:"jobId,omitempty"`
	HoldReason     *string   `json:"holdReason,omitempty"`
	IssueUpdatedAt string    `json:"issueUpdatedAt"`
	IssueState     string    `json:"issueState"`
	Labels         any       `json:"labels,omitempty"`
	Actor          string    `json:"actor"`
	Action         string    `json:"action"`
	Deadline       time.Time `json:"deadline"`
}

func stoppedWorkKey(repo string, number int64) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s#%d", repo, number)))
	return "stopped-work:" + hex.EncodeToString(sum[:])
}

// Observe retains records for unread repositories and never performs a retry.
func (o *StoppedWork) Observe(ctx context.Context) error {
	if o.Service == nil || o.Service.PostgreSQL == nil || o.Service.Repositories == nil || o.Issues == nil || o.Job == nil || o.Coordination == nil {
		return errors.New("停止対象の読取・保存先がありません")
	}
	repos, err := o.Service.Repositories()
	if err != nil {
		return err
	}
	var problems []error
	for _, repo := range repos {
		issues, err := o.Issues(ctx, repo, "open")
		if err != nil {
			problems = append(problems, err)
			continue
		}
		for _, issue := range issues {
			if ctx.Err() != nil {
				return errors.Join(append(problems, ctx.Err())...)
			}
			if issue["pull_request"] != nil || o.Coordination(repo, issue) || fleet.Text(issue["state"]) != "open" {
				continue
			}
			n := int64(fleet.Number(issue["number"]))
			if n <= 0 {
				problems = append(problems, errors.New("Issue番号が不正です"))
				continue
			}
			job, err := o.Job(ctx, repo, n)
			if err != nil {
				problems = append(problems, err)
				continue
			}
			status := "untracked"
			action := "Issueの起票内容を確認し、担当と着手方法を決める"
			var generation *int64
			var jobID *int64
			var holdReason *string
			if job != nil {
				status = job.Status
				action = "ジョブの停止・保留理由を確認し、再開条件を特定する"
				if status == "running" || status == "queued" {
					action = "ジョブの状態と次の処理を確認する"
				}
				generation = &job.Generation
				jobID = &job.ID
				holdReason = job.HoldReason
				if status != "stopped" && status != "failed" && status != "held" && status != "running" && status != "queued" {
					_, err = o.Service.PostgreSQL.ExecContext(ctx, `UPDATE settings SET value=(value - 'holdReason') || jsonb_build_object('status',$2::text,'generation',$3::bigint,'jobId',$4::bigint),updated_at=now() WHERE key=$1`, stoppedWorkKey(repo, n), status, job.Generation, job.ID)
					if err != nil {
						problems = append(problems, err)
					}
					continue
				}
			}
			record := StoppedWorkRecord{Project: repo, Number: n, Status: status, Generation: generation, JobID: jobID, HoldReason: holdReason, IssueUpdatedAt: fleet.Text(issue["updated_at"]), IssueState: "open", Labels: issue["labels"], Actor: "受付", Action: action, Deadline: o.Service.now().UTC().Add(15 * time.Minute)}
			value, err := json.Marshal(record)
			if err != nil {
				problems = append(problems, err)
				continue
			}
			_, err = o.Service.PostgreSQL.ExecContext(ctx, `INSERT INTO settings(key,value,updated_by) VALUES($1,$2::jsonb,'stopped-work') ON CONFLICT(key) DO UPDATE SET value=EXCLUDED.value || jsonb_build_object('deadline',settings.value->'deadline','actor',settings.value->'actor','action',settings.value->'action'),updated_at=now()`, stoppedWorkKey(repo, n), string(value))
			if err != nil {
				problems = append(problems, err)
			}
		}
	}
	return errors.Join(problems...)
}

// StoppedWorkRecords is the read-only projection for subsequent consumers.
func (s *Service) StoppedWorkRecords(ctx context.Context) ([]StoppedWorkRecord, error) {
	if s.PostgreSQL == nil {
		return nil, errors.New("停止対象の保存先がありません")
	}
	rows, err := s.PostgreSQL.QueryContext(ctx, `SELECT value FROM settings WHERE key LIKE 'stopped-work:%' ORDER BY key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []StoppedWorkRecord{}
	for rows.Next() {
		var raw []byte
		var r StoppedWorkRecord
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &r); err != nil {
			return nil, err
		}
		if strings.TrimSpace(r.Project) == "" || r.Number <= 0 || strings.TrimSpace(r.Actor) == "" || strings.TrimSpace(r.Action) == "" || r.Deadline.IsZero() {
			return nil, errors.New("停止対象の記録が不正です")
		}
		result = append(result, r)
	}
	return result, rows.Err()
}
