package store

import (
	"context"
	"fmt"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// graphStoreVersion is the migration that creates the node and tuple store. The next version is
// this test's own migration.
const (
	graphStoreVersion = 20261109013400
	graphIndexVersion = 20261109013401
	graphIndexFile    = "20261109013401_graph_tuples_kind.up.sql"
)

// The concurrent index statement and the marker that selects its execution mode.
const (
	graphIndexBody        = "create index concurrently if not exists graph_tuples_kind on graph_tuples (kind);\n"
	graphMarkedIndexSQL   = "-- pgmigrate:non-transactional\n" + graphIndexBody
	graphTuplesIndex      = "graph_tuples_kind"
	graphIndexMigrationID = "migrations/" + graphIndexFile
)

// appliedSession is what the session a marked migration was applied on held at the moment its
// statement returned, read on that session itself through the runner's own hook
// (Store.afterMigrationStatement): its backend, whether it holds the runner's migration
// key, its transaction status and txid_current_if_assigned(), null while it has no transaction
// id.
type appliedSession struct {
	pid      uint32
	holdsKey bool
	status   byte
	assigned *string
}

// readAppliedSessions sets store's hook to record, on every marked migration the runner applies,
// what the session that applied it holds, and answers where those records land. The status is
// read before the statement the read itself sends, since that statement leaves the session as
// it found it and says nothing on its own. Holding migrationLockKey is what proves the session
// read is the runner's applying session and not another connection of the pool: the runner
// takes the key on that session before it applies anything and holds it until it closes it.
func readAppliedSessions(store *Store) *[]appliedSession {
	sessions := &[]appliedSession{}
	store.afterMigrationStatement = func(ctx context.Context, m pgmigrate.Migration, conn *pgx.Conn) error {
		if !m.NonTransactional {
			return nil
		}
		session := appliedSession{status: conn.PgConn().TxStatus()}
		if err := conn.QueryRow(ctx, `
			select pg_backend_pid(), txid_current_if_assigned()::text,
			       exists (select 1 from pg_locks
			               where locktype = 'advisory' and pid = pg_backend_pid() and granted
			                 and objsubid = 1 and (classid::bigint << 32 | objid::bigint) = $1)`,
			migrationLockKey).Scan(&session.pid, &session.assigned, &session.holdsKey); err != nil {
			return fmt.Errorf("read the session the statement was applied on: %w", err)
		}
		*sessions = append(*sessions, session)
		return nil
	}
	return sessions
}

// requireNoTransactionAround fails the test unless every marked migration the runner has applied
// so far ran on its own session, the one holding the migration key, and left that session
// holding no transaction when its statement returned - no transaction id assigned, and the
// session idle - and unless there are exactly applications of them, one for each marked
// statement this test has had the runner apply. The sessions are judged before they are
// counted, so a runner that held a transaction open is named for that and not for what it then
// failed to record.
func requireNoTransactionAround(t *testing.T, what string, sessions []appliedSession, applications int) {
	t.Helper()
	for _, session := range sessions {
		switch {
		case !session.holdsKey:
			t.Fatalf("%s: the session the hook read (backend %d) does not hold the migration key %d, so it is not the session the runner applied the statement on",
				what, session.pid, migrationLockKey)
		case session.assigned != nil:
			t.Fatalf("%s: txid_current_if_assigned() on the session that applied the statement (backend %d) is %s: the runner held a transaction open around the statement",
				what, session.pid, *session.assigned)
		case session.status != 'I':
			t.Fatalf("%s: the session that applied the statement (backend %d) is in transaction status %q, want idle (I): the runner held a transaction open around the statement",
				what, session.pid, string(session.status))
		}
	}
	if len(sessions) != applications {
		t.Fatalf("%s: the runner's hook read %d applying session(s), want %d, one for each marked statement this test had the runner apply",
			what, len(sessions), applications)
	}
	session := sessions[applications-1]
	t.Logf("%s: the session that applied the statement (backend %d, holding migration key %d) is idle and txid_current_if_assigned() is null: the runner held no transaction open around it",
		what, session.pid, migrationLockKey)
}

// graphTuplesIndexState is the index's oid and whether Postgres has it as valid; the oid is 0
// when no index of that name exists.
func graphTuplesIndexState(t *testing.T, store *Store) (oid uint32, valid bool) {
	t.Helper()
	if err := store.Pool.QueryRow(context.Background(), `
		select coalesce(i.indexrelid, 0), coalesce(i.indisvalid, false)
		from (select to_regclass($1) as id) r
		left join pg_index i on i.indexrelid = r.id`, graphTuplesIndex).Scan(&oid, &valid); err != nil {
		t.Fatalf("read %s: %v", graphTuplesIndex, err)
	}
	return oid, valid
}

// The runner builds a graph index outside a transaction, records it, and can repeat it safely.
func TestRunnerBuildsAndRepeatsAConcurrentGraphIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, graphStoreVersion)
	if got := schemaVersion(t, store); got != graphStoreVersion {
		t.Fatalf("schema version is %d, want the graph store's own %d", got, graphStoreVersion)
	}

	// Both tables come from the graph store's own migration, and each is a plain table: relkind
	// r, neither a partitioned relation (p) nor a partition of one.
	for _, table := range []string{"graph_nodes", "graph_tuples"} {
		var relkind string
		var partition bool
		if err := store.Pool.QueryRow(ctx, `
			select coalesce(c.relkind::text, ''), coalesce(c.relispartition, false)
			from (select to_regclass($1) as id) r
			left join pg_class c on c.oid = r.id`, table).Scan(&relkind, &partition); err != nil {
			t.Fatalf("read pg_class of %s: %v", table, err)
		}
		switch {
		case relkind == "":
			t.Fatalf("%s does not exist at version %d", table, graphStoreVersion)
		case relkind != "r":
			t.Fatalf("%s has pg_class.relkind %q, not a plain table (r)", table, relkind)
		case partition:
			t.Fatalf("%s is a partition of another table", table)
		}
		t.Logf("%s exists at version %d with pg_class.relkind %q and relispartition %v: a plain table", table, graphStoreVersion, relkind, partition)
	}

	if _, err := store.Pool.Exec(ctx, `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select 'comment', 'comment-' || g, 'part_of', 'issue', 'CORE-' || g, now(),
			'{"kind":"user","id":"filler"}'::jsonb, g
		from generate_series(1, 10000) as g`); err != nil {
		t.Fatalf("fill graph_tuples: %v", err)
	}

	// The build itself, through the store's own runner (store.migrate), which applies a marked
	// migration on a connection of its own and outside any transaction
	// (applyNonTransactionalMigration). The index does not exist until the runner runs, so the
	// index read valid afterwards is the one the runner built. The runner closes that connection
	// before migrate returns, so the session that applied the statement is read through the
	// runner's own hook, the moment its statement returns.
	set := migrationsThrough(t, graphStoreVersion)
	set[graphIndexMigrationID] = &fstest.MapFile{Data: []byte(graphMarkedIndexSQL)}
	if before, _ := graphTuplesIndexState(t, store); before != 0 {
		t.Fatalf("%s exists before the runner applied the migration that builds it: oid %d", graphTuplesIndex, before)
	}
	applied := readAppliedSessions(store)
	if err := store.migrate(ctx, set); err != nil {
		t.Fatalf("apply the marked migration through the runner: %v", err)
	}
	requireNoTransactionAround(t, "the runner's build", *applied, 1)
	if got := schemaVersion(t, store); got != graphIndexVersion {
		t.Fatalf("the runner recorded version %d, want %d", got, graphIndexVersion)
	}
	built, valid := graphTuplesIndexState(t, store)
	switch {
	case built == 0:
		t.Fatalf("the runner recorded %s applied and no %s exists: the runner did not build the index",
			graphIndexFile, graphTuplesIndex)
	case !valid:
		t.Fatalf("%s after the runner applied %s is oid %d and invalid; a concurrent build that fails leaves an index nothing uses",
			graphTuplesIndex, graphIndexFile, built)
	}
	t.Logf("the runner applied %s and recorded version %d; %s is oid %d and valid", graphIndexFile, graphIndexVersion, graphTuplesIndex, built)

	// The same migration a second time, through the same runner. Its version row is taken off,
	// so the runner reads it as pending and runs the statement again: IF NOT EXISTS makes that
	// second run do nothing, and the index Postgres has is the one the first run built, still
	// valid.
	if tag, err := store.Pool.Exec(ctx, `delete from schema_migrations where version = $1`, graphIndexVersion); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("take version %d off schema_migrations: %v rows, %v", graphIndexVersion, tag.RowsAffected(), err)
	}
	if err := store.migrate(ctx, set); err != nil {
		t.Fatalf("apply the marked migration through the runner a second time: %v", err)
	}
	requireNoTransactionAround(t, "the runner's second application", *applied, 2)
	if got := schemaVersion(t, store); got != graphIndexVersion {
		t.Fatalf("the runner's second application recorded version %d, want %d", got, graphIndexVersion)
	}
	rebuilt, valid := graphTuplesIndexState(t, store)
	if rebuilt != built || !valid {
		t.Fatalf("the second application changed %s: oid %d -> %d, valid %v", graphTuplesIndex, built, rebuilt, valid)
	}
	t.Logf("the runner applied %s again and recorded version %d; %s is still oid %d and valid", graphIndexFile, graphIndexVersion, graphTuplesIndex, rebuilt)
}
