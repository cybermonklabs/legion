package pgmigrate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

// routedTarget is a table a statement locks that the statement's own reading does not name, which
// the census must read by a route: printed touched through via (the statement, or code for a body
// the census follows) and route, and read by CensusTables with them and conditional. above says
// the table is above the one-byte limit, so the census refuses it for its size as reached that way;
// otherwise it reads it within the limit and refuses nothing for it.
type routedTarget struct {
	table, via, route string
	conditional       bool
	above             bool
}

// targetRow is one census of the target tests, of one pending migration, sql. Each field but name
// and sql is a check, left out where zero.
type targetRow struct {
	name, sql string
	// copy is the data sql, a copy … from stdin, reads where Postgres runs it, and copyOut says sql
	// is a copy … to stdout.
	copy    string
	copyOut bool
	// locks are tables with a lock mode Postgres holds on each once sql runs on the second fixture
	// in a transaction rolled back (locksTaken), and notLocked tables it holds no lock on there. A
	// row with neither is one Postgres does not run for the test's role, which its name says.
	locks     map[string]string
	notLocked []string
	targets   []routedTarget
	// notRead are tables the census must not read at all.
	notRead []string
	// unread is a fragment of the one refusal of code the census cannot read that statement 1
	// holds, and inputs the types and input functions that refusal names; "" for none.
	unread string
	inputs []typeInput
	// firstLocks are the tables the runner's first lock takes of sql, as at the reader before the
	// census read these targets: the targets are the census's alone.
	firstLocks []string
}

// runTargets runs each row as a subtest (checkTargets), one after another, so no two censuses of
// the fixture overlap.
func runTargets(t *testing.T, ctx context.Context, conn, check *pgx.Conn, rows []targetRow) {
	t.Helper()
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			checkTargets(t, ctx, conn, check, row)
		})
	}
}

// checkTargets holds one census of row.sql under the one-byte limit to row's checks: the locks
// Postgres takes, each target printed and read by CensusTables through its route, refused for its
// size where it is above the limit, the refusal of code the census cannot read, and no other
// refusal; and the runner's first lock of the reading with code (readParsedCode).
func checkTargets(t *testing.T, ctx context.Context, conn, check *pgx.Conn, row targetRow) {
	t.Helper()
	if row.locks != nil || row.notLocked != nil {
		held := locksTaken(t, ctx, check, row.sql, row.copy, row.copyOut)
		for table, mode := range row.locks {
			if !slices.Contains(held[table], mode) {
				t.Errorf("Postgres runs %q and holds %v; want %s on %s", row.sql, held, mode, table)
			}
		}
		for _, table := range row.notLocked {
			if modes, ok := held[table]; ok {
				t.Errorf("Postgres runs %q and holds %s in %v; want no lock on it", row.sql, table, modes)
			}
		}
	}
	entry := censusOf(t, ctx, conn, []string{row.sql})[0]
	report := reportOf([]MigrationCensus{entry})
	lines := strings.Split(report, "\n")
	refusals := 0
	for _, target := range row.targets {
		printed := "touches " + target.table + " through " + target.via + " (" + target.route + ")"
		if !slices.ContainsFunc(lines, func(line string) bool { return strings.Contains(line, printed) }) {
			t.Errorf("the census of %q prints no line %q:\n%s", row.sql, printed, report)
		}
		got, ok := tableNamed(entry, target.table)
		if !ok || !got.Exists || got.Route != target.route || got.Via != target.via || target.above != (got.Bytes > 1) {
			t.Errorf("the census of %q reads %s as %+v (found %v); want it in the database, through %s (%s), above the one-byte limit: %v", row.sql, target.table, got, ok, target.via, target.route, target.above)
		}
		if target.above {
			refusals++
			if !slices.ContainsFunc(entry.Refusals, func(refusal string) bool {
				return strings.HasPrefix(refusal, target.table+" is ") &&
					strings.Contains(refusal, aboveTheLimit+"; the migration reaches it through "+target.via+" ("+target.route+"), which no exemption and no bounded write admits")
			}) {
				t.Errorf("the census of %q refused %q; want %s refused for its size through %s (%s)", row.sql, entry.Refusals, target.table, target.via, target.route)
			}
		}
	}
	if row.unread != "" {
		refusals++
		start := codeRefusal(1)
		if !slices.ContainsFunc(entry.Refusals, func(refusal string) bool {
			if !strings.HasPrefix(refusal, start) || !strings.Contains(refusal, row.unread) {
				return false
			}
			for _, input := range row.inputs {
				if !namesInput(refusal, input) {
					return false
				}
			}
			return true
		}) {
			t.Errorf("the census of %q refused %q; want a refusal starting %q, saying %q and naming %v", row.sql, entry.Refusals, start, row.unread, row.inputs)
		}
	}
	if len(entry.Refusals) != refusals {
		t.Errorf("the census of %q refused %q; want %d refusals, those of its targets above the limit and of its code", row.sql, entry.Refusals, refusals)
	}
	for _, table := range row.notRead {
		if slices.ContainsFunc(lines, func(line string) bool {
			return strings.Contains(line, "touches "+table+":") || strings.Contains(line, "touches "+table+" through")
		}) {
			t.Errorf("the census of %q reads %s, which the statement does not lock:\n%s", row.sql, table, report)
		}
	}
	tables, err := CensusTables(ctx, conn, row.sql)
	var unread *UnreadError
	if err != nil && (row.unread == "" || !errors.As(err, &unread)) {
		t.Fatalf("CensusTables(%q): %v", row.sql, err)
	}
	for _, target := range row.targets {
		if want := (TouchedTable{Name: target.table, Route: target.route, Via: target.via, Conditional: target.conditional}); !slices.Contains(tables, want) {
			t.Errorf("CensusTables(%q) = %+v; want %+v", row.sql, tables, want)
		}
	}
	statements, err := statementsOfText(row.sql)
	if err != nil {
		t.Fatal(err)
	}
	read, err := readParsedCode(ctx, conn, nil, row.sql, statements, nil, newCodeReader(ctx, conn, nil), unfiredTriggers{})
	if err != nil {
		t.Fatal(err)
	}
	if names, err := firstLockNames(ctx, conn, read, nil); err != nil || !slices.Equal(names, row.firstLocks) {
		t.Errorf("the runner's first lock of %q takes %v (%v); want %v, the tables the statement's own reading names", row.sql, names, err, row.firstLocks)
	}
}

