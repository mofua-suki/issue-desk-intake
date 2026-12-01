package consultationai

import (
	"context"
	"encoding/json"
	"fmt"
	"issue-desk-intake/server/internal/fleet"
	"net/http"
	"strings"
	"testing"

	"issue-desk-intake/server/internal/ai"
)

const evidenceRevision = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func evidenceFixture(t *testing.T) (*materials, *projectState) {
	t.Helper()
	return evidenceSourceFixture(t, "first\nsecond\nthird\n")
}

func evidenceSourceFixture(t *testing.T, source string) (*materials, *projectState) {
	t.Helper()
	files := map[string]string{"src/example.go": source, "AGENTS.md": "instructions\n", "README.md": "intro\n"}
	contents := map[string]string{}
	entries := map[string]treeEntry{}
	for name, body := range files {
		sha := fixtureSHA(body)
		contents[sha] = body
		entries[name] = treeEntry{Path: name, SHA: sha, Size: len(body)}
	}
	s, _ := blobFixture(t, func(r *http.Request) (string, string) {
		return "base64", encoded(contents[r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]])
	})
	p := &projectState{Name: "owner/app", Branch: "trunk", Revision: evidenceRevision, entries: entries}
	d := Record{"project": "owner/app", "_ephemeral": true, "body": "src/example.go", "readEvidence": Record{"version": 1, "documents": []any{Record{"id": "d1", "project": "owner/app", "path": "src/example.go", "revision": evidenceRevision, "start": 2, "end": 2, "text": "second"}}, "facts": []any{Record{"statement": "reported fact", "documents": []any{"d1"}}}}}
	m := &materials{service: s, draft: d, allowed: map[string]bool{"owner/app": true}, state: contextState{Projects: map[string]*projectState{"owner/app": p}}}
	return m, p
}

func TestRestoreLegacyAliasesKeepsDeliveredRequest(t *testing.T) {
	for _, names := range [][]string{{"README.md", "owner/app:README.md"}, {"owner/app:README.md", "README.md"}} {
		t.Run(names[0], func(t *testing.T) {
			m, p := evidenceFixture(t)
			first, _, err := m.read(context.Background(), ReadRequest{File: names[0], Mode: "full", Context: 5})
			if err != nil {
				t.Fatal(err)
			}
			second := first
			second.Request.File = names[1]
			p.Reads = []Document{first, second}
			key := documentKey(second)
			m.state.Delivered = map[string]bool{key: true}
			m.state.InitialDocuments = map[string]bool{key: true}
			if err := m.restoreReads(context.Background(), p.Name, p); err != nil {
				t.Fatal(err)
			}
			if len(p.Reads) != 2 || documentKey(p.Reads[1]) != key || p.Reads[1].Text != first.Text {
				t.Fatalf("restored reads: %+v", p.Reads)
			}
			// A saved delivery belongs to the earlier conversation; an active session
			// can omit aliases it has already received.
			if _, _, err := m.read(context.Background(), ReadRequest{File: "AGENTS.md", Mode: "full", Context: 5}); err != nil {
				t.Fatal(err)
			}
			for _, history := range []string{"saved", "session"} {
				t.Run(history, func(t *testing.T) {
					m.state.Delivered = map[string]bool{documentKey(first): true}
					session := &sessionState{ID: "session", Sent: map[string]bool{documentKey(first): true}}
					if history == "saved" {
						m.state.Delivered[key] = true
					} else {
						session.Sent[key] = true
					}
					_, shown, bodies := m.data(true, session)
					if history == "session" && (shown[key] || bodies[p.Name+":README.md"]) {
						t.Fatal("session-sent alias remained in compacted input")
					}
					if history == "saved" && (!shown[key] || !bodies[p.Name+":README.md"]) {
						t.Fatal("earlier-session alias missing from current input")
					}
					m.addDeliveredBodies(session, bodies)
					if !bodies[p.Name+":README.md"] || !m.state.InitialDocuments[key] {
						t.Fatalf("lost delivery: bodies=%v initial=%v", bodies, m.state.InitialDocuments)
					}
				})
			}
		})
	}
}

