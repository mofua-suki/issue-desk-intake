package operations

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"issue-desk-intake/server/internal/fleet"
	"issue-desk-intake/server/internal/gitea"
	"issue-desk-intake/server/internal/jobs"
	"issue-desk-intake/server/internal/statistics"
)

func TestStoppedWorkObservationPersistsCurrentTargets(t *testing.T) {
	ctx := context.Background()
	db := postgres(t)
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	s := &Service{PostgreSQL: db, Now: func() time.Time { return now }, Repositories: func() ([]string, error) { return []string{"one/repo", "two/repo"}, nil }}
	store, err := jobs.New(db, jobs.Options{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`INSERT INTO jobs(repo,issue,status,generation) VALUES ('one/repo',1,'stopped',2),('one/repo',2,'failed',3),('one/repo',6,'running',4)`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO jobs(repo,issue,status,generation,lease_host,lease_expires_at) VALUES ('one/repo',7,'running',5,'worker','2026-12-01T00:10:00Z')`); err != nil {
		t.Fatal(err)
	}
	var missing atomic.Bool
	var writes atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writes.Add(1)
			http.Error(w, "unexpected write", 500)
			return
		}
		if r.URL.Query().Get("state") != "open" {
			http.Error(w, "bad state", 400)
			return
		}
		if strings.Contains(r.URL.Path, "/two/repo/") {
			if missing.Load() {
				http.Error(w, "unread", http.StatusForbidden)
				return
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{{"number": 3, "state": "open", "updated_at": "2026-12-01T00:00:00Z", "user": map[string]any{"login": "other"}}})
			return
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{{"number": 1, "state": "open", "user": map[string]any{"login": "intake"}}, {"number": 2, "state": "open", "user": map[string]any{"login": "other"}}, {"number": 4, "state": "open", "pull_request": map[string]any{}}, {"number": 5, "state": "open", "coordination": true}, {"number": 6, "state": "open", "user": map[string]any{"login": "other"}}, {"number": 7, "state": "open", "user": map[string]any{"login": "other"}}})
	}))
	defer server.Close()
	token := filepath.Join(t.TempDir(), "fixture")
	if err := os.WriteFile(token, []byte("synthetic-test-token"), 0600); err != nil {
		t.Fatal(err)
	}
	client, err := gitea.New(server.URL, token, nil)
	if err != nil {
		t.Fatal(err)
	}
	observer := StoppedWork{Service: s, Job: store.ByIssue, Coordination: func(_ string, row map[string]any) bool { return row["coordination"] == true }, Issues: client.Issues}
	if err := observer.Observe(ctx); err != nil {
		t.Fatal(err)
	}
	first, err := s.StoppedWorkRecords(ctx)
	if err != nil || len(first) != 5 {
		t.Fatalf("first=%+v err=%v", first, err)
	}
	deadlines := map[string]time.Time{}
	for _, r := range first {
		if r.Actor == "" || r.Action == "" || !r.Deadline.Equal(now.Add(15*time.Minute)) || r.IssueState != "open" {
			t.Fatalf("record=%+v", r)
		}
		if r.Number == 3 && (r.Status != "untracked" || r.Generation != nil || r.IssueUpdatedAt == "") {
			t.Fatalf("untracked=%+v", r)
		}
		if r.Number != 3 && r.Generation == nil {
			t.Fatalf("missing generation: %+v", r)
		}
		deadlines[stoppedWorkKey(r.Project, r.Number)] = r.Deadline
	}
	if len(deadlines) != 5 {
		t.Fatalf("duplicate targets: %+v", first)
	}
	if _, err := db.Exec(`UPDATE settings SET value=jsonb_set(jsonb_set(value,'{actor}','"Worker"'::jsonb),'{action}','"原因を確認する"'::jsonb) WHERE key=$1`, stoppedWorkKey("one/repo", 1)); err != nil {
		t.Fatal(err)
	}
	now = now.Add(5 * time.Minute)
	if err := observer.Observe(ctx); err != nil {
		t.Fatal(err)
	}
	missing.Store(true)
	if err := observer.Observe(ctx); err == nil {
		t.Fatal("unread repository should report an error")
	}
	reloaded, err := (&Service{PostgreSQL: db}).StoppedWorkRecords(ctx)
	if err != nil || len(reloaded) != 5 {
		t.Fatalf("reloaded=%+v err=%v", reloaded, err)
	}
	for _, r := range reloaded {
		if !r.Deadline.Equal(deadlines[stoppedWorkKey(r.Project, r.Number)]) {
			t.Fatalf("deadline changed: %+v", r)
		}
		if r.Project == "one/repo" && r.Number == 1 && (r.Actor != "Worker" || r.Action != "原因を確認する") {
			t.Fatalf("assignment changed: %+v", r)
		}
	}
	// The list consumes the persisted values through the production attention reader.
	listService := fixture(t)
	listService.PostgreSQL = db
	listService.Statistics = &statistics.Service{DB: db, Now: s.Now}
	listService.InitHeavyReworkCache()
	listService.Repositories = s.Repositories
	items, err := listService.AttentionForList(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	found := map[int64]map[string]any{}
	for _, item := range items {
		r := fleet.ObjectOrEmpty(item)
		if r["kind"] == "stopped_work_record" {
			found[int64(fleet.Number(r["number"]))] = r
		}
	}
	if len(found) != 5 || found[1]["nextActor"] != "Worker" || found[1]["nextAction"] != "原因を確認する" || found[1]["recheckAt"] != "2026-12-01T00:15:00Z" || found[3]["status"] != "untracked" || found[6]["status"] != "running" || found[7]["status"] != "running" {
		t.Fatalf("list records=%v", found)
	}
	var commands int
	if err := db.QueryRow(`SELECT count(*) FROM job_commands WHERE kind='retry'`).Scan(&commands); err != nil || commands != 0 {
		t.Fatalf("retry commands=%d err=%v", commands, err)
	}
	if writes.Load() != 0 {
		t.Fatalf("Gitea write requests=%d", writes.Load())
	}
}

func TestStoppedWorkObservationResumptionAndJobReadFailure(t *testing.T) {
	ctx := context.Background()
	db := postgres(t)
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	s := &Service{PostgreSQL: db, Now: func() time.Time { return now }, Repositories: func() ([]string, error) { return []string{"one/repo"}, nil }}
	store, err := jobs.New(db, jobs.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO jobs(repo,issue,status,generation) VALUES ('one/repo',1,'stopped',2),('one/repo',2,'stopped',3)`); err != nil {
		t.Fatal(err)
	}
	failRead := false
	observer := StoppedWork{Service: s, Issues: func(context.Context, string, string) ([]map[string]any, error) {
		return []map[string]any{{"number": 1, "state": "open"}, {"number": 2, "state": "open"}}, nil
	}, Coordination: func(string, map[string]any) bool { return false }, Job: func(ctx context.Context, repo string, number int64) (*jobs.Job, error) {
		if failRead && number == 2 {
			return nil, errors.New("job read failed")
		}
		return store.ByIssue(ctx, repo, number)
	}}
	if err := observer.Observe(ctx); err != nil {
		t.Fatal(err)
	}
	before, err := s.StoppedWorkRecords(ctx)
	if err != nil || len(before) != 2 {
		t.Fatalf("before=%+v err=%v", before, err)
	}
	if _, err := db.Exec(`UPDATE jobs SET status='running' WHERE repo='one/repo'`); err != nil {
		t.Fatal(err)
	}
	failRead = true
	now = now.Add(time.Hour)
	if err := observer.Observe(ctx); err == nil {
		t.Fatal("job read failure was not reported")
	}
	after, err := (&Service{PostgreSQL: db}).StoppedWorkRecords(ctx)
	if err != nil || len(after) != 2 {
		t.Fatalf("after=%+v err=%v", after, err)
	}
	byNumber := map[int64]StoppedWorkRecord{}
	for _, r := range before {
		byNumber[r.Number] = r
	}
	for _, r := range after {
		old := byNumber[r.Number]
		if !r.Deadline.Equal(old.Deadline) {
			t.Fatalf("deadline changed: before=%+v after=%+v", old, r)
		}
		if r.Number == 1 && r.Status != "running" {
			t.Fatalf("resumed record=%+v", r)
		}
		if r.Number == 2 {
			oldJSON, _ := json.Marshal(old)
			newJSON, _ := json.Marshal(r)
			if string(oldJSON) != string(newJSON) {
				t.Fatalf("unread record changed: before=%s after=%s", oldJSON, newJSON)
			}
		}
	}
}
