// Package meaningwork tells tools and tests whether a server still has work on meaning_vectors.
package meaningwork

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// Rows is what Settled reads through: a connection, a pool or a transaction.
type Rows interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Conditions are store's SQL conditions of a project p that waits for its partition, of one whose partition must go, and
// of a partition that waits for its graph. A caller hands them over, since a test of store cannot import what imports
// store.
type Conditions struct {
	PartitionOwed, PartitionMustGo, AwaitsGraph string
}

// Settled reports whether no project waits for its partition or keeps one that must go, and the fill is paused, or is
// done with every graph built.
func Settled(ctx context.Context, rows Rows, is Conditions) (bool, error) {
	var settled bool
	if err := rows.QueryRow(ctx, `select not exists (select 1 from public.projects p where `+is.PartitionOwed+`)
		and not exists (select 1 from public.projects p where `+is.PartitionMustGo+`)
		and (f.paused or (f.done and not `+is.AwaitsGraph+`))
		from public.meaning_vectors_fill f where f.singleton`).Scan(&settled); err != nil {
		return false, fmt.Errorf("read meaning vector work: %w", err)
	}
	return settled, nil
}
