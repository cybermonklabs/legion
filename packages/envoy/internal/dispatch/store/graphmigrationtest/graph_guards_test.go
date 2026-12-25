package graphmigrationtest

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func unlistedWriterMessage(file string, foundation int, reasons ...string) string {
	return fmt.Sprintf("unlisted migration %s predates the graph transaction protocol and writes a graph or protocol table (%s); give it a version after foundation %d and the protocol", file, strings.Join(reasons, "; "), foundation)
}

func unlistedWriter(refusals []string, file string) bool {
	return len(refusals) == 1 && strings.HasPrefix(refusals[0], "unlisted migration "+file+" predates the graph transaction protocol and writes a graph or protocol table (") &&
		strings.Contains(refusals[0], "); ")
}

const (
	guardFoundation = 100
	guardBeforeFile = "99_guard.up.sql"
	guardAfterFile  = "101_guard.up.sql"
)

func guardRefusals(sql string) (below, above []string) {
	below = GraphMigrationRefusals(pgmigrate.Migration{Version: guardFoundation - 1, Name: guardBeforeFile, SQL: sql}, guardFoundation, false, nil)
	above = GraphMigrationRefusals(pgmigrate.Migration{Version: guardFoundation + 1, Name: guardAfterFile, SQL: sql}, guardFoundation, false, nil)
	return below, above
}

func TestAnUnlistedWritersRefusalNamesOnlyWhatMakesItAGraphWriter(t *testing.T) {
	t.Parallel()
	const ddl = "alter table graph_nodes add column owner text;\n"
	below, _ := guardRefusals(ddl + "insert into graph_nodes (kind, id) values ('person', 'p');")
	want := []string{unlistedWriterMessage(guardBeforeFile, guardFoundation, "statement 2 writes graph_nodes outside the graph transaction protocol")}
	if !slices.Equal(below, want) {
		t.Fatalf("refusals = %q; want %q", below, want)
	}
	if below, _ := guardRefusals(ddl); len(below) != 0 {
		t.Fatalf("control: the rowless DDL alone below the foundation: refusals = %q; want none", below)
	}
}

func TestTheGraphReaderRefusesTheRemovalOfAGraphDataIndex(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ sql, index, table string }{
		{"drop index graph_tuples_once;", "graph_tuples_once", "graph_tuples"},
		{"drop index graph_tuples_current_in;", "graph_tuples_current_in", "graph_tuples"},
		{"drop index concurrently if exists public.graph_nodes_hidden;", "graph_nodes_hidden", "graph_nodes"},
	} {
		want := "statement 1: S3: an index of a graph data table may not be removed: " + tc.index + " on " + tc.table
		below, above := guardRefusals(tc.sql)
		if !slices.Contains(below, want) || !slices.Contains(above, want) {
			t.Errorf("%q: refusals below the foundation %q, above it %q; want each to hold %q", tc.sql, below, above, want)
		}
	}
	for _, sql := range []string{"drop index issues_search_idx;", "drop index other.graph_tuples_once;"} {
		if below, above := guardRefusals(sql); len(below) != 0 || len(above) != 0 {
			t.Errorf("control %q: refusals below the foundation %q, above it %q; want none", sql, below, above)
		}
	}
}

