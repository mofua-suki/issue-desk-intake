package consultations

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"issue-desk-intake/server/internal/auth"
	"issue-desk-intake/server/internal/fleet"
)

func seedTree(t *testing.T, s *Service) []string {
	t.Helper()
	ids := []string{"tree-root", "tree-a", "tree-b", "tree-c", "tree-d", "tree-e", "tree-f", "tree-g"}
	children := map[int][]any{0: {ids[1], ids[2], ids[3]}, 1: {ids[4]}, 4: {ids[5], ids[6], ids[7]}}
	parents := []int{-1, 0, 0, 0, 1, 4, 4, 4}
	for i, id := range ids {
		d := Record{"id": id, "project": "owner/app", "status": "draft", "revision": 0}
		if parents[i] >= 0 {
			d["parentSplit"] = ids[parents[i]]
		}
		if c, ok := children[i]; ok {
			d["splitChildren"] = c
		}
		if _, err := s.options.Records.Change(context.Background(), "drafts", id, func(*sql.Tx, Record) (Record, error) { return d, nil }); err != nil {
			t.Fatal(err)
		}
	}
	return ids
}

func TestFamilyTreeFinish(t *testing.T) {
	for _, target := range []string{"root", "finished-root", "finished-middle"} {
		t.Run(target, func(t *testing.T) {
			s, _, _ := fixture(t)
			ids := seedTree(t, s)
			ctx := context.Background()
			if target != "root" {
				for _, id := range ids[:2] {
					if _, err := s.options.Records.Change(ctx, "drafts", id, func(_ *sql.Tx, d Record) (Record, error) { d["status"] = "submitted"; return d, nil }); err != nil {
						t.Fatal(err)
					}
				}
			}
			id := ids[0]
			if target == "finished-middle" {
				id = ids[1]
			}
			if _, err := s.Finish(ctx, id, Record{}, auth.Principal{Kind: auth.Screen}); err != nil {
				t.Fatal(err)
			}
			for i, id := range ids {
				if target == "finished-middle" && (i == 2 || i == 3) {
					continue
				}
				d, found, err := s.options.Records.Get(ctx, "drafts", id)
				if err != nil || !found || d["status"] != "submitted" {
					t.Fatalf("%s: %v %v", id, d, err)
				}
				if !(target != "root" && i < 2) && d["finishedWithoutIssue"] != true {
					t.Fatalf("終了記録がありません: %v", d)
				}
			}
		})
	}
}

