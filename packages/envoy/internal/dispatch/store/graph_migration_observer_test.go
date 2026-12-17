package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// This observer proves executed paths, not every branch and not deployment admission.
// Transactional observations run after the real version insert and before commit. Concurrent
// index evidence is its event-time catalog target/drop-session locks, not post-statement locks.
// Only ordinary/partitioned current_schema() tables whose OIDs existed before the file take
// part in the historical two-sided assertion. All other relation locks remain separate evidence.
type graphMigrationObservation struct {
	name                        string
	allowed, required           map[string]bool
	locked                      map[string][]string // includes ACCESS SHARE for the no-gate assertion
	otherLocks, rawLocks        []graphObserverLock
	eventRows                   []graphObserverLock
	identities                  []graphMigrationIdentity
	nodes, tuples, heads, gates []string
	publications                int
	visits                      int
	nonTransactional            bool
	requiresIdentity            bool
	marker, xid                 string
	version                     graphObserverVersion
	wantVersion                 graphObserverVersion
	backend                     uint32
	serverVersion, trackCounts  string
	// graphSafetyOnly marks a file below the foundation with no matrix row: the observer refuses
	// only a lock above ACCESS SHARE on a graph or protocol table (pgmigrate.GraphTable), but for
	// schemaLocks, the locks of the file's rowless DDL on a graph data table (graphSchemaLocks).
	graphSafetyOnly bool
	schemaLocks     map[string][]string
}

// graphSchemaFormLocks is each lock the observer records on a graph data table for a form of DDL
// the reader reads as schema there (pgmigrate.GraphSchemaForms): ACCESS EXCLUSIVE for row security,
// a policy and an added column; SHARE ROW EXCLUSIVE for a trigger; SHARE for an index, beside the
// new index's own ACCESS EXCLUSIVE, which graphObserverLiveLocks reads as its table's; and a
// concurrent build's IndexTarget row. A transactional form the runner's touch reading names, by
// ALTER TABLE, CREATE INDEX or CREATE TRIGGER, also gets the runner's first lock, SHARE UPDATE
// EXCLUSIVE (pgmigrate.FirstLockTables). None is ROW EXCLUSIVE, the lock of a row write.
var graphSchemaFormLocks = map[pgmigrate.GraphSchemaKind][]string{
	pgmigrate.GraphSchemaRowSecurity:     {"AccessExclusiveLock", "ShareUpdateExclusiveLock"},
	pgmigrate.GraphSchemaPolicy:          {"AccessExclusiveLock"},
	pgmigrate.GraphSchemaColumn:          {"AccessExclusiveLock", "ShareUpdateExclusiveLock"},
	pgmigrate.GraphSchemaTrigger:         {"ShareRowExclusiveLock", "ShareUpdateExclusiveLock"},
	pgmigrate.GraphSchemaIndex:           {"ShareLock", "AccessExclusiveLock", "ShareUpdateExclusiveLock"},
	pgmigrate.GraphSchemaConcurrentIndex: {"IndexTarget"},
}

// graphSchemaLocks maps each graph data table to the locks of m's rowless DDL on it.
func graphSchemaLocks(m pgmigrate.Migration) map[string][]string {
	locks := map[string][]string{}
	for _, form := range pgmigrate.GraphSchemaForms(m) {
		locks[form.Table] = append(locks[form.Table], graphSchemaFormLocks[form.Kind]...)
	}
	return locks
}

type graphMigrationIdentity struct {
	Kind, Service, Discovery string
	XID, Xmin                string
}

type graphObserverVersion struct {
	Name, Checksum, AppliedChecksum, Xmin string
}

type graphObserverLock struct {
	Relation string
	Mode     string
	Granted  bool
	OID      uint32 // retained in raw logs; normalized relation names, not OIDs, go into F3 files
}

func (o graphMigrationObservation) checkIdentity() error {
	if len(o.identities) > 1 || (o.requiresIdentity && len(o.identities) != 1) {
		return fmt.Errorf("migration %s opened %d graph identities, want exactly one for a protocol writer and none otherwise", o.name, len(o.identities))
	}
	for _, identity := range o.identities {
		if identity.Kind != "migration" || identity.Service != "migration:"+o.name || identity.Discovery != "noted" ||
			o.marker != o.name || identity.XID != o.xid || identity.Xmin != o.wantVersion.Xmin {
			return fmt.Errorf("migration %s recorded graph identity %+v marker=%q xid=%s, want its runner-supplied filename and top-level xid", o.name, identity, o.marker, o.xid)
		}
	}
	if !o.requiresIdentity && (len(o.identities) != 0 || o.marker != "") {
		return fmt.Errorf("migration %s is not a protocol writer but recorded identity=%v marker=%q", o.name, o.identities, o.marker)
	}
	if !o.nonTransactional && o.version != o.wantVersion {
		return fmt.Errorf("migration %s version row=%+v, want runner filename/checksum/xid %+v", o.name, o.version, o.wantVersion)
	}
	return nil
}

func (o graphMigrationObservation) check() error {
	if err := o.checkIdentity(); err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(o.locked)) {
		if o.graphSafetyOnly {
			if pgmigrate.GraphTable(name) && slices.ContainsFunc(o.locked[name], func(mode string) bool {
				return mode != "AccessShareLock" && !slices.Contains(o.schemaLocks[name], mode)
			}) {
				return fmt.Errorf("migration %s has no matrix row and locks graph/protocol table %s above ACCESS SHARE in %v, outside the locks of its rowless DDL on it %v: take no such lock, or give it a row in %s (README.md, \"A later migration's matrix row\")", o.name, name, o.locked[name], o.schemaLocks[name], graphMatrixDir)
			}
			continue
		}
		strong := slices.ContainsFunc(o.locked[name], func(mode string) bool { return mode != "AccessShareLock" })
		if !o.allowed[name] && strong {
			return fmt.Errorf("migration %s locks %s above ACCESS SHARE in %v, outside its operation/table matrix", o.name, name, o.locked[name])
		}
	}
	for _, name := range slices.Sorted(maps.Keys(o.required)) {
		if !slices.ContainsFunc(o.locked[name], func(mode string) bool { return mode != "AccessShareLock" }) {
			return fmt.Errorf("migration %s names %s in its operation/table matrix but takes no lock above ACCESS SHARE on it", o.name, name)
		}
	}
	if o.requiresIdentity {
		for table, modes := range o.locked {
			if !strings.HasPrefix(table, "graph_") {
				continue
			}
			for _, mode := range modes {
				if mode != "AccessShareLock" && mode != "RowShareLock" && mode != "RowExclusiveLock" {
					return fmt.Errorf("migration %s takes strong graph/protocol lock %s on %s", o.name, mode, table)
				}
			}
		}
	}
	return nil
}

func observeGraphMigrations(t *testing.T, ctx context.Context, db *Store, set fs.FS) map[string]graphMigrationObservation {
	t.Helper()
	observed, err := runObservedGraphMigrations(ctx, db, set)
	if err != nil {
		t.Fatal(err)
	}
	return observed
}

