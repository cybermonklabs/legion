package main

//ci:reads packages/envoy/internal/dispatch/store/migrations/** The shipped-object rows run added files on the shipped migrations.

import (
	"fmt"
	"maps"
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const (
	secondFile = "20000000000002_second.up.sql"
	thirdFile  = "20000000000003_third.up.sql"
)

// ownedText is the refusal of a change to object, which owner owns: what follows `owner "<file's
// owner>" cannot `.
func ownedText(object, owner string) string {
	return fmt.Sprintf("%s, owned by %q; put it in a migration of its own whose `-- owner:` line names %s", object, owner, owner)
}

// The base records graph_edges as a table of issues, and the head drops the record and lists a view
// graph_edges under graph: the head hands the name over from a table to a view. Issues drops its
// table in file A, and graph creates its view in file B. A new name reads the head's records and
// owner files before the base's, of every kind, so the base's table record does not outrank the
// head's view list. PostgreSQL creates no view where the table still holds the name.
func TestALaterAddedFileCreatesAViewOfATableNameAnEarlierOneFrees(t *testing.T) {
	t.Parallel()
	all := loadTestRecords(t)
	base := recordSet(all, map[string]string{versionTable: "platform", "issues": "issues", "graph_edges": "issues"})
	head := recordSet(all, map[string]string{versionTable: "platform", "issues": "issues"})
	head.ViewOwners["graph_edges"] = "graph"
	history := loadTestMigrations(t, map[string]string{"0001_tables.up.sql": `create table issues (key text); create table graph_edges (name text);`})
	const createView = "create view graph_edges as select key as name from issues;"
	checkFiles(t, history, base, head, []filesRow{
		{"after the table's owner drops it",
			map[string]string{testFile: "-- owner: issues\ndrop table graph_edges;", secondFile: "-- owner: graph\n" + createView},
			map[string]string{testFile: "", secondFile: ""}},
		{"under the table's owner",
			map[string]string{testFile: "-- owner: issues\ndrop table graph_edges;", secondFile: "-- owner: issues\n" + createView},
			map[string]string{testFile: "", secondFile: `owner "issues" cannot ` + ownedText(`create view "graph_edges"`, "graph")}},
		{"with no earlier file",
			map[string]string{secondFile: "-- owner: graph\n" + createView},
			map[string]string{secondFile: `cannot create view "graph_edges": table "graph_edges" holds the name`}},
		{"when the view's owner drops the table",
			map[string]string{testFile: "-- owner: graph\ndrop table graph_edges;", secondFile: "-- owner: graph\n" + createView},
			map[string]string{testFile: `owner "graph" cannot ` + ownedText(`write or alter table "graph_edges"`, "issues"),
				secondFile: `cannot create view "graph_edges": table "graph_edges" holds the name`}},
	})
}

// Graph's file A renames graph's materialized view handed_matview, which keeps its index
// handed_matview_idx, and the head records a table handed_matview of issues. Issues' file B takes the
// freed name with a table of its own, by a rename or a create: the index stays graph's, on graph's
// renamed view, and issues may not change it.
func TestARenameOntoAFreedNameTakesNoOtherOwnersIndex(t *testing.T) {
	t.Parallel()
	all := loadTestRecords(t)
	base := recordSet(all, map[string]string{versionTable: "platform", "issues": "issues"})
	base.ViewOwners["handed_matview"] = "graph"
	head := recordSet(all, map[string]string{versionTable: "platform", "issues": "issues", "handed_matview": "issues"})
	head.ViewOwners["old_matview"] = "graph"
	history := loadTestMigrations(t, map[string]string{"0001_tables.up.sql": `create table issues (key text);
		create materialized view handed_matview as select key from issues;
		create index handed_matview_idx on handed_matview (key);`})
	const rename = "-- owner: graph\nalter materialized view handed_matview rename to old_matview;"
	onRenamed := ` (on materialized view "old_matview")`
	checkFiles(t, history, base, head, []filesRow{
		{"a rename onto the freed name, then a comment on the index",
			map[string]string{testFile: rename, secondFile: "-- owner: issues\ncreate table issues_tmp (key text); alter table issues_tmp rename to handed_matview; comment on index handed_matview_idx is 'x';"},
			map[string]string{testFile: "", secondFile: `owner "issues" cannot ` + ownedText(`comment on index "handed_matview_idx"`, "graph") + onRenamed}},
		{"a create of the freed name, then a drop of the index",
			map[string]string{testFile: rename, secondFile: "-- owner: issues\ncreate table handed_matview (key text); drop index handed_matview_idx;"},
			map[string]string{testFile: "", secondFile: `owner "issues" cannot ` + ownedText(`drop index "handed_matview_idx"`, "graph") + onRenamed}},
		{"the index's owner comments on it after the rename",
			map[string]string{testFile: rename, secondFile: "-- owner: graph\ncomment on index handed_matview_idx is 'x';"},
			map[string]string{testFile: "", secondFile: ""}},
		{"a drop of the index with no rename",
			map[string]string{secondFile: "-- owner: issues\ndrop index handed_matview_idx;"},
			map[string]string{secondFile: `owner "issues" cannot ` + ownedText(`drop index "handed_matview_idx"`, "graph") + ` (on materialized view "handed_matview")`}},
	})
}

// A record or an owner-file entry names an object by its kind and name, and it names the object of
// public. An object that the base moved out of public takes the base's entry alone: an entry that the
// head adds names the relation of public that an added file creates, and hands over none that the
// base moved out. Where objects of more than one schema hold the name, the one of public takes the
// entry's owner and each other none, and the records check refuses the name.
func TestAnObjectOutsidePublicTakesTheBaseEntryOfItsNameAlone(t *testing.T) {
	t.Parallel()
	all := loadTestRecords(t)
	shared := loadTestMigrations(t, map[string]string{"0001_tables.up.sql": `create schema archive;
		create table graph_t (x int); create index graph_t_idx on graph_t (x);
		alter table graph_t set schema archive; create table graph_t (y int);`})
	issuesName := recordSet(all, map[string]string{versionTable: "platform", "graph_t": "issues"})
	unowned := `cannot attribute write or alter table "archive.graph_t" to one owner`
	t.Run("a name that a relation of public holds", func(t *testing.T) {
		var rows []fileRow
		for _, row := range []struct{ name, owner, sql, refusal string }{
			{"drop the moved-out table under the name's owner", "issues", `drop table archive.graph_t;`, unowned},
			{"write the moved-out table under the name's owner", "issues", `insert into archive.graph_t values (1);`, unowned},
			{"drop the moved-out table under its creator", "graph", `drop table archive.graph_t;`, unowned},
			{"comment on the moved-out table's index", "issues", `comment on index archive.graph_t_idx is 'x';`,
				`cannot attribute comment on index "archive.graph_t_idx" to one owner (on table "archive.graph_t")`},
			{"write the table of public", "issues", `insert into graph_t values (1);`, ""},
		} {
			rows = append(rows, fileRow{row.name, shared, issuesName, issuesName, "-- owner: " + row.owner + "\n" + row.sql, row.refusal})
		}
		checkRows(t, rows)
	})
	t.Run("the records check refuses the shared name", func(t *testing.T) {
		result := fixture{base: shared, baseRecords: issuesName, headRecords: issuesName,
			files: map[string]string{testFile: "-- owner: issues\nselect 1;"}}.check(t)
		judgeFile(t, result, "")
		want := `table "graph_t" names objects of more than one schema, archive.graph_t, public.graph_t: its entry gives its owner to the one in public, and each other has none`
		if len(result.records) != 1 || result.records[0].Error() != want {
			t.Fatalf("records = %v, want %q", result.records, want)
		}
	})
	t.Run("a name that no relation of public holds", func(t *testing.T) {
		apart := loadTestMigrations(t, map[string]string{"0001_tables.up.sql": `create schema archive; create schema scratch;
			create table archive.graph_t (x int); create table scratch.graph_t (x int);`})
		graphName := recordSet(all, map[string]string{versionTable: "platform", "graph_t": "graph"})
		result := fixture{base: apart, baseRecords: graphName, headRecords: graphName,
			files: map[string]string{testFile: "-- owner: graph\ndrop table archive.graph_t;"}}.check(t)
		judgeFile(t, result, unowned)
		want := `table "graph_t" names objects of more than one schema, archive.graph_t, scratch.graph_t: none is in public, so none has its entry's owner`
		if got := fmt.Sprint(result.records); !strings.Contains(got, want) {
			t.Fatalf("records = %v, want one saying %q", result.records, want)
		}
	})
	// The base moved graph_t out of public. The head records graph_t under issues, for the table of
	// public that the pull request creates.
	moved := loadTestMigrations(t, map[string]string{"0001_tables.up.sql": `create schema archive;
		create table graph_t (x int); alter table graph_t set schema archive;`})
	noRecord := recordSet(all, map[string]string{versionTable: "platform"})
	graphRecord := recordSet(all, map[string]string{versionTable: "platform", "graph_t": "graph"})
	handed := recordSet(all, map[string]string{versionTable: "platform", "graph_t": "issues"})
	const takeTheName = "-- owner: issues\ncreate table graph_t (y int); drop table archive.graph_t;"
	t.Run("a record the head adds", func(t *testing.T) {
		judgeFile(t, fixture{base: moved, baseRecords: noRecord, headRecords: handed, files: map[string]string{testFile: takeTheName}}.check(t), unowned)
	})
	t.Run("a record the base holds", func(t *testing.T) {
		judgeFile(t, fixture{base: moved, baseRecords: graphRecord, headRecords: handed, files: map[string]string{testFile: takeTheName}}.check(t),
			`owner "issues" cannot `+ownedText(`write or alter table "archive.graph_t"`, "graph"))
	})
	t.Run("the base record's owner drops it and another owner takes the name", func(t *testing.T) {
		judgeFiles(t, fixture{base: moved, baseRecords: graphRecord, headRecords: handed, files: map[string]string{
			testFile:   "-- owner: graph\ndrop table archive.graph_t;",
			secondFile: "-- owner: issues\ncreate table graph_t (y int);",
		}}.check(t), map[string]string{testFile: "", secondFile: ""})
	})
}

// A create … if not exists or a create or replace of a name outside public is a change of the
// relation that holds the name, under its mark: a relation an earlier added file of another owner
// created, or one no owner's entry names, which no owner may change. The statement leaves that
// relation as it is, and the file's later statements do not read it as the file's own.
func TestIfNotExistsAndOrReplaceOutsidePublicChangeWhatHoldsTheName(t *testing.T) {
	t.Parallel()
	all := loadTestRecords(t)
	records := recordSet(all, map[string]string{versionTable: "platform", "issues": "issues"})
	history := loadTestMigrations(t, map[string]string{"0001_tables.up.sql": `create table issues (key text);
		create schema loose; create table loose.loose_t (x int); create view loose.loose_v as select 1 as x;`})
	const schema = "-- owner: platform\ncreate schema archive;"
	const graphObjects = "-- owner: graph\ncreate table archive.graph_new (x int); create view archive.graph_v as select 1 as x;"
	const takeOver = "create table if not exists archive.graph_new (x int); drop table archive.graph_new; create or replace view archive.graph_v as select 2 as x;"
	checkFiles(t, history, records, records, []filesRow{
		{"if not exists over another owner's table of an earlier file",
			map[string]string{testFile: schema, secondFile: graphObjects, thirdFile: "-- owner: issues\n" + takeOver},
			map[string]string{testFile: "", secondFile: "", thirdFile: `owner "issues" cannot ` + ownedText(`create if not exists table "archive.graph_new"`, "graph")}},
		{"or replace of another owner's view of an earlier file",
			map[string]string{testFile: schema, secondFile: graphObjects, thirdFile: "-- owner: issues\ncreate or replace view archive.graph_v as select 2 as x;"},
			map[string]string{testFile: "", secondFile: "", thirdFile: `owner "issues" cannot ` + ownedText(`create or replace view "archive.graph_v"`, "graph")}},
		{"if not exists and or replace under the owner of the earlier file",
			map[string]string{testFile: schema, secondFile: graphObjects, thirdFile: "-- owner: graph\n" + takeOver},
			map[string]string{testFile: "", secondFile: "", thirdFile: ""}},
		{"if not exists over a table no entry names",
			map[string]string{testFile: "-- owner: issues\ncreate table if not exists loose.loose_t (x int); drop table loose.loose_t;"},
			map[string]string{testFile: `cannot attribute create if not exists table "loose.loose_t" to one owner`}},
		{"or replace of a view no entry names",
			map[string]string{testFile: "-- owner: issues\ncreate or replace view loose.loose_v as select 2 as x;"},
			map[string]string{testFile: `cannot attribute create or replace view "loose.loose_v" to one owner`}},
	})
}

// A sequence that a column owns has one owner, its table's, whatever statement changes it.
func TestAColumnOwnedSequenceHasItsTablesOwnerForEveryStatement(t *testing.T) {
	t.Parallel()
	all := loadTestRecords(t)
	records := recordSet(all, map[string]string{versionTable: "platform", "graph_src": "graph"})
	history := loadTestMigrations(t, map[string]string{"0001_tables.up.sql": `create table graph_src (id serial);`})
	var rows []fileRow
	for _, row := range []struct{ sql, change string }{
		{`alter sequence graph_src_id_seq restart;`, `alter sequence "graph_src_id_seq"`},
		{`alter sequence graph_src_id_seq owner to current_user;`, `alter sequence "graph_src_id_seq"`},
		{`alter sequence graph_src_id_seq set logged;`, `alter sequence "graph_src_id_seq"`},
		{`alter sequence graph_src_id_seq owned by none;`, `alter sequence "graph_src_id_seq"`},
		{`alter table graph_src_id_seq owner to current_user;`, `alter sequence "graph_src_id_seq"`},
		{`alter table graph_src_id_seq rename to graph_src_seq;`, `rename sequence "graph_src_id_seq"`},
		{`select nextval('graph_src_id_seq');`, `nextval on sequence "graph_src_id_seq"`},
		{`select setval('graph_src_id_seq', 1);`, `setval on sequence "graph_src_id_seq"`},
	} {
		rows = append(rows,
			fileRow{row.sql + " under graph", history, records, records, "-- owner: graph\n" + row.sql, ""},
			fileRow{row.sql + " under issues", history, records, records, "-- owner: issues\n" + row.sql,
				`owner "issues" cannot ` + ownedText(row.change, "graph") + ` (on table "graph_src")`})
	}
	checkRows(t, rows)
}

// The shipped view graph_edges and the shipped free sequences keep the owners their owner files
// name, under their own owners and under another, on the shipped migrations: a statement on them
// names them as a view and as a sequence, never as a table that has no record.
func TestTheShippedViewAndFreeSequencesKeepTheirOwners(t *testing.T) {
	t.Parallel()
	records := loadTestRecords(t)
	history, err := pgmigrate.Load(os.DirFS("../../../../../.."), testDir)
	if err != nil {
		t.Fatal(err)
	}
	var rows []fileRow
	for _, row := range []struct{ name, owner, sql, change, suffix string }{
		{"comment on graph_edges", "graph", `comment on view graph_edges is 'x';`, `comment on view "graph_edges"`, ""},
		{"grant on graph_edges", "graph", `grant select on graph_edges to public;`, `grant on view "graph_edges"`, ""},
		{"rename graph_edges", "graph", `alter view graph_edges rename to graph_edges_old;`, `rename view "graph_edges"`, ""},
		{"create a rule on graph_edges", "graph", `create rule scratch as on insert to graph_edges do instead nothing;`, `create rule "scratch"`, ` (on view "graph_edges")`},
		{"rename a free sequence with alter table", "deploys", `alter table merge_window_queue_requests rename to scratch_requests;`, `rename sequence "merge_window_queue_requests"`, ` (sequence has no OWNED BY column)`},
		{"set a free sequence", "deploys", `select setval('pull_request_link_read_generations', 1);`, `setval on sequence "pull_request_link_read_generations"`, ` (sequence has no OWNED BY column)`},
	} {
		rows = append(rows,
			fileRow{row.name + " under " + row.owner, history, records, records, "-- owner: " + row.owner + "\n" + row.sql, ""},
			fileRow{row.name + " under issues", history, records, records, "-- owner: issues\n" + row.sql,
				`owner "issues" cannot ` + ownedText(row.change, row.owner) + row.suffix})
	}
	for _, row := range []struct{ name, sql, refusal string }{
		{"insert into graph_edges under its owner", "-- owner: graph\ninsert into graph_edges default values;",
			`cannot attribute write or alter view "graph_edges" to one owner: it is not a table`},
		{"insert into a free sequence under its owner", "-- owner: deploys\ninsert into merge_window_queue_requests values (1);",
			`cannot attribute write or alter sequence "merge_window_queue_requests" to one owner: it is not a table`},
	} {
		rows = append(rows, fileRow{row.name, history, records, records, row.sql, row.refusal})
	}
	checkRows(t, rows)
}

// A head that records graph_edges under graph, as graph's owner file lists its view, gives the view
// one owner: graph may change and replace it, and convert it to a table of its own, and issues may
// not.
func TestATableRecordThatAgreesWithTheViewsOwnerFileRefusesNothing(t *testing.T) {
	t.Parallel()
	records := loadTestRecords(t)
	head := *records
	head.Records = maps.Clone(records.Records)
	head.Records["graph_edges"] = tables.Record{Table: "graph_edges", Owner: "graph"}
	history := loadTestMigrations(t, map[string]string{"0001_tables.up.sql": `create table issues (key text); create view graph_edges as select key as name from issues;`})
	var rows []fileRow
	for _, row := range []struct{ name, sql, change, suffix string }{
		{"convert the view to a table", `comment on view graph_edges is 'x'; drop view graph_edges; create table graph_edges (id bigint); insert into graph_edges values (1);`, `comment on view "graph_edges"`, ""},
		{"replace the view", `create or replace view graph_edges as select key as name from issues;`, `create or replace view "graph_edges"`, `; the view's owner rewrites it in that migration`},
		{"grant on the view", `grant select on graph_edges to public;`, `grant on view "graph_edges"`, ""},
		{"revoke on the view", `revoke select on graph_edges from public;`, `revoke on view "graph_edges"`, ""},
	} {
		rows = append(rows,
			fileRow{row.name + " under graph", history, records, &head, "-- owner: graph\n" + row.sql, ""},
			fileRow{row.name + " under issues", history, records, &head, "-- owner: issues\n" + row.sql,
				`owner "issues" cannot ` + ownedText(row.change, "graph") + row.suffix})
	}
	checkRows(t, rows)
}

// Graph's file A drops graph_edges and creates it again, the usual way to change a view's columns,
// and issues' file B then writes or comments on it: the new view is graph's, as the old one was.
// Where the head hands the name to a table of issues, graph may not create the view again, and the
// base's view stays graph's.
func TestALaterAddedFileSeesAViewAnEarlierOneCreatesAgain(t *testing.T) {
	t.Parallel()
	records := loadTestRecords(t)
	handOver := *records
	handOver.ViewOwners = maps.Clone(records.ViewOwners)
	delete(handOver.ViewOwners, "graph_edges")
	handOver.Records = maps.Clone(records.Records)
	handOver.Records["graph_edges"] = tables.Record{Table: "graph_edges", Owner: "issues"}
	history := loadTestMigrations(t, map[string]string{"0001_tables.up.sql": `create table issues (key text); create view graph_edges as select key as name from issues;`})
	const again = "-- owner: graph\ndrop view graph_edges; create view graph_edges as select key as name from issues;"
	const insert = "-- owner: issues\ninsert into graph_edges values ('x');"
	const comment = "-- owner: issues\ncomment on view graph_edges is 'x';"
	commentRefusal := `owner "issues" cannot ` + ownedText(`comment on view "graph_edges"`, "graph")
	insertRefusal := `cannot attribute write or alter view "graph_edges" to one owner: it is not a table`
	checkFiles(t, history, records, records, []filesRow{
		{"a comment after the view is created again", map[string]string{testFile: again, secondFile: comment}, map[string]string{testFile: "", secondFile: commentRefusal}},
		{"an insert after the view is created again", map[string]string{testFile: again, secondFile: insert}, map[string]string{testFile: "", secondFile: insertRefusal}},
	})
	checkFiles(t, history, records, &handOver, []filesRow{
		{"a comment after the head hands the name over", map[string]string{testFile: again, secondFile: comment},
			map[string]string{testFile: `cannot create view "graph_edges": the records and owner files name table "graph_edges"`, secondFile: commentRefusal}},
		{"an insert after the head hands the name over", map[string]string{testFile: again, secondFile: insert},
			map[string]string{testFile: `cannot create view "graph_edges": the records and owner files name table "graph_edges"`, secondFile: insertRefusal}},
	})
}

// The base holds graph's materialized view graph_edges and its index, and the head hands the name
// to a table of issues. Graph comments on the index and drops the view, and issues then creates its
// table: the index is graph's while the view holds it.
func TestAViewToTableConversionKeepsTheIndexWithItsView(t *testing.T) {
	t.Parallel()
	records := loadTestRecords(t)
	handOver := *records
	handOver.ViewOwners = maps.Clone(records.ViewOwners)
	delete(handOver.ViewOwners, "graph_edges")
	handOver.Records = maps.Clone(records.Records)
	handOver.Records["graph_edges"] = tables.Record{Table: "graph_edges", Owner: "issues"}
	history := loadTestMigrations(t, map[string]string{"0001_listed.up.sql": `create table issues (key text); create materialized view graph_edges as select key from issues; create index graph_edges_idx on graph_edges (key);`})
	const drop = "-- owner: graph\ndrop materialized view graph_edges;"
	const create = "-- owner: issues\ncreate table graph_edges (key text);"
	checkFiles(t, history, records, &handOver, []filesRow{
		{"under the view's owner",
			map[string]string{testFile: "-- owner: graph\ncomment on index graph_edges_idx is 'x';", secondFile: drop, thirdFile: create},
			map[string]string{testFile: "", secondFile: "", thirdFile: ""}},
		{"under the new table's owner",
			map[string]string{testFile: "-- owner: issues\ncomment on index graph_edges_idx is 'x';", secondFile: drop, thirdFile: create},
			map[string]string{testFile: `owner "issues" cannot ` + ownedText(`comment on index "graph_edges_idx"`, "graph") + ` (on materialized view "graph_edges")`,
				secondFile: "", thirdFile: ""}},
	})
}

// A repeated grant changes no catalog row, so the backstop sees nothing: the rule refuses it on
// another owner's table, after a platform file granted the same privilege, in the base or earlier
// in the pull request. The owner's own repeated grant passes.
func TestARepeatedGrantIsJudgedByTheTablesOwner(t *testing.T) {
	t.Parallel()
	all := loadTestRecords(t)
	records := recordSet(all, map[string]string{versionTable: "platform", "issues": "issues", "events": "platform"})
	history := loadTestMigrations(t, map[string]string{"0001_tables.up.sql": `create table issues (id int); create table events (id int);
		grant select on events to public; grant select on issues to public;`})
	refusal := `owner "issues" cannot ` + ownedText(`grant on table "events"`, "platform")
	checkFiles(t, history, records, records, []filesRow{
		{"a grant the base made, on another owner's table", map[string]string{testFile: "-- owner: issues\ngrant select on events to public;"},
			map[string]string{testFile: refusal}},
		{"a grant the base made, under the table's owner", map[string]string{testFile: "-- owner: platform\ngrant select on events to public;"},
			map[string]string{testFile: ""}},
		{"a grant the base made, on the owner's own table", map[string]string{testFile: "-- owner: issues\ngrant select on issues to public;"},
			map[string]string{testFile: ""}},
		{"a grant an earlier platform file made, on another owner's table",
			map[string]string{testFile: "-- owner: platform\ngrant update on events to public;", secondFile: "-- owner: issues\ngrant update on events to public;"},
			map[string]string{testFile: "", secondFile: refusal}},
	})
}