func TestFamilyTreeRefusesWithoutChanges(t *testing.T) {
	for _, kind := range []string{"filed-unsubmitted", "thinking", "submitting", "auto_ready", "submit_unknown", "attempted", "active", "foreign", "missing", "duplicate", "read-error"} {
		t.Run(kind, func(t *testing.T) {
			s, _, _ := fixture(t)
			ids := seedTree(t, s)
			ctx := context.Background()
			if kind == "active" {
				s.options.Active = func(id string) bool { return id == ids[6] }
			} else if kind == "missing" {
				_, _ = s.options.Records.DB.ExecContext(ctx, "DELETE FROM drafts WHERE id=?", ids[6])
			} else if kind == "read-error" {
				_, _ = s.options.Records.DB.ExecContext(ctx, "UPDATE drafts SET json=? WHERE id=?", "{", ids[6])
			} else {
				id := ids[6]
				if kind == "duplicate" {
					id = ids[4]
				}
				_, err := s.options.Records.Change(ctx, "drafts", id, func(_ *sql.Tx, d Record) (Record, error) {
					switch kind {
					case "filed-unsubmitted":
						d["issue"] = Record{"number": 5}
					case "attempted":
						d["attempted"] = true
					case "foreign":
						d["parentSplit"] = "other"
					case "duplicate":
						d["splitChildren"] = []any{ids[5], ids[5]}
					default:
						d["status"] = kind
					}
					return d, nil
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			before := map[string]string{}
			rows, err := s.options.Records.DB.QueryContext(ctx, "SELECT id,json FROM drafts")
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
				var id, raw string
				if err := rows.Scan(&id, &raw); err != nil {
					t.Fatal(err)
				}
				before[id] = raw
			}
			rows.Close()
			if _, err := s.Finish(ctx, ids[0], Record{}, auth.Principal{Kind: auth.Screen}); err == nil {
				t.Fatal("拒否されませんでした")
			}
			for id, want := range before {
				var got string
				if err := s.options.Records.DB.QueryRowContext(ctx, "SELECT json FROM drafts WHERE id=?", id).Scan(&got); err != nil || got != want {
					t.Fatalf("%s が変更されました: %v", id, err)
				}
			}
		})
	}
}

func TestFamilyTreePreservesFiledAndFinishedDescendants(t *testing.T) {
	s, _, _ := fixture(t)
	ids := seedTree(t, s)
	ctx := context.Background()
	for _, item := range []struct {
		id    string
		issue bool
	}{{ids[1], true}, {ids[2], false}, {ids[6], true}} {
		_, err := s.options.Records.Change(ctx, "drafts", item.id, func(_ *sql.Tx, d Record) (Record, error) {
			d["status"] = "submitted"
			if item.issue {
				d["issue"] = Record{"number": 7, "project": "owner/app"}
			} else {
				d["finishedWithoutIssue"] = true
			}
			return d, nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	before := map[string]string{}
	for _, id := range []string{ids[1], ids[2], ids[6]} {
		var raw string
		if err := s.options.Records.DB.QueryRowContext(ctx, "SELECT json FROM drafts WHERE id=?", id).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		before[id] = raw
	}
	result, err := s.Finish(ctx, ids[0], Record{}, auth.Principal{Kind: auth.Screen})
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range before {
		var raw string
		if err := s.options.Records.DB.QueryRowContext(ctx, "SELECT json FROM drafts WHERE id=?", id).Scan(&raw); err != nil || raw != want {
			t.Fatalf("%s: %v", id, err)
		}
	}
	issues := fleet.Items(result["issues"])
	if len(issues) != 1 || record(issues[0])["number"] == nil {
		t.Fatalf("集約結果: %v", result)
	}
	parent, _, err := s.options.Records.Get(ctx, "drafts", ids[4])
	if err != nil || parent["status"] != "submitted" || len(fleet.Items(parent["issues"])) != 1 || parent["finishedWithoutIssue"] == true {
		t.Fatalf("中間親: %v %v", parent, err)
	}
	for _, id := range []string{ids[3], ids[5], ids[7]} {
		d, _, err := s.options.Records.Get(ctx, "drafts", id)
		if err != nil || d["status"] != "submitted" || d["finishedWithoutIssue"] != true {
			t.Fatalf("%s: %v %v", id, d, err)
		}
	}
}

func TestFamilyTreeScreenRefusesIncompleteSubmission(t *testing.T) {
	s, _, _ := fixture(t)
	ids := seedTree(t, s)
	ctx := context.Background()
	_, err := s.options.Records.Change(ctx, "drafts", ids[0], func(_ *sql.Tx, d Record) (Record, error) {
		d["investigations"] = []any{Record{"status": "waiting"}}
		return d, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	entries, err := s.options.Records.ListDraftEntries(ctx, DraftReadScreen)
	if err != nil {
		t.Fatal(err)
	}
	views := s.DraftScreenViews(entries, auth.Principal{Kind: auth.Screen}, "")
	for _, d := range views {
		if d["id"] != ids[0] {
			continue
		}
		for _, action := range fleet.Items(d["actions"]) {
			if action == "finish" {
				t.Fatalf("finish が表示されました: %v", d)
			}
		}
		if _, err := s.Finish(ctx, ids[0], Record{}, auth.Principal{Kind: auth.Screen}); err == nil {
			t.Fatal("不完全な家族を終了しました")
		}
		return
	}
	t.Fatal("親が画面にありません")
}

func TestFamilyViewsRefuseWhenRecordsUnavailable(t *testing.T) {
	for _, records := range []*Records{nil, {}} {
		s := &Service{}
		s.options.Records = records
		root := Record{"id": "root", "status": "draft", "splitChildren": []any{"parent"}}
		parent := Record{"id": "parent", "status": "draft", "parentSplit": "root", "splitChildren": []any{"leaf"}}
		leaf := Record{"id": "leaf", "status": "draft", "parentSplit": "parent"}
		entries := []DraftFields{{Key: "root", Record: root}, {Key: "parent", Record: parent}, {Key: "leaf", Record: leaf}}
		check := func(d Record) {
			t.Helper()
			for _, action := range fleet.Items(d["actions"]) {
				if action == "finish" {
					t.Fatalf("保存先を読めないのに終了可能: %v", d)
				}
			}
		}
		check(s.DraftScreenViews(entries, auth.Principal{Kind: auth.Screen}, "")[0])
		entries[0].Key = "invalid"
		check(s.DraftScreenViews(entries, auth.Principal{Kind: auth.Screen}, "")[0])
		check(s.DraftView(root, auth.Principal{Kind: auth.Screen}, ""))
	}
}

func TestFamilyTreeMiddleRejectsInvalidAncestors(t *testing.T) {
	for _, kind := range []string{"missing-reference", "thinking"} {
		t.Run(kind, func(t *testing.T) {
			s, _, _ := fixture(t)
			ids := seedTree(t, s)
			ctx := context.Background()
			_, err := s.options.Records.Change(ctx, "drafts", ids[0], func(_ *sql.Tx, d Record) (Record, error) {
				if kind == "thinking" {
					d["status"] = "thinking"
				} else {
					d["splitChildren"] = []any{ids[2], ids[3]}
				}
				return d, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			before := map[string]string{}
			for _, id := range ids {
				var raw string
				if err := s.options.Records.DB.QueryRowContext(ctx, "SELECT json FROM drafts WHERE id=?", id).Scan(&raw); err != nil {
					t.Fatal(err)
				}
				before[id] = raw
			}
			if _, err := s.Finish(ctx, ids[1], Record{}, auth.Principal{Kind: auth.Screen}); err == nil {
				t.Fatal("不正な上位家族を拒否しませんでした")
			}
			for _, id := range ids {
				var raw string
				if err := s.options.Records.DB.QueryRowContext(ctx, "SELECT json FROM drafts WHERE id=?", id).Scan(&raw); err != nil || raw != before[id] {
					t.Fatalf("%s が変更されました: %v", id, err)
				}
			}
		})
	}
}

func TestFamilyTreeAggregatesIssuesBelowFinishedParent(t *testing.T) {
	s, _, _ := fixture(t)
	ids := seedTree(t, s)
	ctx := context.Background()
	before := map[string]string{}
	for i, id := range []string{ids[1], ids[4]} {
		_, err := s.options.Records.Change(ctx, "drafts", id, func(_ *sql.Tx, d Record) (Record, error) {
			d["status"] = "submitted"
			d["issue"] = Record{"project": "owner/app", "number": i + 1}
			return d, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		var raw string
		if err := s.options.Records.DB.QueryRowContext(ctx, "SELECT json FROM drafts WHERE id=?", id).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		before[id] = raw
	}
	result, err := s.Finish(ctx, ids[0], Record{}, auth.Principal{Kind: auth.Screen})
	if err != nil {
		t.Fatal(err)
	}
	got := map[int64]int{}
	for _, raw := range fleet.Items(result["issues"]) {
		n, _ := integer(record(raw)["number"])
		got[n]++
	}
	if len(got) != 2 || got[1] != 1 || got[2] != 1 {
		t.Fatalf("集約結果: %v", result["issues"])
	}
	for id, want := range before {
		var raw string
		if err := s.options.Records.DB.QueryRowContext(ctx, "SELECT json FROM drafts WHERE id=?", id).Scan(&raw); err != nil || raw != want {
			t.Fatalf("%s が変更されました: %v", id, err)
		}
	}
}

func TestFamilyTreeConcurrentDescendantUpdate(t *testing.T) {
	s, _, _ := fixture(t)
	ids := seedTree(t, s)
	ctx := context.Background()
	tx, err := s.options.Records.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, bindSQL("UPDATE drafts SET json = jsonb_set(json::jsonb, '{status}', '\"submitting\"')::text WHERE id=?"), ids[6])
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := s.Finish(ctx, ids[0], Record{}, auth.Principal{Kind: auth.Screen}); done <- err }()
	deadline := time.Now().Add(30 * time.Second)
	for {
		var waiting bool
		err := s.options.Records.DB.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock' AND query LIKE '%FOR UPDATE%')").Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("finish が子孫のロックを待ちませんでした")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err == nil {
		t.Fatal("処理中の子孫を拒否しませんでした")
	}
	for _, id := range ids {
		d, found, err := s.options.Records.Get(ctx, "drafts", id)
		if err != nil || !found {
			t.Fatalf("%s: %v", id, err)
		}
		want := "draft"
		if id == ids[6] {
			want = "submitting"
		}
		if d["status"] != want {
			t.Fatalf("%s: %v", id, d)
		}
	}
}
