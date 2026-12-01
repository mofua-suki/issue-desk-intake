package adminapi

import (
	"database/sql"
	"net/http"

	"issue-desk-intake/server/internal/auth"
	"issue-desk-intake/server/internal/contract"
	"issue-desk-intake/server/internal/failurepatterns"
)

func (s *service) failurePatterns(r *http.Request, p auth.Principal) (any, int, error) {
	ctx := r.Context()
	if r.Method == http.MethodGet {
		kind, project := r.URL.Query().Get("kind"), r.URL.Query().Get("project")
		if kind != "" && !aiKind.MatchString(kind) || project != "" && (!textValid(project, 200) || !aiProject.MatchString(project)) {
			return nil, 0, bad(400, "絞り込みが不正です。")
		}
		page, problem := contract.ParsePagination(r.URL.Query())
		if problem != nil {
			return nil, 0, problem
		}
		tx, err := s.AppDB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
		if err != nil {
			return nil, 0, err
		}
		defer tx.Rollback()
		where := "(? = '' OR " + jsonTextSQL("json", "$.kind") + " = ?) AND (? = '' OR " + jsonTextSQL("json", "$.project") + " = ?)"
		result, err := jsonPage(ctx, tx, "failure_patterns", where, "id COLLATE "+binaryCollationSQL(), []any{kind, kind, project, project}, page)
		return result, 200, err
	}
	if r.Method != http.MethodPost {
		return nil, 0, bad(404, "経路が見つかりません。")
	}
	input, err := body(r)
	if err != nil {
		return nil, 0, err
	}
	id, kind, project := str(input["id"]), str(input["kind"]), str(input["project"])
	if value, present := input["project"]; present {
		if _, ok := value.(string); !ok {
			return nil, 0, bad(400, "記録の入力を確認してください。")
		}
	}
	if !textValid(id, 128) || !aiID.MatchString(id) || !aiKind.MatchString(kind) || (project != "" && (!textValid(project, 200) || !aiProject.MatchString(project))) {
		return nil, 0, bad(400, "記録の入力を確認してください。")
	}
	record := map[string]any{"id": id, "kind": kind, "project": project, "at": iso(s.Now()), "pc": p.Name}
	for _, key := range []string{"what", "cause", "next", "evidence"} {
		if !textValid(input[key], 16000) {
			return nil, 0, bad(400, "記録の入力を確認してください。")
		}
		record[key] = input[key]
	}
	tx, err := s.AppDB.BeginTx(ctx, nil)
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback()
	saved, created, err := failurepatterns.Add(ctx, tx, id, record)
	if err != nil {
		return nil, 0, err
	}
	if created {
		if err = s.audit(ctx, tx, p, "failure-pattern:add", id); err != nil {
			return nil, 0, err
		}
	}
	if err = tx.Commit(); err != nil {
		return nil, 0, err
	}
	return map[string]any{"record": saved, "created": created}, 200, nil
}
