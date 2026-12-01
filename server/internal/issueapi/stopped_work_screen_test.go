package issueapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"issue-desk-intake/server/internal/fleet"
	"issue-desk-intake/server/internal/operations"
	"issue-desk-intake/server/internal/screenapi"
	"issue-desk-intake/server/internal/statistics"
)

func TestStoppedWorkScreenRespectsIssueVisibility(t *testing.T) {
	f := newFixture(t)
	if _, err := f.pg.Exec(`UPDATE jobs SET status='failed',generation=2 WHERE id=$1`, f.job); err != nil {
		t.Fatal(err)
	}
	one := clone(f.api.issue)
	two := clone(one)
	two["number"] = float64(2)
	two["id"] = float64(102)
	hidden := clone(one)
	hidden["number"] = float64(99)
	hidden["user"] = Object{"login": "outsider"}
	f.api.issues = []Object{one, two, hidden}
	for _, record := range []map[string]any{
		{"project": "owner/repo", "number": 1, "status": "failed", "generation": 2, "actor": "Worker", "action": "原因を確認", "deadline": "2026-12-01T01:00:00Z"},
		{"project": "owner/repo", "number": 2, "status": "untracked", "actor": "受付", "action": "着手方法を確認", "deadline": "2026-12-01T02:00:00Z"},
		{"project": "owner/repo", "number": 99, "status": "untracked", "actor": "受付", "action": "秘密の記録", "deadline": "2026-12-01T03:00:00Z"},
	} {
		raw, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.pg.Exec(`INSERT INTO settings(key,value,updated_by) VALUES($1,$2::jsonb,'test')`, fmt.Sprint("stopped-work:", record["number"]), string(raw)); err != nil {
			t.Fatal(err)
		}
	}
	ops := &operations.Service{DB: f.app.DB(), PostgreSQL: f.pg, Repositories: func() ([]string, error) { return []string{"owner/repo"}, nil }, Now: f.options.Now, Statistics: &statistics.Service{DB: f.pg, Now: f.options.Now}}
	ops.InitHeavyReworkCache()
	empty := func(context.Context, string) ([]screenapi.Object, error) { return []screenapi.Object{}, nil }
	aux := func(context.Context) (any, error) { return []any{}, nil }
	_, err := screenapi.Register(f.mux, screenapi.Options{Auth: f.options.Auth, AppDB: f.app.DB(), Postgres: f.pg, RuntimeDir: t.TempDir(), Now: f.options.Now,
		Config: func() (screenapi.Object, error) { return f.options.Config, nil },
		Lists: map[string]screenapi.ListReader{"issue": func(ctx context.Context, _ string) ([]screenapi.Object, error) {
			rows, _, err := f.s.ListPartial(ctx)
			return rows, err
		}, "draft": empty, "todo": empty, "closeRequest": empty},
		Aux: map[string]func(context.Context) (any, error){"reviews": aux, "fullTests": aux, "stalls": aux, "attentionAlerts": func(ctx context.Context) (any, error) { return ops.AttentionForList(ctx, nil) }},
	})
	if err != nil {
		t.Fatal(err)
	}
	code, value := f.call("GET", "/api/list?view=work", "screen", nil)
	body := fleet.ObjectOrEmpty(value)
	groups := fleet.ObjectOrEmpty(body["groups"])
	rows := fleet.Items(groups["stopped"])
	if code != http.StatusOK || len(rows) != 2 || fleet.ObjectOrEmpty(body["counts"])["stopped"] != float64(2) {
		t.Fatal(code, body)
	}
	for _, raw := range rows {
		row := fleet.ObjectOrEmpty(raw)
		work := fleet.ObjectOrEmpty(row["work"])
		switch fleet.Number(row["number"]) {
		case 1:
			if work["nextActor"] != "Worker" || work["nextAction"] != "原因を確認" || work["recheckAt"] != "2026-12-01T01:00:00Z" {
				t.Fatal(row)
			}
		case 2:
			if work["nextActor"] != "受付" || work["nextAction"] != "着手方法を確認" || work["recheckAt"] != "2026-12-01T02:00:00Z" {
				t.Fatal(row)
			}
		default:
			t.Fatal("invisible issue appeared", row)
		}
	}
	code, value = f.call("GET", "/api/list", "screen", nil)
	if code != http.StatusOK {
		t.Fatal(code, value)
	}
	alerts := fleet.Items(fleet.ObjectOrEmpty(fleet.ObjectOrEmpty(value)["aux"])["attentionAlerts"])
	for _, raw := range alerts {
		r := fleet.ObjectOrEmpty(raw)
		if fleet.Number(r["number"]) == 99 {
			t.Fatal("invisible issue leaked", r)
		}
	}
	// Invalid persisted values must become an unavailable input, not an empty success.
	if _, err := f.pg.Exec(`UPDATE settings SET value=jsonb_set(value,'{actor}','""'::jsonb) WHERE key='stopped-work:1'`); err != nil {
		t.Fatal(err)
	}
	code, value = f.call("GET", "/api/list?view=work", "screen", nil)
	body = fleet.ObjectOrEmpty(value)
	if code != http.StatusOK || body["partial"] != true || len(fleet.Items(body["unavailable"])) != 1 || fleet.Items(body["unavailable"])[0] != "attentionAlerts" {
		t.Fatal(code, body)
	}

}
