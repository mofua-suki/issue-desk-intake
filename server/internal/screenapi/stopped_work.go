package screenapi

import (
	"encoding/json"
	"issue-desk-intake/server/internal/fleet"
)

// Never expose stored records unless the Issue reader returned a permitted row.
func filterStoppedWorkRecords(rows []Row, raw any) any {
	switch raw.(type) {
	case []any, []map[string]any:
	default:
		return raw
	}
	visible := map[string]bool{}
	for _, row := range rows {
		if row.Type == "issue" {
			visible[row.Key] = true
		}
	}
	out := []any{}
	for _, item := range fleet.Items(raw) {
		r := fleet.ObjectOrEmpty(item)
		if r["kind"] == "stopped_work_record" || r["kind"] == "stopped_work_handoff" {
			key, err := stoppedRecordKey(r)
			if err != nil || !visible[key] {
				continue
			}
		}
		out = append(out, item)
	}
	return out
}

func indexStoppedWork(raw any) map[string]Object {
	records := map[string]Object{}
	for _, item := range fleet.Items(raw) {
		r := fleet.ObjectOrEmpty(item)
		if r["kind"] != "stopped_work_record" {
			continue
		}
		if key, err := stoppedRecordKey(r); err == nil {
			records[key] = r
		}
	}
	return records
}

func applyStoppedWork(row, work Object, records map[string]Object) {
	if row["kind"] != "issue" || work["state"] != "stopped" {
		return
	}
	key, err := stoppedRecordKey(row)
	if err != nil {
		return
	}
	r := records[key]
	if r == nil {
		return
	}
	status, saved := fleet.Text(row["status"]), fleet.Text(r["status"])
	if !(status == saved || saved == "untracked" && status == "pending" || saved == "queued" && status == "dependency_waiting" || saved == "running" && oneOf(status, "publishing", "releasing", "deploying") || saved == "held" && oneOf(status, "review_held", "waiting", "scope_waiting", "prerequisite_waiting", "deploying")) {
		return
	}
	if (r["generation"] == nil) != (row["generation"] == nil) || r["generation"] != nil && fleet.Number(r["generation"]) != fleet.Number(row["generation"]) {
		return
	}
	if fleet.Text(r["nextActor"]) == "" || fleet.Text(r["nextAction"]) == "" || fleet.Text(r["recheckAt"]) == "" {
		return
	}
	work["nextActor"], work["nextAction"], work["recheckAt"] = r["nextActor"], r["nextAction"], r["recheckAt"]
}

func stoppedRecordKey(row Object) (string, error) {
	if n, ok := row["number"].(json.Number); ok {
		row = with(row, Object{"number": string(n)})
	}
	return rowKey("issue", row)
}
