package db

import (
	"testing"
	"time"

	"github.com/cnu/claude-stats/internal/parser"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var usageTS = time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)

// asst returns an assistant line of claude-opus-5 ($5 / $25 per million tokens).
func asst(session, uuid, apiID string, sec, input, output int, tools ...string) parser.ParsedMessage {
	m := parser.ParsedMessage{SessionID: session, UUID: uuid, MessageID: apiID, Role: "assistant", Model: "claude-opus-5",
		Timestamp: usageTS.Add(time.Duration(sec) * time.Second),
		Usage:     parser.UsageStats{InputTokens: input, OutputTokens: output}}
	for _, name := range tools {
		m.ToolUses = append(m.ToolUses, parser.ToolUse{Name: name, InputPreview: "{}"})
	}
	return m
}

func ingestMain(t *testing.T, db *DB, session string, msgs ...parser.ParsedMessage) {
	t.Helper()
	require.NoError(t, db.IngestSession(parser.SessionFile{Path: "/tmp/" + session + ".jsonl", SessionID: session}, msgs))
}

func queryNums(t *testing.T, db *DB, query string, n int) []float64 {
	t.Helper()
	out := make([]float64, n)
	ptrs := make([]any, n)
	for i := range out {
		ptrs[i] = &out[i]
	}
	require.NoError(t, db.conn.QueryRow(query).Scan(ptrs...))
	return out
}

