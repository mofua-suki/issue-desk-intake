package ai

import (
	"context"
	"errors"
)

// Availability is safe to expose; provider output and credential paths never enter it.
type Availability struct {
	Provider string `json:"provider"`
	Ready    bool   `json:"ready"`
	Reason   string `json:"reason"`
}

func (r *Runner) Status(ctx context.Context, provider, cwd string) Availability {
	status := Availability{Provider: provider, Reason: "unavailable"}
	run := r.Execute
	if run == nil {
		run = Run
	}
	var err error
	switch provider {
	case "codex":
		exe := r.Codex
		if exe == "" {
			exe = "codex"
		}
		err = r.codexReady(ctx, run, exe, cwd)
	case "claude":
		exe := r.Claude
		if exe == "" {
			exe = "claude"
		}
		err = r.claudeReady(ctx, run, exe, cwd)
	case "antigravity":
		if r.Antigravity == "" {
			return status
		}
		lock, lockErr := r.lockAntigravity(ctx, 0)
		if errors.Is(lockErr, errAntigravityInUse) {
			status.Reason = "busy"
			return status
		}
		if lockErr != nil {
			return status
		}
		defer lock.Close()
		err = r.antigravityReady(ctx, run, cwd)
	default:
		return status
	}
	if err != nil {
		status.Reason = "authentication"
		return status
	}
	status.Ready, status.Reason = true, "ready"
	return status
}
