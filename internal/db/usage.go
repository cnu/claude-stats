package db

import (
	"database/sql"
	"fmt"

	"github.com/cnu/claude-stats/internal/pricing"
)

// usageRow is the usage stored on one assistant message row.
type usageRow struct {
	uuid, sessionID, model        string
	input, output, cCreate, cRead int
	cost                          float64
	recorded                      bool
}

const usageColumns = `uuid, session_id, COALESCE(model, ''), input_tokens, output_tokens,
	cache_creation_input_tokens, cache_read_input_tokens, cost_usd, COALESCE(cost_recorded, 0)`

func scanUsageRow(rows *sql.Rows) (usageRow, error) {
	var r usageRow
	err := rows.Scan(&r.uuid, &r.sessionID, &r.model, &r.input, &r.output, &r.cCreate, &r.cRead, &r.cost, &r.recorded)
	return r, err
}

// mergeUsage returns the rows of one API message with its usage on the first
// row and zero on the others. Lines written while the message was streaming can
// have partial counts, so each count is the maximum over the rows.
func mergeUsage(group []usageRow) []usageRow {
	out := make([]usageRow, len(group))
	first := group[0]
	first.cost, first.recorded = 0, false
	for i, r := range group {
		first.input = max(first.input, r.input)
		first.output = max(first.output, r.output)
		first.cCreate = max(first.cCreate, r.cCreate)
		first.cRead = max(first.cRead, r.cRead)
		if r.recorded {
			first.recorded = true
			first.cost = max(first.cost, r.cost)
		}
		out[i] = usageRow{uuid: r.uuid, sessionID: r.sessionID, model: r.model, recorded: r.recorded}
	}
	if !first.recorded {
		first.cost = pricing.CalculateCost(first.model, first.input, first.output, first.cCreate, first.cRead)
	}
	out[0] = first
	return out
}

// writeMerged merges the group and stores the rows that changed. It returns the
// number of rows changed.
func writeMerged(stmt *sql.Stmt, group []usageRow) (int, error) {
	changed := 0
	for i, r := range mergeUsage(group) {
		if r == group[i] {
			continue
		}
		if _, err := stmt.Exec(r.input, r.output, r.cCreate, r.cRead, r.cost, r.recorded, r.uuid); err != nil {
			return changed, fmt.Errorf("update usage of message %s: %w", r.uuid, err)
		}
		changed++
	}
	return changed, nil
}

func prepareUsageUpdate(tx *sql.Tx) (*sql.Stmt, error) {
	stmt, err := tx.Prepare(`
		UPDATE messages SET input_tokens = ?, output_tokens = ?, cache_creation_input_tokens = ?,
			cache_read_input_tokens = ?, cost_usd = ?, cost_recorded = ?
		WHERE uuid = ?`)
	if err != nil {
		return nil, fmt.Errorf("prepare usage update: %w", err)
	}
	return stmt, nil
}

// mergeUsageByAPIID makes each given API message count once, over all files and
// sessions. It adds every session that has a row of these messages to affected.
func mergeUsageByAPIID(tx *sql.Tx, apiIDs, affected map[string]bool) error {
	sel, err := tx.Prepare("SELECT " + usageColumns + ` FROM messages
		WHERE api_message_id = ? AND role = 'assistant' ORDER BY timestamp, uuid`)
	if err != nil {
		return fmt.Errorf("prepare usage query: %w", err)
	}
	defer sel.Close() //nolint:errcheck

	upd, err := prepareUsageUpdate(tx)
	if err != nil {
		return err
	}
	defer upd.Close() //nolint:errcheck

	for id := range apiIDs {
		group, err := queryUsage(sel, id)
		if err != nil {
			return err
		}
		if len(group) < 2 {
			continue
		}
		for _, r := range group {
			affected[r.sessionID] = true
		}
		if _, err := writeMerged(upd, group); err != nil {
			return err
		}
	}
	return nil
}

func queryUsage(stmt *sql.Stmt, args ...any) ([]usageRow, error) {
	rows, err := stmt.Query(args...)
	if err != nil {
		return nil, fmt.Errorf("query usage: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	var out []usageRow
	for rows.Next() {
		r, err := scanUsageRow(rows)
		if err != nil {
			return nil, fmt.Errorf("scan usage: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate usage: %w", err)
	}
	return out, nil
}

// repairLegacyUsage removes the double count from rows ingested before API
// message IDs were stored. Their JSONL files may be gone, so rows of one API
// message are recognized by equal session, model, input, and cache tokens. It
// also deletes tool uses that earlier versions stored twice. Repaired rows get
// an empty ID, so a second run does nothing. It returns the rows changed.
func repairLegacyUsage(tx *sql.Tx) (int, error) {
	if _, err := tx.Exec(`
		DELETE FROM tool_uses WHERE id IN (
			SELECT id FROM (
				SELECT t.id, ROW_NUMBER() OVER (
					PARTITION BY t.message_uuid, t.tool_name, t.tool_input_preview, t.timestamp ORDER BY t.id) AS n
				FROM tool_uses t JOIN messages m ON m.uuid = t.message_uuid
				WHERE m.api_message_id IS NULL)
			WHERE n > 1)`); err != nil {
		return 0, fmt.Errorf("delete repeated tool_uses: %w", err)
	}

	sel, err := tx.Prepare("SELECT " + usageColumns + ` FROM messages
		WHERE api_message_id IS NULL AND role = 'assistant'
			AND input_tokens + cache_creation_input_tokens + cache_read_input_tokens > 0
		ORDER BY timestamp, uuid`)
	if err != nil {
		return 0, fmt.Errorf("prepare legacy query: %w", err)
	}
	defer sel.Close() //nolint:errcheck

	rows, err := queryUsage(sel)
	if err != nil {
		return 0, err
	}

	type key struct {
		sessionID, model      string
		input, cCreate, cRead int
	}
	groups := make(map[key][]usageRow)
	for _, r := range rows {
		k := key{r.sessionID, r.model, r.input, r.cCreate, r.cRead}
		groups[k] = append(groups[k], r)
	}

	upd, err := prepareUsageUpdate(tx)
	if err != nil {
		return 0, err
	}
	defer upd.Close() //nolint:errcheck

	changed := 0
	for _, g := range groups {
		if len(g) < 2 {
			continue
		}
		n, err := writeMerged(upd, g)
		if err != nil {
			return changed, err
		}
		changed += n
	}

	if _, err := tx.Exec("UPDATE messages SET api_message_id = '' WHERE api_message_id IS NULL"); err != nil {
		return changed, fmt.Errorf("mark repaired messages: %w", err)
	}
	return changed, nil
}

// NeedsUsageRepair reports whether the database still has assistant messages
// whose usage may be counted more than once. RecalculateCosts repairs them.
func (db *DB) NeedsUsageRepair() (bool, error) {
	var needs bool
	err := db.conn.QueryRow(`SELECT EXISTS(
		SELECT 1 FROM messages WHERE api_message_id IS NULL AND role = 'assistant')`).Scan(&needs)
	if err != nil {
		return false, fmt.Errorf("check usage repair: %w", err)
	}
	return needs, nil
}
