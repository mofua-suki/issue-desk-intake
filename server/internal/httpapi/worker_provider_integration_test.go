package httpapi

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"issue-desk-intake/server/internal/auth"
	"issue-desk-intake/server/internal/issueapi"
	"issue-desk-intake/server/internal/jobs"
	"issue-desk-intake/server/internal/numbers"
	"strings"
	"time"
)

type providerIssueAPI struct{}

func (providerIssueAPI) Do(context.Context, string, string, any, any) error      { return nil }
func (providerIssueAPI) Pages(context.Context, string) ([]map[string]any, error) { return nil, nil }
func (providerIssueAPI) Issue(_ context.Context, _ string, number int64) (map[string]any, error) {
	return map[string]any{"id": float64(100), "number": float64(number), "title": "test", "body": "test", "user": map[string]any{"login": "intake"}, "state": "open", "created_at": "2026-11-01T00:00:00Z", "updated_at": "2026-11-01T00:00:00Z"}, nil
}
func (a providerIssueAPI) Issues(ctx context.Context, repo, state string) ([]map[string]any, error) {
	issue, err := a.Issue(ctx, repo, 1)
	return []map[string]any{issue}, err
}
func (providerIssueAPI) Comments(context.Context, string, int64) ([]map[string]any, error) {
	return []map[string]any{}, nil
}
func (providerIssueAPI) Comment(context.Context, string, int64, string) (map[string]any, error) {
	return nil, nil
}
func (providerIssueAPI) SetIssueState(context.Context, string, int64, string) error { return nil }

