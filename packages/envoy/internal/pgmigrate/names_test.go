package pgmigrate

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// spelling is one way a migration can write the name of a relation in the public schema that
// Postgres resolves to the same relation as the plain, lower-case name: spell gives the spelled
// name for a plain one.
type spelling struct {
	name  string
	spell func(name string) string
}

// spellingsOfPublic are the spellings of a name of the public schema that Postgres resolves as it
// resolves the plain name: spaces or comments around the dot, the name quoted, the schema and the
// name quoted, and the whole name in upper case, which Postgres folds.
var spellingsOfPublic = []spelling{
	{"spaces around the dot", func(name string) string { return "public . " + name }},
	{"comments around the dot", func(name string) string { return "public/**/./**/" + name }},
	{"the name quoted", func(name string) string { return `public."` + name + `"` }},
	{"the schema and the name quoted", func(name string) string { return `"public"."` + name + `"` }},
	{"upper case", func(name string) string { return strings.ToUpper("public." + name) }},
}

// statementPlace is where a statement stands in a migration: at its top level, or in a DO block's
// body, which the census reads as statements too.
type statementPlace struct {
	name string
	wrap func(statement string) string
}

var statementPlaces = []statementPlace{
	{"top level", func(statement string) string { return statement }},
	{"inside a do block", func(statement string) string { return "do $$ begin " + statement + "; end $$" }},
}

// touchedForms are the statement forms TouchedTables reads a table from, each with %s where the
// table's name goes.
var touchedForms = []struct{ name, sql string }{
	{"alter table", "alter table %s add column c int"},
	{"create index on", "create index i on %s (id)"},
	{"drop table", "drop table %s"},
	{"truncate", "truncate %s"},
	{"create trigger on", "create trigger trg before insert on %s for each row execute function f()"},
	{"drop trigger on", "drop trigger trg on %s"},
	{"update", "update %s set c = 1 where id = 1"},
	{"update with an alias", "update %s as x set c = 1 where x.id = 1"},
	{"update with a bare alias", "update %s x set c = 1"},
	{"delete", "delete from %s where id = 1"},
	{"insert", "insert into %s (id) values (1)"},
	{"insert on conflict do update", "insert into %s (id) values (1) on conflict (id) do update set id = excluded.id"},
	{"lock", "lock table %s in access exclusive mode"},
	{"references in a create table", "create table k (id int references %s (id))"},
	{"references in an alter table", "alter table k add column t_id int references %s (id)"},
}

// TouchedTables reads every spelling of a table of the public schema as the plain name, for each
// statement form it reads, at the top level and inside a DO block's body: spaces or comments
// around the dot, a quoted name, a quoted schema and name, and the name in upper case, which
// Postgres folds, each resolve to the table the plain name resolves to, so the census must size
// and judge that table. Each plain statement names t. A quoted name keeps its case, and a quote
// doubled inside it is one quote of the name, so "T" and "we""ird" read as those tables and not as
// t; and a name of another schema keeps its schema, so other . t and "other".t read other.t. Each
// form and place runs one subtest for the plain name and one for each spelling.
func TestTouchedTablesReadsEverySpellingOfANameAsThePlainName(t *testing.T) {
	t.Parallel()
	others := []struct{ name, spelled, reads string }{
		{"a quoted upper-case name", `"T"`, `"T"`},
		{"a quoted name holding a quote", `"we""ird"`, `"we""ird"`},
		{"another schema with spaces around the dot", "other . t", "other.t"},
		{"another schema quoted", `"other".t`, "other.t"},
	}
	for _, form := range touchedForms {
		for _, place := range statementPlaces {
			t.Run(form.name+"/"+place.name, func(t *testing.T) {
				plain := place.wrap(fmt.Sprintf(form.sql, "t"))
				want := TouchedTables(plain)
				t.Run("plain", func(t *testing.T) {
					if !slices.Contains(want, "t") {
						t.Errorf("TouchedTables(%q) = %q, want t among them", plain, want)
					}
				})
				for _, s := range spellingsOfPublic {
					t.Run(s.name, func(t *testing.T) {
						spelled := place.wrap(fmt.Sprintf(form.sql, s.spell("t")))
						if got := TouchedTables(spelled); !slices.Equal(got, want) {
							t.Errorf("TouchedTables(%q) = %q, want %q, as TouchedTables(%q) reads", spelled, got, want, plain)
						}
					})
				}
				for _, other := range others {
					t.Run(other.name, func(t *testing.T) {
						spelled := place.wrap(fmt.Sprintf(form.sql, other.spelled))
						var named []string
						for _, name := range want {
							if name == "t" {
								name = other.reads
							}
							named = append(named, name)
						}
						slices.Sort(named)
						if got := TouchedTables(spelled); !slices.Equal(got, named) {
							t.Errorf("TouchedTables(%q) = %q, want %q", spelled, got, named)
						}
					})
				}
			})
		}
	}
}

