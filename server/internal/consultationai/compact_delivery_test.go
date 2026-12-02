package consultationai

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"issue-desk-intake/server/internal/ai"
	"issue-desk-intake/server/internal/auth"
	"issue-desk-intake/server/internal/consultations"
	"issue-desk-intake/server/internal/fleet"
	"issue-desk-intake/server/internal/gitea"
	"issue-desk-intake/server/internal/models"
)

func compactFixture(t *testing.T, runner callFunc, oldSize, freshSize int) (*Service, Record, []Document) {
	t.Helper()
	s, d := testServiceSource(t, runner, "OLD_BODY_"+strings.Repeat("x", oldSize))
	s.options.Reference = func(_ context.Context, _ Record, name string) (Reference, error) {
		return Reference{Version: "fixture", Text: name + "_BODY_" + strings.Repeat("y", freshSize)}, nil
	}
	cfg, _ := s.options.Config(t.Context())
	m, err := s.newMaterials(d, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err = m.bootstrap(t.Context(), "owner/app"); err != nil {
		t.Fatal(err)
	}
	old, _, err := m.read(t.Context(), ReadRequest{File: "README.md", Mode: "full"})
	if err != nil {
		t.Fatal(err)
	}
	m.state.Delivered = map[string]bool{documentKey(old): true}
	var docs []Document
	for _, name := range []string{"gitea-api", "measurement", "rework-by-size"} {
		doc, _, err := m.read(t.Context(), ReadRequest{File: name, Mode: "full"})
		if err != nil {
			t.Fatal(err)
		}
		docs = append(docs, doc)
	}
	if err = m.persist(t.Context()); err != nil {
		t.Fatal(err)
	}
	base := s.options.Config
	s.options.Config = func(ctx context.Context) (map[string]any, error) {
		c, e := base(ctx)
		fleet.Object(c["intake"])["maxInputChars"] = 60000
		fleet.Object(c["intake"])["maxInputBytes"] = 200000
		return c, e
	}
	return s, d, docs
}

func TestCompactDeliversAllNewBodies(t *testing.T) {
	var input string
	s, d, docs := compactFixture(t, func(_ context.Context, r ai.Request) (ai.Answer, error) {
		input = r.Input
		return measuredAnswer(reply()), nil
	}, 50000, 100)
	if _, err := s.Turn(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	for _, doc := range docs {
		if !strings.Contains(input, doc.Path+"_BODY_") {
			t.Fatalf("missing %s", doc.Path)
		}
	}
	if strings.Contains(input, "OLD_BODY_") {
		t.Fatal("old body retained")
	}
	saved, _, err := s.options.Records.Get(t.Context(), "drafts", draftID)
	if err != nil {
		t.Fatal(err)
	}
	delivered := fleet.Object(fleet.Object(saved["progress"])["delivered"])
	for _, doc := range docs {
		if delivered[documentKey(doc)] != true {
			t.Fatalf("missing delivered key %s", doc.Path)
		}
	}
}

func TestCompactRerequestUsesSavedBody(t *testing.T) {
	calls := 0
	var counts []int
	var inputs []string
	s, d, docs := compactFixture(t, func(_ context.Context, r ai.Request) (ai.Answer, error) {
		inputs = append(inputs, r.Input)
		counts = append(counts, calls)
		a := reply()
		if len(inputs) == 1 {
			if r.OnSession == nil {
				t.Fatal("session callback missing")
			}
			if err := r.OnSession("11111111-1111-4111-8111-111111111112"); err != nil {
				t.Fatal(err)
			}
			a["readFiles"] = []any{Record{"file": "gitea-api", "mode": "full", "context": 0}}
		} else if !r.Resume {
			t.Fatal("rerequest did not resume the session")
		}
		return measuredAnswer(a), nil
	}, 50000, 15000)
	progress := d["progress"].(contextState)
	progress.Delivered[documentKey(docs[0])] = true
	if err := s.save(t.Context(), d, Record{"progress": progress}); err != nil {
		t.Fatal(err)
	}
	original := s.options.Reference
	s.options.Reference = func(ctx context.Context, d Record, name string) (Reference, error) {
		calls++
		return original(ctx, d, name)
	}
	if _, err := s.Turn(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	if len(inputs) < 2 || strings.Contains(inputs[0], "gitea-api_BODY_") || !strings.Contains(inputs[1], "gitea-api_BODY_") {
		t.Fatalf("rerequest inputs: %d", len(inputs))
	}
	if counts[0] != counts[1] {
		t.Fatalf("reference fetches changed: %v", counts)
	}
}

func TestCompactRerequestRecoversAfterInterruption(t *testing.T) {
	for _, point := range []string{"answer_saved", "read_started", "read_started_new_input", "read_checkpointed"} {
		t.Run(point, func(t *testing.T) {
			calls := 0
			var inputs []string
			s, d, docs := compactFixture(t, func(_ context.Context, r ai.Request) (ai.Answer, error) {
				inputs = append(inputs, r.Input)
				a := reply()
				if len(inputs) == 1 {
					a["readFiles"] = []any{Record{"file": "gitea-api", "mode": "full", "context": 0}}
				}
				return measuredAnswer(a), nil
			}, 50000, 15000)
			progress := d["progress"].(contextState)
			progress.Delivered[documentKey(docs[0])] = true
			if err := s.save(t.Context(), d, Record{"progress": progress}); err != nil {
				t.Fatal(err)
			}
			original := s.options.Reference
			s.options.Reference = func(ctx context.Context, d Record, name string) (Reference, error) {
				if name == "gitea-api" {
					calls++
				}
				return original(ctx, d, name)
			}
			condition := `(NEW.json::jsonb #> '{consultationBudget,contextRead,active}') IS NOT NULL AND (OLD.json::jsonb #> '{consultationBudget,contextRead,active}') IS NULL`
			if point != "answer_saved" {
				condition = `(NEW.json::jsonb #> '{consultationBudget,contextRead,active}') IS NOT NULL AND COALESCE((NEW.json::jsonb #>> '{progress,rounds}')::int, 0) > COALESCE((OLD.json::jsonb #>> '{progress,rounds}')::int, 0)`
			}
			if point == "read_checkpointed" {
				condition = `(OLD.json::jsonb #> '{consultationBudget,contextRead,active,pending}') = '[]'::jsonb AND (NEW.json::jsonb #> '{consultationBudget,contextRead,active,pending}') = '[]'::jsonb`
			}
			_, err := s.options.Records.DB.ExecContext(t.Context(), `CREATE FUNCTION interrupt_compact() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF `+condition+` THEN RAISE EXCEPTION 'interrupt compact'; END IF; RETURN NEW; END $$; CREATE TRIGGER interrupt_compact BEFORE UPDATE ON drafts FOR EACH ROW EXECUTE FUNCTION interrupt_compact()`)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.Turn(t.Context(), d); err == nil || !strings.Contains(err.Error(), "interrupt compact") {
				t.Fatalf("unexpected interruption: %v", err)
			}
			if len(inputs) != 1 || strings.Contains(inputs[0], "gitea-api_BODY_") {
				t.Fatalf("first compact call did not omit body: %d", len(inputs))
			}
			before := calls
			if _, err := s.options.Records.DB.ExecContext(t.Context(), `DROP TRIGGER interrupt_compact ON drafts`); err != nil {
				t.Fatal(err)
			}
			saved, _, err := s.options.Records.Get(t.Context(), "drafts", draftID)
			if err != nil {
				t.Fatal(err)
			}
			views, err := consultations.New(consultations.Options{Records: s.options.Records, Auth: &auth.Authenticator{}, Project: func(string) error { return nil }})
			if err != nil {
				t.Fatal(err)
			}
			view := views.DraftView(saved, auth.Principal{Kind: auth.Screen}, "")
			if strings.Contains(string(marshal(view)), "gitea-api_BODY_") {
				t.Fatal("recovery body exposed in draft view")
			}
			if point == "read_started_new_input" {
				messages := append(fleet.Elements(saved["messages"]), Record{"role": "user", "id": "u2", "text": "補足です"})
				if err := s.save(t.Context(), saved, Record{"messages": messages}); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := s.Turn(t.Context(), saved); err != nil {
				t.Fatal(err)
			}
			if len(inputs) != 2 || !strings.Contains(inputs[1], "gitea-api_BODY_") {
				t.Fatalf("resumed input missing requested body: %d", len(inputs))
			}
			if calls != before {
				t.Fatalf("reference fetched again: before=%d after=%d", before, calls)
			}
		})
	}
}

func TestCompactOverflowDoesNotMarkUndelivered(t *testing.T) {
	split := false
	s, d, docs := compactFixture(t, func(_ context.Context, r ai.Request) (ai.Answer, error) {
		if !strings.Contains(r.Input, "資料本文を読まず") {
			t.Fatal("unexpected normal call")
		}
		return measuredAnswer(map[string]any{"parts": []any{"src/a.go", "別の要件"}}), nil
	}, 50000, 20000)
	d["messages"] = []any{Record{"role": "user", "id": "u", "text": "src/a.go " + strings.Repeat("依頼", 100)}}
	d["changeScope"] = Record{"paths": []any{"gitea-api", "measurement", "rework-by-size"}}
	s.options.Split = func(_ context.Context, _ Record, _ []string) (Record, error) {
		split = true
		return Record{"recovered": true}, nil
	}
	_, err := s.Turn(t.Context(), d)
	if err != nil {
		t.Fatal(err)
	}
	if !split {
		t.Fatal("split not called")
	}
	saved, _, err := s.options.Records.Get(t.Context(), "drafts", draftID)
	if err != nil {
		t.Fatal(err)
	}
	delivered := fleet.Object(fleet.Object(saved["progress"])["delivered"])
	for _, doc := range docs {
		if delivered[documentKey(doc)] == true {
			t.Fatalf("marked undelivered %s", doc.Path)
		}
	}
}

func TestCompactInputWithoutResumableSessionRetainsBodies(t *testing.T) {
	doc := Document{Project: "owner/app", Path: "a.go", Text: "file contents", Request: ReadRequest{File: "a.go", Mode: "full"}}
	m := &materials{state: contextState{Projects: map[string]*projectState{"owner/app": {Reads: []Document{doc}}}}}
	d := Record{"project": "owner/app"}
	for _, tc := range []struct {
		name     string
		state    *sessionState
		wantBody bool
	}{
		{"new conversation", &sessionState{Sent: map[string]bool{documentKey(doc): true}}, true},
		{"continued conversation", &sessionState{ID: "active", Sent: map[string]bool{documentKey(doc): true}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data, shown, _ := m.data(true, tc.state)
			if shown[documentKey(doc)] != tc.wantBody {
				t.Fatalf("compact body presence = %v", shown[documentKey(doc)])
			}
			input := resumedPrompt(prompt(d, data, nil, 0, nil, ""), d, m, tc.state, shown, turnPromptState{})
			if strings.Contains(input, doc.Text) != tc.wantBody {
				t.Fatalf("body presence = %v, want %v", strings.Contains(input, doc.Text), tc.wantBody)
			}
		})
	}
}

// ephemeralCompactService exercises the production Turn and read paths with a
// private, in-memory draft and a synthetic repository served by the test transport.
func ephemeralCompactService(t *testing.T, body string, runner callFunc, extraFiles ...map[string]string) (*Service, Record, Document) {
	t.Helper()
	dir := t.TempDir()
	token := filepath.Join(dir, "fixture-token")
	if err := os.WriteFile(token, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{"README.md": body}
	if len(extraFiles) > 0 {
		for path, content := range extraFiles[0] {
			files[path] = content
		}
	}
	contents := map[string]string{}
	tree := []any{}
	for path, content := range files {
		sha := fixtureSHA(content)
		contents[sha] = content
		tree = append(tree, map[string]any{"path": path, "type": "blob", "mode": "100644", "sha": sha, "size": len(content)})
	}
	revision := strings.Repeat("a", 40)
	client, err := gitea.New("https://gitea.invalid", token, transportFunc(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/repos/owner/app"):
			fmt.Fprint(w, `{"default_branch":"trunk"}`)
		case strings.Contains(r.URL.Path, "/branches/"):
			json.NewEncoder(w).Encode(map[string]any{"commit": map[string]any{"id": revision}})
		case strings.Contains(r.URL.Path, "/git/trees/"):
			json.NewEncoder(w).Encode(map[string]any{"tree": tree, "truncated": false})
		case strings.Contains(r.URL.Path, "/git/blobs/"):
			json.NewEncoder(w).Encode(map[string]any{"encoding": "base64", "content": encoded(contents[filepath.Base(r.URL.Path)])})
		case strings.HasSuffix(r.URL.Path, "/commits"):
			fmt.Fprint(w, `[]`)
		default:
			t.Errorf("unexpected repository request: %s", r.URL.Path)
			http.Error(w, "missing", 404)
		}
		return w.Result(), nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	schemaDir, err := filepath.Abs(filepath.Join("..", "..", "schemas"))
	if err != nil {
		t.Fatal(err)
	}
	config := map[string]any{"repositories": []any{map[string]any{"name": "owner/app"}}, "intake": map[string]any{"maxInputChars": 64000, "maxInputBytes": 200000, "proxy": map[string]any{"enabled": false}}, "assignments": map[string]any{"intakeSplit": map[string]any{"lines": 400, "files": 8}}}
	s, err := New(Options{Config: func(context.Context) (map[string]any, error) { return config, nil }, Models: &models.Service{}, Runner: runner, Gitea: client, Records: &consultations.Records{}, RuntimeDir: dir, SchemaDir: schemaDir, Now: func() time.Time { return time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC) }, Reference: func(_ context.Context, _ Record, name string) (Reference, error) {
		return Reference{Version: "fixture", Text: name + "_BODY"}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	s.resolve = func(context.Context, map[string]any, map[string]any, string) (models.Settings, error) {
		return models.Settings{Provider: "codex", Model: "fixture", Effort: "high"}, nil
	}
	d := Record{"_ephemeral": true, "id": draftID, "project": "owner/app", "status": "thinking", "run": "run", "revision": 0, "tier": Record{"level": "fixed"}, "messages": []any{Record{"role": "user", "id": "u", "text": "依頼"}}}
	m, err := s.newMaterials(d, config)
	if err != nil {
		t.Fatal(err)
	}
	if err = m.bootstrap(t.Context(), "owner/app"); err != nil {
		t.Fatal(err)
	}
	doc, _, err := m.read(t.Context(), ReadRequest{File: "README.md", Mode: "full"})
	if err != nil {
		t.Fatal(err)
	}
	m.state.Delivered = map[string]bool{documentKey(doc): true}
	if err = m.persist(t.Context()); err != nil {
		t.Fatal(err)
	}
	return s, d, doc
}

func TestCompactFinalRestartDeliversPreviouslySentScope(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	var received string
	var resumed bool
	s, d, doc := ephemeralCompactService(t, "SCOPED_BODY_"+strings.Repeat("x", 40000), func(_ context.Context, r ai.Request) (ai.Answer, error) {
		received, resumed = r.Input, r.Resume
		return measuredAnswer(reply()), nil
	})
	d["changeScope"] = Record{"known": true, "paths": []any{"README.md"}}
	d["consultationBudget"] = Record{"contextRead": Record{"rounds": 12, "ended": true, "inputs": []any{}}}
	config, _ := s.options.Config(t.Context())
	settings := models.Settings{Provider: "codex", Model: "fixture", Effort: "high"}
	state := &sessionState{ID: "11111111-1111-4111-8111-111111111112", Draft: draftID, Provider: "codex", Key: sessionKey(settings, config), Workspace: filepath.Join(s.options.RuntimeDir, "intake-workspace"), EndedAt: s.options.Now(), Messages: messageKeys(d), Sent: map[string]bool{documentKey(doc): true}}
	if err := s.rememberSession(t.Context(), d, state, state.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Turn(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	if resumed || !strings.Contains(received, "SCOPED_BODY_") {
		t.Fatalf("restart=%v scoped body=%v", !resumed, strings.Contains(received, "SCOPED_BODY_"))
	}
	if !strings.Contains(received, "記録だけ") || !strings.Contains(received, "追加読取の枠は終了しました") {
		t.Fatal("final compact input missing")
	}
	_, schema, cleanup, err := turnResponseSchema(s.options.RuntimeDir, filepath.Join(s.options.SchemaDir, "intake.schema.json"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if !nearInput(config, received, string(schema)) {
		t.Fatal("final input did not reach the compaction threshold")
	}
}

func TestCompactPriorityOverflowUsesSplitWithoutDelivery(t *testing.T) {
	calls, split := 0, false
	var splitDraft Record
	s, d, doc := ephemeralCompactService(t, "PRIORITY_BODY_"+strings.Repeat("x", 50000), func(_ context.Context, r ai.Request) (ai.Answer, error) {
		calls++
		if !strings.Contains(r.Input, "資料本文を読まず") {
			t.Fatal("normal request reached the runner")
		}
		return measuredAnswer(map[string]any{"parts": []any{"src/a.go", "別の要件"}}), nil
	})
	d["changeScope"] = Record{"known": true, "paths": []any{"README.md"}}
	// The prior delivery in the fixture is removed: this body has never been sent.
	progress := d["progress"].(contextState)
	progress.Delivered = map[string]bool{}
	d["progress"] = progress
	d["messages"] = []any{Record{"role": "user", "id": "u", "text": "src/a.go " + strings.Repeat("依頼", 100)}}
	s.options.Split = func(_ context.Context, draft Record, _ []string) (Record, error) {
		split = true
		splitDraft = draft
		return Record{"recovered": true}, nil
	}
	result, err := s.Turn(t.Context(), d)
	if err != nil || !split || calls != 1 || result["recovered"] != true {
		t.Fatalf("result=%v split=%v calls=%d err=%v", result, split, calls, err)
	}
	delivered := fleet.Object(fleet.Object(splitDraft["progress"])["delivered"])
	if delivered[documentKey(doc)] == true {
		t.Fatal("unsent priority body was marked delivered")
	}
	checks := fleet.Elements(fleet.Object(splitDraft["inputBudget"])["records"])
	if len(checks) < 2 || fleet.Number(fleet.Object(fleet.Object(fleet.Object(checks[len(checks)-2])["full"])["total"])["chars"]) <= 64000 {
		t.Fatal("oversized normal input did not reach input check")
	}
}

func TestCompactTurnPrioritizesDraftFiles(t *testing.T) {
	var received string
	extra := map[string]string{
		"other.go":                        "OTHER_FILE_" + strings.Repeat("o", 26000),
		"review.go":                       "REVIEW_FILE_" + strings.Repeat("r", 12000),
		"check.go":                        "CHECK_FILE_" + strings.Repeat("c", 12000),
		"server/internal/example_test.go": "RELATIVE_CHECK_" + strings.Repeat("d", 10000),
	}
	s, d, _ := ephemeralCompactService(t, "SCOPE_FILE", func(_ context.Context, r ai.Request) (ai.Answer, error) {
		received = r.Input
		return measuredAnswer(reply()), nil
	}, extra)
	config, _ := s.options.Config(t.Context())
	m, err := s.newMaterials(d, config)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.bootstrap(t.Context(), "owner/app"); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"other.go", "review.go", "check.go", "server/internal/example_test.go"} {
		if _, _, err := m.read(t.Context(), ReadRequest{File: path, Mode: "full"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.persist(t.Context()); err != nil {
		t.Fatal(err)
	}
	d["changeScope"] = Record{"known": true, "paths": []any{"README.md"}}
	d["reviewedFiles"] = []any{"review.go:1-2"}
	d["body"] = "## 受入条件\n- 確認: `go test ./check.go` → 期待: 終了コード0\n- 確認: `cd server && go test ./internal/example_test.go` → 期待: 終了コード0"
	if _, err := s.Turn(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"SCOPE_FILE", "REVIEW_FILE_", "CHECK_FILE_", "RELATIVE_CHECK_", "記録だけ"} {
		if !strings.Contains(received, expected) {
			t.Fatalf("missing %s", expected)
		}
	}
	if strings.Contains(received, "OTHER_FILE_") || !strings.Contains(received, `"path":"other.go"`) {
		t.Fatal("non-priority document was not reduced to its record")
	}
}

func TestCompactTurnRerequestsOmittedBody(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	var inputs []string
	extra := map[string]string{"other.go": "REQUESTED_BODY_" + strings.Repeat("x", 15000), "filler.go": "FILLER_BODY_" + strings.Repeat("y", 15000), "filler2.go": "FILLER2_BODY_" + strings.Repeat("z", 15000)}
	s, d, _ := ephemeralCompactService(t, "OLD_BODY_"+strings.Repeat("x", 50000), func(_ context.Context, r ai.Request) (ai.Answer, error) {
		inputs = append(inputs, r.Input)
		answer := reply()
		if len(inputs) == 1 {
			if r.OnSession == nil {
				t.Fatal("session callback missing")
			}
			if err := r.OnSession("11111111-1111-4111-8111-111111111112"); err != nil {
				t.Fatal(err)
			}
			answer["readFiles"] = []any{Record{"file": "other.go", "mode": "full", "context": 0}}
		} else if !r.Resume {
			t.Fatal("read continuation did not resume")
		}
		return measuredAnswer(answer), nil
	}, extra)
	config, _ := s.options.Config(t.Context())
	m, err := s.newMaterials(d, config)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.bootstrap(t.Context(), "owner/app"); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"other.go", "filler.go", "filler2.go"} {
		if _, _, err := m.read(t.Context(), ReadRequest{File: path, Mode: "full"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.persist(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Turn(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	if len(inputs) != 2 || strings.Contains(inputs[0], "REQUESTED_BODY_") || !strings.Contains(inputs[1], "REQUESTED_BODY_") {
		t.Fatalf("requested body not delivered after omission: calls=%d", len(inputs))
	}
}