func testProviderIssueDetail(t *testing.T) {
	var opts WorkerRouteOptions
	handler, db, token := workerFixtureOptions(t, false, func(o *WorkerRouteOptions) { opts = *o })
	ctx := context.Background()
	queue, err := jobs.New(db, jobs.Options{AppDB: opts.AppDB})
	if err != nil {
		t.Fatal(err)
	}
	ledger, err := numbers.OpenLedger(ctx, opts.AppDB, filepath.Join(t.TempDir(), "numbers.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = ledger.Assign(ctx, []numbers.List{{Project: "owner/repo", Issues: []numbers.Candidate{{Number: 1, CreatedAt: "2026-11-01T00:00:00Z"}}}}, []string{"owner/repo"}, true)
	if err != nil {
		t.Fatal(err)
	}
	service, err := issueapi.Register(handler.(*http.ServeMux), issueapi.Options{AppDB: opts.AppDB, Postgres: db, Auth: opts.Auth, Gitea: providerIssueAPI{}, Numbers: ledger, Jobs: queue,
		Config: map[string]any{"workerId": "nas", "repositories": []any{map[string]any{"name": "owner/repo"}}, "assignments": map[string]any{}}, Project: func(string) error { return nil }, Own: func(map[string]any) bool { return true }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(service.Close)
	status, value := workerRequest(t, handler, token, "PUT", "/api/v1/hosts/nas", `{"ready":true,"capacity":2,"capabilities":{"providers":[]}}`)
	if status != 200 {
		t.Fatal(status, value)
	}
	_, err = db.Exec(`INSERT INTO jobs(repo,issue,title,provider,scope,view) VALUES('owner/repo',1,'test','codex',ARRAY['server/a.go'],'{"reviewHolds":0,"reviewHoldsLowerBound":0,"reviewHoldsUnknown":false,"executionWait":"reporter"}')`)
	if err != nil {
		t.Fatal(err)
	}
	status, value = workerRequest(t, handler, token, "POST", "/api/v1/jobs/next", `{"capacity":2}`)
	if status != 204 {
		t.Fatal(status, value)
	}
	for _, suffix := range []string{"", "&view=summary"} {
		status, value = workerRequest(t, handler, token, "GET", "/api/issue?project=owner%2Frepo&number=1"+suffix, "")
		skip, _ := value["dispatchSkip"].(map[string]any)
		if status != 200 || skip["reason"] != "provider" || value["executionWait"] != "reporter" {
			t.Fatalf("detail %s: %d %v", suffix, status, value)
		}
	}
	// Repeated polls retain a single recent skip event.
	status, value = workerRequest(t, handler, token, "POST", "/api/v1/jobs/next", `{"capacity":2}`)
	if status != 204 {
		t.Fatal(status, value)
	}
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM job_events WHERE kind='dispatch_skip' AND data->>'reason'='provider'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("dedup count=%d: %v", count, err)
	}
}

func testProviderGates(t *testing.T) {
	t.Run("deployed assignments", func(t *testing.T) {
		token := "idk_" + strings.Repeat("c", 43)
		h, db, _ := workerFixtureOptions(t, false, func(o *WorkerRouteOptions) {
			if _, err := o.AppDB.ExecContext(context.Background(), "INSERT INTO api_tokens(id,name,hash,issued_at) VALUES(?,?,?,?)", "deployed-gt12", "gt12", auth.Hash(token), time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
				t.Fatal(err)
			}
			o.FleetPath = "../../../fleet.json"
			o.AssignmentsPath = "../../../assignments.json"
		})
		status, body := workerRequest(t, h, token, "PUT", "/api/v1/hosts/gt12", `{"ready":true,"capacity":4,"capabilities":{"repositories":["mofua-suki/issue-desk-intake"],"providers":["codex"]}}`)
		if status != 200 {
			t.Fatal(status, body)
		}
		if _, err := db.Exec(`INSERT INTO jobs(repo,issue,title,provider,scope,view) VALUES('mofua-suki/issue-desk-intake',1,'test','codex',ARRAY['server/a.go'],'{}')`); err != nil {
			t.Fatal(err)
		}
		status, body = workerRequest(t, h, token, "POST", "/api/v1/jobs/next", `{"host":"gt12","capacity":4}`)
		if status != 200 || body["job"] == nil {
			t.Fatal(status, body)
		}
	})
	t.Run("test-only role", func(t *testing.T) {
		h, db, token := workerFixtureOptions(t, false, func(o *WorkerRouteOptions) {
			fleet := `{"version":1,"defaults":{},"hosts":{"nas":{"environment":{"platform":"darwin"},"repositories":[{"name":"owner/repo","testCommand":["sh","test.sh"]}]}}}`
			assignments := `{"pollSeconds":300,"hosts":{"nas":{"role":"test-only","maxImplementations":1,"repositories":{},"testRepositories":["owner/repo"]}},"repositories":{}}`
			if err := os.WriteFile(o.FleetPath, []byte(fleet), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(o.AssignmentsPath, []byte(assignments), 0600); err != nil {
				t.Fatal(err)
			}
		})
		if _, err := db.Exec(`INSERT INTO jobs(repo,issue,provider) VALUES('owner/repo',1,'codex')`); err != nil {
			t.Fatal(err)
		}
		status, body := workerRequest(t, h, token, "POST", "/api/v1/jobs/next", `{"capacity":1}`)
		if status != 403 {
			t.Fatal(status, body)
		}
	})
	t.Run("live lease", func(t *testing.T) {
		h, db, token := workerFixture(t)
		status, body := workerRequest(t, h, token, "PUT", "/api/v1/hosts/nas", `{"ready":true,"capacity":2,"capabilities":{"providers":["codex"]}}`)
		if status != 200 {
			t.Fatal(status, body)
		}
		if _, err := db.Exec(`INSERT INTO jobs(repo,issue,provider,status,lease_host,lease_epoch,lease_expires_at) VALUES('owner/repo',1,'codex','running','other',3,now()+interval '1 hour')`); err != nil {
			t.Fatal(err)
		}
		status, body = workerRequest(t, h, token, "POST", "/api/v1/jobs/next", `{"capacity":2}`)
		if status != 204 {
			t.Fatal(status, body)
		}
		var host string
		var epoch int
		if err := db.QueryRow(`SELECT lease_host,lease_epoch FROM jobs WHERE issue=1`).Scan(&host, &epoch); err != nil || host != "other" || epoch != 3 {
			t.Fatal(host, epoch, err)
		}
	})
	t.Run("no slot reason preserved", func(t *testing.T) {
		h, db, token := workerFixture(t)
		status, body := workerRequest(t, h, token, "PUT", "/api/v1/hosts/nas", `{"ready":true,"capacity":1,"capabilities":{"providers":["claude"]}}`)
		if status != 200 {
			t.Fatal(status, body)
		}
		if _, err := db.Exec(`INSERT INTO jobs(repo,issue,provider,status,lease_host,lease_epoch,lease_expires_at) VALUES('owner/repo',1,'codex','queued',NULL,0,NULL),('owner/repo',2,'claude','running','nas',1,now()+interval '1 hour')`); err != nil {
			t.Fatal(err)
		}
		status, body = workerRequest(t, h, token, "POST", "/api/v1/jobs/next", `{"capacity":1}`)
		if status != 204 {
			t.Fatal(status, body)
		}
		var reason string
		if err := db.QueryRow(`SELECT data->>'reason' FROM job_events WHERE kind='dispatch_skip' AND job_id=(SELECT id FROM jobs WHERE issue=1) ORDER BY seq DESC LIMIT 1`).Scan(&reason); err != nil || reason != "no_slot" {
			t.Fatal(reason, err)
		}
	})
	for _, tc := range []struct {
		name, heartbeat, jobSQL, request string
		want                             int
		issue                            float64
		skip                             string
	}{
		{"authentication", `{"ready":true,"capacity":2,"capabilities":{"providers":["codex"]}}`, `('owner/repo',1,'codex','queued',0,'{}')`, `{"capacity":2}`, 401, 0, ""},
		{"sender host mismatch", `{"ready":true,"capacity":2,"capabilities":{"providers":["codex"]}}`, `('owner/repo',1,'codex','queued',0,'{}')`, `{"host":"other","capacity":2}`, 403, 0, ""},
		{"restricted repository", `{"ready":true,"capacity":2,"capabilities":{"providers":["codex"]}}`, `('owner/repo',1,'codex','queued',0,'{}')`, `{"capacity":2,"repos":["owner/other"]}`, 204, 0, ""},
		{"unassigned repository", `{"ready":true,"capacity":2,"capabilities":{"providers":["codex"],"repositories":["owner/other"]}}`, `('owner/other',1,'codex','queued',0,'{}')`, `{"capacity":2}`, 204, 0, ""},
		{"repository", `{"ready":true,"capacity":2,"capabilities":{"providers":["codex"],"repositories":["owner/other"]}}`, `('owner/repo',1,'codex','queued',0,'{}')`, `{"capacity":2}`, 204, 0, ""},
		{"not ready", `{"ready":false,"capacity":2,"capabilities":{"providers":["codex"]}}`, `('owner/repo',1,'codex','queued',0,'{}')`, `{"capacity":2}`, 204, 0, ""},
		{"switched provider stays selected", `{"ready":true,"capacity":2,"capabilities":{"providers":["antigravity"]}}`, `('owner/repo',1,'antigravity','queued',0,'{"providerSwitch":{"from":"antigravity","to":"claude"}}')`, `{"capacity":2}`, 200, 1, ""},
		{"priority", `{"ready":true,"capacity":2,"capabilities":{"providers":["codex"]}}`, `('owner/repo',1,'codex','queued',0,'{}'),('owner/repo',2,'codex','queued',1,'{}')`, `{"capacity":2}`, 200, 2, ""},
		{"dependency", `{"ready":true,"capacity":2,"capabilities":{"providers":["claude"]}}`, `('owner/repo',1,'codex','queued',0,'{"dependsOnIssues":[{"repo":"owner/other","issue":10}]}')`, `{"capacity":2}`, 204, 0, "dependency"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler, db, token := workerFixture(t)
			status, value := workerRequest(t, handler, token, "PUT", "/api/v1/hosts/nas", tc.heartbeat)
			if status != 200 {
				t.Fatal(status, value)
			}
			_, err := db.Exec(`INSERT INTO jobs(repo,issue,provider,status,priority,view) VALUES ` + tc.jobSQL)
			if err != nil {
				t.Fatal(err)
			}
			if tc.name == "authentication" {
				token = "invalid"
			}
			status, value = workerRequest(t, handler, token, "POST", "/api/v1/jobs/next", tc.request)
			if status != tc.want {
				t.Fatalf("status %d: %v", status, value)
			}
			if tc.issue != 0 {
				j, ok := value["job"].(map[string]any)
				if !ok || j["issue"] != tc.issue {
					t.Fatal(value)
				}
			}
			if tc.name == "switched provider stays selected" {
				job := value["job"].(map[string]any)
				if job["provider"] != "antigravity" {
					t.Fatalf("provider changed: %v", job)
				}
				var stored string
				if err := db.QueryRow(`SELECT provider FROM jobs WHERE issue=1`).Scan(&stored); err != nil || stored != "antigravity" {
					t.Fatalf("stored provider=%q: %v", stored, err)
				}
			}
			if tc.skip != "" {
				var reason string
				err = db.QueryRow(`SELECT data->>'reason' FROM job_events WHERE kind='dispatch_skip' ORDER BY seq DESC LIMIT 1`).Scan(&reason)
				if err != nil || reason != tc.skip {
					t.Fatal(reason, err)
				}
			}
		})
	}
}

func TestAntigravityProviderDisableDispatch(t *testing.T) {
	readyProviders := func(context.Context) ([]map[string]any, error) {
		return []map[string]any{{"id": "codex", "ready": true}, {"id": "claude", "ready": true}}, nil
	}
	t.Run("missing capability", func(t *testing.T) {
		handler, db, token := workerFixtureOptions(t, true, func(o *WorkerRouteOptions) { o.ModelProviders = readyProviders })
		status, value := workerRequest(t, handler, token, "PUT", "/api/v1/hosts/nas", `{"ready":true,"capacity":2,"capabilities":{"providers":["codex","claude"]}}`)
		if status != 200 {
			t.Fatal(status, value)
		}
		if _, err := db.Exec(`INSERT INTO jobs(repo,issue,title,provider,scope,view) VALUES('owner/repo',1,'agy','antigravity',ARRAY['server/a.go'],'{}')`); err != nil {
			t.Fatal(err)
		}
		status, value = workerRequest(t, handler, token, "POST", "/api/v1/jobs/next", `{"capacity":2}`)
		if status != 204 {
			t.Fatal(status, value)
		}
		var reason string
		if err := db.QueryRow(`SELECT data->>'reason' FROM job_events WHERE kind='dispatch_skip' ORDER BY seq DESC LIMIT 1`).Scan(&reason); err != nil || reason != "provider" {
			t.Fatalf("skip reason=%q err=%v", reason, err)
		}
	})
	t.Run("disabled provider", func(t *testing.T) {
		handler, db, token := workerFixtureOptions(t, true, func(o *WorkerRouteOptions) { o.ModelProviders = readyProviders })
		status, value := workerRequest(t, handler, token, "PUT", "/api/v1/hosts/nas", `{"ready":true,"capacity":2,"capabilities":{"providers":["codex","claude","antigravity"]}}`)
		if status != 200 {
			t.Fatal(status, value)
		}
		if _, err := db.Exec(`INSERT INTO jobs(repo,issue,title,provider,scope,view) VALUES('owner/repo',1,'agy','antigravity',ARRAY['server/a.go'],'{}')`); err != nil {
			t.Fatal(err)
		}
		status, value = workerRequest(t, handler, token, "POST", "/api/provider-disables/antigravity", `{"reason":"一時停止"}`)
		if status != 200 || value["set"] == nil || value["set"].(map[string]any)["provider"] != "antigravity" {
			t.Fatalf("set disable: %d %v", status, value)
		}
		status, value = workerRequest(t, handler, token, "GET", "/api/provider-disables", "")
		if status != 200 || len(value["disables"].([]any)) != 1 || value["disables"].([]any)[0].(map[string]any)["provider"] != "antigravity" {
			t.Fatalf("list disables: %d %v", status, value)
		}
		status, value = workerRequest(t, handler, token, "POST", "/api/v1/jobs/next", `{"capacity":2}`)
		if status != 204 {
			t.Fatalf("disabled antigravity job dispatched: %d %v", status, value)
		}
		var reason string
		if err := db.QueryRow(`SELECT data->>'reason' FROM job_events WHERE kind='dispatch_skip' ORDER BY seq DESC LIMIT 1`).Scan(&reason); err != nil || reason != "provider" {
			t.Fatalf("disabled skip reason=%q err=%v", reason, err)
		}
		status, value = workerRequest(t, handler, token, "POST", "/api/provider-disables/antigravity/cancel", `{}`)
		if status != 200 || value["cancelled"] != true || len(value["disables"].([]any)) != 0 {
			t.Fatalf("cancel disable: %d %v", status, value)
		}
		status, value = workerRequest(t, handler, token, "POST", "/api/v1/jobs/next", `{"capacity":2}`)
		if status != 200 {
			t.Fatalf("after cancel dispatch: %d %v", status, value)
		}
		job, ok := value["job"].(map[string]any)
		if !ok || job["provider"] != "antigravity" || job["issue"] != float64(1) {
			t.Fatalf("dispatched job: %v", value)
		}
	})
	t.Run("legacy worker without providers capability refuses antigravity", func(t *testing.T) {
		handler, db, token := workerFixture(t)
		status, value := workerRequest(t, handler, token, "PUT", "/api/v1/hosts/nas", `{"ready":true,"capacity":2,"capabilities":{"repositories":["owner/repo"]}}`)
		if status != 200 {
			t.Fatal(status, value)
		}
		if _, err := db.Exec(`INSERT INTO jobs(repo,issue,title,provider,scope,view) VALUES('owner/repo',1,'agy','antigravity',ARRAY['server/a.go'],'{}')`); err != nil {
			t.Fatal(err)
		}
		status, value = workerRequest(t, handler, token, "POST", "/api/v1/jobs/next", `{"capacity":2}`)
		if status != 204 {
			t.Fatalf("legacy worker received antigravity job: %d %v", status, value)
		}
		var reason string
		if err := db.QueryRow(`SELECT data->>'reason' FROM job_events WHERE kind='dispatch_skip' ORDER BY seq DESC LIMIT 1`).Scan(&reason); err != nil || reason != "provider" {
			t.Fatalf("legacy skip reason=%q err=%v", reason, err)
		}
	})
	t.Run("v2 worker antigravity hold still dispatches codex and claude", func(t *testing.T) {
		at := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
		handler, db, token := workerFixtureOptions(t, false, func(o *WorkerRouteOptions) { o.Now = func() time.Time { return at } })
		hb := `{"ready":true,"capacity":2,"capabilities":{"providers":["codex","claude","antigravity"],"intakeHoldVersion":2},"intakeHold":{"reasons":[{"kind":"usage_limit","since":"2026-11-29T11:50:00Z","until":"2026-11-29T13:00:00Z","detail":"agy limit","provider":"antigravity","source":"worker","limitKind":"five_hour"}]}}`
		status, value := workerRequest(t, handler, token, "PUT", "/api/v1/hosts/nas", hb)
		if status != 200 {
			t.Fatal(status, value)
		}
		if _, err := db.Exec(`INSERT INTO jobs(repo,issue,title,provider,scope,view) VALUES('owner/repo',1,'agy','antigravity',ARRAY['server/a.go'],'{}'),('owner/repo',2,'codex','codex',ARRAY['server/b.go'],'{}')`); err != nil {
			t.Fatal(err)
		}
		status, value = workerRequest(t, handler, token, "POST", "/api/v1/jobs/next", `{"capacity":2}`)
		if status != 200 {
			t.Fatalf("codex job blocked by antigravity hold: %d %v", status, value)
		}
		job, ok := value["job"].(map[string]any)
		if !ok || job["provider"] != "codex" || job["issue"] != float64(2) {
			t.Fatalf("dispatched job=%v", value)
		}
		var reason string
		if err := db.QueryRow(`SELECT data->>'reason' FROM job_events WHERE job_id=(SELECT id FROM jobs WHERE issue=1) AND kind='dispatch_skip' ORDER BY seq DESC LIMIT 1`).Scan(&reason); err != nil || reason != "provider_hold" {
			t.Fatalf("antigravity skip reason=%q err=%v", reason, err)
		}
	})
	t.Run("legacy worker antigravity hold still blocks host wide", func(t *testing.T) {
		at := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
		handler, db, token := workerFixtureOptions(t, false, func(o *WorkerRouteOptions) { o.Now = func() time.Time { return at } })
		hb := `{"ready":true,"capacity":2,"capabilities":{"providers":["codex","claude","antigravity"]},"intakeHold":{"reasons":[{"kind":"usage_limit","since":"2026-11-29T11:50:00Z","until":"2026-11-29T13:00:00Z","detail":"agy limit","provider":"antigravity","source":"worker","limitKind":"five_hour"}]}}`
		status, value := workerRequest(t, handler, token, "PUT", "/api/v1/hosts/nas", hb)
		if status != 200 {
			t.Fatal(status, value)
		}
		if _, err := db.Exec(`INSERT INTO jobs(repo,issue,title,provider,scope,view) VALUES('owner/repo',2,'codex','codex',ARRAY['server/b.go'],'{}')`); err != nil {
			t.Fatal(err)
		}
		status, value = workerRequest(t, handler, token, "POST", "/api/v1/jobs/next", `{"capacity":2}`)
		if status != 204 {
			t.Fatalf("legacy worker hold dispatched codex job: %d %v", status, value)
		}
		var skipCount int
		if err := db.QueryRow(`SELECT count(*) FROM job_events WHERE kind='dispatch_skip' AND data->>'reason'='provider_hold'`).Scan(&skipCount); err != nil || skipCount != 0 {
			t.Fatalf("legacy worker hold recorded provider_hold skip=%d err=%v", skipCount, err)
		}
	})
	t.Run("v2 worker host-wide hold records no provider_hold skip", func(t *testing.T) {
		at := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
		handler, db, token := workerFixtureOptions(t, false, func(o *WorkerRouteOptions) { o.Now = func() time.Time { return at } })
		hb := `{"ready":true,"capacity":2,"capabilities":{"providers":["codex","claude","antigravity"],"intakeHoldVersion":2},"intakeHold":{"reasons":[{"kind":"environment_hold","since":"2026-11-29T11:50:00Z","detail":"env"}]}}`
		status, value := workerRequest(t, handler, token, "PUT", "/api/v1/hosts/nas", hb)
		if status != 200 {
			t.Fatal(status, value)
		}
		if _, err := db.Exec(`INSERT INTO jobs(repo,issue,title,provider,scope,view) VALUES('owner/repo',1,'codex','codex',ARRAY['server/a.go'],'{}')`); err != nil {
			t.Fatal(err)
		}
		status, value = workerRequest(t, handler, token, "POST", "/api/v1/jobs/next", `{"capacity":2}`)
		if status != 204 {
			t.Fatalf("host-wide held worker dispatched job: %d %v", status, value)
		}
		var skipCount int
		if err := db.QueryRow(`SELECT count(*) FROM job_events WHERE kind='dispatch_skip' AND data->>'reason'='provider_hold'`).Scan(&skipCount); err != nil || skipCount != 0 {
			t.Fatalf("host-wide hold recorded provider_hold skip=%d err=%v", skipCount, err)
		}
	})
	t.Run("providerDisable switches effective provider for hold matching", func(t *testing.T) {
		at := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
		handler, db, token := workerFixtureOptions(t, true, func(o *WorkerRouteOptions) {
			o.Now = func() time.Time { return at }
			o.ModelProviders = readyProviders
		})
		status, value := workerRequest(t, handler, token, "POST", "/api/provider-disables/codex", `{"reason":"Codex停止"}`)
		if status != 200 {
			t.Fatalf("disable codex: %d %v", status, value)
		}
		// Codex is disabled so Worker runs claude; claude hold must block codex job with provider_hold.
		claudeHeld := `{"ready":true,"capacity":2,"capabilities":{"providers":["codex","claude"],"intakeHoldVersion":2},"intakeHold":{"reasons":[{"kind":"usage_limit","since":"2026-11-29T11:50:00Z","until":"2026-11-29T13:00:00Z","detail":"claude limit","provider":"claude","source":"worker","limitKind":"five_hour"}]}}`
		if status, value = workerRequest(t, handler, token, "PUT", "/api/v1/hosts/nas", claudeHeld); status != 200 {
			t.Fatal(status, value)
		}
		if _, err := db.Exec(`INSERT INTO jobs(repo,issue,title,provider,scope,view) VALUES('owner/repo',1,'codex-job','codex',ARRAY['server/a.go'],'{}')`); err != nil {
			t.Fatal(err)
		}
		if status, value = workerRequest(t, handler, token, "POST", "/api/v1/jobs/next", `{"capacity":2}`); status != 204 {
			t.Fatalf("claude hold failed to block switched codex job: %d %v", status, value)
		}
		var reason string
		if err := db.QueryRow(`SELECT data->>'reason' FROM job_events WHERE kind='dispatch_skip' ORDER BY seq DESC LIMIT 1`).Scan(&reason); err != nil || reason != "provider_hold" {
			t.Fatalf("switched skip reason=%q err=%v", reason, err)
		}
		// When only codex is held and codex is disabled (switched to claude), codex job dispatches.
		codexHeld := `{"ready":true,"capacity":2,"capabilities":{"providers":["codex","claude"],"intakeHoldVersion":2},"intakeHold":{"reasons":[{"kind":"usage_limit","since":"2026-11-29T11:50:00Z","until":"2026-11-29T13:00:00Z","detail":"codex limit","provider":"codex","source":"worker","limitKind":"five_hour"}]}}`
		if status, value = workerRequest(t, handler, token, "PUT", "/api/v1/hosts/nas", codexHeld); status != 200 {
			t.Fatal(status, value)
		}
		if status, value = workerRequest(t, handler, token, "POST", "/api/v1/jobs/next", `{"capacity":2}`); status != 200 {
			t.Fatalf("codex hold blocked job switched to claude: %d %v", status, value)
		}
	})
	t.Run("empty job provider matches repo and global default against holds", func(t *testing.T) {
		at := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
		handler, db, token := workerFixtureOptions(t, false, func(o *WorkerRouteOptions) {
			o.Now = func() time.Time { return at }
			fleetJSON := `{"version":1,"defaults":{"provider":"claude"},"hosts":{"nas":{"repositories":[{"name":"owner/repo","provider":"codex"},{"name":"owner/other"}]}}}`
			assignJSON := `{"pollSeconds":300,"hosts":{"nas":{"maxImplementations":2,"repositories":{"owner/other":{"rank":1},"owner/repo":{"rank":2}}}},"repositories":{}}`
			if err := os.WriteFile(o.FleetPath, []byte(fleetJSON), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(o.AssignmentsPath, []byte(assignJSON), 0600); err != nil {
				t.Fatal(err)
			}
		})
		claudeHeld := `{"ready":true,"capacity":2,"capabilities":{"providers":["codex","claude"],"intakeHoldVersion":2},"intakeHold":{"reasons":[{"kind":"usage_limit","since":"2026-11-29T11:50:00Z","until":"2026-11-29T13:00:00Z","detail":"claude limit","provider":"claude","source":"worker","limitKind":"five_hour"}]}}`
		if status, value := workerRequest(t, handler, token, "PUT", "/api/v1/hosts/nas", claudeHeld); status != 200 {
			t.Fatal(status, value)
		}
		if _, err := db.Exec(`INSERT INTO jobs(repo,issue,title,provider,scope,view) VALUES('owner/other',1,'global-default',NULL,ARRAY['server/a.go'],'{}'),('owner/repo',2,'repo-default',NULL,ARRAY['server/b.go'],'{}')`); err != nil {
			t.Fatal(err)
		}
		// owner/other inherits global default claude (blocked by claude hold), while owner/repo overrides to codex and dispatches.
		status, value := workerRequest(t, handler, token, "POST", "/api/v1/jobs/next", `{"capacity":2}`)
		if status != 200 {
			t.Fatalf("repo default codex job blocked under claude hold: %d %v", status, value)
		}
		job, ok := value["job"].(map[string]any)
		if !ok || job["repo"] != "owner/repo" || job["issue"] != float64(2) {
			t.Fatalf("unexpected dispatched job: %v", value)
		}
		var reason string
		if err := db.QueryRow(`SELECT data->>'reason' FROM job_events WHERE job_id=(SELECT id FROM jobs WHERE issue=1) AND kind='dispatch_skip' ORDER BY seq DESC LIMIT 1`).Scan(&reason); err != nil || reason != "provider_hold" {
			t.Fatalf("global default claude skip reason=%q err=%v", reason, err)
		}
	})
}
