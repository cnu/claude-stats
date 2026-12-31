package db

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/cnu/claude-stats/internal/parser"
	"github.com/cnu/claude-stats/internal/pricing"
)

// CheckFileState checks if a file needs ingestion by comparing size and mtime.
func (db *DB) CheckFileState(path string, size int64, modTime time.Time) (bool, error) {
	var storedSize int64
	var storedMtime int64

	err := db.conn.QueryRow(
		"SELECT file_size, mod_time FROM ingest_meta WHERE file_path = ?", path,
	).Scan(&storedSize, &storedMtime)

	if err == sql.ErrNoRows {
		return true, nil // New file
	}
	if err != nil {
		return false, fmt.Errorf("check file state: %w", err)
	}

	// Needs re-ingest if size or mtime changed
	return size != storedSize || modTime.Unix() != storedMtime, nil
}

// UpdateIngestMeta records file ingestion metadata.
func (db *DB) UpdateIngestMeta(path string, size int64, modTime time.Time, lineCount int) error {
	_, err := db.conn.Exec(`
		INSERT OR REPLACE INTO ingest_meta (file_path, file_size, mod_time, line_count, ingested_at)
		VALUES (?, ?, ?, ?, ?)`,
		path, size, modTime.Unix(), lineCount, time.Now().Unix(),
	)
	if err != nil {
		return fmt.Errorf("update ingest meta: %w", err)
	}
	return nil
}

// IngestSession stores all messages and tool uses from a parsed session file.
// It computes costs and aggregates session-level stats. Messages already in the
// database are updated in place, so subagent messages of the session are kept.
func (db *DB) IngestSession(sessionFile parser.SessionFile, messages []parser.ParsedMessage) error {
	if len(messages) == 0 {
		return nil
	}

	tx, err := db.conn.Begin()
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck

	sessionID := messages[0].SessionID

	var projectDir, gitBranch, version string
	firstMsg, lastMsg := messages[0].Timestamp.UnixMilli(), messages[0].Timestamp.UnixMilli()
	for _, msg := range messages {
		firstMsg = min(firstMsg, msg.Timestamp.UnixMilli())
		lastMsg = max(lastMsg, msg.Timestamp.UnixMilli())
		if projectDir == "" {
			projectDir = msg.CWD
		}
		if msg.GitBranch != "" {
			gitBranch = msg.GitBranch
		}
		if msg.Version != "" {
			version = msg.Version
		}
	}

	// The times from the file remain only if the session owns no messages,
	// because every line is a copy from the session it resumed.
	if _, err := tx.Exec(`
		INSERT INTO sessions (session_id, file_path, project_dir, project_name, git_branch, claude_version,
			first_message_at, last_message_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(session_id) DO UPDATE SET
			file_path = excluded.file_path, project_dir = excluded.project_dir,
			project_name = excluded.project_name, git_branch = excluded.git_branch,
			claude_version = excluded.claude_version,
			first_message_at = excluded.first_message_at, last_message_at = excluded.last_message_at`,
		sessionID, sessionFile.Path, projectDir, extractProjectName(projectDir), gitBranch, version, firstMsg, lastMsg,
	); err != nil {
		return fmt.Errorf("upsert session: %w", err)
	}

	if err := storeMessages(tx, sessionID, messages); err != nil {
		return err
	}
	return tx.Commit()
}

// IngestSubagent adds subagent messages to their parent session.
// It stores messages and tool uses, then updates the session aggregates.
func (db *DB) IngestSubagent(sessionFile parser.SessionFile, messages []parser.ParsedMessage) error {
	if len(messages) == 0 {
		return nil
	}

	tx, err := db.conn.Begin()
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck

	// The parent may not exist if its main file has not been ingested. The
	// placeholder is completed when it is.
	if _, err := tx.Exec("INSERT INTO sessions (session_id, file_path) VALUES (?, ?) ON CONFLICT(session_id) DO NOTHING",
		sessionFile.SessionID, sessionFile.Path); err != nil {
		return fmt.Errorf("insert placeholder session: %w", err)
	}

	if err := storeMessages(tx, sessionFile.SessionID, messages); err != nil {
		return err
	}
	return tx.Commit()
}

