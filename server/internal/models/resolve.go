package models

import (
	"context"
	"database/sql"
	"errors"
	"issue-desk-intake/server/internal/contract"
	"issue-desk-intake/server/internal/fleet"
	"issue-desk-intake/server/internal/usage"
	"time"
)

// FilingCheckConfigKey is the model configuration key for the filing usage step.
const FilingCheckConfigKey = usage.FilingCheckStep

// ReviewNotesStep is the model step of the review-note summary. It uses the
// fixed small model (Claude haiku, or its Codex equivalent) at low effort, the
// same model it used before the intake's tier classifier was removed.
const ReviewNotesStep = "reviewNotes"

type Settings struct {
	Tier            string         `json:"tier,omitempty"`
	Provider        string         `json:"provider"`
	Model           string         `json:"model"`
	Effort          string         `json:"effort"`
	ProviderDisable map[string]any `json:"providerDisable,omitempty"`
}
type Service struct {
	DB  *sql.DB
	Now func() time.Time
}

func text(v any, fallback string) string {
	if s := fleet.Text(v); s != "" {
		return s
	}
	return fallback
}
func equivalent(c map[string]any, model, fallback string) string {
	return text(fleet.Object(c["codexEquivalents"])[model], fallback)
}
func provider(d map[string]any) (string, error) {
	value, exists := d["consultationProvider"]
	if !exists || value == nil {
		return "codex", nil
	}
	p, ok := value.(string)
	if !ok || p != "codex" && p != "claude" && p != "antigravity" {
		return "", contract.NewProblem(400, "consultationProvider は codex、claude、antigravity のいずれかです。", "")
	}
	return p, nil
}

func tiers(c map[string]any) map[string]any { return fleet.Object(fleet.Object(c["intake"])["tiers"]) }
func tierSettings(c map[string]any, p, level string) Settings {
	intake := fleet.Object(c["intake"])
	claude := text(intake["claudeModel"], "fable")
	out := Settings{Provider: p, Model: claude, Effort: text(intake["reasoningEffort"], "high")}
	if p == "codex" {
		out.Model = equivalent(c, claude, fleet.Text(c["model"]))
	}
	entry := fleet.Object(tiers(c)[level])
	if p == "antigravity" {
		out.Model = antigravityConsultationModel(level)
		out.Effort = "high"
		if level == "light" {
			out.Effort = "low"
		}
		return out
	}
	model := ""
	if p == "claude" {
		model = fleet.Text(entry["claudeModel"])
	} else {
		model = text(entry["model"], equivalent(c, fleet.Text(entry["claudeModel"]), ""))
	}
	if model != "" {
		out.Model = model
		out.Effort = text(entry["reasoningEffort"], out.Effort)
	}
	return out
}
func antigravityConsultationModel(level string) string {
	if level == "light" {
		return "gemini-3.8-flash-low"
	}
	return "gemini-3.8-flash-high"
}

