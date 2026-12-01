package adminapi

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"issue-desk-intake/server/internal/auth"
	"issue-desk-intake/server/internal/contract"
)

const delegationKindRetry = "implementation-limit-retry"

var delegationProjectPattern = regexp.MustCompile(`(?i)^[a-z0-9][a-z0-9_.-]*/[a-z0-9][a-z0-9_.-]*$`)

func parseStatedAt(v any) (time.Time, bool) {
	stated, ok := moment(v)
	if !ok {
		parsed, parseErr := time.Parse("2006-01-02T15:04Z07:00", str(v))
		stated, ok = parsed, parseErr == nil
	}
	return stated, ok
}

func decodeDelegationProjects(v any) ([]string, error) {
	var projects []string
	if err := json.Unmarshal([]byte(str(v)), &projects); err != nil {
		return nil, err
	}
	return projects, nil
}

func delegationAllowsTarget(projects []string, target string) bool {
	for _, project := range projects {
		if project == "*" || strings.EqualFold(project, target) {
			return true
		}
	}
	return false
}

func delegationStatus(row map[string]any) string {
	if row["revoked_at"] != nil {
		return "revoked"
	}
	return "active"
}

func delegationView(row map[string]any) map[string]any {
	projects, _ := decodeDelegationProjects(row["projects"])
	if projects == nil {
		projects = []string{}
	}
	return map[string]any{
		"id":       row["id"],
		"kind":     row["kind"],
		"projects": projects,
		"status":   delegationStatus(row),
		"evidence": map[string]any{
			"quote":    row["quote"],
			"statedAt": row["stated_at"],
		},
		"createdBy": row["created_by"],
		"createdAt": row["created_at"],
		"revokedAt": row["revoked_at"],
		"revokedBy": row["revoked_by"],
	}
}

func (s *service) delegations(r *http.Request, p auth.Principal) (any, int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx := r.Context()
	id, action, e := idRoute(strings.TrimPrefix(r.URL.Path, "/api/strategist-delegations"), grantPattern, "経路が見つかりません。")
	if e != nil {
		return nil, 0, e
	}
	tx, e := s.beginRepair(ctx)
	if e != nil {
		return nil, 0, e
	}
	defer tx.Rollback()
	now := s.Now()
	if r.Method == http.MethodGet {
		return readDelegations(ctx, tx, r, id, action)
	}
	if r.Method != http.MethodPost {
		return nil, 0, bad(405, "このメソッドは使えません。")
	}
	if id == "" {
		return s.registerDelegation(ctx, tx, r, p, now)
	}
	if action != "revoke" {
		return nil, 0, bad(404, "経路が見つかりません。")
	}
	return s.revokeDelegation(ctx, tx, p, id, now)
}

func readDelegations(ctx context.Context, tx queryRunner, r *http.Request, id, action string) (any, int, error) {
	if action != "" {
		return nil, 0, bad(405, "このメソッドは使えません。")
	}
	if id != "" {
		row, e := queryMap(ctx, tx, "SELECT * FROM strategist_delegations WHERE id=?", id)
		if e != nil {
			return nil, 0, e
		}
		if row == nil {
			return nil, 0, bad(404, "委任の記録が見つかりません。")
		}
		return delegationView(row), 200, nil
	}
	status := r.URL.Query().Get("status")
	if status == "" {
		status = "active"
	}
	if status != "active" && status != "all" {
		return nil, 0, bad(400, "一覧の絞り込みを確認してください。")
	}
	query := "SELECT * FROM strategist_delegations"
	if status == "active" {
		query += " WHERE revoked_at IS NULL"
	}
	rows, e := queryMaps(ctx, tx, query+" ORDER BY created_at DESC,id")
	if e != nil {
		return nil, 0, e
	}
	out := []map[string]any{}
	for _, row := range rows {
		out = append(out, delegationView(row))
	}
	return map[string]any{"delegations": out}, 200, nil
}

type delegationFields struct {
	id       string
	kind     string
	projects []string
	quote    string
	stated   time.Time
}

func delegationRequest(data map[string]any, now time.Time) (delegationFields, error) {
	if problem := contract.OnlyKeys(data, "id", "kind", "projects", "evidence"); problem != nil {
		return delegationFields{}, problem
	}
	id, kind := str(data["id"]), str(data["kind"])
	if !grantPattern.MatchString(id) || kind != delegationKindRetry {
		return delegationFields{}, bad(400, "委任の記録の入力を確認してください。")
	}
	rawProjects, ok := data["projects"].([]any)
	if !ok || len(rawProjects) == 0 {
		return delegationFields{}, bad(400, "対象プロジェクトは[\"*\"]またはowner/repoの配列で指定してください。")
	}
	projects := make([]string, 0, len(rawProjects))
	if len(rawProjects) == 1 && rawProjects[0] == "*" {
		projects = append(projects, "*")
	} else {
		seen := make(map[string]bool, len(rawProjects))
		for _, item := range rawProjects {
			project, isStr := item.(string)
			lower := strings.ToLower(project)
			if !isStr || !delegationProjectPattern.MatchString(project) || seen[lower] {
				return delegationFields{}, bad(400, "対象プロジェクトは[\"*\"]またはowner/repoの配列で指定してください。")
			}
			seen[lower] = true
			projects = append(projects, project)
		}
	}
	evidence := obj(data["evidence"])
	if evidence == nil {
		return delegationFields{}, bad(400, "委任の根拠を指定してください。")
	}
	if problem := contract.OnlyKeys(evidence, "quote", "statedAt"); problem != nil {
		return delegationFields{}, problem
	}
	quote := strings.TrimSpace(str(evidence["quote"]))
	stated, ok := parseStatedAt(evidence["statedAt"])
	if quote == "" || strings.ContainsRune(quote, 0) || utf8.RuneCountInString(quote) > 2000 || !ok || stated.After(now) {
		return delegationFields{}, bad(400, "根拠の引用と未来でない発言時刻を指定してください。")
	}
	return delegationFields{id: id, kind: kind, projects: projects, quote: quote, stated: stated}, nil
}

