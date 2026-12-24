package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// graphEdgeIndex is the index of the embedded set's marked build 20261220000107, on graph_tuples,
// whose statement names the column asserted in its include list.
const graphEdgeIndex = "public.graph_tuples_current_in"

// The tables, the marked unique build of ib_t_ab on ib_t (a, b), the waiver of the rows that read
// a later migration's reliance on a marked unique build's key, and a PL/pgSQL body that runs an
// insert … on conflict on that key.
const (
	ibTables     = "create table ib_t (a int, b int);\ncreate table ib_u (x int, y int)"
	ibBuild      = "-- pgmigrate:non-transactional\ncreate unique index concurrently if not exists ib_t_ab on ib_t (a, b)"
	ibWaived     = "-- pgmigrate:large-table-reviewed ib_t stays below the bound\n"
	ibIndex      = "public.ib_t_ab"
	ibUpsertBody = "begin insert into ib_t (a, b) values (1, 2) on conflict (a, b) do nothing; end"
)

// What each kind of refusal says.
const (
	saysWritten   = "which is owed, so no database where its build is owed holds it"
	saysFails     = "fails ("
	saysTarget    = "PostgreSQL takes no index that is not valid as a foreign key's target"
	saysArbiter   = "PostgreSQL infers no arbiter from an index that is not valid"
	saysNoTarget  = "names no conflict target"
	saysUnread    = "the catalog cannot resolve its insert … on conflict"
	saysTakes     = "takes the index"
	saysGuard     = "the guard refuses it on every database"
	saysBuildPath = "the background job's build path refuses the owed index"
	saysRemade    = "not the one its build declared"
)

// addedName is the name of the nth file a test adds after the embedded set, counted from 1.
func addedName(n int) string {
	return fmt.Sprintf("%d_added.up.sql", 20991231000000+n)
}

// setWith is the embedded set as the runner reads it and, after it, each of files as a migration
// of its own, in order, as Load reads them.
func setWith(t *testing.T, files ...string) []pgmigrate.Migration {
	t.Helper()
	set, err := embeddedMigrations()
	if err != nil {
		t.Fatalf("load the embedded migrations: %v", err)
	}
	fsys := fstest.MapFS{}
	for i, sql := range files {
		fsys[addedName(i+1)] = &fstest.MapFile{Data: []byte(sql)}
	}
	added, err := pgmigrate.Load(fsys, ".")
	if err != nil {
		t.Fatalf("load the added migrations: %v", err)
	}
	if newest := set[len(set)-1].Version; len(added) > 0 && added[0].Version <= newest {
		t.Fatalf("the added migrations start at %d, not after the embedded set's newest, %d", added[0].Version, newest)
	}
	return append(slices.Clone(set), added...)
}

// wantRefusal is a refusal a test wants: where it is, a file and its line, a file at any line or as
// a whole, or the retired list, and the index it names, none for the guard's refusal.
type wantRefusal struct{ at, index string }

// retiredList is where a refusal of the retired list stands.
const retiredList = "store.RetiredIndexes"

// atLine is the refusal of the index of the nth added file's line.
func atLine(n, line int, index string) wantRefusal {
	return wantRefusal{at: fmt.Sprintf("%s line %d", addedName(n), line), index: index}
}

// inFile is the refusal of the index, or "" for none, anywhere in the nth added file.
func inFile(n int, index string) wantRefusal {
	return wantRefusal{at: addedName(n), index: index}
}

// retiredEntry is the refusal of the retired list's entry index.
func retiredEntry(index string) wantRefusal {
	return wantRefusal{at: retiredList, index: index}
}

// checkRefusals fails t unless got holds, for each of want, a refusal at its place that names its
// index and says words, and every refusal names an added file or the retired list; with no want,
// got must be empty.
func checkRefusals(t *testing.T, got []string, files int, want []wantRefusal, words string) {
	t.Helper()
	if len(want) == 0 {
		if len(got) != 0 {
			t.Errorf("%d refusals, want none:\n%s", len(got), strings.Join(got, "\n"))
		}
		return
	}
	for _, refusal := range got {
		ours := strings.HasPrefix(refusal, retiredList+": ")
		for n := 1; n <= files; n++ {
			ours = ours || strings.HasPrefix(refusal, addedName(n)+": ") || strings.HasPrefix(refusal, addedName(n)+" line ")
		}
		if !ours {
			t.Errorf("a refusal names neither an added file nor the retired list: %s", refusal)
		}
	}
	for _, w := range want {
		if !slices.ContainsFunc(got, func(refusal string) bool {
			place := strings.HasPrefix(refusal, w.at+": ") || !strings.Contains(w.at, " line ") && strings.HasPrefix(refusal, w.at+" line ")
			return place && (w.index == "" || strings.Contains(refusal, "index "+w.index+" (")) && strings.Contains(refusal, words)
		}) {
			t.Errorf("no refusal at %s names %q and says %q; the refusals:\n%s", w.at, w.index, words, strings.Join(got, "\n"))
		}
	}
}

// laterRow is a row of the later-migrations rule: its case, the refusals it wants and what each of
// them says.
type laterRow struct {
	name string
	laterCase
	want  []wantRefusal
	words string
}

// runLaterRows runs each row in a subtest of its own.
func runLaterRows(t *testing.T, rows []laterRow) {
	t.Helper()
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			checkRefusals(t, laterRefusals(t, row.laterCase), len(row.files), row.want, row.words)
		})
	}
}

// filesCase is a laterCase of files alone.
func filesCase(sql ...string) laterCase { return laterCase{files: sql} }

// renamingCall is three migrations: one that defines a function whose body renames the table ib_t,
// a marked build of the index ib_t_a on ib_t, and a call of the function.
func renamingCall() []string {
	return []string{
		"create table ib_t (a int);\n" +
			"create function ib_mv() returns void language plpgsql as $$ begin alter table ib_t rename to ib_t_old; end $$",
		"-- pgmigrate:non-transactional\ncreate index concurrently if not exists ib_t_a on ib_t (a)",
		"select ib_mv()",
	}
}

// loadFiles is each of files as a migration of its own, in order, as Load reads them, with no
// embedded migration before them.
func loadFiles(t *testing.T, files ...string) []pgmigrate.Migration {
	t.Helper()
	fsys := fstest.MapFS{}
	for i, sql := range files {
		fsys[addedName(i+1)] = &fstest.MapFile{Data: []byte(sql)}
	}
	set, err := pgmigrate.Load(fsys, ".")
	if err != nil {
		t.Fatalf("load the files: %v", err)
	}
	return set
}

// baselineCovering is a baseline (baselineText) that covers each of covered, as Load reads it
// under name, and holds body.
func baselineCovering(t *testing.T, name func(n int) string, covered []string, body string) string {
	t.Helper()
	fsys := fstest.MapFS{}
	for i, sql := range covered {
		fsys[name(i+1)] = &fstest.MapFile{Data: []byte(sql)}
	}
	set, err := pgmigrate.Load(fsys, ".")
	if err != nil {
		t.Fatalf("load the files a baseline covers: %v", err)
	}
	covers := make([]pgmigrate.Covered, len(set))
	for i, m := range set {
		covers[i] = pgmigrate.CoveredRecord(m)
	}
	return baselineText(covers, body)
}

// setWithBaseline is covered, then a baseline that covers each of them and holds body, then later,
// each a migration of its own, as Load reads them.
func setWithBaseline(t *testing.T, covered []string, body string, later ...string) []pgmigrate.Migration {
	t.Helper()
	set := loadFiles(t, slices.Concat(covered, []string{baselineCovering(t, addedName, covered, body)}, later)...)
	if baseline := set[len(covered)]; baseline.Baseline == nil {
		t.Fatalf("%s loads as no baseline", baseline.Name)
	}
	return set
}

// baselineRows holds rule, which reads a set and answers its refusals that say words, to reading no
// text of a baseline: a baseline runs only on a database that records no version (pgmigrate.PlanRun),
// never on one where a marked build is owed. The baseline, the third file, covers ib_t and the
// marked build of ib_t_a and drops that index, so a rule that reads it refuses the drop, and one
// that reads it while it judges whether the index is owed leaves the alter index after it.
func baselineRows(t *testing.T, rule func(set []pgmigrate.Migration) []string, words string) {
	t.Helper()
	covered := []string{"create table ib_t (a int)", "-- pgmigrate:non-transactional\ncreate index concurrently if not exists ib_t_a on ib_t (a)"}
	const drop = "drop index if exists ib_t_a"
	t.Run("takes a baseline's text", func(t *testing.T) {
		t.Parallel()
		checkRefusals(t, rule(setWithBaseline(t, covered, drop)), 3, nil, words)
	})
	t.Run("refuses an alter index of an index a baseline's text drops", func(t *testing.T) {
		t.Parallel()
		set := setWithBaseline(t, covered, drop, "alter index ib_t_a set (fillfactor = 90)")
		checkRefusals(t, rule(set), 4, []wantRefusal{atLine(4, 1, "public.ib_t_a")}, words)
	})
}

