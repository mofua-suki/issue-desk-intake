package filing

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"issue-desk-intake/server/internal/fleet"
)

type gameProjectAPI interface {
	GameDirectories(context.Context, string) ([]map[string]any, error)
	ProjectBoards(context.Context, string) ([]map[string]any, error)
	CreateProjectBoard(context.Context, string, string) (map[string]any, error)
}

var errGameProjectReserved = errors.New("game project already reserved")

var gameName = regexp.MustCompile(`^[a-z0-9-]+$`)

// gameProject identifies a single isolated game scope. Other paths make the
// intent ambiguous, including shared maintenance files.
func gameProject(repo string, scope any) string {
	if repo != "games/game-laboratory" {
		return ""
	}
	declaration := scopeDeclaration(scope)
	if declaration["known"] != true {
		return ""
	}
	name := ""
	for _, raw := range fleet.Elements(declaration["paths"]) {
		p, ok := raw.(string)
		if !ok {
			return ""
		}
		parts := strings.Split(p, "/")
		if len(parts) < 3 || parts[0] != "games" || !gameName.MatchString(parts[1]) {
			return ""
		}
		if name != "" && name != parts[1] {
			return ""
		}
		name = parts[1]
	}
	return name
}

func findGameBoard(boards []map[string]any, name string) (int64, error) {
	var id int64
	for _, board := range boards {
		title, ok := board["title"].(string)
		if !ok || strings.TrimSpace(title) == "" {
			return 0, fmt.Errorf("ボード一覧のタイトルを確認できません")
		}
		if !strings.EqualFold(title, name) {
			continue
		}
		n, ok := integer(board["id"])
		if !ok || n <= 0 || id != 0 {
			return 0, fmt.Errorf("同名ボードを一意に確認できません")
		}
		id = n
	}
	return id, nil
}

// prepareGameProject persists intent before the write. An unresolved intent is
// only read back; it is never posted again, even across process restarts.
func (s *Service) prepareGameProject(ctx context.Context, d Record, prepared Prepared) (Record, int64, error) {
	if d["parentSplit"] != nil || d["proposal"] != nil {
		return d, 0, nil
	}
	name := gameProject(fleet.Text(d["project"]), prepared.Fields["changeScope"])
	if name == "" {
		if fleet.Text(d["project"]) == "games/game-laboratory" {
			return s.gameProjectReason(ctx, d, "変更範囲からゲームを一意に特定できません")
		}
		return d, 0, nil
	}
	api, ok := s.options.API.(gameProjectAPI)
	if !ok {
		return s.gameProjectReason(ctx, d, "ボードAPIを利用できません")
	}
	repo := fleet.Text(d["project"])
	state := row(d["gameProject"])
	entries, err := api.GameDirectories(ctx, repo)
	if err != nil || entries == nil {
		return s.gameProjectReason(ctx, d, "ゲームの配置を確認できません")
	}
	for _, entry := range entries {
		if strings.EqualFold(fleet.Text(entry["name"]), name) {
			return d, 0, nil
		}
		if fleet.Text(entry["name"]) == "" || fleet.Text(entry["type"]) == "" {
			return s.gameProjectReason(ctx, d, "ゲームの配置を確認できません")
		}
	}
	boards, err := api.ProjectBoards(ctx, repo)
	if err != nil || boards == nil {
		return s.gameProjectReason(ctx, d, "ボード一覧を確認できません")
	}
	id, err := findGameBoard(boards, name)
	if err != nil {
		return s.gameProjectReason(ctx, d, err.Error())
	}
	if id > 0 {
		return s.gameProjectConfirmed(ctx, d, name, id)
	}
	// An action is reserved atomically before sending. Existing records are
	// never overwritten and block another POST even after a process restart.
	key := "game-project:" + repo + ":" + name
	reserved := false
	_, err = s.options.Records.Change(ctx, "actions", key, func(_ *sql.Tx, current Record) (Record, error) {
		if current != nil {
			return nil, errGameProjectReserved
		}
		reserved = true
		return Record{"id": key, "kind": "game-project", "repo": repo, "name": name}, nil
	})
	if err != nil && !errors.Is(err, errGameProjectReserved) {
		return s.gameProjectReason(ctx, d, "ボード作成の予約を保存できません")
	}
	if err != nil || !reserved || fleet.Text(state["name"]) != "" {
		return s.gameProjectReason(ctx, d, "ボード作成結果を確認中です")
	}
	project, postErr := api.CreateProjectBoard(ctx, repo, name)
	if postErr == nil {
		id, err = findGameBoard([]map[string]any{project}, name)
		if err == nil && id > 0 {
			return s.gameProjectConfirmed(ctx, d, name, id)
		}
	}
	// Even a failed response can follow a successful write.
	boards, err = api.ProjectBoards(ctx, repo)
	if err == nil && boards != nil {
		id, err = findGameBoard(boards, name)
		if err == nil && id > 0 {
			return s.gameProjectConfirmed(ctx, d, name, id)
		}
	}
	return s.gameProjectReason(ctx, d, "ボード作成結果を確認できません")
}

func (s *Service) gameProjectReason(ctx context.Context, d Record, reason string) (Record, int64, error) {
	next, err := s.change(ctx, d, func(next Record) {
		state := clone(row(next["gameProject"]))
		state["reason"] = reason
		next["gameProject"] = state
	})
	if err != nil {
		return d, 0, nil
	}
	return next, 0, nil
}
func (s *Service) gameProjectConfirmed(ctx context.Context, d Record, name string, id int64) (Record, int64, error) {
	next, err := s.change(ctx, d, func(next Record) { next["gameProject"] = Record{"name": name, "status": "confirmed", "id": id} })
	if err != nil {
		return d, 0, nil
	}
	return next, id, nil
}
