package filing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"issue-desk-intake/server/internal/fleet"
	"issue-desk-intake/server/internal/gitea"
	"issue-desk-intake/server/internal/operations"
)

type slowRetryAPI struct {
	*memoryAPI
	muRetry  sync.Mutex
	failures int
	attempts int
	lookups  int
	bodies   []string
	started  chan struct{}
	release  chan struct{}
	after    func() error
}

func (a *slowRetryAPI) Issues(ctx context.Context, repo, state string) ([]map[string]any, error) {
	a.muRetry.Lock()
	a.lookups++
	a.muRetry.Unlock()
	return a.memoryAPI.Issues(ctx, repo, state)
}

func (a *slowRetryAPI) CreateIssue(ctx context.Context, repo string, payload any) (map[string]any, error) {
	a.muRetry.Lock()
	a.attempts++
	a.bodies = append(a.bodies, fleet.Text(row(payload)["body"]))
	fail := a.failures > 0
	if fail {
		a.failures--
	}
	started, release, after := a.started, a.release, a.after
	a.muRetry.Unlock()
	if started != nil {
		close(started)
		<-release
	}
	if fail {
		return nil, &gitea.Error{Status: 403}
	}
	issue, err := a.memoryAPI.CreateIssue(ctx, repo, payload)
	if err == nil && after != nil {
		err = after()
	}
	return issue, err
}

func slowRetryFixture(t *testing.T) (*Service, *slowRetryAPI, *operations.Service, *operations.IncidentActions, *operations.SlowIncidentFiling) {
	t.Helper()
	sender, api, ops, actions, _ := slowIntegration(t)
	retryAPI := &slowRetryAPI{memoryAPI: api, failures: 1}
	sender.options.API = retryAPI
	f := slowJudge(t, actions, false)
	if _, err := actions.FileJudgedSlowIncident(context.Background(), f, sender); err == nil {
		t.Fatal("最初のPOSTが失敗しませんでした")
	}
	return sender, retryAPI, ops, actions, f
}

func TestSlowIncidentRetrySuccessAndLimit(t *testing.T) {
	t.Run("success with same submission", func(t *testing.T) {
		sender, api, ops, actions, f := slowRetryFixture(t)
		issue, err := actions.RetrySlowIncidentFiling(context.Background(), f.IncidentID, sender)
		record := fleet.Object(slowRecord(t, ops)["slowFiling"])
		id := operations.SlowIncidentSubmissionID(f.IncidentID, f.Cause)
		if err != nil || issue == nil || api.attempts != 2 || len(api.issues) != 1 || record["result"] != "success" || record["id"] != id || DraftID(api.bodies[0]) != id || DraftID(api.bodies[1]) != id {
			t.Fatalf("issue=%v err=%v attempts=%d issues=%v record=%v bodies=%v", issue, err, api.attempts, api.issues, record, api.bodies)
		}
	})
	t.Run("three definite failures stop", func(t *testing.T) {
		sender, api, ops, actions, f := slowRetryFixture(t)
		api.failures = 2
		for i := 0; i < 2; i++ {
			if _, err := actions.RetrySlowIncidentFiling(context.Background(), f.IncidentID, sender); err == nil {
				t.Fatal("確定失敗が返りません")
			}
		}
		if _, err := actions.RetrySlowIncidentFiling(context.Background(), f.IncidentID, sender); err != nil {
			t.Fatal(err)
		}
		record := fleet.Object(slowRecord(t, ops)["slowFiling"])
		if api.attempts != 3 || api.posts != 0 || record["result"] != "failed" || fleet.Number(record["failureCount"]) != 3 || fleet.Number(record["retryCount"]) != 2 || !strings.Contains(fleet.Text(record["message"]), "403") {
			t.Fatalf("attempts=%d posts=%d record=%v", api.attempts, api.posts, record)
		}
	})
}

