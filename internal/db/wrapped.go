package db

import (
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
)

// usageSchemaVersion is the first schema that stores API message IDs, which
// are needed to count usage once.
const usageSchemaVersion = 3

// ErrOldSchema means that a database was written by a version that did not
// store API message IDs.
var ErrOldSchema = errors.New("database is from claude-stats 0.4.0 or earlier")

// OpenReadOnly opens an existing database without changing it: it runs no
// migrations and does not switch the journal mode.
func OpenReadOnly(path string) (*DB, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolve database path: %w", err)
	}
	// SQLite keeps the write-ahead log beside the target of a link.
	if abs, err = filepath.EvalSymlinks(abs); err != nil {
		return nil, fmt.Errorf("find database: %w", err)
	}

	// SQLite cannot open a WAL-mode file read-only without its side files, so a
	// lone copy is opened as immutable. With a WAL present that would hide data.
	query := "mode=ro"
	if wal, err := os.Stat(abs + "-wal"); err != nil || wal.Size() == 0 {
		query += "&immutable=1"
	}
	uri := url.URL{Scheme: "file", Path: abs, RawQuery: query}

	conn, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	db := &DB{conn: conn}

	var version int
	if err := conn.QueryRow("SELECT COALESCE(MAX(version), 0) FROM schema_version").Scan(&version); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("read schema version: %w", err)
	}
	if version < usageSchemaVersion {
		_ = conn.Close()
		return nil, ErrOldSchema
	}
	return db, nil
}

// Backup writes a complete copy of the database at src to dst, including
// changes that are still in the write-ahead log. It runs no migrations on src,
// and it replaces an existing dst only after the copy is complete.
func Backup(src, dst string) error {
	abs, err := filepath.Abs(src)
	if err != nil {
		return fmt.Errorf("resolve database path: %w", err)
	}
	srcInfo, err := os.Stat(abs)
	if err != nil {
		return fmt.Errorf("find database: %w", err)
	}
	// Replace the target of a link, not the link.
	if target, err := filepath.EvalSymlinks(dst); err == nil {
		dst = target
	} else if _, err := os.Readlink(dst); err == nil {
		return fmt.Errorf("the output file %s is a link to a missing file", dst)
	}
	mode := srcInfo.Mode().Perm()
	if dstInfo, err := os.Stat(dst); err == nil {
		if os.SameFile(srcInfo, dstInfo) {
			return errors.New("the output file is the database itself")
		}
		mode = dstInfo.Mode().Perm()
	}
	// SQLite would apply a leftover log to the new file.
	if wal, err := os.Stat(dst + "-wal"); err == nil && wal.Size() > 0 {
		return fmt.Errorf("the output file is a database in use: %s-wal exists", dst)
	}

	dir, err := os.MkdirTemp(filepath.Dir(dst), ".claude-stats-dump-*")
	if err != nil {
		return fmt.Errorf("create temporary directory: %w", err)
	}
	defer os.RemoveAll(dir) //nolint:errcheck

	uri := url.URL{Scheme: "file", Path: abs, RawQuery: "mode=rw&_pragma=busy_timeout(5000)"}
	conn, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer conn.Close() //nolint:errcheck

	tmp := filepath.Join(dir, "dump.db")
	if _, err := conn.Exec("VACUUM INTO ?", tmp); err != nil {
		return fmt.Errorf("copy database: %w", err)
	}
	if err := os.Chmod(tmp, mode); err != nil {
		return fmt.Errorf("set permissions of database copy: %w", err)
	}
	if err := os.Rename(tmp, dst); err != nil {
		return fmt.Errorf("move database copy: %w", err)
	}
	return nil
}

// UsageMessage is one stored message with its usage and session details.
type UsageMessage struct {
	UUID         string
	APIMessageID string // empty if unknown
	SessionID    string
	ProjectDir   string
	Timestamp    int64
	Role         string
	Model        string
	Input        int64
	Output       int64
	CacheCreate  int64
	CacheRead    int64
	Cost         float64
	CostRecorded bool // Cost is from the JSONL file, not from the price list
	Tools        []string
}

// GetUsageMessages returns the messages with from <= timestamp < to (Unix
// milliseconds), in time order, with the names of the tools they used.
func (db *DB) GetUsageMessages(from, to int64) ([]UsageMessage, error) {
	rows, err := db.conn.Query(`
		SELECT m.uuid, COALESCE(m.api_message_id, ''), m.session_id, COALESCE(s.project_dir, ''),
			m.timestamp, COALESCE(m.role, ''), COALESCE(m.model, ''),
			m.input_tokens, m.output_tokens, m.cache_creation_input_tokens, m.cache_read_input_tokens,
			m.cost_usd, COALESCE(m.cost_recorded, 0)
		FROM messages m LEFT JOIN sessions s ON s.session_id = m.session_id
		WHERE m.timestamp >= ? AND m.timestamp < ?
		ORDER BY m.timestamp, m.uuid`, from, to)
	if err != nil {
		return nil, fmt.Errorf("query usage messages: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	var out []UsageMessage
	index := make(map[string]int)
	for rows.Next() {
		var m UsageMessage
		if err := rows.Scan(&m.UUID, &m.APIMessageID, &m.SessionID, &m.ProjectDir,
			&m.Timestamp, &m.Role, &m.Model, &m.Input, &m.Output, &m.CacheCreate, &m.CacheRead,
			&m.Cost, &m.CostRecorded); err != nil {
			return nil, fmt.Errorf("scan usage message: %w", err)
		}
		index[m.UUID] = len(out)
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate usage messages: %w", err)
	}

	tools, err := db.conn.Query("SELECT message_uuid, tool_name FROM tool_uses ORDER BY id")
	if err != nil {
		return nil, fmt.Errorf("query tool uses: %w", err)
	}
	defer tools.Close() //nolint:errcheck

	for tools.Next() {
		var uuid, name string
		if err := tools.Scan(&uuid, &name); err != nil {
			return nil, fmt.Errorf("scan tool use: %w", err)
		}
		if i, ok := index[uuid]; ok {
			out[i].Tools = append(out[i].Tools, name)
		}
	}
	if err := tools.Err(); err != nil {
		return nil, fmt.Errorf("iterate tool uses: %w", err)
	}
	return out, nil
}
