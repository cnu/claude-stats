package tui

import (
	"testing"
	"time"

	"github.com/cnu/claude-stats/internal/db"
	"github.com/cnu/claude-stats/internal/parser"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDashboard_RepairNotice(t *testing.T) {
	database, err := db.OpenMemory()
	require.NoError(t, err)
	defer database.Close() //nolint:errcheck

	require.NoError(t, database.IngestSession(parser.SessionFile{Path: "/tmp/s.jsonl", SessionID: "s"}, []parser.ParsedMessage{
		{SessionID: "s", UUID: "u1", Timestamp: time.Now(), Role: "assistant", Model: "claude-opus-5"},
	}))
	app := NewApp(database)
	view := func() string {
		msg, ok := app.loadData().(DataLoadedMsg)
		require.True(t, ok)
		require.NoError(t, msg.Err)
		m, _ := NewDashboard().Update(msg)
		return m.View()
	}
	assert.NotContains(t, view(), "claude-stats recalc")

	// A row from before migration 3.
	_, err = database.Conn().Exec("UPDATE messages SET api_message_id = NULL")
	require.NoError(t, err)
	assert.Contains(t, view(), "Totals are too high")

	_, err = database.RecalculateCosts()
	require.NoError(t, err)
	assert.NotContains(t, view(), "Totals are too high")
}
