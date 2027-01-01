package store

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// GraphSourceLockInputs names the graph and reference rows whose sources a write must lock.
// Parallel slices within each input group have the same length. A reference with empty target
// kind and ID names only its own source, including when a replacement clears every target.
type GraphSourceLockInputs struct {
	NodeKinds, NodeIDs []string
	NodeProjects       []*string

	TupleFromKinds, TupleFromIDs, TupleKinds, TupleToKinds, TupleToIDs []string
	RefFromKinds, RefFromIDs, RefToKinds, RefToIDs                     []string

	DocumentIDs                    []uuid.UUID
	DocumentToKinds, DocumentToIDs []string
	AskIDs                         []uuid.UUID
	AskToKinds, AskToIDs           []string
	CommentIDs                     []uuid.UUID
	CommentToKinds, CommentToIDs   []string
	MessageIDs                     []uuid.UUID
	MessageToKinds, MessageToIDs   []string
}

// Append adds another planned population before any locks are acquired.
func (inputs *GraphSourceLockInputs) Append(other GraphSourceLockInputs) {
	inputs.NodeKinds = appendLockValues(inputs.NodeKinds, other.NodeKinds)
	inputs.NodeIDs = appendLockValues(inputs.NodeIDs, other.NodeIDs)
	inputs.NodeProjects = appendLockValues(inputs.NodeProjects, other.NodeProjects)
	inputs.TupleFromKinds = appendLockValues(inputs.TupleFromKinds, other.TupleFromKinds)
	inputs.TupleFromIDs = appendLockValues(inputs.TupleFromIDs, other.TupleFromIDs)
	inputs.TupleKinds = appendLockValues(inputs.TupleKinds, other.TupleKinds)
	inputs.TupleToKinds = appendLockValues(inputs.TupleToKinds, other.TupleToKinds)
	inputs.TupleToIDs = appendLockValues(inputs.TupleToIDs, other.TupleToIDs)
	inputs.RefFromKinds = appendLockValues(inputs.RefFromKinds, other.RefFromKinds)
	inputs.RefFromIDs = appendLockValues(inputs.RefFromIDs, other.RefFromIDs)
	inputs.RefToKinds = appendLockValues(inputs.RefToKinds, other.RefToKinds)
	inputs.RefToIDs = appendLockValues(inputs.RefToIDs, other.RefToIDs)
	inputs.DocumentIDs = appendLockValues(inputs.DocumentIDs, other.DocumentIDs)
	inputs.DocumentToKinds = appendLockValues(inputs.DocumentToKinds, other.DocumentToKinds)
	inputs.DocumentToIDs = appendLockValues(inputs.DocumentToIDs, other.DocumentToIDs)
	inputs.AskIDs = appendLockValues(inputs.AskIDs, other.AskIDs)
	inputs.AskToKinds = appendLockValues(inputs.AskToKinds, other.AskToKinds)
	inputs.AskToIDs = appendLockValues(inputs.AskToIDs, other.AskToIDs)
	inputs.CommentIDs = appendLockValues(inputs.CommentIDs, other.CommentIDs)
	inputs.CommentToKinds = appendLockValues(inputs.CommentToKinds, other.CommentToKinds)
	inputs.CommentToIDs = appendLockValues(inputs.CommentToIDs, other.CommentToIDs)
	inputs.MessageIDs = appendLockValues(inputs.MessageIDs, other.MessageIDs)
	inputs.MessageToKinds = appendLockValues(inputs.MessageToKinds, other.MessageToKinds)
	inputs.MessageToIDs = appendLockValues(inputs.MessageToIDs, other.MessageToIDs)
}

func appendLockValues[T any](held, added []T) []T {
	if len(held) == 0 {
		return added[:len(added):len(added)]
	}
	return append(held, added...)
}

func (inputs GraphSourceLockInputs) empty() bool {
	return len(inputs.NodeKinds)+len(inputs.TupleFromKinds)+len(inputs.RefFromKinds)+len(inputs.DocumentIDs)+
		len(inputs.AskIDs)+len(inputs.CommentIDs)+len(inputs.MessageIDs) == 0
}

func (inputs GraphSourceLockInputs) args() []any {
	return []any{
		inputs.NodeKinds, inputs.NodeIDs, inputs.NodeProjects,
		inputs.TupleFromKinds, inputs.TupleFromIDs, inputs.TupleKinds, inputs.TupleToKinds, inputs.TupleToIDs,
		inputs.RefFromKinds, inputs.RefFromIDs, inputs.RefToKinds, inputs.RefToIDs,
		inputs.DocumentIDs, inputs.DocumentToKinds, inputs.DocumentToIDs,
		inputs.AskIDs, inputs.AskToKinds, inputs.AskToIDs,
		inputs.CommentIDs, inputs.CommentToKinds, inputs.CommentToIDs,
		inputs.MessageIDs, inputs.MessageToKinds, inputs.MessageToIDs,
	}
}

const graphSourceLockStatement = `select public.dispatch_lock_graph_inputs(
	$1::text[], $2::text[], $3::text[],
	$4::text[], $5::text[], $6::text[], $7::text[], $8::text[],
	$9::text[], $10::text[], $11::text[], $12::text[],
	$13::uuid[], $14::text[], $15::text[],
	$16::uuid[], $17::text[], $18::text[],
	$19::uuid[], $20::text[], $21::text[],
	$22::uuid[], $23::text[], $24::text[]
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
		return fmt.Errorf("lock graph and reference sources: %w", err)
	}
	return nil
}

// QueueGraphSourceLocks queues the fixed locks before the batch's later graph/reference writes.
func QueueGraphSourceLocks(b *WriteBatch, inputs GraphSourceLockInputs) {
	if inputs.empty() || b.graphSourceLocksOmitted {
		return
	}
	b.QueueLockWait("lock graph and reference sources", graphSourceLockStatement, inputs.args()...)
}

const graphSourceLockIdentity = `public.dispatch_lock_graph_inputs(
  text[], text[], text[], text[], text[], text[], text[], text[],
  text[], text[], text[], text[],
  uuid[], text[], text[], uuid[], text[], text[],
  uuid[], text[], text[], uuid[], text[], text[]
)`
