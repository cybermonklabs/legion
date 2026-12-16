package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// AccessChangedChannel is the Postgres channel each write that can move what someone sees
// notifies inside its own transaction, so every Dispatch process hears it once the write commits
// and none hears a write that did not: a project's owner, visibility or access list, or a group
// (the access package's writes); a later slice adds a person's member kind. It carries no payload:
// a listener reads what it needs afresh. Each process hears it on its shared listener
// (cmd/dispatch), as it hears events.SessionAccessChannel: the document service then reads each
// open socket's room again under its person's viewer and closes the socket of a person who no
// longer reads it (docs.Service.AccessChanged), and each open live socket resolves what its
// caller sees again, ending every subscription once that moved (api.Background.AccessChanged).
const AccessChangedChannel = "dispatch_access_changed"

// AnnounceAccessChange notifies AccessChangedChannel in tx, which Postgres delivers if tx commits.
func AnnounceAccessChange(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `select pg_notify($1, '')`, AccessChangedChannel); err != nil {
		return fmt.Errorf("announce the access change: %w", err)
	}
	return nil
}