// A later migration drops or changes a marked build's index only by its retirement, since a
// database where the build is owed does not hold the index: markedBuildRefusals refuses, over the
// embedded set with no database, each drop, rename, alter, reindex, cluster or using index whose
// written target is an owed index, at top level, in a do body, in a function's body and in the body
// of a function a later migration calls, and each statement whose target no check can read. The
// four landed drops are its exceptions, and the list of indexes no longer owed or the retired list
// lifts it. A retirement is refused unless the list of indexes no longer owed holds the index too,
// and a baseline's text is never read.
func TestALaterMigrationKeepsOffAMarkedBuildsIndex(t *testing.T) {
	t.Parallel()
	set, err := embeddedMigrations()
	if err != nil {
		t.Fatalf("load the embedded migrations: %v", err)
	}
	refusals := func(set []pgmigrate.Migration, retired, noLongerOwed []string) []string {
		return append(markedBuildRefusals(set, retired, noLongerOwed), retirementRefusals(markedBuildsOf(inVersionOrder(set)), retired, noLongerOwed, listFirst)...)
	}
	if got := refusals(set, RetiredIndexes(), NoLongerOwedIndexes()); len(got) != 0 {
		t.Fatalf("the embedded set: %d refusals, want none:\n%s", len(got), strings.Join(got, "\n"))
	}
	listed := []string{graphEdgeIndex}
	const cannotTell = "so no check can tell whether it changes the index"
	for _, row := range []struct {
		name                  string
		files                 []string
		retired, noLongerOwed []string
		want                  []wantRefusal
		words                 string
	}{
		{name: "refuses alter index set", files: []string{"alter index graph_tuples_current_in set (fillfactor = 90)"}, want: []wantRefusal{atLine(1, 1, graphEdgeIndex)}, words: saysWritten},
		{name: "refuses alter table if exists set of the index, the alter table spelling of alter index",
			files: []string{"alter table if exists graph_tuples_current_in set (fillfactor = 90)"}, want: []wantRefusal{atLine(1, 1, graphEdgeIndex)}, words: saysWritten},
		{name: "refuses alter table reset of the index, the alter table spelling of alter index",
			files: []string{"alter table graph_tuples_current_in reset (fillfactor)"}, want: []wantRefusal{atLine(1, 1, graphEdgeIndex)}, words: saysWritten},
		{name: "refuses a rename of the index", files: []string{"alter index if exists graph_tuples_current_in rename to graph_tuples_in"}, want: []wantRefusal{atLine(1, 1, graphEdgeIndex)}, words: saysWritten},
		{name: "refuses a reindex of the index", files: []string{"reindex index graph_tuples_current_in"}, want: []wantRefusal{atLine(1, 1, graphEdgeIndex)}, words: saysWritten},
		{name: "refuses a cluster on the index", files: []string{"cluster graph_tuples using graph_tuples_current_in"}, want: []wantRefusal{atLine(1, 1, graphEdgeIndex)}, words: saysWritten},
		{name: "refuses a constraint added using the index", files: []string{"alter table graph_tuples add constraint graph_tuples_k unique using index graph_tuples_current_in"},
			want: []wantRefusal{atLine(1, 1, graphEdgeIndex)}, words: saysWritten},
		{name: "refuses a marked drop of the index", files: []string{"-- pgmigrate:non-transactional\ndrop index concurrently if exists graph_tuples_current_in"},
			want: []wantRefusal{atLine(1, 2, graphEdgeIndex)}, words: saysWritten},
		{name: "refuses a transactional drop of the index", files: []string{"drop index if exists graph_tuples_current_in"}, want: []wantRefusal{atLine(1, 1, graphEdgeIndex)}, words: saysWritten},
		{name: "refuses a drop in a do body", files: []string{"do $$\nbegin\n  drop index if exists graph_tuples_current_in;\nend\n$$"}, want: []wantRefusal{atLine(1, 3, graphEdgeIndex)}, words: saysWritten},
		{name: "refuses a function body that alters the index, and a later call of it",
			files: []string{"create function ib_alter() returns void language plpgsql as $$ begin alter index graph_tuples_current_in set (fillfactor = 80); end $$", "select ib_alter()"},
			want:  []wantRefusal{atLine(1, 1, graphEdgeIndex), atLine(2, 1, graphEdgeIndex)}, words: saysWritten},
		{name: "refuses an execute format drop whose placeholder names the index", files: []string{"do $$ begin execute format('drop index if exists %I', 'graph_tuples_current_in'); end $$"},
			want: []wantRefusal{atLine(1, 1, graphEdgeIndex)}, words: cannotTell},
		{name: "takes a template that names no index or table of a build",
			files: []string{"do $$ begin execute format('alter role %I in database %I set statement_timeout = %L', current_user, current_database(), '30s'); end $$"}},
		{name: "refuses an execute it cannot read", files: []string{"do $$ begin execute 'drop index ' || 'graph_tuples_current_in'; end $$"},
			want: []wantRefusal{atLine(1, 1, graphEdgeIndex)}, words: cannotTell},
		{name: "refuses a template whose placeholder stands for a whole constraint",
			files: []string{"do $$ begin execute format('alter table graph_tuples add constraint ib_k %s', 'unique (asserted)'); end $$"},
			want:  []wantRefusal{atLine(1, 1, graphEdgeIndex)}, words: cannotTell},
		{name: "refuses a retirement the list leaves out", retired: listed, want: []wantRefusal{retiredEntry(graphEdgeIndex)}},
		{name: "takes a retirement on both lists", retired: listed, noLongerOwed: listed},
		{name: "takes a drop of an index retired and no longer owed", files: []string{"-- pgmigrate:non-transactional\ndrop index concurrently if exists graph_tuples_current_in"},
			retired: listed, noLongerOwed: listed},
		{name: "takes a rename of an index no longer owed", files: []string{"alter index if exists graph_tuples_current_in rename to graph_tuples_in"}, noLongerOwed: listed},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			checkRefusals(t, refusals(setWith(t, row.files...), row.retired, row.noLongerOwed), len(row.files), row.want, row.words)
		})
	}
	t.Run("reads no baseline", func(t *testing.T) {
		t.Parallel()
		baselineRows(t, func(set []pgmigrate.Migration) []string { return refusals(set, nil, nil) }, saysWritten)
	})
}

