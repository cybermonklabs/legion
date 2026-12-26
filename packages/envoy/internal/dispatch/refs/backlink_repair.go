package refs

import (
	"context"
	"fmt"
)

// MarkEveryIssue writes, through q, one raw mark naming every issue for counting again, with
// reason as its op: every key of issues, and every issue_key a definition holds a stored count of,
// so a key a bulk load removed from issues is marked too and its count pass deletes its counts
// (issue_backlink_mark_every_issue, migration 20261226000000). It notifies the mark loops at q's
// commit. `envoy-dispatch mark-backlink-counts` calls it after a bulk load with the triggers off,
// and packages/envoy/scripts/corpus-copy.sh calls the function itself after its load.
func MarkEveryIssue(ctx context.Context, q Execer, reason string) error {
	if _, err := q.Exec(ctx, `select public.issue_backlink_mark_every_issue($1)`, reason); err != nil {
		return fmt.Errorf("mark every issue's backlink count for counting again: %w", err)
	}
	return nil
}