func TierSettings(c, d map[string]any, level string) (Settings, error) {
	p, e := provider(d)
	if e != nil {
		return Settings{}, e
	}
	return tierSettings(c, p, level), nil
}
func (s *Service) active(ctx context.Context, p string) (map[string]any, error) {
	if s.DB == nil {
		return nil, contract.NewProblem(503, "実行先の設定を読み取れません。", "")
	}
	var raw []byte
	var expires sql.NullTime
	e := s.DB.QueryRowContext(ctx, "SELECT value,expires_at FROM settings WHERE key=$1", "providerDisable."+p).Scan(&raw, &expires)
	if errors.Is(e, sql.ErrNoRows) {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	entry, ok := ActiveDisableEntry(raw, expires, s.now())
	if !ok {
		return nil, nil
	}
	entry["source"] = "settings"
	return entry, nil
}
func (s *Service) Resolve(ctx context.Context, c, d map[string]any, step string) (Settings, error) {
	p, e := provider(d)
	if e != nil {
		return Settings{}, e
	}
	level := text(fleet.Object(d["tier"])["level"], "heavy")
	if tiers(c) == nil {
		level = "fixed"
	}
	if step == "project" && tiers(c) != nil {
		level = "heavy"
	}
	base, claude, e := stepSettings(c, d, p, level, step)
	if e != nil {
		return Settings{}, e
	}
	if step == "review" && text(fleet.Object(c["review"])["provider"], "opposite") != "opposite" {
		disable, err := s.active(ctx, base.Provider)
		if err != nil {
			return Settings{}, err
		}
		if disable != nil {
			return Settings{}, contract.NewProblem(503, "指定されたレビュー担当は無効です。", "")
		}
		return base, nil
	}
	resolved, err := s.avoidDisabledProvider(ctx, c, d, base, claude, level, step)
	if err != nil || step != "review" || resolved.Provider == base.Provider {
		return resolved, err
	}
	review := fleet.Object(fleet.Clone(fleet.Object(c["review"])))
	if review == nil {
		review = map[string]any{}
	}
	review["provider"] = resolved.Provider
	config := make(map[string]any, len(c))
	for key, value := range c {
		config[key] = value
	}
	config["review"] = review
	updated, _, err := reviewSettings(config, d)
	if err != nil {
		return Settings{}, err
	}
	updated.ProviderDisable = resolved.ProviderDisable
	return updated, nil
}

// stepSettings chooses the settings of the step from the configuration, and
// the Claude model to use when the provider is switched.
func stepSettings(c, d map[string]any, p, level, step string) (Settings, string, error) {
	var e error
	base := tierSettings(c, p, level)
	if level == "light" || level == "standard" || level == "heavy" {
		base.Tier = level
	}
	claude := text(fleet.Object(tiers(c)[level])["claudeModel"], text(fleet.Object(c["intake"])["claudeModel"], "fable"))
	switch step {
	case "intake", "close", "project", "proxy":
	case FilingCheckConfigKey:
		entry := fleet.Object(tiers(c)[step])
		candidate := tierSettings(c, p, step)
		if entry != nil && (p == "claude" && fleet.Text(entry["claudeModel"]) != "" || p == "codex" && text(entry["model"], equivalent(c, fleet.Text(entry["claudeModel"]), "")) != "") {
			base = candidate
			claude = text(entry["claudeModel"], claude)
		}
	case ReviewNotesStep:
		claude = "haiku"
		base = Settings{Provider: p, Model: claude, Effort: "low"}
		switch p {
		case "codex":
			base.Model = equivalent(c, claude, "gpt-6-luna")
		case "antigravity":
			base.Model = antigravityConsultationModel("light")
		}
	case "priority":
		base = Settings{Provider: p, Model: "gpt-6-luna", Effort: "medium"}
		claude = "haiku"
		switch p {
		case "claude":
			base.Model = claude
		case "antigravity":
			base.Model, base.Effort = antigravityConsultationModel("light"), "low"
		}
	case "implementation", "repair":
		base, e = ImplementationSettings(c, text(d["provider"], "codex"), fleet.Text(fleet.Object(d["implementationTier"])["level"]))
		if e != nil {
			return Settings{}, "", e
		}
		claude = text(c["claudeModel"], "opus")
	case "review":
		base, claude, e = reviewSettings(c, d)
		if e != nil {
			return Settings{}, "", e
		}
	default:
		return Settings{}, "", contract.NewProblem(400, "工程が不正です。", "")
	}
	return base, claude, nil
}

// reviewSettings chooses the reviewer opposite to the saved implementation provider.
func reviewSettings(c, d map[string]any) (Settings, string, error) {
	saved := fleet.Object(d["executionSettings"])
	if d["executionSettings"] != nil && saved == nil {
		return Settings{}, "", contract.NewProblem(409, "保存された実装の実行設定が不正です。", "")
	}
	if nested := saved["implementation"]; nested != nil {
		entry := fleet.Object(nested)
		if entry == nil || (entry["provider"] != nil && saved["provider"] != nil && (fleet.Text(entry["provider"]) == "" || fleet.Text(saved["provider"]) == "" || fleet.Text(entry["provider"]) != fleet.Text(saved["provider"]))) {
			return Settings{}, "", contract.NewProblem(409, "保存された実装の実行設定が不正です。", "")
		}
		if entry["provider"] != nil {
			saved = entry
		}
	}
	if saved["provider"] != nil && saved["provider"] != "codex" && saved["provider"] != "claude" && saved["provider"] != "antigravity" {
		return Settings{}, "", contract.NewProblem(409, "保存された実装の実行先が不正です。", "")
	}
	if d["provider"] != nil && d["provider"] != "codex" && d["provider"] != "claude" && d["provider"] != "antigravity" {
		return Settings{}, "", contract.NewProblem(409, "保存された実装の実行先が不正です。", "")
	}
	implementation := fleet.Text(saved["provider"])
	legacy := fleet.Text(d["provider"])
	if implementation != "" && legacy != "" && implementation != legacy {
		return Settings{}, "", contract.NewProblem(409, "保存された実装の実行先が食い違っています。", "")
	}
	if implementation == "" {
		implementation = text(d["provider"], "codex")
	}
	if implementation != "codex" && implementation != "claude" && implementation != "antigravity" {
		return Settings{}, "", contract.NewProblem(409, "保存された実装の実行先が不正です。", "")
	}
	p := "claude"
	if implementation == "claude" {
		p = "codex"
	}
	if implementation == "antigravity" {
		p = "codex"
		if fleet.Object(c["review"])["antigravityReviewer"] == "claude" {
			p = "claude"
		}
	}
	review := fleet.Object(c["review"])
	selected := "opposite"
	if value, exists := review["provider"]; exists {
		var ok bool
		selected, ok = value.(string)
		if !ok {
			return Settings{}, "", contract.NewProblem(409, "レビュー担当が不正です。", "")
		}
		if selected == "" {
			selected = "opposite"
		}
	}
	switch selected {
	case "opposite":
	case "codex", "claude":
		p = selected
		if fleet.Text(c[p]) == "" {
			return Settings{}, "", contract.NewProblem(409, "指定されたレビュー担当が設定されていません。", "")
		}
	case "antigravity":
		if implementation == selected {
			return Settings{}, "", contract.NewProblem(409, "Antigravityは実装と独立レビューの両方に指定できません。", "")
		}
		agy := fleet.Object(c["antigravity"])
		model := fleet.Text(agy["model"])
		if fleet.Text(agy["command"]) == "" || fleet.Text(agy["settingsFile"]) == "" || model == "" {
			return Settings{}, "", contract.NewProblem(409, "指定されたレビュー担当が設定されていません。", "")
		}
		return Settings{Provider: selected, Model: model, Effort: text(c["reasoningEffort"], "medium")}, "", nil
	default:
		return Settings{}, "", contract.NewProblem(409, "レビュー担当が不正です。", "")
	}
	claude := text(review["claudeModel"], "opus")
	effort := text(c["reasoningEffort"], "medium")
	level := fleet.Text(fleet.Object(d["implementationTier"])["level"])
	entry := fleet.Object(fleet.Object(review["tiers"])[level])
	claude = text(entry["claudeModel"], claude)
	base := Settings{Provider: p, Model: claude, Effort: text(entry["reasoningEffort"], effort)}
	if p == "codex" {
		base.Model = text(entry["model"], equivalent(c, claude, fleet.Text(c["model"])))
	}
	return base, claude, nil
}

// avoidDisabledProvider switches to an active fallback provider while the chosen one is disabled.
func (s *Service) avoidDisabledProvider(ctx context.Context, c, d map[string]any, base Settings, claude, level, step string) (Settings, error) {
	disable, e := s.active(ctx, base.Provider)
	if e != nil {
		return Settings{}, e
	}
	if disable == nil {
		return base, nil
	}
	from := base.Provider
	if from == "antigravity" {
		other := "codex"
		blocked, err := s.active(ctx, other)
		if err != nil {
			return Settings{}, err
		}
		if blocked != nil {
			other = "claude"
			blocked, err = s.active(ctx, other)
			if err != nil {
				return Settings{}, err
			}
			if blocked != nil {
				return Settings{}, contract.NewProblem(503, "Codex・Claude がともに無効のため、AIを実行しません。", "")
			}
		}
		switch step {
		case "implementation", "repair":
			switched, err := ImplementationSettings(c, other, fleet.Text(fleet.Object(d["implementationTier"])["level"]))
			if err != nil {
				return Settings{}, err
			}
			switched.Tier = base.Tier
			base = switched
		case "intake", "proxy", "close", "project", FilingCheckConfigKey:
			target := level
			if step == FilingCheckConfigKey {
				target = step
			}
			switched := tierSettings(c, other, target)
			base.Provider, base.Model, base.Effort = switched.Provider, switched.Model, switched.Effort
		case ReviewNotesStep:
			base.Provider, base.Effort, base.Model = other, "low", claude
			if other == "codex" {
				base.Model = equivalent(c, claude, "gpt-6-luna")
			}
		case "priority":
			base.Provider, base.Effort = other, "medium"
			if other == "codex" {
				base.Model = "gpt-6-luna"
			} else {
				base.Model = "haiku"
			}
		default:
			base.Provider, base.Model = other, claude
			if other == "codex" {
				base.Model = equivalent(c, claude, fleet.Text(c["model"]))
			}
		}
		disable["from"] = from
		base.ProviderDisable = disable
		return base, nil
	}
	other := "codex"
	if from == "codex" {
		other = "claude"
	}
	blocked, e := s.active(ctx, other)
	if e != nil {
		return Settings{}, e
	}
	if blocked != nil {
		return Settings{}, contract.NewProblem(503, "Codex・Claude がともに無効のため、AIを実行しません。", "")
	}
	base.Provider = other
	base.Model = claude
	if other == "codex" {
		base.Model = equivalent(c, claude, fleet.Text(c["model"]))
		if step == "intake" || step == "proxy" || step == "close" || step == FilingCheckConfigKey {
			base.Model = tierSettings(c, "codex", level).Model
			if step == FilingCheckConfigKey {
				base.Model = tierSettings(c, "codex", step).Model
			}
		}
		if step == ReviewNotesStep {
			base.Model = equivalent(c, claude, "gpt-6-luna")
		}
	}
	if step == "priority" {
		if other == "codex" {
			base.Model = "gpt-6-luna"
		} else {
			base.Model = "haiku"
		}
	}
	disable["from"] = from
	base.ProviderDisable = disable
	return base, nil
}
