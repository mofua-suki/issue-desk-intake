package jobs

import (
	"context"
	"encoding/json"
	"issue-desk-intake/server/internal/fleet"
	"testing"
	"time"
)

// A Worker sends a heartbeat every 3 minutes and polls for work at other times,
// so the previous heartbeat is usually over a minute old when it asks.
func TestPostgresDispatchAcceptsHeartbeatWithinWorkerInterval(t *testing.T) {
	for _, tc := range []struct {
		name   string
		age    time.Duration
		leased bool
	}{{"just sent", 0, true}, {"one interval old", 3 * time.Minute, true}, {"missed two intervals", 6*time.Minute + time.Second, false}} {
		t.Run(tc.name, func(t *testing.T) {
			db, ctx := testPostgres(t)
			at := time.Now()
			if _, err := db.ExecContext(ctx, `INSERT INTO hosts(host,ready,heartbeat_at,capacity)VALUES('nas',true,$1,1)`, at.Add(-tc.age)); err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecContext(ctx, `INSERT INTO jobs(id,repo,issue,status)VALUES(1,'owner/repo',1,'queued')`); err != nil {
				t.Fatal(err)
			}
			var raw map[string]any
			_ = json.Unmarshal([]byte(`{"pollSeconds":300,"hosts":{"nas":{"maxImplementations":1,"repositories":{"owner/repo":{"rank":1}}}},"repositories":{}}`), &raw)
			a, err := fleet.NormalizeAssignments(raw)
			if err != nil {
				t.Fatal(err)
			}
			s, _ := New(db, Options{Now: func() time.Time { return at }})
			job, _, err := s.Next(ctx, "nas", 1, a)
			if err != nil || (job != nil) != tc.leased {
				t.Fatalf("job=%v err=%v", job, err)
			}
		})
	}
}

// Work stays with its owner while the owner still reports within the window,
// instead of moving to another host and resetting the worktree there.
func TestContinuationStaysWithRecentlyReportingOwner(t *testing.T) {
	at := time.Now()
	mark := map[string]any{"pending": true, "generation": float64(0), "host": "owner", "at": at.Add(-time.Minute).Format(time.RFC3339Nano)}
	job := &Job{View: map[string]any{"continuation": mark}, Repo: "owner/repo"}
	a := &fleet.Assignments{Implementers: map[string][]string{"owner/repo": {"owner", "other"}}}
	for _, tc := range []struct {
		age     time.Duration
		permits bool
		reason  string
	}{{3 * time.Minute, false, ""}, {6 * time.Minute, true, "stale"}} {
		states := map[string]hostState{"owner": {Host: "owner", Ready: true, Heartbeat: at.Add(-tc.age)}}
		_, permits, reason := continuationDecision(job, "other", states, a, at, time.Hour, func(hostState) string { return "" })
		if permits != tc.permits || reason != tc.reason {
			t.Fatalf("age=%v permits=%v reason=%q", tc.age, permits, reason)
		}
	}
}