func TestReadEvidenceTurnInput(t *testing.T) {
	var inputs []string
	s, d := testServiceSource(t, func(_ context.Context, r ai.Request) (ai.Answer, error) {
		inputs = append(inputs, r.Input)
		return measuredAnswer(reply()), nil
	}, "first\nsecond\nthird\n")
	evidence := Record{"version": 1, "documents": []any{Record{"id": "d1", "project": "owner/app", "path": "README.md", "revision": evidenceRevision, "start": 2, "end": 2, "text": "second"}}, "facts": []any{Record{"statement": "reported fact", "documents": []any{"d1"}}}}
	if err := s.save(context.Background(), d, Record{"readEvidence": evidence}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Turn(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	if len(inputs) == 0 || !strings.Contains(inputs[0], "2: second") || !strings.Contains(inputs[0], "reported fact") || !strings.Contains(inputs[0], evidenceRevision) {
		t.Fatalf("turn input missing evidence: %v", inputs)
	}
}

func TestReadEvidenceConsultationInput(t *testing.T) {
	m, p := evidenceFixture(t)
	ctx := context.Background()
	if err := m.bootstrap(ctx, p.Name); err != nil {
		t.Fatal(err)
	}
	if err := m.seed(ctx); err != nil {
		t.Fatal(err)
	}
	data, shown, _ := m.data(false)
	full := prompt(m.draft, data, nil, 1, nil, "")
	for _, want := range []string{"2: second", evidenceRevision, `"start":2`, `"end":2`, "reported fact", `"d1"`} {
		if !strings.Contains(full, want) {
			t.Fatalf("missing %q: %s", want, full)
		}
	}
	for _, doc := range p.Reads {
		if doc.Path == "src/example.go" {
			t.Fatalf("seed duplicated target: %+v", doc)
		}
	}
	_, fresh, err := m.read(ctx, ReadRequest{File: "src/example.go", Mode: "lines", Start: 2, End: 2, Context: 5})
	if err != nil || fresh {
		t.Fatalf("duplicate read fresh=%v err=%v", fresh, err)
	}
	resumed := resumedPrompt(full, m.draft, m, &sessionState{ID: "session", Sent: map[string]bool{}}, shown, turnPromptState{})
	for _, want := range []string{"2: second", evidenceRevision, "reported fact", `"d1"`} {
		if !strings.Contains(resumed, want) {
			t.Fatalf("resume missing %q: %s", want, resumed)
		}
	}
}

func TestReadEvidenceInvalidSources(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*materials, *projectState)
	}{
		{"revision", func(m *materials, p *projectState) { p.Revision = strings.Repeat("b", 40) }},
		{"content", func(m *materials, p *projectState) {
			fleet.Object(fleet.Elements(fleet.Object(m.draft["readEvidence"])["documents"])[0])["text"] = "other"
		}},
		{"range", func(m *materials, p *projectState) {
			fleet.Object(fleet.Elements(fleet.Object(m.draft["readEvidence"])["documents"])[0])["end"] = 99
		}},
		{"denied", func(m *materials, p *projectState) {
			fleet.Object(fleet.Elements(fleet.Object(m.draft["readEvidence"])["documents"])[0])["path"] = "private/secret.txt"
		}},
		{"read failure", func(m *materials, p *projectState) { e := p.entries["src/example.go"]; e.Size++; p.entries[e.Path] = e }},
		{"outline", func(m *materials, p *projectState) {
			fleet.Object(fleet.Elements(fleet.Object(m.draft["readEvidence"])["documents"])[0])["path"] = "repo-index"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, p := evidenceFixture(t)
			tc.mutate(m, p)
			if err := m.verifyReadEvidence(context.Background(), p); err != nil {
				t.Fatal(err)
			}
			data, _, _ := m.data(false)
			if len(m.evidence.documents) != 0 || len(m.evidence.facts) != 0 || len(m.evidence.rejected) == 0 {
				t.Fatalf("invalid evidence: %+v", m.evidence)
			}
			if !strings.Contains(fmt.Sprint(data["readEvidence"]), "reason") {
				t.Fatalf("reason missing: %v", data)
			}
		})
	}
}