// spellingFixtureSQL is the database the census judges each spelling of a name against. big is
// above the one-byte limit with rows, and has a primary key, the index big_note and the trigger
// big_noop, disabled so that a bounded write of big needs no review of its function; refs
// references big; gone is a table of its own for drop table. Autovacuum is off on each, so no
// vacuum holds a lock on a table or changes its size between two censuses.
const spellingFixtureSQL = `
create table schema_migrations (version bigint primary key);
insert into schema_migrations (version) values (1);
create table big (id int primary key, note int) with (autovacuum_enabled = off);
insert into big select g, g from generate_series(1, 100) g;
create index big_note on big (note);
create function big_noop() returns trigger language plpgsql as $$ begin return null; end $$;
create trigger big_noop after insert on big for each row execute function big_noop();
alter table big disable trigger big_noop;
create table refs (id int primary key, big_id int references big (id)) with (autovacuum_enabled = off);
insert into refs select g, g from generate_series(1, 10) g;
create table gone (id int primary key) with (autovacuum_enabled = off);
insert into gone values (1);
`

// spellingHolder is the application name of the session that holds ACCESS SHARE on the fixture's
// tables while the census judges each spelling.
const spellingHolder = "spelling holder"

// spellingForm is one statement form the census reads a name from. sql has %s where the spelled
// name goes; relation is the plain name the spellings spell: the table big, the table gone, the
// index big_note or the new table newt. named is the table whose report line must name the lock
// holder. then is a later pending migration of the census, "" for none, and line a fragment of a
// report line the plain census must print besides, "" for none.
type spellingForm struct {
	name, sql, relation, named, then, line string
}

// migrations are the pending migrations of the form with name in place of %s, the form's own
// statement at place.
func (f spellingForm) migrations(place statementPlace, name string) []string {
	sqls := []string{place.wrap(fmt.Sprintf(f.sql, name))}
	if f.then != "" {
		sqls = append(sqls, f.then)
	}
	return sqls
}

// spellingForms are the statement forms of the census test, each valid on spellingFixtureSQL. A
// created table touches no existing table under its own name, so its name shows only where a
// later pending migration's delete reaches it through the foreign key it adds.
var spellingForms = []spellingForm{
	{name: "alter table", sql: "alter table %s add column extra int", relation: "big", named: "big"},
	{name: "create index on", sql: "create index big_extra on %s (note)", relation: "big", named: "big"},
	{name: "drop table", sql: "drop table %s", relation: "gone", named: "gone"},
	{name: "truncate", sql: "truncate %s cascade", relation: "big", named: "big"},
	{name: "create trigger on", sql: "create trigger big_extra after update on %s for each row execute function big_noop()", relation: "big", named: "big"},
	{name: "drop trigger on", sql: "drop trigger big_noop on %s", relation: "big", named: "big"},
	{name: "update by its primary key", sql: "update %s set note = 0 where id = 1", relation: "big", named: "big"},
	{name: "update with an alias by its primary key", sql: "update %s as b set note = 0 where b.id = 1", relation: "big", named: "big"},
	{name: "delete", sql: "delete from %s where id = 100", relation: "big", named: "big"},
	{name: "insert of one literal row", sql: "insert into %s (id, note) values (1000, 1)", relation: "big", named: "big"},
	{name: "insert on conflict do update", sql: "insert into %s (id, note) values (1, 1) on conflict (id) do update set note = excluded.note", relation: "big", named: "big"},
	{name: "lock table", sql: "lock table %s in share row exclusive mode", relation: "big", named: "big"},
	{name: "references in a create table", sql: "create table big_child (id int primary key, big_id int references %s (id))", relation: "big", named: "big"},
	{name: "references in an alter table", sql: "alter table refs add column big2_id int references %s (id)", relation: "big", named: "big"},
	{name: "drop index", sql: "drop index %s", relation: "big_note", named: "big"},
	{name: "alter index rename", sql: "alter index %s rename to big_note_renamed", relation: "big_note", named: "big"},
	{name: "create table", sql: "create table %s (id int primary key, big_id int references big (id) on delete cascade)", relation: "newt", named: "big",
		then: "delete from big where id = 100", line: "touches newt through a foreign key with big: not in the database yet"},
}

