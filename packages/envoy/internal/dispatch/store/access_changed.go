package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// AccessChangedChannel is the Postgres channel each write that can move what someone sees
// notifies inside its own transaction, so every Dispatch process hears it once the write commits
// and none hears a write that did not: a project's owner, visibility or access list, a group, or
// a person's member kind (the access package's writes, access.SetMemberKind among them, the
// projects table's trigger record_project_made_private for a switch to private by SQL alone, and
// the people table's row triggers that run announce_member_kind_changed, migration 20261203201347).
// It carries no payload: a listener reads what it needs afresh. cmd/dispatch hears it, beside
// events.SessionAccessChannel, on the process's shared listener: the document service reads each
// open socket's room again under its person's viewer and closes one its person no longer reads
// (docs.Service.AccessChanged), every live socket resolves its caller's viewer again and ends each
// subscription of one whose caller came to see otherwise (api.Background.AccessChanged), and the
// API forgets every session's reach memory (api.Background.ForgetSessionReach).
const AccessChangedChannel = "dispatch_access_changed"

// AnnounceAccessChange notifies AccessChangedChannel in tx, which Postgres delivers if tx commits.
func AnnounceAccessChange(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `select pg_notify($1, '')`, AccessChangedChannel); err != nil {
		return fmt.Errorf("announce the access change: %w", err)
	}
	return nil
}
