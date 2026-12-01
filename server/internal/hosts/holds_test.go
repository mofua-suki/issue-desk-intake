package hosts

import (
	"testing"
	"time"
)

func TestIntakeHoldScopeSeparatesFreshV2ProviderHolds(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	fresh := now.Add(-time.Minute)
	stale := now.Add(-WorkerHeartbeatFreshness)
	future := now.Add(time.Second)
	agyLimit := map[string]any{
		"reasons": []any{
			map[string]any{
				"kind":      "usage_limit",
				"since":     "2026-11-29T11:50:00Z",
				"until":     "2026-11-29T13:00:00Z",
				"detail":    "Antigravity 上限",
				"provider":  "antigravity",
				"source":    "worker",
				"limitKind": "five_hour",
			},
		},
	}
	v2 := map[string]any{"intakeHoldVersion": float64(IntakeHoldVersion)}

	// Legacy worker without intakeHoldVersion=2 keeps host-wide hold behavior.
	if ProviderHoldSupported(map[string]any{}, fresh, now) {
		t.Fatal("legacy worker reported provider hold support")
	}
	if !HostWideIntakeHold(agyLimit, map[string]any{}, fresh, now) {
		t.Fatal("legacy worker usage_limit must remain host-wide")
	}
	if !ProviderIntakeHeld(agyLimit, map[string]any{}, fresh, now, "codex") {
		t.Fatal("legacy worker usage_limit must block codex as host-wide")
	}

	// Stale or future heartbeats do not enable per-provider separation.
	for _, beat := range []time.Time{stale, future, {}} {
		if ProviderHoldSupported(v2, beat, now) {
			t.Fatalf("unexpected provider hold support for heartbeat=%v", beat)
		}
		if !HostWideIntakeHold(agyLimit, v2, beat, now) {
			t.Fatalf("non-fresh heartbeat=%v must fall back to host-wide hold", beat)
		}
	}

	// Fresh v2 worker isolates antigravity usage_limit from codex and claude.
	if !ProviderHoldSupported(v2, fresh, now) {
		t.Fatal("fresh v2 worker must support provider holds")
	}
	if HostWideIntakeHold(agyLimit, v2, fresh, now) {
		t.Fatal("antigravity usage_limit should not be host-wide on fresh v2 worker")
	}
	if !ProviderIntakeHeld(agyLimit, v2, fresh, now, "antigravity") {
		t.Fatal("antigravity must be held")
	}
	if ProviderIntakeHeld(agyLimit, v2, fresh, now, "codex") || ProviderIntakeHeld(agyLimit, v2, fresh, now, "claude") {
		t.Fatal("codex and claude must remain unheld while only antigravity is held")
	}

	// auth_unavailable on antigravity is also scoped to antigravity.
	authHold := map[string]any{
		"reasons": []any{
			map[string]any{
				"kind":     "auth_unavailable",
				"since":    "2026-11-29T11:55:00Z",
				"detail":   "ログイン切れ",
				"provider": "antigravity",
			},
		},
	}
	if HostWideIntakeHold(authHold, v2, fresh, now) || !ProviderIntakeHeld(authHold, v2, fresh, now, "antigravity") || ProviderIntakeHeld(authHold, v2, fresh, now, "codex") {
		t.Fatal("auth_unavailable should hold only the reported provider")
	}

	// Mixed host-wide and provider holds block the whole host.
	mixed := map[string]any{
		"reasons": []any{
			map[string]any{
				"kind":   "environment_hold",
				"since":  "2026-11-29T11:55:00Z",
				"detail": "権限異常",
			},
			map[string]any{
				"kind":      "usage_limit",
				"since":     "2026-11-29T11:50:00Z",
				"until":     "2026-11-29T13:00:00Z",
				"detail":    "Antigravity 上限",
				"provider":  "antigravity",
				"source":    "worker",
				"limitKind": "five_hour",
			},
		},
	}
	if !HostWideIntakeHold(mixed, v2, fresh, now) || !ProviderIntakeHeld(mixed, v2, fresh, now, "codex") {
		t.Fatal("host-wide reason must block all providers even on fresh v2 worker")
	}
}

func TestValidateAcceptsAuthUnavailableAndAntigravityCLIVersion(t *testing.T) {
	body := map[string]any{
		"ready": true,
		"cliVersions": []any{
			map[string]any{"cli": "codex", "current": "0.160.1", "expected": "0.160.1", "at": float64(1700000000000)},
			map[string]any{"cli": "claude", "current": "2.1.0", "expected": "2.1.0", "at": float64(1700000000000)},
			map[string]any{"cli": "antigravity", "current": "1.2.9", "expected": "1.2.9", "at": float64(1700000000000)},
		},
		"intakeHold": map[string]any{
			"reasons": []any{
				map[string]any{
					"kind":     "auth_unavailable",
					"since":    "2026-11-29T11:55:00Z",
					"detail":   "OAuth 期限切れ",
					"provider": "antigravity",
				},
			},
		},
	}
	if _, err := Validate(body); err != nil {
		t.Fatalf("valid auth_unavailable and antigravity cliVersion rejected: %v", err)
	}
	// Missing provider or extra field on auth_unavailable must be rejected.
	badAuth := map[string]any{
		"ready": true,
		"intakeHold": map[string]any{
			"reasons": []any{
				map[string]any{
					"kind":   "auth_unavailable",
					"since":  "2026-11-29T11:55:00Z",
					"detail": "missing provider",
				},
			},
		},
	}
	if _, err := Validate(badAuth); err == nil {
		t.Fatal("auth_unavailable without provider accepted")
	}
	// Duplicate or unknown CLI names must still be rejected.
	if ValidCLIVersions([]any{
		map[string]any{"cli": "antigravity", "current": "1.2.9", "expected": "1.2.9", "at": float64(1700000000000)},
		map[string]any{"cli": "antigravity", "current": "1.2.9", "expected": "1.2.9", "at": float64(1700000000000)},
	}) {
		t.Fatal("duplicate antigravity cliVersion accepted")
	}
	if ValidCLIVersions([]any{
		map[string]any{"cli": "unknown", "current": "1.0.0", "expected": "1.0.0", "at": float64(1700000000000)},
	}) {
		t.Fatal("unknown cliVersion accepted")
	}
}
