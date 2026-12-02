package consultationai

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"issue-desk-intake/server/internal/ai"
	"issue-desk-intake/server/internal/auth"
	"issue-desk-intake/server/internal/consultations"
	"issue-desk-intake/server/internal/fleet"
	"issue-desk-intake/server/internal/gitea"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadEvidenceReplyDeliveryEndToEnd(t *testing.T) {
	for _, tc := range []struct {
		name, text, revision, reviewed string
		delivered, readFirst           bool
		pending                        string
	}{
		{"matching", "second", evidenceRevision, "src/example.go:2-2", true, false, ""},
		{"wrong text", "not in source", evidenceRevision, "src/example.go:2-2", false, false, ""},
		{"wrong revision", "second", strings.Repeat("b", 40), "src/example.go:2-2", false, false, ""},
		{"outside range", "second", evidenceRevision, "src/example.go:1-2", false, false, ""},
		{"adjacent ordinary and carried lines", "second", evidenceRevision, "src/example.go:1-2", true, true, ""},
		{"saved answer with both deliveries", "second", evidenceRevision, "src/example.go:1-2", true, false, "both"},
		{"saved answer without carried delivery", "second", evidenceRevision, "src/example.go:1-2", false, false, "ordinary"},
		{"old saved answer with general history only", "second", evidenceRevision, "src/example.go:2-2", false, false, "legacy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			inputs := []string{}
			s, d := testServiceSource(t, func(_ context.Context, r ai.Request) (ai.Answer, error) {
				inputs = append(inputs, r.Input)
				v := reply()
				if tc.pending != "" {
					v["reviewedFiles"] = []any{}
					v["reply"] = "配信を確認し直しました"
					return measuredAnswer(v), nil
				}
				if tc.readFirst && len(inputs) == 1 {
					v["readFiles"] = []any{Record{"file": "src/example.go", "mode": "lines", "start": 1, "end": 1}}
					return measuredAnswer(v), nil
				}
				v["reviewedFiles"] = []any{tc.reviewed}
				v["reply"] = "返信を確認しました"
				return measuredAnswer(v), nil
			}, "intro\n")
			files := map[string]string{"README.md": "intro\n", "src/example.go": "first\nsecond\nthird\n"}
			blobs := map[string]string{}
			entries := []any{}
			for path, body := range files {
				sha := fixtureSHA(body)
				blobs[sha] = body
				entries = append(entries, map[string]any{"path": path, "type": "blob", "mode": "100644", "sha": sha, "size": len(body)})
			}
			token := filepath.Join(t.TempDir(), "token")
			if err := os.WriteFile(token, []byte("fixture"), 0600); err != nil {
				t.Fatal(err)
			}
			client, err := gitea.New("https://gitea.invalid", token, transportFunc(func(r *http.Request) (*http.Response, error) {
				w := httptest.NewRecorder()
				w.Header().Set("Content-Type", "application/json")
				switch {
				case strings.HasSuffix(r.URL.Path, "/repos/owner/app"):
					fmt.Fprint(w, `{"default_branch":"trunk"}`)
				case strings.Contains(r.URL.Path, "/branches/"):
					json.NewEncoder(w).Encode(map[string]any{"commit": map[string]any{"id": evidenceRevision}})
				case strings.Contains(r.URL.Path, "/git/trees/"):
					json.NewEncoder(w).Encode(map[string]any{"tree": entries, "truncated": false})
				case strings.Contains(r.URL.Path, "/git/blobs/"):
					key := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
					json.NewEncoder(w).Encode(map[string]any{"encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(blobs[key]))})
				case strings.HasSuffix(r.URL.Path, "/commits"):
					fmt.Fprint(w, `[]`)
				default:
					http.Error(w, "missing", 404)
				}
				return w.Result(), nil
			}))
			if err != nil {
				t.Fatal(err)
			}
			s.options.Gitea = client
			d["status"] = "draft"
			d["owner"] = "token:one"
			if !tc.readFirst {
				d["consultationBudget"] = Record{"contextRead": Record{"rounds": 12, "ended": true, "inputs": []any{digest("依頼")}}}
			}
			if _, err = s.options.Records.Change(ctx, "drafts", draftID, func(*sql.Tx, Record) (Record, error) { return d, nil }); err != nil {
				t.Fatal(err)
			}
			cs, err := consultations.New(consultations.Options{Records: s.options.Records, Auth: &auth.Authenticator{}, Project: func(string) error { return nil }, Start: func(_ context.Context, _ string, d consultations.Record, _ auth.Principal) (consultations.Record, error) {
				return d, nil
			}})
			if err != nil {
				t.Fatal(err)
			}
			ev := Record{"version": 1, "documents": []any{Record{"id": "d1", "project": "owner/app", "path": "src/example.go", "revision": tc.revision, "start": 2, "end": 2, "text": tc.text}}, "facts": []any{Record{"statement": "fact for reply", "documents": []any{"d1"}}}}
			_, err = cs.Chat(ctx, draftID, consultations.Record{"messageId": "22222222-2222-4222-8222-222222222222", "text": "不足分です", "expectedRevision": 0, "readEvidence": ev}, auth.Principal{Kind: auth.PC, TokenID: "one"})
			if err != nil {
				t.Fatal(err)
			}
			saved, found, err := s.options.Records.Get(ctx, "drafts", draftID)
			if err != nil || !found {
				t.Fatal(err)
			}
			if tc.pending != "" {
				savePendingEvidenceAnswer(t, s, saved, tc.reviewed, tc.pending)
			}
			result, turnErr := s.Turn(ctx, saved)
			if tc.pending != "" {
				wantReply, wantCalls := "配信を確認し直しました", 1
				if tc.delivered {
					wantReply, wantCalls = "返信を確認しました", 0
				}
				if turnErr != nil || fleet.Text(result["reply"]) != wantReply || len(inputs) != wantCalls {
					t.Fatalf("saved answer: calls=%d reply=%v err=%v", len(inputs), result["reply"], turnErr)
				}
				return
			}
			if len(inputs) == 0 {
				t.Fatalf("no AI call: %v", turnErr)
			}
			received := strings.Contains(inputs[0], "2: second") && strings.Contains(inputs[0], "fact for reply")
			if received != (tc.text == "second" && tc.revision == evidenceRevision) {
				t.Fatalf("received=%v input=%s", received, inputs[0])
			}
			if tc.text == "not in source" && strings.Contains(inputs[0], "not in source") {
				t.Fatal("unverified text reached AI")
			}
			if tc.readFirst && (len(inputs) != 2 || !strings.Contains(inputs[1], "1: first")) {
				t.Fatalf("ordinary body not delivered before review: %v", inputs)
			}
			if tc.delivered {
				if turnErr != nil || fleet.Text(result["reply"]) != "返信を確認しました" {
					t.Fatalf("result=%v err=%v", result, turnErr)
				}
			} else if turnErr == nil && (result["ready"] != false || len(fleet.Elements(result["questionReasons"])) == 0) {
				t.Fatalf("unconfirmed range accepted: %v", result)
			}
		})
	}
}

func savePendingEvidenceAnswer(t *testing.T, s *Service, d Record, reviewed, pending string) {
	t.Helper()
	ctx := context.Background()
	config, err := s.options.Config(ctx)
	if err != nil {
		t.Fatal(err)
	}
	m, err := s.prepareMaterials(ctx, d, config, &sessionState{})
	if err != nil {
		t.Fatal(err)
	}
	ordinary, _, err := m.read(ctx, ReadRequest{File: "src/example.go", Mode: "lines", Start: 1, End: 1, Context: 5})
	if err != nil || ordinary.Reason != "" || len(m.evidence.documents) != 1 {
		t.Fatalf("fixture read: ordinary=%+v evidence=%+v err=%v", ordinary, m.evidence.documents, err)
	}
	carried := m.evidence.documents[0]
	if err := m.rememberDelivered(ctx, map[string]bool{documentKey(ordinary): true, documentKey(carried): true}); err != nil {
		t.Fatal(err)
	}
	answer := reply()
	answer["reply"], answer["reviewedFiles"] = "返信を確認しました", []any{reviewed}
	read := Record{"answerPending": true, "lastReply": answer, "inputs": []any{digest("依頼"), digest("不足分です")}}
	if pending != "legacy" {
		keys := []string{documentKey(ordinary)}
		if pending == "both" {
			keys = append(keys, documentKey(carried))
		}
		read["answerEvidenceDelivered"] = keys
	}
	if err := s.save(ctx, d, Record{"consultationBudget": Record{"calls": 1, "weighted": 0, "unknownCalls": 0, "contextRead": read}}); err != nil {
		t.Fatal(err)
	}
}
