package store

import (
	"context"
	"fmt"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const (
	graphStoreVersion = 20261109013400
	graphIndexVersion = 20261109013401
	graphIndexFile    = "20261109013401_graph_tuples_kind.up.sql"
)

const (
	graphIndexBody        = "create index concurrently if not exists graph_tuples_kind on graph_tuples (kind);\n"
	graphMarkedIndexSQL   = "-- pgmigrate:non-transactional\n" + graphIndexBody
	graphTuplesIndex      = "graph_tuples_kind"
	graphIndexMigrationID = "migrations/" + graphIndexFile
)

type appliedSession struct {
	pid      uint32
	holdsKey bool
	status   byte
	assigned *string
}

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

func TestRunnerBuildsAndRepeatsAConcurrentGraphIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, graphStoreVersion)
	if got := schemaVersion(t, store); got != graphStoreVersion {
		t.Fatalf("schema version is %d, want the graph store's own %d", got, graphStoreVersion)
	}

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
