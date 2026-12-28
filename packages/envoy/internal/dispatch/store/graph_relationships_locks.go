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

// LockGraphSources acquires the fixed source locks without changing the request's role or viewer.
// The transaction must include the later write, and rule must be declared by the request's route.
func LockGraphSources(ctx context.Context, tx pgx.Tx, rule OwnerRule, inputs GraphSourceLockInputs) error {
	if err := RequireOwnerRule(ctx, rule); err != nil {
		return err
	}
	if inputs.empty() || GraphSourceLocksOmitted(ctx) {
		return nil
	}
	if err := ExecLockWait(ctx, tx, graphSourceLockStatement, inputs.args()...); err != nil {
		return fmt.Errorf("lock graph and reference sources: %w", err)
	}
	return nil
}

// QueueGraphSourceLocks queues the fixed locks before the batch's later graph/reference writes.
// It checks the existing declared authority without switching role around any statement.
func QueueGraphSourceLocks(b *WriteBatch, rule OwnerRule, inputs GraphSourceLockInputs) {
	b.RequireOwnerRule(rule)
	if inputs.empty() || b.graphSourceLocksOmitted {
		return
	}
	b.QueueLockWait("lock graph and reference sources", graphSourceLockStatement, inputs.args()...)
}

const graphSourceLockSignature = `public.dispatch_lock_graph_inputs(
  node_kinds text[], node_ids text[], node_projects text[],
  tuple_from_kinds text[], tuple_from_ids text[], tuple_kinds text[],
  tuple_to_kinds text[], tuple_to_ids text[],
  ref_from_kinds text[], ref_from_ids text[], ref_to_kinds text[], ref_to_ids text[],
  document_ids uuid[], document_to_kinds text[], document_to_ids text[],
  ask_ids uuid[], ask_to_kinds text[], ask_to_ids text[],
  comment_ids uuid[], comment_to_kinds text[], comment_to_ids text[],
  message_ids uuid[], message_to_kinds text[], message_to_ids text[]
)`

const graphSourceLockIdentity = `public.dispatch_lock_graph_inputs(
  text[], text[], text[], text[], text[], text[], text[], text[],
  text[], text[], text[], text[],
  uuid[], text[], text[], uuid[], text[], text[],
  uuid[], text[], text[], uuid[], text[], text[]
)`

// RowSecurityGraphLocksSQL renders the fixed graph/reference source-lock function and its grants.
func RowSecurityGraphLocksSQL(classes RowSecurityList) (string, error) {
	body, err := RowSecurityLockBodySQL(classes, []RowSecurityLockInput{
		{
			Table: "graph_nodes",
			Rows: `select input.kind, input.id, nullif(input.project_key, '') as project_key
from unnest(node_kinds, node_ids, node_projects) as input(kind, id, project_key)`,
		},
		{
			Table: "graph_tuples",
			Rows: `select input.from_kind, input.from_id, input.kind, input.to_kind, input.to_id
from unnest(tuple_from_kinds, tuple_from_ids, tuple_kinds, tuple_to_kinds, tuple_to_ids)
  as input(from_kind, from_id, kind, to_kind, to_id)`,
		},
		{
			Table: "refs",
			Rows: `select input.from_kind, input.from_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ref_from_kinds, ref_from_ids, ref_to_kinds, ref_to_ids)
  as input(from_kind, from_id, to_kind, to_id)`,
		},
		{
			// The caller does not say the relation of a link, so the empty one here locks a person's node for each.
			Table: "block_refs",
			Rows: `select input.artifact_id, ''::text as kind, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(document_ids, document_to_kinds, document_to_ids)
  as input(artifact_id, to_kind, to_id)`,
		},
		{
			Table: "ask_block_refs",
			Rows: `select input.ask_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(ask_ids, ask_to_kinds, ask_to_ids) as input(ask_id, to_kind, to_id)`,
		},
		{
			Table: "comment_block_refs",
			Rows: `select input.comment_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(comment_ids, comment_to_kinds, comment_to_ids)
  as input(comment_id, to_kind, to_id)`,
		},
		{
			Table: "message_block_refs",
			Rows: `select input.message_id, nullif(input.to_kind, '') as to_kind,
  nullif(input.to_id, '') as to_id
from unnest(message_ids, message_to_kinds, message_to_ids)
  as input(message_id, to_kind, to_id)`,
		},
	})
	if err != nil {
		return "", err
	}
	return fmt.Sprintf(`create or replace function `+graphSourceLockSignature+` returns void
language plpgsql volatile security definer
set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan
as $graph_locks$
%s
$graph_locks$;
revoke all on function %s from public;
grant execute on function %s to dispatch_app;
do $reader_grant$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    revoke all on function %s from dispatch_reader;
  end if;
end
$reader_grant$;
`, body, graphSourceLockIdentity, graphSourceLockIdentity, graphSourceLockIdentity), nil
}
