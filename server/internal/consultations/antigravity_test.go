package consultations

import (
	"errors"
	"testing"

	"issue-desk-intake/server/internal/auth"
	"issue-desk-intake/server/internal/contract"
)

func TestAntigravityConsultationRequiresConfigurationForNewRequests(t *testing.T) {
	s, _, _ := fixture(t)
	ctx := t.Context()
	p := auth.Principal{Kind: auth.CLI}
	draft := Record{
		"id": "65c57a5a-4e82-40b0-aea8-f735e61fb2a5", "project": "owner/app", "text": "設定確認",
		"provider": "codex", "consultationProvider": "antigravity", "tier": "light",
	}
	var problem *contract.Problem
	if _, err := s.AcceptIssue(ctx, draft, p); !errors.As(err, &problem) || problem.Status != 503 {
		t.Fatalf("unconfigured provider: %v", err)
	}
	s.options.AntigravityEnabled = true
	if _, err := s.AcceptIssue(ctx, draft, p); err != nil {
		t.Fatalf("configured provider: %v", err)
	}
	s.options.AntigravityEnabled = false
	if _, err := s.AcceptIssue(ctx, draft, p); err != nil {
		t.Fatalf("accepted request replay after removing configuration: %v", err)
	}
}

func TestAntigravityDraftCreationRejectsImages(t *testing.T) {
	s := &Service{options: Options{
		Providers:          func() []string { return []string{"codex"} },
		Project:            func(string) error { return nil },
		AntigravityEnabled: true,
	}}
	draft := Record{"project": "owner/app", "consultationProvider": "antigravity", "tier": "light", "images": []any{photoID}}
	var problem *contract.Problem
	if _, err := s.CreateDraft(t.Context(), draft, auth.Principal{Kind: auth.CLI}, false); !errors.As(err, &problem) || problem.Status != 400 {
		t.Fatalf("image submitted to text-only provider: %v", err)
	}
}

func TestAntigravityTodoCanBeEditedAfterConfigurationIsRemoved(t *testing.T) {
	s, _, _ := fixture(t)
	ctx := t.Context()
	p := auth.Principal{Kind: auth.CLI}
	s.options.AntigravityEnabled = true
	if _, err := s.CreateTodo(ctx, Record{"id": todoID, "project": "owner/app", "consultationProvider": "antigravity"}, p); err != nil {
		t.Fatal(err)
	}
	s.options.AntigravityEnabled = false
	saved, err := s.SaveTodo(ctx, todoID, Record{"text": "本文の編集", "revision": 0, "consultationProvider": "antigravity"}, p)
	if err != nil || saved["body"] != "本文の編集" || saved["consultationProvider"] != "antigravity" {
		t.Fatalf("saved TODO: %v, %v", saved, err)
	}
	var problem *contract.Problem
	if _, err := s.StartTodo(ctx, todoID, Record{"tier": "light"}, p); !errors.As(err, &problem) || problem.Status != 503 {
		t.Fatalf("starting an unavailable consultation: %v", err)
	}
}
