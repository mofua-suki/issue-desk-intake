package startup

import (
	"context"

	"issue-desk-intake/server/internal/screenapi"
)

// Refresh outside the request path. Busy means a call owns the shared
// credentials, so leave the previous observation available to the screen.
func (a *App) refreshConsultationAntigravity(ctx context.Context) error {
	config := a.CurrentConfig()
	status := a.Runner.Status(ctx, "antigravity", config.RuntimeDir)
	if ctx.Err() != nil || status.Reason == "busy" {
		return ctx.Err()
	}
	a.mu.Lock()
	a.antigravityStatus = &status
	a.mu.Unlock()
	return nil
}

func (a *App) consultationAntigravityRow() screenapi.Object {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.Config.Antigravity == "" {
		return nil
	}
	row := screenapi.Object{"id": "antigravity", "name": "Antigravity", "ready": nil, "reason": "受付用Antigravityの契約認証を確認しています。"}
	if status := a.antigravityStatus; status != nil {
		row["ready"], row["reason"] = status.Ready, ""
		if !status.Ready {
			row["reason"] = "受付用Antigravityの契約認証を確認できません。"
		}
	}
	return row
}