func usageDB(t *testing.T) *DB {
	t.Helper()
	db, err := OpenMemory()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestIngest_CountsSplitMessageOnce(t *testing.T) {
	db := usageDB(t)
	msgs := []parser.ParsedMessage{
		asst("s", "u1", "api1", 0, 1_000_000, 100), // partial output count
		asst("s", "u2", "api1", 1, 1_000_000, 1_000_000, "Bash"),
		asst("s", "u3", "api2", 2, 1_000_000, 0), // same input, different message
	}
	for range 2 { // re-ingest must give the same totals
		ingestMain(t, db, "s", msgs...)
		got := queryNums(t, db, `SELECT total_input_tokens, total_output_tokens, total_cost_usd, message_count FROM sessions`, 4)
		assert.Equal(t, []float64{2_000_000, 1_000_000, 35, 3}, got)
		assert.Equal(t, []float64{1}, queryNums(t, db, "SELECT COUNT(*) FROM tool_uses", 1))
	}
}

func TestIngest_RecordedCostCountedOnce(t *testing.T) {
	db := usageDB(t)
	cost := 9.99
	a, b := asst("s", "u1", "api1", 0, 10, 10), asst("s", "u2", "api1", 1, 10, 10)
	a.CostUSD, b.CostUSD = &cost, &cost
	ingestMain(t, db, "s", a, b)
	assert.InDelta(t, 9.99, queryNums(t, db, "SELECT total_cost_usd FROM sessions", 1)[0], 1e-9)

	res, err := db.RecalculateCosts()
	require.NoError(t, err)
	assert.InDelta(t, 9.99, res.NewTotal, 1e-9)
}

func TestIngest_ParentChangeKeepsSubagent(t *testing.T) {
	db := usageDB(t)
	sub := parser.SessionFile{Path: "/tmp/s/subagents/a.jsonl", SessionID: "s", IsSubagent: true}
	subMsgs := []parser.ParsedMessage{asst("s", "sub1", "api-sub", 1, 1_000_000, 0, "Read")}

	ingestMain(t, db, "s", asst("s", "u1", "api1", 0, 1_000_000, 0))
	require.NoError(t, db.IngestSubagent(sub, subMsgs))
	require.NoError(t, db.IngestSubagent(sub, subMsgs)) // must not repeat tool uses
	ingestMain(t, db, "s", asst("s", "u1", "api1", 0, 1_000_000, 0), asst("s", "u2", "api2", 2, 1_000_000, 0))

	got := queryNums(t, db, "SELECT message_count, total_cost_usd, total_duration_ms FROM sessions", 3)
	assert.Equal(t, []float64{3, 15, 2000}, got)
	assert.Equal(t, []float64{1}, queryNums(t, db, "SELECT COUNT(*) FROM tool_uses", 1))
}

func TestIngest_ResumedSessionCopiesHistory(t *testing.T) {
	db := usageDB(t)
	first := asst("a", "u1", "api1", 0, 1_000_000, 0, "Bash")
	ingestMain(t, db, "a", first)

	// Session b repeats a's line, and holds a further line of the same API message.
	copied := first
	copied.SessionID = "b"
	resumed := []parser.ParsedMessage{copied, asst("b", "u2", "api1", 1, 1_000_000, 0), asst("b", "u3", "api2", 2, 1_000_000, 0)}
	ingestMain(t, db, "b", resumed...)
	ingestMain(t, db, "a", first)
	ingestMain(t, db, "b", resumed...)

	assert.Equal(t, []float64{5}, queryNums(t, db, "SELECT total_cost_usd FROM sessions WHERE session_id = 'a'", 1))
	assert.Equal(t, []float64{5}, queryNums(t, db, "SELECT total_cost_usd FROM sessions WHERE session_id = 'b'", 1))
	assert.Equal(t, []float64{1}, queryNums(t, db, "SELECT COUNT(*) FROM tool_uses", 1))
}

func TestRecalculateCosts_RepairsLegacyRows(t *testing.T) {
	db := usageDB(t)
	ingestMain(t, db, "s",
		asst("s", "u1", "", 0, 1_000_000, 100, "Bash"),
		asst("s", "u2", "", 1, 1_000_000, 1_000_000),
		asst("s", "u3", "", 2, 2_000_000, 0),
		asst("s", "u4", "", 3, 0, 1_000_000), // no input counts: cannot be matched, must stay
		asst("s", "u5", "", 4, 0, 1_000_000),
	)
	// Rows from before migration 3 have a NULL ID, and some repeated tool uses.
	_, err := db.conn.Exec(`UPDATE messages SET api_message_id = NULL;
		INSERT INTO tool_uses (message_uuid, session_id, tool_name, tool_input_preview, timestamp)
			SELECT message_uuid, session_id, tool_name, tool_input_preview, timestamp FROM tool_uses`)
	require.NoError(t, err)

	needs, err := db.NeedsUsageRepair()
	require.NoError(t, err)
	assert.True(t, needs)

	res, err := db.RecalculateCosts()
	require.NoError(t, err)
	assert.Equal(t, 2, res.Repaired)
	assert.InDelta(t, 5+25+10+50, res.NewTotal, 1e-9)
	assert.InDelta(t, res.NewTotal, queryNums(t, db, "SELECT total_cost_usd FROM sessions", 1)[0], 1e-9)
	assert.Equal(t, []float64{1}, queryNums(t, db, "SELECT COUNT(*) FROM tool_uses", 1))

	needs, err = db.NeedsUsageRepair()
	require.NoError(t, err)
	assert.False(t, needs)

	again, err := db.RecalculateCosts()
	require.NoError(t, err)
	assert.Zero(t, again.Repaired)
	assert.InDelta(t, res.NewTotal, again.NewTotal, 1e-9)
}

func TestIngest_CopyOnlySessionKeepsDates(t *testing.T) {
	db := usageDB(t)
	line := asst("a", "u1", "api1", 0, 1_000_000, 0)
	ingestMain(t, db, "a", line)
	line.SessionID = "b"
	ingestMain(t, db, "b", line)

	got := queryNums(t, db, "SELECT message_count, total_cost_usd, first_message_at, last_message_at FROM sessions WHERE session_id = 'b'", 4)
	ts := float64(usageTS.UnixMilli())
	assert.Equal(t, []float64{0, 0, ts, ts}, got)
}
