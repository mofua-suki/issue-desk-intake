package screenapi_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"issue-desk-intake/server/internal/auth"
	"issue-desk-intake/server/internal/fleet"
	"issue-desk-intake/server/internal/screenapi"
	"issue-desk-intake/server/internal/startup"
	"issue-desk-intake/server/internal/testutil"
)

type Object = screenapi.Object

type availabilityDriver struct {
	rows        [][]driver.Value
	disableRows [][]driver.Value
	fail        bool
	disableFail bool
}
type availabilityConn struct{ availabilityDriver }
type availabilityRows struct {
	rows    [][]driver.Value
	columns []string
}

func (d availabilityDriver) Open(string) (driver.Conn, error) { return availabilityConn{d}, nil }
func (c availabilityConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("unexpected prepare")
}
func (c availabilityConn) Close() error { return nil }
func (c availabilityConn) Begin() (driver.Tx, error) {
	return nil, errors.New("unexpected transaction")
}
func (c availabilityConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	if query == "SELECT heartbeat_at FROM hosts WHERE host=$1" {
		return &availabilityRows{columns: []string{"heartbeat_at"}}, nil
	}
	if query == "SELECT value, expires_at FROM settings WHERE key='providerDisable.antigravity'" {
		if c.disableFail {
			return nil, errors.New("settings unavailable")
		}
		return &availabilityRows{rows: c.disableRows, columns: []string{"value", "expires_at"}}, nil
	}
	if c.fail {
		return nil, errors.New("unavailable")
	}
	return &availabilityRows{rows: c.rows, columns: []string{"host", "heartbeat_at", "ready", "capabilities", "drain", "intake_hold"}}, nil
}
func (r *availabilityRows) Columns() []string { return r.columns }
func (r *availabilityRows) Close() error      { return nil }
func (r *availabilityRows) Next(dest []driver.Value) error {
	if len(r.rows) == 0 {
		return io.EOF
	}
	copy(dest, r.rows[0])
	r.rows = r.rows[1:]
	return nil
}