// The census reads every spelling of a table or an index of the public schema as the plain name,
// and so sizes and judges the relation it names exactly as it does under the plain name: spaces or
// comments around the dot, the name quoted, the schema and the name quoted, and the name in upper
// case, for each statement form the census reads, at the top level and inside a DO block's body.
// A session holds ACCESS SHARE on big and gone for the whole test, in a transaction younger than
// the census's hour, so each census reads a holder and refuses none for its age. For each form and
// place the census of the plain name prints a line for the table it names, with the holder, so
// the spellings are compared with a census that read the table; each spelling's census must print
// the same report, its holder's transaction age aside, and hold the same refusals, the same
// exemption, the same bounded writes and the same holders by pid. Each migration also runs on a
// second copy of the fixture that no session holds, in a transaction the test rolls back, and
// must lock the relation it spells above ACCESS SHARE, so each spelling is one Postgres accepts
// and resolves to that relation.
func TestCensusReadsEverySpellingOfATableAsThePlainNameAndJudgesItAlike(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := fixtureDatabase(t, ctx, "pgmigrate_spelling", "spelling tests", spellingFixtureSQL)
	check := fixtureDatabase(t, ctx, "pgmigrate_spelling_check", "spelling tests", spellingFixtureSQL)
	holder := holdAccessShare(t, ctx, conn, "big", "gone")
	options := CensusOptions{TableLimit: 1, LongTransaction: time.Hour}
	for _, form := range spellingForms {
		for _, place := range statementPlaces {
			t.Run(form.name+"/"+place.name, func(t *testing.T) {
				plainSQLs := form.migrations(place, form.relation)
				report, err := censusWith(ctx, conn, plainSQLs, options)
				if err != nil {
					t.Fatalf("the census of %q: %v", plainSQLs, err)
				}
				plain := judgementOf(report)
				t.Run("plain", func(t *testing.T) {
					var out strings.Builder
					report.Write(&out)
					lines := strings.Split(out.String(), "\n")
					holds := fmt.Sprintf("pid %d (", holder)
					if !slices.ContainsFunc(lines, func(line string) bool {
						return strings.Contains(line, "touches "+form.named+": ") && strings.Contains(line, holds)
					}) {
						t.Errorf("the census of %q prints no line for %s naming the holder %s:\n%s", plainSQLs, form.named, holds, out.String())
					}
					if form.line != "" && !slices.ContainsFunc(lines, func(line string) bool { return strings.Contains(line, form.line) }) {
						t.Errorf("the census of %q prints no line with %q:\n%s", plainSQLs, form.line, out.String())
					}
					requireResolves(t, ctx, check, plainSQLs, form.relation)
				})
				for _, s := range spellingsOfPublic {
					t.Run(s.name, func(t *testing.T) {
						sqls := form.migrations(place, s.spell(form.relation))
						requireResolves(t, ctx, check, sqls, form.relation)
						report, err := censusWith(ctx, conn, sqls, options)
						if err != nil {
							t.Fatalf("the census of %q: %v", sqls, err)
						}
						if got := judgementOf(report); !slices.Equal(got, plain) {
							t.Errorf("the census of %q judged\n\t%s\nwhere the census of %q judged\n\t%s",
								sqls, strings.Join(got, "\n\t"), plainSQLs, strings.Join(plain, "\n\t"))
						}
					})
				}
			})
		}
	}
}

// holdAccessShare opens a session on conn's database, named spellingHolder, whose transaction
// holds ACCESS SHARE on each of tables until the test ends, and answers its pid.
func holdAccessShare(t *testing.T, ctx context.Context, conn *pgx.Conn, tables ...string) uint32 {
	t.Helper()
	config := conn.Config()
	config.RuntimeParams["application_name"] = spellingHolder
	holder, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect the holder: %v", err)
	}
	t.Cleanup(func() { holder.Close(context.Background()) })
	tx, err := holder.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder's transaction: %v", err)
	}
	if _, err := tx.Exec(ctx, "lock table "+strings.Join(tables, ", ")+" in access share mode"); err != nil {
		t.Fatalf("lock %s: %v", strings.Join(tables, ", "), err)
	}
	return holder.PgConn().PID()
}

// censusWith runs one census of sqls as pending migrations numbered from 2, after the version 1
// the fixture records, under options, and answers its report.
func censusWith(ctx context.Context, conn *pgx.Conn, sqls []string, options CensusOptions) (*Report, error) {
	migrations := make([]Migration, len(sqls))
	for i, sql := range sqls {
		version := i + 2
		migrations[i] = Migration{Version: version, Name: fmt.Sprintf("%04d_row.up.sql", version), SQL: sql}
	}
	report, err := Census(ctx, conn, migrations, "schema_migrations", options)
	if err != nil {
		return nil, err
	}
	if len(report.Pending) != len(migrations) {
		return nil, fmt.Errorf("the census read %d pending migrations, want %d", len(report.Pending), len(migrations))
	}
	return report, nil
}

// heldFor is a lock holder's transaction age as a Session prints it, the one part of a census that
// differs between two censuses of a database no session writes.
var heldFor = regexp.MustCompile(`transaction open [^)]*`)

// judgementOf is what a census judged, as lines that two censuses of one table under two spellings
// must hold alike: each line Report.Write prints, then each pending migration's exemption and
// refusals, and each of its tables' bounded writes and holders by pid, each holder's transaction
// age masked.
func judgementOf(report *Report) []string {
	var out strings.Builder
	report.Write(&out)
	var lines []string
	for _, line := range strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n") {
		lines = append(lines, heldFor.ReplaceAllString(line, "transaction open …"))
	}
	for _, entry := range report.Pending {
		name := entry.Migration.Name
		lines = append(lines, fmt.Sprintf("%s: exemption %q, concurrent index %v", name, entry.TableSizeExemption, entry.ConcurrentIndex))
		for _, refusal := range entry.Refusals {
			lines = append(lines, name+": refusal: "+heldFor.ReplaceAllString(refusal, "transaction open …"))
		}
		for _, table := range entry.Tables {
			pids := make([]uint32, len(table.Holders))
			for i, holder := range table.Holders {
				pids[i] = holder.PID
			}
			lines = append(lines, fmt.Sprintf("%s: table %s through %q: bounded writes %d, triggers %q, holders %v", name, table.Name, table.Through, table.BoundedWrites, table.Triggers, pids))
		}
	}
	return lines
}

