package consultationai

import (
	"context"
	"encoding/json"
	"fmt"
	"issue-desk-intake/server/internal/fleet"
	"regexp"
	"strconv"
	"strings"
)

type evidenceDocument struct {
	ID       string `json:"id"`
	Project  string `json:"project"`
	Path     string `json:"path"`
	Revision string `json:"revision"`
	Start    int    `json:"start"`
	End      int    `json:"end"`
	Text     string `json:"text"`
}
type evidenceFact struct {
	Statement string   `json:"statement"`
	Documents []string `json:"documents"`
}
type evidenceResult struct {
	present   bool
	documents []Document
	sources   []Record
	facts     []evidenceFact
	rejected  []Record
	paths     map[string]bool
}

func (e evidenceResult) input() any {
	if !e.present {
		return nil
	}
	return Record{"sources": e.sources, "facts": e.facts, "unusable": e.rejected, "meaning": "起票側が確認済みとして報告した事実。内容の意味や利用者の判断・承認を証明するものではありません。"}
}

func (m *materials) evidenceBytes(project string) int {
	total := 0
	for _, doc := range m.evidence.documents {
		if doc.Project == project {
			total += doc.Size
		}
	}
	return total
}

func (m *materials) addEvidenceShown(shown, bodies map[string]bool) {
	for _, doc := range m.evidence.documents {
		if shown[documentKey(doc)] && bodyDocument(doc) {
			bodies[doc.Project+":"+doc.Path] = true
		}
	}
}

var evidenceRangeSuffix = regexp.MustCompile(`(?::([0-9]+)(?:-([0-9]+))?|[（(]([0-9]+)(?:-([0-9]+))?行[）)])\s*$`)

func evidenceOrdinaryCovers(doc Document, start, end int, whole bool) bool {
	if doc.Request.Mode == "full" {
		return true
	}
	if whole || start < 1 || end < start {
		return false
	}
	if doc.Request.Mode == "lines" {
		return start >= doc.Request.Start && end <= doc.Request.End
	}
	if doc.Request.Mode == "keyword" {
		seen := map[int]bool{}
		addDisplayedEvidenceLines(seen, doc, start, end)
		return len(seen) == end-start+1
	}
	return false
}

func addDisplayedEvidenceLines(seen map[int]bool, doc Document, start, end int) {
	for line := range strings.SplitSeq(doc.Text, "\n") {
		prefix, _, ok := strings.Cut(line, ": ")
		if ok {
			if n, err := strconv.Atoi(prefix); err == nil && n >= start && n <= end {
				seen[n] = true
			}
		}
	}
}

type evidenceDelivery struct {
	keys          map[string]bool
	allowCombined bool
}

// evidenceReviewDelivery records which bodies for carried paths were available to this answer.
// The consultation-wide history does not establish delivery of carried evidence in this session.
func (m *materials) evidenceReviewDelivery(shown map[string]bool, session *sessionState) evidenceDelivery {
	delivered := map[string]bool{}
	carriedPaths := map[string]bool{}
	inSession := func(key string) bool {
		return shown[key] || session != nil && session.ID != "" && session.Sent[key]
	}
	for _, doc := range m.evidence.documents {
		carriedPaths[doc.Project+":"+doc.Path] = true
		key := documentKey(doc)
		if bodyDocument(doc) && inSession(key) {
			delivered[key] = true
		}
	}
	if len(carriedPaths) != 0 {
		for _, p := range m.state.Projects {
			for _, doc := range p.Reads {
				if !carriedPaths[doc.Project+":"+doc.Path] || !bodyDocument(doc) {
					continue
				}
				key := documentKey(doc)
				if inSession(key) || m.state.Delivered[key] {
					delivered[key] = true
				}
			}
		}
	}
	return evidenceDelivery{keys: delivered, allowCombined: true}
}