func TestAntigravityImplementationAvailability(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	row := func(host string, at time.Time, ready bool, capabilities string, drain string) []driver.Value {
		var d driver.Value
		if drain != "" {
			d = []byte(drain)
		}
		return []driver.Value{host, at, ready, []byte(capabilities), d, nil}
	}
	paused := row("pc", now, true, `{"providers":["antigravity"]}`, "")
	paused[5] = []byte(`{"reasons":["test hold"]}`)
	v2CodexHold := row("pc", now, true, `{"providers":["codex","antigravity"],"intakeHoldVersion":2}`, "")
	v2CodexHold[5] = []byte(`{"reasons":[{"kind":"usage_limit","since":"2026-01-01T11:50:00Z","until":"2026-01-01T13:00:00Z","detail":"codex limit","provider":"codex","source":"worker","limitKind":"five_hour"}]}`)
	v2AgyHold := row("pc", now, true, `{"providers":["codex","antigravity"],"intakeHoldVersion":2}`, "")
	v2AgyHold[5] = []byte(`{"reasons":[{"kind":"usage_limit","since":"2026-01-01T11:50:00Z","until":"2026-01-01T13:00:00Z","detail":"agy limit","provider":"antigravity","source":"worker","limitKind":"five_hour"}]}`)
	v2AgyAuthHold := row("pc", now, true, `{"providers":["codex","antigravity"],"intakeHoldVersion":2}`, "")
	v2AgyAuthHold[5] = []byte(`{"reasons":[{"kind":"auth_unavailable","since":"2026-01-01T11:50:00Z","detail":"auth expired","provider":"antigravity"}]}`)
	v2HostHold := row("pc", now, true, `{"providers":["codex","antigravity"],"intakeHoldVersion":2}`, "")
	v2HostHold[5] = []byte(`{"reasons":[{"kind":"environment_hold","since":"2026-01-01T11:50:00Z","detail":"env"}]}`)
	legacyCodexHold := row("pc", now, true, `{"providers":["codex","antigravity"]}`, "")
	legacyCodexHold[5] = []byte(`{"reasons":[{"kind":"usage_limit","since":"2026-01-01T11:50:00Z","until":"2026-01-01T13:00:00Z","detail":"codex limit","provider":"codex","source":"worker","limitKind":"five_hour"}]}`)
	config := Object{"repositories": []any{Object{"name": "owner/repo"}}, "assignments": Object{
		"hosts": []string{"pc", "test"}, "implementers": map[string][]string{"owner/repo": {"pc", "test"}, "other/repo": {"other"}}, "hostRoles": map[string]string{"test": "test-only"},
	}}
	cases := []struct {
		name   string
		checks []struct {
			rows [][]driver.Value
			fail bool
			want any
		}
	}{
		{"available", []struct {
			rows [][]driver.Value
			fail bool
			want any
		}{
			{[][]driver.Value{row("pc", now, true, `{"providers":["codex","antigravity"]}`, "")}, false, true},
			{[][]driver.Value{row("pc", now.Add(-6*time.Minute+time.Second), true, `{"providers":["antigravity"]}`, "")}, false, true},
			{[][]driver.Value{row("pc", now, true, `{"providers":["antigravity"]}`, ""), row("other", now, true, `{"providers":[]}`, "")}, false, true},
			{[][]driver.Value{v2CodexHold}, false, true},
		}},
		{"unavailable", []struct {
			rows [][]driver.Value
			fail bool
			want any
		}{
			{[][]driver.Value{row("pc", now, true, `{"providers":["codex"]}`, ""), row("test", now, true, `{"providers":["antigravity"]}`, "")}, false, false},
			{[][]driver.Value{row("pc", now, true, `{"providers":["codex"]}`, ""), row("other", now, true, `{"providers":["antigravity"]}`, "")}, false, false},
			{[][]driver.Value{row("pc", now, false, `{"providers":["antigravity"]}`, "")}, false, false},
			{[][]driver.Value{row("pc", now.Add(-6*time.Minute), true, `{"providers":["antigravity"]}`, "")}, false, false},
			{[][]driver.Value{row("pc", now, true, `{"providers":["antigravity"]}`, `{"indefinite":true}`)}, false, false},
			{[][]driver.Value{paused}, false, false},
			{[][]driver.Value{v2AgyHold}, false, false},
			{[][]driver.Value{v2AgyAuthHold}, false, false},
			{[][]driver.Value{v2HostHold}, false, false},
			{[][]driver.Value{legacyCodexHold}, false, false},
			{[][]driver.Value{row("pc", now, true, `{"providers":["antigravity"],"repositories":[]}`, "")}, false, false},
			{[][]driver.Value{row("pc", now, true, `{"providers":["antigravity"],"repositories":["other/repo"]}`, "")}, false, false},
		}},
		{"unknown", []struct {
			rows [][]driver.Value
			fail bool
			want any
		}{
			{nil, true, nil}, {nil, false, nil},
			{[][]driver.Value{row("pc", now, true, `{}`, "")}, false, nil},
			{[][]driver.Value{row("pc", now, true, `{"providers":["antigravity",42]}`, "")}, false, nil},
			{[][]driver.Value{row("pc", now.Add(time.Minute), true, `{"providers":["antigravity"]}`, "")}, false, nil},
		}},
	}
	// Use the distributed assignment file as well as the synthetic cases.
	shipped := testutil.ShippedAssignments(t)
	shippedConfig := Object{"repositories": []any{Object{"name": "mofua-suki/issue-desk-intake"}}, "assignments": shipped}
	shippedDB := sql.OpenDB(availabilityConnector{availabilityDriver{rows: [][]driver.Value{row("gt12", now, true, `{"providers":["antigravity"]}`, "")}}})
	defer shippedDB.Close()
	shippedMeta := availabilityMeta(t, shippedDB, now, func() (Object, error) { return shippedConfig, nil })
	if got := shippedMeta["providers"].([]any)[1].(Object)["ready"]; got != true {
		t.Fatalf("shipped assignments: ready=%v", got)
	}
	t.Run("project-specific", func(t *testing.T) {
		db := sql.OpenDB(availabilityConnector{availabilityDriver{rows: [][]driver.Value{
			row("pc", now, true, `{"providers":["codex"]}`, ""),
			row("other", now, true, `{"providers":["antigravity"],"repositories":["other/REPO"]}`, ""),
			row("test", now, true, `{"providers":["antigravity"]}`, ""),
		}}})
		defer db.Close()
		config := Object{
			"repositories": []any{
				Object{"name": "owner/repo"}, Object{"name": "other/repo"}, Object{"name": "owner/missing"},
			},
			"assignments": Object{
				"implementers": map[string][]string{
					"owner/repo": {"pc", "test"}, "other/repo": {"other"}, "owner/missing": {"offline"},
				},
				"hostRoles": map[string]string{"test": "test-only"},
			},
		}
		meta := availabilityMeta(t, db, now, func() (Object, error) { return config, nil })
		provider := meta["providers"].([]any)[1].(Object)
		if provider["ready"] != true {
			t.Fatalf("overall readiness: %v", provider)
		}
		byProject, _ := provider["byProject"].(Object)
		for project, want := range map[string]any{"owner/repo": false, "other/repo": true, "owner/missing": nil} {
			state, ok := byProject[project].(Object)
			if !ok || state["ready"] != want || (want != true && state["reason"] == "") {
				t.Errorf("%s availability: %v, want %v", project, state, want)
			}
		}
	})
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "unknown" {
				db := sql.OpenDB(availabilityConnector{availabilityDriver{}})
				defer db.Close()
				base := &startup.Config{Values: Object{"workerId": "nas", "gitUser": "user", "assignments": Object{"hosts": []string{"stale"}}}, RepositoryEntries: []any{Object{"name": "owner/repo"}}}
				source := &fleet.Service{FleetPath: filepath.Join("..", "..", "..", "fleet.json"), AssignmentsPath: filepath.Join("..", "..", "..", "assignments.json")}
				if _, _, err := source.Load(); err != nil {
					t.Fatalf("shipped fleet and assignments: %v", err)
				}
				source.AssignmentsPath = filepath.Join(t.TempDir(), "missing-assignments.json")
				meta := availabilityMeta(t, db, now, func() (Object, error) { return base.Shared(context.Background(), source) })
				providers := meta["providers"].([]any)
				unknown := providers[1].(Object)
				projects := meta["projects"].([]any)
				if unknown["id"] != "antigravity" || unknown["name"] != "Antigravity" || unknown["ready"] != nil || unknown["reason"] == "" || len(projects) != 1 || projects[0].(Object)["id"] != "owner/repo" || len(meta["hosts"].([]any)) != 0 || providers[0].(Object)["id"] != "codex" || providers[0].(Object)["name"] != "Codex" || meta["user"] != "user" || meta["workerId"] != "nas" {
					t.Fatalf("incomplete metadata: %v", meta)
				}
			}
			for _, check := range tc.checks {
				// Each case uses an isolated driver and invokes the same meta entry as the screen.
				d := availabilityDriver{rows: check.rows, fail: check.fail}
				db := sql.OpenDB(availabilityConnector{d})
				meta := availabilityMeta(t, db, now, func() (Object, error) { return config, nil })
				db.Close()
				providers := meta["providers"].([]any)
				got := providers[len(providers)-1].(Object)
				if got["id"] != "antigravity" || got["ready"] != check.want {
					t.Fatalf("rows=%v got=%v want=%v", check.rows, got, check.want)
				}
				if check.want != true && got["reason"] == "" {
					t.Fatal("missing reason", got)
				}
			}
		})
	}

	t.Run("temporarily disabled", func(t *testing.T) {
		active := []driver.Value{
			[]byte(`{"until":"2026-01-02T12:00:00Z","setAt":"2026-01-01T11:00:00Z","by":"screen","reason":"一時停止"}`),
			time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC),
		}
		db := sql.OpenDB(availabilityConnector{availabilityDriver{
			rows:        [][]driver.Value{row("pc", now, true, `{"providers":["codex","antigravity"]}`, "")},
			disableRows: [][]driver.Value{active},
		}})
		defer db.Close()
		meta := availabilityMeta(t, db, now, func() (Object, error) { return config, nil })
		providers := meta["providers"].([]any)
		got := providers[len(providers)-1].(Object)
		if got["id"] != "antigravity" || got["ready"] != false || got["disabled"] != true || got["reason"] == "" {
			t.Fatalf("disabled antigravity: %v", got)
		}
		byProject, _ := got["byProject"].(Object)
		proj, _ := byProject["owner/repo"].(Object)
		if proj["ready"] != false || proj["disabled"] != true || proj["reason"] == "" {
			t.Fatalf("disabled project availability: %v", proj)
		}
	})

	t.Run("expired disable stays available", func(t *testing.T) {
		expired := []driver.Value{
			[]byte(`{"until":"2026-01-01T11:00:00Z","setAt":"2026-01-01T00:00:00Z","by":"screen"}`),
			time.Date(2026, 1, 1, 11, 0, 0, 0, time.UTC),
		}
		db := sql.OpenDB(availabilityConnector{availabilityDriver{
			rows:        [][]driver.Value{row("pc", now, true, `{"providers":["codex","antigravity"]}`, "")},
			disableRows: [][]driver.Value{expired},
		}})
		defer db.Close()
		meta := availabilityMeta(t, db, now, func() (Object, error) { return config, nil })
		providers := meta["providers"].([]any)
		got := providers[len(providers)-1].(Object)
		if got["ready"] != true || got["disabled"] == true {
			t.Fatalf("expired disable blocked antigravity: %v", got)
		}
	})

	t.Run("disable read failure returns unknown", func(t *testing.T) {
		db := sql.OpenDB(availabilityConnector{availabilityDriver{
			rows:        [][]driver.Value{row("pc", now, true, `{"providers":["codex","antigravity"]}`, "")},
			disableFail: true,
		}})
		defer db.Close()
		meta := availabilityMeta(t, db, now, func() (Object, error) { return config, nil })
		providers := meta["providers"].([]any)
		got := providers[len(providers)-1].(Object)
		if got["ready"] != nil {
			t.Fatalf("disable read error should be unknown: %v", got)
		}
	})
}