type graphObserverOptions struct {
	expectations             map[string]graphMigrationExpectation
	omitTransactionalCleanup bool
	omitIndexTrigger         bool
	skipVisit                string
}

func runObservedGraphMigrations(ctx context.Context, db *Store, set fs.FS) (map[string]graphMigrationObservation, error) {
	return runObservedGraphMigrationsWith(ctx, db, set, graphObserverOptions{})
}

func runObservedGraphMigrationsWith(ctx context.Context, db *Store, set fs.FS, options graphObserverOptions) (observed map[string]graphMigrationObservation, err error) {
	matrix, err := graphMigrationExpectations()
	if err != nil {
		return nil, err
	}
	maps.Copy(matrix, options.expectations)
	if err := graphMatrixInventory(set, matrix); err != nil {
		return nil, err
	}
	observed = map[string]graphMigrationObservation{}
	if err := graphObserverInstallRecorder(ctx, db, options.omitIndexTrigger); err != nil {
		return observed, err
	}
	priorBefore, priorAfter, priorRecord := db.beforeMigrationStatement, db.afterMigrationStatement, db.afterMigrationRecord
	defer func() {
		db.beforeMigrationStatement, db.afterMigrationStatement, db.afterMigrationRecord = priorBefore, priorAfter, priorRecord
		_, cleanupErr := db.Pool.Exec(context.WithoutCancel(ctx), graphObserverDropRecorder)
		err = errors.Join(err, cleanupErr)
	}()
	var before map[uint32]string
	var pre graphObserverCounters
	var next graphMigrationObservation
	finish := func(m pgmigrate.Migration) {
		if m.Name != options.skipVisit {
			next.visits = observed[m.Name].visits + 1
			observed[m.Name] = next
		}
	}
	db.beforeMigrationStatement = func(ctx context.Context, m pgmigrate.Migration, conn *pgx.Conn) error {
		var err error
		before, err = graphObserverTables(ctx, conn)
		if err != nil {
			return err
		}
		row, rowed := matrix[m.Name]
		if rowed && (row.Mode == "nontransactional") != m.NonTransactional {
			return fmt.Errorf("migration %s runner mode differs from its independent matrix", m.Name)
		}
		next = graphMigrationObservation{
			name: m.Name, allowed: map[string]bool{}, required: map[string]bool{}, locked: map[string][]string{},
			nonTransactional: m.NonTransactional, backend: conn.PgConn().PID(),
			requiresIdentity: slices.Contains(row.Operations, "open"), graphSafetyOnly: !rowed,
		}
		if !rowed {
			next.schemaLocks = graphSchemaLocks(m)
		}
		for _, table := range row.Allowed {
			next.allowed[table] = true
		}
		for _, table := range append(slices.Clone(row.Required), row.First...) {
			next.allowed[table], next.required[table] = true, true
		}
		for _, operation := range row.Operations {
			for _, table := range graphOperationTables[operation] {
				next.allowed[table], next.required[table] = true, true
			}
		}
		// Record's INSERT is a separate, unconditional runner touch. A concurrent statement is
		// observed before that INSERT, so it must not invent a version-table lock.
		if !m.NonTransactional {
			next.allowed[versionTable], next.required[versionTable] = true, true
		}
		existed := map[string]bool{}
		for _, table := range before {
			existed[table] = true
		}
		for table := range next.required {
			if !existed[table] {
				delete(next.required, table)
			}
		}
		pre, err = graphObserverSampleCounters(ctx, conn)
		if err != nil {
			return err
		}
		if err := conn.QueryRow(ctx, `select current_setting('server_version_num'), current_setting('track_counts')`).Scan(&next.serverVersion, &next.trackCounts); err != nil {
			return err
		}
		if priorBefore != nil {
			return priorBefore(ctx, m, conn)
		}
		return nil
	}
	db.afterMigrationRecord = func(ctx context.Context, m pgmigrate.Migration, conn *pgx.Conn) error {
		if priorRecord != nil {
			if err := priorRecord(ctx, m, conn); err != nil {
				return err
			}
		}
		if conn.PgConn().PID() != next.backend || conn.PgConn().TxStatus() != 'T' {
			return fmt.Errorf("migration %s after-record observation is not on its open runner transaction/backend", m.Name)
		}
		if err := next.readLocks(ctx, conn, before, false); err != nil {
			return err
		}
		var lowXID string
		if err := conn.QueryRow(ctx, `select pg_current_xact_id()::text, (pg_current_xact_id()::text::bigint % 4294967296)::text`).Scan(&next.xid, &lowXID); err != nil {
			return err
		}
		recorded := m.RecordedIdentity()
		bytes, err := fs.ReadFile(set, "migrations/"+m.Name)
		if err != nil {
			return err
		}
		next.wantVersion = graphObserverVersion{recorded.Name, recorded.Checksum, pgmigrate.Checksum(bytes), lowXID}
		if err := conn.QueryRow(ctx, `select name, checksum, applied_checksum, xmin::text from schema_migrations where version = $1::bigint`, m.Version).
			Scan(&next.version.Name, &next.version.Checksum, &next.version.AppliedChecksum, &next.version.Xmin); err != nil {
			return fmt.Errorf("migration %s has no actual version row before observation: %w", m.Name, err)
		}
		var identityExists bool
		if err := conn.QueryRow(ctx, `select to_regclass('public.graph_transactions') is not null`).Scan(&identityExists); err != nil {
			return err
		}
		if identityExists {
			if err := conn.QueryRow(ctx, `select coalesce(public.graph_tx_migration_file(), '')`).Scan(&next.marker); err != nil {
				return err
			}
			rows, err := conn.Query(ctx, `select writer_kind, service, discovery, xid::text, xmin::text from graph_transactions where xid = pg_current_xact_id()`)
			if err != nil {
				return err
			}
			next.identities, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (graphMigrationIdentity, error) {
				var identity graphMigrationIdentity
				err := row.Scan(&identity.Kind, &identity.Service, &identity.Discovery, &identity.XID, &identity.Xmin)
				return identity, err
			})
			if err != nil {
				return err
			}
		}
		if err := next.checkIdentity(); err != nil {
			return err
		}
		if next.requiresIdentity {
			if err := graphObserverCheckEffects(ctx, conn, pre, matrix[m.Name].DeclaredDocuments); err != nil {
				return fmt.Errorf("migration %s: %w", m.Name, err)
			}
			if err := next.readEffects(ctx, conn); err != nil {
				return err
			}
		}
		if !options.omitTransactionalCleanup {
			if _, err := conn.Exec(ctx, `delete from graph_migration_observer.events where pid = pg_backend_pid()`); err != nil {
				return err
			}
		}
		finish(m)
		return nil
	}
	db.afterMigrationStatement = func(ctx context.Context, m pgmigrate.Migration, conn *pgx.Conn) error {
		if !m.NonTransactional {
			if priorAfter != nil {
				return priorAfter(ctx, m, conn)
			}
			return nil
		}
		if conn.PgConn().PID() != next.backend || conn.PgConn().TxStatus() != 'I' {
			return fmt.Errorf("migration %s nontransactional observation changed backend or holds a transaction", m.Name)
		}
		if err := next.readLocks(ctx, conn, before, true); err != nil {
			return err
		}
		if _, err := conn.Exec(ctx, `delete from graph_migration_observer.events where pid = pg_backend_pid()`); err != nil {
			return err
		}
		target := matrix[m.Name].Target
		if !next.graphSafetyOnly && len(next.eventRows) == 0 {
			return fmt.Errorf("migration %s was not observed: no event-time evidence for expected index target %s", m.Name, target)
		}
		if err := next.check(); err != nil {
			return err
		}
		if !next.graphSafetyOnly && len(next.locked[target]) == 0 {
			return fmt.Errorf("migration %s was not observed: no event-time evidence for expected index target %s", m.Name, target)
		}
		if priorAfter != nil {
			if err := priorAfter(ctx, m, conn); err != nil {
				return err
			}
		}
		finish(m)
		return nil
	}
	err = db.MigrateSet(ctx, set)
	return observed, err
}

