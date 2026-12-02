package statistics

import (
	"context"
	"fmt"
	"issue-desk-intake/server/internal/fleet"
)

func filed(d map[string]any) []map[string]any {
	out := []map[string]any{}
	seen := map[string]bool{}
	add := func(raw any, investigation bool) {
		i := fleet.Object(raw)
		number := fleet.Number(i["number"])
		if number < 1 {
			return
		}
		repo := fleet.Text(i["project"])
		if repo == "" {
			repo = fleet.Text(d["project"])
		}
		key := identity(repo, number)
		if seen[key] {
			if investigation {
				for _, row := range out {
					if row["project"] == repo && row["number"] == number {
						row["investigation"] = true
					}
				}
			}
			return
		}
		seen[key] = true
		out = append(out, map[string]any{"project": repo, "number": number, "investigation": investigation})
	}
	list := fleet.List(d["issues"])
	if len(list) > 0 {
		for _, raw := range list {
			add(raw, false)
		}
	} else {
		add(d["issue"], false)
	}
	for _, raw := range fleet.List(d["investigations"]) {
		add(raw, true)
	}
	return out
}

// draftUsageOutcomes reads each consultation's outcome. A failed read is
// returned instead of leaving the affected consultations as "unknown".
func (s *Service) draftUsageOutcomes(ctx context.Context) (map[string]map[string]any, error) {
	out := map[string]map[string]any{}
	if err := s.filedOutcomes(ctx, out); err != nil {
		return nil, err
	}
	if s.AppDB != nil {
		if err := s.withdrawnOutcomes(ctx, out); err != nil {
			return nil, err
		}
		if err := s.returnedTodoOutcomes(ctx, out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// filedOutcomes records whether each consultation filed an issue or an investigation.
func (s *Service) filedOutcomes(ctx context.Context, out map[string]map[string]any) error {
	if s.Drafts == nil {
		return nil
	}
	drafts, err := s.Drafts(ctx)
	if err != nil {
		return fmt.Errorf("相談の結果を読み取れませんでした: %w", err)
	}
	for _, d := range drafts {
		id := fleet.Text(d["id"])
		if id == "" {
			continue
		}
		status := "pending"
		if d["status"] == "submitted" {
			status = "finished"
		}
		desks := []any{}
		ordinary, investigation := false, false
		for _, i := range filed(d) {
			if i["investigation"] == true {
				investigation = true
			} else {
				ordinary = true
			}
			if s.Desk != nil {
				if desk := s.Desk(fleet.Text(i["project"]), int64(fleet.Number(i["number"]))); desk != nil {
					desks = append(desks, desk)
				}
			}
		}
		if ordinary {
			status = "filed"
		} else if investigation {
			status = "investigation"
		}
		out[id] = map[string]any{"outcome": status, "desks": desks}
	}
	return nil
}

// withdrawnOutcomes records the consultations discarded or returned to TODO.
func (s *Service) withdrawnOutcomes(ctx context.Context, out map[string]map[string]any) error {
	var exists int
	if err := s.AppDB.QueryRowContext(ctx, tableExistsSQL(), "draft_withdrawals").Scan(&exists); err != nil {
		return fmt.Errorf("相談の取り下げ記録を読み取れませんでした: %w", err)
	}
	if exists == 0 {
		return nil
	}
	rows, err := s.AppDB.QueryContext(ctx, bindSQL("SELECT draft,operation FROM draft_withdrawals ORDER BY at,sequence"))
	if err != nil {
		return fmt.Errorf("相談の取り下げ記録を読み取れませんでした: %w", err)
	}
	defer rows.Close()
	withdrawals := map[string]string{}
	for rows.Next() {
		var id, operation string
		if err := rows.Scan(&id, &operation); err != nil {
			return fmt.Errorf("相談の取り下げ記録を読み取れませんでした: %w", err)
		}
		withdrawals[id] = operation
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("相談の取り下げ記録を読み取れませんでした: %w", err)
	}
	for id, operation := range withdrawals {
		if out[id] != nil {
			continue
		}
		status := "unknown"
		if operation == "discard" {
			status = "discarded"
		}
		if operation == "todo" {
			status = "returned_to_todo"
		}
		out[id] = map[string]any{"outcome": status, "desks": []any{}}
	}
	return nil
}

// returnedTodoOutcomes records the TODOs returned from a consultation.
func (s *Service) returnedTodoOutcomes(ctx context.Context, out map[string]map[string]any) error {
	todos, err := s.localRows(ctx, "todos")
	if err != nil {
		return fmt.Errorf("TODOの記録を読み取れませんでした: %w", err)
	}
	for _, todo := range todos {
		id := fleet.Text(todo["id"])
		if out[id] == nil && todo["returnedAt"] != nil {
			out[id] = map[string]any{"outcome": "returned_to_todo", "desks": []any{}}
		}
	}
	return nil
}
