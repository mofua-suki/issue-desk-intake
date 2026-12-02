package statistics

import "testing"

// 原因ごとの合計（ms・share）に加えて1件の最長（maxMs）を返す。1件だけ長い保留が合計の大半を占めると、
// 合計だけでは系統的な待ちか外れ値かを読み分けられなかった。
func TestWaitSummaryReportsLongestPerCause(t *testing.T) {
	duration := func(v float64) *float64 { return &v }
	entries := []waitEntry{
		{Repo: "o/r", Duration: duration(1000), Parts: map[string]float64{"held:review_held": 900, "unknown": 100}, Slots: true},
		{Repo: "o/r", Duration: duration(100000), Parts: map[string]float64{"held:review_held": 99000, "unknown": 1000}, Slots: true},
		{Repo: "o/r", Duration: duration(2000), Parts: map[string]float64{"unknown": 2000}, Slots: true},
	}
	causes := waitSummary(entries, []string{"held:review_held", "unknown"})["causes"].(map[string]any)
	held := causes["held:review_held"].(map[string]any)
	if held["maxMs"] != float64(99000) || held["ms"] != float64(99900) || held["jobs"] != 2 || held["share"] != 99900.0/103000 {
		t.Fatalf("held=%v", held)
	}
	if unknown := causes["unknown"].(map[string]any); unknown["maxMs"] != float64(2000) || unknown["jobs"] != 3 {
		t.Fatalf("unknown=%v", unknown)
	}
	// 枠を取得できない原因は、合計と同じく最長も返さない。
	slot := waitSummary([]waitEntry{{Repo: "o/r", Duration: duration(10), Parts: map[string]float64{}}}, []string{"slotFull"})["causes"].(map[string]any)["slotFull"].(map[string]any)
	if slot["maxMs"] != nil || slot["ms"] != nil {
		t.Fatalf("slot=%v", slot)
	}
}
