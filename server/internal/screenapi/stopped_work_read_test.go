package screenapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"issue-desk-intake/server/internal/fleet"
	"issue-desk-intake/server/internal/issueapi"
	"issue-desk-intake/server/internal/jobs"
	"issue-desk-intake/server/internal/numbers"
	"issue-desk-intake/server/internal/operations"
	"issue-desk-intake/server/internal/pgtest"
	"issue-desk-intake/server/internal/statistics"
	"issue-desk-intake/server/internal/store"
)

// Both listing and the recovery sender use this same isolated remote endpoint.
type readOnlyIssueEndpoint struct {
	issueapi.API
	url    string
	client *http.Client
}

func (a *readOnlyIssueEndpoint) Issues(ctx context.Context, _, _ string) ([]map[string]any, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var result []map[string]any
	err = json.NewDecoder(resp.Body).Decode(&result)
	return result, err
}

func (a *readOnlyIssueEndpoint) Issue(ctx context.Context, repo string, n int64) (map[string]any, error) {
	items, err := a.Issues(ctx, repo, "all")
	if err != nil {
		return nil, err
	}
	return items[0], nil
}

func (a *readOnlyIssueEndpoint) Comments(context.Context, string, int64) ([]map[string]any, error) {
	return []map[string]any{}, nil
}

func (a *readOnlyIssueEndpoint) Comment(ctx context.Context, _ string, _ int64, _ string) (map[string]any, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return nil, fmt.Errorf("unexpected recovery send: %s", resp.Status)
}