// requireResolves runs sqls, in order, in a transaction on conn that it rolls back, and fails the
// test unless Postgres runs each and the transaction then holds a lock above ACCESS SHARE on the
// relation the plain name relation resolves to (after the statements, for a relation they create).
// A spelling that runs and locks that relation is one Postgres accepts and resolves to it.
func requireResolves(t *testing.T, ctx context.Context, conn *pgx.Conn, sqls []string, relation string) {
	t.Helper()
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	const resolve = "select coalesce(to_regclass($1)::oid, 0)"
	var oid uint32
	if err := tx.QueryRow(ctx, resolve, relation).Scan(&oid); err != nil {
		t.Fatalf("resolve %s: %v", relation, err)
	}
	for _, sql := range sqls {
		if _, err := tx.Exec(ctx, sql); err != nil {
			t.Errorf("Postgres refuses %q on the fixture: %v", sql, err)
			return
		}
	}
	if oid == 0 {
		if err := tx.QueryRow(ctx, resolve, relation).Scan(&oid); err != nil {
			t.Fatalf("resolve %s: %v", relation, err)
		}
		if oid == 0 {
			t.Errorf("%q runs on the fixture and leaves no relation %s", sqls, relation)
			return
		}
	}
	var locked bool
	if err := tx.QueryRow(ctx, `select exists (select from pg_locks
		where pid = pg_backend_pid() and locktype = 'relation' and relation = $1 and mode <> 'AccessShareLock')`, oid).Scan(&locked); err != nil {
		t.Fatalf("read the locks of %q: %v", sqls, err)
	}
	if !locked {
		t.Errorf("%q runs on the fixture and locks %s in no mode above ACCESS SHARE, so it does not name that relation", sqls, relation)
	}
}

// relationSizes reads the pg_total_relation_size of each relation of names, each resolved as the
// catalog resolves a name, by its text.
func relationSizes(t *testing.T, ctx context.Context, conn *pgx.Conn, names ...string) map[string]int64 {
	t.Helper()
	sizes := make(map[string]int64, len(names))
	for _, name := range names {
		var size int64
		if err := conn.QueryRow(ctx, "select pg_total_relation_size($1::text::regclass)", name).Scan(&size); err != nil {
			t.Fatalf("read the size of %s: %v", name, err)
		}
		sizes[name] = size
	}
	return sizes
}

// quotedNameFixtureSQL holds two tables whose names differ only in case, "Name" and name, of
// clearly different sizes, so a census that reads one for the other sizes the wrong table.
const quotedNameFixtureSQL = `
create table schema_migrations (version bigint primary key);
insert into schema_migrations (version) values (1);
create table "Name" (id int primary key, pad int) with (autovacuum_enabled = off);
insert into "Name" select g, g from generate_series(1, 2000) g;
create table name (id int primary key) with (autovacuum_enabled = off);
insert into name values (1);
`

// The census reads a quoted name as written and an unquoted name folded to lower case, as
// Postgres resolves them: an insert into "Name" touches the table "Name", sized as that table,
// and the report names it "Name"; an insert into Name, unquoted, touches name, sized as name.
// Neither census reads the other table. The two tables differ in size, so a census that read one
// for the other would size it wrong.
func TestCensusReadsAQuotedNameAsWrittenAndAnUnquotedNameFolded(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := fixtureDatabase(t, ctx, "pgmigrate_quoted_name", "name tests", quotedNameFixtureSQL)
	sizes := relationSizes(t, ctx, conn, `"Name"`, "name")
	if sizes[`"Name"`] == sizes["name"] {
		t.Fatalf("the fixture's tables are each %d bytes; want two sizes", sizes["name"])
	}
	for _, row := range []struct{ name, sql, reads, other string }{
		{"a quoted name", `insert into "Name" (id) values (5000)`, `"Name"`, "name"},
		{"an unquoted name", "insert into Name (id) values (5000)", "name", `"Name"`},
	} {
		t.Run(row.name, func(t *testing.T) {
			pending := censusOf(t, ctx, conn, []string{row.sql})
			entry := pending[0]
			table, ok := tableNamed(entry, row.reads)
			if !ok || !table.Exists || table.Bytes != sizes[row.reads] {
				t.Errorf("the census of %q read %s as %+v (found %v); want it in the database, %d bytes", row.sql, row.reads, table, ok, sizes[row.reads])
			}
			if other, ok := tableNamed(entry, row.other); ok {
				t.Errorf("the census of %q read %s too, as %+v", row.sql, row.other, other)
			}
			out := reportOf(pending)
			if !strings.Contains(out, "touches "+row.reads+": ") {
				t.Errorf("the report of %q names no line touches %s:\n%s", row.sql, row.reads, out)
			}
		})
	}
}

