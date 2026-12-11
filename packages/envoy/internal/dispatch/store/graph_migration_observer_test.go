package store

import (
	"context"
	"fmt"
	"io/fs"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// This is a test observer, not an applier or a deployment admission check. Store.MigrateSet runs
// every migration in its real execution mode. The hooks read the applying backend after its SQL
// and before its version record/commit. The expected graph tables are this independent matrix,
// not the graph SQL reader's output. Ordinary statements use main's retained touch/first-lock
// reading. As in the former audit, tables created by this migration do not count, a foreign-key
// reach is allowed but not required, and an untaken DO branch is not required to hold a lock.
var graphFixtureLockOperations = map[string][]string{
	"20261211190000_direct.up.sql":        {"open", "gates", "append", "close"},
	"20261211190001_zero.up.sql":          {"open", "gates", "close"},
	"20261211190002_document_free.up.sql": {"open", "append", "close"},
}

var graphOperationTables = map[string][]string{
	"open":   {"graph_transactions", "graph_node_heads"},
	"gates":  {"graph_document_gates"},
	"append": {"graph_tuples"},
	"close":  {"graph_commit_positions", "graph_tuple_transactions", "graph_relation_heads", "graph_value_heads", "graph_node_heads"},
}

var (
	graphObserverDo     = regexp.MustCompile(`(?i)^do(?:\s|\$)`)
	graphObserverUpsert = regexp.MustCompile(`(?is)\bon\s+conflict\b.*?\bdo\s+update\b`)
)

const (
	graphObserverInsertRows = 1 << iota
	graphObserverUpdateRows
	graphObserverDeleteRows
	graphObserverTruncateRows
	graphObserverDropTable
)

type graphMigrationObservation struct {
	name                        string
	allowed, required           map[string]bool
	locked                      map[string][]string // every mode, including ACCESS SHARE, for document-free assertions
	identities                  []graphMigrationIdentity
	nodes, tuples, heads, gates []string
	publications                int
}

type graphMigrationIdentity struct {
	Kind, Service, Discovery string
}

func (o graphMigrationObservation) checkIdentity() error {
	if len(o.identities) > 1 {
		return fmt.Errorf("migration %s opened %d graph identities, want at most one", o.name, len(o.identities))
	}
	for _, identity := range o.identities {
		if identity != (graphMigrationIdentity{"migration", "migration:" + o.name, "noted"}) {
			return fmt.Errorf("migration %s recorded graph identity %+v, want its runner-supplied filename", o.name, identity)
		}
	}
	return nil
}

func (o graphMigrationObservation) check() error {
	if err := o.checkIdentity(); err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(o.locked)) {
		if !o.allowed[name] && slices.ContainsFunc(o.locked[name], func(mode string) bool { return mode != "AccessShareLock" }) {
			return fmt.Errorf("migration %s locks %s above ACCESS SHARE in %v, outside its operation/table matrix", o.name, name, o.locked[name])
		}
	}
	for _, name := range slices.Sorted(maps.Keys(o.required)) {
		if len(o.locked[name]) == 0 {
			return fmt.Errorf("migration %s names %s in its operation/table matrix but takes no lock on it", o.name, name)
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

func runObservedGraphMigrations(ctx context.Context, db *Store, set fs.FS) (map[string]graphMigrationObservation, error) {
	observed := map[string]graphMigrationObservation{}
	var before map[uint32]string
	var next graphMigrationObservation
	priorBefore, priorAfter := db.beforeMigrationStatement, db.afterMigrationStatement
	defer func() {
		db.beforeMigrationStatement, db.afterMigrationStatement = priorBefore, priorAfter
		// A failed nontransactional statement may not reach its after hook. These event triggers
		// are local to this isolated test database, never a shared database or a production store.
		_, _ = db.Pool.Exec(context.WithoutCancel(ctx), `drop event trigger if exists graph_migration_observe_index; drop event trigger if exists graph_migration_observe_drop`)
	}()
	db.beforeMigrationStatement = func(ctx context.Context, m pgmigrate.Migration, conn *pgx.Conn) error {
		var err error
		before, err = graphObserverTables(ctx, conn)
		if err != nil {
			return err
		}
		next = graphMigrationObservation{name: m.Name, allowed: map[string]bool{}, required: map[string]bool{}, locked: map[string][]string{}}
		for _, name := range pgmigrate.TouchedTables(m.SQL) {
			next.allowed[name] = true
		}
		// The runner may also lock an index's table or the table a dropped foreign key
		// references. Resolve those names before the migration can rename or drop the objects.
		first, err := pgmigrate.FirstLockTables(ctx, conn, m.SQL)
		if err != nil {
			return err
		}
		for _, table := range first {
			next.allowed[before[table.OID]] = true
		}
		for _, statement := range pgmigrate.Statements(m.SQL) {
			if graphObserverDo.MatchString(statement) {
				continue
			}
			for _, name := range pgmigrate.TouchedTables(statement) {
				next.required[name] = true
			}
			first, err := pgmigrate.FirstLockTables(ctx, conn, statement)
			if err != nil {
				return err
			}
			for _, table := range first {
				next.required[before[table.OID]] = true
			}
		}
		for _, operation := range graphFixtureLockOperations[m.Name] {
			for _, table := range graphOperationTables[operation] {
				next.allowed[table], next.required[table] = true, true
			}
		}
		if err := graphObserverForeignKeys(ctx, conn, m.SQL, next.allowed); err != nil {
			return err
		}
		existed := map[string]bool{}
		for _, name := range before {
			existed[name] = true
		}
		for name := range next.required {
			if !existed[name] {
				delete(next.required, name)
			}
		}
		if m.NonTransactional {
			// Concurrent builds release table locks before returning; record their catalog
			// target at ddl_command_end instead. A concurrent drop's final transaction still
			// holds its table lock when sql_drop fires. Do not describe a build target as a
			// lock observed after the statement returned.
			_, err = conn.Exec(ctx, `create temp table graph_migration_observed_locks (relation oid, mode text);
				create function pg_temp.graph_migration_observe_index() returns event_trigger language plpgsql as $body$
				begin insert into graph_migration_observed_locks
					select i.indrelid, 'IndexTarget' from pg_event_trigger_ddl_commands() d
					join pg_index i on i.indexrelid = d.objid where d.classid = 'pg_class'::regclass;
				end $body$;
				create event trigger graph_migration_observe_index on ddl_command_end when tag in ('CREATE INDEX') execute function pg_temp.graph_migration_observe_index();
				create function pg_temp.graph_migration_observe_drop() returns event_trigger language plpgsql as $body$
				begin insert into graph_migration_observed_locks
					select l.relation, l.mode from pg_locks l where l.pid = pg_backend_pid()
					and l.locktype = 'relation' and l.granted
					and l.database = (select oid from pg_database where datname = current_database());
				end $body$;
				create event trigger graph_migration_observe_drop on sql_drop when tag in ('DROP INDEX') execute function pg_temp.graph_migration_observe_drop()`)
			return err
		}
		if priorBefore != nil {
			return priorBefore(ctx, m, conn)
		}
		return nil
	}
	db.afterMigrationStatement = func(ctx context.Context, m pgmigrate.Migration, conn *pgx.Conn) error {
		query := `select distinct coalesce(i.indrelid, l.relation), l.mode
			from pg_locks l left join pg_index i on i.indexrelid = l.relation
			where l.pid = pg_backend_pid() and l.locktype = 'relation' and l.granted
			and l.database = (select oid from pg_database where datname = current_database()) order by 1, 2`
		if m.NonTransactional {
			query = `select distinct relation, mode from graph_migration_observed_locks order by 1, 2`
		}
		rows, err := conn.Query(ctx, query)
		if err != nil {
			return err
		}
		var oid uint32
		var mode string
		if _, err := pgx.ForEachRow(rows, []any{&oid, &mode}, func() error {
			if name, existed := before[oid]; existed && name != versionTable {
				next.locked[name] = append(next.locked[name], mode)
			}
			return nil
		}); err != nil {
			return err
		}
		if m.NonTransactional {
			if _, err := conn.Exec(ctx, `drop event trigger graph_migration_observe_index; drop event trigger graph_migration_observe_drop`); err != nil {
				return err
			}
		} else {
			var exists bool
			if err := conn.QueryRow(ctx, `select to_regclass('public.graph_transactions') is not null`).Scan(&exists); err != nil {
				return err
			}
			if exists {
				rows, err := conn.Query(ctx, `select writer_kind, service, discovery from graph_transactions where xid = pg_current_xact_id()`)
				if err != nil {
					return err
				}
				next.identities, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (graphMigrationIdentity, error) {
					var identity graphMigrationIdentity
					err := row.Scan(&identity.Kind, &identity.Service, &identity.Discovery)
					return identity, err
				})
				if err != nil {
					return err
				}
				// The filename here is supplied by Store.MigrateSet, independently of the
				// marker and writer JSON in the migration's SQL. A joint spoof rolls back.
				if err := next.checkIdentity(); err != nil {
					return err
				}
				if len(next.identities) != 0 {
					if err := next.readEffects(ctx, conn); err != nil {
						return err
					}
				}
			}
		}
		observed[m.Name] = next
		if priorAfter != nil {
			return priorAfter(ctx, m, conn)
		}
		return nil
	}
	err := db.MigrateSet(ctx, set)
	return observed, err
}

func graphObserverTables(ctx context.Context, conn *pgx.Conn) (map[uint32]string, error) {
	rows, err := conn.Query(ctx, `select oid, relname from pg_class where relnamespace = 'public'::regnamespace and relkind in ('r', 'p')`)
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

// These operation patterns classify only names main's lexer-backed TouchedTables already read.
// They supply the independent matrix's foreign-key edges, not a SQL admission rule. Function
// bodies and string-only names cannot add a root table to the matrix.
var graphObserverWritePatterns = []struct {
	pattern *regexp.Regexp
	write   uint8
}{
	{regexp.MustCompile(`(?is)\binsert\s+into\s+([\w."]+)`), graphObserverInsertRows},
	{regexp.MustCompile(`(?is)\bupdate\s+(?:only\s+)?([\w."]+)(?:\s+(?:as\s+)?[\w"]+)?\s+set\b`), graphObserverUpdateRows},
	{regexp.MustCompile(`(?is)\bdelete\s+from\s+(?:only\s+)?([\w."]+)`), graphObserverDeleteRows},
	{regexp.MustCompile(`(?is)\btruncate\s+(?:table\s+)?(?:only\s+)?([\w."]+(?:\s*,\s*[\w."]+)*)`), graphObserverTruncateRows},
	{regexp.MustCompile(`(?is)\bdrop\s+table\s+(?:if\s+exists\s+)?([\w."]+(?:\s*,\s*[\w."]+)*)`), graphObserverDropTable},
}

func graphObserverForeignKeys(ctx context.Context, conn *pgx.Conn, sql string, allowed map[string]bool) error {
	writes := map[string]uint8{}
	for _, statement := range pgmigrate.Statements(sql) {
		named := pgmigrate.TouchedTables(statement)
		if len(named) == 0 {
			continue
		}
		code := pgmigrate.WithoutComments(statement)
		for _, form := range graphObserverWritePatterns {
			for _, match := range form.pattern.FindAllStringSubmatch(code, -1) {
				for _, raw := range strings.Split(match[1], ",") {
					name := strings.TrimPrefix(strings.ToLower(strings.Trim(strings.TrimSpace(raw), `"`)), "public.")
					if slices.Contains(named, name) {
						writes[name] |= form.write
						if form.write == graphObserverInsertRows && graphObserverUpsert.MatchString(code) {
							writes[name] |= graphObserverUpdateRows
						}
					}
				}
			}
		}
	}
	if len(writes) == 0 {
		return nil
	}
	type key struct{ from, to, onDelete string }
	rows, err := conn.Query(ctx, `select conrelid::regclass::text, confrelid::regclass::text, confdeltype::text from pg_constraint where contype = 'f' order by 1, 2, conname`)
	if err != nil {
		return err
	}
	keys, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (key, error) {
		var k key
		err := row.Scan(&k.from, &k.to, &k.onDelete)
		k.from, k.to = strings.TrimPrefix(k.from, "public."), strings.TrimPrefix(k.to, "public.")
		return k, err
	})
	if err != nil {
		return err
	}
	type removal struct {
		table     string
		truncates bool
	}
	var removals []removal
	for name, write := range writes {
		for _, k := range keys {
			if write&(graphObserverInsertRows|graphObserverUpdateRows|graphObserverDropTable) != 0 && k.from == name {
				allowed[k.to] = true
			}
			if write&graphObserverUpdateRows != 0 && k.to == name {
				allowed[k.from] = true
			}
		}
		if write&graphObserverDeleteRows != 0 {
			removals = append(removals, removal{table: name})
		}
		if write&graphObserverTruncateRows != 0 {
			removals = append(removals, removal{table: name, truncates: true})
		}
	}
	done := map[removal]bool{}
	for len(removals) != 0 {
		r := removals[0]
		removals = removals[1:]
		if done[r] {
			continue
		}
		done[r] = true
		for _, k := range keys {
			if k.to == r.table {
				allowed[k.from] = true
				if r.truncates || k.onDelete == "c" {
					removals = append(removals, removal{table: k.from, truncates: r.truncates})
				}
			}
		}
	}
	return nil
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
	const file = "20261211190002_document_free.up.sql"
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
	const file = "20261211190002_document_free.up.sql"
	set := graphMigrationSet(t, "testdata/graph_migration", file).(fstest.MapFS)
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
	const file = "20261211195000_observer_control.up.sql"
	set := graphMigrationSet(t, "testdata/graph_migration", "20261211190001_zero.up.sql").(fstest.MapFS)
	delete(set, "migrations/20261211190001_zero.up.sql")
	set["migrations/"+file] = &fstest.MapFile{Data: []byte(`select graph_observer_hidden_write()`)}
	observed := observeGraphMigrations(t, ctx, db, set)
	if err := observed[file].check(); err == nil || !strings.Contains(err.Error(), "graph_observer_unexpected") {
		t.Fatalf("unexpected zero-row write was not detected: %v", err)
	}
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
	const file = "20261211190002_document_free.up.sql"
	observed := observeGraphMigrations(t, ctx, db, graphMigrationSet(t, "testdata/graph_migration", file))
	o, ok := observed[file]
	if !ok || len(o.locked["graph_document_gates"]) == 0 {
		t.Fatalf("the open without its guard did not expose a gate lock: observed=%v locks=%v", ok, o.locked)
	}
	if err := o.check(); err == nil || !strings.Contains(err.Error(), "graph_document_gates") {
		t.Fatalf("unconditional gate lock was not detected: %v", err)
	}
}
