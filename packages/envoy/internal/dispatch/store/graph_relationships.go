package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// CopyWorkflowPlacementKeys gives a placed workflow node its newest issue's ownership and copies
// its live keys to the rows that RowSecurityClasses places below it in the same transaction.
func CopyWorkflowPlacementKeys(ctx context.Context, tx pgx.Tx, kind, id string) error {
	if _, err := tx.Exec(ctx, `
		update public.workflow_nodes node
		set project_key = placed.project_key, owner = null, parties = null
		from public.issues placed
		where node.kind = $1 and node.id = $2
			and placed.key = (
				select newest.to_id from public.workflow_tuples newest
				where newest.from_kind = node.kind and newest.from_id = node.id
					and newest.kind = 'part_of' and newest.to_kind = 'issue'
				order by newest.seq desc limit 1)
			and (node.project_key, node.owner, node.parties) is distinct from (placed.project_key, null::text, null::text[])
	`, kind, id); err != nil {
		return fmt.Errorf("place workflow node %s/%s: %w", kind, id, err)
	}
	return CopyKeys(ctx, tx, "workflow_nodes", map[string]any{"kind": kind, "id": id})
}