func (s *service) registerDelegation(ctx context.Context, tx *repairTx, r *http.Request, p auth.Principal, now time.Time) (any, int, error) {
	data, e := body(r)
	if e != nil {
		return nil, 0, e
	}
	request, e := delegationRequest(data, now)
	if e != nil {
		return nil, 0, e
	}
	if _, e = tx.ExecContext(ctx, "LOCK TABLE strategist_delegations IN EXCLUSIVE MODE"); e != nil {
		return nil, 0, e
	}
	same, e := queryMap(ctx, tx, "SELECT * FROM strategist_delegations WHERE id=?", request.id)
	if e != nil {
		return nil, 0, e
	}
	if same != nil {
		sameProjects, e := decodeDelegationProjects(same["projects"])
		if e != nil {
			return nil, 0, e
		}
		sameTime, ok := moment(same["stated_at"])
		if same["kind"] != request.kind || !reflect.DeepEqual(sameProjects, request.projects) || same["quote"] != request.quote || !ok || !sameTime.Equal(request.stated) {
			return nil, 0, bad(409, "同じidで内容の違う委任の記録が既にあります。")
		}
		return delegationView(same), 200, nil
	}
	projectsJSON, e := json.Marshal(request.projects)
	if e != nil {
		return nil, 0, e
	}
	_, e = tx.ExecContext(ctx, "INSERT INTO strategist_delegations(id,kind,projects,quote,stated_at,created_by,created_at) VALUES(?,?,?::jsonb,?,?,?,?)", request.id, request.kind, string(projectsJSON), request.quote, iso(request.stated), actor(p), iso(now))
	if e != nil {
		return nil, 0, e
	}
	row, e := queryMap(ctx, tx, "SELECT * FROM strategist_delegations WHERE id=?", request.id)
	if e != nil {
		return nil, 0, e
	}
	appTx, e := s.AppDB.BeginTx(ctx, nil)
	if e != nil {
		return nil, 0, e
	}
	defer appTx.Rollback()
	if e = s.audit(ctx, appTx, p, "strategist-delegation:create", request.id); e != nil {
		return nil, 0, e
	}
	if e = tx.Commit(); e != nil {
		return nil, 0, e
	}
	if e = appTx.Commit(); e != nil {
		return nil, 0, e
	}
	s.log("参謀の委任の記録を保存しました: create " + request.id)
	return delegationView(row), 201, nil
}

func (s *service) revokeDelegation(ctx context.Context, tx *repairTx, p auth.Principal, id string, now time.Time) (any, int, error) {
	// Lock permission_grants before strategist_delegations to match grants.go and avoid deadlocks.
	if _, e := tx.ExecContext(ctx, "LOCK TABLE permission_grants IN EXCLUSIVE MODE"); e != nil {
		return nil, 0, e
	}
	if _, e := tx.ExecContext(ctx, "LOCK TABLE strategist_delegations IN EXCLUSIVE MODE"); e != nil {
		return nil, 0, e
	}
	row, e := queryMap(ctx, tx, "SELECT * FROM strategist_delegations WHERE id=?", id)
	if e != nil {
		return nil, 0, e
	}
	if row == nil {
		return nil, 0, bad(404, "委任の記録が見つかりません。")
	}
	if row["revoked_at"] != nil {
		return delegationView(row), 200, nil
	}
	if _, e = tx.ExecContext(ctx, "UPDATE strategist_delegations SET revoked_at=?,revoked_by=? WHERE id=?", iso(now), actor(p), id); e != nil {
		return nil, 0, e
	}
	revokedGrants, e := queryMaps(ctx, tx, "UPDATE permission_grants SET revoked_at=?,revoked_by=? WHERE delegation_id=? AND revoked_at IS NULL AND (expires_at IS NULL OR date_trunc('milliseconds', expires_at) > ?) RETURNING id", iso(now), actor(p), id, now)
	if e != nil {
		return nil, 0, e
	}
	revokedGrantIDs := make([]string, 0, len(revokedGrants))
	for _, g := range revokedGrants {
		revokedGrantIDs = append(revokedGrantIDs, str(g["id"]))
	}
	sort.Strings(revokedGrantIDs)
	auditTarget, e := json.Marshal(struct {
		DelegationID    string   `json:"delegationId"`
		RevokedGrantIDs []string `json:"revokedGrantIds"`
	}{
		DelegationID:    id,
		RevokedGrantIDs: revokedGrantIDs,
	})
	if e != nil {
		return nil, 0, e
	}
	row, e = queryMap(ctx, tx, "SELECT * FROM strategist_delegations WHERE id=?", id)
	if e != nil {
		return nil, 0, e
	}
	appTx, e := s.AppDB.BeginTx(ctx, nil)
	if e != nil {
		return nil, 0, e
	}
	defer appTx.Rollback()
	if e = s.audit(ctx, appTx, p, "strategist-delegation:revoke", string(auditTarget)); e != nil {
		return nil, 0, e
	}
	if e = tx.Commit(); e != nil {
		return nil, 0, e
	}
	if e = appTx.Commit(); e != nil {
		return nil, 0, e
	}
	s.log("参謀の委任の記録を取り消しました: revoke " + id)
	for _, grantID := range revokedGrantIDs {
		s.notify("permission-grant", grantID)
	}
	return delegationView(row), 200, nil
}