// locksTaken runs sql on conn in a transaction it rolls back, through COPY where copy holds its data
// or copyOut says it copies to stdout, and answers, by its regclass text, each relation of conn's
// database the session then holds a lock on, with its modes; it fails the test where Postgres
// refuses sql.
func locksTaken(t *testing.T, ctx context.Context, conn *pgx.Conn, sql, copy string, copyOut bool) map[string][]string {
	t.Helper()
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	switch {
	case copy != "":
		_, err = tx.Conn().PgConn().CopyFrom(ctx, strings.NewReader(copy), sql)
	case copyOut:
		_, err = tx.Conn().PgConn().CopyTo(ctx, io.Discard, sql)
	default:
		_, err = tx.Exec(ctx, sql)
	}
	if err != nil {
		t.Fatalf("Postgres refuses %q on the fixture: %v", sql, err)
	}
	rows, err := tx.Query(ctx, `
		select l.relation::regclass::text, l.mode from pg_locks l
		where l.pid = pg_backend_pid() and l.locktype = 'relation' and l.granted
			and l.database = (select oid from pg_database where datname = current_database())
		order by 1, 2`)
	if err != nil {
		t.Fatalf("read the locks of %q: %v", sql, err)
	}
	held := map[string][]string{}
	var relation, mode string
	if _, err := pgx.ForEachRow(rows, []any{&relation, &mode}, func() error {
		held[relation] = append(held[relation], mode)
		return nil
	}); err != nil {
		t.Fatalf("read the locks of %q: %v", sql, err)
	}
	return held
}

