package consultationai

import (
	"context"
	"strings"
	"testing"

	"issue-desk-intake/server/internal/ai"
	"issue-desk-intake/server/internal/fleet"
)

func groupTurnFixture(t *testing.T, call callFunc) (*Service, Record) {
	t.Helper()
	s, d := testService(t, call)
	fixture, _, _ := groupFixture(t, "owner/a", "")
	s.options.Gitea = fixture.options.Gitea
	original := s.options.Config
	s.options.Config = func(ctx context.Context) (map[string]any, error) {
		config, err := original(ctx)
		config["repositories"] = []any{Record{"name": "owner/a"}, Record{"name": "owner/b"}}
		fleet.Object(config["assignments"])["repositoryGroups"] = [][]string{{"owner/a", "owner/b"}}
		return config, err
	}
	d["project"] = "owner/a"
	return s, d
}

func groupScopeReply(missing bool) Record {
	value := reply()
	value["questions"] = []any{}
	value["splitIssues"] = []any{Record{"project": "owner/a"}, Record{"project": "owner/b"}}
	scopes := []any{Record{"project": "owner/a", "scope": "API変更"}}
	if !missing {
		scopes = append(scopes, Record{"project": "owner/b", "scope": "契約テスト"})
	}
	value["crossProject"] = Record{"reason": "契約を整合する", "scopes": scopes}
	return value
}

func TestRepositoryGroupScopeRepair(t *testing.T) {
	var inputs []string
	s, d := groupTurnFixture(t, func(_ context.Context, r ai.Request) (ai.Answer, error) {
		inputs = append(inputs, r.Input)
		return measuredAnswer(groupScopeReply(len(inputs) == 1)), nil
	})
	result, err := s.Turn(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	if len(inputs) != 2 || !strings.Contains(inputs[1], "owner/b") || !strings.Contains(inputs[1], "除外: 条件") || fleet.Object(result["crossProposal"]) == nil {
		t.Fatalf("calls=%d result=%v inputs=%v", len(inputs), result, inputs)
	}
}

func TestRepositoryGroupScopeStillMissing(t *testing.T) {
	calls := 0
	s, d := groupTurnFixture(t, func(_ context.Context, _ ai.Request) (ai.Answer, error) {
		calls++
		return measuredAnswer(groupScopeReply(true)), nil
	})
	result, err := s.Turn(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	questions := fleet.Elements(result["questions"])
	if calls != 2 || result["ready"] != false || len(questions) != 1 || !strings.Contains(fleet.Text(questions[0]), "owner/b") {
		t.Fatalf("calls=%d result=%v", calls, result)
	}
}

func TestRepositoryGroupScopeBudgetQuestion(t *testing.T) {
	calls := 0
	s, d := groupTurnFixture(t, func(_ context.Context, _ ai.Request) (ai.Answer, error) {
		calls++
		return measuredAnswer(groupScopeReply(true)), nil
	})
	d["consultationBudget"] = Record{"calls": 38, "contextRead": Record{"rounds": 12, "ended": true, "inputs": []any{}}}
	result, err := s.Turn(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	questions := fleet.Elements(result["questions"])
	if calls != 1 || result["ready"] != false || len(questions) != 1 || !strings.Contains(fleet.Text(questions[0]), "owner/b") {
		t.Fatalf("calls=%d result=%v", calls, result)
	}
}

func TestRepositoryGroupPromptScopeRule(t *testing.T) {
	var input string
	s, d := groupTurnFixture(t, func(_ context.Context, r ai.Request) (ai.Answer, error) {
		input = r.Input
		return measuredAnswer(reply()), nil
	})
	if _, err := s.Turn(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(input, "変更する対象も変更しない対象も全対象をcrossProject.scopesに必ず書きます") || !strings.Contains(input, "除外: 条件") {
		t.Fatal("組の scopes の指示がありません")
	}
}