// The owed set is read by an index's name and table, so a later migration that renames or moves a
// marked build's table, renames or drops a column its statement names, or makes its dropped table
// again would leave an owed index no build declares, or none at all. The rule runs each added
// migration after the embedded set on a database where each index of the owed set is owed: after a
// later migration PostgreSQL fails the build of an index whose table or column it renamed or
// dropped, and once every migration is applied the job's build path refuses a relation of the
// index's name that is not the index. A dropped table leaves the owed set, and the list of indexes
// no longer owed lifts the rest. A form the guard refuses at any size is refused before the rule
// reads it, and a migration that fails where the owed indexes are absent is refused.
func TestAddedMigrationsLeaveEachOwedBuildBuildable(t *testing.T) {
	t.Parallel()
	if got := laterRefusals(t, laterCase{onEmbedded: true}); len(got) != 0 {
		t.Fatalf("the embedded set: %d refusals, want none:\n%s", len(got), strings.Join(got, "\n"))
	}
	listed := []string{graphEdgeIndex}
	embeddedFiles := func(sql ...string) laterCase { return laterCase{files: sql, onEmbedded: true} }
	runLaterRows(t, []laterRow{
		{name: "refuses a rename of the table", laterCase: embeddedFiles("alter table graph_tuples rename to graph_tuples_old"),
			want: []wantRefusal{inFile(1, graphEdgeIndex)}, words: saysFails},
		{name: "refuses a drop of a named column", laterCase: embeddedFiles("-- asserted is in the index's include list, and a view reads it\nalter table graph_tuples drop column asserted cascade"),
			want: []wantRefusal{inFile(1, graphEdgeIndex)}, words: saysFails},
		{name: "refuses a rename of a named column", laterCase: embeddedFiles("alter table graph_tuples rename column asserted to asserted_at"),
			want: []wantRefusal{inFile(1, graphEdgeIndex)}, words: saysFails},
		{name: "refuses a set schema of the table, a form the guard refuses at any size", laterCase: embeddedFiles("create schema archive;\nalter table graph_tuples set schema archive"),
			want: []wantRefusal{inFile(1, "")}, words: saysGuard},
		{name: "refuses a column drop in a function body, which the guard refuses at any size",
			laterCase: embeddedFiles("create function ib_drop() returns void language plpgsql as $$\nbegin\n  alter table graph_tuples drop column asserted;\nend\n$$"),
			want:      []wantRefusal{inFile(1, "")}, words: saysGuard},
		{name: "refuses a migration PostgreSQL cannot parse", laterCase: embeddedFiles("-- a statement cut short\nalter table graph_tuples rename to"),
			want: []wantRefusal{inFile(1, "")}},
		{name: "refuses a re-created table", laterCase: embeddedFiles("drop table graph_tuples cascade;\ncreate table graph_tuples (id bigint)"),
			want: []wantRefusal{inFile(1, graphEdgeIndex)}, words: saysFails},
		{name: "refuses a table renamed to a dropped table's name",
			laterCase: embeddedFiles("drop table graph_tuples cascade", "create table ib_new (id bigint);\nalter table ib_new rename to graph_tuples"),
			want:      []wantRefusal{inFile(2, graphEdgeIndex)}, words: saysFails},
		{name: "takes a dropped table, which leaves the owed set", laterCase: embeddedFiles("drop table graph_tuples cascade")},
		{name: "takes a re-created table whose index is no longer owed",
			laterCase: laterCase{files: []string{"drop table graph_tuples cascade;\ncreate table graph_tuples (id bigint)"}, onEmbedded: true, noLongerOwed: listed}},
		{name: "refuses a table made under the owed index's name, which the job's build path refuses", laterCase: embeddedFiles("create table graph_tuples_current_in (id bigint)"),
			want: []wantRefusal{inFile(1, graphEdgeIndex)}, words: saysBuildPath},
		{name: "refuses an upsert on a unique build's key",
			laterCase: embeddedFiles("alter table graph_tuples add column ib_k text",
				"-- pgmigrate:non-transactional\ncreate unique index concurrently if not exists graph_tuples_k on graph_tuples (ib_k)",
				"insert into graph_tuples (ib_k) values ('k') on conflict (ib_k) do nothing"),
			want: []wantRefusal{atLine(3, 1, "public.graph_tuples_k")}, words: saysArbiter},
		{name: "refuses a foreign key on a unique build's key",
			laterCase: embeddedFiles("alter table graph_tuples add column ib_k text",
				"-- pgmigrate:non-transactional\ncreate unique index concurrently if not exists graph_tuples_k on graph_tuples (ib_k)",
				"create table ib_refs (k text references graph_tuples (ib_k))"),
			want: []wantRefusal{atLine(3, 1, "public.graph_tuples_k")}, words: saysTarget},
		{name: "refuses an upsert that names no conflict target on a unique build's table",
			laterCase: embeddedFiles("alter table graph_tuples add column ib_k text",
				"-- pgmigrate:non-transactional\ncreate unique index concurrently if not exists graph_tuples_k on graph_tuples (ib_k)",
				"insert into graph_tuples (ib_k) values ('k') on conflict do nothing"),
			want: []wantRefusal{atLine(3, 1, "public.graph_tuples_k")}, words: saysNoTarget},
	})
	t.Run("refuses each other spelling of a rename", func(t *testing.T) {
		t.Parallel()
		var rows []laterRow
		for _, sql := range []string{
			"alter index graph_tuples rename to g2",
			"alter view graph_tuples rename column asserted to a2",
			"alter materialized view graph_tuples rename column asserted to a2",
			"alter foreign table graph_tuples rename column asserted to a2",
		} {
			rows = append(rows,
				laterRow{name: sql, laterCase: embeddedFiles(sql), want: []wantRefusal{inFile(1, graphEdgeIndex)}, words: saysFails},
				laterRow{name: sql + " once no longer owed", laterCase: laterCase{files: []string{sql}, onEmbedded: true, noLongerOwed: listed}})
		}
		runLaterRows(t, rows)
	})
	t.Run("takes a rename, a column rename and a column drop of an index no longer owed", func(t *testing.T) {
		t.Parallel()
		var rows []laterRow
		for _, sql := range []string{
			"alter table graph_tuples rename to graph_tuples_old",
			"alter table graph_tuples rename column asserted to asserted_at",
			"alter table graph_tuples drop column asserted cascade",
		} {
			rows = append(rows, laterRow{name: sql, laterCase: laterCase{files: []string{sql}, onEmbedded: true, noLongerOwed: listed}})
		}
		runLaterRows(t, rows)
	})
}

