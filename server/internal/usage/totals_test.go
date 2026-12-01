package usage

import (
	"testing"
)

func TestWeightedUsageKeepsMissingAndProviderSemantics(t *testing.T) {
	rows := []map[string]any{{"provider": "codex", "inputTokens": 100.0, "cacheReadTokens": 40.0, "outputTokens": 2.0}, {"provider": "claude", "inputTokens": 100.0, "cacheReadTokens": 40.0, "cacheWriteTokens": 4.0, "outputTokens": 2.0}, {"provider": "codex", "inputTokens": 20.0, "cacheReadTokens": 30.0, "outputTokens": 0.0}}
	totals := Totals(rows, nil)
	if totals["weighted"] != float64(193) || totals["uncachedInputTokens"] != float64(160) || totals["normalizedCacheWriteTokens"] != float64(4) || totals["cacheWriteNotApplicable"] != 2 {
		t.Fatalf("totals %v", totals)
	}
	unknown := totals["unknown"].(map[string]any)
	if unknown["weighted"] != 1 || unknown["costUsd"] != 3 || totals["costUsd"] != nil {
		t.Fatalf("missing measurements %v", totals)
	}
	override := map[string]any{"providers": map[string]any{"codex": map[string]any{"models": map[string]any{"test": map[string]any{"output": 0.0}}}}}
	row := rows[0]
	row["model"] = "test"
	if Weighted(row, override)["weighted"] != 64.0 {
		t.Fatal("model weight ignored")
	}
}

func TestAntigravityTotalsUseReportedUncachedInput(t *testing.T) {
	intakeRow := map[string]any{
		"source": "intake", "provider": "antigravity", "inputTokens": 278.0, "cacheReadTokens": 30214.0, "outputTokens": 4.0,
	}
	workerRow := map[string]any{
		"source": "worker", "provider": "antigravity", "inputTokens": 100.0, "cacheReadTokens": 40.0, "outputTokens": 2.0,
	}
	missingWorker := map[string]any{"source": "worker", "provider": "antigravity"}
	missingCacheRead := map[string]any{"source": "worker", "provider": "antigravity", "inputTokens": 50.0, "outputTokens": 3.0}
	unknownSource := map[string]any{"provider": "antigravity", "inputTokens": 10.0, "cacheReadTokens": 0.0, "outputTokens": 1.0}
	if got := Weighted(workerRow, nil); got["uncachedInputTokens"] != 100.0 || got["normalizedCacheWriteTokens"] != 0.0 || got["weighted"] != 114.0 {
		t.Fatalf("Antigravity worker weighted: %+v", got)
	}
	if got := Weighted(missingCacheRead, nil); got["uncachedInputTokens"] != 50.0 || got["normalizedCacheWriteTokens"] != 0.0 || got["weighted"] != nil {
		t.Fatalf("Antigravity missing cacheRead must remain unknown: %+v", got)
	}
	totals := Totals([]map[string]any{intakeRow, workerRow, missingWorker, missingCacheRead, unknownSource}, nil)
	unknown := totals["unknown"].(map[string]any)
	if unknown["weighted"] != 3 || unknown["uncachedInputTokens"] != 2 || unknown["normalizedCacheWriteTokens"] != 1 {
		t.Fatalf("Antigravity unknown counts: %+v", totals)
	}
	if totals["uncachedInputTokens"] != 428.0 || totals["normalizedCacheWriteTokens"] != 0.0 ||
		totals["weighted"] != 3433.4 || totals["cacheWriteNotApplicable"] != 4 {
		t.Fatalf("Antigravity usage: %+v", totals)
	}
}
