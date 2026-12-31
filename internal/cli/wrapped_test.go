package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cnu/claude-stats/internal/db"
	"github.com/cnu/claude-stats/internal/parser"
	"github.com/cnu/claude-stats/internal/wrapped"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func wrappedDB(t *testing.T, path string, uuids ...string) {
	t.Helper()
	database, err := db.Open(path)
	require.NoError(t, err)
	defer database.Close() //nolint:errcheck
	for i, id := range uuids {
		require.NoError(t, database.IngestSession(
			parser.SessionFile{Path: id + ".jsonl", SessionID: "s-" + id},
			[]parser.ParsedMessage{{
				SessionID: "s-" + id, UUID: id, MessageID: "api-" + id, Role: "assistant", Model: "claude-opus-5-5",
				Timestamp: time.Date(2026, 5, 1+i, 10, 0, 0, 0, time.UTC), CWD: "/home/me/Projects/app",
				Usage: parser.UsageStats{InputTokens: 1_000_000},
			}}))
	}
}

func setWrappedFlags(t *testing.T, path string, include ...string) string {
	t.Helper()
	oldDB, oldOffline, oldTZ := dbPath, offline, timezone
	oldYear, oldFormat, oldOutput := wrappedYear, wrappedFormat, wrappedOutput
	oldInclude, oldSkip := wrappedInclude, wrappedSkipIngest
	t.Cleanup(func() {
		dbPath, offline, timezone = oldDB, oldOffline, oldTZ
		wrappedYear, wrappedFormat, wrappedOutput = oldYear, oldFormat, oldOutput
		wrappedInclude, wrappedSkipIngest = oldInclude, oldSkip
	})
	out := filepath.Join(t.TempDir(), "out.json")
	dbPath, offline, timezone = path, true, "UTC"
	wrappedYear, wrappedFormat, wrappedOutput = 2026, "json", out
	wrappedInclude, wrappedSkipIngest = include, true
	return out
}

func TestRunWrapped_CombinesMachines(t *testing.T) {
	dir := t.TempDir()
	local, laptop, dump := filepath.Join(dir, "local.db"), filepath.Join(dir, "laptop-live.db"), filepath.Join(dir, "laptop.db")
	wrappedDB(t, local, "shared", "a")
	wrappedDB(t, laptop, "shared", "b", "c")
	require.NoError(t, db.Backup(laptop, dump))

	out := setWrappedFlags(t, local, dump)
	require.NoError(t, runWrapped(wrappedCmd, nil))
	data, err := os.ReadFile(out)
	require.NoError(t, err)
	var r wrapped.Report
	require.NoError(t, json.Unmarshal(data, &r))
	assert.Equal(t, 4, r.Totals.Sessions)
	assert.InDelta(t, 16, r.Totals.CostUSD, 1e-9)
	require.Len(t, r.Machines, 2)
	assert.Equal(t, "laptop", r.Machines[1].Name)

	database, err := db.Open(local)
	require.NoError(t, err)
	defer database.Close() //nolint:errcheck
	n, err := database.GetSessionCount()
	require.NoError(t, err)
	assert.Equal(t, 2, n, "nothing is imported")
}

func TestRunWrapped_Errors(t *testing.T) {
	local := filepath.Join(t.TempDir(), "local.db")
	wrappedDB(t, local, "a")

	setWrappedFlags(t, local, local)
	assert.ErrorContains(t, runWrapped(wrappedCmd, nil), "already part of the report")

	wrappedInclude = []string{filepath.Join(t.TempDir(), "missing.db")}
	assert.Error(t, runWrapped(wrappedCmd, nil))

	wrappedInclude, wrappedOutput = nil, local
	assert.ErrorContains(t, runWrapped(wrappedCmd, nil), "is a database of the report")

	dbPath = filepath.Join(t.TempDir(), "new.db")
	wrappedOutput = dbPath
	assert.ErrorContains(t, runWrapped(wrappedCmd, nil), "is a database of the report")
	assert.NoFileExists(t, dbPath)

	wrappedFormat = "pdf"
	assert.ErrorContains(t, runWrapped(wrappedCmd, nil), "unknown format")
}

func TestRunWrapped_PNG(t *testing.T) {
	local := filepath.Join(t.TempDir(), "local.db")
	wrappedDB(t, local, "a")
	out := setWrappedFlags(t, local)
	wrappedFormat, wrappedLandscape = "png", true
	t.Cleanup(func() { wrappedLandscape = false })
	require.NoError(t, runWrapped(wrappedCmd, nil))
	data, err := os.ReadFile(out)
	require.NoError(t, err)
	assert.Equal(t, "\x89PNG", string(data[:4]))

	require.NoError(t, os.Remove(out))
	wrappedYear = 2020
	assert.ErrorIs(t, runWrapped(wrappedCmd, nil), wrapped.ErrNoUsage)
	assert.NoFileExists(t, out)

	wrappedOutput = ""
	assert.ErrorContains(t, runWrapped(wrappedCmd, nil), "needs an output file")
	wrappedFormat = "json"
	assert.ErrorContains(t, runWrapped(wrappedCmd, nil), "needs --format png")
}

func TestDefaultWrappedYear(t *testing.T) {
	assert.Equal(t, 2026, defaultWrappedYear(time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)))
	assert.Equal(t, 2026, defaultWrappedYear(time.Date(2027, 1, 31, 0, 0, 0, 0, time.UTC)))
	assert.Equal(t, 2027, defaultWrappedYear(time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)))
}
