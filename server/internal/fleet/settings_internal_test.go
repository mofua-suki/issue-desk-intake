package fleet

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"os"
	"testing"

	"issue-desk-intake/server/internal/store"
)

// 各PCへ配る設定とその版には、受付の内部状態（依頼の追跡の記録・有事の期限・自動復旧・異常の原因）を
// 含めない。各PCは読まず、全Workerへ毎回数百KB〜2MBずつ配り、更新のたびに取り直させていたため。
func TestSettingsOmitIssueTrackingRecords(t *testing.T) {
	dsn := os.Getenv("ISSUE_DESK_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("ISSUE_DESK_TEST_POSTGRES_DSN未設定のためPostgreSQLを使うテストを省略")
	}
	ctx := context.Background()
	admin, err := store.OpenPostgres(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	suffix := make([]byte, 8)
	if _, err = rand.Read(suffix); err != nil {
		t.Fatal(err)
	}
	schema := "fleet_settings_" + hex.EncodeToString(suffix)
	if _, err = admin.ExecContext(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	db, err := store.OpenPostgres(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		db.Close()
		admin.ExecContext(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
		admin.Close()
	})
	if _, err = store.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	s := &Service{DB: db}
	if _, err = db.Exec(`INSERT INTO settings(key,value,updated_by) VALUES('providerDisable.codex','{"until":"x"}','test')`); err != nil {
		t.Fatal(err)
	}
	before, version, err := s.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"issue-tracking:abc", "incident-deadline", "job-recovery", "incident-causes"} {
		if _, err = db.Exec(`INSERT INTO settings(key,value,updated_by) VALUES($1,'{"state":"x"}','internal')`, key); err != nil {
			t.Fatal(err)
		}
	}
	after, changed, err := s.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, tracking := after["issue-tracking:abc"]
	_, deadline := after["incident-deadline"]
	_, recovery := after["job-recovery"]
	_, causes := after["incident-causes"]
	if tracking || deadline || recovery || causes || after["providerDisable.codex"] == nil || len(after) != len(before) || changed != version {
		t.Fatalf("settings=%v version %s -> %s", after, version, changed)
	}
}