// A GRANT of USAGE on schema public adds access and takes none from the migration file helper, so
// it is no graph write: the row-security pull requests grant it to their roles (#9974's
// 20261216193500_dispatch_app_role, #9824's 20261216054103). A REVOKE on schema public, and a GRANT
// that includes CREATE on it, which would let another role create objects under the helper's
// names, stay refused, below the foundation with no receipt and above it.
func TestTheGraphReaderAdmitsAGrantOfUsageOnSchemaPublicAlone(t *testing.T) {
	t.Parallel()
	const why = "GRANT or REVOKE on schema public can change access to the migration file helper"
	for _, tc := range []struct {
		name, sql string
		refused   bool
	}{
		{"a role and its USAGE", "create role accept_reader nologin;\ngrant usage on schema public to accept_reader;\n", false},
		{"USAGE to two roles", "grant usage on schema public to reader_one, reader_two;", false},
		{"REVOKE of USAGE", "revoke usage on schema public from public;", true},
		{"GRANT of CREATE", "grant create on schema public to reader_one;", true},
		{"GRANT of USAGE and CREATE", "grant usage, create on schema public to reader_one;", true},
		{"GRANT of ALL", "grant all on schema public to reader_one;", true},
	} {
		below, above := guardRefusals(tc.sql)
		if !tc.refused {
			if len(below) != 0 || len(above) != 0 {
				t.Errorf("%s: refusals below=%q above=%q; want none", tc.name, below, above)
			}
			continue
		}
		if !slices.ContainsFunc(above, func(refusal string) bool { return strings.HasSuffix(refusal, why) }) {
			t.Errorf("%s: refusals above=%q; want %q", tc.name, above, why)
		}
		if len(below) == 0 {
			t.Errorf("%s: a file below the foundation was admitted; want it refused", tc.name)
		}
	}
}

// CREATE INDEX on graph_nodes or graph_tuples is graph-table DDL in a graph-writing file, which S3
// refuses there as it refuses the other graph-table DDL; the same file without the index is
// admitted, and the index alone in a file that writes no graph data is schema.
func TestAGraphWritingFileRefusesCreateIndexOnAGraphTable(t *testing.T) {
	t.Parallel()
	const file = "20261211120000_graph_fixture.up.sql"
	const open = `select graph_tx_open('{"kind":"migration","service":"migration:` + file + `"}'::jsonb, '{d}'::text[], '{exclusive}'::text[], '{artifact,block}'::text[], '{d,d#b}'::text[]);
select graph_tx_append_tuples('{block}'::text[], '{d#b}'::text[], '{text}'::text[], '{value}'::text[], '{hello}'::text[], '{true}'::boolean[]);
`
	const seal = `select graph_tx_seal(); set constraints graph_transactions_close immediate;`
	const index = "create index graph_tuples_probe on graph_tuples (seq);\n"
	read := func(sql string) []string {
		return GraphMigrationRefusals(pgmigrate.Migration{Version: 20261211120000, Name: file, SQL: sql}, 20261210183000, false, nil)
	}
	if got := read(graphProtocolMarker + open + seal); len(got) != 0 {
		t.Fatalf("control: the graph-writing file without the index: refusals=%q; want none", got)
	}
	want := "statement 4: S3: graph/protocol table DDL is forbidden: graph_tuples"
	if got := read(graphProtocolMarker + open + index + seal); !slices.Contains(got, want) {
		t.Errorf("the graph-writing file with CREATE INDEX on graph_tuples: refusals=%q; want %q", got, want)
	}
	if below, above := guardRefusals(strings.TrimSpace(index)); len(below) != 0 || len(above) != 0 {
		t.Errorf("control: the index alone: refusals below=%q above=%q; want none", below, above)
	}
}

// CREATE INDEX on a protocol table is protocol-table DDL: a file above the foundation is refused by
// the S3 rule, not only for a missing matrix row, and a file below the foundation with no receipt is
// refused by name with that rule and table, told it is forbidden in any version (acceptance F4 and
// N1). The control is the same index on a table the protocol does not own.
func TestTheGraphReaderRefusesAnIndexOnAProtocolTable(t *testing.T) {
	t.Parallel()
	const s3 = "statement 1: S3: graph/protocol table DDL is forbidden: graph_transactions"
	const unlisted = "unlisted migration " + guardBeforeFile + " predates the graph transaction protocol and writes a graph or protocol table (" + s3 + "); protocol-table DDL is forbidden in any version"
	below, above := guardRefusals("create index graph_transactions_opened_at on graph_transactions (opened_at);")
	if !slices.Contains(below, unlisted) || !slices.Contains(above, s3) {
		t.Errorf("an index on graph_transactions: refusals below=%q above=%q; want %q below and %q above", below, above, unlisted, s3)
	}
	if below, above := guardRefusals("create index issues_created_at on issues (created_at);"); len(below) != 0 || len(above) != 0 {
		t.Errorf("control: an index on issues: refusals below=%q above=%q; want none", below, above)
	}
}