func testWorkViewReadOnly(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	env := pgtest.NewIsolated(t)
	schema := env.Schema + "_jobs"
	if _, err := env.DB.ExecContext(ctx, `CREATE SCHEMA `+schema); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(env.DSN)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	pg, err := store.OpenPostgres(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pg.Close(); _, _ = env.DB.ExecContext(context.Background(), `DROP SCHEMA `+schema+` CASCADE`) })
	if _, err = store.Migrate(ctx, pg); err != nil {
		t.Fatal(err)
	}
	queue, err := jobs.New(pg, jobs.Options{AppDB: f.db.DB()})
	if err != nil {
		t.Fatal(err)
	}
	ledger, err := numbers.OpenLedger(ctx, f.db.DB(), filepath.Join(t.TempDir(), "numbers.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = pg.ExecContext(ctx, `INSERT INTO jobs(repo,issue,title,status,generation,result) VALUES('owner/repo',11,'停止した依頼','failed',0,'{"error":"failure"}')`); err != nil {
		t.Fatal(err)
	}
	var sends atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			sends.Add(1)
			http.Error(w, "unexpected send", http.StatusConflict)
			return
		}
		_ = json.NewEncoder(w).Encode([]Object{{"id": 11, "number": 11, "title": "停止した依頼", "body": "本文", "state": "open", "created_at": "2026-11-01T00:00:00Z", "updated_at": "2026-11-01T00:00:00Z", "user": Object{"login": "intake"}}})
	}))
	defer endpoint.Close()
	remote := &readOnlyIssueEndpoint{url: endpoint.URL, client: endpoint.Client()}
	issue, err := issueapi.Register(http.NewServeMux(), issueapi.Options{AppDB: f.db.DB(), Postgres: pg, Auth: f.s.o.Auth, Gitea: remote, Numbers: ledger, Jobs: queue, UsageLimit: 100, RunLimit: 4, Project: func(string) error { return nil }, Own: func(Object) bool { return true }, Repositories: func() []string { return []string{"owner/repo"} }, Config: map[string]any{"repositories": []any{map[string]any{"name": "owner/repo"}}, "assignments": map[string]any{}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(issue.Close)
	repos := func() ([]string, error) { return []string{"owner/repo"}, nil }
	stats := &statistics.Service{DB: pg, AppDB: f.db.DB(), Assignments: &fleet.Assignments{Output: map[string]any{}}, RuntimeDir: t.TempDir(), Now: func() time.Time { return f.now }}
	stats.InitUsageReviewCache()
	ops := &operations.Service{DB: f.db.DB(), PostgreSQL: pg, Repositories: repos, Statistics: stats, Assignments: stats.Assignments, RuntimeDir: t.TempDir(), Now: func() time.Time { return f.now }}
	ops.InitHeavyReworkCache()
	ops.InitUrgentIssueCache()
	ops.InitSystemTreeCache()
	observer := &operations.StoppedWork{Service: ops, Issues: remote.Issues, Job: queue.ByIssue, Coordination: func(string, map[string]any) bool { return false }}
	if err = observer.Observe(ctx); err != nil {
		t.Fatal(err)
	}
	// The deadline is already due, so a read which accidentally runs recovery is observable.
	if _, err = pg.ExecContext(ctx, `UPDATE settings SET value=jsonb_set(value,'{deadline}',to_jsonb('2026-10-31T00:00:00Z'::text)) WHERE key LIKE 'stopped-work:%'`); err != nil {
		t.Fatal(err)
	}
	f.s.o.Lists["issue"] = func(ctx context.Context, _ string) ([]Object, error) {
		rows, _, err := issue.ListPartial(ctx)
		return rows, err
	}
	f.s.o.Lists["draft"] = func(context.Context, string) ([]Object, error) { return nil, nil }
	f.s.o.Aux["attentionAlerts"] = func(ctx context.Context) (any, error) { return ops.AttentionForList(ctx, nil) }
	snapshot := func(db *sql.DB, query string) string {
		t.Helper()
		var value string
		if err := db.QueryRowContext(ctx, query).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	stateQuery := `SELECT jsonb_build_object('jobs',(SELECT coalesce(jsonb_agg(to_jsonb(j) ORDER BY id),'[]'::jsonb) FROM jobs j),'settings',(SELECT coalesce(jsonb_agg(to_jsonb(s) ORDER BY key),'[]'::jsonb) FROM settings s),'commands',(SELECT coalesce(jsonb_agg(to_jsonb(c) ORDER BY seq),'[]'::jsonb) FROM job_commands c),'events',(SELECT coalesce(jsonb_agg(to_jsonb(e) ORDER BY seq),'[]'::jsonb) FROM job_events e))::text`
	before := snapshot(pg, stateQuery)
	actionQuery := `SELECT coalesce(jsonb_agg(to_jsonb(a) ORDER BY id),'[]'::jsonb)::text FROM actions a`
	beforeActions := snapshot(f.db.DB(), actionQuery)
	code, first := f.call("GET", "/api/list?view=work", "screen", nil)
	if code != 200 || fleet.ObjectOrEmpty(first)["partial"] == true || len(fleet.Items(fleet.ObjectOrEmpty(fleet.ObjectOrEmpty(first)["groups"])["stopped"])) != 1 {
		t.Fatalf("一覧: %d %v", code, first)
	}
	row := fleet.ObjectOrEmpty(fleet.Items(fleet.ObjectOrEmpty(fleet.ObjectOrEmpty(first)["groups"])["stopped"])[0])
	work := fleet.ObjectOrEmpty(row["work"])
	if work["nextActor"] != "受付" || work["recheckAt"] != "2026-10-31T00:00:00Z" {
		t.Fatalf("保存した期限が投影されません: %v", row)
	}
	code, second := f.call("GET", "/api/list?view=work", "screen", nil)
	if code != 200 || !reflect.DeepEqual(first, second) {
		t.Fatalf("反復取得: %d %v", code, second)
	}
	if after, afterActions := snapshot(pg, stateQuery), snapshot(f.db.DB(), actionQuery); before != after || beforeActions != afterActions || sends.Load() != 0 {
		t.Fatalf("一覧の副作用: before=%s after=%s actionsBefore=%s actionsAfter=%s sends=%d", before, after, beforeActions, afterActions, sends.Load())
	}
	// Exercise the actual sender as a positive control: retry records a job
	// transition in PostgreSQL instead of posting an Issue comment.
	_, err = issue.SendRecoveryAction(ctx, "owner/repo", 11, "11111111-1111-4111-8111-111111111112", "retry", "原因を修正したので再試行")
	if err != nil {
		t.Fatalf("復旧送信先の検証: %v", err)
	}
	if after := snapshot(pg, stateQuery); before == after {
		t.Fatal("復旧送信先の状態変化を観測できません")
	}
	if after := snapshot(f.db.DB(), actionQuery); beforeActions == after {
		t.Fatal("復旧操作の受付記録を観測できません")
	}
}