// otherSchemaFixtureSQL holds t in the public schema and t in the schema other, of clearly
// different sizes, so a census that reads one for the other sizes the wrong table.
const otherSchemaFixtureSQL = `
create table schema_migrations (version bigint primary key);
insert into schema_migrations (version) values (1);
create table t (id int primary key, pad int) with (autovacuum_enabled = off);
insert into t values (1, 1);
create schema other;
create table other.t (id int primary key, pad int) with (autovacuum_enabled = off);
insert into other.t select g, g from generate_series(1, 2000) g;
`

// The census reads a name of a schema other than public with its schema, and sizes it from the
// catalog as that table, under each spelling Postgres resolves to it: other . t, "other".t and
// other."t" are each read as other.t, its size is other.t's and not public t's, and the census
// does not read public t. With the one-byte limit, it then refuses or admits other.t under each
// spelling exactly as under the plain other.t: the same refusals and the same bounded writes, for
// a bounded insert and for an update of every row.
func TestCensusReadsANameInAnotherSchemaWithItsSchema(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := fixtureDatabase(t, ctx, "pgmigrate_other_schema", "name tests", otherSchemaFixtureSQL)
	sizes := relationSizes(t, ctx, conn, "t", "other.t")
	if sizes["t"] == sizes["other.t"] {
		t.Fatalf("the fixture's tables are each %d bytes; want two sizes", sizes["t"])
	}
	readsOtherT := func(t *testing.T, sql string, entry MigrationCensus) TableCensus {
		t.Helper()
		table, ok := tableNamed(entry, "other.t")
		if !ok || !table.Exists || table.Bytes != sizes["other.t"] {
			t.Errorf("the census of %q read other.t as %+v (found %v); want it in the database, %d bytes, where t is %d", sql, table, ok, sizes["other.t"], sizes["t"])
		}
		if public, ok := tableNamed(entry, "t"); ok {
			t.Errorf("the census of %q read public t, as %+v", sql, public)
		}
		return table
	}
	for _, write := range []struct{ name, sql string }{
		{"a bounded insert", "insert into %s (id, pad) values (5000, 1)"},
		{"an update of every row", "update %s set pad = 0"},
	} {
		t.Run(write.name, func(t *testing.T) {
			plainSQL := fmt.Sprintf(write.sql, "other.t")
			plain := censusOf(t, ctx, conn, []string{plainSQL})[0]
			plainTable, _ := tableNamed(plain, "other.t")
			t.Run("plain", func(t *testing.T) {
				readsOtherT(t, plainSQL, plain)
			})
			for _, s := range []struct{ name, spelled string }{
				{"spaces around the dot", "other . t"},
				{"the schema quoted", `"other".t`},
				{"the name quoted", `other."t"`},
			} {
				t.Run(s.name, func(t *testing.T) {
					sql := fmt.Sprintf(write.sql, s.spelled)
					entry := censusOf(t, ctx, conn, []string{sql})[0]
					table := readsOtherT(t, sql, entry)
					if !slices.Equal(entry.Refusals, plain.Refusals) || table.BoundedWrites != plainTable.BoundedWrites {
						t.Errorf("the census of %q refused %q with %d bounded writes; the census of %q refused %q with %d",
							sql, entry.Refusals, table.BoundedWrites, plainSQL, plain.Refusals, plainTable.BoundedWrites)
					}
				})
			}
		})
	}
}

// unreadFixtureSQL holds two small tables, t and notes, so that with a high limit no refusal but
// the reader's stands.
const unreadFixtureSQL = `
create table schema_migrations (version bigint primary key);
insert into schema_migrations (version) values (1);
create table t (id int primary key) with (autovacuum_enabled = off);
insert into t values (1);
create table notes (id int primary key) with (autovacuum_enabled = off);
`

// cascadeFixtureSQL adds to unreadFixtureSQL, for the cascade rows of
// TestCensusRefusesAStatementItCannotRead, objects with dependents on small tables:
// the enum mood, the type of moods.m; the function f, the default of fdefault.n; the extension
// hstore, whose type is that of hs.h; the view v, whose row type is that of vholder.vv; the schema
// s, which holds the table s.kept; the table p, whose primary key and unique column code the two
// foreign keys of child reference; the domain d, the type of dt.x, with its check d_pos; and rt,
// the composite type of the typed table tt, whose descendant is tt_child.
const cascadeFixtureSQL = `
create type mood as enum ('ok');
create table moods (id int, m mood) with (autovacuum_enabled = off);
create function f() returns int language sql immutable as 'select 7';
create table fdefault (id int, n int default f()) with (autovacuum_enabled = off);
create extension hstore;
create table hs (id int, h hstore) with (autovacuum_enabled = off);
create view v as select id from t;
create table vholder (id int, vv v) with (autovacuum_enabled = off);
create schema s;
create table s.kept (id int) with (autovacuum_enabled = off);
create table p (id int primary key, code int unique) with (autovacuum_enabled = off);
create table child (id int, p_id int references p (id), code int references p (code)) with (autovacuum_enabled = off);
create domain d as int constraint d_pos check (value > 0);
create table dt (x d) with (autovacuum_enabled = off);
create type rt as (a int, b int);
create table tt of rt with (autovacuum_enabled = off);
create table tt_child () inherits (tt) with (autovacuum_enabled = off);
`