func TestTheGraphReaderNamesAndGuardsWriteTargets(t *testing.T) {
	t.Parallel()
	const markerRequired = "first statement must set the migration file marker to its own file with true"
	const framingRequired = "graph-writing migration requires marker, open, seal and final close firing"
	const rawTupleWrite = "statement 1: S4: raw graph/protocol DML is forbidden: graph_tuples"
	const truncateGraph = "statement 1: S3: graph/protocol table DDL is forbidden: graph_tuples"
	for _, tc := range []struct {
		name, sql    string
		below, above []string
	}{
		{"copy_from_nodes", `COPY public.graph_nodes FROM STDIN;`,
			[]string{unlistedWriterMessage(guardBeforeFile, guardFoundation, "statement 1 writes graph_nodes outside the graph transaction protocol")},
			[]string{markerRequired, framingRequired}},
		{"copy_from_tuples", `COPY public.graph_tuples FROM STDIN;`,
			[]string{unlistedWriterMessage(guardBeforeFile, guardFoundation, rawTupleWrite)},
			[]string{rawTupleWrite, markerRequired, framingRequired}},
		{"copy_to", `COPY public.graph_tuples TO STDOUT;`, nil, nil},
		{"copy_query_to", `COPY (SELECT * FROM public.graph_tuples) TO STDOUT;`, nil, nil},
		{"copy_non_graph", `COPY public.issues FROM STDIN;`, nil, nil},
		{"mixed_truncate", `TRUNCATE public.issues, public.graph_tuples;`,
			[]string{unlistedWriterMessage(guardBeforeFile, guardFoundation, truncateGraph)},
			[]string{truncateGraph, markerRequired, framingRequired}},
		{"truncate_non_graph", `TRUNCATE public.issues;`, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			below, above := guardRefusals(tc.sql)
			if !slices.Equal(below, tc.below) || !slices.Equal(above, tc.above) {
				t.Errorf("%s: refusals below=%q above=%q; want below=%q above=%q", tc.sql, below, above, tc.below, tc.above)
			}
		})
	}
	t.Run("receipted_truncate", func(t *testing.T) {
		migration := pgmigrate.Migration{Version: guardFoundation - 1, Name: guardBeforeFile, SQL: `TRUNCATE public.issues, public.graph_tuples;`}
		receipt := map[string]string{guardBeforeFile: pgmigrate.Checksum([]byte(migration.SQL))}
		refusals := GraphMigrationRefusals(migration, guardFoundation, false, receipt)
		if want := "historical graph-writing migration is not one of the pinned legacy graph writers"; !slices.Equal(refusals, []string{want}) {
			t.Errorf("a history receipt cannot admit TRUNCATE on graph_tuples: refusals=%q; want %q", refusals, want)
		}
	})
}