// evidenceRangeProblem keeps a reported range within the body actually delivered.
// It applies to paths backed by verified carried evidence.
func (m *materials) evidenceRangeProblem(d, answer Record, delivery evidenceDelivery) string {
	for _, value := range fleet.Elements(answer["reviewedFiles"]) {
		original := strings.TrimSpace(fleet.Text(value))
		match := evidenceRangeSuffix.FindStringSubmatch(original)
		whole := match == nil
		file := reviewedFilePath(original)
		if !strings.Contains(file, ":") {
			file = fleet.Text(d["project"]) + ":" + file
		}
		start, end := 0, 0
		if match != nil {
			a, b := match[1], match[2]
			if a == "" {
				a, b = match[3], match[4]
			}
			start, _ = strconv.Atoi(a)
			end = start
			if b != "" {
				end, _ = strconv.Atoi(b)
			}
		}
		var carried []Document
		for _, doc := range m.evidence.documents {
			if doc.Project+":"+doc.Path == file {
				carried = append(carried, doc)
			}
		}
		if len(carried) != 0 && !m.deliveredEvidenceCovers(carried, start, end, whole, delivery) {
			return "引継ぎ本文の範囲外は確認していません: " + original
		}
	}
	return ""
}

func (m *materials) deliveredEvidenceCovers(carried []Document, start, end int, whole bool, delivery evidenceDelivery) bool {
	project, path := carried[0].Project, carried[0].Path
	p := m.state.Projects[project]
	if p == nil {
		return false
	}
	currentBody := func(doc Document) bool {
		return doc.Project == project && doc.Path == path && doc.Version == p.Revision && doc.SHA256 != "" && bodyDocument(doc)
	}
	// Both readers use the same line numbers for LF and CRLF. Only enable
	// combinations for full file hashes whose source the evidence reader verified.
	displayed := map[string]map[int]bool{}
	if delivery.allowCombined && !whole && start >= 1 && end >= start {
		for _, doc := range carried {
			if currentBody(doc) && !doc.normalizedLoneCR {
				displayed[doc.SHA256] = map[int]bool{}
			}
		}
	}
	covers := func(doc Document) bool {
		if !currentBody(doc) || !delivery.keys[documentKey(doc)] {
			return false
		}
		if evidenceOrdinaryCovers(doc, start, end, whole) {
			return true
		}
		seen := displayed[doc.SHA256]
		if seen == nil || doc.Request.Mode != "lines" && doc.Request.Mode != "keyword" {
			return false
		}
		addDisplayedEvidenceLines(seen, doc, start, end)
		return len(seen) == end-start+1
	}
	for _, doc := range p.Reads {
		if covers(doc) {
			return true
		}
	}
	for _, doc := range carried {
		if !whole && covers(doc) {
			return true
		}
	}
	return false
}

// verifyReadEvidence uses the same pinned tree and verified blobs as ordinary reads.
// Results are reconstructed on every turn; a declaration or an old delivery key
// alone never creates a document in the current context.
func (m *materials) verifyReadEvidence(ctx context.Context, p *projectState) error {
	m.evidence = evidenceResult{paths: map[string]bool{}}
	inputs := []any{}
	if raw := m.draft["readEvidence"]; raw != nil {
		inputs = append(inputs, raw)
	}
	for _, item := range fleet.Elements(m.draft["messages"]) {
		message := fleet.Object(item)
		if message["role"] == "user" && message["readEvidence"] != nil {
			inputs = append(inputs, message["readEvidence"])
		}
	}
	for i, raw := range inputs {
		prefix := ""
		if len(inputs) > 1 {
			prefix = fmt.Sprintf("%d:", i+1)
		}
		if err := m.verifyEvidenceInput(ctx, p, raw, prefix); err != nil {
			return err
		}
	}
	return nil
}