// A migration whose tables the census cannot read is refused, once, with the statement and the
// reason, and not admitted: a text the parser refuses, and a DO block whose body runs dynamic SQL
// the census cannot resolve (an EXECUTE of a name the body reads from a table or of a string a
// query answers, or a cursor opened for EXECUTE of a name read from a table), whose body is not
// PL/pgSQL, or that is in another language. An EXECUTE whose SQL is made of constants and known
// schema values alone (a string literal, a format(…) of literals and current_schema()) is no such
// statement: the census resolves it and reads the statement it runs, as it reads that statement
// written in the body. Each migration first inserts into notes, so the DO block is its second
// statement, which the refusal names; a text that does not parse names no statement. The tables
// are small and the limit high, so the reader's refusal is the only one. Each body that Postgres
// runs runs on the fixture, in a transaction the test rolls back, so its refusal is for the
// dynamic SQL it runs and not for a body Postgres refuses. Each row has a control, the same
// migration with a DO block that writes t in plain SQL, which the census refuses nothing for,
// which reads t as touched only in a DO block's body (CensusTables, Conditional), and which runs
// on the fixture.
//
// A drop or alter with cascade is such a statement too (changesWithCascade): Postgres changes or
// drops its dependents, on tables it locks, and the census does not read those. Each such row,
// the second statement of its migration, is refused once, saying that the census does not read
// what the cascade changes or drops. The rows run on a database of their own, loaded with
// cascadeFixtureSQL too. For each row that names a dependent table, Postgres runs it on the fixture
// in a transaction the test rolls back, and locks that table ACCESS EXCLUSIVE, which CensusTables
// does not read. The domain constraint, policy and subscription rows do not run; their objects
// need not exist. Each cascade row has a control, the same statement without cascade:
// CensusTables reads it as main read it (atMainCensusTables), and the census refuses nothing for
// it. A drop owned or reassign owned is refused with or without cascade: the census does not read
// which objects the role owns. Those roles need not exist either.
func TestCensusRefusesAStatementItCannotRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := fixtureDatabase(t, ctx, "pgmigrate_unread", "unread-statement tests", unreadFixtureSQL)
	options := CensusOptions{TableLimit: 1 << 30, LongTransaction: time.Hour}
	const (
		first    = "insert into notes (id) values (1);\n"
		inserts  = first + "do $$ begin insert into t (id) values (2); end $$"
		deletes  = first + "do $$ begin delete from t; end $$"
		ofText   = "the census cannot read the tables of the migration: "
		ofSecond = "the census cannot read the tables of statement 2 of the migration ("
	)
	runs := func(t *testing.T, sql string) {
		t.Helper()
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, sql); err != nil {
			t.Errorf("Postgres refuses %q on the fixture: %v", sql, err)
		}
	}
	// readsT holds sql to what the census reads of a DO block that writes t in its body: no
	// refusal, and t touched only in the body. It answers the census's reading of sql.
	readsT := func(t *testing.T, sql string) []TouchedTable {
		t.Helper()
		report, err := censusWith(ctx, conn, []string{sql}, options)
		if err != nil {
			t.Fatalf("the census of %q: %v", sql, err)
		}
		if refusals := report.Pending[0].Refusals; len(refusals) != 0 {
			t.Errorf("the census of %q refused %q; want no refusal", sql, refusals)
		}
		tables, err := CensusTables(ctx, conn, sql)
		if err != nil || !slices.Contains(tables, TouchedTable{Name: "t", Conditional: true}) {
			t.Errorf("CensusTables(%q) = %+v, %v; want t, touched in a DO block's body", sql, tables, err)
		}
		runs(t, sql)
		return tables
	}
	// Each row's refusal starts with refusal and says reason; a row whose reason is "" is one the
	// census resolves, and reads as it reads control. postgresRuns says the fixture runs sql.
	for _, row := range []struct {
		name, sql, refusal, reason, control string
		postgresRuns                        bool
	}{
		{name: "a text the parser refuses", sql: first + "this is not sql",
			refusal: ofText, reason: "its text does not parse", control: inserts},
		{name: "a do block that executes a string literal", sql: first + "do $$ begin execute 'insert into t (id) values (2)'; end $$",
			control: inserts},
		{name: "a do block that executes a format of a literal", sql: first + "do $$ begin execute format('delete from %I', 't'); end $$",
			control: deletes},
		{name: "a do block that executes a format of current_schema()", sql: first + "do $$ begin execute format('delete from %I.%I', current_schema(), 't'); end $$",
			control: deletes},
		{name: "a do block that executes a name it reads from a table",
			sql:     first + "do $$ declare n text; begin select relname into n from pg_class where relname = 't'; execute format('delete from %I', n); end $$",
			refusal: ofSecond, reason: "runs dynamic SQL (EXECUTE) at line", control: deletes, postgresRuns: true},
		{name: "a do block that executes a string a query answers", sql: first + "do $$ begin execute (select 'delete from t'); end $$",
			refusal: ofSecond, reason: "runs dynamic SQL (EXECUTE) at line", control: deletes, postgresRuns: true},
		{name: "a do block whose body is not PL/pgSQL", sql: first + "do $$ begin insert into t (id) values (2); $$",
			refusal: ofSecond, reason: "does not parse as PL/pgSQL", control: inserts},
		{name: "a do block in another language", sql: first + "do language plperl $$ spi_exec_query('insert into t (id) values (2)'); $$",
			refusal: ofSecond, reason: "its DO block is in the language plperl", control: first + "do language plpgsql $$ begin insert into t (id) values (2); end $$"},
		{name: "a do block that opens a cursor for a name it reads from a table",
			sql:     first + "do $$ declare c refcursor; n text; begin select relname into n from pg_class where relname = 't'; open c for execute format('select id from %I for update', n); close c; end $$",
			refusal: ofSecond, reason: "runs dynamic SQL", control: inserts, postgresRuns: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.reason == "" {
				t.Run("resolved", func(t *testing.T) {
					got := readsT(t, row.sql)
					want, err := CensusTables(ctx, conn, row.control)
					if err != nil || !slices.Equal(got, want) {
						t.Errorf("CensusTables(%q) = %+v; want %+v, %v, as CensusTables(%q) reads", row.sql, got, want, err, row.control)
					}
				})
			} else {
				t.Run("unread", func(t *testing.T) {
					report, err := censusWith(ctx, conn, []string{row.sql}, options)
					if err != nil {
						t.Fatalf("the census of %q: %v", row.sql, err)
					}
					refusals := report.Pending[0].Refusals
					if len(refusals) != 1 || !strings.HasPrefix(refusals[0], row.refusal) || !strings.Contains(refusals[0], row.reason) {
						t.Errorf("the census of %q refused %q; want one refusal, starting %q and saying %q", row.sql, refusals, row.refusal, row.reason)
					}
					if row.postgresRuns {
						runs(t, row.sql)
					}
				})
			}
			t.Run("control", func(t *testing.T) {
				readsT(t, row.control)
			})
		})
	}
	t.Run("a statement with cascade", func(t *testing.T) {
		conn := fixtureDatabase(t, ctx, "pgmigrate_unread_cascade", "unread-statement tests", unreadFixtureSQL+cascadeFixtureSQL)
		const cascades = "it uses cascade, and the census does not read what the cascade changes or drops"
		// locks says whether Postgres, running sql on the fixture in a transaction the test rolls
		// back, locks the table dependent ACCESS EXCLUSIVE, found by the oid it has before sql
		// runs, since a cascade can drop the table itself.
		locks := func(t *testing.T, sql, dependent string) bool {
			t.Helper()
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			var oid uint32
			if err := tx.QueryRow(ctx, "select to_regclass($1)::oid", dependent).Scan(&oid); err != nil {
				t.Fatalf("the oid of %s: %v", dependent, err)
			}
			if _, err := tx.Exec(ctx, sql); err != nil {
				t.Fatalf("Postgres refuses %q on the fixture: %v", sql, err)
			}
			var locked bool
			if err := tx.QueryRow(ctx, `select exists (select from pg_locks where pid = pg_backend_pid()
				and locktype = 'relation' and relation = $1 and mode = 'AccessExclusiveLock' and granted)`, oid).Scan(&locked); err != nil {
				t.Fatalf("read the locks of %q: %v", sql, err)
			}
			return locked
		}
		// Each row's sql has cascade and restrict is the same statement without it. dependent is
		// a table Postgres locks ACCESS EXCLUSIVE, "" for a row that does not run.
		for _, row := range []struct{ name, sql, restrict, dependent string }{
			{name: "a type a column has", sql: "drop type mood cascade", restrict: "drop type mood", dependent: "moods"},
			{name: "a function a column default calls", sql: "drop function f() cascade", restrict: "drop function f()", dependent: "fdefault"},
			{name: "an extension whose type a column has", sql: "drop extension hstore cascade", restrict: "drop extension hstore", dependent: "hs"},
			{name: "a view whose row type a column has", sql: "drop view v cascade", restrict: "drop view v", dependent: "vholder"},
			{name: "a schema that holds a table", sql: "drop schema s cascade", restrict: "drop schema s", dependent: "s.kept"},
			{name: "a table a foreign key of another table references", sql: "drop table p cascade", restrict: "drop table p", dependent: "child"},
			{name: "a unique constraint a foreign key of another table references", sql: "alter table p drop constraint p_code_key cascade",
				restrict: "alter table p drop constraint p_code_key", dependent: "child"},
			{name: "a column a foreign key of another table references", sql: "alter table p drop column code cascade",
				restrict: "alter table p drop column code", dependent: "child"},
			{name: "a check constraint of a domain", sql: "alter domain d drop constraint d_pos cascade", restrict: "alter domain d drop constraint d_pos"},
			{name: "a policy", sql: "drop policy pol_3132 on t cascade", restrict: "drop policy pol_3132 on t"},
			{name: "a subscription", sql: "drop subscription sub_3132 cascade", restrict: "drop subscription sub_3132"},
			{name: "adding an attribute of a typed table", sql: "alter type rt add attribute c int cascade",
				restrict: "alter type rt add attribute c int", dependent: "tt"},
			{name: "altering an attribute of a typed table", sql: "alter type rt alter attribute b type bigint cascade",
				restrict: "alter type rt alter attribute b type bigint", dependent: "tt"},
			{name: "dropping an attribute of a typed table", sql: "alter type rt drop attribute b cascade",
				restrict: "alter type rt drop attribute b", dependent: "tt_child"},
			{name: "renaming an attribute of a typed table", sql: "alter type rt rename attribute b to c cascade",
				restrict: "alter type rt rename attribute b to c", dependent: "tt_child"},
		} {
			t.Run(row.name, func(t *testing.T) {
				sql, restrict := first+row.sql, first+row.restrict
				t.Run("unread", func(t *testing.T) {
					report, err := censusWith(ctx, conn, []string{sql}, options)
					if err != nil {
						t.Fatalf("the census of %q: %v", sql, err)
					}
					refusals := report.Pending[0].Refusals
					want := ofSecond + fmt.Sprintf("%q): %s", firstLine(row.sql), cascades)
					if !slices.Equal(refusals, []string{want}) {
						t.Errorf("the census of %q refused %q; want exactly %q", sql, refusals, want)
					}
				})
				if row.dependent != "" {
					t.Run("dependent", func(t *testing.T) {
						tables, err := CensusTables(ctx, conn, sql)
						var unread *UnreadError
						if err != nil && !errors.As(err, &unread) {
							t.Fatalf("CensusTables(%q): %v", sql, err)
						}
						if slices.ContainsFunc(tables, func(table TouchedTable) bool { return table.Name == row.dependent }) {
							t.Errorf("CensusTables(%q) = %+v reads %s; want it unread", sql, tables, row.dependent)
						}
						if !locks(t, sql, row.dependent) {
							t.Errorf("Postgres runs %q on the fixture and does not lock %s ACCESS EXCLUSIVE", sql, row.dependent)
						}
					})
				}
				t.Run("control", func(t *testing.T) {
					want, err := atMainCensusTables(ctx, conn, restrict)
					if err != nil {
						t.Fatalf("main's CensusTables(%q): %v", restrict, err)
					}
					if got, err := CensusTables(ctx, conn, restrict); err != nil || !slices.Equal(got, want) {
						t.Errorf("CensusTables(%q) = %+v, %v; want %+v, as main read it", restrict, got, err, want)
					}
					report, err := censusWith(ctx, conn, []string{restrict}, options)
					if err != nil {
						t.Fatalf("the census of %q: %v", restrict, err)
					}
					if refusals := report.Pending[0].Refusals; len(refusals) != 0 {
						t.Errorf("the census of %q refused %q; want no refusal", restrict, refusals)
					}
				})
			})
		}
	})
	t.Run("a statement about owned objects", func(t *testing.T) {
		const reason = "the census does not read which objects the role owns"
		for _, sql := range []string{
			"drop owned by nobody_3132",
			"drop owned by nobody_3132 restrict",
			"drop owned by nobody_3132 cascade",
			"reassign owned by nobody_3132 to another_3132",
		} {
			t.Run(sql, func(t *testing.T) {
				migration := first + sql
				report, err := censusWith(ctx, conn, []string{migration}, options)
				if err != nil {
					t.Fatalf("the census of %q: %v", migration, err)
				}
				want := ofSecond + fmt.Sprintf("%q): %s", sql, reason)
				if refusals := report.Pending[0].Refusals; !slices.Equal(refusals, []string{want}) {
					t.Errorf("the census of %q refused %q; want exactly %q", migration, refusals, want)
				}
			})
		}
	})
}