// A trigger on a graph data table that the reader cannot read as schema is refused by name below
// the foundation with the rule and the fix, not told merely to take a later version: a row-level
// BEFORE DELETE trigger whose function returns old and writes only another table is one, and
// above the foundation S3 refuses it as graph-table DDL (acceptance round 2). The control is the
// same function behind an AFTER trigger, which is schema.
func TestTheGraphReaderNamesTheTriggerRuleBelowTheFoundation(t *testing.T) {
	t.Parallel()
	const function = `create function public.graph_tuples_mark() returns trigger language plpgsql as $$ begin insert into public.backlink_marks (relation) values (tg_table_name); return old; end $$;
`
	const rowBefore = `create trigger graph_tuples_mark before delete on public.graph_tuples for each row execute function public.graph_tuples_mark();`
	below, above := guardRefusals(function + rowBefore)
	rule := "adds a trigger on graph_tuples the reader cannot read as schema"
	fix := "a trigger on a graph data table is admitted in any version only as schema"
	if len(below) != 1 || !strings.Contains(below[0], rule) || !strings.Contains(below[0], fix) {
		t.Errorf("a row-level BEFORE DELETE trigger below the foundation: refusals=%q; want one naming %q and %q", below, rule, fix)
	}
	if want := "statement 2: S3: graph/protocol table DDL is forbidden: graph_tuples"; !slices.Contains(above, want) {
		t.Errorf("the same file above the foundation: refusals=%q; want %q", above, want)
	}
	if below, above := guardRefusals(function + strings.Replace(rowBefore, "before delete", "after delete", 1)); len(below) != 0 || len(above) != 0 {
		t.Errorf("control: the same function behind an AFTER trigger: refusals below=%q above=%q; want none", below, above)
	}
}

// The arrival protocol's named objects are protocol objects: in a file that writes no graph data,
// a change of graph_legacy_process_arrival or graph_legacy_build_arrival, of either arrival trigger,
// of a graph_transaction_protocol column or its default, or of graph_commit_position_seq is
// refused, below the foundation with no receipt and above it. The control is the same change on an
// object the protocol does not own.
func TestTheGraphReaderGuardsTheArrivalProtocolsObjects(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, sql, control string
	}{
		{"the process arrival function", "create or replace function public.graph_legacy_process_arrival() returns trigger language plpgsql as $$ begin return new; end $$;",
			"create or replace function public.ordinary_arrival() returns trigger language plpgsql as $$ begin return new; end $$;"},
		{"the build arrival function dropped", "drop function public.graph_legacy_build_arrival();", "drop function public.ordinary_arrival();"},
		{"the process arrival trigger dropped", "drop trigger server_processes_z_graph_legacy_arrival on server_processes;", "drop trigger ordinary_trigger on server_processes;"},
		{"the build arrival trigger renamed", "alter trigger dashboard_builds_z_graph_legacy_arrival on dashboard_builds rename to quiet;", "alter trigger ordinary_trigger on dashboard_builds rename to quiet;"},
		{"the arrival triggers disabled", "alter table server_processes disable trigger server_processes_z_graph_legacy_arrival;", "alter table server_processes disable trigger ordinary_trigger;"},
		{"every trigger of a table disabled", "alter table dashboard_builds disable trigger all;", "alter table ordinary_table disable trigger all;"},
		{"the protocol column's default", "alter table dashboard_builds alter column graph_transaction_protocol set default 1;", "alter table dashboard_builds alter column entry set default '';"},
		{"the protocol column dropped", "alter table server_processes drop column graph_transaction_protocol;", "alter table server_processes drop column ordinary_column;"},
		{"the protocol column renamed", "alter table server_processes rename column graph_transaction_protocol to quiet;", "alter table server_processes rename column ordinary_column to quiet;"},
		{"the position sequence set", "select setval('public.graph_commit_position_seq', 1);", "select setval('public.ordinary_seq', 1);"},
		{"the position sequence altered", "alter sequence graph_commit_position_seq restart with 1;", "alter sequence ordinary_seq restart with 1;"},
	} {
		const why = "the graph arrival protocol's objects may not be altered or removed: "
		below, above := guardRefusals(tc.sql)
		if !slices.ContainsFunc(above, func(refusal string) bool { return strings.Contains(refusal, why) }) || len(below) == 0 {
			t.Errorf("%s: refusals below=%q above=%q; want %q above and a refusal below", tc.name, below, above, why)
		}
		if below, above := guardRefusals(tc.control); len(below) != 0 || len(above) != 0 {
			t.Errorf("%s control: refusals below=%q above=%q; want none", tc.name, below, above)
		}
	}
}