func TestSlowIncidentRetryLookupAndUnsafeStates(t *testing.T) {
	t.Run("existing issue", func(t *testing.T) {
		sender, api, ops, actions, f := slowRetryFixture(t)
		api.issues = append(api.issues, map[string]any{"number": int64(99), "body": api.bodies[0], "user": map[string]any{"id": 10}})
		issue, err := actions.RetrySlowIncidentFiling(context.Background(), f.IncidentID, sender)
		record := fleet.Object(slowRecord(t, ops)["slowFiling"])
		if err != nil || fleet.Number(issue["number"]) != 99 || api.attempts != 1 || record["result"] != "success" || fleet.Number(record["retryCount"]) != 0 {
			t.Fatalf("issue=%v err=%v attempts=%d record=%v", issue, err, api.attempts, record)
		}
	})
	for _, mode := range []string{"lookup error", "duplicate", "intent mismatch", "stopped", "legacy"} {
		t.Run(mode, func(t *testing.T) {
			sender, api, ops, actions, f := slowRetryFixture(t)
			ctx := context.Background()
			switch mode {
			case "lookup error":
				api.historyErr = errors.New("history unavailable")
			case "duplicate":
				api.issues = []map[string]any{{"number": 1, "body": api.bodies[0], "user": map[string]any{"id": 10}}, {"number": 2, "body": api.bodies[0], "user": map[string]any{"id": 10}}}
			case "intent mismatch":
				if _, err := sender.options.Records.DB.ExecContext(ctx, `UPDATE slow_incident_filings SET json=replace(json,'owner/app','owner/other')`); err != nil {
					t.Fatal(err)
				}
			case "stopped":
				actions.ReadTarget = func(context.Context, string, int64) (map[string]any, error) {
					return map[string]any{"project": "owner/app", "number": 42, "stopped": true}, nil
				}
			case "legacy":
				if _, err := ops.PostgreSQL.ExecContext(ctx, `UPDATE settings SET value=jsonb_set(value,'{0,slowFiling}',(value->0->'slowFiling')-'failureKind') WHERE key='incident-deadline'`); err != nil {
					t.Fatal(err)
				}
			}
			_, err := actions.RetrySlowIncidentFiling(ctx, f.IncidentID, sender)
			if mode != "legacy" && err == nil {
				t.Fatal("拒否されませんでした")
			}
			if api.attempts != 1 || api.posts != 0 {
				t.Fatalf("再送 attempts=%d posts=%d", api.attempts, api.posts)
			}
			record := fleet.Object(slowRecord(t, ops)["slowFiling"])
			if record["result"] != "failed" {
				t.Fatalf("record=%v", record)
			}
			if mode == "stopped" && record["failureKind"] != "validation" {
				t.Fatalf("record=%v", record)
			}
			if mode == "stopped" || mode == "legacy" {
				lookups := api.lookups
				_, _ = actions.RetrySlowIncidentFiling(ctx, f.IncidentID, sender)
				if api.lookups != lookups || api.attempts != 1 {
					t.Fatalf("対象外の再照合 lookups=%d attempts=%d", api.lookups, api.attempts)
				}
			}
		})
	}
	t.Run("lookup rejection is not a post failure", func(t *testing.T) {
		sender, api, ops, actions, _ := slowIntegration(t)
		api.historyErr = &gitea.Error{Status: 403}
		f := slowJudge(t, actions, false)
		if _, err := actions.FileJudgedSlowIncident(context.Background(), f, sender); err == nil {
			t.Fatal("照会失敗が返りません")
		}
		record := fleet.Object(slowRecord(t, ops)["slowFiling"])
		if api.posts != 0 || record["result"] != "unknown" || record["failureKind"] == "post" {
			t.Fatalf("posts=%d record=%v", api.posts, record)
		}
	})
	t.Run("unknown is lookup only", func(t *testing.T) {
		sender, api, ops, actions, _ := slowIntegration(t)
		api.uncertain, api.lose = true, true
		observed := &slowRetryAPI{memoryAPI: api}
		sender.options.API = observed
		f := slowJudge(t, actions, false)
		_, _ = actions.FileJudgedSlowIncident(context.Background(), f, sender)
		lookups := observed.lookups
		_, _ = actions.RecoverSlowIncidentFiling(context.Background(), f.IncidentID, sender)
		if api.posts != 1 || observed.lookups != lookups+1 || fleet.Object(slowRecord(t, ops)["slowFiling"])["result"] != "unknown" {
			t.Fatalf("posts=%d lookups=%d record=%v", api.posts, observed.lookups, slowRecord(t, ops))
		}
	})
}

