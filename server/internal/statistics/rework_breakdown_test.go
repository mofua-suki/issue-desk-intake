package statistics

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"reflect"
	"testing"
	"time"
)

func normalized(v any) any {
	raw, _ := json.Marshal(v)
	var out any
	_ = json.Unmarshal(raw, &out)
	return out
}
func TestReworkBreakdownKeepsPerIssueAccounting(t *testing.T) {
	raw, e := os.ReadFile("testdata/rework-accounting.json")
	if e != nil {
		t.Fatal(e)
	}
	var fixture struct {
		Input struct {
			Jobs, Events, Usage []AccountRecord
			Period, Weights     AccountRecord
			Skipped             int
		}
		Breakdown, Implementation AccountRecord
	}
	if e = json.Unmarshal(raw, &fixture); e != nil {
		t.Fatal(e)
	}
	input := fixture.Input
	got := BuildReworkBreakdown(input.Jobs, input.Events, input.Usage, input.Weights, input.Period, input.Skipped)
	if !reflect.DeepEqual(normalized(got), normalized(fixture.Breakdown)) {
		t.Fatal(jsonDifference(normalized(got), normalized(fixture.Breakdown), "breakdown"))
	}
	now := time.Date(2026, 11, 1, 3, 0, 0, 0, time.UTC)
	period := Period{accountAt(input.Period["from"]), accountAt(input.Period["to"])}
	implementation := buildImplementationBreakdown(input.Jobs, input.Events, input.Usage, map[string]bool{}, period, now, input.Skipped)
	if !reflect.DeepEqual(normalized(implementation), normalized(fixture.Implementation)) {
		t.Fatal(jsonDifference(normalized(implementation), normalized(fixture.Implementation), "implementation"))
	}
}
func TestReworkPeriodUsesInclusiveJapanDates(t *testing.T) {
	now := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	_, p, e := ReworkQuery(url.Values{}, now, []string{"owner/repo"})
	if e != nil || p.From.In(JST).Format("2006-01-02") != "2026-10-19" || ISO(p.To) != "2026-11-01T15:00:00.000Z" {
		t.Fatalf("default %v %v", p, e)
	}
	for _, q := range []url.Values{{"from": {"2026-02-30"}}, {"from": {"2026-01-01"}, "to": {"2026-04-03"}}, {"project": {"other/repo"}}, {"from": {"2026-11-02"}, "to": {"2026-11-01"}}} {
		if _, _, e := ReworkQuery(q, now, []string{"owner/repo"}); e == nil {
			t.Fatalf("invalid period accepted %v", q)
		}
	}
}

func TestReworkFollowupsCountsAntigravitySwitchesToCodexAndClaude(t *testing.T) {
	jobs := []AccountRecord{
		{"id": float64(1), "repo": "owner/repo", "issue": float64(1), "kind": "followup"},
		{"id": float64(2), "repo": "owner/repo", "issue": float64(2), "kind": "followup"},
		{"id": float64(3), "repo": "owner/repo", "issue": float64(3), "kind": "followup"},
	}
	issues := []AccountRecord{
		{"key": "owner/repo#1", "unknownGenerations": float64(0), "retries": float64(1), "reviewReturns": float64(0), "reviewHolds": float64(0)},
		{"key": "owner/repo#2", "unknownGenerations": float64(0), "retries": float64(1), "reviewReturns": float64(0), "reviewHolds": float64(0)},
		{"key": "owner/repo#3", "unknownGenerations": float64(0), "retries": float64(0), "reviewReturns": float64(0), "reviewHolds": float64(0)},
	}
	rowGroups := map[string][]AccountRecord{
		"owner/repo#1": {
			{"step": "実装", "provider": "antigravity", "generation": float64(1), "at": "2026-11-01T00:00:00Z"},
			{"step": "実装", "provider": "codex", "generation": float64(2), "at": "2026-11-01T00:10:00Z"},
		},
		"owner/repo#2": {
			{"step": "実装", "provider": "antigravity", "generation": float64(1), "at": "2026-11-01T00:00:00Z"},
			{"step": "実装", "provider": "claude", "generation": float64(2), "at": "2026-11-01T00:10:00Z"},
		},
		"owner/repo#3": {
			{"step": "実装", "provider": "antigravity", "generation": float64(1), "at": "2026-11-01T00:00:00Z"},
		},
	}
	out := breakdownFollowups(jobs, issues, rowGroups, nil)
	groups := out["groups"].([]AccountRecord)
	agy := groups[0]
	if agy["provider"] != "antigravity" || agy["count"] != 3 || agy["switchedToCodex"] != 1 || agy["switchedToClaude"] != 1 || agy["switched"] != 2 {
		t.Fatalf("antigravity followup switches: %#v", agy)
	}
}

