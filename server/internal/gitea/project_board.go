package gitea

import (
	"context"
	"errors"
	"net/http"
	"strconv"
)

// GameDirectories returns the contents of the games directory on the default branch.
func (c *Client) GameDirectories(ctx context.Context, repo string) ([]map[string]any, error) {
	base, err := RepoPath(repo)
	if err != nil {
		return nil, err
	}
	var entries []map[string]any
	err = c.Do(ctx, http.MethodGet, base+"/contents/games", nil, &entries)
	return entries, err
}

func (c *Client) ProjectBoards(ctx context.Context, repo string) ([]map[string]any, error) {
	base, err := RepoPath(repo)
	if err != nil {
		return nil, err
	}
	var result []map[string]any
	for page := 1; page <= 1000; page++ {
		var rows []map[string]any
		if err := c.Do(ctx, http.MethodGet, base+"/projects?limit=50&page="+strconv.Itoa(page), nil, &rows); err != nil {
			return nil, err
		}
		if rows == nil {
			return nil, errors.New("Giteaのボード一覧が不完全です")
		}
		result = append(result, rows...)
		if len(rows) < 50 {
			if result == nil {
				result = []map[string]any{}
			}
			return result, nil
		}
	}
	return nil, errors.New("Giteaのボード一覧を最後まで取得できませんでした")
}

func (c *Client) CreateProjectBoard(ctx context.Context, repo, title string) (map[string]any, error) {
	base, err := RepoPath(repo)
	if err != nil {
		return nil, err
	}
	var project map[string]any
	err = c.Do(ctx, http.MethodPost, base+"/projects", map[string]any{"title": title}, &project)
	return project, err
}
