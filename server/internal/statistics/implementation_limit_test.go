package statistics

import (
	"issue-desk-intake/server/internal/fleet"
	"reflect"
	"testing"
)

func TestImplementationLimitCountsRoutesAndExcludedRuns(t *testing.T) {
	jobRows := []AccountRecord{
		// (a) and (b): approvals recorded on the job, merged afterwards.
		{"id": float64(1), "repo": "o/r", "issue": float64(1), "generation": float64(5), "status": "merged", "view": AccountRecord{"overLimitApprovals": []any{
			AccountRecord{"statement": "1の再試行を承認します", "implementationRuns": float64(4), "limit": float64(4), "at": "2026-11-01T01:00:00Z"},
			// Approved only because the usage total was unknown, below the run limit.
			AccountRecord{"statement": "1の再試行を承認します（使用量不明）", "implementationRuns": float64(2), "limit": float64(4), "at": "2026-11-01T01:30:00Z"},
			AccountRecord{"grantId": "g1", "statement": "原因を直した", "limit": float64(4), "at": "2026-11-01T02:00:00Z"},
			// Outside the period, and a usage-only approval: neither is counted.
			AccountRecord{"statement": "1の再試行を承認します（前月）", "at": "2026-10-01T00:00:00Z"},
			AccountRecord{"statement": "1の使用量超えを承認します", "kind": "usage", "at": "2026-11-01T03:00:00Z"},
		}}},
		// (c): a screen retry at 4 counted runs and one below the limit.
		{"id": float64(2), "repo": "o/r", "issue": float64(2), "generation": float64(4), "status": "held", "view": AccountRecord{}},
		// Prerequisite waits are left out of the count and never reach the limit.
		{"id": float64(3), "repo": "o/r", "issue": float64(3), "generation": float64(6), "status": "closed", "view": AccountRecord{"prerequisiteMissingGenerations": []any{float64(1), float64(2), float64(3), float64(4), float64(5)}, "codexNotStartedGenerations": []any{float64(5), float64(9)}, "retestPassedGenerations": []any{float64(0)}}},
		// The worker counted more runs than the generations show.
		{"id": float64(4), "repo": "o/r", "issue": float64(4), "generation": float64(1), "status": "held", "view": AccountRecord{"workerExecution": AccountRecord{"implementationRuns": float64(4)}}},
		// Under the limit with no retries.
		{"id": float64(5), "repo": "o/r", "issue": float64(5), "generation": float64(0), "status": "merged", "view": AccountRecord{}},
	}
	screen := []AccountRecord{
		{"job_id": float64(2), "kind": "control", "at": "2026-11-01T05:00:00Z", "data": AccountRecord{"action": "retry", "by": "issue-screen", "generation": float64(4)}},
		{"job_id": float64(2), "kind": "control", "at": "2026-11-01T04:00:00Z", "data": AccountRecord{"action": "retry", "by": "issue-screen", "generation": float64(2)}},
		{"job_id": float64(2), "kind": "control", "at": "2026-11-03T00:00:00Z", "data": AccountRecord{"action": "retry", "by": "issue-screen", "generation": float64(5)}},
	}
	issues := []AccountRecord{}
	for _, job := range jobRows {
		issues = append(issues, AccountRecord{"key": accountKey(job)})
	}
	// A grant accepted in the period whose next run has not finished: no issue row, but counted by route.
	jobRows = append(jobRows, AccountRecord{"id": float64(6), "repo": "o/r", "issue": float64(6), "generation": float64(4), "status": "queued", "view": AccountRecord{"overLimitApprovals": []any{AccountRecord{"grantId": "g2", "at": "2026-11-01T23:50:00Z"}}}})
	issues = append(issues, AccountRecord{"key": "o/r#9"})
	result := AccountRecord{"issues": issues}
	addImplementationLimit(result, jobRows, screen, 4, Period{accountAt("2026-11-01T00:00:00Z"), accountAt("2026-11-02T00:00:00Z")})

	want := []struct {
		runs, effective int64
		reached         bool
		routes          AccountRecord
	}{
		{6, 6, true, AccountRecord{"statement": 1, "grant": 1, "screen": 0}},
		{5, 5, true, AccountRecord{"statement": 0, "grant": 0, "screen": 1}},
		{2, 2, false, AccountRecord{"statement": 0, "grant": 0, "screen": 0}},
		{2, 4, true, AccountRecord{"statement": 0, "grant": 0, "screen": 0}},
		{1, 1, false, AccountRecord{"statement": 0, "grant": 0, "screen": 0}},
	}
	for i, w := range want {
		row := issues[i]
		if row["limitRuns"] != w.runs || row["effectiveRuns"] != w.effective || row["limitReached"] != w.reached || !reflect.DeepEqual(row["overLimitRetries"], w.routes) {
			t.Fatalf("issue %d: got runs=%v reached=%v routes=%v", i+1, row["limitRuns"], row["limitReached"], row["overLimitRetries"])
		}
	}
	// Generation 5 is in two lists and 9 is past the current generation, as in jobs.ImplementationRuns.
	if got := issues[2]["excludedRuns"]; !reflect.DeepEqual(got, AccountRecord{"prerequisite": 5, "notStarted": 1, "retestPassed": 0, "resumes": int64(0)}) {
		t.Fatalf("excludedRuns = %v", got)
	}
	if issues[5]["limitRuns"] != nil || issues[5]["overLimitRetries"] != nil {
		t.Fatal("an issue without a readable job must be null, not zero")
	}
	summary := fleet.Object(result["limit"])
	if summary["reached"] != 3 || summary["effectiveOnly"] != 1 || summary["retried"] != 3 || summary["retriedMerged"] != 1 || summary["excludedOverLimit"] != 1 || summary["unreadable"] != 1 || summary["runLimit"] != int64(4) {
		t.Fatalf("summary = %v", summary)
	}
	if !reflect.DeepEqual(summary["byRoute"], AccountRecord{"statement": 1, "grant": 2, "screen": 1}) {
		t.Fatalf("byRoute = %v", summary["byRoute"])
	}
}
