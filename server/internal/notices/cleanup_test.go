package notices

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"issue-desk-intake/server/internal/fleet"
	"testing"
	"time"
)

func TestCleanupKeepsChangedAndUnreadableNoticesAndArchivesAtomically(t *testing.T) {
	s := fixture(t)
	ctx := context.Background()
	first := map[string]any{"id": "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa", "title": "old", "issues": []any{map[string]any{"repo": "owner/repo", "number": 1}}, "updatedAt": "2026-10-31T00:00:00.000Z"}
	expired := map[string]any{"id": "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb", "issues": []any{}, "updatedAt": "2026-10-01T00:00:00.000Z"}
	raw, _ := json.Marshal([]any{first, expired})
	s.DB.Exec("INSERT INTO settings(id,json)VALUES('ops-watch-notices',?)", string(raw))
	cleanup := Cleanup{Service: s, ReadIssue: func(context.Context, string, int64) (map[string]any, error) {
		first["title"] = "new"
		changed, _ := json.Marshal([]any{first, expired})
		if _, e := s.DB.Exec("UPDATE settings SET json=? WHERE id='ops-watch-notices'", string(changed)); e != nil {
			t.Fatal(e)
		}
		return map[string]any{"number": float64(1), "state": "closed"}, nil
	}}
	if e := cleanup.Reconcile(ctx); e != nil {
		t.Fatal(e)
	}
	alerts, e := s.Alerts(ctx)
	if e != nil || len(alerts) != 1 || fleet.Object(alerts[0])["title"] != "new" {
		t.Fatalf("changed notice lost: %v %v", alerts, e)
	}
	archive, e := s.Archive(ctx)
	if e != nil || len(archive) != 1 {
		t.Fatal(archive, e)
	}
	cleanup.ReadIssue = func(context.Context, string, int64) (map[string]any, error) { return nil, errors.New("offline") }
	if e = cleanup.Reconcile(ctx); e != nil {
		t.Fatal(e)
	}
	alerts, e = s.Alerts(ctx)
	if e != nil || len(alerts) != 1 {
		t.Fatal("failed read removed notice")
	}
	cleanup.ReadIssue = func(context.Context, string, int64) (map[string]any, error) {
		return map[string]any{"number": float64(1), "state": "closed"}, nil
	}
	if _, e = s.DB.Exec(`CREATE FUNCTION reject_archive() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'disk failure'; END $$;
CREATE TRIGGER reject_archive BEFORE INSERT OR UPDATE ON settings FOR EACH ROW WHEN (NEW.id='ops-watch-notices-archive') EXECUTE FUNCTION reject_archive()`); e != nil {
		t.Fatal(e)
	}
	if e = cleanup.Reconcile(ctx); e == nil {
		t.Fatal("archive failure ignored")
	}
	alerts, e = s.Alerts(ctx)
	if e != nil || len(alerts) != 1 {
		t.Fatal("notice removed before archival")
	}
}
func TestStageAlertsUseValidatedLatestAndExpiredHeartbeat(t *testing.T) {
	s := fixture(t)
	ctx := context.Background()
	event := obj(`{"kind":"stage-watch","event":"start","id":"aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa","operationId":"bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb","name":"ship","at":"2026-11-01T00:55:00.000Z","startedAt":"2026-11-01T00:55:00.000Z","deadline":null,"target":{"project":"owner/repo","number":1},"observation":"process","lastSuccessAt":null,"holder":"watcher","exitCode":null,"outputs":null,"anomalies":[]}`)
	if _, e := s.Receive(ctx, "nas", event); e != nil {
		t.Fatal(e)
	}
	rows, e := s.StageAlerts(ctx)
	if e != nil || len(rows) != 1 || fleet.Object(rows[0])["stateLabel"] != "heartbeat失効" {
		t.Fatalf("stage %v %v", rows, e)
	}
	var raw string
	s.DB.QueryRow("SELECT json FROM settings WHERE id='stage-watch-operations'").Scan(&raw)
	var saved []map[string]any
	json.Unmarshal([]byte(raw), &saved)
	fleet.Object(saved[0]["latest"])["id"] = "cccccccc-cccc-cccc-cccc-cccccccccccc"
	bytes, _ := json.Marshal(saved)
	s.DB.Exec("UPDATE settings SET json=? WHERE id='stage-watch-operations'", string(bytes))
	rows, e = s.StageAlerts(ctx)
	if e != nil || len(rows) != 0 {
		t.Fatal("inconsistent latest accepted")
	}
}

