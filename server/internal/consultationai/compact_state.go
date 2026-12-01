package consultationai

import (
	"encoding/json"

	"issue-desk-intake/server/internal/fleet"
)

// rememberOmitted tracks only the bodies absent from the last successful compact call.
func (m *materials) rememberOmitted(shown map[string]bool) {
	m.omitted = map[string]bool{}
	for _, project := range m.state.Projects {
		for _, doc := range project.Reads {
			if doc.Reason == "" && !shown[documentKey(doc)] {
				m.omitted[documentKey(doc)] = true
			}
		}
	}
}

// captureCompactRequests stores only omitted bodies requested by this answer. The
// snapshot and answer are committed together, so a restart cannot lose the
// information needed to process that answer or its active read batch.
func (r *readBudget) captureCompactRequests(m *materials, answer Record) {
	r.compactRequests = nil
	valid, _ := splitReadRequests(fleet.Elements(answer["readFiles"]))
	previous := m.rerequested
	m.rerequested = nil
	_, err := m.fresh(valid, true)
	requested := m.rerequested
	m.rerequested = previous
	if err != nil || len(requested) == 0 {
		return
	}
	docs := []Document{}
	for _, project := range m.state.Projects {
		for _, doc := range project.Reads {
			if requested[documentKey(doc)] {
				docs = append(docs, doc)
			}
		}
	}
	if len(docs) > 0 {
		r.compactRequests = docs
	}
}

func loadCompactRequests(r *readBudget, m *materials) {
	active := fleet.Object(r.value["active"])
	if r.value["answerPending"] == true {
		if r.newInput() {
			return
		}
	} else if active == nil || fleet.Number(active["generation"]) != fleet.Number(r.value["generation"]) {
		return
	}
	var docs []Document
	if json.Unmarshal(marshal(r.budget.draft["_compactRequests"]), &docs) != nil {
		return
	}
	m.recoveryDocs = make(map[string]Document, len(docs))
	m.omitted = make(map[string]bool, len(docs))
	for _, doc := range docs {
		key := documentKey(doc)
		m.recoveryDocs[key] = doc
		m.omitted[key] = true
	}
}

func restoreCompactRequests(r *readBudget, m *materials) {
	active := fleet.Object(r.value["active"])
	if r.value["answerPending"] == true || active == nil || fleet.Number(active["generation"]) != fleet.Number(r.value["generation"]) {
		return
	}
	// The original batch includes requests already checkpointed before a crash.
	_, _ = m.fresh(fleet.Elements(active["batch"]), true)
}