func graphObserverTables(ctx context.Context, conn *pgx.Conn) (map[uint32]string, error) {
	rows, err := conn.Query(ctx, `select oid, relname from pg_class where relnamespace = current_schema()::regnamespace and relkind in ('r', 'p')`)
	if err != nil {
		return nil, err
	}
	tables := map[uint32]string{}
	var oid uint32
	var name string
	_, err = pgx.ForEachRow(rows, []any{&oid, &name}, func() error {
		tables[oid] = name
		return nil
	})
	return tables, err
}

const graphObserverDropRecorder = `drop event trigger if exists graph_migration_observer_index;
	drop event trigger if exists graph_migration_observer_drop;
	drop function if exists graph_migration_observer.index_target();
	drop function if exists graph_migration_observer.drop_locks();
	drop table if exists graph_migration_observer.events;
	drop schema if exists graph_migration_observer`

func graphObserverInstallRecorder(ctx context.Context, db *Store, omitIndex bool) error {
	const setup = `create schema graph_migration_observer;
		create table graph_migration_observer.events (pid integer not null, relation oid not null, mode text not null, granted boolean not null);
		create function graph_migration_observer.index_target() returns event_trigger language plpgsql as $body$
		begin insert into graph_migration_observer.events
			select pg_backend_pid(), i.indrelid, 'IndexTarget', true
			from pg_event_trigger_ddl_commands() d join pg_index i on i.indexrelid = d.objid
			where d.classid = 'pg_class'::regclass;
		end $body$;
		create function graph_migration_observer.drop_locks() returns event_trigger language plpgsql as $body$
		begin insert into graph_migration_observer.events
			select pg_backend_pid(), coalesce(i.indrelid, l.relation), l.mode, l.granted
			from pg_locks l left join pg_index i on i.indexrelid = l.relation
			where l.pid = pg_backend_pid() and l.locktype = 'relation' and l.granted
			and l.database = (select oid from pg_database where datname = current_database());
		end $body$;
		create event trigger graph_migration_observer_drop on sql_drop when tag in ('DROP INDEX')
			execute function graph_migration_observer.drop_locks()`
	if _, err := db.Pool.Exec(ctx, setup); err != nil {
		_, cleanupErr := db.Pool.Exec(context.WithoutCancel(ctx), graphObserverDropRecorder)
		return errors.Join(err, cleanupErr)
	}
	if !omitIndex {
		if _, err := db.Pool.Exec(ctx, `create event trigger graph_migration_observer_index on ddl_command_end when tag in ('CREATE INDEX')
			execute function graph_migration_observer.index_target()`); err != nil {
			_, cleanupErr := db.Pool.Exec(context.WithoutCancel(ctx), graphObserverDropRecorder)
			return errors.Join(err, cleanupErr)
		}
	}
	return nil
}

const graphObserverLiveLocks = `select distinct l.relation, coalesce(i.indrelid, l.relation),
	coalesce(
		case
			when n.nspname = 'pg_toast' and pt.relname is not null then 'pg_toast.' || ptn.nspname || '.' || pt.relname
			when n.nspname = 'pg_toast' and pti.relname is not null then 'pg_toast.' || ptin.nspname || '.' || pti.relname || '.index'
			when n.nspname is not null then n.nspname || '.' || c.relname
		end,
		'oid:' || l.relation::text
	), l.mode, l.granted
	from pg_locks l left join pg_index i on i.indexrelid = l.relation
	left join pg_class c on c.oid = l.relation left join pg_namespace n on n.oid = c.relnamespace
	left join pg_class pt on n.nspname = 'pg_toast' and pt.reltoastrelid = c.oid
	left join pg_namespace ptn on ptn.oid = pt.relnamespace
	left join pg_class pti on n.nspname = 'pg_toast' and pti.reltoastrelid = i.indrelid
	left join pg_namespace ptin on ptin.oid = pti.relnamespace
	where l.pid = pg_backend_pid() and l.locktype = 'relation'
	and l.database = (select oid from pg_database where datname = current_database()) order by 3, 4, 5`