// A foreign key, a using index or an insert … on conflict that relies on a marked unique build's
// key fails while the index is owed, since PostgreSQL takes no index that is not valid as a foreign
// key's target or a conflict's arbiter. The rule's trial reads each from the catalog, through a
// view to its base table, whatever other unique key of the set holds the key, before or after the
// build, a waived unique build, unique constraint or primary key included, since the guard can
// refuse that other key and a superseded entry then leaves only the marked one. Only a key no guard
// can refuse holds it, while the same constraint, by oid, stands: a primary key or a unique
// constraint that a baseline made, or that a create table made with its table, in the base or in
// the change; one an alter table adds, after the baseline or in the change, holds it for nobody. A
// unique key that no marked build declares counts. Each row runs alone on an empty database, and a
// function whose body renames a build's table is refused by the guard at any size, whoever calls
// it.
func TestAddedMigrationsRelyOnNoMarkedUniqueBuildsKey(t *testing.T) {
	t.Parallel()
	runLaterRows(t, []laterRow{{name: "an earlier function's body that renames a build's table", laterCase: filesCase(renamingCall()...), want: []wantRefusal{inFile(1, "")}, words: saysGuard}})
	t.Run("a foreign key or an on conflict on a marked unique build's key", func(t *testing.T) {
		t.Parallel()
		const fk = "alter table ib_u add foreign key (x, y) references ib_t (a, b)"
		const upsert = "insert into ib_t (a, b) values (1, 2) on conflict (b, a) do nothing"
		const view = "create view ib_tv as select a, b from ib_t"
		const viewUpsert = "insert into ib_tv (a, b) values (1, 2) on conflict (a, b) do nothing"
		const created = "create table ib_t (a int, b int, constraint ib_t_ab_key unique (a, b));\ncreate table ib_u (x int, y int)"
		const dumped = "create table public.ib_t (a integer, b integer);\ncreate table public.ib_u (x integer, y integer)"
		const altered = "alter table ib_t add constraint ib_t_ab_key unique (a, b)"
		const readded = "alter table ib_t drop constraint ib_t_ab_key;\n" + altered
		baselineKey := baselineCovering(t, baseName, []string{ibTables + ";\n" + altered}, dumped+";\nalter table only public.ib_t add constraint ib_t_ab_key unique (a, b)")
		baselineTables := baselineCovering(t, baseName, []string{ibTables}, dumped)
		runLaterRows(t, []laterRow{
			{name: "a foreign key on the build's key", laterCase: filesCase(ibTables, ibBuild, fk), want: []wantRefusal{atLine(3, 1, ibIndex)}, words: saysTarget},
			{name: "its columns in another order", laterCase: filesCase(ibTables, ibBuild, "alter table ib_u add foreign key (y, x) references ib_t (b, a)"), want: []wantRefusal{atLine(3, 1, ibIndex)}, words: saysTarget},
			{name: "a partial unique index of the key", laterCase: filesCase(ibTables+";\ncreate unique index ib_t_ab_part on ib_t (a, b) where a > 0", ibBuild, fk), want: []wantRefusal{atLine(3, 1, ibIndex)}, words: saysTarget},
			{name: "a unique constraint of the key dropped before the foreign key",
				laterCase: filesCase("create table ib_t (a int, b int, constraint ib_t_ab_key unique (a, b));\ncreate table ib_u (x int, y int)", ibBuild, "alter table ib_t drop constraint ib_t_ab_key;\n"+fk),
				want:      []wantRefusal{atLine(3, 2, ibIndex)}, words: saysTarget},
			{name: "takes a primary key of the key in its table's own create table", laterCase: filesCase("create table ib_t (a int, b int, primary key (a, b));\ncreate table ib_u (x int, y int)", ibBuild, fk)},
			{name: "takes a unique constraint of the key that the base's baseline made, then the build and a foreign key",
				laterCase: laterCase{base: []string{ibTables + ";\n" + altered, baselineKey}, files: []string{ibBuild, fk}}},
			{name: "takes a unique constraint of the key that a create table of the base writes, then the build and a foreign key",
				laterCase: laterCase{base: []string{created}, files: []string{ibBuild, fk}}},
			{name: "a unique constraint of the key that an alter table after the base's baseline adds, then the build and a foreign key",
				laterCase: laterCase{base: []string{ibTables, baselineTables, altered}, files: []string{ibBuild, fk}},
				want:      []wantRefusal{atLine(2, 1, ibIndex)}, words: saysTarget},
			{name: "a unique constraint of the key that a create table of the base writes and an alter table of the base drops and adds again, then the build and a foreign key",
				laterCase: laterCase{base: []string{created, readded}, files: []string{ibBuild, fk}},
				want:      []wantRefusal{atLine(2, 1, ibIndex)}, words: saysTarget},
			{name: "a unique constraint of the key that a create table of the change writes and an alter table of the change drops and adds again, then the build and a foreign key",
				laterCase: filesCase(created, readded, ibBuild, fk), want: []wantRefusal{atLine(4, 1, ibIndex)}, words: saysTarget},
			{name: "a unique constraint of the key that an alter table of the change adds, then the build and a foreign key",
				laterCase: filesCase(ibTables, altered, ibBuild, fk), want: []wantRefusal{atLine(4, 1, ibIndex)}, words: saysTarget},
			{name: "a unique constraint of the key that an earlier statement of the migration adds", laterCase: filesCase(ibTables, ibBuild, "alter table ib_t add constraint ib_t_ab_key unique (b, a);\n"+fk),
				want: []wantRefusal{atLine(3, 2, ibIndex)}, words: saysTarget},
			{name: "a unique constraint of the key added before the build", laterCase: filesCase(ibTables+";\nalter table ib_t add constraint ib_t_ab_key unique (a, b)", ibBuild, fk),
				want: []wantRefusal{atLine(3, 1, ibIndex)}, words: saysTarget},
			{name: "a primary key of the key added before the build", laterCase: filesCase(ibTables+";\nalter table ib_t add primary key (a, b)", ibBuild, fk),
				want: []wantRefusal{atLine(3, 1, ibIndex)}, words: saysTarget},
			{name: "an added column's inline unique, then a build of its key",
				laterCase: filesCase(ibTables+";\nalter table ib_t add column c int unique", "-- pgmigrate:non-transactional\ncreate unique index concurrently if not exists ib_t_c on ib_t (c)", "alter table ib_u add column z int references ib_t (c)"),
				want:      []wantRefusal{atLine(3, 1, "public.ib_t_c")}, words: saysTarget},
			{name: "a unique index of a migration that is not marked, before the build", laterCase: filesCase(ibTables+";\ncreate unique index ib_t_ab_plain on ib_t (b, a)", ibBuild, fk), want: []wantRefusal{atLine(3, 1, ibIndex)}, words: saysTarget},
			{name: "a plain unique build that a superseded entry names, under the build's own name, then the build",
				laterCase: filesCase(ibTables, "create unique index ib_t_ab on ib_t (a, b)", ibBuild, fk), want: []wantRefusal{atLine(4, 1, ibIndex)}, words: saysTarget},
			{name: "a plain unique build that a superseded entry names, under the build's own name, then the build and an on conflict",
				laterCase: filesCase(ibTables, "create unique index ib_t_ab on ib_t (a, b)", ibBuild, upsert), want: []wantRefusal{atLine(4, 1, ibIndex)}, words: saysArbiter},
			{name: "a plain unique build of the key under another name, then the build",
				laterCase: filesCase(ibTables, "create unique index ib_t_ab_plain on ib_t (a, b)", ibBuild, fk), want: []wantRefusal{atLine(4, 1, ibIndex)}, words: saysTarget},
			{name: "a waived plain unique build of the key after the build",
				laterCase: filesCase(ibTables, ibBuild, ibWaived+"create unique index ib_t_ab_plain on ib_t (a, b)", fk), want: []wantRefusal{atLine(4, 1, ibIndex)}, words: saysTarget},
			{name: "a waived unique constraint of the key after the build, then a foreign key",
				laterCase: filesCase(ibTables, ibBuild, ibWaived+"alter table ib_t add constraint ib_t_ab_key unique (a, b)", fk), want: []wantRefusal{atLine(4, 1, ibIndex)}, words: saysTarget},
			{name: "a waived primary key of the key after the build, then a foreign key",
				laterCase: filesCase(ibTables, ibBuild, ibWaived+"alter table ib_t add primary key (a, b)", fk), want: []wantRefusal{atLine(4, 1, ibIndex)}, words: saysTarget},
			{name: "a waived unique constraint of the key after the build, then an on conflict",
				laterCase: filesCase(ibTables, ibBuild, ibWaived+"alter table ib_t add constraint ib_t_ab_key unique (a, b)", upsert), want: []wantRefusal{atLine(4, 1, ibIndex)}, words: saysArbiter},
			{name: "a waived primary key of the key after the build, then an on conflict",
				laterCase: filesCase(ibTables, ibBuild, ibWaived+"alter table ib_t add primary key (a, b)", upsert), want: []wantRefusal{atLine(4, 1, ibIndex)}, words: saysArbiter},
			{name: "an on conflict on the build's key", laterCase: filesCase(ibTables, ibBuild, upsert), want: []wantRefusal{atLine(3, 1, ibIndex)}, words: saysArbiter},
			{name: "takes an on conflict whose key a unique constraint in its table's own create table has", laterCase: filesCase("create table ib_t (a int, b int, unique (a, b));\ncreate table ib_u (x int, y int)", ibBuild, upsert)},
			{name: "an on conflict whose key a unique index of a migration that is not marked has", laterCase: filesCase(ibTables+";\ncreate unique index ib_t_ab_plain on ib_t (a, b)", ibBuild, upsert),
				want: []wantRefusal{atLine(3, 1, ibIndex)}, words: saysArbiter},
			{name: "an on conflict after SEARCH BY a column named set where a plain unique build holds the key",
				laterCase: filesCase(ibTables+";\ncreate unique index ib_t_ab_plain on ib_t (a, b)", ibBuild,
					"with recursive r(set) as (select 1 union all select set + 1 from r where set < 2) search depth first by set set ord insert into ib_t (a, b) select set, set from r on conflict (a, b) do nothing"),
				want: []wantRefusal{atLine(3, 1, ibIndex)}, words: saysArbiter},
			{name: "an on conflict in a do body written E'…' where a plain unique build holds the key",
				laterCase: filesCase(ibTables+";\ncreate unique index ib_t_ab_plain on ib_t (a, b)", ibBuild, "do E'"+ibUpsertBody+"'"), want: []wantRefusal{atLine(3, 1, ibIndex)}, words: saysArbiter},
			{name: "an on conflict in an execute format(E'…') template where a plain unique build holds the key",
				laterCase: filesCase(ibTables+";\ncreate unique index ib_t_ab_plain on ib_t (a, b)", ibBuild,
					"do $$ begin execute format(E'insert into ib_t (a, b) values (1, 2) on conflict (a, b) do nothing'); end $$"),
				want: []wantRefusal{atLine(3, 1, ibIndex)}, words: saysArbiter},
			{name: "an on conflict in a do body written E'…' with no other key", laterCase: filesCase(ibTables, ibBuild, "do E'"+ibUpsertBody+"'"),
				want: []wantRefusal{atLine(3, 1, ibIndex)}, words: saysArbiter},
			{name: "an on conflict on constraint that names the build's index", laterCase: filesCase(ibTables, ibBuild, "insert into ib_t (a, b) values (1, 2) on conflict on constraint ib_t_ab do nothing"),
				want: []wantRefusal{atLine(3, 1, ibIndex)}, words: saysUnread},
			{name: "a constraint added using the build's index", laterCase: filesCase(ibTables, ibBuild, "alter table ib_t add constraint ib_t_ab_key unique using index ib_t_ab"),
				want: []wantRefusal{atLine(3, 1, ibIndex)}, words: saysTakes},
			{name: "a constraint added using the build's index after a waived unique constraint of the key",
				laterCase: filesCase(ibTables, ibBuild, ibWaived+"alter table ib_t add constraint ib_t_ab_key unique (a, b)", "alter table ib_t add constraint ib_t_ab_pkey primary key using index ib_t_ab"),
				want:      []wantRefusal{atLine(4, 1, ibIndex)}, words: saysTakes},
			{name: "an on conflict on the build's key through a view of its table", laterCase: filesCase(ibTables, ibBuild, view+";\n"+viewUpsert), want: []wantRefusal{atLine(3, 2, ibIndex)}, words: saysArbiter},
			{name: "an on conflict through a view defined before the build", laterCase: filesCase(ibTables+";\n"+view, ibBuild, viewUpsert), want: []wantRefusal{atLine(3, 1, ibIndex)}, words: saysArbiter},
			{name: "an on conflict through a view that names the key's columns its own way",
				laterCase: filesCase(ibTables, ibBuild, "create view ib_tv (p, q) as select a, b from ib_t;\ninsert into ib_tv (p, q) values (1, 2) on conflict (q, p) do nothing"),
				want:      []wantRefusal{atLine(3, 2, ibIndex)}, words: saysArbiter},
			{name: "an on conflict through a view of a view of its table",
				laterCase: filesCase(ibTables, ibBuild, "create view ib_tv as select * from ib_t;\ncreate view ib_tw as select a as p, b as q from ib_tv;\ninsert into ib_tw (p, q) values (1, 2) on conflict (p, q) do nothing"),
				want:      []wantRefusal{atLine(3, 3, ibIndex)}, words: saysArbiter},
			{name: "an on conflict through a renamed view",
				laterCase: filesCase(ibTables, ibBuild, view+";\nalter view ib_tv rename to ib_tw;\ninsert into ib_tw (a, b) values (1, 2) on conflict (a, b) do nothing"),
				want:      []wantRefusal{atLine(3, 3, ibIndex)}, words: saysArbiter},
			{name: "an on conflict through a view whose column a rename renamed",
				laterCase: filesCase(ibTables, ibBuild, "create view ib_tv as select * from ib_t;\nalter table ib_tv rename column a to c;\ninsert into ib_tv (c, b) values (1, 2) on conflict (c, b) do nothing"),
				want:      []wantRefusal{atLine(3, 3, ibIndex)}, words: saysArbiter},
			{name: "an on conflict through a view the catalog cannot read as one table's",
				laterCase: filesCase(ibTables, ibBuild, "create view ib_tv as select a, b from ib_t union all select x, y from ib_u;\n"+viewUpsert),
				want:      []wantRefusal{atLine(3, 2, ibIndex)}, words: saysUnread},
			{name: "an on conflict through a view after a plain unique build of the key",
				laterCase: filesCase(ibTables+";\ncreate unique index ib_t_ab_plain on ib_t (a, b)", ibBuild, view+";\n"+viewUpsert), want: []wantRefusal{atLine(3, 2, ibIndex)}, words: saysArbiter},
			{name: "an on conflict through a view after a plain unique build that a superseded entry names, under the build's own name",
				laterCase: filesCase(ibTables, "create unique index ib_t_ab on ib_t (a, b)", ibBuild, view+";\n"+viewUpsert), want: []wantRefusal{atLine(4, 2, ibIndex)}, words: saysArbiter},
			{name: "an on conflict through a view after a waived unique constraint of the key",
				laterCase: filesCase(ibTables, ibBuild, ibWaived+"alter table ib_t add constraint ib_t_ab_key unique (a, b)", view+";\n"+viewUpsert), want: []wantRefusal{atLine(4, 2, ibIndex)}, words: saysArbiter},
			{name: "an on conflict through a view after a waived primary key of the key",
				laterCase: filesCase(ibTables, ibBuild, ibWaived+"alter table ib_t add primary key (a, b)", view+";\n"+viewUpsert), want: []wantRefusal{atLine(4, 2, ibIndex)}, words: saysArbiter},
			{name: "an on conflict through a view after a waived plain unique build of the key",
				laterCase: filesCase(ibTables, ibBuild, ibWaived+"create unique index ib_t_ab_plain on ib_t (a, b)", view+";\n"+viewUpsert), want: []wantRefusal{atLine(4, 2, ibIndex)}, words: saysArbiter},
			{name: "takes an on conflict through a view whose key a primary key in its table's own create table has",
				laterCase: filesCase("create table ib_t (a int, b int, primary key (a, b));\ncreate table ib_u (x int, y int)", ibBuild, view+";\n"+viewUpsert)},
			{name: "takes an on conflict into a table made under the name of a dropped view of the build's table",
				laterCase: filesCase(ibTables, ibBuild, view+";\ndrop view ib_tv;\ncreate table ib_tv (a int, b int, unique (a, b));\n"+viewUpsert)},
			{name: "takes a foreign key and an on conflict on a plain unique build's key that no marked build has",
				laterCase: filesCase(ibTables, "create unique index ib_t_ab_plain on ib_t (a, b)", fk+";\n"+upsert)},
			{name: "takes an on conflict through a view on a plain unique build's key that no marked build has",
				laterCase: filesCase(ibTables, "create unique index ib_t_ab_plain on ib_t (a, b)", view+";\n"+viewUpsert)},
		})
	})
}

