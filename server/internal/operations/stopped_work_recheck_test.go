package operations

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"issue-desk-intake/server/internal/contract"
	"issue-desk-intake/server/internal/fleet"
	"issue-desk-intake/server/internal/jobs"
	"issue-desk-intake/server/internal/statistics"
)

func TestStoppedWorkChangedAfterUnknownSend(t *testing.T) {
	r, c, a := recoveryActFixture(t)
	ctx := context.Background()
	now := time.Now().UTC()
	r.Service.Now = func() time.Time { return now }
	rec := putStoppedRecord(t, r, c, now.Add(-time.Minute))
	var sends atomic.Int32
	a.Send = func(context.Context, string, int64, string, string, string) error {
		sends.Add(1)
		return errors.New("送信結果不明")
	}
	a.ReadTarget = func(_ context.Context, repo string, n int64) (map[string]any, error) {
		return map[string]any{"project": repo, "number": n, "title": "title", "body": "body", "status": "failed", "state": "open", "comments": []any{}}, nil
	}
	_ = a.RecheckStoppedWork(ctx)
	if sends.Load() != 1 {
		t.Fatalf("初回送信: %d", sends.Load())
	}
	recoveryExec(t, r, `UPDATE jobs SET status='held',hold_reason='question' WHERE id=$1`, c.Job.ID)
	store, err := jobs.New(r.Service.PostgreSQL, jobs.Options{})
	if err != nil {
		t.Fatal(err)
	}
	observer := StoppedWork{Service: r.Service, Job: store.ByIssue, Coordination: func(string, map[string]any) bool { return false }, Issues: func(context.Context, string, string) ([]map[string]any, error) {
		return []map[string]any{{"number": rec.Number, "state": "open"}}, nil
	}}
	if err := observer.Observe(ctx); err != nil {
		t.Fatal(err)
	}
	if err := a.RecheckStoppedWork(ctx); err != nil {
		t.Fatal(err)
	}
	list := fixture(t)
	list.PostgreSQL = r.Service.PostgreSQL
	list.Statistics = &statistics.Service{DB: r.Service.PostgreSQL, Now: r.Service.Now}
	list.InitHeavyReworkCache()
	list.Repositories = r.Service.Repositories
	items, err := list.AttentionForList(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, item := range items {
		v := fleet.ObjectOrEmpty(item)
		if v["kind"] == "stopped_work_handoff" && v["project"] == rec.Project && int64(fleet.Number(v["number"])) == rec.Number {
			count++
			if v["nextActor"] != "受付" || !strings.Contains(fleet.Text(v["nextAction"]), "質問") {
				t.Fatalf("引継ぎ内容: %v", v)
			}
		}
	}
	var state string
	err = r.Service.PostgreSQL.QueryRowContext(ctx, `SELECT value->>'state' FROM settings WHERE key=$1`, stoppedReservationKey(rec)).Scan(&state)
	if err != nil || state != "reserved" || count != 1 || sends.Load() != 1 {
		t.Fatalf("予約=%q 引継ぎ=%d 送信=%d err=%v 一覧=%v", state, count, sends.Load(), err, items)
	}
}

func TestStoppedWorkChangedAfterRejectedSend(t *testing.T) {
	r, c, a := recoveryActFixture(t)
	ctx := context.Background()
	now := time.Now().UTC()
	r.Service.Now = func() time.Time { return now }
	rec := putStoppedRecord(t, r, c, now.Add(-time.Minute))
	var sends atomic.Int32
	a.Send = func(context.Context, string, int64, string, string, string) error {
		sends.Add(1)
		return contract.NewProblem(409, "rejected", "")
	}
	if err := a.RecheckStoppedWork(ctx); err != nil {
		t.Fatal(err)
	}
	if state := recoveryStored(t, r, c).State; state != "send_rejected" || sends.Load() != 1 {
		t.Fatalf("送信拒否: state=%s sends=%d", state, sends.Load())
	}
	recoveryExec(t, r, `UPDATE jobs SET status='held',hold_reason='question',result='{"questions":["first failure"]}'::jsonb WHERE id=$1`, c.Job.ID)
	store, err := jobs.New(r.Service.PostgreSQL, jobs.Options{})
	if err != nil {
		t.Fatal(err)
	}
	observer := StoppedWork{Service: r.Service, Job: store.ByIssue, Coordination: func(string, map[string]any) bool { return false }, Issues: func(context.Context, string, string) ([]map[string]any, error) {
		return []map[string]any{{"number": rec.Number, "state": "open"}}, nil
	}}
	if err := observer.Observe(ctx); err != nil {
		t.Fatal(err)
	}
	if err := a.RecheckStoppedWork(ctx); err != nil {
		t.Fatal(err)
	}
	list := fixture(t)
	list.PostgreSQL = r.Service.PostgreSQL
	list.Statistics = &statistics.Service{DB: r.Service.PostgreSQL, Now: r.Service.Now}
	list.InitHeavyReworkCache()
	list.Repositories = r.Service.Repositories
	items, err := list.AttentionForList(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	count, rejected := 0, 0
	for _, item := range items {
		v := fleet.ObjectOrEmpty(item)
		if v["project"] != rec.Project || int64(fleet.Number(v["number"])) != rec.Number {
			continue
		}
		if v["kind"] == "job_recovery" && v["recoveryState"] == "send_rejected" {
			rejected++
		}
		if v["kind"] == "stopped_work_handoff" {
			count++
			action := fleet.Text(v["nextAction"])
			if v["nextActor"] != "受付" || !strings.Contains(action, "質問") || !strings.Contains(action, "回答待ち") {
				t.Fatalf("引継ぎ内容: %v", v)
			}
		}
	}
	var state string
	err = r.Service.PostgreSQL.QueryRowContext(ctx, `SELECT value->>'state' FROM settings WHERE key=$1`, stoppedReservationKey(rec)).Scan(&state)
	if err != nil || state != "handoff" || count != 1 || rejected != 1 || sends.Load() != 1 || recoveryStored(t, r, c).State != "send_rejected" {
		t.Fatalf("予約=%q 引継ぎ=%d 拒否=%d 送信=%d err=%v 一覧=%v", state, count, rejected, sends.Load(), err, items)
	}
}

func putStoppedRecord(t *testing.T, r *JobRecovery, c RecoveryCandidate, deadline time.Time) StoppedWorkRecord {
	t.Helper()
	rec := StoppedWorkRecord{Project: c.Job.Repo, Number: c.Job.Issue, Status: c.Job.Status, JobID: &c.Job.ID, Generation: &c.Job.Generation, HoldReason: c.Job.HoldReason, Actor: "受付", Action: "原因を確認", Deadline: deadline}
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	recoveryExec(t, r, `INSERT INTO settings(key,value,updated_by) VALUES($1,$2::jsonb,'test')`, stoppedWorkKey(rec.Project, rec.Number), string(raw))
	return rec
}

func TestStoppedWorkRecheckOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name                                                         string
		fail, change, changeJob, notify, invalid, unresolved, repair bool
		want                                                         int32
	}{
		{name: "retry", want: 1}, {name: "unknown", fail: true, want: 1}, {name: "changed", change: true, want: 0}, {name: "changed cause", changeJob: true, want: 0}, {name: "handoff", notify: true, want: 0}, {name: "invalid judgment", invalid: true, want: 0}, {name: "unresolved", unresolved: true, want: 0}, {name: "repair requires handoff", repair: true, want: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, c, a := recoveryActFixture(t)
			if tc.name == "retry" {
				r.Service.PostgreSQL.SetMaxOpenConns(1)
			}
			ctx := context.Background()
			now := time.Now().UTC()
			r.Service.Now = func() time.Time { return now }
			rec := putStoppedRecord(t, r, c, now.Add(time.Minute))
			r.SkipObserved = true
			var sends atomic.Int32
			var changed atomic.Bool
			a.Send = func(context.Context, string, int64, string, string, string) error {
				sends.Add(1)
				if tc.fail {
					return errors.New("unknown")
				}
				return nil
			}
			a.ReadTarget = func(context.Context, string, int64) (map[string]any, error) {
				body := "body"
				if changed.Load() {
					body = "changed"
				}
				return map[string]any{"project": "owner/repo", "number": 1, "title": "title", "body": body, "status": "failed", "state": "open", "comments": []any{}}, nil
			}
			if tc.change {
				a.Judge = func(_ context.Context, items []any) (map[string]any, error) {
					changed.Store(true)
					return recoveryDecision(items, "retry"), nil
				}
			}
			if tc.changeJob {
				a.Judge = func(ctx context.Context, items []any) (map[string]any, error) {
					_, err := r.Service.PostgreSQL.ExecContext(ctx, `UPDATE jobs SET result='{"error":"new cause"}'::jsonb WHERE id=$1`, c.Job.ID)
					return recoveryDecision(items, "retry"), err
				}
			}
			if tc.notify {
				a.Judge = func(_ context.Context, items []any) (map[string]any, error) {
					v := recoveryDecision(items, "notify")
					v["actions"].([]any)[0].(map[string]any)["requiresUser"] = true
					return v, nil
				}
			}
			if tc.invalid {
				a.Judge = func(context.Context, []any) (map[string]any, error) {
					return map[string]any{"actions": []any{"invalid"}}, nil
				}
			}
			if tc.unresolved || tc.repair {
				a.Judge = func(_ context.Context, items []any) (map[string]any, error) {
					result := recoveryDecision(items, "retry")
					action := result["actions"].([]any)[0].(map[string]any)
					if tc.unresolved {
						action["resolved"] = false
					}
					if tc.repair {
						action["action"] = "repair"
					}
					return result, nil
				}
			}
			if err := a.RecheckStoppedWork(ctx); err != nil || sends.Load() != 0 {
				t.Fatalf("期限前: %d %v", sends.Load(), err)
			}
			candidates, err := r.Candidates(ctx)
			if err != nil || len(candidates) != 0 {
				t.Fatalf("既存周期: %v %v", candidates, err)
			}
			now = rec.Deadline
			var wg sync.WaitGroup
			errs := make(chan error, 2)
			for i := 0; i < 2; i++ {
				wg.Add(1)
				go func() { defer wg.Done(); errs <- a.RecheckStoppedWork(ctx) }()
			}
			wg.Wait()
			close(errs)
			for err := range errs {
				if err != nil && !tc.fail {
					t.Fatal(err)
				}
			}
			reloadedRecovery := *r
			reloadedActions := *a
			reloadedActions.Recovery = &reloadedRecovery
			if err := reloadedActions.RecheckStoppedWork(ctx); err != nil {
				t.Fatal(err)
			}
			if sends.Load() != tc.want {
				t.Fatalf("送信数: %d want %d", sends.Load(), tc.want)
			}
			if tc.change || tc.changeJob || tc.fail {
				// 観測が同じ世代の現在のIssue更新時刻を保存した後も、
				// 見送った予約の引継ぎを利用者が確認できる。
				recoveryExec(t, r, `UPDATE settings SET value=jsonb_set(value,'{issueUpdatedAt}','"later"'::jsonb) WHERE key=$1`, stoppedWorkKey(rec.Project, rec.Number))
				list := fixture(t)
				list.PostgreSQL = r.Service.PostgreSQL
				list.Statistics = &statistics.Service{DB: r.Service.PostgreSQL, Now: r.Service.Now}
				list.InitHeavyReworkCache()
				list.Repositories = r.Service.Repositories
				items, err := list.AttentionForList(ctx, nil)
				if err != nil {
					t.Fatal(err)
				}
				count := 0
				for _, item := range items {
					v := fleet.ObjectOrEmpty(item)
					if (v["kind"] == "job_recovery" || v["kind"] == "stopped_work_handoff") && v["project"] == rec.Project && int64(fleet.Number(v["number"])) == rec.Number && (v["handoff"] == true || v["requiresUser"] == true || v["recoveryState"] == "send_unknown") {
						count++
					}
				}
				if count != 1 {
					t.Fatalf("状態変化後の引継ぎ: %d %v", count, items)
				}
				if err := a.RecheckStoppedWork(ctx); err != nil || sends.Load() != tc.want {
					t.Fatalf("再観測後の送信: %d %v", sends.Load(), err)
				}
			}
			if tc.notify || tc.invalid || tc.unresolved || tc.repair {
				rows, err := r.Service.StoppedWorkRecords(ctx)
				if err != nil || len(rows) != 1 || rows[0].Actor != "受付" || rows[0].Action == rec.Action {
					t.Fatalf("引継ぎ: %v %v", rows, err)
				}
			}
			if tc.notify || tc.fail || tc.invalid || tc.unresolved || tc.repair {
				list := fixture(t)
				list.PostgreSQL = r.Service.PostgreSQL
				list.Statistics = &statistics.Service{DB: r.Service.PostgreSQL, Now: r.Service.Now}
				list.InitHeavyReworkCache()
				list.Repositories = r.Service.Repositories
				items, err := list.AttentionForList(ctx, nil)
				if err != nil {
					t.Fatal(err)
				}
				count := 0
				for _, item := range items {
					v := fleet.ObjectOrEmpty(item)
					if (v["kind"] == "job_recovery" || v["kind"] == "stopped_work_handoff") && v["project"] == rec.Project && int64(fleet.Number(v["number"])) == rec.Number {
						count++
					}
				}
				if count != 1 {
					t.Fatalf("一覧の通知数: %d %v", count, items)
				}
			}
			var n int
			if err := r.Service.PostgreSQL.QueryRowContext(ctx, `SELECT count(*) FROM settings WHERE key=$1`, stoppedReservationKey(rec)).Scan(&n); err != nil || n != 1 {
				t.Fatalf("予約 %d %v", n, err)
			}
		})
	}
	t.Run("job changes during lookup", func(t *testing.T) {
		r, c, a := recoveryActFixture(t)
		ctx := context.Background()
		now := time.Now().UTC()
		r.Service.Now = func() time.Time { return now }
		rec := putStoppedRecord(t, r, c, now.Add(-time.Minute))
		var sends atomic.Int32
		a.Send = func(context.Context, string, int64, string, string, string) error { sends.Add(1); return nil }
		a.ReadTarget = func(context.Context, string, int64) (map[string]any, error) {
			recoveryExec(t, r, `UPDATE jobs SET status='stopped' WHERE id=$1`, c.Job.ID)
			return map[string]any{"project": rec.Project, "number": rec.Number, "state": "open"}, nil
		}
		if err := a.RecheckStoppedWork(ctx); err != nil {
			t.Fatal(err)
		}
		var reservations int
		if err := r.Service.PostgreSQL.QueryRowContext(ctx, `SELECT count(*) FROM settings WHERE key=$1`, stoppedReservationKey(rec)).Scan(&reservations); err != nil || reservations != 0 || sends.Load() != 0 {
			t.Fatalf("古い状態で操作: reservations=%d sends=%d err=%v", reservations, sends.Load(), err)
		}
	})
	t.Run("untracked handoff", func(t *testing.T) {
		r, _, a := recoveryActFixture(t)
		ctx := context.Background()
		now := time.Now().UTC()
		r.Service.Now = func() time.Time { return now }
		rec := StoppedWorkRecord{Project: "owner/repo", Number: 2, Status: "untracked", Actor: "受付", Action: "未確認", Deadline: now.Add(-time.Minute)}
		raw, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		recoveryExec(t, r, `INSERT INTO settings(key,value,updated_by) VALUES($1,$2::jsonb,'test')`, stoppedWorkKey(rec.Project, rec.Number), string(raw))
		a.ReadTarget = func(context.Context, string, int64) (map[string]any, error) {
			return map[string]any{"project": rec.Project, "number": rec.Number, "state": "open"}, nil
		}
		var sends atomic.Int32
		a.Send = func(context.Context, string, int64, string, string, string) error { sends.Add(1); return nil }
		if err := a.RecheckStoppedWork(ctx); err != nil {
			t.Fatal(err)
		}
		rows, err := r.Service.StoppedWorkRecords(ctx)
		if err != nil || len(rows) != 1 || rows[0].Actor != "受付" || rows[0].Action == rec.Action || sends.Load() != 0 {
			t.Fatalf("引継ぎ: %v sends=%d err=%v", rows, sends.Load(), err)
		}
	})
	t.Run("expired lease handoff", func(t *testing.T) {
		r, c, a := recoveryActFixture(t)
		ctx := context.Background()
		now := time.Now().UTC()
		r.Service.Now = func() time.Time { return now }
		recoveryExec(t, r, `UPDATE jobs SET status='running',lease_host='worker',lease_expires_at=$2 WHERE id=$1`, c.Job.ID, now.Add(-time.Minute))
		c.Job.Status = "running"
		rec := putStoppedRecord(t, r, c, now.Add(-time.Minute))
		var sends atomic.Int32
		a.Send = func(context.Context, string, int64, string, string, string) error { sends.Add(1); return nil }
		if err := a.RecheckStoppedWork(ctx); err != nil {
			t.Fatal(err)
		}
		rows, err := r.Service.StoppedWorkRecords(ctx)
		if err != nil || len(rows) != 1 || rows[0].Action == rec.Action || sends.Load() != 0 {
			t.Fatalf("期限切れlease: %v sends=%d err=%v", rows, sends.Load(), err)
		}
	})
	t.Run("cycle limit and continuation", func(t *testing.T) {
		r, _, a := recoveryActFixture(t)
		ctx := context.Background()
		now := time.Now().UTC()
		r.Service.Now = func() time.Time { return now }
		r.Limit = 3
		for n := int64(2); n <= 5; n++ {
			rec := StoppedWorkRecord{Project: "owner/repo", Number: n, Status: "untracked", Actor: "受付", Action: "未確認", Deadline: now.Add(-time.Minute)}
			raw, err := json.Marshal(rec)
			if err != nil {
				t.Fatal(err)
			}
			recoveryExec(t, r, `INSERT INTO settings(key,value,updated_by) VALUES($1,$2::jsonb,'test')`, stoppedWorkKey(rec.Project, rec.Number), string(raw))
		}
		a.ReadTarget = func(_ context.Context, repo string, n int64) (map[string]any, error) {
			return map[string]any{"project": repo, "number": n, "state": "open"}, nil
		}
		first, err := a.RecheckStoppedWorkCount(ctx)
		if err != nil || first != 3 {
			t.Fatalf("初回: %d %v", first, err)
		}
		second, err := a.RecheckStoppedWorkCount(ctx)
		if err != nil || second != 1 {
			t.Fatalf("次回: %d %v", second, err)
		}
	})
	t.Run("read failures do not starve later work", func(t *testing.T) {
		r, _, a := recoveryActFixture(t)
		ctx := context.Background()
		now := time.Now().UTC()
		r.Service.Now = func() time.Time { return now }
		r.Limit = 3
		for n := int64(2); n <= 5; n++ {
			rec := StoppedWorkRecord{Project: "owner/repo", Number: n, Status: "untracked", Actor: "受付", Action: "未確認", Deadline: now.Add(-time.Minute)}
			raw, err := json.Marshal(rec)
			if err != nil {
				t.Fatal(err)
			}
			recoveryExec(t, r, `INSERT INTO settings(key,value,updated_by) VALUES($1,$2::jsonb,'test')`, stoppedWorkKey(rec.Project, rec.Number), string(raw))
		}
		a.ReadTarget = func(_ context.Context, repo string, n int64) (map[string]any, error) {
			if n < 5 {
				return nil, errors.New("read failed")
			}
			return map[string]any{"project": repo, "number": n, "state": "open"}, nil
		}
		for cycle := 0; cycle < 2; cycle++ {
			count, err := a.RecheckStoppedWorkCount(ctx)
			if err == nil || (cycle == 0 && count != 1) || (cycle == 1 && count != 0) {
				t.Fatalf("cycle %d: count=%d err=%v", cycle, count, err)
			}
		}
		var state string
		if err := r.Service.PostgreSQL.QueryRowContext(ctx, `SELECT value->>'state' FROM settings WHERE key=$1`, stoppedReservationKey(StoppedWorkRecord{Project: "owner/repo", Number: 5, Deadline: now.Add(-time.Minute)})).Scan(&state); err != nil || state != "handoff" {
			t.Fatalf("後続の引継ぎ: %q %v", state, err)
		}
	})
	t.Run("running observation hides stale handoff", func(t *testing.T) {
		r, c, a := recoveryActFixture(t)
		ctx := context.Background()
		now := time.Now().UTC()
		r.Service.Now = func() time.Time { return now }
		rec := putStoppedRecord(t, r, c, now.Add(-time.Minute))
		a.ReadTarget = func(_ context.Context, repo string, n int64) (map[string]any, error) {
			return map[string]any{"project": repo, "number": n, "state": "open"}, nil
		}
		a.Judge = func(_ context.Context, items []any) (map[string]any, error) {
			return recoveryDecision(items, "notify"), nil
		}
		if err := a.RecheckStoppedWork(ctx); err != nil {
			t.Fatal(err)
		}
		recoveryExec(t, r, `UPDATE jobs SET status='running' WHERE id=$1`, c.Job.ID)
		store, err := jobs.New(r.Service.PostgreSQL, jobs.Options{})
		if err != nil {
			t.Fatal(err)
		}
		observer := StoppedWork{Service: r.Service, Job: store.ByIssue, Coordination: func(string, map[string]any) bool { return false }, Issues: func(context.Context, string, string) ([]map[string]any, error) {
			return []map[string]any{{"number": rec.Number, "state": "open"}}, nil
		}}
		if err := observer.Observe(ctx); err != nil {
			t.Fatal(err)
		}
		list := fixture(t)
		list.PostgreSQL = r.Service.PostgreSQL
		list.Statistics = &statistics.Service{DB: r.Service.PostgreSQL, Now: r.Service.Now}
		list.InitHeavyReworkCache()
		list.Repositories = r.Service.Repositories
		items, err := list.AttentionForList(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range items {
			v := fleet.ObjectOrEmpty(item)
			if v["kind"] == "stopped_work_handoff" && v["number"] == rec.Number {
				t.Fatalf("古い引継ぎ: %v", v)
			}
		}
		var exists bool
		if err := r.Service.PostgreSQL.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM settings WHERE key=$1)`, stoppedReservationKey(rec)).Scan(&exists); err != nil || !exists {
			t.Fatalf("予約: %v %v", exists, err)
		}
	})
}

func TestStoppedWorkPreservesStopAndApprovals(t *testing.T) {
	for _, tc := range []struct{ name, status, hold, view string }{
		{"stop", "stopped", "", `{}`}, {"running", "running", "", `{}`}, {"queued", "queued", "", `{}`}, {"stop request", "failed", "", `{"stopRequested":true}`}, {"permission", "failed", "", `{"permissionHold":{"head":"abc"}}`}, {"deletion", "held", "deletions", `{"deletionApproval":{"head":"abc"}}`}, {"sha approval", "failed", "", `{"finalApprovalHold":{"head":"abc"}}`}, {"pending sha", "failed", "", `{"completionPlan":{"version":1,"basis":"根拠","steps":[{"phase":"implementation","owner":"担当","prerequisite":"前提","evidence":"確認"},{"phase":"verification","owner":"担当","prerequisite":"前提","evidence":"確認"},{"phase":"merge","owner":"担当","prerequisite":"前提","evidence":"確認"},{"phase":"deployment","owner":"担当","prerequisite":"前提","evidence":"確認"}],"approvals":[{"category":"irreversible","id":"deploy","phase":"after_diff","target":"配置","operation":"配置","condition":"差分確認"}]}}`}, {"run limit", "failed", "", `{"workerExecution":{"implementationRuns":4}}`}, {"usage limit", "failed", "", `{}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, c, a := recoveryActFixture(t)
			ctx := context.Background()
			now := time.Now().UTC()
			r.Service.Now = func() time.Time { return now }
			var hold any
			if tc.hold != "" {
				hold = tc.hold
				c.Job.HoldReason = &tc.hold
			}
			recoveryExec(t, r, `UPDATE jobs SET status=$1,view=$2::jsonb,hold_reason=$4 WHERE id=$3`, tc.status, tc.view, c.Job.ID, hold)
			if tc.name == "running" {
				recoveryExec(t, r, `UPDATE jobs SET lease_host='worker',lease_expires_at=$2 WHERE id=$1`, c.Job.ID, now.Add(time.Hour))
			}
			if tc.name == "usage limit" {
				recoveryExec(t, r, `INSERT INTO usage_rows(key,at,host,repo,issue,json,sender) VALUES('over',now(),'nas','owner/repo',1,$1,'test')`, `{"repo":"owner/repo","issue":1,"provider":"codex","inputTokens":101,"cacheReadTokens":0,"outputTokens":0,"step":"実装"}`)
			}
			c.Job.Status = tc.status
			rec := putStoppedRecord(t, r, c, now.Add(-time.Minute))
			var sends atomic.Int32
			a.Send = func(context.Context, string, int64, string, string, string) error { sends.Add(1); return nil }
			if err := a.RecheckStoppedWork(ctx); err != nil {
				t.Fatal(err)
			}
			if sends.Load() != 0 {
				t.Fatal("unexpected send", sends.Load())
			}
			var status, view string
			if err := r.Service.PostgreSQL.QueryRowContext(ctx, `SELECT status,view::text FROM jobs WHERE id=$1`, c.Job.ID).Scan(&status, &view); err != nil {
				t.Fatal(err)
			}
			var before, after any
			_ = json.Unmarshal([]byte(tc.view), &before)
			_ = json.Unmarshal([]byte(view), &after)
			if status != tc.status || fmt.Sprint(before) != fmt.Sprint(after) {
				t.Fatalf("状態が変化: %s %s", status, view)
			}
			rows, err := r.Service.StoppedWorkRecords(ctx)
			if err != nil || len(rows) != 1 || rows[0].Action != rec.Action {
				t.Fatalf("記録が変化: %v %v", rows, err)
			}
		})
	}
}