// mergeCopyFixtureSQL adds, beside codeBaseFixtureSQL's big, above the one-byte limit, and small,
// within it: ct_kin, an empty ordinary parent whose inheritance child ct_kin_c holds a row; and
// "Copy Scope"."Big.Target", a table of a quoted schema and a quoted name that holds a row.
const mergeCopyFixtureSQL = `
create table ct_kin (id int, note int) with (autovacuum_enabled = off);
create table ct_kin_c () inherits (ct_kin) with (autovacuum_enabled = off);
insert into ct_kin_c values (1, 0);
create schema "Copy Scope";
create table "Copy Scope"."Big.Target" (id int, note int) with (autovacuum_enabled = off);
insert into "Copy Scope"."Big.Target" values (1, 0);
`

// binaryCopyOfNoRow is the data of a copy … from stdin in the binary format that holds no row: the
// signature, the flags and the header extension's length, and the trailer.
const binaryCopyOfNoRow = "PGCOPY\n\xff\r\n\x00" + "\x00\x00\x00\x00" + "\x00\x00\x00\x00" + "\xff\xff"

// A merge and a copy … from lock their target ROW EXCLUSIVE, a merge whose actions write nothing
// too, and write it, though the statement's own reading names no table of them: the census reads
// the target as a table a route reaches, with the write kinds of the merge's actions or a copy's
// insert, so a target above the limit is refused for its size, with a route that names the
// statement and the write kind, and no exemption and no bounded write admits it. So it is for a
// merge at the top level, in a do block and in a function the migration calls, for a copy into a
// table of a quoted schema and name, and for a copy a called function makes from a file, which
// Postgres runs only for a role of pg_read_server_files, so that row runs only for such a role.
// The runner's first lock still takes none of them. The controls, a merge into an empty table and a copy into an
// empty ordinary parent, are read within the limit and refused nothing; Postgres routes no copied
// row into the parent's child, which the census does not read, and a copy to stdout is a read.
// A copy's data is no part of the statement, and Postgres reads each value with the input function
// of its column's type: a copy into an hstore column, of a table that holds no page, is refused once
// for hstore_in, a native no entry describes, and not for its size, with the columns listed and
// with none. A copy in the binary format runs each type's receive function, which the census does
// not read, and is refused; so is a copy from a program, which runs code the census cannot read and
// which Postgres runs only for a role of pg_execute_server_program, so that row runs only for such a
// role. Each row Postgres runs for the test's role runs on a copy of the fixture in a transaction rolled back,
// where the locks it holds are read.
func TestCensusSizesMergeAndCopyTargets(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t.Run("targets", func(t *testing.T) {
		conn, check := codeDatabases(t, ctx, mergeCopyFixtureSQL)
		var fileLocks, programLocks map[string]string
		var readsFiles, runsPrograms bool
		if err := conn.QueryRow(ctx, "select pg_has_role(current_user, 'pg_read_server_files', 'usage'), pg_has_role(current_user, 'pg_execute_server_program', 'usage')").Scan(&readsFiles, &runsPrograms); err != nil {
			t.Fatal(err)
		}
		if readsFiles {
			fileLocks = map[string]string{"big": "RowExclusiveLock"}
		}
		if runsPrograms {
			programLocks = map[string]string{"small": "RowExclusiveLock"}
		}
		const updated = "merge into big t using (values (1)) s(id) on t.id = s.id when matched then update set note = 2"
		runTargets(t, ctx, conn, check, []targetRow{
			{name: "a merge's update of an ordinary target", sql: updated + ";",
				locks:   map[string]string{"big": "RowExclusiveLock"},
				targets: []routedTarget{{table: "big", via: "the statement", route: "statement 1 updates big", above: true}}},
			{name: "a merge's insert and update", sql: "merge into big t using (values (1000)) s(id) on t.id = s.id when matched then update set note = 2 when not matched then insert (id, note) values (s.id, 0);",
				locks:   map[string]string{"big": "RowExclusiveLock"},
				targets: []routedTarget{{table: "big", via: "the statement", route: "statement 1 inserts into big", above: true}}},
			{name: "a merge whose action writes nothing", sql: "merge into big t using (values (1)) s(id) on t.id = s.id when matched then do nothing;",
				locks:   map[string]string{"big": "RowExclusiveLock"},
				targets: []routedTarget{{table: "big", via: "the statement", route: "statement 1 locks big", above: true}}},
			{name: "a merge in a do block", sql: "do $$ begin " + updated + "; end $$;",
				locks:   map[string]string{"big": "RowExclusiveLock"},
				targets: []routedTarget{{table: "big", via: "the statement", route: "statement 1 updates big", conditional: true, above: true}}},
			{name: "a merge a called function makes", sql: "create function ct_merge() returns void language sql as $$ " + updated + " $$;\nselect ct_merge();",
				locks:   map[string]string{"big": "RowExclusiveLock"},
				targets: []routedTarget{{table: "big", via: "code", route: "statement 2 calls ct_merge(), which updates big", conditional: true, above: true}}},
			{name: "a copy into an ordinary target", sql: "copy big (id, note) from stdin;", copy: "2000\t1\n",
				locks:   map[string]string{"big": "RowExclusiveLock"},
				targets: []routedTarget{{table: "big", via: "the statement", route: "statement 1 inserts into big", above: true}}},
			{name: "a copy into a table of a quoted schema and name", sql: `copy "Copy Scope"."Big.Target" from stdin;`, copy: "2\t0\n",
				locks:   map[string]string{`"Copy Scope"."Big.Target"`: "RowExclusiveLock"},
				targets: []routedTarget{{table: `"Copy Scope"."Big.Target"`, via: "the statement", route: `statement 1 inserts into "Copy Scope"."Big.Target"`, above: true}}},
			{name: "a copy from a file a called function makes, which needs pg_read_server_files to run",
				sql:     "create function ct_copy() returns void language sql as $$ copy big from '/dev/null' $$;\nselect ct_copy();",
				locks:   fileLocks,
				targets: []routedTarget{{table: "big", via: "code", route: "statement 2 calls ct_copy(), which inserts into big", conditional: true, above: true}}},
			{name: "a copy from a file in a do block, which needs pg_read_server_files to run", sql: "do $$ begin copy big from '/dev/null'; end $$;",
				locks:   fileLocks,
				targets: []routedTarget{{table: "big", via: "the statement", route: "statement 1 inserts into big", conditional: true, above: true}}},
			{name: "control: a merge into an empty target", sql: "merge into small t using (values (1)) s(id) on t.id = s.id when not matched then insert (id, note) values (s.id, 0);",
				locks:   map[string]string{"small": "RowExclusiveLock"},
				targets: []routedTarget{{table: "small", via: "the statement", route: "statement 1 inserts into small"}}},
			{name: "control: a copy into an empty ordinary parent reaches no child", sql: "copy ct_kin (id, note) from stdin;", copy: "2\t0\n",
				locks: map[string]string{"ct_kin": "RowExclusiveLock"}, notLocked: []string{"ct_kin_c"},
				targets: []routedTarget{{table: "ct_kin", via: "the statement", route: "statement 1 inserts into ct_kin"}}, notRead: []string{"ct_kin_c"}},
			{name: "control: a copy to stdout is a read", sql: "copy big to stdout;", copyOut: true,
				locks: map[string]string{"big": "AccessShareLock"}, notRead: []string{"big"}},
			{name: "a copy in the binary format", sql: "copy small from stdin (format binary);", copy: binaryCopyOfNoRow,
				locks:   map[string]string{"small": "RowExclusiveLock"},
				targets: []routedTarget{{table: "small", via: "the statement", route: "statement 1 inserts into small"}}, unread: "binary format"},
			{name: "a copy from a program, which needs pg_execute_server_program to run", sql: "copy small from program 'true';",
				locks: programLocks, targets: []routedTarget{{table: "small", via: "the statement", route: "statement 1 inserts into small"}}, unread: "program"},
		})
	})
	// hstore's own operators and types stay out of the other rows' fixture.
	t.Run("the input function of a copied column", func(t *testing.T) {
		conn, check := codeDatabases(t, ctx, hstoreFixtureSQL)
		hstore := []typeInput{{typ: "hstore", function: "hstore_in"}}
		hs := []routedTarget{{table: "hs", via: "the statement", route: "statement 1 inserts into hs"}}
		runTargets(t, ctx, conn, check, []targetRow{
			{name: "a copy that lists the column", sql: "copy hs (id, h) from stdin;", copy: "1\ta=>1\n",
				locks: map[string]string{"hs": "RowExclusiveLock"}, targets: hs, unread: "which reads a value for the column h of type hstore", inputs: hstore},
			{name: "a copy of every column", sql: "copy hs from stdin;", copy: "1\ta=>1\n",
				locks: map[string]string{"hs": "RowExclusiveLock"}, targets: hs, unread: "which reads a value for the column h of type hstore", inputs: hstore},
			{name: "a csv copy", sql: "copy hs from stdin (format csv);", copy: "1,a=>1\n",
				locks: map[string]string{"hs": "RowExclusiveLock"}, targets: hs, unread: "which reads a value for the column h of type hstore", inputs: hstore},
			{name: "control: a copy that omits the hstore column", sql: "copy hs (id) from stdin;", copy: "1\n",
				locks: map[string]string{"hs": "RowExclusiveLock"}, targets: hs},
		})
	})
	t.Run("copied domain checks and defaults", func(t *testing.T) {
		conn, check := codeDatabases(t, ctx, `
create function ct_guard(v int) returns boolean language plpgsql as $$ begin `+writesBig+`; return true; end $$;
create domain ct_domain as int check (ct_guard(value));
create table ct_domain_copy (v ct_domain) with (autovacuum_enabled = off);
create function ct_value() returns int language plpgsql as $$ begin `+writesBig+`; return 1; end $$;
create table ct_default_copy (v int default ct_value()) with (autovacuum_enabled = off);
`)
		for _, row := range []struct {
			name, sql, data, function string
		}{
			{"a copied domain value", "copy ct_domain_copy from stdin;", "1\n", "ct_guard"},
			{"a copied default marker", "copy ct_default_copy from stdin (default 'DEFAULT');", "DEFAULT\n", "ct_value"},
		} {
			t.Run(row.name, func(t *testing.T) {
				held := locksTaken(t, ctx, check, row.sql, row.data, false)
				if !slices.Contains(held["big"], "RowExclusiveLock") {
					t.Fatalf("Postgres runs %q and holds %v; want its %s body to write big", row.sql, held, row.function)
				}
				entry := censusOf(t, ctx, conn, []string{row.sql})[0]
				if len(entry.Refusals) != 1 || !refusalSays(entry, "big is ", aboveTheLimit, "through code (", row.function+"(", "which inserts into big") {
					t.Errorf("the census of %q refused %q; want only big refused through the %s body", row.sql, entry.Refusals, row.function)
				}
			})
		}
	})
}

