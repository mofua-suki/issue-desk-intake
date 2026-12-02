package consultations

import (
	"context"
	"database/sql"
	"errors"
	"reflect"

	"issue-desk-intake/server/internal/auth"
	"issue-desk-intake/server/internal/fleet"
)

// finishTree loads and validates a multi-level unfiled subtree before any writes.
// handled is false for ordinary one-level families, which retain their existing rules.
func (s *Service) finishTree(ctx context.Context, db familyReader, root Record, principal *auth.Principal) (nodes []Record, handled bool, err error) {
	return s.finishTreeWithRead(ctx, root, principal, func(ctx context.Context, id string) (Record, error) { return familyRead(ctx, db, id) })
}

func (s *Service) finishTreeWithRead(ctx context.Context, root Record, principal *auth.Principal, read func(context.Context, string) (Record, error)) (nodes []Record, handled bool, err error) {
	if !has(root, "splitChildren") {
		return nil, false, nil
	}
	targetID := text(root["id"])
	handled = text(root["parentSplit"]) != "" || root["status"] == "submitted"
	ancestors := map[string]bool{targetID: true}
	for text(root["parentSplit"]) != "" {
		id := text(root["parentSplit"])
		if ancestors[id] {
			return nil, true, refuse(409, familyMessage)
		}
		ancestors[id] = true
		parent, e := read(ctx, id)
		if e != nil {
			return nil, true, e
		}
		if parent == nil || text(parent["id"]) != id {
			return nil, true, refuse(409, familyMessage)
		}
		root = parent
	}
	seen := map[string]bool{text(root["id"]): true}
	nodes = []Record{root}
	valid := true
	for i := 0; i < len(nodes); i++ {
		parent := nodes[i]
		if s.busy(parent) || (parent["status"] != "submitted" && hasFiled(parent)) || parent["attempted"] == true || !is(text(parent["status"]), "draft", "intake_waiting", "submit_error", "submitted") {
			valid = false
		}
		if principal != nil {
			if e := s.draftAccess(parent, *principal); e != nil {
				return nil, true, e
			}
		}
		if !has(parent, "splitChildren") {
			continue
		}
		ids := fleet.Items(parent["splitChildren"])
		if len(ids) == 0 {
			valid = false
		}
		for _, raw := range ids {
			id := text(raw)
			if id == "" || seen[id] {
				valid = false
				continue
			}
			seen[id] = true
			child, e := read(ctx, id)
			if e != nil {
				return nil, true, e
			}
			if child == nil || text(child["id"]) != id || text(child["parentSplit"]) != text(parent["id"]) {
				valid = false
				continue
			}
			if has(child, "splitChildren") {
				handled = true
			}
			nodes = append(nodes, child)
		}
	}
	if handled && !valid {
		return nil, true, refuse(409, familyMessage)
	}
	if handled && !seen[targetID] {
		return nil, true, refuse(409, familyMessage)
	}
	if handled && targetID != text(root["id"]) {
		subtree := map[string]bool{targetID: true}
		selected := []Record{}
		for _, node := range nodes {
			if subtree[text(node["id"])] || subtree[text(node["parentSplit"])] {
				subtree[text(node["id"])] = true
				selected = append(selected, node)
			}
		}
		nodes = selected
	}
	return nodes, handled, nil
}

func (s *Service) finishTreeChange(ctx context.Context, tx *sql.Tx, d Record, data Record, principal auth.Principal) (Record, bool, error) {
	readLocked := func(ctx context.Context, id string) (Record, error) {
		var raw string
		err := tx.QueryRowContext(ctx, bindSQL("SELECT json FROM drafts WHERE id=? FOR UPDATE"), id).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		return decode(raw)
	}
	locked, err := readLocked(ctx, text(d["id"]))
	if err != nil {
		return nil, true, err
	}
	if !reflect.DeepEqual(locked, d) {
		return nil, true, refuse(409, "別の操作で内容が更新されています。")
	}
	nodes, handled, err := s.finishTreeWithRead(ctx, locked, &principal, readLocked)
	if !handled || err != nil {
		return nil, handled, err
	}
	if principal.Kind == auth.PC {
		if err := instructionAt(data["instructionAt"], d["createdAt"], s.options.Now()); err != nil {
			return nil, true, err
		}
	}
	result := d
	for _, node := range nodes {
		if node["status"] == "submitted" {
			continue
		}
		n := s.finishRecord(node)
		descendants := []Record{}
		inSubtree := map[string]bool{text(node["id"]): true}
		for _, candidate := range nodes {
			if inSubtree[text(candidate["parentSplit"])] {
				id := text(candidate["id"])
				inSubtree[id] = true
				descendants = append(descendants, candidate)
			}
		}
		aggregated := familyIssues(n, descendants)
		unique := []Record{}
		seenIssues := map[string]map[int64]bool{}
		for _, raw := range fleet.Items(aggregated["issues"]) {
			issue := record(raw)
			project := text(issue["project"])
			number, ok := integer(issue["number"])
			if !ok {
				continue
			}
			if seenIssues[project] == nil {
				seenIssues[project] = map[int64]bool{}
			}
			if seenIssues[project][number] {
				continue
			}
			seenIssues[project][number] = true
			unique = append(unique, issue)
		}
		if len(unique) > 0 {
			n["issues"], n["issue"] = unique, unique[0]
		}
		if len(unique) == 0 {
			n["finishedWithoutIssue"] = true
		}
		n["finishedAt"] = n["updatedAt"]
		if value, ok := data["instructionAt"]; ok {
			n["finishInstructionAt"] = value
		}
		if text(node["id"]) == text(d["id"]) {
			result = n
			continue
		}
		if err := saveFamily(ctx, tx, n); err != nil {
			return nil, true, err
		}
	}
	return result, true, nil
}