func (o *graphMigrationObservation) readLocks(ctx context.Context, conn *pgx.Conn, before map[uint32]string, nonTransactional bool) error {
	rows, err := conn.Query(ctx, `select distinct e.relation, coalesce(n.nspname || '.' || c.relname, e.relation::text), e.mode, e.granted
		from graph_migration_observer.events e left join pg_class c on c.oid = e.relation
		left join pg_namespace n on n.oid = c.relnamespace where e.pid = pg_backend_pid() order by 2, 3, 4`)
	if err != nil {
		return err
	}
	var oid uint32
	var lock graphObserverLock
	if _, err := pgx.ForEachRow(rows, []any{&oid, &lock.Relation, &lock.Mode, &lock.Granted}, func() error {
		lock.OID = oid
		o.eventRows = append(o.eventRows, lock)
		if nonTransactional {
			if name, existed := before[oid]; existed && lock.Granted {
				o.locked[name] = append(o.locked[name], lock.Mode)
			} else {
				o.otherLocks = append(o.otherLocks, lock)
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if nonTransactional {
		return nil
	}
	rows, err = conn.Query(ctx, graphObserverLiveLocks)
	if err != nil {
		return err
	}
	var tableOID uint32
	_, err = pgx.ForEachRow(rows, []any{&oid, &tableOID, &lock.Relation, &lock.Mode, &lock.Granted}, func() error {
		lock.OID = oid
		o.rawLocks = append(o.rawLocks, lock)
		if name, existed := before[tableOID]; existed && lock.Granted {
			o.locked[name] = append(o.locked[name], lock.Mode)
		} else {
			o.otherLocks = append(o.otherLocks, lock)
		}
		return nil
	})
	return err
}

type graphObserverCounters map[string][3]int64

func graphObserverSampleCounters(ctx context.Context, conn *pgx.Conn) (graphObserverCounters, error) {
	// Resolve optional relations before invoking any counter function. Early embedded files
	// run before graph_tuples and long before the foundation; an absent relation is not sampled.
	const query = `select name, to_regclass('public.' || name)::oid from unnest(array[
		'graph_tuples', 'graph_node_heads', 'graph_document_gates', 'graph_commit_positions',
		'graph_tuple_transactions', 'graph_relation_heads', 'graph_value_heads',
		'graph_transaction_events', 'graph_read_epochs']) n(name)`
	rows, err := conn.Query(ctx, query)
	if err != nil {
		return nil, err
	}
	type relation struct {
		name string
		oid  *uint32
	}
	relations, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (relation, error) {
		var r relation
		err := row.Scan(&r.name, &r.oid)
		return r, err
	})
	if err != nil {
		return nil, err
	}
	sample := graphObserverCounters{}
	for _, relation := range relations {
		if relation.oid == nil {
			continue
		}
		var values [3]int64
		if err := conn.QueryRow(ctx, `select pg_stat_get_xact_tuples_inserted($1::oid),
			pg_stat_get_xact_tuples_updated($1::oid), pg_stat_get_xact_tuples_deleted($1::oid)`, *relation.oid).
			Scan(&values[0], &values[1], &values[2]); err != nil {
			return nil, err
		}
		sample[relation.name] = values
	}
	return sample, nil
}

func graphObserverCheckEffects(ctx context.Context, conn *pgx.Conn, pre graphObserverCounters, declaredDocuments int) error {
	post, err := graphObserverSampleCounters(ctx, conn)
	if err != nil {
		return err
	}
	var noted, held int64
	if err := conn.QueryRow(ctx, `select jsonb_array_length(coalesce(nullif(current_setting('dispatch.graph_noted_seqs', true), ''), '[]')::jsonb),
		jsonb_array_length(coalesce(nullif(current_setting('dispatch.graph_held_nodes', true), ''), '[]')::jsonb)`).
		Scan(&noted, &held); err != nil {
		return err
	}
	if err := accountingCheckFloors(ctx, conn, pre["graph_tuples"][0], pre["graph_node_heads"][1], noted, held); err != nil {
		return err
	}
	for _, table := range []string{"graph_commit_positions", "graph_tuple_transactions", "graph_relation_heads", "graph_value_heads", "graph_transaction_events", "graph_read_epochs"} {
		if post[table] != pre[table] {
			return fmt.Errorf("inert close changed publication counters on %s: before=%v after=%v", table, pre[table], post[table])
		}
	}
	if inserted := post["graph_document_gates"][0] - pre["graph_document_gates"][0]; inserted > int64(declaredDocuments) {
		return fmt.Errorf("migration inserted %d document gates, declared %d", inserted, declaredDocuments)
	}
	return nil
}

func checkObservedVisits(set fs.FS, observed map[string]graphMigrationObservation) error {
	entries, err := fs.ReadDir(set, "migrations")
	if err != nil {
		return err
	}
	expected := map[string]bool{}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".up.sql") {
			continue
		}
		expected[entry.Name()] = true
		o, ok := observed[entry.Name()]
		if !ok || o.visits != 1 {
			return fmt.Errorf("migrations/%s was visited %d times, want 1", entry.Name(), o.visits)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(observed)) {
		if !expected[name] {
			return fmt.Errorf("observer recorded unexpected file migrations/%s", name)
		}
	}
	return nil
}

func assertObserverRecorderAbsent(t *testing.T, ctx context.Context, db *Store) {
	t.Helper()
	var schemaExists, triggerExists bool
	if err := db.Pool.QueryRow(ctx, `select
		exists (select from pg_namespace where nspname = 'graph_migration_observer'),
		exists (select from pg_event_trigger where evtname in ('graph_migration_observer_index', 'graph_migration_observer_drop'))`).
		Scan(&schemaExists, &triggerExists); err != nil {
		t.Fatal(err)
	}
	if schemaExists || triggerExists {
		t.Fatalf("observer cleanup left recorder objects: schema=%v triggers=%v", schemaExists, triggerExists)
	}
}

func formatObserverLockFixture(o graphMigrationObservation) string {
	var b strings.Builder
	fmt.Fprintf(&b, "server_version_num=%s\n", o.serverVersion)
	fmt.Fprintf(&b, "track_counts=%s\n", o.trackCounts)
	locks := slices.Clone(o.rawLocks)
	slices.SortFunc(locks, func(a, b graphObserverLock) int {
		if c := strings.Compare(a.Relation, b.Relation); c != 0 {
			return c
		}
		if c := strings.Compare(a.Mode, b.Mode); c != 0 {
			return c
		}
		if a.Granted == b.Granted {
			return 0
		}
		if !a.Granted {
			return -1
		}
		return 1
	})
	for _, lock := range locks {
		fmt.Fprintf(&b, "%s\t%s\t%t\n", lock.Relation, lock.Mode, lock.Granted)
	}
	return b.String()
}

func graphObserverCheckLockFixture(t *testing.T, file string, o graphMigrationObservation) {
	t.Helper()
	got := formatObserverLockFixture(o)
	t.Logf("F3 fixture %s\nSQL: %s\nPostgreSQL raw rows: %+v\nNormalized replay:\n%s", file, graphObserverLiveLocks, o.rawLocks, got)
	path := filepath.Join("testdata", "graph_observer", strings.TrimSuffix(file, ".up.sql")+".locks")
	if os.Getenv("GRAPH_OBSERVER_FIXTURES") == "record" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := graphObserverMatrixFiles.ReadFile(filepath.ToSlash(path))
	if err != nil {
		t.Fatalf("read observer lock fixture %s (run GRAPH_OBSERVER_FIXTURES=record go test ./internal/dispatch/store -run '^TestTouchedTablesOfAGraphWritingMigrationAreTheTablesItLocks$' -count=1): %v", path, err)
	}
	if string(want) != got {
		t.Fatalf("observer lock fixture %s differs from PostgreSQL:\n--- want\n%s\n--- got\n%s", path, string(want), got)
	}
}

func (o *graphMigrationObservation) readEffects(ctx context.Context, conn *pgx.Conn) error {
	for _, read := range []struct {
		query string
		into  *[]string
	}{
		{`select kind || '/' || id from graph_nodes where xmin::text::bigint = pg_current_xact_id()::text::bigint % 4294967296 order by 1`, &o.nodes},
		{`select from_kind || '/' || from_id || ':' || kind || ':' || to_kind || '/' || to_id || ':' || asserted || ':' || (who->>'kind') || ':' || (who->>'id') || ':' || source_event || ':' || (legacy_source_seq is null) from graph_tuples where xmin::text::bigint = pg_current_xact_id()::text::bigint % 4294967296 order by 1`, &o.tuples},
		{`select kind || '/' || id from graph_node_heads where locked_xid = pg_current_xact_id() order by 1`, &o.heads},
		{`select document_id from graph_document_gates where xmin::text::bigint = pg_current_xact_id()::text::bigint % 4294967296 order by 1`, &o.gates},
	} {
		rows, err := conn.Query(ctx, read.query)
		if err != nil {
			return err
		}
		*read.into, err = pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
	}
	return conn.QueryRow(ctx, `select (select count(*) from graph_commit_positions) + (select count(*) from graph_tuple_transactions) + (select count(*) from graph_relation_heads) + (select count(*) from graph_value_heads) + (select count(*) from graph_transaction_events) + (select count(*) from graph_read_epochs)`).Scan(&o.publications)
}

func TestDocumentFreeGraphMigrationHasNoGateAndExactEffects(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openTestStore(t)
	const file = "20261217190002_document_free.up.sql"
	observed := observeGraphMigrations(t, ctx, db, graphMigrationSet(t, "testdata/graph_migration", file))
	o, ok := observed[file]
	if !ok {
		t.Fatal("document-free migration was not observed")
	}
	if err := o.check(); err != nil {
		t.Fatal(err)
	}
	if len(o.identities) != 1 || len(o.locked["graph_document_gates"]) != 0 || len(o.gates) != 0 || o.publications != 0 {
		t.Fatalf("document-free identity=%v gate locks=%v gates=%v publications=%d", o.identities, o.locked["graph_document_gates"], o.gates, o.publications)
	}
	wantNodes := []string{"attribute/graph-probe-value", "supertag/graph-probe-type"}
	wantTuples := []string{
		"attribute/graph-probe-value:title:value/value:true:migration:migration:" + file + ":0:true",
		"supertag/graph-probe-type:title:value/type:true:migration:migration:" + file + ":0:true",
	}
	if !slices.Equal(o.nodes, wantNodes) || !slices.Equal(o.heads, wantNodes) || !slices.Equal(o.tuples, wantTuples) {
		t.Fatalf("document-free effects: nodes=%v heads=%v tuples=%v; want nodes/heads=%v tuples=%v", o.nodes, o.heads, o.tuples, wantNodes, wantTuples)
	}
}

func TestTheMigrationObserverRefusesAJointFilenameSpoof(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openTestStore(t)
	const file = "20261217190002_document_free.up.sql"
	set := graphMigrationSet(t, "testdata/graph_migration", file)
	path := "migrations/" + file
	set[path].Data = []byte(strings.ReplaceAll(string(set[path].Data), file, "another.up.sql"))
	_, err := runObservedGraphMigrations(ctx, db, set)
	if err == nil || !strings.Contains(err.Error(), "runner-supplied filename") {
		t.Fatalf("joint marker/service spoof returned %v, want independent filename refusal", err)
	}
	var identities, nodes, heads int
	var recorded bool
	if err := db.Pool.QueryRow(ctx, `select (select count(*) from graph_transactions), (select count(*) from graph_nodes where id in ('graph-probe-type', 'graph-probe-value')), (select count(*) from graph_node_heads), exists (select from schema_migrations where name = $1)`, file).Scan(&identities, &nodes, &heads, &recorded); err != nil || identities+nodes+heads != 0 || recorded {
		t.Fatalf("spoof left identities=%d nodes=%d heads=%d recorded=%v: %v", identities, nodes, heads, recorded, err)
	}
}

func TestTheMigrationObserverDetectsAnUnexpectedZeroRowWrite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openTestStore(t)
	// The function body is outside the ordinary named-table reading. Executing its zero-row
	// write still takes ROW EXCLUSIVE. The observer must detect the actual unexpected table.
	if _, err := db.Pool.Exec(ctx, `create table graph_observer_unexpected (id integer primary key); create function graph_observer_hidden_write() returns void language sql as $$ update graph_observer_unexpected set id = 1 where false $$`); err != nil {
		t.Fatal(err)
	}
	const file = "20261217195000_observer_control.up.sql"
	set := graphMigrationSet(t, "testdata/graph_migration", "20261217190001_zero.up.sql")
	delete(set, "migrations/20261217190001_zero.up.sql")
	set["migrations/"+file] = &fstest.MapFile{Data: []byte(`select graph_observer_hidden_write()`)}
	observed, err := runObservedGraphMigrationsWith(ctx, db, set, graphObserverOptions{
		expectations: map[string]graphMigrationExpectation{
			file: {Name: file, Mode: "transactional"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := observed[file].check(); err == nil || !strings.Contains(err.Error(), "graph_observer_unexpected") {
		t.Fatalf("unexpected zero-row write was not detected: %v", err)
	}
}

// In files below the foundation with no matrix row, the observer admits the locks PostgreSQL takes
// for each form of DDL the reader reads as schema on a graph data table, and each observation's
// check refuses the same locks once its rowless DDL is not read. A row write beside such DDL is
// refused.
func TestTheObserverAdmitsTheLocksOfAnUnrowedFilesRowlessGraphDDL(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	files := []struct{ name, sql, table, lock string }{
		{"20261201000001_rowless_columns.up.sql", `alter table graph_nodes add column rowless_owner text; alter table graph_tuples add column if not exists rowless_target text not null default '';`, "graph_nodes", "AccessExclusiveLock"},
		{"20261201000002_rowless_row_security.up.sql", `alter table graph_nodes enable row level security, force row level security;`, "graph_nodes", "AccessExclusiveLock"},
		{"20261201000003_rowless_policies.up.sql", `create policy rowless_every on graph_nodes using (true) with check (true);
alter policy rowless_every on graph_nodes rename to rowless_all;
drop policy rowless_all on graph_nodes;
create policy rowless_reader on graph_tuples for select using (true);`, "graph_nodes", "AccessExclusiveLock"},
		{"20261201000004_rowless_trigger.up.sql", `create function rowless_keys() returns trigger language plpgsql as $$ begin new.rowless_owner := coalesce(new.rowless_owner, 'deployment'); return new; end $$;
create trigger rowless_keys before insert on graph_nodes for each row execute function rowless_keys();`, "graph_nodes", "ShareRowExclusiveLock"},
		{"20261201000005_rowless_index.up.sql", `create index rowless_graph_nodes_owner on graph_nodes (rowless_owner);`, "graph_nodes", "ShareLock"},
		{"20261201000006_rowless_concurrent_index.up.sql", "-- pgmigrate:non-transactional\ncreate index concurrently if not exists rowless_graph_tuples_target on graph_tuples (rowless_target);", "graph_tuples", "IndexTarget"},
	}
	db := openTestStore(t)
	set := migrationsThrough(t, latestVersion)
	for _, file := range files {
		set["migrations/"+file.name] = &fstest.MapFile{Data: []byte(file.sql)}
	}
	observed, err := runObservedGraphMigrations(ctx, db, set)
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		o, ok := observed[file.name]
		if !ok || !o.graphSafetyOnly || !slices.Contains(o.locked[file.table], file.lock) {
			t.Errorf("%s: observed=%v unrowed=%v locks=%v; want an unrowed observation holding %s on %s", file.name, ok, o.graphSafetyOnly, o.locked, file.lock, file.table)
			continue
		}
		t.Logf("%s locks=%v rowless DDL locks=%v", file.name, o.locked, o.schemaLocks)
		if err := o.check(); err != nil {
			t.Error(err)
		}
		o.schemaLocks = nil
		if err := o.check(); err == nil || !strings.Contains(err.Error(), "graph/protocol table "+file.table) {
			t.Errorf("%s with its rowless DDL not read: err=%v; want a refusal naming %s", file.name, err, file.table)
		}
	}
	t.Run("a row write beside rowless DDL", func(t *testing.T) {
		db := openTestStore(t)
		const file = "20261201000007_rowless_and_a_write.up.sql"
		set := migrationsThrough(t, latestVersion)
		set["migrations/"+file] = &fstest.MapFile{Data: []byte(`alter table graph_nodes enable row level security; update graph_nodes set state = state where false;`)}
		observed, err := runObservedGraphMigrations(ctx, db, set)
		if err != nil {
			t.Fatal(err)
		}
		if err := observed[file].check(); err == nil || !strings.Contains(err.Error(), "RowExclusiveLock") {
			t.Fatalf("a row write beside rowless DDL: err=%v; want a refusal of RowExclusiveLock on graph_nodes", err)
		}
	})
}

func TestTheDocumentFreeObserverDetectsAnUnconditionalGateLock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openTestStore(t)
	var body string
	if err := db.Pool.QueryRow(ctx, `select prosrc from pg_proc where oid = 'public.graph_tx_open(jsonb,text[],text[],text[],text[])'::regprocedure`).Scan(&body); err != nil {
		t.Fatal(err)
	}
	const guard = "if pg_catalog.cardinality(documents) > 0 then"
	if strings.Count(body, guard) != 1 {
		t.Fatal("installed open has no unique empty-document guard to mutate")
	}
	body = strings.Replace(body, guard, "if pg_catalog.cardinality(documents) >= 0 then", 1)
	if _, err := db.Pool.Exec(ctx, `create or replace function public.graph_tx_open(writer jsonb, documents text[], modes text[], node_kinds text[], node_ids text[]) returns uuid language plpgsql volatile as $control$`+body+`$control$`); err != nil {
		t.Fatal(err)
	}
	const file = "20261217190002_document_free.up.sql"
	observed := observeGraphMigrations(t, ctx, db, graphMigrationSet(t, "testdata/graph_migration", file))
	o, ok := observed[file]
	if !ok || len(o.locked["graph_document_gates"]) == 0 {
		t.Fatalf("the open without its guard did not expose a gate lock: observed=%v locks=%v", ok, o.locked)
	}
	if err := o.check(); err == nil || !strings.Contains(err.Error(), "graph_document_gates") {
		t.Fatalf("unconditional gate lock was not detected: %v", err)
	}
}

// TestEveryEmbeddedGraphMigrationIsObserved verifies I1/O1: the observer visits every embedded
// .up.sql file and runner fixture exactly once across both runner paths, invents no protocol
// identity for pre-foundation or foundation files, cleans up its recorder, and fails on a skip.
func TestEveryEmbeddedGraphMigrationIsObserved(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openEmptyTestStore(t)
	set := graphMigrationSet(t, "testdata/graph_migration")
	observed := observeGraphMigrations(t, ctx, db, set)
	if err := checkObservedVisits(set, observed); err != nil {
		t.Fatal(err)
	}
	assertObserverRecorderAbsent(t, ctx, db)
	// Embedded directory listing is read directly from migrationFiles, independent of pgmigrate.Load.
	embedded, err := fs.ReadDir(migrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range embedded {
		if !strings.HasSuffix(entry.Name(), ".up.sql") {
			continue
		}
		o, ok := observed[entry.Name()]
		if !ok || o.visits != 1 {
			t.Fatalf("embedded migrations/%s visits=%d, want 1", entry.Name(), o.visits)
		}
		if !o.requiresIdentity && (len(o.identities) != 0 || o.marker != "") {
			t.Errorf("embedded migrations/%s invented identity=%v marker=%q", entry.Name(), o.identities, o.marker)
		}
	}
	// Skipped-visit controls: omitting either a transactional or non-transactional embedded file,
	// or skipping a visit inside the observer hook, must fail the inventory naming that file.
	for _, skipped := range []string{
		graphProtocolFoundationFile,
		"20261206010103_issues_in_flight.up.sql",
		"20261217190002_document_free.up.sql",
	} {
		clone := maps.Clone(observed)
		delete(clone, skipped)
		if err := checkObservedVisits(set, clone); err == nil || !strings.Contains(err.Error(), skipped) {
			t.Fatalf("skipped-visit control for %s returned %v, want missing visit error", skipped, err)
		}
	}
	t.Run("runner_skip_visit_control", func(t *testing.T) {
		const file = "20261217190002_document_free.up.sql"
		fresh := openTestStore(t)
		all := graphMigrationSet(t, "testdata/graph_migration", file)
		subset := fstest.MapFS{"migrations/" + file: all["migrations/"+file]}
		got, err := runObservedGraphMigrationsWith(ctx, fresh, subset, graphObserverOptions{skipVisit: file})
		if err != nil {
			t.Fatal(err)
		}
		if _, present := got[file]; present {
			t.Fatalf("skipVisit control still recorded %s", file)
		}
		if err := checkObservedVisits(subset, got); err == nil || !strings.Contains(err.Error(), file) {
			t.Fatalf("runner skipped-visit control returned %v, want %s named", err, file)
		}
	})
}

// TestGraphMigrationIdentityMatchesTheRunnersFilename proves O2: after pgmigrate.Record and before
// commit, a protocol writer's identity, marker, xid and version row match the runner's filename
// and the file's bytes, with all five required fault controls.
func TestGraphMigrationIdentityMatchesTheRunnersFilename(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const file = "20261217190002_document_free.up.sql"
	t.Run("exact_identity_and_version_row", func(t *testing.T) {
		db := openTestStore(t)
		observed := observeGraphMigrations(t, ctx, db, graphMigrationSet(t, "testdata/graph_migration", file))
		o, ok := observed[file]
		if !ok {
			t.Fatal("fixture was not observed")
		}
		if err := o.checkIdentity(); err != nil {
			t.Fatal(err)
		}
		if o.version.Name != file || o.marker != file || len(o.identities) != 1 || o.identities[0].Service != "migration:"+file {
			t.Fatalf("unexpected identity observation: version=%+v marker=%q identities=%+v", o.version, o.marker, o.identities)
		}
	})
	t.Run("joint_marker_and_service_spoof", func(t *testing.T) {
		db := openTestStore(t)
		set := graphMigrationSet(t, "testdata/graph_migration", file)
		set["migrations/"+file].Data = []byte(strings.ReplaceAll(string(set["migrations/"+file].Data), file, "another.up.sql"))
		_, err := runObservedGraphMigrations(ctx, db, set)
		if err == nil || !strings.Contains(err.Error(), "runner-supplied filename") {
			t.Fatalf("joint spoof returned %v, want runner-supplied filename refusal", err)
		}
		var recorded bool
		if err := db.Pool.QueryRow(ctx, `select exists (select from schema_migrations where name = $1)`, file).Scan(&recorded); err != nil || recorded {
			t.Fatalf("joint spoof committed version row=%v: %v", recorded, err)
		}
	})
	t.Run("fixture_renamed_after_sql_written", func(t *testing.T) {
		db := openTestStore(t)
		const renamed = "20261217190099_renamed_after_sql.up.sql"
		data, err := fs.ReadFile(graphMigrationFixtures, "testdata/graph_migration/"+file)
		if err != nil {
			t.Fatal(err)
		}
		set := graphMigrationSet(t, "testdata/graph_migration", file)
		delete(set, "migrations/"+file)
		set["migrations/"+renamed] = &fstest.MapFile{Data: data}
		_, err = runObservedGraphMigrationsWith(ctx, db, set, graphObserverOptions{
			expectations: map[string]graphMigrationExpectation{
				renamed: {Name: renamed, Mode: "transactional", Operations: []string{"open", "nodes", "append", "seal", "close"}, DeclaredDocuments: 0},
			},
		})
		if err == nil || !strings.Contains(err.Error(), "runner-supplied filename") {
			t.Fatalf("renamed fixture returned %v, want runner-supplied filename refusal", err)
		}
		var recorded bool
		if err := db.Pool.QueryRow(ctx, `select exists (select from schema_migrations where name = $1)`, renamed).Scan(&recorded); err != nil || recorded {
			t.Fatalf("renamed fixture committed version row=%v: %v", recorded, err)
		}
	})
	for _, row := range []struct{ name, fixture string }{
		{"missing_marker", "20261217191001_refuse_missing_marker.up.sql"},
		{"mismatched_marker_and_service", "20261217191002_refuse_wrong_marker.up.sql"},
	} {
		t.Run(row.name, func(t *testing.T) {
			db := openTestStore(t)
			_, err := runObservedGraphMigrationsWith(ctx, db, graphMigrationSet(t, "testdata/graph_migration_census", row.fixture), graphObserverOptions{
				expectations: map[string]graphMigrationExpectation{
					row.fixture: {Name: row.fixture, Mode: "transactional", Operations: []string{"open", "seal", "close"}},
				},
			})
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "GX005" {
				t.Fatalf("%s returned %v, want GX005", row.name, err)
			}
			var recorded bool
			if err := db.Pool.QueryRow(ctx, `select exists (select from schema_migrations where name = $1)`, row.fixture).Scan(&recorded); err != nil || recorded {
				t.Fatalf("%s committed version row=%v: %v", row.name, recorded, err)
			}
		})
	}
	for _, column := range []string{"checksum", "applied_checksum"} {
		t.Run("version_row_"+column+"_mismatch", func(t *testing.T) {
			db := openTestStore(t)
			db.afterMigrationRecord = func(ctx context.Context, m pgmigrate.Migration, conn *pgx.Conn) error {
				if m.Name == file {
					_, err := conn.Exec(ctx, "update schema_migrations set "+pgx.Identifier{column}.Sanitize()+" = repeat('0', 64) where version = $1::bigint", m.Version)
					return err
				}
				return nil
			}
			_, err := runObservedGraphMigrations(ctx, db, graphMigrationSet(t, "testdata/graph_migration", file))
			if err == nil || !strings.Contains(err.Error(), "want runner filename/checksum/xid") {
				t.Fatalf("tampered version checksum returned %v, want checksum mismatch refusal", err)
			}
			var recorded bool
			if err := db.Pool.QueryRow(ctx, `select exists (select from schema_migrations where name = $1)`, file).Scan(&recorded); err != nil || recorded {
				t.Fatalf("tampered version checksum committed version row=%v: %v", recorded, err)
			}
		})
	}
}

// TestMigrationObserverSharedRecorderAndNonTransactionalControls proves the shared event-time
// recording schema, same-backend transactional cleanup, selective cleanup of only this test's
// recorder objects, non-transactional target/trigger controls, missing-matrix refusal and
// transactional trigger/foreign-key/DO-body side-effect controls.
func TestMigrationObserverSharedRecorderAndNonTransactionalControls(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const (
		txIndexFile   = "20261217196001_observer_tx_index.up.sql"
		concIndexFile = "20261217196002_observer_conc_index.up.sql"
	)
	setupIndexTables := func(t *testing.T, db *Store) (fstest.MapFS, map[string]graphMigrationExpectation) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, `
			create schema graph_observer_unrelated;
			create table graph_observer_unrelated.keep (id integer primary key);
			create table observer_tx_index_table (id integer primary key, v text);
			create table observer_conc_index_table (id integer primary key, v text)`); err != nil {
			t.Fatal(err)
		}
		set := migrationsThrough(t, latestVersion)
		set["migrations/"+txIndexFile] = &fstest.MapFile{Data: []byte(`create index observer_tx_index_v on observer_tx_index_table (v);`)}
		set["migrations/"+concIndexFile] = &fstest.MapFile{Data: []byte("-- pgmigrate:non-transactional\ncreate index concurrently if not exists observer_conc_index_v on observer_conc_index_table (v);")}
		exp := map[string]graphMigrationExpectation{
			txIndexFile: {
				Name: txIndexFile, Mode: "transactional",
				Allowed: []string{"observer_tx_index_table"}, Required: []string{"observer_tx_index_table"}, First: []string{"observer_tx_index_table"},
			},
			concIndexFile: {
				Name: concIndexFile, Mode: "nontransactional",
				Allowed: []string{"observer_conc_index_table"}, Required: []string{"observer_conc_index_table"}, Target: "observer_conc_index_table",
			},
		}
		return set, exp
	}
	t.Run("same_backend_transactional_then_concurrent_index_cleanup", func(t *testing.T) {
		db := openTestStoreWithPool(t, poolOf(1))
		set, exp := setupIndexTables(t, db)
		observed, err := runObservedGraphMigrationsWith(ctx, db, set, graphObserverOptions{expectations: exp})
		if err != nil {
			t.Fatal(err)
		}
		if observed[txIndexFile].backend != observed[concIndexFile].backend {
			t.Fatalf("subcase did not reuse one backend: tx=%d conc=%d", observed[txIndexFile].backend, observed[concIndexFile].backend)
		}
		if err := observed[txIndexFile].check(); err != nil {
			t.Fatal(err)
		}
		if err := observed[concIndexFile].check(); err != nil {
			t.Fatal(err)
		}
		if got := observed[concIndexFile].locked; len(got) != 1 || !slices.Equal(got["observer_conc_index_table"], []string{"IndexTarget"}) {
			t.Fatalf("concurrent index evidence=%v, want exact target observer_conc_index_table=[IndexTarget]", got)
		}
		assertObserverRecorderAbsent(t, ctx, db)
		var unrelatedKept bool
		if err := db.Pool.QueryRow(ctx, `select to_regclass('graph_observer_unrelated.keep') is not null`).Scan(&unrelatedKept); err != nil || !unrelatedKept {
			t.Fatalf("observer cleanup affected unrelated schema: kept=%v: %v", unrelatedKept, err)
		}
	})
	t.Run("omit_transactional_cleanup_fails_on_unexpected_target", func(t *testing.T) {
		db := openTestStoreWithPool(t, poolOf(1))
		set, exp := setupIndexTables(t, db)
		_, err := runObservedGraphMigrationsWith(ctx, db, set, graphObserverOptions{expectations: exp, omitTransactionalCleanup: true})
		if err == nil || !strings.Contains(err.Error(), "locks observer_tx_index_table above ACCESS SHARE") {
			t.Fatalf("omitted transactional cleanup returned %v, want unexpected target observer_tx_index_table", err)
		}
		var recorded bool
		if err := db.Pool.QueryRow(ctx, `select exists (select from schema_migrations where name = $1)`, concIndexFile).Scan(&recorded); err != nil || recorded {
			t.Fatalf("failed concurrent index observation still recorded version=%v: %v", recorded, err)
		}
		assertObserverRecorderAbsent(t, ctx, db)
	})
	t.Run("unexpected_nontransactional_target_fails", func(t *testing.T) {
		db := openTestStore(t)
		set, exp := setupIndexTables(t, db)
		delete(set, "migrations/"+txIndexFile)
		set["migrations/"+concIndexFile] = &fstest.MapFile{Data: []byte("-- pgmigrate:non-transactional\ncreate index concurrently if not exists observer_conc_index_v on observer_tx_index_table (v);")}
		_, err := runObservedGraphMigrationsWith(ctx, db, set, graphObserverOptions{expectations: exp})
		if err == nil || !strings.Contains(err.Error(), "locks observer_tx_index_table above ACCESS SHARE") {
			t.Fatalf("unexpected concurrent target returned %v, want target mismatch", err)
		}
		assertObserverRecorderAbsent(t, ctx, db)
	})
	t.Run("removed_nontransactional_target_fails", func(t *testing.T) {
		db := openTestStore(t)
		set, exp := setupIndexTables(t, db)
		delete(set, "migrations/"+txIndexFile)
		exp[concIndexFile] = graphMigrationExpectation{
			Name: concIndexFile, Mode: "nontransactional", Target: "observer_conc_index_table",
		}
		_, err := runObservedGraphMigrationsWith(ctx, db, set, graphObserverOptions{expectations: exp})
		if err == nil || !strings.Contains(err.Error(), "locks observer_conc_index_table above ACCESS SHARE") {
			t.Fatalf("removed concurrent target from allowed set returned %v, want refusal naming observer_conc_index_table", err)
		}
		assertObserverRecorderAbsent(t, ctx, db)
	})
	t.Run("omitted_ddl_command_end_trigger_fails_visit_inventory", func(t *testing.T) {
		db := openTestStore(t)
		set, exp := setupIndexTables(t, db)
		delete(set, "migrations/"+txIndexFile)
		observed, err := runObservedGraphMigrationsWith(ctx, db, set, graphObserverOptions{expectations: exp, omitIndexTrigger: true})
		if err == nil || !strings.Contains(err.Error(), "no event-time evidence for expected index target") {
			t.Fatalf("omitted ddl_command_end trigger returned %v, want missing target evidence refusal", err)
		}
		if _, visited := observed[concIndexFile]; visited {
			t.Fatalf("omitted ddl_command_end trigger still counted %s as visited", concIndexFile)
		}
		pending := fstest.MapFS{"migrations/" + concIndexFile: set["migrations/"+concIndexFile]}
		if visitErr := checkObservedVisits(pending, observed); visitErr == nil || !strings.Contains(visitErr.Error(), concIndexFile) {
			t.Fatalf("visit inventory after omitted trigger returned %v, want %s named", visitErr, concIndexFile)
		}
		assertObserverRecorderAbsent(t, ctx, db)
	})
	t.Run("missing_matrix_row_refuses_before_running", func(t *testing.T) {
		db := openTestStore(t)
		const unlisted = "20261217196099_unlisted_matrix.up.sql"
		set := migrationsThrough(t, latestVersion)
		set["migrations/"+unlisted] = &fstest.MapFile{Data: []byte(`select 1;`)}
		_, err := runObservedGraphMigrations(ctx, db, set)
		if err == nil || !strings.Contains(err.Error(), unlisted+" has no independent matrix row") {
			t.Fatalf("missing matrix row returned %v, want inventory refusal naming %s", err, unlisted)
		}
		var recorded bool
		if err := db.Pool.QueryRow(ctx, `select exists (select from schema_migrations where name = $1)`, unlisted).Scan(&recorded); err != nil || recorded {
			t.Fatalf("missing-matrix refusal still ran migration=%v: %v", recorded, err)
		}
	})
	t.Run("omitted_trigger_fk_and_do_body_tables_fail", func(t *testing.T) {
		for _, arm := range []struct {
			name, sql, want string
			allowed         []string
		}{
			{
				name:    "omitted_trigger_table",
				sql:     `insert into observer_side_src (id, parent_id) values (1, 1);`,
				allowed: []string{"observer_side_src", "observer_side_parent"},
				want:    "observer_side_trigger_target",
			},
			{
				name:    "omitted_foreign_key_table",
				sql:     `insert into observer_side_src (id, parent_id) values (1, 1);`,
				allowed: []string{"observer_side_src", "observer_side_trigger_target"},
				want:    "observer_side_parent",
			},
			{
				name:    "omitted_do_body_nongraph_table",
				sql:     `do $$ begin update observer_side_do_target set id = 1 where false; end $$;`,
				allowed: nil,
				want:    "observer_side_do_target",
			},
		} {
			t.Run(arm.name, func(t *testing.T) {
				db := openTestStore(t)
				if _, err := db.Pool.Exec(ctx, `
					create table observer_side_parent (id integer primary key);
					insert into observer_side_parent values (1);
					create table observer_side_trigger_target (id integer primary key);
					create table observer_side_do_target (id integer primary key);
					create table observer_side_src (id integer primary key, parent_id integer not null references observer_side_parent (id));
					create function observer_side_trig() returns trigger language plpgsql as $$
					begin insert into observer_side_trigger_target values (new.id); return new; end $$;
					create trigger observer_side_trig after insert on observer_side_src for each row execute function observer_side_trig()`); err != nil {
					t.Fatal(err)
				}
				const controlFile = "20261217196050_observer_side_control.up.sql"
				set := migrationsThrough(t, latestVersion)
				set["migrations/"+controlFile] = &fstest.MapFile{Data: []byte(arm.sql)}
				observed, err := runObservedGraphMigrationsWith(ctx, db, set, graphObserverOptions{
					expectations: map[string]graphMigrationExpectation{
						controlFile: {Name: controlFile, Mode: "transactional", Allowed: arm.allowed},
					},
				})
				if err != nil {
					t.Fatal(err)
				}
				if err := observed[controlFile].check(); err == nil || !strings.Contains(err.Error(), arm.want) {
					t.Fatalf("%s returned %v, want unexpected lock naming %s", arm.name, err, arm.want)
				}
			})
		}
	})
}