// lockTargetsFixtureSQL adds ct_parent, a partitioned table with no partition; ct_child, which holds
// a row, and ct_empty_child, which holds none, for an attach partition; ct_base, an empty table; and
// the schema "Lock Scope" with "Root.Table", which holds a row, and "Empty.Parent", which holds none,
// for a create table … inherits.
const lockTargetsFixtureSQL = `
create table ct_parent (id int, note int) partition by range (id);
create table ct_child (id int, note int) with (autovacuum_enabled = off);
insert into ct_child values (1, 0);
create table ct_empty_child (id int, note int) with (autovacuum_enabled = off);
create table ct_base (id int, note int) with (autovacuum_enabled = off);
create schema "Lock Scope";
create table "Lock Scope"."Root.Table" (id int, note int) with (autovacuum_enabled = off);
insert into "Lock Scope"."Root.Table" values (1, 0);
create table "Lock Scope"."Empty.Parent" (id int, note int) with (autovacuum_enabled = off);
create table ct_dp (id int, note int) partition by range (id);
create table ct_dp_a partition of ct_dp for values from (0) to (100) with (autovacuum_enabled = off);
insert into ct_dp_a values (1, 0);
create table ct_default partition of ct_dp default with (autovacuum_enabled = off);
insert into ct_default values (1000, 0);
create table ct_old_kid () inherits ("Lock Scope"."Root.Table") with (autovacuum_enabled = off);
`

