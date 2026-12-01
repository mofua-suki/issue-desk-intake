// Package failurepatterns persists shared failure lessons.
package failurepatterns

import (
	"context"
	"database/sql"
	"encoding/json"
)

// Add atomically retains the first record for an ID, including across servers.
func Add(ctx context.Context, tx *sql.Tx, id string, record map[string]any) (map[string]any, bool, error) {
	raw, err := json.Marshal(record)
	if err != nil {
		return nil, false, err
	}
	result, err := tx.ExecContext(ctx, "INSERT INTO failure_patterns(id,json) VALUES(?,?) ON CONFLICT(id) DO NOTHING", id, string(raw))
	if err != nil {
		return nil, false, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return nil, false, err
	}
	var saved string
	if err = tx.QueryRowContext(ctx, "SELECT json FROM failure_patterns WHERE id=?", id).Scan(&saved); err != nil {
		return nil, false, err
	}
	var out map[string]any
	err = json.Unmarshal([]byte(saved), &out)
	return out, n == 1, err
}