func TestReadEvidenceFactRequiresEverySource(t *testing.T) {
	m, p := evidenceFixture(t)
	e := fleet.Object(m.draft["readEvidence"])
	e["documents"] = append(fleet.Elements(e["documents"]), Record{"id": "d2", "project": p.Name, "path": "src/example.go", "revision": p.Revision, "start": 1, "end": 1, "text": "wrong"})
	e["facts"] = []any{Record{"statement": "combined", "documents": []any{"d1", "d2"}}}
	if err := m.verifyReadEvidence(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if len(m.evidence.documents) != 1 || len(m.evidence.facts) != 0 || len(m.evidence.rejected) == 0 {
		t.Fatalf("partly invalid sources: %+v", m.evidence)
	}
}

func TestReadEvidenceDeliveryBoundary(t *testing.T) {
	m, p := evidenceFixture(t)
	if err := m.verifyReadEvidence(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	_, shown, bodies := m.data(false)
	m.addDeliveredBodies(nil, bodies)
	if len(bodies) != 0 {
		t.Fatalf("before delivery: %v", bodies)
	}
	m.addEvidenceShown(shown, bodies)
	if len(bodies) != 1 || !bodies["owner/app:src/example.go"] {
		t.Fatalf("after delivery: %v", bodies)
	}
	for _, tc := range []struct {
		file        string
		wantProblem bool
	}{{"src/example.go:2-2", false}, {"src/example.go:1-2", true}, {"src/example.go（全文）", true}, {"src/example.go", true}} {
		problem := m.evidenceRangeProblem(m.draft, Record{"reviewedFiles": []any{tc.file}}, m.evidenceReviewDelivery(shown, nil))
		if (problem != "") != tc.wantProblem {
			t.Fatalf("%s: %q", tc.file, problem)
		}
	}
	full, _, err := m.read(context.Background(), ReadRequest{File: "src/example.go", Mode: "full"})
	if err != nil || full.Reason != "" {
		t.Fatalf("full read: %+v %v", full, err)
	}
	if problem := m.evidenceRangeProblem(m.draft, Record{"reviewedFiles": []any{"src/example.go"}}, m.evidenceReviewDelivery(shown, nil)); problem == "" {
		t.Fatal("undelivered full read accepted")
	}
	shown[documentKey(full)] = true
	if problem := m.evidenceRangeProblem(m.draft, Record{"reviewedFiles": []any{"src/example.go"}}, m.evidenceReviewDelivery(shown, nil)); problem != "" {
		t.Fatalf("delivered full read rejected: %s", problem)
	}
	doc := m.evidence.documents[0]
	for _, tc := range []struct {
		name string
		docs []Document
		sent map[string]bool
	}{
		{"path only", nil, map[string]bool{documentKey(doc): true}},
		{"outline", []Document{{Project: doc.Project, Path: doc.Path, Request: ReadRequest{Mode: "outline"}}}, map[string]bool{}},
		{"undelivered", []Document{doc}, map[string]bool{}},
		{"outside", []Document{doc}, map[string]bool{"other range": true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m.evidence.documents = tc.docs
			b := map[string]bool{}
			m.addDeliveredBodies(&sessionState{ID: "session", Sent: tc.sent}, b)
			if len(b) != 0 {
				t.Fatalf("unexpected reviewed: %v", b)
			}
		})
	}
	m.evidence.documents = []Document{doc}
	bodies = map[string]bool{}
	m.state.Delivered = map[string]bool{documentKey(doc): true}
	m.addDeliveredBodies(&sessionState{Sent: map[string]bool{documentKey(doc): true}}, bodies)
	if len(bodies) != 0 {
		t.Fatalf("new conversation used old delivery: %v", bodies)
	}
}

func TestReadEvidenceRespectsReadBudget(t *testing.T) {
	m, p := evidenceFixture(t)
	p.Reads = []Document{{Project: p.Name, Path: "large.txt", Request: ReadRequest{Mode: "full"}, Text: strings.Repeat("x", maxProject-10)}}
	if err := m.verifyReadEvidence(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if len(m.evidence.documents) != 1 {
		t.Fatalf("evidence unavailable: %+v", m.evidence)
	}
	doc, _, err := m.read(context.Background(), ReadRequest{File: "src/example.go", Mode: "full", Context: 5})
	if err != nil || doc.Reason != "total" {
		t.Fatalf("project limit: %+v %v", doc, err)
	}
}

func TestReadEvidenceAbsentAndResume(t *testing.T) {
	ctx := context.Background()
	m, p := evidenceFixture(t)
	savedEvidence := m.draft["readEvidence"]
	delete(m.draft, "readEvidence")
	if err := m.bootstrap(ctx, p.Name); err != nil {
		t.Fatal(err)
	}
	if err := m.seed(ctx); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, d := range p.Reads {
		if d.Path == "src/example.go" && d.Request.Mode == "full" {
			found = true
		}
	}
	if !found {
		t.Fatal("normal seed missing")
	}
	if _, ok := func() (any, bool) { d, _, _ := m.data(false); v, ok := d["readEvidence"]; return v, ok }(); ok {
		t.Fatal("absent evidence appeared")
	}
	m, p = evidenceFixture(t)
	m.draft["readEvidence"] = savedEvidence
	if err := m.bootstrap(ctx, p.Name); err != nil {
		t.Fatal(err)
	}
	if err := m.seed(ctx); err != nil {
		t.Fatal(err)
	}
	_, shown, _ := m.data(true)
	if err := m.rememberDelivered(ctx, shown); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(m.draft["progress"])
	var progress map[string]any
	if err := json.Unmarshal(raw, &progress); err != nil {
		t.Fatal(err)
	}
	draft := copyRecord(m.draft)
	draft["progress"] = progress
	restored, err := m.service.newMaterials(draft, map[string]any{"repositories": []any{Record{"name": p.Name}}})
	if err != nil {
		t.Fatal(err)
	}
	restored.state.Projects[p.Name].entries = p.entries
	m = restored
	p = m.state.Projects[p.Name]
	if err := m.bootstrap(ctx, p.Name); err != nil {
		t.Fatal(err)
	}
	if err := m.seed(ctx); err != nil {
		t.Fatal(err)
	}
	data, _, bodies := m.data(true)
	m.addDeliveredBodies(nil, bodies)
	if len(bodies) != 0 && bodies["owner/app:src/example.go"] {
		t.Fatal("new conversation counted before delivery")
	}
	if !strings.Contains(fmt.Sprint(data["readEvidence"]), "reported fact") {
		t.Fatalf("fact lost: %v", data)
	}
	initial := map[string]bool{}
	for _, doc := range p.Reads {
		initial[doc.Path] = true
	}
	if !initial["AGENTS.md"] || !initial["README.md"] {
		t.Fatalf("initial documents lost: %v", initial)
	}
	outside, fresh, err := m.read(ctx, ReadRequest{File: "src/example.go", Mode: "lines", Start: 1, End: 1, Context: 5})
	if err != nil || !fresh || outside.Text != "1: first" {
		t.Fatalf("outside range: %+v fresh=%v err=%v", outside, fresh, err)
	}
	_, shown, _ = m.data(false)
	if problem := m.evidenceRangeProblem(m.draft, Record{"reviewedFiles": []any{"src/example.go:1-1"}}, m.evidenceReviewDelivery(shown, nil)); problem != "" {
		t.Fatalf("ordinary range rejected: %s", problem)
	}
	if problem := m.evidenceRangeProblem(m.draft, Record{"reviewedFiles": []any{"src/example.go:3-3"}}, m.evidenceReviewDelivery(shown, nil)); problem == "" {
		t.Fatal("unread range counted after a different ordinary read")
	}
	p.Revision = strings.Repeat("b", 40)
	if err := m.verifyReadEvidence(ctx, p); err != nil {
		t.Fatal(err)
	}
	if len(m.evidence.documents) != 0 || len(m.evidence.facts) != 0 {
		t.Fatal("old revision reused")
	}
}

func TestReadEvidenceReplyDelivery(t *testing.T) {
	m, p := evidenceFixture(t)
	evidence := m.draft["readEvidence"]
	delete(m.draft, "readEvidence")
	m.draft["messages"] = []any{Record{"role": "user", "text": "不足資料", "readEvidence": evidence}}
	if strings.Contains(prompt(m.draft, Record{}, nil, 0, nil, ""), "second") {
		t.Fatal("unverified evidence leaked into conversation input")
	}
	if err := m.verifyReadEvidence(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if len(m.evidence.documents) != 1 {
		t.Fatalf("verified: %+v", m.evidence)
	}
	_, shown, bodies := m.data(false)
	m.addEvidenceShown(shown, bodies)
	if !bodies["owner/app:src/example.go"] {
		t.Fatal("body not delivered")
	}
	if problem := m.evidenceRangeProblem(m.draft, Record{"reviewedFiles": []any{"src/example.go:1-2"}}, m.evidenceReviewDelivery(shown, nil)); problem == "" {
		t.Fatal("outside range accepted")
	}
	fleet.Object(fleet.Elements(fleet.Object(evidence)["documents"])[0])["text"] = "wrong"
	if err := m.verifyReadEvidence(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if len(m.evidence.documents) != 0 || len(m.evidence.rejected) == 0 {
		t.Fatalf("mismatch accepted: %+v", m.evidence)
	}
}

func TestReadEvidenceReplyDeliveryPartial(t *testing.T) {
	m, p := evidenceFixture(t)
	initial := m.draft["readEvidence"]
	second := Record{"version": 1, "documents": []any{Record{"id": "d1", "project": "owner/app", "path": "src/example.go", "revision": evidenceRevision, "start": 3, "end": 3, "text": "third"}}, "facts": []any{Record{"statement": "later fact", "documents": []any{"d1"}}}}
	m.draft["messages"] = []any{Record{"role": "user", "text": "次の資料", "readEvidence": second}}
	if err := m.verifyReadEvidence(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if len(m.evidence.sources) != 2 || len(m.evidence.facts) != 2 || m.evidence.sources[0]["id"] == m.evidence.sources[1]["id"] || m.evidence.facts[0].Documents[0] != m.evidence.sources[0]["id"] || m.evidence.facts[1].Documents[0] != m.evidence.sources[1]["id"] {
		t.Fatalf("source association: %+v", m.evidence)
	}
	shown := map[string]bool{documentKey(m.evidence.documents[0]): true}
	bodies := map[string]bool{"owner/app:src/example.go": true}
	if problem := reviewEvidenceProblem(m.draft, Record{"reviewedFiles": []any{"src/example.go:3-3"}}, m, bodies, m.evidenceReviewDelivery(shown, nil)); problem == "" {
		t.Fatal("undelivered range counted as reviewed")
	}
	if problem := reviewEvidenceProblem(m.draft, Record{"reviewedFiles": []any{"src/example.go:2-2"}}, m, bodies, m.evidenceReviewDelivery(shown, nil)); problem != "" {
		t.Fatalf("delivered range rejected: %s", problem)
	}
	// A later reply must not change the original declaration in the saved conversation.
	if fleet.Object(fleet.Elements(fleet.Object(initial)["documents"])[0])["id"] != "d1" {
		t.Fatal("original declaration changed")
	}
}

func TestReviewedEvidenceCombinesDeliveredLines(t *testing.T) {
	for _, tc := range []struct {
		name, ordinaryMode, claim, source, ordinaryText                                    string
		notDelivered, carryNotDelivered, staleRevision, differentHash, legacy, wantProblem bool
	}{
		{name: "adjacent line and carry", ordinaryMode: "lines", claim: "src/example.go:1-2"},
		{name: "adjacent CRLF lines", ordinaryMode: "lines", claim: "src/example.go:1-2", source: "first\r\nsecond\r\nthird\r\n"},
		{name: "adjacent keyword and carry", ordinaryMode: "keyword", claim: "owner/app:src/example.go:1-2"},
		{name: "pending answer without saved combination", ordinaryMode: "lines", claim: "src/example.go:1-2", legacy: true, wantProblem: true},
		{name: "unread line between shown lines", ordinaryMode: "keyword", claim: "src/example.go:1-4", source: "first\nsecond\nmissing\nfirst again\n", ordinaryText: "1: first\n4: first again", wantProblem: true},
		{name: "ordinary body not delivered", ordinaryMode: "lines", claim: "src/example.go:1-2", notDelivered: true, wantProblem: true},
		{name: "carried body only delivered in previous session", ordinaryMode: "lines", claim: "src/example.go:1-2", carryNotDelivered: true, wantProblem: true},
		{name: "old ordinary revision", ordinaryMode: "lines", claim: "src/example.go:1-2", staleRevision: true, wantProblem: true},
		{name: "different full file hash", ordinaryMode: "lines", claim: "src/example.go:1-2", differentHash: true, wantProblem: true},
		{name: "whole file needs a full read", ordinaryMode: "lines", claim: "src/example.go（全文）", wantProblem: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			source := tc.source
			if source == "" {
				source = "first\nsecond\nthird\n"
			}
			m, p := evidenceSourceFixture(t, source)
			if err := m.verifyReadEvidence(ctx, p); err != nil {
				t.Fatal(err)
			}
			request := ReadRequest{File: "src/example.go", Mode: tc.ordinaryMode, Start: 1, End: 1}
			if tc.ordinaryMode == "keyword" {
				request.End, request.Keyword = 4, "first"
			}
			wantText := tc.ordinaryText
			if wantText == "" {
				wantText = "1: first"
			}
			ordinary, fresh, err := m.read(ctx, request)
			if err != nil || !fresh || ordinary.Reason != "" || ordinary.Text != wantText {
				t.Fatalf("ordinary read: %+v fresh=%v err=%v", ordinary, fresh, err)
			}
			if tc.staleRevision {
				ordinary.Version = strings.Repeat("b", 40)
			}
			if tc.differentHash {
				ordinary.SHA256 = digest("different source")
			}
			p.Reads = []Document{ordinary}
			m.state.Delivered = map[string]bool{documentKey(ordinary): !tc.notDelivered}
			carried := m.evidence.documents[0]
			// A carried body can still contribute when it was sent in the active session.
			session := &sessionState{ID: "active", Sent: map[string]bool{documentKey(carried): !tc.carryNotDelivered}}
			m.state.Delivered[documentKey(carried)] = true
			bodies := map[string]bool{}
			m.addDeliveredBodies(session, bodies)
			delivery := m.evidenceReviewDelivery(nil, session)
			if tc.legacy {
				delivery = savedEvidenceReviewDelivery(&readBudget{}, m, session)
			}
			problem := reviewEvidenceProblem(m.draft, Record{"reviewedFiles": []any{tc.claim}}, m, bodies, delivery)
			if (problem != "") != tc.wantProblem {
				t.Fatalf("claim %q: %q (want problem: %v)", tc.claim, problem, tc.wantProblem)
			}
		})
	}
}

func TestReviewedEvidenceKeepsDifferentLineNumberingSeparate(t *testing.T) {
	ctx := context.Background()
	m, p := evidenceSourceFixture(t, "first\rsecond\nthird\nfourth\n")
	request := ReadRequest{File: p.Name + ":src/example.go", Mode: "lines", Start: 2, End: 2, Context: 5}
	ordinary, _, err := m.read(ctx, request)
	if err != nil || ordinary.Text != "2: third" {
		t.Fatalf("ordinary second line: %+v err=%v", ordinary, err)
	}
	request.Start, request.End = 3, 3
	undelivered, _, err := m.read(ctx, request)
	if err != nil || undelivered.Text != "3: fourth" {
		t.Fatalf("ordinary third line: %+v err=%v", undelivered, err)
	}
	declaration := fleet.Object(fleet.Elements(fleet.Object(m.draft["readEvidence"])["documents"])[0])
	declaration["start"], declaration["end"], declaration["text"] = 3, 3, "third"
	if err := m.verifyReadEvidence(ctx, p); err != nil {
		t.Fatal(err)
	}
	if len(m.evidence.documents) != 1 || m.evidence.documents[0].Text != "3: third" {
		t.Fatalf("carried third line: %+v", m.evidence.documents)
	}
	shown := map[string]bool{documentKey(ordinary): true, documentKey(m.evidence.documents[0]): true}
	m.state.Delivered = map[string]bool{documentKey(undelivered): true}
	answer := Record{"reviewedFiles": []any{"src/example.go:2-3"}}
	if problem := m.evidenceRangeProblem(m.draft, answer, m.evidenceReviewDelivery(shown, nil)); problem == "" {
		t.Fatal("different line numbering covered an unshown line")
	}
	request.Start = 2
	both, _, err := m.read(ctx, request)
	if err != nil || both.Text != "2: third\n3: fourth" {
		t.Fatalf("ordinary range: %+v err=%v", both, err)
	}
	shown[documentKey(both)] = true
	if problem := m.evidenceRangeProblem(m.draft, answer, m.evidenceReviewDelivery(shown, nil)); problem != "" {
		t.Fatalf("ordinary lines with consistent numbering rejected: %s", problem)
	}
}

func TestOrdinaryReadKeepsLegacyDeliveryWithoutCarriedEvidence(t *testing.T) {
	ctx := context.Background()
	m, p := evidenceSourceFixture(t, "first\rsecond\nthird\nfourth\n")
	delete(m.draft, "readEvidence")
	// Restore a prior ordinary read whose body is omitted from compacted input.
	legacy := Document{Project: p.Name, Path: "src/example.go", Version: p.Revision, SHA256: digest("first\rsecond\nthird\nfourth\n"),
		Request: ReadRequest{File: p.Name + ":src/example.go", Mode: "lines", Start: 2, End: 2, Context: 5}}
	p.Reads = []Document{legacy}
	m.state.Delivered = map[string]bool{documentKey(legacy): true}
	if err := m.restoreReads(ctx, p.Name, p); err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.read(ctx, ReadRequest{File: "README.md", Mode: "full"}); err != nil {
		t.Fatal(err)
	}
	_, _, bodies := m.data(true, &sessionState{ID: "session", Sent: m.state.Delivered})
	if bodies[p.Name+":src/example.go"] {
		t.Fatal("fixture still shows the old body")
	}
	m.addDeliveredBodies(nil, bodies)
	answer := Record{"reviewedFiles": []any{"src/example.go:2-2"}}
	if problem := reviewEvidenceProblem(m.draft, answer, m, bodies, evidenceDelivery{}); problem != "" {
		t.Fatalf("legacy delivery rejected: %s", problem)
	}
}
