package hosts

import (
	"time"

	"issue-desk-intake/server/internal/fleet"
)

// IntakeHoldVersion is the capabilities.intakeHoldVersion value reported by
// workers that separate per-provider holds from host-wide holds.
const IntakeHoldVersion = 2

// ProviderHoldSupported reports whether the host's fresh heartbeat opts into
// distinguishing per-provider intake holds from host-wide holds.
func ProviderHoldSupported(capabilities map[string]any, heartbeat, at time.Time) bool {
	return fleet.Number(capabilities["intakeHoldVersion"]) == IntakeHoldVersion &&
		!heartbeat.IsZero() && !heartbeat.After(at) &&
		at.Sub(heartbeat) < WorkerHeartbeatFreshness
}

// IntakeHoldScope classifies intakeHold reasons into a host-wide hold flag and
// per-provider hold set. Legacy workers and stale heartbeats treat any reason
// as a host-wide hold.
func IntakeHoldScope(hold, capabilities map[string]any, heartbeat, at time.Time) (bool, map[string]bool) {
	reasons := fleet.List(hold["reasons"])
	if len(reasons) == 0 {
		return false, nil
	}
	if !ProviderHoldSupported(capabilities, heartbeat, at) {
		return true, nil
	}
	hostHeld := false
	providers := map[string]bool{}
	for _, raw := range reasons {
		row := fleet.Object(raw)
		kind := fleet.Text(row["kind"])
		provider := fleet.Text(row["provider"])
		if (kind == "usage_limit" || kind == "auth_unavailable") && oneOf(provider, "codex", "claude", "antigravity") {
			providers[provider] = true
			continue
		}
		hostHeld = true
	}
	return hostHeld, providers
}

// HostWideIntakeHold reports whether intakeHold blocks all providers on the host.
func HostWideIntakeHold(hold, capabilities map[string]any, heartbeat, at time.Time) bool {
	hostHeld, _ := IntakeHoldScope(hold, capabilities, heartbeat, at)
	return hostHeld
}

// ProviderIntakeHeld reports whether provider is blocked by the host's intakeHold.
func ProviderIntakeHeld(hold, capabilities map[string]any, heartbeat, at time.Time, provider string) bool {
	hostHeld, providers := IntakeHoldScope(hold, capabilities, heartbeat, at)
	return hostHeld || providers[provider]
}
