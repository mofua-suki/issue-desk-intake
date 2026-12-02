package statistics

import (
	"issue-desk-intake/server/internal/usage"
	"reflect"
	"testing"
)

func TestOverviewModelSharesCountRowsByStep(t *testing.T) {
	rows := []map[string]any{
		{"step": usage.DraftStep, "provider": "codex", "model": "first", "effort": "high", "inputTokens": float64(10), "cacheReadTokens": float64(0), "outputTokens": float64(2)},
		{"step": "実装", "provider": "codex", "model": "first", "effort": "high"},
		{"step": usage.ConsultationStep, "provider": "codex", "model": "first", "effort": "high"},
		{"step": usage.ConsultationStep, "provider": "claude", "model": "second"},
		{"step": nil, "provider": "codex", "model": "first"},
		{"step": "", "provider": "codex", "model": "first"},
		{"provider": "claude", "model": "second"},
	}
	s := Service{}
	_, models := s.overviewTokens(canonicalUsageRows(rows))
	consultationCount := float64(3)
	want := []any{
		map[string]any{"step": usage.ConsultationStep, "provider": "codex", "model": "first", "effort": "high", "count": 2, "percent": 2 / consultationCount * 100},
		map[string]any{"step": "実装", "provider": "codex", "model": "first", "effort": "high", "count": 1, "percent": float64(100)},
		map[string]any{"step": usage.ConsultationStep, "provider": "claude", "model": "second", "effort": nil, "count": 1, "percent": 1 / consultationCount * 100},
		map[string]any{"step": nil, "provider": "codex", "model": "first", "effort": nil, "count": 1, "percent": float64(50)},
		map[string]any{"step": "", "provider": "codex", "model": "first", "effort": nil, "count": 1, "percent": float64(100)},
		map[string]any{"step": nil, "provider": "claude", "model": "second", "effort": nil, "count": 1, "percent": float64(50)},
	}
	if !reflect.DeepEqual(models, want) {
		t.Fatalf("model shares = %v, want %v", models, want)
	}
}
