package store

import (
	"maps"
	"slices"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/dbcompare"
)

func schemaInputs(changed, stored string) string {
	return `
		create table graph_nodes (kind text, id text, state text, attributes jsonb);
		create table graph_tuples (
			seq bigint generated always as identity, from_kind text, from_id text,
			kind text, to_kind text, to_id text, at timestamptz, asserted boolean, source_event bigint
		);
		create table artifact_versions (id integer primary key);
		create table text_trees (sum bytea);
		create table artifact_version_forms (version_id integer primary key, schema_version integer);
		do $$ begin
			if to_regrole('dispatch_reader') is null then create role dispatch_reader nologin; end if;
		exception when duplicate_object or unique_violation then null; end $$;
		insert into graph_nodes values
			('supertag', 'callout', 'live', '{"block_type":true,"version":25}'),
			('attribute', 'callout/kind', 'live', '{"name":"kind","default":"note"}');
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, asserted, source_event)
			values ('attribute', 'callout/kind', 'attribute_of', 'supertag', 'callout', ` + changed + `, true, 0);
		insert into artifact_version_forms values (1, 25);
		` + stored
}

// The baseline says which schema a database's unstamped trees belong to, so the migration records
// the schema that this database holds when it runs there. A schema change merged later under a
// lower version runs after the snapshot on a deployed database, whose earlier trees were stored
// before that change, and before it on a fresh one, which had stored no tree by then. Their
// baselines then differ, as they should: each is correct for its own database. The control, a late
// migration that leaves the schema graph alone, shows that the order by itself changes no row.
func TestALateSchemaChangeDividesTheDeploymentSnapshotByApplyOrder(t *testing.T) {
	t.Parallel()
	const (
		inputs   = "20261231195458_schema_inputs.up.sql"
		late     = "20261231195459_merged_late.up.sql"
		snapshot = "20270101085700_block_schema_baseline.up.sql"
	)
	merged := fstest.MapFS{
		inputs:   {Data: []byte(schemaInputs("'2026-01-01 00:00Z'", ""))},
		snapshot: {Data: []byte(readMigrationText(t, snapshot))},
	}
	version := func(name string) int { return int(oooVersion(t, name)) }
	deployedOrder := []int{version(inputs), version(snapshot), version(late)}
	freshOrder := []int{version(inputs), version(late), version(snapshot)}

	type defaults struct {
		captured, current string
		baselines, forms  int
	}
	for _, tc := range []struct {
		name, lateSQL   string
		deployed, fresh defaults
		differ          []string
	}{
		{
			name: "a late schema change",
			lateSQL: `update graph_nodes set attributes = attributes || '{"default":"warning"}'
				where kind = 'attribute' and id = 'callout/kind'`,
			deployed: defaults{captured: "note", current: "warning", baselines: 1, forms: 1},
			fresh:    defaults{captured: "warning", current: "warning", baselines: 1, forms: 1},
			differ:   []string{"block_schema_baseline"},
		},
		{
			name:     "control: a late change outside the schema graph",
			lateSQL:  `update artifact_version_forms set schema_version = schema_version + 1`,
			deployed: defaults{captured: "note", current: "note", baselines: 1, forms: 1},
			fresh:    defaults{captured: "note", current: "note", baselines: 1, forms: 1},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			withLate := maps.Clone(merged)
			withLate[late] = &fstest.MapFile{Data: []byte(tc.lateSQL)}
			migrate := func(database *Store, set fstest.MapFS) []int {
				t.Helper()
				applied, err := database.MigrateVersions(ctx, set, nil)
				if err != nil {
					t.Fatal(err)
				}
				return applied
			}
			deployed, fresh := openEmptyTestStore(t), openEmptyTestStore(t)
			deployedRan := migrate(deployed, merged)
			deployedRan = append(deployedRan, migrate(deployed, withLate)...)
			freshRan := migrate(fresh, withLate)
			if !slices.Equal(deployedRan, deployedOrder) || !slices.Equal(freshRan, freshOrder) {
				t.Fatalf("the runner applied %v on the deployed database and %v on the fresh one, want %v and %v, which reorder %s and %s",
					deployedRan, freshRan, deployedOrder, freshOrder, late, snapshot)
			}

			contents := func(database *Store) map[string]string {
				t.Helper()
				listed, err := database.Pool.Query(ctx, `select tablename::text from pg_tables
					where schemaname = 'public' and tablename <> $1`, versionTable)
				if err != nil {
					t.Fatal(err)
				}
				tables, err := pgx.CollectRows(listed, pgx.RowTo[string])
				if err != nil {
					t.Fatal(err)
				}
				rows := make(map[string]string, len(tables))
				for _, table := range tables {
					var text string
					if err := database.Pool.QueryRow(ctx, `select coalesce(string_agg(r::text, E'\n' order by r::text), '')
						from `+pgx.Identifier{table}.Sanitize()+` r`).Scan(&text); err != nil {
						t.Fatalf("read the rows of %s: %v", table, err)
					}
					rows[table] = text
				}
				return rows
			}
			deployedRows, freshRows := contents(deployed), contents(fresh)
			var differ []string
			for _, table := range slices.Sorted(maps.Keys(deployedRows)) {
				if deployedRows[table] != freshRows[table] {
					differ = append(differ, table)
					t.Logf("%s and %s leave different rows in %s, which is correct only in block_schema_baseline and only where the databases held different schemas when it was captured\ndeployed: %s\nfresh: %s",
						late, snapshot, table, deployedRows[table], freshRows[table])
				}
			}
			if !slices.Equal(differ, tc.differ) {
				t.Errorf("the two orders of %s and %s leave different rows in the tables %q, want exactly %q, where each database correctly keeps the schema it held itself", late, snapshot, differ, tc.differ)
			}

			for _, order := range []struct {
				name     string
				database *Store
				want     defaults
			}{{"deployed", deployed, tc.deployed}, {"fresh", fresh, tc.fresh}} {
				var got defaults
				if err := order.database.Pool.QueryRow(ctx, `select
					(select s.snapshot::jsonb -> 'attributes' -> 0 -> 'attributes' ->> 'default' from block_schema_baseline s where s.singleton),
					(select attributes ->> 'default' from graph_nodes where kind = 'attribute' and id = 'callout/kind'),
					(select count(*) from block_schema_baseline), (select count(*) from artifact_version_forms)`).Scan(
					&got.captured, &got.current, &got.baselines, &got.forms); err != nil {
					t.Fatalf("read the callout defaults of the %s database: %v", order.name, err)
				}
				if got != order.want {
					t.Errorf("the %s database holds %+v, want %+v, whose captured default is the one this database held when the snapshot migration ran", order.name, got, order.want)
				}
			}

			if diff := dbcompare.SchemaDiff(schemaDump(t, deployed.Pool.Config().ConnString()), schemaDump(t, fresh.Pool.Config().ConnString())); diff != "" {
				t.Errorf("the two orders of %s and %s leave different schemas, the deployed database's (-) against the fresh one's (+):\n%s", late, snapshot, diff)
			}
		})
	}
}

