package store

import (
	"context"
	"fmt"
	"log/slog"
)

// UserAgentUnreadFillBatch is how many (login, session_id) pairs one batch of the unread counter's
// fill counts (user_agent_unread_fill_batch, migration 20261203134314).
const UserAgentUnreadFillBatch = 1000

// FillUserAgentUnread fills user_agent_unread for the direct conversations stored before its
// triggers went live (migrations 20261203134315 through 20261203134318), and answers how many
// (login, session_id) pairs it counted. The boot runs it after the migrations and before the
// server listens (cmd/dispatch/main.go): GET /api/v1/me/agents/state and GET /api/v2/me/marks read
// user_agent_unread alone, so a process serving with it unfilled would answer zero unread replies
// for every earlier conversation.
//
// A fill already finished costs one read of an empty cursor table: the last batch deleted the row
// 20261203134314 inserts. Otherwise it loops, each batch one statement and so one short
// transaction that counts the next UserAgentUnreadFillBatch pairs by keyset and commits, so each
// pair's row lock is held for one batch alone and a concurrent message or mark write waits only
// for that batch. Each batch writes through user_agent_unread_refresh under the pair's row lock,
// so a row a trigger wrote while the fill runs is never replaced by an older count, and two
// processes filling at once take different batches (the cursor row is read `for update`).
func (s *Store) FillUserAgentUnread(ctx context.Context) (int64, error) {
	var counted, batches int64
	for {
		var taken int64
		if err := s.Pool.QueryRow(ctx, `select user_agent_unread_fill_batch($1)`, UserAgentUnreadFillBatch).Scan(&taken); err != nil {
			return counted, fmt.Errorf("fill a batch of user_agent_unread: %w", err)
		}
		if taken == 0 {
			if batches > 0 {
				slog.Info("dispatch: user_agent_unread fill finished", "pairs", counted, "batches", batches)
			}
			return counted, nil
		}
		counted += taken
		batches++
		slog.Info("dispatch: user_agent_unread fill committed a batch", "pairs", taken, "counted", counted, "batches", batches)
	}
}
