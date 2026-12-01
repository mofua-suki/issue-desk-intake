package startup

import (
	"context"
	"path/filepath"
	"testing"

	"issue-desk-intake/server/internal/fleet"
)

func TestSharedReturnsBaseConfigWhenAssignmentsUnreadable(t *testing.T) {
	c := &Config{Values: map[string]any{"workerId": "nas", "gitUser": "user", "assignments": map[string]any{"hosts": []string{"stale"}}}, RepositoryEntries: []any{map[string]any{"name": "owner/repo"}}}
	source := &fleet.Service{FleetPath: filepath.Join(t.TempDir(), "missing-fleet"), AssignmentsPath: filepath.Join(t.TempDir(), "missing-assignments")}
	value, err := c.Shared(context.Background(), source)
	if err == nil || value["workerId"] != "nas" || value["gitUser"] != "user" || len(fleet.Items(value["repositories"])) != 1 || value["assignments"] != nil {
		t.Fatalf("value=%v err=%v", value, err)
	}
}