type availabilityConnector struct{ d availabilityDriver }

func (c availabilityConnector) Connect(context.Context) (driver.Conn, error) { return c.d.Open("") }
func (c availabilityConnector) Driver() driver.Driver                        { return c.d }

type availabilityAuthStore struct{}

func (availabilityAuthStore) PCToken(context.Context, string) (auth.Token, bool, error) {
	return auth.Token{}, false, nil
}
func (availabilityAuthStore) TouchPCToken(context.Context, string, time.Time) error { return nil }
func (availabilityAuthStore) HostdToken(context.Context, string) (auth.Token, bool, error) {
	return auth.Token{}, false, nil
}
func (availabilityAuthStore) Session(context.Context, string) (auth.Session, bool, error) {
	return auth.Session{ExpiresAt: time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)}, true, nil
}
func (availabilityAuthStore) ConsumeCLIKey(context.Context, string, time.Time) (bool, error) {
	return false, nil
}
func availabilityMeta(t *testing.T, db *sql.DB, now time.Time, config func() (Object, error)) Object {
	t.Helper()
	authenticator, err := auth.New(auth.Config{PublicURL: "http://127.0.0.1:8787", Now: func() time.Time { return now }}, availabilityAuthStore{})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	_, err = screenapi.Register(mux, screenapi.Options{Auth: authenticator, AppDB: db, Postgres: db, Config: config, Providers: func(context.Context) (any, error) {
		return []Object{{"provider": "codex", "ready": true, "reason": "ready"}}, nil
	}, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/api/meta", nil)
	req.AddCookie(&http.Cookie{Name: "desk_session", Value: "screen"})
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, req)
	if response.Code != http.StatusOK {
		t.Fatalf("meta: status %d: %s", response.Code, response.Body.String())
	}
	var meta Object
	if err := json.Unmarshal(response.Body.Bytes(), &meta); err != nil {
		t.Fatal(err)
	}
	return meta
}
