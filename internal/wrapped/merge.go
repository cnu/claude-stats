// Package wrapped computes and renders a yearly usage summary from one or more
// databases.
package wrapped

import (
	"sort"

	"github.com/cnu/claude-stats/internal/db"
	"github.com/cnu/claude-stats/internal/pricing"
)

// Source is the messages of one machine.
type Source struct {
	Name     string
	Messages []db.UsageMessage
}

// merge combines the messages of all sources. A message can be in several
// sources, because a session can move between machines, so each UUID is kept
// once and the usage of each API message is counted once.
func merge(sources []Source) []db.UsageMessage {
	if len(sources) == 1 {
		return sources[0].Messages
	}

	var out []db.UsageMessage
	index := make(map[string]int)
	for _, src := range sources {
		for _, m := range src.Messages {
			i, ok := index[m.UUID]
			if !ok {
				index[m.UUID] = len(out)
				out = append(out, m)
				continue
			}
			kept := &out[i]
			// Each source chose which row of an API message has the usage.
			if tokens(m) > tokens(*kept) {
				copyUsage(kept, m)
			}
			// Rows repaired by recalc have no ID, but another source can have it.
			if kept.APIMessageID == "" {
				kept.APIMessageID = m.APIMessageID
			}
			// A resumed session copies messages, and each source gives them to the
			// session it read first. Choose one that does not depend on the order.
			if m.SessionID < kept.SessionID {
				kept.SessionID, kept.ProjectDir = m.SessionID, m.ProjectDir
			}
			if kept.SessionID == m.SessionID && m.ProjectDir != "" &&
				(kept.ProjectDir == "" || m.ProjectDir < kept.ProjectDir) {
				kept.ProjectDir = m.ProjectDir
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Timestamp != out[j].Timestamp {
			return out[i].Timestamp < out[j].Timestamp
		}
		return out[i].UUID < out[j].UUID
	})

	// Keep the most complete usage of each API message, on its first row.
	first := make(map[string]int)
	for i := range out {
		m := &out[i]
		if m.APIMessageID == "" || m.Role != "assistant" {
			continue
		}
		f, ok := first[m.APIMessageID]
		if !ok {
			first[m.APIMessageID] = i
			continue
		}
		if tokens(*m) > tokens(out[f]) {
			copyUsage(&out[f], *m)
		}
		copyUsage(m, db.UsageMessage{})
	}

	// The sources can have costs from different price lists.
	for i := range out {
		m := &out[i]
		if m.Role == "assistant" && !m.CostRecorded {
			m.Cost = pricing.CalculateCost(m.Model, int(m.Input), int(m.Output), int(m.CacheCreate), int(m.CacheRead))
		}
	}
	return out
}

func tokens(m db.UsageMessage) int64 {
	return m.Input + m.Output + m.CacheCreate + m.CacheRead
}

func copyUsage(dst *db.UsageMessage, src db.UsageMessage) {
	dst.Input, dst.Output = src.Input, src.Output
	dst.CacheCreate, dst.CacheRead = src.CacheCreate, src.CacheRead
	dst.Cost, dst.CostRecorded = src.Cost, src.CostRecorded
}
