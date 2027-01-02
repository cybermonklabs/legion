package store

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// GraphSourceLockInputs names the graph rows and the references of messages whose sources a write must lock.
// Parallel slices within each input group have the same length. A reference with an empty target kind and ID names only its
// own message.
type GraphSourceLockInputs struct {
	NodeKinds, NodeIDs []string
	NodeProjects       []*string

	TupleFromKinds, TupleFromIDs, TupleKinds, TupleToKinds, TupleToIDs []string

	MessageIDs                   []uuid.UUID
	MessageToKinds, MessageToIDs []string
}

func (inputs GraphSourceLockInputs) empty() bool {
	return len(inputs.NodeKinds)+len(inputs.TupleFromKinds)+len(inputs.MessageIDs) == 0
}

func (inputs GraphSourceLockInputs) args() []any {
	return []any{
		inputs.NodeKinds, inputs.NodeIDs, inputs.NodeProjects,
		inputs.TupleFromKinds, inputs.TupleFromIDs, inputs.TupleKinds, inputs.TupleToKinds, inputs.TupleToIDs,
		inputs.MessageIDs, inputs.MessageToKinds, inputs.MessageToIDs,
	}
}

const graphSourceLockStatement = `select public.dispatch_lock_graph_inputs(
	$1::text[], $2::text[], $3::text[],
	$4::text[], $5::text[], $6::text[], $7::text[], $8::text[],
	$9::uuid[], $10::text[], $11::text[]
)`

type graphSourceLocksOmittedKey struct{}

// OmitMissingGraphSourceLocks is for a run that can meet a database from before the source-lock function's migration:
// where that function is missing, the writes under the ctx it returns take no source locks. The triggers that need the
// locks come in the same release. A server serves only after its migrations, so its writes keep the error.
func OmitMissingGraphSourceLocks(ctx context.Context, database *Store) (context.Context, error) {
	var installed bool
	if err := database.Pool.QueryRow(ctx, `select to_regprocedure($1) is not null`, graphSourceLockIdentity).Scan(&installed); err != nil {
		return nil, fmt.Errorf("read whether the database has the graph source-lock function: %w", err)
	}
	if installed {
		return ctx, nil
	}
	return context.WithValue(ctx, graphSourceLocksOmittedKey{}, true), nil
}

// GraphSourceLocksOmitted says whether OmitMissingGraphSourceLocks left the source locks out of ctx's writes.
func GraphSourceLocksOmitted(ctx context.Context) bool {
	omitted, _ := ctx.Value(graphSourceLocksOmittedKey{}).(bool)
	return omitted
}

// LockGraphSources acquires the fixed source locks. The transaction must include the later write.
func LockGraphSources(ctx context.Context, tx pgx.Tx, inputs GraphSourceLockInputs) error {
	if inputs.empty() || GraphSourceLocksOmitted(ctx) {
		return nil
	}
	if err := ExecLockWait(ctx, tx, graphSourceLockStatement, inputs.args()...); err != nil {
		return fmt.Errorf("lock graph sources: %w", err)
	}
	return nil
}

// QueueGraphSourceLocks queues the fixed locks before the batch's later graph writes.
func QueueGraphSourceLocks(b *WriteBatch, inputs GraphSourceLockInputs) {
	if inputs.empty() || b.graphSourceLocksOmitted {
		return
	}
	b.QueueLockWait("lock graph sources", graphSourceLockStatement, inputs.args()...)
}

const graphSourceLockIdentity = `public.dispatch_lock_graph_inputs(
  text[], text[], text[], text[], text[], text[], text[], text[],
  uuid[], text[], text[]
)`