func TestADeploymentNamesNoSchemaWhereItsOwnDeployChangedIt(t *testing.T) {
	t.Parallel()
	const (
		inputs   = "20261231195458_schema_inputs.up.sql"
		snapshot = "20270101085700_block_schema_baseline.up.sql"
		version  = `insert into artifact_versions values (1)`
	)
	for _, tc := range []struct {
		name, changed, stored string
		named                 bool
	}{
		{name: "a schema that an earlier deploy changed", changed: "now() - interval '2 hours'", stored: version, named: true},
		{name: "a schema that this deploy changed, beside a stored version", changed: "now()", stored: version},
		{name: "a schema that this deploy changed, beside a stored tree", changed: "now()", stored: `insert into text_trees values ('a')`},
		{name: "a new database, which this deploy gave its schema", changed: "now()", named: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			database := openEmptyTestStore(t)
			if _, err := database.MigrateVersions(t.Context(), fstest.MapFS{
				inputs:   {Data: []byte(schemaInputs(tc.changed, tc.stored))},
				snapshot: {Data: []byte(readMigrationText(t, snapshot))},
			}, nil); err != nil {
				t.Fatal(err)
			}
			var named bool
			if err := database.Pool.QueryRow(t.Context(), `select snapshot is not null from block_schema_baseline`).Scan(&named); err != nil {
				t.Fatal(err)
			}
			if named != tc.named {
				t.Errorf("the deployment names a schema: %v, want %v", named, tc.named)
			}
		})
	}
}
