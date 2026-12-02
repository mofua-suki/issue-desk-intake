package filing

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"issue-desk-intake/server/internal/auth"
	"issue-desk-intake/server/internal/gitea"
	"issue-desk-intake/server/internal/jobs"
)

type gameServer struct {
	boards     []map[string]any
	issues     []map[string]any
	issuesSent []map[string]any
	boardPosts int
	failure    int
	hide       bool
	existing   bool
	issueLost  bool
	nullBoards bool
}

func (f *gameServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	w.Header().Set("Content-Type", "application/json")
	switch {
	case strings.HasSuffix(path, "/contents/games"):
		if f.existing {
			fmt.Fprint(w, `[{"name":"space","type":"dir"}]`)
		} else {
			fmt.Fprint(w, `[]`)
		}
	case strings.HasSuffix(path, "/projects") && r.Method == "GET":
		if f.failure == 404 || f.failure == 403 || f.failure == 503 {
			w.WriteHeader(f.failure)
			return
		}
		if f.nullBoards {
			fmt.Fprint(w, `null`)
			return
		}
		if f.hide {
			fmt.Fprint(w, `[]`)
			return
		}
		json.NewEncoder(w).Encode(f.boards)
	case strings.HasSuffix(path, "/projects") && r.Method == "POST":
		f.boardPosts++
		var input map[string]any
		json.NewDecoder(r.Body).Decode(&input)
		board := map[string]any{"id": 41, "title": input["title"]}
		f.boards = append(f.boards, board)
		if f.failure == 500 {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				panic(err)
			}
			conn.Close()
			return
		}
		w.WriteHeader(201)
		json.NewEncoder(w).Encode(board)
	case strings.HasSuffix(path, "/issues") && r.Method == "GET":
		json.NewEncoder(w).Encode(f.issues)
	case strings.Contains(path, "/issues/") && r.Method == "GET":
		n, _ := strconv.Atoi(path[strings.LastIndex(path, "/")+1:])
		if n < 1 || n > len(f.issues) {
			w.WriteHeader(404)
			return
		}
		json.NewEncoder(w).Encode(f.issues[n-1])
	case strings.HasSuffix(path, "/issues") && r.Method == "POST":
		var input map[string]any
		json.NewDecoder(r.Body).Decode(&input)
		f.issuesSent = append(f.issuesSent, input)
		issue := map[string]any{"number": len(f.issuesSent), "state": "open", "title": input["title"], "body": input["body"], "user": map[string]any{"id": 10}, "created_at": "2026-11-01T00:00:00Z"}
		f.issues = append(f.issues, issue)
		if f.issueLost {
			f.issueLost = false
			w.WriteHeader(500)
			return
		}
		w.WriteHeader(201)
		json.NewEncoder(w).Encode(issue)
	default:
		w.WriteHeader(404)
	}
}