// storeMessages upserts messages and their tool uses, counts the usage of each
// API message once, and refreshes the aggregates of every affected session.
func storeMessages(tx *sql.Tx, sessionID string, messages []parser.ParsedMessage) error {
	// A message copied into a second file (a resumed session) keeps its
	// original session and time.
	msgStmt, err := tx.Prepare(`
		INSERT INTO messages (uuid, session_id, parent_uuid, timestamp, role, model,
			input_tokens, output_tokens, cache_creation_input_tokens, cache_read_input_tokens,
			cost_usd, cost_recorded, duration_ms, content_preview, api_message_id)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(uuid) DO UPDATE SET
			parent_uuid = excluded.parent_uuid, role = excluded.role, model = excluded.model,
			input_tokens = excluded.input_tokens, output_tokens = excluded.output_tokens,
			cache_creation_input_tokens = excluded.cache_creation_input_tokens,
			cache_read_input_tokens = excluded.cache_read_input_tokens,
			cost_usd = excluded.cost_usd, cost_recorded = excluded.cost_recorded,
			duration_ms = excluded.duration_ms, content_preview = excluded.content_preview,
			api_message_id = excluded.api_message_id
		RETURNING session_id`)
	if err != nil {
		return fmt.Errorf("prepare message upsert: %w", err)
	}
	defer msgStmt.Close() //nolint:errcheck

	delToolStmt, err := tx.Prepare("DELETE FROM tool_uses WHERE message_uuid = ?")
	if err != nil {
		return fmt.Errorf("prepare tool_use delete: %w", err)
	}
	defer delToolStmt.Close() //nolint:errcheck

	toolStmt, err := tx.Prepare(`
		INSERT INTO tool_uses (message_uuid, session_id, tool_name, tool_input_preview, timestamp)
		VALUES (?, ?, ?, ?, ?)`)
	if err != nil {
		return fmt.Errorf("prepare tool_use insert: %w", err)
	}
	defer toolStmt.Close() //nolint:errcheck

	affected := map[string]bool{sessionID: true}
	apiIDs := make(map[string]bool)

	for _, msg := range messages {
		tsMs := msg.Timestamp.UnixMilli()

		var costUSD float64
		if msg.CostUSD != nil {
			costUSD = *msg.CostUSD
		} else if msg.Role == "assistant" {
			costUSD = pricing.CalculateCost(
				msg.Model,
				msg.Usage.InputTokens,
				msg.Usage.OutputTokens,
				msg.Usage.CacheCreationInputTokens,
				msg.Usage.CacheReadInputTokens,
			)
		}

		var owner string
		if err := msgStmt.QueryRow(
			msg.UUID, sessionID, msg.ParentUUID, tsMs, msg.Role, msg.Model,
			msg.Usage.InputTokens, msg.Usage.OutputTokens,
			msg.Usage.CacheCreationInputTokens, msg.Usage.CacheReadInputTokens,
			costUSD, msg.CostUSD != nil, msg.DurationMs, msg.ContentPreview, msg.MessageID,
		).Scan(&owner); err != nil {
			return fmt.Errorf("upsert message %s: %w", msg.UUID, err)
		}
		affected[owner] = true
		if msg.Role == "assistant" && msg.MessageID != "" {
			apiIDs[msg.MessageID] = true
		}

		if _, err := delToolStmt.Exec(msg.UUID); err != nil {
			return fmt.Errorf("delete old tool_uses: %w", err)
		}
		for _, tu := range msg.ToolUses {
			if _, err := toolStmt.Exec(msg.UUID, owner, tu.Name, tu.InputPreview, tsMs); err != nil {
				return fmt.Errorf("insert tool_use: %w", err)
			}
		}
	}

	if err := mergeUsageByAPIID(tx, apiIDs, affected); err != nil {
		return err
	}
	for id := range affected {
		if err := updateSessionAggregates(tx, id); err != nil {
			return err
		}
	}
	return nil
}

