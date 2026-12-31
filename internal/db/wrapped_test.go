package db

import (
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func fileDB(t *testing.T) (*DB, string) {
	t.Helper()
	// The name checks that the path is escaped in the SQLite URI.
	path := filepath.Join(t.TempDir(), "my stats#%41.db")
	db, err := Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	ingestMain(t, db, "s1", asst("s1", "u1", "api1", 0, 100, 10, "Bash", "Read"), asst("s1", "u2", "api1", 1, 100, 10))
	return db, path
}

func TestGetUsageMessages(t *testing.T) {
	db, _ := fileDB(t)
	all, err := db.GetUsageMessages(0, math.MaxInt64)
	require.NoError(t, err)
	require.Len(t, all, 2)
	assert.Equal(t, []string{"Bash", "Read"}, all[0].Tools)
	assert.Equal(t, "api1", all[0].APIMessageID)
	assert.EqualValues(t, 100, all[0].Input)
	assert.Zero(t, all[1].Input, "the usage is on one row")

	part, err := db.GetUsageMessages(all[0].Timestamp, all[1].Timestamp)
	require.NoError(t, err)
	require.Len(t, part, 1, "the end is not included")
	assert.Equal(t, "u1", part[0].UUID)
}

func TestBackup_IncludesWAL(t *testing.T) {
	db, path := fileDB(t) // still open, so the data is only in the WAL
	wal, err := os.Stat(path + "-wal")
	require.NoError(t, err)
	require.NotZero(t, wal.Size())

	out := filepath.Join(t.TempDir(), "dump.db")
	require.NoError(t, os.WriteFile(out, []byte("old file"), 0o600))
	link := filepath.Join(t.TempDir(), "link.db")
	require.NoError(t, os.Symlink(out, link))
	require.NoError(t, Backup(path, link))
	info, err := os.Lstat(out)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode(), "the link target is replaced and stays private")

	before, err := os.ReadFile(out)
	require.NoError(t, err)
	dump, err := OpenReadOnly(out)
	require.NoError(t, err)
	defer dump.Close() //nolint:errcheck
	n, err := dump.GetMessageCount()
	require.NoError(t, err)
	assert.Equal(t, 2, n)

	_, err = dump.Conn().Exec("DELETE FROM tool_uses")
	assert.Error(t, err, "the database is read-only")
	after, err := os.ReadFile(out)
	require.NoError(t, err)
	assert.Equal(t, before, after)
	entries, err := os.ReadDir(filepath.Dir(out))
	require.NoError(t, err)
	assert.Len(t, entries, 1, "no side files or temporary files")

	assert.Error(t, Backup(path, path), "a database cannot replace itself")
	assert.Error(t, Backup(out, path), "a database in use cannot be replaced")
	dangling := filepath.Join(t.TempDir(), "dangling.db")
	require.NoError(t, os.Symlink(filepath.Join(t.TempDir(), "missing.db"), dangling))
	assert.ErrorContains(t, Backup(path, dangling), "link to a missing file")
	n, err = db.GetMessageCount()
	require.NoError(t, err)
	assert.Equal(t, 2, n)
}

func TestBackup_DoesNotMigrate(t *testing.T) {
	db, path := fileDB(t)
	_, err := db.conn.Exec("DELETE FROM schema_version WHERE version = 3")
	require.NoError(t, err)

	out := filepath.Join(t.TempDir(), "dump.db")
	require.NoError(t, Backup(path, out))
	_, err = OpenReadOnly(out)
	assert.ErrorIs(t, err, ErrOldSchema)
}

func TestOpenReadOnly_RawCopyAndLiveDatabase(t *testing.T) {
	db, path := fileDB(t)
	live, err := OpenReadOnly(path)
	require.NoError(t, err)
	defer live.Close() //nolint:errcheck
	n, err := live.GetMessageCount()
	require.NoError(t, err)
	assert.Equal(t, 2, n, "data in the WAL is visible")

	link := filepath.Join(t.TempDir(), "link.db")
	require.NoError(t, os.Symlink(path, link))
	linked, err := OpenReadOnly(link)
	require.NoError(t, err)
	defer linked.Close() //nolint:errcheck
	n, err = linked.GetMessageCount()
	require.NoError(t, err)
	assert.Equal(t, 2, n, "data in the WAL is visible through a link")

	// Version 0.4.1 made dumps as raw copies, which are still in WAL mode.
	_, err = db.conn.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
	require.NoError(t, err)
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	copied := filepath.Join(t.TempDir(), "raw.db")
	require.NoError(t, os.WriteFile(copied, raw, 0o600))
	old, err := OpenReadOnly(copied)
	require.NoError(t, err)
	defer old.Close() //nolint:errcheck
	n, err = old.GetMessageCount()
	require.NoError(t, err)
	assert.Equal(t, 2, n)
}

func TestOpenReadOnly_Errors(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.db")
	_, err := OpenReadOnly(missing)
	assert.Error(t, err)
	assert.NoFileExists(t, missing)

	text := filepath.Join(t.TempDir(), "text.db")
	require.NoError(t, os.WriteFile(text, []byte("this is not a database file"), 0o600))
	_, err = OpenReadOnly(text)
	assert.Error(t, err)
}