func TestAvailableSlotsSeparatesFreshV2ProviderHoldFromHostHold(t *testing.T) {
	at := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	var raw map[string]any
	_ = json.Unmarshal([]byte(`{"pollSeconds":300,"hosts":{"pc":{"maxImplementations":2,"repositories":{"owner/repo":{"rank":1}}}},"repositories":{}}`), &raw)
	a, err := fleet.NormalizeAssignments(raw)
	if err != nil {
		t.Fatal(err)
	}
	agyLimit := map[string]any{
		"reasons": []any{
			map[string]any{
				"kind":      "usage_limit",
				"since":     "2026-11-29T11:50:00Z",
				"until":     "2026-11-29T13:00:00Z",
				"detail":    "agy limit",
				"provider":  "antigravity",
				"source":    "worker",
				"limitKind": "five_hour",
			},
		},
	}
	hostHold := map[string]any{
		"reasons": []any{
			map[string]any{
				"kind":   "environment_hold",
				"since":  "2026-11-29T11:50:00Z",
				"detail": "env",
			},
		},
	}
	fresh := at.Add(-time.Minute)
	v2 := map[string]any{"intakeHoldVersion": float64(2), "providers": []any{"codex", "claude", "antigravity"}}
	if slots := availableSlots("pc", "owner/repo", map[string]hostState{"pc": {Host: "pc", Ready: true, Heartbeat: fresh, Capacity: 2, Capabilities: v2, Hold: agyLimit}}, nil, a, at); slots != 2 {
		t.Fatalf("fresh v2 antigravity hold blocked slots: got %d, want 2", slots)
	}
	if slots := availableSlots("pc", "owner/repo", map[string]hostState{"pc": {Host: "pc", Ready: true, Heartbeat: fresh, Capacity: 2, Capabilities: v2, Hold: hostHold}}, nil, a, at); slots != 0 {
		t.Fatalf("host-wide hold left slots open: got %d, want 0", slots)
	}
	if slots := availableSlots("pc", "owner/repo", map[string]hostState{"pc": {Host: "pc", Ready: true, Heartbeat: fresh, Capacity: 2, Capabilities: map[string]any{"providers": []any{"codex", "antigravity"}}, Hold: agyLimit}}, nil, a, at); slots != 0 {
		t.Fatalf("legacy worker hold left slots open: got %d, want 0", slots)
	}
	if slots := availableSlots("pc", "owner/repo", map[string]hostState{"pc": {Host: "pc", Ready: true, Heartbeat: at.Add(-heartbeatFreshness), Capacity: 2, Capabilities: v2, Hold: agyLimit}}, nil, a, at); slots != 0 {
		t.Fatalf("stale v2 worker left slots open: got %d, want 0", slots)
	}
}

func TestEffectiveJobProviderResolvesDefaultsAndDisableSwitch(t *testing.T) {
	strPtr := func(s string) *string { return &s }
	doc := &fleet.Document{
		Version:  1,
		Defaults: map[string]any{"provider": "claude"},
		Hosts: map[string]map[string]any{
			"pc": {
				"repositories": []any{
					map[string]any{"name": "owner/repo-claude", "provider": "claude"},
					map[string]any{"name": "owner/repo-codex", "provider": "codex"},
					map[string]any{"name": "owner/repo-default"},
				},
			},
			"host-override": {
				"provider": "codex",
				"repositories": []any{
					map[string]any{"name": "owner/repo-default"},
				},
			},
		},
	}

	// Explicit job provider wins over defaults.
	if got := effectiveJobProvider(&Job{Repo: "owner/repo-claude", Provider: strPtr("codex")}, "pc", doc, nil); got != "codex" {
		t.Fatalf("explicit provider: got %q, want codex", got)
	}
	// Empty job provider falls back to repository default, then host/global default, then codex.
	if got := effectiveJobProvider(&Job{Repo: "owner/repo-codex"}, "pc", doc, nil); got != "codex" {
		t.Fatalf("repo default codex: got %q, want codex", got)
	}
	if got := effectiveJobProvider(&Job{Repo: "owner/repo-claude"}, "pc", doc, nil); got != "claude" {
		t.Fatalf("repo default claude: got %q, want claude", got)
	}
	if got := effectiveJobProvider(&Job{Repo: "owner/repo-default"}, "pc", doc, nil); got != "claude" {
		t.Fatalf("global default claude: got %q, want claude", got)
	}
	if got := effectiveJobProvider(&Job{Repo: "owner/repo-default"}, "host-override", doc, nil); got != "codex" {
		t.Fatalf("host override default codex: got %q, want codex", got)
	}
	if got := effectiveJobProvider(&Job{Repo: "owner/repo-default"}, "pc", nil, nil); got != "codex" {
		t.Fatalf("nil doc fallback: got %q, want codex", got)
	}

	// Active providerDisable switches codex <-> claude, including for defaults.
	if got := effectiveJobProvider(&Job{Repo: "owner/repo-default", Provider: strPtr("codex")}, "pc", doc, map[string]bool{"codex": true}); got != "claude" {
		t.Fatalf("codex disabled switch: got %q, want claude", got)
	}
	if got := effectiveJobProvider(&Job{Repo: "owner/repo-default", Provider: strPtr("claude")}, "pc", doc, map[string]bool{"claude": true}); got != "codex" {
		t.Fatalf("claude disabled switch: got %q, want codex", got)
	}
	if got := effectiveJobProvider(&Job{Repo: "owner/repo-claude"}, "pc", doc, map[string]bool{"claude": true}); got != "codex" {
		t.Fatalf("repo default claude switched on disable: got %q, want codex", got)
	}
	if got := effectiveJobProvider(&Job{Repo: "owner/repo-default"}, "pc", doc, map[string]bool{"claude": true}); got != "codex" {
		t.Fatalf("global default claude switched on disable: got %q, want codex", got)
	}
	// Antigravity disable does not switch to codex/claude for dispatch.
	if got := effectiveJobProvider(&Job{Repo: "owner/repo-default", Provider: strPtr("antigravity")}, "pc", doc, map[string]bool{"antigravity": true}); got != "antigravity" {
		t.Fatalf("antigravity disabled stayed antigravity: got %q, want antigravity", got)
	}
}