func TestSlowIncidentRetryConcurrentAndResultRecovery(t *testing.T) {
	ctx := context.Background()
	sender, api, ops, actions, f := slowRetryFixture(t)
	api.started, api.release = make(chan struct{}), make(chan struct{})
	restarted, err := New(ctx, sender.options)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := actions.RetrySlowIncidentFiling(ctx, f.IncidentID, sender); done <- err }()
	<-api.started
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _, _ = actions.RetrySlowIncidentFiling(ctx, f.IncidentID, restarted) }()
	}
	wg.Wait()
	close(api.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if api.attempts != 2 || api.posts != 1 || fleet.Object(slowRecord(t, ops)["slowFiling"])["result"] != "success" {
		t.Fatalf("attempts=%d posts=%d record=%v", api.attempts, api.posts, slowRecord(t, ops))
	}
}

func TestSlowIncidentRetryResultSaveFailure(t *testing.T) {
	ctx := context.Background()
	sender, api, ops, actions, f := slowRetryFixture(t)
	api.after = func() error {
		_, err := ops.PostgreSQL.ExecContext(ctx, `ALTER TABLE settings ADD CONSTRAINT reject_retry_success CHECK (value::text NOT LIKE '%"result": "success"%')`)
		return err
	}
	if _, err := actions.RetrySlowIncidentFiling(ctx, f.IncidentID, sender); err == nil {
		t.Fatal("結果保存失敗が返りません")
	}
	interrupted := fleet.Object(slowRecord(t, ops)["slowFiling"])
	if interrupted["result"] != "unknown" || fleet.Number(interrupted["retryCount"]) != 1 {
		t.Fatalf("再送回数が保持されていません: %v", interrupted)
	}
	if _, err := ops.PostgreSQL.ExecContext(ctx, "ALTER TABLE settings DROP CONSTRAINT reject_retry_success"); err != nil {
		t.Fatal(err)
	}
	restarted, err := New(ctx, sender.options)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = actions.RecoverSlowIncidentFiling(ctx, f.IncidentID, restarted); err != nil {
		t.Fatal(err)
	}
	record := fleet.Object(slowRecord(t, ops)["slowFiling"])
	if api.attempts != 2 || api.posts != 1 || record["result"] != "success" || fleet.Number(record["retryCount"]) != 1 {
		t.Fatal(fmt.Sprint(api.attempts, api.posts, record))
	}
}

type interruptedRetrySender struct{ *Service }

func (s interruptedRetrySender) RetrySlowIncident(context.Context, *operations.SlowIncidentFiling, func(context.Context, *operations.SlowIncidentFiling) error, func(context.Context) error) (map[string]any, bool, error) {
	return nil, false, errors.New("再送予約後に中断")
}