// A foreign key with no column list references its table's primary key (PostgreSQL's CREATE
// TABLE), so where a primary key that is not written in the table's own create table holds a marked
// unique build's key, a later foreign key that names only the table relies on the build, in an
// alter table's add foreign key, a create table's table-level foreign key and an added column's
// references alike. The control is a primary key in the table's own create table, which holds the
// key for sure.
func TestAddedMigrationsForeignKeyWithNoColumnListReliesOnTheMarkedKey(t *testing.T) {
	t.Parallel()
	runLaterRows(t, []laterRow{
		{name: "a waived primary key of the key after the build, then references ib_t with no column list",
			laterCase: filesCase(ibTables, ibBuild, ibWaived+"alter table ib_t add primary key (a, b)", "alter table ib_u add foreign key (x, y) references ib_t"),
			want:      []wantRefusal{atLine(4, 1, ibIndex)}, words: saysTarget},
		{name: "a primary key of the key added before the build, then a table-level foreign key with no column list in a create table",
			laterCase: filesCase(ibTables+";\nalter table ib_t add primary key (a, b)", ibBuild, "create table ib_v (x int, y int, foreign key (x, y) references ib_t)"),
			want:      []wantRefusal{atLine(3, 1, ibIndex)}, words: saysTarget},
		{name: "a primary key of a one-column key added before the build, then an added column's references with no column list",
			laterCase: filesCase(ibTables+";\nalter table ib_t add primary key (a)", "-- pgmigrate:non-transactional\ncreate unique index concurrently if not exists ib_t_a on ib_t (a)", "alter table ib_u add column z int references ib_t"),
			want:      []wantRefusal{atLine(3, 1, "public.ib_t_a")}, words: saysTarget},
		{name: "takes references ib_t with no column list where the primary key is in ib_t's own create table",
			laterCase: filesCase("create table ib_t (a int, b int, primary key (a, b));\ncreate table ib_u (x int, y int)", ibBuild, "alter table ib_u add foreign key (x, y) references ib_t")},
	})
}

// PostgreSQL renames or drops an inherited column only through its parent, a partition's through
// its partitioned table, and drops each index on a dropped column, so a later migration that
// renames or drops a marked build's key column through the parent of its table leaves the build's
// statement naming a column its table no longer has, and one that then adds a column of that name
// through the parent leaves it naming a column that is not the one it declared. The rule reads
// whether the index is owed from the base's list of indexes no longer owed, so an index that only
// the change lists stays owed: release order does not see a drop through a parent. The controls
// rename a column the build does not name, and list the index in the base.
func TestAddedMigrationsRenameOrDropOfAnInheritedKeyColumnThroughItsParent(t *testing.T) {
	t.Parallel()
	const inherited = "create table ib_p (a int, b int, c int);\ncreate table ib_t () inherits (ib_p)"
	const partitioned = "create table ib_q (a int, b int, c int) partition by list (b);\ncreate table ib_s partition of ib_q for values in (1)"
	const partitionBuild = "-- pgmigrate:non-transactional\ncreate unique index concurrently if not exists ib_s_ab on ib_s (a, b)"
	const dropReAdd = "alter table ib_p drop column a;\nalter table ib_p add column a int"
	const renameReAdd = "alter table ib_p rename column a to a_old;\nalter table ib_p add column a int"
	listed := []string{ibIndex}
	runLaterRows(t, []laterRow{
		{name: "a rename of an inheritance child's key column through its parent", laterCase: filesCase(inherited, ibBuild, "alter table ib_p rename column a to a2"),
			want: []wantRefusal{inFile(3, ibIndex)}, words: saysFails},
		{name: "a drop of an inheritance child's key column through its parent", laterCase: filesCase(inherited, ibBuild, "alter table ib_p drop column a"),
			want: []wantRefusal{inFile(3, ibIndex)}, words: saysFails},
		{name: "a rename of a partition's key column through its partitioned table", laterCase: filesCase(partitioned, partitionBuild, "alter table ib_q rename column a to a2"),
			want: []wantRefusal{inFile(3, "public.ib_s_ab")}, words: saysFails},
		{name: "a drop of a partition's key column through its partitioned table", laterCase: filesCase(partitioned, partitionBuild, "alter table ib_q drop column a"),
			want: []wantRefusal{inFile(3, "public.ib_s_ab")}, words: saysFails},
		{name: "a drop of an inheritance child's key column through its parent, then the column added again",
			laterCase: filesCase(inherited, ibBuild, dropReAdd), want: []wantRefusal{inFile(3, ibIndex)}, words: saysRemade},
		{name: "a drop of a partition's key column through its partitioned table, then the column added again",
			laterCase: filesCase(partitioned, partitionBuild, "alter table ib_q drop column a;\nalter table ib_q add column a int"),
			want:      []wantRefusal{inFile(3, "public.ib_s_ab")}, words: saysRemade},
		{name: "a rename of an inheritance child's key column through its parent, then a column of the old name",
			laterCase: filesCase(inherited, ibBuild, renameReAdd), want: []wantRefusal{inFile(3, ibIndex)}, words: saysRemade},
		{name: "a drop through the parent, then the column added again, where only the change lists the index",
			laterCase: laterCase{files: []string{inherited, ibBuild, dropReAdd}, changeLists: listed}, want: []wantRefusal{inFile(3, ibIndex)}, words: saysRemade},
		{name: "a rename through the parent, then a column of the old name, where only the change lists the index",
			laterCase: laterCase{files: []string{inherited, ibBuild, renameReAdd}, changeLists: listed}, want: []wantRefusal{inFile(3, ibIndex)}, words: saysRemade},
		{name: "takes a drop through the parent, then the column added again, where the base lists the index",
			laterCase: laterCase{files: []string{inherited, ibBuild, dropReAdd}, noLongerOwed: listed}},
		{name: "takes a rename of a column the build does not name through the parent", laterCase: filesCase(inherited, ibBuild, "alter table ib_p rename column c to c2")},
	})
}