func (m *materials) verifyEvidenceInput(ctx context.Context, p *projectState, raw any, prefix string) error {
	m.evidence.present = true
	var input struct {
		Version   int                `json:"version"`
		Documents []evidenceDocument `json:"documents"`
		Facts     []evidenceFact     `json:"facts"`
	}
	if json.Unmarshal(marshal(raw), &input) != nil || input.Version != 1 {
		m.evidence.rejected = append(m.evidence.rejected, Record{"reason": "引継ぎ形式が不正です"})
		return nil
	}
	if prefix != "" {
		for i := range input.Documents {
			input.Documents[i].ID = prefix + input.Documents[i].ID
		}
		for i := range input.Facts {
			for j := range input.Facts[i].Documents {
				input.Facts[i].Documents[j] = prefix + input.Facts[i].Documents[j]
			}
		}
	}
	valid := map[string]bool{}
	counts := map[string]int{}
	for _, item := range input.Documents {
		counts[item.ID]++
	}
	used := projectBytes(p.Reads) + m.evidenceBytes(p.Name)
	for _, item := range input.Documents {
		source, normalized, reason, err := m.matchEvidenceDocument(ctx, p, item, counts)
		if err != nil {
			return err
		}
		if reason != "" {
			m.evidence.rejected = append(m.evidence.rejected, Record{"id": item.ID, "path": item.Path, "reason": reason})
			continue
		}
		req := ReadRequest{File: p.Name + ":" + item.Path, Mode: "lines", Start: item.Start, End: item.End, Context: 5}
		body, _, err := extract(normalized, req)
		if err != nil || len(body) > maxFile || used+len(body) > maxProject {
			m.evidence.rejected = append(m.evidence.rejected, Record{"id": item.ID, "path": item.Path, "reason": "範囲を配信できません"})
			continue
		}
		used += len(body)
		doc := Document{Request: req, Project: p.Name, Path: item.Path, Version: p.Revision, SHA256: digest(source), Text: body, Size: len(body)}
		doc.normalizedLoneCR = strings.Count(source, "\r") != strings.Count(source, "\r\n")
		m.evidence.documents = append(m.evidence.documents, doc)
		m.evidence.sources = append(m.evidence.sources, Record{"id": item.ID, "project": p.Name, "path": item.Path, "revision": p.Revision, "start": item.Start, "end": item.End})
		m.evidence.paths[item.Path] = true
		valid[item.ID] = true
	}
	m.acceptEvidenceFacts(input.Facts, valid)
	return nil
}

// matchEvidenceDocument compares a carried evidence range with the pinned revision and returns
// the source, its normalized text and the reason it is rejected, if any.
func (m *materials) matchEvidenceDocument(ctx context.Context, p *projectState, item evidenceDocument, counts map[string]int) (string, string, string, error) {
	reason := ""
	var source string
	switch {
	case item.ID == "" || counts[item.ID] != 1 || item.Project != p.Name || item.Revision != p.Revision:
		reason = "プロジェクトまたは固定版が一致しません"
	case !contextAllowed(item.Path) || referenceNames[item.Path] || item.Path == "repo-index" || item.Path == "repo-search":
		reason = "許可された本文資料ではありません"
	case item.Start < 1 || item.End < item.Start || item.Text == "":
		reason = "範囲または本文が不正です"
	default:
		entry, found := p.entries[item.Path]
		if !found {
			reason = "固定版に資料がありません"
		} else {
			var err error
			source, err = m.blob(ctx, p, entry)
			if err != nil {
				if ctx.Err() != nil {
					return "", "", "", ctx.Err()
				}
				reason = "固定版の資料を取得できません"
				m.evidence.paths[item.Path] = true
			}
		}
	}
	normalized := strings.ReplaceAll(strings.ReplaceAll(source, "\r\n", "\n"), "\r", "\n")
	lines := strings.Split(normalized, "\n")
	if reason == "" && (item.End > len(lines) || item.Start > len(lines)) {
		reason = "指定範囲が資料にありません"
	}
	if reason == "" && strings.Join(lines[item.Start-1:item.End], "\n") != strings.ReplaceAll(strings.ReplaceAll(item.Text, "\r\n", "\n"), "\r", "\n") {
		reason = "範囲本文が固定版と一致しません"
	}
	return source, normalized, reason, nil
}

// acceptEvidenceFacts keeps the facts whose every source document was verified.
func (m *materials) acceptEvidenceFacts(facts []evidenceFact, valid map[string]bool) {
	for _, fact := range facts {
		good := len(fact.Documents) > 0 && fact.Statement != ""
		for _, id := range fact.Documents {
			good = good && valid[id]
		}
		if good {
			m.evidence.facts = append(m.evidence.facts, fact)
		} else {
			m.evidence.rejected = append(m.evidence.rejected, Record{"reason": "事実の出典をすべて照合できません"})
		}
	}
}

// evidenceSafeMessages keeps unverified declarations out of the model input.
func evidenceSafeMessages(messages []any) []any {
	result := make([]any, 0, len(messages))
	for _, item := range messages {
		message := fleet.Object(item)
		if message == nil {
			result = append(result, item)
			continue
		}
		clean := copyRecord(message)
		delete(clean, "readEvidence")
		result = append(result, clean)
	}
	return result
}
