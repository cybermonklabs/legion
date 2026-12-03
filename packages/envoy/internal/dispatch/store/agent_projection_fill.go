package store

import (
	"context"
	"fmt"
	"log/slog"
)

// AgentActivityFillBatch is how many sessions one batch of the agents projection's fill counts
// (agent_activity_fill_batch, migration 20261203100856).
const AgentActivityFillBatch = 1000

// FillAgentProjection fills the agents lists' kept tables for what was stored before their
// triggers went live, and answers how many sessions it counted into agent_activity: agent_roster
// from the roster row stored before 20261203101214 (agent_roster_fill), and agent_activity for
// every session that wrote an event or an ask before 20261203101021, 20261203101053 and
// 20261203101132 (agent_activity_fill_batch). The boot runs it after the migrations and before the
// server serves (cmd/dispatch/main.go): both versions of the agents list read agent_activity
// alone, and /api/v2's page reads agent_roster alone, so a process serving with them unfilled
// would answer every earlier session with no open ask and no activity, and refuse every page
// until the roster is stored again.
//
// A fill already finished costs a read of the roster row and of an empty cursor table: the last
// batch deleted the row 20261203100856 creates. Otherwise it loops, each batch one statement and
// so one short transaction that counts the next AgentActivityFillBatch sessions by keyset and
// commits, so a session's row is held for one batch and an event or ask write that meets it at its
// commit waits for that batch alone. Each batch counts as the triggers count, under the session's
// row lock, so a row a trigger wrote while the fill runs is never replaced by an older count, and
// two processes filling at once take different batches (the cursor row is read `for update`).
func (s *Store) FillAgentProjection(ctx context.Context) (int64, error) {
	var copied int64
	if err := s.Pool.QueryRow(ctx, `select agent_roster_fill()`).Scan(&copied); err != nil {
		return 0, fmt.Errorf("fill agent_roster from the stored roster: %w", err)
	}
	if copied > 0 {
		slog.Info("dispatch: agent_roster filled from the stored roster", "sessions", copied)
	}
	var counted, batches int64
	for {
		var taken int64
		if err := s.Pool.QueryRow(ctx, `select agent_activity_fill_batch($1)`, AgentActivityFillBatch).Scan(&taken); err != nil {
			return counted, fmt.Errorf("fill a batch of agent_activity: %w", err)
		}
		if taken == 0 {
			if batches > 0 {
				slog.Info("dispatch: agent_activity fill finished", "sessions", counted, "batches", batches)
			}
			return counted, nil
		}
		counted += taken
		batches++
		slog.Info("dispatch: agent_activity fill committed a batch", "sessions", taken, "counted", counted, "batches", batches)
	}
}
