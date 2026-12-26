package store

import (
	"context"
	"fmt"
	"log/slog"
)

// AgentActivityFillBatch is how many sessions one batch of the agents projection's fill counts
// (agent_activity_fill_batch, migration 20261223201201).
const AgentActivityFillBatch = 1000

// FillAgentProjection reconstructs the agents lists' kept roster and activity before serving.
// Its activity source includes already-kept session IDs: an interrupted trigger installation
// can remove a session's last event and ask without removing its projection row.
// Each batch recounts under the same session-row locks as the triggers, so a concurrent write
// cannot be replaced by an older count.
// The persisted keyset cursor makes interrupted fills resumable and completed fills no-ops.
func (s *Store) FillAgentProjection(ctx context.Context) (int64, error) {
	var copied int64
	if err := s.Pool.QueryRow(ctx, `select agent_roster_fill()`).Scan(&copied); err != nil {
		return 0, fmt.Errorf("fill agent_roster from the stored roster: %w", err)
	}
	if copied > 0 {
		slog.Info("dispatch: agent_roster filled from the stored roster", "sessions", copied)
	}
	return s.fillInBatches(ctx, `agent_activity_fill_batch`, AgentActivityFillBatch, "agent_activity", "sessions", "counted")
}
