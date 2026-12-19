package upkeep_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// These controls are the reads the fix replaced.
const (
	ageFillBatchControl = `select kind, id from embeddings where kind in ` + refs.WindowKinds + `
		and (kind, id) > ($1, $2) order by kind, id limit $3`
	reconcilePendingControl = `select kind, id from embeddings where (kind, id) > ($1, $2)
		and (kind = 'issue' or kind in ` + refs.WindowKinds + `)
		and embedded_hash is distinct from content_hash and not dead order by kind, id limit $3`
)

// TestTheAgeFillsReadStartsAtItsCursor holds the age fill's batch read (AgeFillBatch) to a scan
// of embeddings_pkey whose index condition is the cursor's row comparison alone. Postgres does
// not start a scan at a row comparison that it holds beside `kind = ANY (...)`: the scan starts at
// the first kind of the list, so each batch would read every key before its cursor. On a few rows
// of embeddings with the statistics of production's table stated (activationReadStatistics), the
// generic plan a cached statement settles on, sequential scans left on, reads embeddings so.
func TestTheAgeFillsReadStartsAtItsCursor(t *testing.T) {
	t.Parallel()
	plan := activationReadPlan(t, "age_fill_batch", upkeep.AgeFillBatch,
		[]string{"text", "text", "bigint"}, []string{"'document_block'", "'8'", "500"})
	requireCursorScan(t, "the age fill's batch read", plan, "embeddings_pkey", "ROW(kind, id) > ROW(")

	control := activationReadPlan(t, "age_fill_batch_control", ageFillBatchControl,
		[]string{"text", "text", "bigint"}, []string{"'document_block'", "'8'", "500"})
	explaintest.RequireControlFails(t, "the age fill's batch read", "the control",
		"a read whose index condition also tests kind from one that starts at its cursor", control,
		func(tb testing.TB) {
			requireCursorScan(tb, "the age fill's control", control, "embeddings_pkey", "ROW(kind, id) > ROW(")
		})
}

// TestTheReconcilesPendingReadUsesEmbeddingsPending holds the reconcile's read of the old shape's
// pending rows (ReconcilePending) to a scan of embeddings_pending in that index's key order, whose
// index condition is the cursor's row comparison alone. Postgres cannot estimate `embedded_hash
// is distinct from content_hash` and expects nearly every row to match, so a read of the pending
// rows in (kind, id) order is planned as a walk of embeddings_pkey with a heap fetch for every row,
// which reads to the table's end where few rows are pending. On the fixture and statistics of
// TestTheAgeFillsReadStartsAtItsCursor, the generic plan reads embeddings through
// embeddings_pending alone, with no sort.
func TestTheReconcilesPendingReadUsesEmbeddingsPending(t *testing.T) {
	t.Parallel()
	plan := activationReadPlan(t, "reconcile_pending", upkeep.ReconcilePending,
		[]string{"timestamptz", "text", "text", "bigint"},
		[]string{"'2026-12-10 00:00:00+00'", "'issue'", "'UP-1'", "500"})
	requireCursorScan(t, "the reconcile's pending read", plan, "embeddings_pending", "ROW(next_attempt_at, kind, id) > ROW(")

	control := activationReadPlan(t, "reconcile_pending_control", reconcilePendingControl,
		[]string{"text", "text", "bigint"}, []string{"'issue'", "'UP-1'", "500"})
	explaintest.RequireControlFails(t, "the reconcile's pending read", "the control",
		"the old primary-key walk from the pending-index scan", control,
		func(tb testing.TB) {
			requireCursorScan(tb, "the reconcile's pending control", control, "embeddings_pending", "ROW(next_attempt_at, kind, id) > ROW(")
		})
}

