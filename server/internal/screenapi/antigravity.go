package screenapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"issue-desk-intake/server/internal/fleet"
	"issue-desk-intake/server/internal/hosts"
	"issue-desk-intake/server/internal/models"
)

// antigravityProvider reports the overall state and the state for each project's implementers.
func (s *Service) antigravityProvider(ctx context.Context, c Object) Object {
	assignments := fleet.Object(fleet.Clone(c["assignments"]))
	implementers := fleet.Object(assignments["implementers"])
	roles := fleet.Object(assignments["hostRoles"])
	provider := antigravityProviderState(nil)
	provider["id"] = "antigravity"
	provider["name"] = "Antigravity"
	if s.o.Postgres == nil {
		return provider
	}
	now := s.o.Now()
	disabled, disableErr := s.antigravityDisabled(ctx, now)
	if disableErr != nil {
		return provider
	}
	if disabled {
		for key, value := range antigravityDisabledState() {
			provider[key] = value
		}
		projects := Object{}
		for _, raw := range fleet.Items(c["repositories"]) {
			repo := fleet.Text(fleet.Object(raw)["name"])
			if repo != "" {
				projects[repo] = antigravityDisabledState()
			}
		}
		provider["byProject"] = projects
		return provider
	}
	if assignments == nil || implementers == nil {
		return provider
	}

	candidates := map[string]bool{}
	byProject := map[string]map[string]bool{}
	for _, raw := range fleet.Items(c["repositories"]) {
		repo := fleet.Text(fleet.Object(raw)["name"])
		assigned := map[string]bool{}
		for _, host := range fleet.Strings(implementers[repo]) {
			if roles[host] != "test-only" {
				assigned[host] = true
				candidates[host] = true
			}
		}
		byProject[repo] = assigned
	}

	rows, err := s.o.Postgres.QueryContext(ctx, `SELECT host, heartbeat_at, ready, capabilities, drain, intake_hold FROM hosts`)
	if err != nil {
		return provider
	}
	defer rows.Close()
	known := map[string]antigravityHost{}
	for rows.Next() {
		var host string
		var at time.Time
		var ready bool
		var capability, drain, hold []byte
		if rows.Scan(&host, &at, &ready, &capability, &drain, &hold) != nil {
			return provider
		}
		if !candidates[host] || at.IsZero() || at.After(now) {
			continue
		}
		var mark map[string]any
		if len(drain) > 0 && json.Unmarshal(drain, &mark) != nil {
			continue
		}
		var paused map[string]any
		if len(hold) > 0 && json.Unmarshal(hold, &paused) != nil {
			continue
		}
		if !ready || now.Sub(at) >= hosts.WorkerHeartbeatFreshness || hosts.ActiveDrain(mark, now, hosts.DefaultDuration()) != nil {
			known[host] = antigravityHost{}
			continue
		}
		var data map[string]any
		if json.Unmarshal(capability, &data) != nil {
			if len(fleet.List(paused["reasons"])) != 0 {
				known[host] = antigravityHost{}
			}
			continue
		}
		if hosts.ProviderIntakeHeld(paused, data, at, now, "antigravity") {
			known[host] = antigravityHost{}
			continue
		}
		values, ok := data["providers"].([]any)
		if !ok {
			continue
		}
		valid, found := true, false
		for _, value := range values {
			name, ok := value.(string)
			if !ok || name == "" {
				valid = false
				break
			}
			if name == "antigravity" {
				found = true
			}
		}
		if valid {
			repos, _ := data["repositories"].([]any)
			known[host] = antigravityHost{ready: found, repos: repos}
		}
	}
	if rows.Err() != nil {
		return provider
	}

	projects := Object{}
	var overall any = false
	for repo, assigned := range byProject {
		state := antigravityAvailability(repo, assigned, known)
		projects[repo] = antigravityProviderState(state)
		if overall != true && state != false {
			overall = state
		}
	}
	for key, value := range antigravityProviderState(overall) {
		provider[key] = value
	}
	provider["byProject"] = projects
	return provider
}

type antigravityHost struct {
	ready bool
	repos []any
}

func (h antigravityHost) supports(repo string) bool {
	if !h.ready {
		return false
	}
	if h.repos == nil {
		return true
	}
	for _, configured := range h.repos {
		if strings.EqualFold(fleet.Text(configured), repo) {
			return true
		}
	}
	return false
}

func antigravityAvailability(repo string, candidates map[string]bool, known map[string]antigravityHost) any {
	unknown := false
	for host := range candidates {
		state, reported := known[host]
		if state.supports(repo) {
			return true
		}
		unknown = unknown || !reported
	}
	if unknown {
		return nil
	}
	return false
}

func (s *Service) antigravityDisabled(ctx context.Context, now time.Time) (bool, error) {
	var raw []byte
	var expires sql.NullTime
	err := s.o.Postgres.QueryRowContext(ctx, `SELECT value, expires_at FROM settings WHERE key='providerDisable.antigravity'`).Scan(&raw, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	_, active := models.ActiveDisableEntry(raw, expires, now)
	return active, nil
}

func antigravityDisabledState() Object {
	return Object{"ready": false, "disabled": true, "reason": "Antigravityは一時無効です。"}
}

func antigravityProviderState(ready any) Object {
	switch ready {
	case true:
		return Object{"ready": true, "reason": ""}
	case false:
		return Object{"ready": false, "reason": "実行可能な担当PCがないか、Antigravityに対応していません。"}
	default:
		return Object{"ready": nil, "reason": "担当PCの能力を確認できません。"}
	}
}