// A migration that renames a marked build's table or drops one of its key columns and then makes
// the name again before it ends leaves the build's statement naming a table or a column that is not
// the one the build declared, though the build succeeds after it: the rule reads the table by its
// oid and the columns by their attnums. The controls rename the table back and drop a column the
// build does not name.
func TestAddedMigrationsRenameOrDropThenMakeTheNameAgain(t *testing.T) {
	t.Parallel()
	runLaterRows(t, []laterRow{
		{name: "a rename of the table, then a new table of its name with the key's columns",
			laterCase: filesCase(ibTables, ibBuild, "alter table ib_t rename to ib_t_old;\ncreate table ib_t (a int, b int)"), want: []wantRefusal{inFile(3, ibIndex)}, words: saysRemade},
		{name: "a drop of a key column, then a column of its name",
			laterCase: filesCase(ibTables, ibBuild, "alter table ib_t drop column a;\nalter table ib_t add column a int"), want: []wantRefusal{inFile(3, ibIndex)}, words: saysRemade},
		{name: "takes a rename of the table and back", laterCase: filesCase(ibTables, ibBuild, "alter table ib_t rename to ib_t_old;\nalter table ib_t_old rename to ib_t")},
		{name: "takes a drop of a column the build does not name, then a column of its name",
			laterCase: filesCase(ibTables+";\nalter table ib_t add column c int", ibBuild, "alter table ib_t drop column c;\nalter table ib_t add column c int")},
	})
}

// PostgreSQL's alter index is an alias of the alter table forms that apply to an index, so an alter
// table set or reset whose relation is an owed index's name relies on the index as the alter index
// spelling does: on a database where the build is owed its if exists skips, and where the index was
// built it changes the index, which the job would later build without.
func TestAddedMigrationsAlterTableSpellingOfAlterIndex(t *testing.T) {
	t.Parallel()
	runLaterRows(t, []laterRow{
		{name: "alter table if exists set of the owed index", laterCase: filesCase(ibTables, ibBuild, "alter table if exists ib_t_ab set (fillfactor = 70)"),
			want: []wantRefusal{atLine(3, 1, ibIndex)}, words: saysWritten},
		{name: "control: alter index if exists set of the owed index", laterCase: filesCase(ibTables, ibBuild, "alter index if exists ib_t_ab set (fillfactor = 70)"),
			want: []wantRefusal{atLine(3, 1, ibIndex)}, words: saysWritten},
	})
}

// An insert … on conflict on constraint resolves its arbiter from the constraint it names, so where
// a unique constraint or primary key that is not written in the table's own create table holds a
// marked unique build's key, an on conflict that names that constraint relies on the build as one
// that names the key's columns does. The controls are the same set's on conflict by the key's
// columns, and a constraint in the table's own create table, which holds the key for sure.
func TestAddedMigrationsOnConflictOnAConstraintOfTheMarkedKey(t *testing.T) {
	t.Parallel()
	const byConstraint = "insert into ib_t (a, b) values (1, 2) on conflict on constraint ib_t_ab_key do nothing"
	runLaterRows(t, []laterRow{
		{name: "a waived unique constraint of the key after the build, then on conflict on that constraint",
			laterCase: filesCase(ibTables, ibBuild, ibWaived+"alter table ib_t add constraint ib_t_ab_key unique (a, b)", byConstraint),
			want:      []wantRefusal{atLine(4, 1, ibIndex)}, words: saysArbiter},
		{name: "a waived primary key of the key after the build, then on conflict on ib_t_pkey",
			laterCase: filesCase(ibTables, ibBuild, ibWaived+"alter table ib_t add primary key (a, b)", "insert into ib_t (a, b) values (1, 2) on conflict on constraint ib_t_pkey do nothing"),
			want:      []wantRefusal{atLine(4, 1, ibIndex)}, words: saysArbiter},
		{name: "a unique constraint of the key added before the build, then on conflict on that constraint",
			laterCase: filesCase(ibTables+";\nalter table ib_t add constraint ib_t_ab_key unique (a, b)", ibBuild, byConstraint),
			want:      []wantRefusal{atLine(3, 1, ibIndex)}, words: saysArbiter},
		{name: "refuses the same set's on conflict by the key's columns",
			laterCase: filesCase(ibTables, ibBuild, ibWaived+"alter table ib_t add constraint ib_t_ab_key unique (a, b)", "insert into ib_t (a, b) values (1, 2) on conflict (a, b) do nothing"),
			want:      []wantRefusal{atLine(4, 1, ibIndex)}, words: saysArbiter},
		{name: "takes on conflict on a constraint in ib_t's own create table",
			laterCase: filesCase("create table ib_t (a int, b int, constraint ib_t_ab_key unique (a, b));\ncreate table ib_u (x int, y int)", ibBuild, byConstraint)},
	})
}

// A drop of a type or a domain with cascade drops each column of that type (PostgreSQL's DROP TYPE
// and DROP DOMAIN), and with the column each index on it, while the table stays, so the owed set
// still owes the build, whose statement names a column its table no longer has. The control's
// cascade drops a column the build does not name.
func TestAddedMigrationsDropOfAKeyColumnByACascadeOfItsType(t *testing.T) {
	t.Parallel()
	runLaterRows(t, []laterRow{
		{name: "drop type cascade of the key column's enum", laterCase: filesCase("create type ib_e as enum ('x', 'y');\ncreate table ib_t (a ib_e, b int)", ibBuild, "drop type ib_e cascade"),
			want: []wantRefusal{inFile(3, ibIndex)}, words: saysFails},
		{name: "drop domain cascade of the key column's domain", laterCase: filesCase("create domain ib_d as int;\ncreate table ib_t (a ib_d, b int)", ibBuild, "drop domain ib_d cascade"),
			want: []wantRefusal{inFile(3, ibIndex)}, words: saysFails},
		{name: "takes drop type cascade of a column the build does not name", laterCase: filesCase("create type ib_e as enum ('x', 'y');\ncreate table ib_t (a int, b int, e ib_e)", ibBuild, "drop type ib_e cascade")},
	})
}

// PostgreSQL moves an index with its table and its column, so a foreign key through the names that
// a rename admitted by the list of indexes no longer owed gave the build's table or key column
// relies on the same index, which no job builds once it is no longer owed; the catalog reads the
// key by the table's oid and the columns' attnums. The same holds for a rename that a listed do
// body runs. The control is a foreign key on the old names with the index listed.
func TestAddedMigrationsRelianceThroughANameAListedRenameMade(t *testing.T) {
	t.Parallel()
	listed := []string{ibIndex}
	const renamingBody = "do $$ begin alter table ib_t rename to ib_t2; end $$"
	runLaterRows(t, []laterRow{
		{name: "a listed table rename, then a foreign key on the new name",
			laterCase: laterCase{files: []string{ibTables, ibBuild, "alter table ib_t rename to ib_t2", "alter table ib_u add foreign key (x, y) references ib_t2 (a, b)"}, noLongerOwed: listed},
			want:      []wantRefusal{atLine(4, 1, ibIndex)}, words: saysTarget},
		{name: "a listed key column rename, then a foreign key on the new column",
			laterCase: laterCase{files: []string{ibTables, ibBuild, "alter table ib_t rename column a to c", "alter table ib_u add foreign key (x, y) references ib_t (c, b)"}, noLongerOwed: listed},
			want:      []wantRefusal{atLine(4, 1, ibIndex)}, words: saysTarget},
		{name: "a table rename in a listed do body, then a foreign key on the new name",
			laterCase: laterCase{files: []string{ibTables, ibBuild, renamingBody, "alter table ib_u add foreign key (x, y) references ib_t2 (a, b)"}, noLongerOwed: listed,
				listed: map[int]string{3: "renames ib_t whatever its rows hold"}},
			want: []wantRefusal{atLine(4, 1, ibIndex)}, words: saysTarget},
		{name: "refuses a foreign key on the old names with the index listed",
			laterCase: laterCase{files: []string{ibTables, ibBuild, "alter table ib_u add foreign key (x, y) references ib_t (a, b)"}, noLongerOwed: listed},
			want:      []wantRefusal{atLine(3, 1, ibIndex)}, words: saysTarget},
	})
}

