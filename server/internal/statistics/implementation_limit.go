package statistics

import (
	"fmt"
	"issue-desk-intake/server/internal/fleet"
	"issue-desk-intake/server/internal/jobs"
)

// excludedRunKeys are the view lists of generations the run limit does not
// count (jobs.ImplementationRuns), with their names in the output.
var excludedRunKeys = []struct{ key, name string }{{"prerequisiteMissingGenerations", "prerequisite"}, {"retestPassedGenerations", "retestPassed"}, {"codexNotStartedGenerations", "notStarted"}}

// implementationRunLimit returns the per-issue run limit the retry check uses:
// the configured value, then the assignments, then 4.
func (s *Service) implementationRunLimit() int64 {
	if s.RunLimit > 0 {
		return s.RunLimit
	}
	if s.Assignments != nil {
		if n := int64(fleet.Number(s.Assignments.Output["implementationRunLimit"])); n > 0 {
			return n
		}
	}
	return 4
}

// excludedGenerations returns, per list, the generations up to generation that
// jobs.ImplementationRuns leaves out, and how many distinct generations that is.
func excludedGenerations(view AccountRecord, generation int64) (AccountRecord, int64) {
	all := map[int64]bool{}
	byName := AccountRecord{}
	for _, list := range excludedRunKeys {
		seen := map[int64]bool{}
		for _, raw := range fleet.List(view[list.key]) {
			if n := int64(fleet.Number(raw)); accountWhole(raw) && n >= 0 && n <= generation && (list.key != "retestPassedGenerations" || n > 0) {
				seen[n], all[n] = true, true
			}
		}
		byName[list.name] = len(seen)
	}
	return byName, int64(len(all))
}

// addImplementationLimit adds to each issue row the run counts of the retry
// check (limitRuns, jobs.ImplementationRuns) and of the limit hold
// (effectiveRuns, jobs.EffectiveRuns), the over-limit retries accepted in the
// period by route, the runs left out of the count and the job status, and puts
// the summary under "limit". reached, effectiveOnly and excludedOverLimit count
// the issue rows (issues with a run in the period); byRoute, retried and
// retriedMerged count every job with an over-limit retry in the period, even
// when its next run has not finished yet. The screen route is an upper-bound
// estimate: the retry event records neither the run count nor whether it
// reimplemented, so it counts screen retries whose generation, less today's
// exclusions and without subtracting resumes, was at the limit.
func addImplementationLimit(result AccountRecord, jobRows, screenRetries []AccountRecord, limit int64, period Period) {
	_, retriesByJob := accountGroups(screenRetries, func(r AccountRecord) string { return fmt.Sprint(fleet.Number(r["job_id"])) })
	inPeriod := func(at any) bool {
		t := accountAt(at)
		return !t.IsZero() && !t.Before(period.From) && t.Before(period.To)
	}
	routes := AccountRecord{"statement": 0, "grant": 0, "screen": 0}
	summary := AccountRecord{"runLimit": limit, "reached": 0, "effectiveOnly": 0, "retried": 0, "retriedMerged": 0, "byRoute": routes, "screenIsUpperBound": true, "excludedOverLimit": 0, "unreadable": 0}
	byKey := map[string]AccountRecord{}
	retriesByKey := map[string]AccountRecord{}
	for _, job := range jobRows {
		key := accountKey(job)
		byKey[key] = job
		if !accountWhole(job["generation"]) {
			continue
		}
		retries := overLimitRetries(fleet.Object(job["view"]), retriesByJob[fmt.Sprint(fleet.Number(job["id"]))], limit, inPeriod)
		retriesByKey[key] = retries
		retried := 0
		for route := range routes {
			retried += retries[route].(int)
			routes[route] = routes[route].(int) + retries[route].(int)
		}
		if retried > 0 {
			summary["retried"] = summary["retried"].(int) + 1
			if job["status"] == "merged" {
				summary["retriedMerged"] = summary["retriedMerged"].(int) + 1
			}
		}
	}
	for _, row := range result["issues"].([]AccountRecord) {
		key := fleet.Text(row["key"])
		job := byKey[key]
		if job == nil || !accountWhole(job["generation"]) {
			row["limitRuns"], row["effectiveRuns"], row["limitReached"], row["overLimitRetries"], row["excludedRuns"], row["status"] = nil, nil, nil, nil, nil, nil
			summary["unreadable"] = summary["unreadable"].(int) + 1
			continue
		}
		view := fleet.Object(job["view"])
		current := &jobs.Job{Generation: int64(fleet.Number(job["generation"])), View: view}
		runs, effective := jobs.ImplementationRuns(current), jobs.EffectiveRuns(current)
		excluded, excludedTotal := excludedGenerations(view, current.Generation)
		resumes := int64(fleet.Number(view["implementationResumes"]))
		excluded["resumes"] = resumes
		row["limitRuns"], row["effectiveRuns"], row["limitReached"], row["overLimitRetries"], row["excludedRuns"], row["status"] = runs, effective, effective >= limit, retriesByKey[key], excluded, job["status"]
		if effective >= limit {
			summary["reached"] = summary["reached"].(int) + 1
			if runs < limit {
				summary["effectiveOnly"] = summary["effectiveOnly"].(int) + 1
			}
		}
		if excludedTotal+resumes > limit {
			summary["excludedOverLimit"] = summary["excludedOverLimit"].(int) + 1
		}
	}
	result["limit"] = summary
}

// overLimitRetries counts one job's over-limit retries accepted in the period by route.
func overLimitRetries(view AccountRecord, screenRetries []AccountRecord, limit int64, inPeriod func(any) bool) AccountRecord {
	retries := AccountRecord{"statement": 0, "grant": 0, "screen": 0}
	for _, raw := range fleet.List(view["overLimitApprovals"]) {
		approval := fleet.Object(raw)
		if !inPeriod(approval["at"]) {
			continue
		}
		if fleet.Text(approval["grantId"]) != "" {
			retries["grant"] = retries["grant"].(int) + 1
		} else if fleet.Text(approval["statement"]) != "" && runLimitApproval(approval) {
			retries["statement"] = retries["statement"].(int) + 1
		}
	}
	for _, event := range screenRetries {
		generation := fleet.Object(event["data"])["generation"]
		if !inPeriod(event["at"]) || !accountWhole(generation) {
			continue
		}
		before := int64(fleet.Number(generation)) - 1
		if _, excluded := excludedGenerations(view, before); before+1-excluded >= limit {
			retries["screen"] = retries["screen"].(int) + 1
		}
	}
	return retries
}

// runLimitApproval reports whether a statement approval passed the run limit,
// not only the usage limit (known or unknown). The approval records the
// effective runs and the limit at that time. A failed job whose worker count
// alone reached the limit and whose usage was unknown is also counted, because
// the record cannot tell it apart; the count is an upper bound in that case.
func runLimitApproval(approval AccountRecord) bool {
	if approval["kind"] == "usage" {
		return false
	}
	runs, limit := approval["implementationRuns"], approval["limit"]
	if accountWhole(runs) && accountWhole(limit) {
		return fleet.Number(runs) >= fleet.Number(limit)
	}
	return approval["kind"] == "run_and_usage"
}