func gameFixture(t *testing.T, f *gameServer, repo string, paths []any) (*Service, func(*Service, string) Record) {
	t.Helper()
	if os.Getenv("ISSUE_DESK_TEST_POSTGRES_DSN") == "" {
		t.Fatal("専用PostgreSQLが必要です")
	}
	s, _ := fixture(t)
	server := httptest.NewServer(f)
	t.Cleanup(server.Close)
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	client, err := gitea.New(server.URL, token, nil)
	if err != nil {
		t.Fatal(err)
	}
	s.options.API = client
	scope := Record{"known": true, "paths": paths}
	s.options.Build = func(_ context.Context, d Record) (Prepared, error) {
		return Prepared{Title: "game", Body: "<!-- issue-desk:" + d["id"].(string) + " -->", Fields: Record{"changeScope": scope}, Job: jobs.NewJob{Scope: []string{"games/space/"}}}, nil
	}
	submit := func(s *Service, id string) Record {
		_, err := s.options.Records.Change(context.Background(), "drafts", id, func(_ *sql.Tx, _ Record) (Record, error) {
			return Record{"id": id, "project": repo, "status": "draft", "ready": true, "revision": 0, "questions": []any{}, "messages": []any{}}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		result, err := s.Submit(context.Background(), id, Record{"revision": 0}, auth.Principal{Kind: auth.Screen})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	return s, submit
}

func TestGameProject(t *testing.T) {
	for _, reuse := range []bool{false, true} {
		t.Run(fmt.Sprint(reuse), func(t *testing.T) {
			f := &gameServer{boards: []map[string]any{}, issues: []map[string]any{}}
			if reuse {
				f.boards = append(f.boards, map[string]any{"id": 41, "title": "space"})
			}
			s, submit := gameFixture(t, f, "games/game-laboratory", []any{"games/space/index.html"})
			submit(s, draftID)
			if len(f.issuesSent) != 1 {
				t.Fatal(f.issuesSent)
			}
			projects, ok := f.issuesSent[0]["projects"].([]any)
			if !ok || len(projects) != 1 || projects[0] != float64(41) {
				t.Fatal(f.issuesSent)
			}
			expected := 1
			if reuse {
				expected = 0
			}
			if f.boardPosts != expected {
				t.Fatal(f.boardPosts)
			}
		})
	}
}
func TestGameProjectEligibility(t *testing.T) {
	for _, tc := range []struct {
		repo     string
		paths    []any
		existing bool
	}{
		{"other/repo", []any{"games/space/index.html"}, false}, {"games/game-laboratory", []any{"games/space/index.html"}, true}, {"games/game-laboratory", []any{"README.md"}, false}, {"games/game-laboratory", []any{"games/space/index.html", "README.md"}, false},
	} {
		t.Run(fmt.Sprint(tc), func(t *testing.T) {
			f := &gameServer{boards: []map[string]any{}, issues: []map[string]any{}, existing: tc.existing}
			s, submit := gameFixture(t, f, tc.repo, tc.paths)
			submit(s, draftID)
			if f.boardPosts != 0 || len(f.issuesSent) != 1 || f.issuesSent[0]["projects"] != nil {
				t.Fatal(f)
			}
		})
	}
}
func TestGameProjectUnidentifiable(t *testing.T) {
	for _, tc := range []struct {
		name   string
		boards []map[string]any
		paths  []any
		reason string
	}{
		{"missing board title", []map[string]any{{"id": 12}}, []any{"games/space/index.html"}, "ボード一覧のタイトルを確認できません"},
		{"multiple games", []map[string]any{}, []any{"games/space/index.html", "games/other/index.html"}, "変更範囲からゲームを一意に特定できません"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &gameServer{boards: tc.boards, issues: []map[string]any{}}
			s, submit := gameFixture(t, f, "games/game-laboratory", tc.paths)
			result := submit(s, draftID)
			saved, found, err := s.options.Records.Get(context.Background(), "drafts", draftID)
			if err != nil || !found || row(saved["gameProject"])["reason"] != tc.reason || result["status"] != "submitted" || f.boardPosts != 0 || len(f.issuesSent) != 1 || f.issuesSent[0]["projects"] != nil {
				t.Fatalf("result=%v saved=%v found=%v err=%v posts=%d issues=%v", result, saved, found, err, f.boardPosts, f.issuesSent)
			}
		})
	}
}
func TestGameProjectFailure(t *testing.T) {
	for _, code := range []int{404, 403, 503} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			f := &gameServer{boards: []map[string]any{}, issues: []map[string]any{}, failure: code}
			s, submit := gameFixture(t, f, "games/game-laboratory", []any{"games/space/index.html"})
			d := submit(s, draftID)
			if len(f.issuesSent) != 1 || f.issuesSent[0]["projects"] != nil || row(d["gameProject"])["reason"] == nil {
				t.Fatal(d, f.issuesSent)
			}
		})
	}
	t.Run("unknown across services", func(t *testing.T) {
		f := &gameServer{boards: []map[string]any{}, issues: []map[string]any{}, failure: 500, hide: true}
		s, submit := gameFixture(t, f, "games/game-laboratory", []any{"games/space/index.html"})
		d := submit(s, draftID)
		if row(d["gameProject"])["reason"] == nil || f.boardPosts != 1 {
			t.Fatal(d, f.boardPosts)
		}
		s2, err := New(context.Background(), s.options)
		if err != nil {
			t.Fatal(err)
		}
		submit(s2, "22222222-2222-4222-8222-222222222222")
		if f.boardPosts != 1 || len(f.issuesSent) != 2 {
			t.Fatal(f.boardPosts, f.issuesSent)
		}
		f.hide = false
		submit(s2, "33333333-3333-4333-8333-333333333333")
		if f.boardPosts != 1 || len(f.issuesSent) != 3 || f.issuesSent[2]["projects"] == nil {
			t.Fatal(f.boardPosts, f.issuesSent)
		}
	})
	t.Run("incomplete board list", func(t *testing.T) {
		f := &gameServer{issues: []map[string]any{}, nullBoards: true}
		s, submit := gameFixture(t, f, "games/game-laboratory", []any{"games/space/index.html"})
		d := submit(s, draftID)
		if len(f.issuesSent) != 1 || f.boardPosts != 0 || row(d["gameProject"])["reason"] == nil {
			t.Fatal(d, f.issuesSent, f.boardPosts)
		}
	})
	t.Run("reservation storage failure", func(t *testing.T) {
		f := &gameServer{boards: []map[string]any{}, issues: []map[string]any{}}
		s, submit := gameFixture(t, f, "games/game-laboratory", []any{"games/space/index.html"})
		if _, err := s.options.Records.DB.ExecContext(context.Background(), "ALTER TABLE actions RENAME TO game_actions_unavailable"); err != nil {
			t.Fatal(err)
		}
		d := submit(s, draftID)
		if len(f.issuesSent) != 1 || f.boardPosts != 0 || row(d["gameProject"])["reason"] == nil {
			t.Fatal(d, f.issuesSent, f.boardPosts)
		}
	})
	t.Run("issue reconciliation", func(t *testing.T) {
		f := &gameServer{boards: []map[string]any{}, issues: []map[string]any{}, issueLost: true}
		s, _ := gameFixture(t, f, "games/game-laboratory", []any{"games/space/index.html"})
		_, err := s.options.Records.Change(context.Background(), "drafts", draftID, func(_ *sql.Tx, _ Record) (Record, error) {
			return Record{"id": draftID, "project": "games/game-laboratory", "status": "draft", "ready": true, "revision": 0, "questions": []any{}, "messages": []any{}}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		d, err := s.Submit(context.Background(), draftID, Record{"revision": 0}, auth.Principal{Kind: auth.Screen})
		if err == nil || d["status"] != "submit_unknown" {
			t.Fatal(d, err)
		}
		d, err = s.Submit(context.Background(), draftID, Record{"revision": 0}, auth.Principal{Kind: auth.Screen})
		if err != nil || d["status"] != "submitted" || len(f.issuesSent) != 1 || f.boardPosts != 1 {
			t.Fatal(d, err, f.issuesSent, f.boardPosts)
		}
	})

}