// updateSessionAggregates recomputes the session totals from its messages.
func updateSessionAggregates(tx *sql.Tx, sessionID string) error {
	if _, err := tx.Exec(`
		UPDATE sessions SET (message_count, user_message_count, assistant_message_count,
			total_input_tokens, total_output_tokens,
			total_cache_create_tokens, total_cache_read_tokens, total_cost_usd,
			first_message_at, last_message_at, total_duration_ms) = (
			SELECT COUNT(*),
				COALESCE(SUM(role = 'user'), 0), COALESCE(SUM(role = 'assistant'), 0),
				COALESCE(SUM(input_tokens), 0), COALESCE(SUM(output_tokens), 0),
				COALESCE(SUM(cache_creation_input_tokens), 0), COALESCE(SUM(cache_read_input_tokens), 0),
				COALESCE(SUM(cost_usd), 0),
				COALESCE(MIN(timestamp), sessions.first_message_at),
				COALESCE(MAX(timestamp), sessions.last_message_at),
				COALESCE(MAX(timestamp) - MIN(timestamp), 0)
			FROM messages WHERE session_id = ?)
		WHERE session_id = ?`, sessionID, sessionID); err != nil {
		return fmt.Errorf("update session aggregates: %w", err)
	}
	return nil
}

// RebuildDailyStats rebuilds the daily_stats table from messages data.
func (db *DB) RebuildDailyStats(tz *time.Location) error {
	if tz == nil {
		tz = time.Local
	}

	// Clear and rebuild
	if _, err := db.conn.Exec("DELETE FROM daily_stats"); err != nil {
		return fmt.Errorf("clear daily_stats: %w", err)
	}

	rows, err := db.conn.Query(`
		SELECT
			m.timestamp,
			m.session_id,
			m.model,
			m.input_tokens,
			m.output_tokens,
			m.cache_creation_input_tokens,
			m.cache_read_input_tokens,
			m.cost_usd
		FROM messages m
		ORDER BY m.timestamp`)
	if err != nil {
		return fmt.Errorf("query messages for daily stats: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	type dayData struct {
		sessions     map[string]bool
		messageCount int
		inputTokens  int
		outputTokens int
		cacheCreate  int
		cacheRead    int
		totalCost    float64
		models       map[string]bool
	}

	days := make(map[string]*dayData)

	for rows.Next() {
		var (
			tsMs                            int64
			sessionID, model                string
			inputTok, outputTok, cc, cr     int
			costUSD                         float64
		)
		if err := rows.Scan(&tsMs, &sessionID, &model, &inputTok, &outputTok, &cc, &cr, &costUSD); err != nil {
			return fmt.Errorf("scan message row: %w", err)
		}

		t := time.UnixMilli(tsMs).In(tz)
		dateKey := t.Format("2006-01-02")

		d, ok := days[dateKey]
		if !ok {
			d = &dayData{
				sessions: make(map[string]bool),
				models:   make(map[string]bool),
			}
			days[dateKey] = d
		}

		d.sessions[sessionID] = true
		d.messageCount++
		d.inputTokens += inputTok
		d.outputTokens += outputTok
		d.cacheCreate += cc
		d.cacheRead += cr
		d.totalCost += costUSD
		if model != "" {
			d.models[model] = true
		}
	}

	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate messages: %w", err)
	}

	stmt, err := db.conn.Prepare(`
		INSERT INTO daily_stats (date_key, session_count, message_count,
			input_tokens, output_tokens, cache_create_tokens, cache_read_tokens,
			total_cost_usd, models_used)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return fmt.Errorf("prepare daily_stats insert: %w", err)
	}
	defer stmt.Close() //nolint:errcheck

	for dateKey, d := range days {
		models := make([]string, 0, len(d.models))
		for m := range d.models {
			models = append(models, m)
		}
		modelsJSON, _ := json.Marshal(models)

		if _, err := stmt.Exec(dateKey, len(d.sessions), d.messageCount,
			d.inputTokens, d.outputTokens, d.cacheCreate, d.cacheRead,
			d.totalCost, string(modelsJSON)); err != nil {
			return fmt.Errorf("insert daily_stats %s: %w", dateKey, err)
		}
	}

	return nil
}

// extractProjectName derives a project name from a working directory path.
// Uses the last two path components (e.g., "/Users/cnu/Projects/myapp" -> "Projects/myapp").
func extractProjectName(cwd string) string {
	if cwd == "" {
		return ""
	}
	cwd = filepath.Clean(cwd)
	parts := strings.Split(cwd, string(filepath.Separator))
	if len(parts) >= 2 {
		return strings.Join(parts[len(parts)-2:], "/")
	}
	if len(parts) == 1 {
		return parts[0]
	}
	return cwd
}
