package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store/graphmigrationtest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// This observer proves executed paths, not every branch and not deployment admission.
// Transactional observations run after the real version insert and before commit. Concurrent
// index evidence is its event-time catalog target/drop-session locks, not post-statement locks.
// Only ordinary/partitioned current_schema() tables whose OIDs existed before the file take
// part in the historical two-sided assertion. A lock on an index counts as its table's, except on
// an index the file itself created, which is that index's own. All other relation locks remain
// separate evidence.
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
	serverMajor, trackCounts    string
	// graphSafetyOnly marks a file below the foundation with no matrix row: the observer refuses
	// only a lock above ACCESS SHARE on a graph or protocol table (graphmigrationtest.GraphTable), but for
	// schemaLocks, the locks of the file's rowless DDL on a graph data table (graphSchemaLocks),
	// and a removed index of a graph data table: graphIndexes and graphIndexesAfter name each index
	// of graph_nodes and graph_tuples, with its table, before the file and after it.
	graphSafetyOnly                 bool
	schemaLocks                     map[string][]string
	graphIndexes, graphIndexesAfter map[string]string
}

// graphSchemaFormLocks is each lock the observer records on a graph data table for a form of DDL
// the reader reads as schema there (graphmigrationtest.GraphSchemaForms): ACCESS EXCLUSIVE for row security,
// a policy and an added column; SHARE ROW EXCLUSIVE for a trigger; SHARE for an index, whose own
// ACCESS EXCLUSIVE on the new index is not its table's (readLocks); and a concurrent build's
// IndexTarget row. A transactional form the runner's touch reading names, by ALTER TABLE, CREATE
// INDEX or CREATE TRIGGER, also gets the runner's first lock, SHARE UPDATE EXCLUSIVE
// (pgmigrate.FirstLockTables). None is ROW EXCLUSIVE, the lock of a row write, and the index form
// admits no ACCESS EXCLUSIVE, the lock DROP INDEX takes on its table.
var graphSchemaFormLocks = map[graphmigrationtest.GraphSchemaKind][]string{
	graphmigrationtest.GraphSchemaRowSecurity:     {"AccessExclusiveLock", "ShareUpdateExclusiveLock"},
	graphmigrationtest.GraphSchemaPolicy:          {"AccessExclusiveLock"},
	graphmigrationtest.GraphSchemaColumn:          {"AccessExclusiveLock", "ShareUpdateExclusiveLock"},
	graphmigrationtest.GraphSchemaTrigger:         {"ShareRowExclusiveLock", "ShareUpdateExclusiveLock"},
	graphmigrationtest.GraphSchemaIndex:           {"ShareLock", "ShareUpdateExclusiveLock"},
	graphmigrationtest.GraphSchemaConcurrentIndex: {"IndexTarget"},
}

