package startup

import "testing"

func TestProjectMergeIDVariesByAttempt(t *testing.T) {
	base := map[string]any{
		"repo":   "mofua-suki/issue-desk-intake",
		"number": float64(9),
		"head":   "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	}
	first := projectMergeID(base)
	withZero := projectMergeID(map[string]any{
		"repo":    "mofua-suki/issue-desk-intake",
		"number":  float64(9),
		"head":    "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		"attempt": int64(0),
	})
	withOne := projectMergeID(map[string]any{
		"repo":    "mofua-suki/issue-desk-intake",
		"number":  float64(9),
		"head":    "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		"attempt": int64(1),
	})
	if first != withZero || first != withOne {
		t.Fatalf("attempt 1 ID changed: base=%s zero=%s one=%s", first, withZero, withOne)
	}
	second := projectMergeID(map[string]any{
		"repo":    "mofua-suki/issue-desk-intake",
		"number":  float64(9),
		"head":    "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		"attempt": int64(2),
	})
	secondAgain := projectMergeID(map[string]any{
		"repo":    "mofua-suki/issue-desk-intake",
		"number":  float64(9),
		"head":    "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		"attempt": float64(2),
	})
	third := projectMergeID(map[string]any{
		"repo":    "mofua-suki/issue-desk-intake",
		"number":  float64(9),
		"head":    "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		"attempt": int64(3),
	})
	if second == first || third == first || third == second {
		t.Fatalf("retry attempts reused merge ID: first=%s second=%s third=%s", first, second, third)
	}
	if second != secondAgain {
		t.Fatalf("same retry attempt produced non-deterministic ID: %s vs %s", second, secondAgain)
	}
}