// holderReadTimeout is the lock_timeout of the holder rows' censuses, under which a read of a table
// another session holds ACCESS EXCLUSIVE gives up.
const holderReadTimeout = 200 * time.Millisecond

// An attach partition locks the partition it attaches ACCESS EXCLUSIVE, and scans it, and a create
// table … inherits locks each parent it names SHARE UPDATE EXCLUSIVE, though the statement's own
// reading names neither: the census reads each as a table a route reaches, with a route that names
// the statement, so it sizes it and judges its holders. A partition and a parent above the limit,
// a parent of a quoted schema and name among them, are refused for their size, at the top level and
// in a do block, and the empty ones are read within it and refused nothing. Where a later statement
// writes the partition through its new parent, the census reads it by that route, not the
// attach's. A long transaction holding the empty partition, or the empty quoted parent, refuses the
// migration, naming that table and its session, and so does a session holding the partition ACCESS
// EXCLUSIVE, whose lock the census's read of the partition waits out. The runner's first lock still
// takes only the table an alter table names. Each statement runs on a copy of the fixture in a
// transaction rolled back, where the locks it holds are read.
func TestCensusChecksAdditionalPartitionAndInheritanceLockTargets(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, check := codeDatabases(t, ctx, lockTargetsFixtureSQL)
	const (
		attach        = "alter table ct_parent attach partition ct_child for values from (0) to (100)"
		attachEmpty   = "alter table ct_parent attach partition ct_empty_child for values from (0) to (100);"
		inheritsRoot  = `create table ct_kid () inherits ("Lock Scope"."Root.Table", ct_base);`
		inheritsEmpty = `create table ct_kid () inherits ("Lock Scope"."Empty.Parent");`
	)
	attached := routedTarget{table: "ct_child", via: "the statement", route: "statement 1 attaches to ct_parent the partition ct_child", above: true}
	inDo := attached
	inDo.conditional = true
	runTargets(t, ctx, conn, check, []targetRow{
		{name: "an attached partition above the limit", sql: attach + ";",
			locks:   map[string]string{"ct_child": "AccessExclusiveLock", "ct_parent": "ShareUpdateExclusiveLock"},
			targets: []routedTarget{attached}, firstLocks: []string{"ct_parent"}},
		{name: "an attached partition in a do block", sql: "do $$ begin " + attach + "; end $$;",
			locks:   map[string]string{"ct_child": "AccessExclusiveLock", "ct_parent": "ShareUpdateExclusiveLock"},
			targets: []routedTarget{inDo}, firstLocks: []string{"ct_parent"}},
		{name: "control: an empty attached partition", sql: attachEmpty,
			locks:   map[string]string{"ct_empty_child": "AccessExclusiveLock", "ct_parent": "ShareUpdateExclusiveLock"},
			targets: []routedTarget{{table: "ct_empty_child", via: "the statement", route: "statement 1 attaches to ct_parent the partition ct_empty_child"}}, firstLocks: []string{"ct_parent"}},
		{name: "a partition a later statement writes through its new parent", sql: attach + ";\ninsert into ct_parent (id, note) values (2, 0);",
			locks:      map[string]string{"ct_child": "AccessExclusiveLock"},
			targets:    []routedTarget{{table: "ct_child", via: "an ancestor", route: "statement 2 inserts into ct_parent, which inserts into its partition ct_child", above: true}},
			firstLocks: []string{"ct_parent"}},
		{name: "every parent a create table inherits, of a quoted schema and name among them", sql: inheritsRoot,
			locks: map[string]string{`"Lock Scope"."Root.Table"`: "ShareUpdateExclusiveLock", "ct_base": "ShareUpdateExclusiveLock"},
			targets: []routedTarget{
				{table: `"Lock Scope"."Root.Table"`, via: "the statement", route: `statement 1 creates ct_kid as a child table of "Lock Scope"."Root.Table"`, above: true},
				{table: "ct_base", via: "the statement", route: "statement 1 creates ct_kid as a child table of ct_base"},
			}},
		{name: "an attach locks the existing default partition", sql: "alter table ct_dp attach partition ct_empty_child for values from (100) to (200);",
			locks: map[string]string{"ct_empty_child": "AccessExclusiveLock", "ct_default": "AccessExclusiveLock"},
			targets: []routedTarget{
				{table: "ct_empty_child", via: "the statement", route: "statement 1 attaches to ct_dp the partition ct_empty_child"},
				{table: "ct_default", via: "the statement", route: "statement 1 locks the default partition of ct_dp named ct_default", above: true},
			}, firstLocks: []string{"ct_dp"}},
		{name: "a detach locks its child and the default partition", sql: "alter table ct_dp detach partition ct_dp_a;",
			locks: map[string]string{"ct_dp_a": "AccessExclusiveLock", "ct_default": "AccessExclusiveLock"},
			targets: []routedTarget{
				{table: "ct_dp_a", via: "the statement", route: "statement 1 detaches from ct_dp the partition ct_dp_a", above: true},
				{table: "ct_default", via: "the statement", route: "statement 1 locks the default partition of ct_dp named ct_default", above: true},
			}, firstLocks: []string{"ct_dp"}},
		{name: "a create partition locks its parent and the default partition", sql: "create table ct_new partition of ct_dp for values from (100) to (200);",
			locks: map[string]string{"ct_dp": "AccessExclusiveLock", "ct_default": "AccessExclusiveLock"},
			targets: []routedTarget{
				{table: "ct_dp", via: "the statement", route: "statement 1 creates ct_new as a partition of ct_dp"},
				{table: "ct_default", via: "the statement", route: "statement 1 locks the default partition of ct_dp named ct_default", above: true},
			}},
		{name: "a detached and renamed default is not a later partition creation's default",
			sql:   "alter table ct_dp detach partition ct_default;\nalter table ct_default rename to ct_removed;\ncreate table ct_new partition of ct_dp for values from (100) to (200);",
			locks: map[string]string{"ct_removed": "AccessExclusiveLock"},
			targets: []routedTarget{
				{table: "ct_default", via: "the statement", route: "statement 1 detaches from ct_dp the partition ct_default", above: true},
				{table: "ct_dp", via: "the statement", route: "statement 3 creates ct_new as a partition of ct_dp"},
			}, notRead: []string{"ct_removed"}, firstLocks: []string{"ct_default", "ct_dp"}},
		{name: "an alter inherit locks its parent", sql: `alter table ct_empty_child inherit "Lock Scope"."Root.Table";`,
			locks:      map[string]string{`"Lock Scope"."Root.Table"`: "ShareUpdateExclusiveLock"},
			targets:    []routedTarget{{table: `"Lock Scope"."Root.Table"`, via: "the statement", route: `statement 1 adds the child table ct_empty_child to "Lock Scope"."Root.Table"`, above: true}},
			firstLocks: []string{"ct_empty_child"}},
		{name: "control: no inherit only reads its parent", sql: `alter table ct_old_kid no inherit "Lock Scope"."Root.Table";`,
			locks:   map[string]string{`"Lock Scope"."Root.Table"`: "AccessShareLock"},
			notRead: []string{`"Lock Scope"."Root.Table"`}, firstLocks: []string{"ct_old_kid"}},
	})
	const long = 5 * time.Millisecond
	for _, row := range []struct {
		name, sql string
		// hold is the statement the holder's open transaction runs, and table the table it holds.
		hold, table string
		// route is the census's route to table, and lock the mode the migration takes on it.
		route, lock string
		// waitedOut says the holder's lock is one the census's read of table waits out, so the
		// census refuses that read beside the holder.
		waitedOut bool
	}{
		{name: "a long holder of an attached partition", sql: attachEmpty, hold: "lock table ct_empty_child in access share mode", table: "ct_empty_child",
			route: "statement 1 attaches to ct_parent the partition ct_empty_child", lock: "AccessExclusiveLock"},
		{name: "an access exclusive holder of an attached partition", sql: attachEmpty, hold: "lock table ct_empty_child in access exclusive mode", table: "ct_empty_child",
			route: "statement 1 attaches to ct_parent the partition ct_empty_child", lock: "AccessExclusiveLock", waitedOut: true},
		{name: "a long holder of a parent a create table inherits", sql: inheritsEmpty, hold: `lock table "Lock Scope"."Empty.Parent" in share update exclusive mode`, table: `"Lock Scope"."Empty.Parent"`,
			route: `statement 1 creates ct_kid as a child table of "Lock Scope"."Empty.Parent"`, lock: "ShareUpdateExclusiveLock"},
		{name: "a long holder of the default partition", sql: "alter table ct_dp attach partition ct_empty_child for values from (100) to (200);",
			hold: "lock table ct_default in access share mode", table: "ct_default",
			route: "statement 1 locks the default partition of ct_dp named ct_default", lock: "AccessExclusiveLock"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if held := locksTaken(t, ctx, check, row.sql, "", false); !slices.Contains(held[row.table], row.lock) {
				t.Errorf("Postgres runs %q and holds %v; want %s on %s", row.sql, held, row.lock, row.table)
			}
			pid := holding(t, ctx, conn, row.hold, long)
			migration := Migration{Version: 2, Name: "0002_row.up.sql", SQL: row.sql}
			report, err := Locking{Timeout: holderReadTimeout}.Census(ctx, conn, []Migration{migration}, "schema_migrations", CensusOptions{TableLimit: CensusTableLimit, LongTransaction: long})
			if err != nil {
				t.Fatalf("census: %v", err)
			}
			entry := report.Pending[0]
			named := fmt.Sprintf("pid %d (", pid)
			want := 1
			if !refusalSays(entry, named, "has held a lock on "+row.table+" for ", "longer than "+long.String()) {
				t.Errorf("the census of %q refused %q; want the holder, pid %d, refused on %s, which it holds", row.sql, entry.Refusals, pid, row.table)
			}
			if row.waitedOut {
				want++
				if !refusalSays(entry, "could not read "+row.table+" within "+holderReadTimeout.String()+" (SQLSTATE 55P03); ", named) {
					t.Errorf("the census of %q refused %q; want its read of %s refused for the lock of the holder, pid %d", row.sql, entry.Refusals, row.table, pid)
				}
			}
			if len(entry.Refusals) != want {
				t.Errorf("the census of %q refused %q; want %d refusals, of the holder of %s and of any read of it the holder's lock ends", row.sql, entry.Refusals, want, row.table)
			}
			got, ok := tableNamed(entry, row.table)
			if !ok || !got.Exists || got.Route != row.route || got.Via != "the statement" || !slices.ContainsFunc(got.Holders, func(s Session) bool { return s.PID == pid }) {
				t.Errorf("the census of %q reads %s as %+v (found %v); want it through the statement (%s), held by pid %d", row.sql, row.table, got, ok, row.route, pid)
			}
		})
	}
	t.Run("a failed necessary default-partition lookup is returned", func(t *testing.T) {
		const sql = "alter table p attach partition c for values from (0) to (100);"
		statements, err := statementsOfText(sql)
		if err != nil {
			t.Fatal(err)
		}
		code := newCodeReader(ctx, refusingCatalogQuerier{}, nil)
		code.ready, code.path = true, []string{"public"}
		_, err = readParsedCode(ctx, refusingCatalogQuerier{}, nil, sql, statements, nil, code, unfiredTriggers{})
		if err == nil || !strings.Contains(err.Error(), "unexpected catalog query") {
			t.Errorf("readParsedCode(%q) = %v; want the failed necessary lookup returned", sql, err)
		}
	})
}

// holding opens a session on conn's database whose transaction runs hold and stays open until the
// test ends, waits until that transaction is open long, and answers the session's process id.
func holding(t *testing.T, ctx context.Context, conn *pgx.Conn, hold string, long time.Duration) uint32 {
	t.Helper()
	holder, err := pgx.ConnectConfig(ctx, conn.Config())
	if err != nil {
		t.Fatalf("connect the holder: %v", err)
	}
	t.Cleanup(func() { holder.Close(context.Background()) })
	tx, err := holder.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder's transaction: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(ctx, hold); err != nil {
		t.Fatalf("the holder's %s: %v", hold, err)
	}
	pid := holder.PgConn().PID()
	testwait.Until(t, "the holder's transaction to be open "+long.String(), func() (time.Duration, bool) {
		var age time.Duration
		if err := conn.QueryRow(ctx, "select clock_timestamp() - xact_start from pg_stat_activity where pid = $1", pid).Scan(&age); err != nil {
			t.Fatalf("read the holder's transaction age: %v", err)
		}
		return age, age >= long
	})
	return pid
}