func TestCleanupExpiryAndArchiveRestore(t *testing.T) {
	for _, tc := range []struct {
		name      string
		retention time.Duration
	}{{"default", 0}, {"configured", 48 * time.Hour}} {
		t.Run(tc.name, func(t *testing.T) {
			s := fixture(t)
			ctx := context.Background()
			now := time.Date(2026, 11, 1, 1, 0, 0, 0, time.UTC)
			s.Now = func() time.Time { return now }
			_, err := s.Receive(ctx, "nas", obj(`{"kind":"ops-watch","id":"aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa","text":"check","reason":"failed","issues":[]}`))
			if err != nil {
				t.Fatal(err)
			}
			c := Cleanup{Service: s, Retention: tc.retention}
			duration := tc.retention
			if duration == 0 {
				duration = 24 * time.Hour
			}
			now = now.Add(duration - time.Millisecond)
			if err = c.Tick(ctx); err != nil {
				t.Fatal(err)
			}
			alerts, err := s.Alerts(ctx)
			if err != nil || len(alerts) != 1 {
				t.Fatalf("before expiry: %v %v", alerts, err)
			}
			now = now.Add(time.Millisecond)
			if err = c.Reconcile(ctx); err != nil {
				t.Fatal(err)
			}
			alerts, err = s.Alerts(ctx)
			if err != nil || len(alerts) != 0 {
				t.Fatalf("at expiry: %v %v", alerts, err)
			}
			archive, err := s.Archive(ctx)
			if err != nil || len(archive) != 1 {
				t.Fatalf("archive: %v %v", archive, err)
			}
			id := archive[0].(map[string]any)["id"].(string)
			now = now.Add(30 * 24 * time.Hour)
			if _, err = s.Restore(ctx, id, map[string]any{}); err != nil {
				t.Fatal(err)
			}
			alerts, err = s.Alerts(ctx)
			if err != nil || len(alerts) != 1 {
				t.Fatalf("restored: %v %v", alerts, err)
			}
			if err = c.Reconcile(ctx); err != nil {
				t.Fatal(err)
			}
			alerts, err = s.Alerts(ctx)
			if err != nil || len(alerts) != 0 {
				t.Fatalf("restored old notice retained: %v %v", alerts, err)
			}
		})
	}
}

func TestCleanupIssueStateAndRetry(t *testing.T) {
	s := fixture(t)
	ctx := context.Background()
	if _, err := s.DB.Exec(`CREATE TABLE jobs (id bigint PRIMARY KEY, repo text, issue bigint, status text); CREATE TABLE job_events (job_id bigint, kind text, at timestamptz, data jsonb, seq bigint); INSERT INTO jobs VALUES (1,'owner/repo',1,'running'),(2,'owner/repo',2,'running'),(3,'owner/repo',3,'running'); INSERT INTO job_events VALUES (3,'control','2026-10-31T12:00:00Z','{"action":"retry"}',1)`); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return now }
	for i := 1; i <= 3; i++ {
		_, err := s.Receive(ctx, "nas", map[string]any{"kind": "ops-watch", "id": fmt.Sprintf("%08d-aaaa-aaaa-aaaa-aaaaaaaaaaaa", i), "text": "check", "reason": "failed", "issues": []any{map[string]any{"repo": "owner/repo", "number": float64(i)}}})
		if err != nil {
			t.Fatal(err)
		}
	}
	now = time.Date(2026, 11, 1, 1, 0, 0, 0, time.UTC)
	c := Cleanup{Service: s, PostgreSQL: s.DB, ReadIssue: func(_ context.Context, _ string, n int64) (map[string]any, error) {
		state := "open"
		if n == 2 {
			state = "closed"
		}
		return map[string]any{"number": n, "state": state}, nil
	}}
	if err := c.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	alerts, err := s.Alerts(ctx)
	if err != nil || len(alerts) != 1 || alerts[0].(map[string]any)["number"] != float64(1) {
		t.Fatalf("unresolved issue: %v %v", alerts, err)
	}
	archive, err := s.Archive(ctx)
	if err != nil || len(archive) != 2 {
		t.Fatalf("resolved and retried: %v %v", archive, err)
	}
	reasons := map[string]bool{}
	for _, row := range archive {
		reasons[row.(map[string]any)["reason"].(string)] = true
	}
	if !reasons["issue_resolved"] || !reasons["retried"] {
		t.Fatal(reasons)
	}
}