// activationReadPlan is the generic plan of statement, a batch read of the activation, prepared
// under name with the parameter types parameters and explained with literals, on 40 rows of
// embeddings (eight of each kind the activation reads, half of them pending) with
// activationReadStatistics stated.
func activationReadPlan(t *testing.T, name, statement string, parameters, literals []string) json.RawMessage {
	t.Helper()
	database := storetest.Open(t)
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash)
		select k.kind, k.kind || '-' || n, 'Text ' || n, md5(k.kind || n), case when n % 2 = 0 then md5(k.kind || n) end
		  from unnest(array['ask_part', 'comment_block', 'document_block', 'issue', 'message_block']) k(kind),
		       generate_series(1, 8) n`); err != nil {
		t.Fatalf("seed embeddings: %v", err)
	}
	for _, statistic := range activationReadStatistics {
		if _, err := database.Pool.Exec(ctx, statistic); err != nil {
			t.Fatalf("state the statistics of embeddings (%s): %v", strings.TrimSpace(statistic), err)
		}
	}
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the plan: %v", err)
	}
	defer connection.Release()
	return explaintest.GenericPlan(t, ctx, connection, name, statement, parameters, literals)
}

// requireCursorScan holds every scan of embeddings in plan to a scan of index whose index
// condition is the cursor's row comparison alone, row being its text up to the cursor's values,
// and holds plan to no sort: such a scan starts at the cursor and reads the index in the
// statement's own order, so the limit ends it.
func requireCursorScan(t testing.TB, subject string, plan json.RawMessage, index, row string) {
	t.Helper()
	explaintest.LogPlan(t, subject, plan)
	var scans int
	for _, node := range explaintest.Nodes(t, plan) {
		if strings.Contains(node.Type, "Sort") {
			t.Errorf("%s sorts (%s), so its scan does not read %s in the statement's order:\n%s",
				subject, node, index, explaintest.Outline(t, plan))
		}
		if node.Relation != "embeddings" {
			continue
		}
		scans++
		if node.Index != index || !strings.HasPrefix(node.IndexCond, "("+row) ||
			strings.Contains(node.IndexCond, " AND ") || strings.Contains(node.IndexCond, "ANY") {
			t.Errorf("%s reads embeddings by %s on %q, not by %s on the cursor's row comparison alone:\n%s",
				subject, node, node.IndexCond, index, explaintest.Outline(t, plan))
		}
	}
	if scans == 0 {
		t.Fatalf("%s scans no embeddings:\n%s", subject, explaintest.Outline(t, plan))
	}
}

// activationReadStatistics states the statistics the plans of the activation's batch reads rest
// on, those ANALYZE leaves on embeddings at production's size: 4,380,881 rows, none dead, 1,000
// of them pending (embeddings_pending), 0.56 % of them issues and the rest windows, most of them
// document and comment blocks. The planner reads a relation's rows as its reltuples over its
// relpages times the pages it holds on disk (table_block_relation_estimate_size), so each
// relation's relpages is stated as the pages the test's few rows take, and its reltuples as
// production's. No statistics of embedded_hash or content_hash are stated, which leaves the
// planner's estimate of `embedded_hash is distinct from content_hash` at nearly every row, the
// estimate it makes with them.
var activationReadStatistics = []string{`
	select pg_restore_relation_stats('schemaname', 'public', 'relname', 'embeddings',
	       'relpages', greatest(pg_relation_size('public.embeddings') / current_setting('block_size')::bigint, 1)::integer,
	       'reltuples', 4380881::real, 'relallvisible', 0::integer)`, `
	select pg_restore_relation_stats('schemaname', 'public', 'relname', 'embeddings_pending',
	       'relpages', greatest(pg_relation_size('public.embeddings_pending') / current_setting('block_size')::bigint, 2)::integer,
	       'reltuples', 1000::real, 'relallvisible', 0::integer)`, `
	select pg_restore_attribute_stats('schemaname', 'public', 'relname', 'embeddings', 'attname', 'kind', 'inherited', false,
	       'null_frac', 0::real, 'avg_width', 14::integer, 'n_distinct', 5::real,
	       'most_common_vals', '{document_block,comment_block,message_block,ask_part,issue}'::text,
	       'most_common_freqs', '{0.6189,0.3301,0.033,0.0124,0.0056}'::real[])`, `
	select pg_restore_attribute_stats('schemaname', 'public', 'relname', 'embeddings', 'attname', 'dead', 'inherited', false,
	       'null_frac', 0::real, 'avg_width', 1::integer, 'n_distinct', 1::real,
	       'most_common_vals', '{f}'::text, 'most_common_freqs', '{1}'::real[])`,
}
