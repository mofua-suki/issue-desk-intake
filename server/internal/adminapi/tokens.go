package adminapi

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"issue-desk-intake/server/internal/auth"
	"issue-desk-intake/server/internal/contract"
)

const tokenSelect = `SELECT t.id,t.name,t.issued_at,t.last_used_at,g.granted_at FROM api_tokens t LEFT JOIN api_token_grants g ON t.id=g.token_id`

func tokenView(id, name, issued string, last, granted sql.NullString) map[string]any {
	out := map[string]any{"id": id, "name": name, "issuedAt": issued, "lastUsedAt": nil, "delegate": granted.Valid, "grantedAt": nil}
	if last.Valid {
		out["lastUsedAt"] = last.String
	}
	if granted.Valid {
		out["grantedAt"] = granted.String
	}
	return out
}
func getToken(ctx context.Context, tx *sql.Tx, id string) (map[string]any, error) {
	var name, issued string
	var last, granted sql.NullString
	e := tx.QueryRowContext(ctx, bindSQL(tokenSelect+" WHERE t.id=?"), id).Scan(&id, &name, &issued, &last, &granted)
	if errors.Is(e, sql.ErrNoRows) {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	return tokenView(id, name, issued, last, granted), nil
}

// strategyOfficer reports whether p is the PC token designated by projectCreation.strategyOfficer.
func (s *service) strategyOfficer(p auth.Principal) bool {
	return s.StrategyOfficer != "" && p.Kind == auth.PC && p.Name == s.StrategyOfficer
}

// pcIssueName is the PC name rule of the admin CLI (admincli.validatePCIssueName).
var pcIssueName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,30}$`)

// tokenTarget is the audit target of a token operation: "<id>:<name>".
func tokenTarget(id string, name any) string { return id + ":" + str(name) }

// issuedByOfficer reports whether the strategy officer issued the token: the audit
// holds its token:issue of that id and name. The officer may revoke and (un)delegate
// only those, so it cannot act as another PC (a Worker's token, say).
func (s *service) issuedByOfficer(ctx context.Context, tx *sql.Tx, p auth.Principal, id string, name any) (bool, error) {
	var count int
	e := tx.QueryRowContext(ctx, bindSQL("SELECT COUNT(*) FROM admin_audit WHERE actor=? AND action=? AND target=?"), actor(p), "token:issue", tokenTarget(id, name)).Scan(&count)
	return count > 0, e
}

// tokens serves /api/tokens. The screen lists and (un)delegates tokens. The strategy
// officer's token also issues tokens under new names with its reserved prefix
// "<officer>-", and revokes and (un)delegates
// the ones it issued. It may delegate itself, but never revokes itself nor removes
// its own delegation, so it cannot lock itself out.
func (s *service) tokens(r *http.Request, p auth.Principal) (any, int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, e := s.AppDB.BeginTx(r.Context(), nil)
	if e != nil {
		return nil, 0, e
	}
	defer tx.Rollback()
	if r.URL.Path == "/api/tokens" && r.Method == http.MethodGet {
		return listTokens(r.Context(), tx)
	}
	if r.Method != http.MethodPost {
		return nil, 0, bad(404, "経路が見つかりません。")
	}
	if r.URL.Path == "/api/tokens" {
		return s.issueToken(r, tx, p)
	}
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/tokens/"), "/")
	if len(parts) != 2 || !uuidPattern.MatchString(parts[0]) || parts[1] != "delegate" && parts[1] != "revoke" {
		return nil, 0, bad(404, "経路が見つかりません。")
	}
	if parts[1] == "revoke" {
		return s.revokeToken(r, tx, p, parts[0])
	}
	data, e := body(r)
	if e != nil {
		return nil, 0, e
	}
	delegate, ok := data["delegate"].(bool)
	if !ok {
		return nil, 0, bad(400, "delegateにtrueかfalseを指定してください。")
	}
	if !delegate && s.strategyOfficer(p) && parts[0] == p.TokenID {
		return nil, 0, bad(409, "参謀のトークンは自分の運用の代行を外せません。")
	}
	before, e := getToken(r.Context(), tx, parts[0])
	if e != nil {
		return nil, 0, e
	}
	if before == nil {
		return nil, 0, bad(404, "このトークンは失効したか、発行し直されています。")
	}
	if s.strategyOfficer(p) && parts[0] != p.TokenID {
		if own, e := s.issuedByOfficer(r.Context(), tx, p, parts[0], before["name"]); e != nil {
			return nil, 0, e
		} else if !own {
			return nil, 0, bad(403, "参謀は自分が発行したトークンの運用の代行だけを付け外せます。")
		}
	}
	if delegate {
		_, e = tx.ExecContext(r.Context(), insertIgnoreSQL("api_token_grants", []string{"token_id", "granted_at"}, "SELECT id,? FROM api_tokens WHERE id=?"), iso(s.Now()), parts[0])
	} else {
		_, e = tx.ExecContext(r.Context(), "DELETE FROM api_token_grants WHERE token_id=?", parts[0])
	}
	if e != nil {
		return nil, 0, e
	}
	token, e := getToken(r.Context(), tx, parts[0])
	if e != nil {
		return nil, 0, e
	}
	if token == nil {
		return nil, 0, bad(404, "このトークンは失効しています。")
	}
	if before["delegate"] != delegate {
		if e = s.audit(r.Context(), tx, p, "token:delegate", tokenTarget(parts[0], token["name"])); e != nil {
			return nil, 0, e
		}
	}
	if e = tx.Commit(); e != nil {
		return nil, 0, e
	}
	return token, 200, nil
}

// issueToken issues a PC token named in the body for the strategy officer and
// returns its value in this response only (it is stored as a hash).
func (s *service) issueToken(r *http.Request, tx *sql.Tx, p auth.Principal) (any, int, error) {
	if !s.strategyOfficer(p) {
		return nil, 0, bad(403, "トークンの発行は、受付の設定で指名した参謀のトークンからだけ受け付けます（ほかは管理CLIで発行してください）。")
	}
	data, e := body(r)
	if e != nil {
		return nil, 0, e
	}
	if q := contract.OnlyKeys(data, "name"); q != nil {
		return nil, 0, q
	}
	name := str(data["name"])
	if !pcIssueName.MatchString(name) {
		return nil, 0, bad(400, "nameは小文字英字か数字で始まる1〜31文字（小文字英字・数字・ハイフン）にしてください。")
	}
	// 参謀が発行できるのは予約の接頭辞「<参謀の名前>-」の名前だけ。Worker などほかのPCの名前でトークンを作り、
	// そのPCになりすますことを防ぐ（管理CLIはこの接頭辞の名前を断る）。
	if !strings.HasPrefix(name, s.StrategyOfficer+"-") {
		return nil, 0, bad(403, "参謀が発行できるのは「"+s.StrategyOfficer+"-」で始まる名前だけです。")
	}
	value, e := auth.NewPCToken()
	if e != nil {
		return nil, 0, e
	}
	id := randomID()
	result, e := tx.ExecContext(r.Context(), bindSQL("INSERT INTO api_tokens(id,name,hash,issued_at) VALUES(?,?,?,?) ON CONFLICT DO NOTHING"), id, name, auth.Hash(value), s.Now().UTC().Format(time.RFC3339Nano))
	if e != nil {
		return nil, 0, e
	}
	if n, e := result.RowsAffected(); e != nil || n != 1 {
		if e != nil {
			return nil, 0, e
		}
		return nil, 0, bad(409, "同じ名前の有効なトークンがあるため発行しません。必要なら先に取り消してください。")
	}
	if e = s.audit(r.Context(), tx, p, "token:issue", tokenTarget(id, name)); e != nil {
		return nil, 0, e
	}
	token, e := getToken(r.Context(), tx, id)
	if e != nil {
		return nil, 0, e
	}
	if e = tx.Commit(); e != nil {
		return nil, 0, e
	}
	token["token"] = value
	return token, 201, nil
}

// revokeToken revokes a PC token the strategy officer issued, never its own.
func (s *service) revokeToken(r *http.Request, tx *sql.Tx, p auth.Principal, id string) (any, int, error) {
	if !s.strategyOfficer(p) {
		return nil, 0, bad(403, "トークンの取り消しは、受付の設定で指名した参謀のトークンからだけ受け付けます（ほかは管理CLIで失効してください）。")
	}
	if data, e := body(r); e != nil {
		return nil, 0, e
	} else if q := contract.OnlyKeys(data); q != nil {
		return nil, 0, q
	}
	if id == p.TokenID {
		return nil, 0, bad(409, "参謀のトークンは自分を取り消せません。")
	}
	token, e := getToken(r.Context(), tx, id)
	if e != nil {
		return nil, 0, e
	}
	if token == nil {
		return nil, 0, bad(404, "このトークンは失効したか、発行し直されています。")
	}
	if own, e := s.issuedByOfficer(r.Context(), tx, p, id, token["name"]); e != nil {
		return nil, 0, e
	} else if !own {
		return nil, 0, bad(403, "参謀は自分が発行したトークンだけを取り消せます。")
	}
	if _, e = tx.ExecContext(r.Context(), bindSQL("DELETE FROM api_token_grants WHERE token_id=?"), id); e != nil {
		return nil, 0, e
	}
	if _, e = tx.ExecContext(r.Context(), bindSQL("DELETE FROM api_tokens WHERE id=?"), id); e != nil {
		return nil, 0, e
	}
	if e = s.audit(r.Context(), tx, p, "token:revoke", tokenTarget(id, token["name"])); e != nil {
		return nil, 0, e
	}
	if e = tx.Commit(); e != nil {
		return nil, 0, e
	}
	return map[string]any{"id": id, "name": token["name"], "revoked": true}, 200, nil
}

// listTokens lists the issued tokens by name with their delegation.
func listTokens(ctx context.Context, tx *sql.Tx) (any, int, error) {
	rows, e := tx.QueryContext(ctx, bindSQL(tokenSelect+" ORDER BY t.name"))
	if e != nil {
		return nil, 0, e
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, name, issued string
		var last, granted sql.NullString
		if e = rows.Scan(&id, &name, &issued, &last, &granted); e != nil {
			return nil, 0, e
		}
		out = append(out, tokenView(id, name, issued, last, granted))
	}
	return out, 200, rows.Err()
}