// A listed do body runs its DDL as written, so a template whose relation and object names are
// literal is read as a top-level statement, and the catalog reads a using index of the build's
// index or a foreign key on its key as reliance. A template that holds %I is never lifted
// (pgmigrate.BodyDDL), since a name a placeholder gives can be the index a constraint takes or the
// table a foreign key references, so the guard refuses it at any size, listed or not.
func TestAddedMigrationsListedBodysTemplateHidesNoRelianceOnAMarkedUniqueBuild(t *testing.T) {
	t.Parallel()
	listed := func(later string, want wantRefusal, words string) laterRow {
		return laterRow{laterCase: laterCase{files: []string{ibTables, ibBuild, later}, listed: map[int]string{3: "constrains ib_t as its rows allow"}},
			want: []wantRefusal{want}, words: words}
	}
	rows := []laterRow{
		listed("do $$ begin execute format('alter table ib_t add constraint ib_t_ab_key unique using index ib_t_ab'); end $$", atLine(3, 1, ibIndex), saysTakes),
		listed("do $$ begin execute format('alter table ib_u add foreign key (x, y) references ib_t (a, b)'); end $$", atLine(3, 1, ibIndex), saysTarget),
		listed("do $$ begin execute format('alter table ib_t add constraint ib_t_ab_key unique using index %I', 'ib_t_ab'); end $$", inFile(3, ""), saysGuard),
		listed("do $$ begin execute format('alter table ib_t add primary key using index %I', 'ib_t_ab'); end $$", inFile(3, ""), saysGuard),
		listed("do $$ begin execute format('alter table ib_u add foreign key (x, y) references %I (a, b)', 'ib_t'); end $$", inFile(3, ""), saysGuard),
		listed("do $$ begin execute format('alter table ib_u add foreign key (x, y) references ib_t (%I, %I)', 'a', 'b'); end $$", inFile(3, ""), saysGuard),
	}
	for i, name := range []string{
		"a template's unique using index that writes the build's index out",
		"a template's foreign key that writes the referenced key out",
		"a template's unique using index whose %I is the build's index",
		"a template's primary key using index whose %I is the build's index",
		"a template's foreign key whose referenced table is a %I",
		"a template's foreign key whose referenced columns are %I",
	} {
		rows[i].name = name
	}
	runLaterRows(t, rows)
}

// No migration runs a trigger's insert, and pg_depend records nothing of a body, so an insert … on
// conflict on a marked unique build's key is read in the body of a trigger function a later
// migration defines, and in the body of an earlier function a later migration's create trigger
// names: once the trigger fires, the insert fails while the index is owed. The control is the same
// trigger where a plain unique build, and no marked one, holds the key.
func TestAddedMigrationsTriggerFunctionsOnConflictReliesOnTheMarkedKey(t *testing.T) {
	t.Parallel()
	const body = "begin insert into ib_t (a, b) values (new.x, new.y) on conflict (a, b) do nothing; return new; end"
	const function = "create function ib_up() returns trigger language plpgsql as $$ " + body + " $$"
	const escaped = "create function ib_up() returns trigger language plpgsql as E'" + body + "'"
	const trigger = "create trigger ib_u_up after insert on ib_u for each row execute function ib_up()"
	runLaterRows(t, []laterRow{
		{name: "a trigger function a later migration defines", laterCase: filesCase(ibTables, ibBuild, function),
			want: []wantRefusal{atLine(3, 1, ibIndex)}, words: saysArbiter},
		{name: "a later migration's trigger on a function defined before the build", laterCase: filesCase(ibTables+";\n"+function, ibBuild, trigger),
			want: []wantRefusal{atLine(3, 1, ibIndex)}, words: saysArbiter},
		{name: "a trigger function a later migration defines in a body written E'…'", laterCase: filesCase(ibTables, ibBuild, escaped),
			want: []wantRefusal{atLine(3, 1, ibIndex)}, words: saysArbiter},
		{name: "a trigger function written E'…' and its create trigger in one migration", laterCase: filesCase(ibTables, ibBuild, escaped+";\n"+trigger),
			want: []wantRefusal{atLine(3, 1, ibIndex)}, words: saysArbiter},
		{name: "takes the trigger where a plain unique build holds the key", laterCase: filesCase(ibTables+";\ncreate unique index ib_t_ab_plain on ib_t (a, b);\n"+function, trigger)},
	})
}

// PostgreSQL parses a SQL-standard body (begin atomic) where the function is defined and infers an
// on conflict's arbiter only where it plans the insert, so a definition runs while the build is
// owed, and a call runs where a plain unique build holds the key: an insert … on conflict in such a
// body is read where the migration defines it, as in a dollar-quoted body. The controls are the
// same function defined before the build and called later, and the dollar-quoted body.
func TestAddedMigrationsBeginAtomicBodysOnConflictReliesOnTheMarkedKey(t *testing.T) {
	t.Parallel()
	const upsert = "insert into ib_t (a, b) values (1, 2) on conflict (a, b) do nothing"
	const function = "create function ib_up_sql() returns void language sql begin atomic " + upsert + "; end"
	const procedure = "create procedure ib_up_proc() language sql begin atomic " + upsert + "; end"
	const plainKey = ";\ncreate unique index ib_t_ab_plain on ib_t (a, b)"
	runLaterRows(t, []laterRow{
		{name: "a begin atomic function a later migration defines", laterCase: filesCase(ibTables, ibBuild, function),
			want: []wantRefusal{atLine(3, 1, ibIndex)}, words: saysArbiter},
		{name: "a begin atomic procedure a later migration defines", laterCase: filesCase(ibTables, ibBuild, procedure),
			want: []wantRefusal{atLine(3, 1, ibIndex)}, words: saysArbiter},
		{name: "a begin atomic function defined and called in one later migration where a plain unique build holds the key",
			laterCase: filesCase(ibTables+plainKey, ibBuild, function+";\nselect ib_up_sql()"), want: []wantRefusal{atLine(3, 1, ibIndex)}, words: saysArbiter},
		{name: "control: the begin atomic function defined before the build, called by a later migration",
			laterCase: filesCase(ibTables+";\n"+function, ibBuild, "select ib_up_sql()"), want: []wantRefusal{atLine(3, 1, ibIndex)}, words: saysArbiter},
		{name: "control: the same body in a dollar-quoted sql function a later migration defines",
			laterCase: filesCase(ibTables, ibBuild, "create function ib_up_sql() returns void language sql as $$ "+upsert+" $$"),
			want:      []wantRefusal{atLine(3, 1, ibIndex)}, words: saysArbiter},
	})
}

// An insert … on conflict that a query runs is read wherever it stands in the query: after a
// recursive with item's search or cycle clause, and in a data-modifying with of a select … into or
// of a create table … as. Each row has a plain unique build hold the key, so the real run succeeds
// and only the rule's read of the on conflict names the migration.
func TestAddedMigrationsOnConflictInEveryQueryShapeReliesOnTheMarkedKey(t *testing.T) {
	t.Parallel()
	const plainKey = ";\ncreate unique index ib_t_ab_plain on ib_t (a, b)"
	const recursive = "with recursive r (n) as (select 1 union all select n + 1 from r where n < 2) "
	const modifying = "with d as (insert into ib_t (a, b) values (1, 2) on conflict (a, b) do nothing returning a) "
	runLaterRows(t, []laterRow{
		{name: "an insert after a recursive with item's search clause",
			laterCase: filesCase(ibTables+plainKey, ibBuild, recursive+"search depth first by n set ord insert into ib_t (a, b) select n, n from r on conflict (a, b) do nothing"),
			want:      []wantRefusal{atLine(3, 1, ibIndex)}, words: saysArbiter},
		{name: "an insert after a recursive with item's cycle clause",
			laterCase: filesCase(ibTables+plainKey, ibBuild, recursive+"cycle n set is_cycle using path insert into ib_t (a, b) select n, n from r on conflict (a, b) do nothing"),
			want:      []wantRefusal{atLine(3, 1, ibIndex)}, words: saysArbiter},
		{name: "a data-modifying with of a select … into", laterCase: filesCase(ibTables+plainKey, ibBuild, modifying+"select a into ib_x from d"),
			want: []wantRefusal{atLine(3, 1, ibIndex)}, words: saysArbiter},
		{name: "a data-modifying with of a create table … as", laterCase: filesCase(ibTables+plainKey, ibBuild, "create table ib_x as "+modifying+"select a from d"),
			want: []wantRefusal{atLine(3, 1, ibIndex)}, words: saysArbiter},
	})
}