// graphSchemaLocks maps each graph data table to the locks of m's rowless DDL on it.
func graphSchemaLocks(m pgmigrate.Migration) map[string][]string {
	locks := map[string][]string{}
	for _, form := range graphmigrationtest.GraphSchemaForms(m) {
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
	for _, name := range slices.Sorted(maps.Keys(o.graphIndexes)) {
		if _, kept := o.graphIndexesAfter[name]; o.graphSafetyOnly && !kept {
			return fmt.Errorf("migration %s has no matrix row and removes index %s of graph table %s: keep the index, or give the file a row in %s (README.md, \"A later migration's matrix row\")", o.name, name, o.graphIndexes[name], graphMatrixDir)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(o.locked)) {
		if o.graphSafetyOnly {
			if graphmigrationtest.GraphTable(name) && slices.ContainsFunc(o.locked[name], func(mode string) bool {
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
	var beforeIndexes map[uint32]graphObserverIndex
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
		beforeIndexes, err = graphObserverIndexes(ctx, conn)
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
			next.graphIndexes = graphDataIndexes(beforeIndexes)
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
		if err := conn.QueryRow(ctx, `select (current_setting('server_version_num')::integer / 10000)::text, current_setting('track_counts')`).Scan(&next.serverMajor, &next.trackCounts); err != nil {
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
		if err := next.readLocks(ctx, conn, before, beforeIndexes, false); err != nil {
			return err
		}
		if err := next.readGraphIndexesAfter(ctx, conn); err != nil {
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
		if err := next.readLocks(ctx, conn, before, beforeIndexes, true); err != nil {
			return err
		}
		if err := next.readGraphIndexesAfter(ctx, conn); err != nil {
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
	// Observe the deployed, file-by-file path even on an empty test database. Select
	// only the first ordinary migration before selecting the entire set; its real
	// version record makes the runner record the baseline without executing its dump.
	files, err := fs.Sub(set, "migrations")
	if err != nil {
		return observed, err
	}
	migrations, err := pgmigrate.Load(files, ".")
	if err != nil {
		return observed, err
	}
	if slices.ContainsFunc(migrations, func(m pgmigrate.Migration) bool { return m.Baseline != nil }) {
		first := slices.IndexFunc(migrations, func(m pgmigrate.Migration) bool { return m.Baseline == nil })
		if first < 0 {
			return observed, errors.New("graph observer needs an ordinary migration before the baseline")
		}
		if err = db.MigrateVersions(ctx, files, []int{migrations[first].Version}); err != nil {
			return observed, err
		}
	}
	err = db.MigrateVersions(ctx, files, nil)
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

// graphObserverIndex is an index of an ordinary or partitioned current_schema() table: its name
// and its table's.
type graphObserverIndex struct {
	Name, Table string
}

func graphObserverIndexes(ctx context.Context, conn *pgx.Conn) (map[uint32]graphObserverIndex, error) {
	rows, err := conn.Query(ctx, `select i.indexrelid, c.relname, t.relname from pg_index i
		join pg_class c on c.oid = i.indexrelid join pg_class t on t.oid = i.indrelid
		where t.relnamespace = current_schema()::regnamespace and t.relkind in ('r', 'p')`)
	if err != nil {
		return nil, err
	}
	indexes := map[uint32]graphObserverIndex{}
	var oid uint32
	var index graphObserverIndex
	_, err = pgx.ForEachRow(rows, []any{&oid, &index.Name, &index.Table}, func() error {
		indexes[oid] = index
		return nil
	})
	return indexes, err
}

// graphDataIndexes names each index of graph_nodes and graph_tuples among indexes, with its table.
func graphDataIndexes(indexes map[uint32]graphObserverIndex) map[string]string {
	names := map[string]string{}
	for _, index := range indexes {
		if index.Table == "graph_nodes" || index.Table == "graph_tuples" {
			names[index.Name] = index.Table
		}
	}
	return names
}

// readGraphIndexesAfter names, for a file with no matrix row, each index of graph_nodes and
// graph_tuples once the file has run, read on its runner's connection, so check refuses one the
// file removed.
func (o *graphMigrationObservation) readGraphIndexesAfter(ctx context.Context, conn *pgx.Conn) error {
	if !o.graphSafetyOnly {
		return nil
	}
	indexes, err := graphObserverIndexes(ctx, conn)
	o.graphIndexesAfter = graphDataIndexes(indexes)
	return err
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

// readLocks reads the file's relation locks into o. graphObserverLiveLocks reads a lock on an index
// as its table's; a lock on an index not among beforeIndexes, one the file itself created, such as
// a new index's own ACCESS EXCLUSIVE, stays the index's, so it is no lock on the table.
func (o *graphMigrationObservation) readLocks(ctx context.Context, conn *pgx.Conn, before map[uint32]string, beforeIndexes map[uint32]graphObserverIndex, nonTransactional bool) error {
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
		if _, existed := beforeIndexes[oid]; oid != tableOID && !existed {
			tableOID = oid
		}
		if name, existed := before[tableOID]; existed && lock.Granted {
			o.locked[name] = append(o.locked[name], lock.Mode)
		} else {
			o.otherLocks = append(o.otherLocks, lock)
		}
		return nil
	})
	return err
}
