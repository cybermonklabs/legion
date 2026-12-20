package refs

import (
	"context"
	"fmt"
)

// The repairs of the count kept in the background. The marks are ordinary triggers, so a write
// that fires no trigger leaves no mark: a restore (pg_restore and a dump's psql script load every
// table's rows before they make its triggers), a bulk load under session_replication_role =
// replica or with `alter table … disable trigger user`, and a migration that replaces or rewrites
// a counted relation rather than writing it row by row. Each such write ends by marking every
// issue (MarkEveryIssue), and each worker then counts every issue again: an issue the write
// changed is counted as it is now, and a key the write removed from issues loses its stored
// counts. A rewriting migration marks twice in its own transaction, once before its first change
// and once as its last statement (migration 20261220130000 says why), and the store's
// TestEveryMigrationThatRewritesACountedRelationMarksEveryIssue holds each such migration to both.
// Logical replication into the counted relations is not supported: its apply fires row triggers
// and no statement trigger.

// MarkEveryIssue writes, through q, one raw mark naming every issue for counting again, with
// reason as its op: every key of issues, and every issue_key a definition holds a stored count of,
// so a key a bulk load removed from issues is marked too and its count pass deletes its counts
// (issue_backlink_mark_every_issue, migration 20261220130000). It notifies the mark loops at q's
// commit. `envoy-dispatch mark-backlink-counts` calls it after a bulk load with the triggers off,
// and packages/envoy/scripts/restore-dispatch-dump.sh calls the function itself after its restore.
func MarkEveryIssue(ctx context.Context, q Execer, reason string) error {
	if _, err := q.Exec(ctx, `select public.issue_backlink_mark_every_issue($1)`, reason); err != nil {
		return fmt.Errorf("mark every issue's backlink count for counting again: %w", err)
	}
	return nil
}