func TestFixedTestAttemptAccounting(t *testing.T) {
	runs := []any{AccountRecord{"result": "failed"}, AccountRecord{"result": "failed"}, AccountRecord{"result": "passed"}, AccountRecord{"result": "env_error"}}
	jobs := []AccountRecord{
		{"id": float64(1), "repo": "owner/repo", "issue": float64(1), "kind": "followup", "view": AccountRecord{"fixedTestRuns": runs}, "result": AccountRecord{"fixedTestRuns": []any{AccountRecord{"result": "passed"}}}},
		{"id": float64(2), "repo": "owner/repo", "issue": float64(2), "kind": "followup", "view": AccountRecord{"fixedTestRuns": []any{AccountRecord{"result": "invalid"}}}, "result": AccountRecord{"fixedTestRuns": runs}},
	}
	rows := []AccountRecord{
		{"repo": "owner/repo", "issue": float64(1), "step": "実装", "provider": "antigravity"},
		{"repo": "owner/repo", "issue": float64(2), "step": "実装", "provider": "codex"},
	}
	out := BuildReworkBreakdown(jobs, nil, rows, nil, nil, 0)
	groups := out["followups"].(AccountRecord)["groups"].([]AccountRecord)
	for _, index := range []int{0, 2} {
		got := groups[index]["fixedTestFailures"].(AccountRecord)
		if got["total"] != float64(2) || got["known"] != 1 || got["unknown"] != 0 {
			t.Fatalf("%s: fixed test failures = %#v", groups[index]["provider"], got)
		}
	}
}

func TestFixedTestLegacyAndMissingAccounting(t *testing.T) {
	jobs := []AccountRecord{
		{"id": float64(1), "repo": "owner/repo", "issue": float64(1), "kind": "followup", "view": AccountRecord{"fixedTestRuns": []any{AccountRecord{"failures": float64(2)}, AccountRecord{"failures": float64(3)}}}},
		{"id": float64(2), "repo": "owner/repo", "issue": float64(2), "kind": "followup"},
		{"id": float64(3), "repo": "owner/repo", "issue": float64(3), "kind": "followup"},
	}
	rows := []AccountRecord{
		{"repo": "owner/repo", "issue": float64(1), "step": "実装", "provider": "antigravity"},
		{"repo": "owner/repo", "issue": float64(2), "step": "実装", "provider": "antigravity"},
		{"repo": "owner/repo", "issue": float64(3), "step": "実装", "provider": "claude"},
	}
	out := BuildReworkBreakdown(jobs, nil, rows, nil, nil, 0)
	groups := out["followups"].(AccountRecord)["groups"].([]AccountRecord)
	known := groups[0]["fixedTestFailures"].(AccountRecord)
	if known["total"] != float64(5) || known["known"] != 1 || known["unknown"] != 1 {
		t.Fatalf("legacy and missing: %#v", known)
	}
	missing := groups[1]["fixedTestFailures"].(AccountRecord)
	if missing["total"] != nil || missing["known"] != 0 || missing["unknown"] != 1 {
		t.Fatalf("missing only: %#v", missing)
	}
}

func jsonDifference(got, want any, path string) string {
	if reflect.DeepEqual(got, want) {
		return ""
	}
	switch w := want.(type) {
	case map[string]any:
		g, ok := got.(map[string]any)
		if !ok {
			return path + ": type mismatch"
		}
		for k, v := range w {
			if diff := jsonDifference(g[k], v, path+"."+k); diff != "" {
				return diff
			}
		}
		for k := range g {
			if _, has := w[k]; !has {
				return path + ": unexpected " + k
			}
		}
	case []any:
		g, ok := got.([]any)
		if !ok || len(g) != len(w) {
			return fmt.Sprintf("%s: length got=%v want=%v", path, got, w)
		}
		for i, v := range w {
			if diff := jsonDifference(g[i], v, fmt.Sprintf("%s[%d]", path, i)); diff != "" {
				return diff
			}
		}
	}
	return fmt.Sprintf("%s: got=%v want=%v", path, got, want)
}