func TestDispatchEligibilityUsesPerProviderHoldScopeOnly(t *testing.T) {
	at := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	fresh := at.Add(-time.Minute)
	stale := at.Add(-heartbeatFreshness)
	var raw map[string]any
	_ = json.Unmarshal([]byte(`{"pollSeconds":300,"hosts":{"owner":{"maxImplementations":2,"repositories":{"owner/repo":{"rank":1}}},"other":{"maxImplementations":2,"repositories":{"owner/repo":{"rank":2}}}},"repositories":{}}`), &raw)
	a, err := fleet.NormalizeAssignments(raw)
	if err != nil {
		t.Fatal(err)
	}
	codexProvider := "codex"
	agyProvider := "antigravity"
	agyHold := map[string]any{
		"reasons": []any{
			map[string]any{
				"kind":      "usage_limit",
				"since":     "2026-11-29T11:50:00Z",
				"until":     "2026-11-29T13:00:00Z",
				"detail":    "agy limit",
				"provider":  "antigravity",
				"source":    "worker",
				"limitKind": "five_hour",
			},
		},
	}
	envHold := map[string]any{
		"reasons": []any{
			map[string]any{
				"kind":   "environment_hold",
				"since":  "2026-11-29T11:50:00Z",
				"detail": "env",
			},
		},
	}
	v2Caps := map[string]any{"intakeHoldVersion": float64(2), "providers": []any{"codex", "claude", "antigravity"}}
	legacyCaps := map[string]any{"providers": []any{"codex", "claude", "antigravity"}}
	mark := map[string]any{"pending": true, "generation": float64(0), "host": "owner", "at": at.Add(-5 * time.Minute).Format(time.RFC3339Nano)}
	codexJob := &Job{ID: 1, Repo: "owner/repo", Provider: &codexProvider, View: map[string]any{"continuation": mark}}
	agyJob := &Job{ID: 2, Repo: "owner/repo", Provider: &agyProvider, View: map[string]any{"continuation": mark}}

	newEligibility := func(host string, states map[string]hostState) dispatchEligibility {
		return dispatchEligibility{
			ctx:      context.Background(),
			host:     host,
			capacity: 2,
			states:   states,
			a:        a,
			at:       at,
			drain:    time.Hour,
			explicit: map[int64]bool{1: true, 2: true},
		}
	}

	// Legacy worker with hold keeps 20m continuation grace and does not record provider_hold skip.
	legacyStates := map[string]hostState{
		"owner": {Host: "owner", Ready: true, Heartbeat: fresh, Capacity: 2, Capabilities: legacyCaps, Hold: agyHold},
		"other": {Host: "other", Ready: true, Heartbeat: fresh, Capacity: 2, Capabilities: v2Caps},
	}
	if decision, err := newEligibility("other", legacyStates).checkWithOverlap(codexJob, false, false); err != nil || decision.ready || decision.skip["reason"] != "preference" {
		t.Fatalf("legacy owner lost continuation grace: %+v err=%v", decision, err)
	}
	if decision, err := newEligibility("owner", legacyStates).checkWithOverlap(codexJob, false, false); err != nil || decision.ready || decision.skip != nil {
		t.Fatalf("legacy held owner recorded unexpected skip: %+v err=%v", decision, err)
	}

	// Fresh v2 worker with host-wide environment_hold keeps 20m continuation grace and does not record provider_hold skip.
	envStates := map[string]hostState{
		"owner": {Host: "owner", Ready: true, Heartbeat: fresh, Capacity: 2, Capabilities: v2Caps, Hold: envHold},
		"other": {Host: "other", Ready: true, Heartbeat: fresh, Capacity: 2, Capabilities: v2Caps},
	}
	if decision, err := newEligibility("other", envStates).checkWithOverlap(codexJob, false, false); err != nil || decision.ready || decision.skip["reason"] != "preference" {
		t.Fatalf("environment_hold owner lost continuation grace: %+v err=%v", decision, err)
	}
	if decision, err := newEligibility("owner", envStates).checkWithOverlap(codexJob, false, false); err != nil || decision.ready || decision.skip != nil {
		t.Fatalf("environment_hold owner recorded unexpected skip: %+v err=%v", decision, err)
	}

	// Stale v2 worker with hold falls through to stale continuation reason, not provider_hold.
	staleStates := map[string]hostState{
		"owner": {Host: "owner", Ready: true, Heartbeat: stale, Capacity: 2, Capabilities: v2Caps, Hold: agyHold},
		"other": {Host: "other", Ready: true, Heartbeat: fresh, Capacity: 2, Capabilities: v2Caps},
	}
	staleElig := newEligibility("other", staleStates)
	if _, permits, reason := continuationDecision(agyJob, "other", staleStates, a, at, time.Hour, func(s hostState) string { return staleElig.compatible(agyJob, nil, s) }); !permits || reason != "stale" {
		t.Fatalf("stale v2 owner continuation reason: permits=%v reason=%q", permits, reason)
	}
	if decision, err := newEligibility("owner", staleStates).checkWithOverlap(agyJob, false, false); err != nil || decision.ready || decision.skip != nil {
		t.Fatalf("stale v2 held owner recorded unexpected skip: %+v err=%v", decision, err)
	}

	// Fresh v2 worker with antigravity-only hold moves antigravity with provider_hold while keeping codex grace.
	v2AgyStates := map[string]hostState{
		"owner": {Host: "owner", Ready: true, Heartbeat: fresh, Capacity: 2, Capabilities: v2Caps, Hold: agyHold},
		"other": {Host: "other", Ready: true, Heartbeat: fresh, Capacity: 2, Capabilities: v2Caps},
	}
	v2AgyElig := newEligibility("other", v2AgyStates)
	if _, permits, reason := continuationDecision(agyJob, "other", v2AgyStates, a, at, time.Hour, func(s hostState) string { return v2AgyElig.compatible(agyJob, nil, s) }); !permits || reason != "provider_hold" {
		t.Fatalf("v2 antigravity hold continuation move: permits=%v reason=%q", permits, reason)
	}
	if decision, err := newEligibility("other", v2AgyStates).checkWithOverlap(codexJob, false, false); err != nil || decision.ready || decision.skip["reason"] != "preference" {
		t.Fatalf("v2 antigravity hold should keep codex continuation grace: %+v err=%v", decision, err)
	}
}