// A reader's selected reason and its kind move together when an earlier line wins. A later
// reason, and one at the same line, must not change either (codeFollower.bodySQL).
func TestTheReaderKeepsTheKindOfItsFirstUnreadReason(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name            string
		firstParse      bool
		nextParse       bool
		nextLine        int
		wantFirstReason bool
	}{
		{"a later parse failure", false, true, 3, true},
		{"a later unread effect", true, false, 3, true},
		{"an earlier parse failure", false, true, 1, false},
		{"an earlier unread effect", true, false, 1, false},
		{"a parse failure at the same line", false, true, 2, true},
		{"an unread effect at the same line", true, false, 2, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := &reader{line: 2}
			record := func(why string, parse bool) {
				if parse {
					r.cannotParse(why)
				} else {
					r.cannotRead(why)
				}
			}
			record("first", row.firstParse)
			r.line = row.nextLine
			record("next", row.nextParse)
			wantWhy, wantLine, wantParse := "next", row.nextLine, row.nextParse
			if row.wantFirstReason {
				wantWhy, wantLine, wantParse = "first", 2, row.firstParse
			}
			if r.why != wantWhy || r.whyLine != wantLine || r.whyParse != wantParse {
				t.Errorf("reason = (%q, line %d, parse %v); want (%q, line %d, parse %v)",
					r.why, r.whyLine, r.whyParse, wantWhy, wantLine, wantParse)
			}
		})
	}
}