// The release before a release may still serve, and its job builds and its check reports each
// index its own set owes, so a later migration takes a marked build's index out of the owed set
// only once a released build lists it as no longer owed.
func TestAReleaseListsAnIndexBeforeALaterOneRetiresIt(t *testing.T) {
	t.Parallel()
	set, err := embeddedMigrations()
	if err != nil {
		t.Fatalf("load the embedded migrations: %v", err)
	}
	if got := ReleaseOrderRefusals(set, RetiredIndexes(), nil); len(got) != 0 {
		t.Fatalf("the embedded set: %d refusals, want none:\n%s", len(got), strings.Join(got, "\n"))
	}
	const words = "the listing ships in a release of its own first"
	for _, row := range []struct {
		name    string
		files   []string
		retired []string
		index   string
		want    wantRefusal
	}{
		{name: "a retirement", retired: []string{graphEdgeIndex}, index: graphEdgeIndex, want: retiredEntry(graphEdgeIndex)},
		{name: "a rename of the table", files: []string{"alter table graph_tuples rename to graph_tuples_old"},
			index: graphEdgeIndex, want: atLine(1, 1, graphEdgeIndex)},
		{name: "a rename of the table spelled alter index", files: []string{"alter index graph_tuples rename to graph_tuples_old"},
			index: graphEdgeIndex, want: atLine(1, 1, graphEdgeIndex)},
		{name: "a column rename spelled alter view", files: []string{"alter view graph_tuples rename column asserted to a2"},
			index: graphEdgeIndex, want: atLine(1, 1, graphEdgeIndex)},
		{name: "a column rename spelled alter materialized view", files: []string{"alter materialized view graph_tuples rename column asserted to a2"},
			index: graphEdgeIndex, want: atLine(1, 1, graphEdgeIndex)},
		{name: "a column rename spelled alter foreign table", files: []string{"alter foreign table graph_tuples rename column asserted to a2"},
			index: graphEdgeIndex, want: atLine(1, 1, graphEdgeIndex)},
		{name: "a set schema of the table", files: []string{"create schema archive;\nalter table graph_tuples set schema archive"},
			index: graphEdgeIndex, want: atLine(1, 2, graphEdgeIndex)},
		{name: "a rename of a named column", files: []string{"alter table graph_tuples rename column asserted to asserted_at"},
			index: graphEdgeIndex, want: atLine(1, 1, graphEdgeIndex)},
		{name: "a drop of a named column", files: []string{"alter table graph_tuples drop column if exists asserted"},
			index: graphEdgeIndex, want: atLine(1, 1, graphEdgeIndex)},
		{name: "a drop of a named column in a function body, at the function's definition",
			files: []string{"create function ib_drop() returns void language plpgsql as $$\nbegin\n  alter table graph_tuples drop asserted;\nend\n$$"},
			index: graphEdgeIndex, want: atLine(1, 1, graphEdgeIndex)},
		{name: "a call of an earlier function that renames the table", files: renamingCall(),
			index: "public.ib_t_a", want: atLine(3, 1, "public.ib_t_a")},
		{name: "the table dropped and created again", files: []string{"drop table graph_tuples cascade;\ncreate table graph_tuples (id bigint)"},
			index: graphEdgeIndex, want: atLine(1, 2, graphEdgeIndex)},
		{name: "a drop of the index", files: []string{"drop index if exists graph_tuples_current_in"},
			index: graphEdgeIndex, want: atLine(1, 1, graphEdgeIndex)},
		{name: "a rename of the index", files: []string{"alter index if exists graph_tuples_current_in rename to graph_tuples_in"},
			index: graphEdgeIndex, want: atLine(1, 1, graphEdgeIndex)},
		{name: "a cluster on the index", files: []string{"cluster graph_tuples using graph_tuples_current_in"},
			index: graphEdgeIndex, want: atLine(1, 1, graphEdgeIndex)},
		{name: "an alter table if exists set of the index, the alter table spelling of alter index", files: []string{"alter table if exists graph_tuples_current_in set (fillfactor = 90)"},
			index: graphEdgeIndex, want: atLine(1, 1, graphEdgeIndex)},
		{name: "an alter table reset of the index, the alter table spelling of alter index", files: []string{"alter table graph_tuples_current_in reset (fillfactor)"},
			index: graphEdgeIndex, want: atLine(1, 1, graphEdgeIndex)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			withAdded := setWith(t, row.files...)
			t.Run("refused where the released list leaves it out", func(t *testing.T) {
				t.Parallel()
				got := ReleaseOrderRefusals(withAdded, row.retired, nil)
				checkRefusals(t, got, len(row.files), []wantRefusal{row.want}, words)
			})
			t.Run("taken where the released list holds it", func(t *testing.T) {
				t.Parallel()
				got := ReleaseOrderRefusals(withAdded, row.retired, []string{row.index})
				checkRefusals(t, got, len(row.files), nil, words)
			})
		})
	}
	t.Run("reads no baseline", func(t *testing.T) {
		t.Parallel()
		baselineRows(t, func(set []pgmigrate.Migration) []string { return ReleaseOrderRefusals(set, nil, nil) }, words)
	})
	t.Run("judges only the builds owed before each migration", func(t *testing.T) {
		t.Parallel()
		set := loadFiles(t, "create table ib_t (a int)", "-- pgmigrate:non-transactional\ncreate index concurrently if not exists ib_t_a on ib_t (a)",
			"drop index if exists ib_t_a", "alter table ib_t rename to ib_t_old")
		got := ReleaseOrderRefusals(set, nil, nil)
		checkRefusals(t, got, 4, []wantRefusal{atLine(3, 1, "public.ib_t_a")}, words)
		if i := slices.IndexFunc(got, func(refusal string) bool { return strings.HasPrefix(refusal, addedName(4)) }); i >= 0 {
			t.Errorf("a refusal of the rename of ib_t, whose index the migration before it dropped, so no release owes it: %s", got[i])
		}
	})
}

// The release's list of indexes no longer owed reads one name a line: NoLongerOwedIndexesIn leaves
// out blank lines and comments, and NoLongerOwedIndexes reads the embedded file so. Each name of
// that file, whichever it lists, is one index's schema.name, unquoted, with no space around it, of
// a marked build of the embedded set. A list of the test's own is refused at a name of no marked
// build, a name without its schema, a quoted name and a name with space around it, and at no
// comment and no marked build's name.
func TestTheNoLongerOwedListReadsOneNameALine(t *testing.T) {
	t.Parallel()
	text := "# indexes this release no longer reads\n\npublic.graph_tuples_current_in\npublic.ib_t_a\n"
	if got, want := NoLongerOwedIndexesIn(text), []string{"public.graph_tuples_current_in", "public.ib_t_a"}; !slices.Equal(got, want) {
		t.Errorf("NoLongerOwedIndexesIn(%q) = %q, want %q", text, got, want)
	}
	if got, want := NoLongerOwedIndexes(), NoLongerOwedIndexesIn(noLongerOwedIndexesText); !slices.Equal(got, want) {
		t.Errorf("NoLongerOwedIndexes() = %q, want the embedded file's names %q", got, want)
	}
	set, err := embeddedMigrations()
	if err != nil {
		t.Fatalf("load the embedded migrations: %v", err)
	}
	marked := map[string]bool{}
	for _, migration := range set {
		if index, ok := indexBuildOf(migration); ok {
			marked[index.qualified()] = true
		}
	}
	// refusals is one line for each line of list that is neither blank nor a comment and either is
	// not one index's name as the list spells it or names no marked build's index of the set.
	refusals := func(list string) []string {
		var refused []string
		n := 0
		for line := range strings.Lines(list) {
			n++
			line = strings.TrimSuffix(line, "\n")
			if name := strings.TrimSpace(line); name == "" || strings.HasPrefix(name, "#") {
				continue
			}
			schema, index, ok := strings.Cut(line, ".")
			switch {
			case !ok || schema == "" || index == "" || strings.Contains(index, ".") || strings.ContainsAny(line, " \t\r\""):
				refused = append(refused, fmt.Sprintf("line %d: %q is not one index's schema.name, unquoted, with no space around it", n, line))
			case !marked[line]:
				refused = append(refused, fmt.Sprintf("line %d: %s names no marked build's index of the set", n, line))
			}
		}
		return refused
	}
	for _, refusal := range refusals(noLongerOwedIndexesText) {
		t.Errorf("no_longer_owed_indexes.txt %s", refusal)
	}
	own := "# a comment\n" + graphEdgeIndex + "\npublic.ib_no_such_index\ngraph_tuples_current_in\npublic.\"graph_tuples_current_in\"\n " + graphEdgeIndex + "\n"
	got := refusals(own)
	for _, want := range []string{"line 3: public.ib_no_such_index names no marked build's index", "line 4: \"graph_tuples_current_in\" is not", "line 5: \"public.\\\"graph_tuples_current_in\\\"\" is not", "line 6: \" " + graphEdgeIndex + "\" is not"} {
		if !slices.ContainsFunc(got, func(refusal string) bool { return strings.HasPrefix(refusal, want) }) {
			t.Errorf("the refusals of a list of the test's own %q lack %q", got, want)
		}
	}
	if len(got) != 4 {
		t.Errorf("a list of the test's own has %d refusals, want 4, none at its comment or at %s:\n%s", len(got), graphEdgeIndex, strings.Join(got, "\n"))
	}
}