func TestSlowIncidentRetryInterrupted(t *testing.T) {
	for _, mode := range []string{"before sender", "unknown post", "failure record unavailable"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			sender, api, ops, actions, f := slowRetryFixture(t)
			var retrySender operations.SlowIncidentSender = sender
			switch mode {
			case "before sender":
				retrySender = interruptedRetrySender{sender}
			case "unknown post":
				api.uncertain, api.lose = true, true
			case "failure record unavailable":
				api.failures = 1
				if _, err := sender.options.Records.DB.ExecContext(ctx, `ALTER TABLE slow_incident_filings ADD CONSTRAINT reject_failed_retry CHECK (json NOT LIKE '%"postState":"failed"%') NOT VALID`); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := actions.RetrySlowIncidentFiling(ctx, f.IncidentID, retrySender); err == nil {
				t.Fatal("中断または保存失敗が返りません")
			}
			if mode == "failure record unavailable" {
				if _, err := sender.options.Records.DB.ExecContext(ctx, "ALTER TABLE slow_incident_filings DROP CONSTRAINT reject_failed_retry"); err != nil {
					t.Fatal(err)
				}
			}
			attempts := api.attempts
			_, _ = actions.RetrySlowIncidentFiling(ctx, f.IncidentID, sender)
			_, _ = actions.RecoverSlowIncidentFiling(ctx, f.IncidentID, sender)
			if api.attempts != attempts || fleet.Object(slowRecord(t, ops)["slowFiling"])["result"] != "unknown" {
				t.Fatalf("attempts=%d before=%d record=%v", api.attempts, attempts, slowRecord(t, ops))
			}
		})
	}
}

func TestSlowIncidentRetryReadsFreshHistory(t *testing.T) {
	ctx := context.Background()
	sender, api, ops, actions, f := slowRetryFixture(t)
	var fullReads, posts atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			posts.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		issues := []map[string]any{}
		if r.URL.Query().Get("since") == "" {
			if fullReads.Add(1) > 1 {
				issues = append(issues, map[string]any{"number": 99, "body": api.bodies[0], "user": map[string]any{"id": 10}})
			}
		}
		_ = json.NewEncoder(w).Encode(issues)
	}))
	defer server.Close()
	tokenPath := filepath.Join(t.TempDir(), "fake-token")
	if err := os.WriteFile(tokenPath, []byte("synthetic"), 0600); err != nil {
		t.Fatal(err)
	}
	client, err := gitea.New(server.URL, tokenPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = client.Issues(ctx, f.Project, "all"); err != nil {
		t.Fatal(err)
	}
	sender.options.API = client
	issue, err := actions.RetrySlowIncidentFiling(ctx, f.IncidentID, sender)
	record := fleet.Object(slowRecord(t, ops)["slowFiling"])
	if err != nil || fleet.Number(issue["number"]) != 99 || posts.Load() != 0 || fullReads.Load() != 2 || record["result"] != "success" {
		t.Fatalf("issue=%v err=%v posts=%d fullReads=%d record=%v", issue, err, posts.Load(), fullReads.Load(), record)
	}
}

func TestSlowIncidentRetryRejectsIncompleteHistory(t *testing.T) {
	for _, response := range []string{"null", `[{"number":1,"user":{"id":10}}]`, `[{"number":1,"body":"text"}]`} {
		t.Run(response, func(t *testing.T) { testSlowIncidentRetryIncompleteHistory(t, response) })
	}
}

func testSlowIncidentRetryIncompleteHistory(t *testing.T, response string) {
	t.Helper()
	ctx := context.Background()
	sender, api, ops, actions, f := slowRetryFixture(t)
	var posts atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			posts.Add(1)
		}
		_, _ = w.Write([]byte(response))
	}))
	defer server.Close()
	tokenPath := filepath.Join(t.TempDir(), "fake-token")
	if err := os.WriteFile(tokenPath, []byte("synthetic"), 0600); err != nil {
		t.Fatal(err)
	}
	client, err := gitea.New(server.URL, tokenPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	sender.options.API = client
	if _, err = actions.RetrySlowIncidentFiling(ctx, f.IncidentID, sender); err == nil {
		t.Fatal("不完全な履歴が受理されました")
	}
	record := fleet.Object(slowRecord(t, ops)["slowFiling"])
	if posts.Load() != 0 || api.attempts != 1 || record["result"] != "failed" {
		t.Fatalf("posts=%d attempts=%d record=%v", posts.Load(), api.attempts, record)
	}
}
