package capabilitycensus

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

// The infra module's Postgres for the Dispatch server's database: the Cloud SQL versions GCP's
// component accepts and the one it makes where none is set, and the Aurora engine AWS's makes.
// Each is read from this package's directory, as go.mod is (linttest.FromTest), from a file of the
// infra module, which this module cannot import.
const (
	gcpDatabasePin     = "infra/gcp/dispatch.go"
	gcpDatabaseName    = "dispatchDatabaseVersions"
	gcpDatabaseDefault = "defaultDispatchDatabaseVersion"
	awsDatabasePin     = "infra/aws/aurora.go"
	awsDatabaseName    = "auroraEngineVersion"
)

// Each built-in a statement of the capability route may call (readOnlyBuiltins) was read against
// the documentation of every major version of Postgres the Dispatch server's database can run, so
// a new major is read again before its entries pass: postgresMajors is each major GCP's component
// accepts, the one it makes where none is set among them, and the one AWS's makes.
func TestEachBuiltinIsReadForThePostgresDispatchRuns(t *testing.T) {
	t.Parallel()
	accepted := stringList(t, gcpDatabasePin, gcpDatabaseName)
	if fallback := stringConstant(t, gcpDatabasePin, gcpDatabaseDefault); !slices.Contains(accepted, fallback) {
		t.Errorf("%s makes %s where databaseVersion is unset (%s), which %s does not list: default to a version it lists", gcpDatabasePin, fallback,
			gcpDatabaseDefault, gcpDatabaseName)
	}
	var runs []string
	for _, version := range accepted {
		major, ok := strings.CutPrefix(version, "POSTGRES_")
		if !ok {
			t.Fatalf("%s lists %q in %s, which names no Cloud SQL version of Postgres", gcpDatabasePin, version, gcpDatabaseName)
		}
		runs = append(runs, major)
	}
	runs = append(runs, strings.Split(stringConstant(t, awsDatabasePin, awsDatabaseName), ".")[0])
	runs = slices.Compact(slices.Sorted(slices.Values(runs)))
	if !slices.Equal(runs, postgresMajors) {
		t.Errorf("readOnlyBuiltins was read against Postgres %s, and the Dispatch server's database can run %s: read each entry against the documentation of each "+
			"major it can run, and set postgresMajors to them", strings.Join(postgresMajors, " and "), strings.Join(runs, " and "))
	}
}

// A built statement's code gives each text it can build whole, its string literals in the order
// it joins them, so a clause split between two literals is read as one, a part built at run time
// standing as $0 between spaces; a local gives each value it takes, a declaration its value, a
// pure string function the text it builds, a field and a map element each value they can hold;
// a return or a local's value whose guard the call's constant argument refutes, or that no read
// sees, gives none, where an argument built at run time refutes nothing, nor do guards that
// refute every return; a line comment is cut where no part built at run time is in it; and the
// fold's collapse keeps a quoted name's case.
func TestEachTextABuiltStatementsCodeGivesIsReadWhole(t *testing.T) {
	t.Parallel()
	text := func(kind program.TextKind, name string, of ...program.Text) program.Text {
		return program.Text{Kind: kind, Name: name, Of: of}
	}
	constant := func(value string) program.Text { return text(program.TextConst, value) }
	code := newBuiltCode(&program.Program{})
	code.decls["m.table"] = &program.TextDeclaration{Name: "m.table", Value: text(program.TextJoin, "", constant("st"), constant("eps"))}
	code.maps["m.kinds"] = &program.TextMap{Name: "m.kinds", Constant: true, Values: []string{"jobs", "steps"}}
	code.fields["m.t.name"] = []program.FieldLiteral{{Field: "m.t.name", Text: "Runs", Constant: true}}
	in := &program.TextFunc{Name: "m.send"}
	guarded := func(value string, when ...program.TextGuard) program.Text {
		guarded := constant(value)
		guarded.When = when
		return guarded
	}
	held, notHeld := program.TextGuard{Param: 0, Value: "true", Equal: true}, program.TextGuard{Param: 0, Value: "true"}
	code.funcs["m.pick"] = &program.TextFunc{Name: "m.pick", Returns: []program.Text{guarded(" for update", held), guarded("", notHeld)}}
	code.funcs["m.both"] = &program.TextFunc{Name: "m.both", Returns: []program.Text{guarded("a", held), guarded("b", held)}}
	code.funcs["m.local"] = &program.TextFunc{Name: "m.local", Returns: []program.Text{text(program.TextAll, "",
		guarded("x", program.TextGuard{Param: 0, Value: ""}), guarded("y", program.TextGuard{Param: 0, Value: "", Equal: true}), guarded("z", program.TextGuard{Param: -1}))}}
	pick := func(argument program.Text) program.Text {
		return text(program.TextJoin, "", constant("select key from steps"), program.Text{Kind: program.TextCall, Name: "m.pick", Of: []program.Text{argument}})
	}
	for _, row := range []struct {
		name string
		text program.Text
		want []string
	}{
		{"a clause split between two literals", text(program.TextJoin, "", constant("select key from "), text(program.TextDecl, "m.table"), constant(" for"), constant(" update")),
			[]string{"select key from steps for update"}},
		{"a local's values", text(program.TextAll, "", constant("select 1"), constant("SELECT  2")), []string{"select 1", "select 2"}},
		{"a format's verbs", text(program.TextPure, "fmt.Sprintf", constant("select %s from %q where n = %d %%"), constant("a"), text(program.TextField, "m.t.name"),
			text(program.TextOther, "the value n")), []string{`select a from "Runs" where n = $0 %`}},
		{"a join", text(program.TextPure, "strings.Join", constant("a"), constant("b"), constant(", ")), []string{"a, b"}},
		{"a repeat of a constant count", text(program.TextPure, "strings.Repeat", constant("x,"), constant("2")), []string{"x,x,"}},
		{"a repeat of a count built at run time", text(program.TextPure, "strings.Repeat", constant("x"), text(program.TextOther, "the value n")),
			[]string{"", "x", "xx", "xxx"}},
		{"a map's element", text(program.TextJoin, "", constant("select 1 from "), text(program.TextElem, "m.kinds")),
			[]string{"select 1 from", "select 1 from jobs", "select 1 from steps"}},
		{"a local its own value builds", text(program.TextJoin, "", text(program.TextCycle, "q"), constant(" for update")), []string{"$0 for update"}},
		{"a quoted name", constant(`select "NOW"()`), []string{`select "NOW"()`}},
		{"a return its constant argument refutes", pick(constant("false")), []string{"select key from steps"}},
		{"a return its argument cannot refute", pick(text(program.TextOther, "the value locked")), []string{"select key from steps", "select key from steps for update"}},
		{"returns their argument all refutes", program.Text{Kind: program.TextCall, Name: "m.both", Of: []program.Text{constant("false")}}, []string{"a", "b"}},
		{"a local's values its argument refutes or no read sees", program.Text{Kind: program.TextCall, Name: "m.local", Of: []program.Text{constant("")}}, []string{"y"}},
		{"a line comment", constant("select 1 -- note\n from t"), []string{"select 1 from t"}},
		{"a line comment that holds a part built at run time", text(program.TextJoin, "", constant("select 1 -- "), text(program.TextOther, "the value v"),
			constant("\n from t")), []string{"select 1 -- $0 from t"}},
	} {
		texts, more := code.builtTexts(in, &row.text)
		if more || !slices.Equal(texts, row.want) {
			t.Errorf("%s: the code gives %q (more %v), want %q", row.name, texts, more, row.want)
		}
	}
}

// migrationsDir is the store's migrations, from the module's root.
const migrationsDir = "internal/dispatch/store/migrations"

// A statement that reads a view runs the calls of the view's query, which its text does not show,
// so viewCalls holds each view the migrations leave, with each call of it that provenCall cannot
// prove, none where it makes none; readOnlyFunctions holds each function the migrations create
// that the census proves only reads (readMigrations); and a migration that makes a statement run
// what the census does not read fails here: a function or an aggregate named as a built-in of
// readOnlyBuiltins, which a call of that built-in could resolve to, a cast, an operator, an
// extension migrationExtensions does not name, which names no other, dynamic SQL the census cannot
// put together, and an object outside public.
func TestViewCallsAreTheMigrations(t *testing.T) {
	t.Parallel()
	read := readMigrations(t, linttest.FromTest(migrationsDir))
	for _, fault := range read.faults {
		t.Error(fault)
	}
	if !maps.EqualFunc(read.views, viewCalls, slices.Equal) {
		t.Errorf("viewCalls is %v, and the migrations leave the views %v: set it to theirs", viewCalls, read.views)
	}
	if !slices.Equal(read.functions, readOnlyFunctions) {
		t.Errorf("readOnlyFunctions is %q, and the migrations prove %q only read: set it to theirs", readOnlyFunctions, read.functions)
	}
	if listed := slices.Sorted(maps.Keys(migrationExtensions)); !slices.Equal(read.extensions, listed) {
		t.Errorf("migrationExtensions names %q, and the migrations create %q: name each extension they create, and no other", listed, read.extensions)
	}
}

// The migrations' views are read as the latest migration to define each leaves it, a dropped view
// gone and a renamed one under its new name, with the calls of each view it reads, none where it
// makes none, beside each extension the migrations create; and a migration that creates a function
// named as a listed built-in, a cast, an operator or an extension migrationExtensions does not name
// is a fault, where an operator class and a listed extension are none, as are a rule, a policy and
// a domain's check whose text calls what provenCall cannot prove, and a create of a view in a do
// block's execute or in the body of a function, where a do block that creates nothing and a rule,
// a policy and a domain's check that call nothing unproven are none.
func TestTheMigrationsGiveEachViewItsLatestCallsAndEachUnreadCreateAFault(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for name, text := range map[string]string{
		"0001_views.up.sql": "-- a view of setseed; another later replaced\ncreate view seeded as select setseed(0.5);\n" +
			"create view Later (n) as select pg_sleep(1);\ncreate view gone as select txid_current();\ncreate view moved as select nextval_free(1);\n" +
			"create view plain as select 1;",
		"0002_replace.up.sql": `CREATE OR REPLACE VIEW later (n) AS SELECT count(*) FROM seeded; drop view if exists gone, unknown; alter view moved rename to "Moved";`,
		"0003_creates.up.sql": "create function now() returns int language sql as $$ select 1 $$;\ncreate cast (text as int) with inout;\n" +
			"create operator === (leftarg = int, rightarg = int, function = int4eq);\ncreate operator class c for type int using gin as storage int;\n" +
			"create extension if not exists pgcrypto;\ncreate extension vector;",
		"0003_creates.down.sql": "create cast (int as text) with inout;",
		"0004_hidden.up.sql": "do $$ begin execute 'create view hidden as select 1'; end $$;\n" +
			"do $$ begin\n  -- a comment, then a statement that creates nothing\n  perform 1;\nend $$;\n" +
			"create rule seeding as on update to steps do also select setseed(0.5);\ncreate rule quiet as on delete to steps do instead nothing;\n" +
			"create policy seeded on steps for select using (setseed(0.5) is not null);\ncreate policy own on steps using (owner = current_user);\n" +
			"create function make_view() returns void language plpgsql as $f$ begin execute format('create or replace view %I as select 1', 'v'); end $f$;\n" +
			"create domain seeded_text as text check (setseed(0.5) is null);\ncreate domain short_text as text check (length(value) < 10);\n" +
			"alter domain short_text add constraint seeded check (setseed(0.5) is null);",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	read := readMigrations(t, dir)
	wantViews := map[string][]string{"Moved": {"nextval_free"}, "later": {"setseed"}, "plain": {}, "seeded": {"setseed"}}
	if !maps.EqualFunc(read.views, wantViews, slices.Equal) {
		t.Errorf("the migrations give the views %v, want %v", read.views, wantViews)
	}
	if want := []string{"pgcrypto", "vector"}; !slices.Equal(read.extensions, want) {
		t.Errorf("the migrations create the extensions %q, want %q", read.extensions, want)
	}
	wantFaults := []string{
		"0003_creates.up.sql creates a function named now", "0003_creates.up.sql creates a cast", "0003_creates.up.sql creates an operator",
		"0003_creates.up.sql creates the extension pgcrypto", "0004_hidden.up.sql holds a string literal whose text creates a view",
		"0004_hidden.up.sql creates a rule whose text calls setseed", "0004_hidden.up.sql creates a row-level security policy whose text calls setseed",
		"0004_hidden.up.sql holds a string literal whose text creates a view", "0004_hidden.up.sql creates a domain check whose text calls setseed",
		"0004_hidden.up.sql creates a domain check whose text calls setseed",
	}
	if len(read.faults) != len(wantFaults) {
		t.Fatalf("the migrations give the faults %q, want those starting %q", read.faults, wantFaults)
	}
	for index, want := range wantFaults {
		if !strings.HasPrefix(read.faults[index], want) {
			t.Errorf("the migrations' fault %d is %q, want one starting %q", index, read.faults[index], want)
		}
	}
}

// A migration's dynamic SQL is read where the census can put it together: an execute's text
// joined by || from string literals and calls of format whose text is a literal, each %s of it
// taking a literal or an integer variable its body declares once, which stands as $0. What that
// text creates is a fault, as a literal's is. An execute of anything else, a do block in a
// language other than PL/pgSQL or whose body the scanner does not read, a create of an extension,
// a domain or a type in a literal, a rename in a literal, and an object created or moved outside
// public, or one a set search path or a create of an extension with cascade could make there, are
// faults too; a create in public by its schema's name and a function's own search path are none.
func TestTheMigrationsPutTogetherTheirDynamicSQLAndReportWhatTheyCannot(t *testing.T) {
	t.Parallel()
	const (
		creates  = "holds an execute whose SQL creates a view"
		cannot   = "holds an execute whose SQL the census cannot put together"
		outside  = "creates v in the schema other"
		renaming = "runs, in a do block, an execute or a function's body, SQL that renames"
		path     = "sets the search path"
	)
	for _, row := range []struct{ name, migration, want string }{
		{"an execute of literals joined", `do $$ begin execute 'CREATE ' || 'VIEW v AS SELECT 1'; end $$;`, creates},
		{"an execute of a format whose %s takes a literal", `do $$ begin execute format('create %s v as select 1', 'view'); end $$;`, creates},
		{"an execute of a format whose %s takes an integer variable its body declares once",
			"do $$\ndeclare h integer;\nbegin\n  -- the bound\n  execute format('alter table public.t add constraint c check (n < %s) not valid', h);\nend $$;", ""},
		{"an execute of a variable", `do $$ declare q text := 'select 1'; begin execute q; end $$;`, cannot},
		{"an execute that joins a call other than format", `do $$ begin execute 'alter table ' || quote_ident('t') || ' add column c int'; end $$;`, cannot},
		{"an execute of a format whose %s takes a variable of another type", `do $$ declare h text; begin execute format('select %s', h); end $$;`, cannot},
		{"an execute of a format whose integer variable a nested block declares again",
			`do $$ declare h integer; begin declare h text; begin execute format('select %s', h); end; end $$;`, cannot},
		{"an execute of a format of %I", `do $$ begin execute format('alter table %I add column c int', 't'); end $$;`, cannot},
		{"a function's execute of its parameter", `create function run(q text) returns void language plpgsql as $$ begin execute q; end $$;`, cannot},
		{"an execute whose SQL the scanner does not read", `do $$ begin execute 'select ''x'; end $$;`, "holds an execute whose SQL Postgres's scanner does not read"},
		{"a do block in another language", `do language plpython3u $$ plpy.execute('select 1') $$;`, "holds a do block in the language plpython3u"},
		{"a do block whose body the scanner does not read", `do $$ begin raise notice 'x; end $$;`, "holds a do block whose body Postgres's scanner does not read"},
		{"a do block in PL/pgSQL by name", `do language plpgsql $$ begin perform 1; end $$;`, ""},
		{"a create of an extension in a literal", `do $$ begin create extension if not exists pgcrypto; end $$;`, "holds a string literal whose text creates an extension"},
		{"a create of a domain in a literal", `do $$ begin create domain d as text; end $$;`, "holds a string literal whose text creates a domain"},
		{"a create of a type in a literal", `do $$ begin create type k as enum ('a'); end $$;`, "holds a string literal whose text creates a type"},
		{"a create of a view a comment splits in a literal", `do $$ begin create /* a view */ view v as select 1; end $$;`, "holds a string literal whose text creates a view"},
		{"a rename in a literal", `do $$ begin alter view v rename to w; end $$;`, renaming},
		{"a view in another schema", `create view other.v as select setseed(0.5);`, outside},
		{"a function in another schema", `create function other.v() returns int language sql as $$ select 1 $$;`, outside},
		{"an extension in another schema", `create extension vector with schema other;`, "creates vector in the schema other"},
		{"an extension created with cascade", `create extension vector cascade;`, "creates the extension vector with cascade"},
		{"a view moved into another schema", "create view v as select 1;\nalter view v set schema other;", "moves an object into the schema other"},
		{"a move in a literal", `do $$ begin alter view v set schema other; end $$;`, "moves an object into the schema other"},
		{"a schema", `create schema other;`, "creates a schema"},
		{"a set search path", `set local search_path = other, public;`, path},
		{"a set_config of the search path in a do block", `do $$ begin perform set_config('search_path', 'other', true); end $$;`, path},
		{"a view in public by its schema's name", `create view public.v as select 1;`, ""},
		{"a function's own search path", `create function f() returns int language sql set search_path = pg_catalog as $$ select 1 $$;`, ""},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "0001_dynamic.up.sql"), []byte(row.migration), 0o600); err != nil {
			t.Fatal(err)
		}
		faults := readMigrations(t, dir).faults
		switch {
		case row.want == "" && len(faults) > 0:
			t.Errorf("%s: the migration gives the faults %q, want none", row.name, faults)
		case row.want != "" && (len(faults) != 1 || !strings.HasPrefix(faults[0], "0001_dynamic.up.sql "+row.want)):
			t.Errorf("%s: the migration gives the faults %q, want one starting %q", row.name, faults, row.want)
		}
	}
}

// A function the migrations create is proven where each definition of its name they leave is
// written in SQL, with no SET clause and a body in a string literal, whose every statement only
// reads and calls only what provenCall proves, the functions proven so far among it, in public
// too; and where no function of Postgres has its name. A definition replaced by one of the same
// signature is read no more, nor one a drop of its signature or an alter of its name takes off;
// a call of a function that calls what provenCall cannot prove, a write, a lock, PL/pgSQL, a
// standard body, a read of a view whose calls it cannot prove, a second definition of the name
// that does any of these, and an alter of the function, which can set a parameter, leave it
// unproven; and a view that calls only proven functions is kept with no calls.
func TestTheMigrationsProveAFunctionThatOnlyReads(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for name, text := range map[string]string{
		"0001_functions.up.sql": `create function seen_label(p_key text) returns text language sql stable as $$
  -- the key, lower-cased
  select lower(p_key)
$$;
create function seen_twice(p_key text) returns text language sql as $$ select public.seen_label(seen_label(p_key)) $$;
create function counts() returns bigint language sql as 'select count(*) from steps';
create function seeded(p_key text) returns float language sql as $$ select setseed(0.5) $$;
create function seeded_caller() returns float language sql as $$ select seeded('x') $$;
create function marks(p_key text) returns void language sql as $$ insert into marks values (p_key) $$;
create function locked(p_key text) returns text language sql as $$ select key from steps where key = p_key for update $$;
create function plain(p_key text) returns text language plpgsql as $$ begin return p_key; end $$;
create function pathed(p_key text) returns text language sql set search_path = other as $$ select p_key $$;
create function md5(p_key int) returns text language sql as $$ select 'x' $$;
create function relabel(p_key text) returns text language sql as $$ select p_key $$;
create function relabeled(p_key text) returns text language plpgsql as $$ begin insert into marks values (p_key); return p_key; end $$;
create function overloaded(p_key text) returns text language sql as $$ select p_key $$;
create function overloaded(p_key int) returns text language plpgsql as $$ begin return ''; end $$;
create function dropped(p_key text) returns text language sql as $$ select p_key $$;
create function dropped(p_key integer, out label text) returns text language plpgsql as $$ begin label := ''; end $$;
create function atomic_label(p_key text) returns text language sql begin atomic select lower(p_key); end;
create function altered(p_key text) returns text language sql as $$ select p_key $$;
create view seeded_view as select setseed(0.5) as seed;
create function viewed() returns float language sql as $$ select seed from seeded_view $$;`,
		"0002_changes.up.sql": `create or replace function relabel(p_key text) returns text language plpgsql as $$ begin insert into marks values (p_key); return p_key; end $$;
create or replace function relabeled(p_key text) returns text language sql as $$ select p_key $$;
drop function dropped(integer);
alter function altered(text) owner to someone;
create view labels as select seen_label(key) from steps;`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	read := readMigrations(t, dir)
	if want := []string{"counts", "dropped", "relabeled", "seen_label", "seen_twice"}; !slices.Equal(read.functions, want) {
		t.Errorf("the migrations prove the functions %q, want %q", read.functions, want)
	}
	if want := map[string][]string{"labels": {}, "seeded_view": {"setseed"}}; !maps.EqualFunc(read.views, want, slices.Equal) {
		t.Errorf("the migrations give the views %v, want %v", read.views, want)
	}
	if len(read.faults) > 0 {
		t.Errorf("the migrations give the faults %q, want none", read.faults)
	}
}

// migrationExtensions are the extensions the migrations create, each read in its install script at
// version, the one the test Postgres installs (TestEachExtensionIsReadAtItsPinnedVersion), with why
// nothing of it that a statement of the capability route can reach changes anything outside the
// statement: no function or aggregate of it has a name of readOnlyBuiltins, nor of
// readOnlyFunctions (testdata/postgres_functions.txt lists its functions), so no call the census
// proves resolves to it, and a statement reaches one of its casts or operators only where its text
// names a type of the extension's or an operator name no built-in operator has
// (TestViewCallsAreTheMigrations refuses an extension this does not name).
var migrationExtensions = map[string]extensionRead{
	"btree_gin": {version: "1.3", reason: "GIN operator classes over built-in types, whose support functions, each named gin_..., " +
		"run only in a GIN index's build and scans and compute from their arguments (btree_gin--1.0.sql to btree_gin--1.2--1.3.sql, " +
		"PostgreSQL 16's, 17's and 18's contrib). It creates no cast and no operator"},
	"pg_textsearch": {version: "1.5.1", reason: "the access method bm25; the types bm25vector and bm25query with their input and output " +
		"functions; to_bm25query; = on bm25vector and on bm25query; <@>, scoring text or text[] against a bm25query or a text from its " +
		"arguments and the index it reads; and maintenance and test functions named bm25_..., which write the index and which a " +
		"statement runs only by a call that names them, which provenCall refuses (pg_textsearch--1.5.1.sql). It creates no cast; " +
		"its = takes only its own types, and no built-in operator is named <@>"},
	"vector": {version: "0.8.7", reason: "pgvector: the types vector, halfvec and sparsevec with their input and output functions; " +
		"casts between them and from integer, real, double precision and numeric arrays to them, and from vector and halfvec to " +
		"real[]; their distance, arithmetic and comparison operators; <~> and <%> on bit, names no built-in operator has; the " +
		"aggregates avg and sum over them; and the access methods hnsw and ivfflat (vector--0.8.7.sql, to which " +
		"20261220063613_vector_0_8_7 moves an older install). Each cast and each other operator takes or gives one of its types, " +
		"and each computes from its arguments"},
}

// extensionRead is an extension the census read: the version of its install script it read, and
// why nothing of it a statement of the capability route can reach changes anything outside the
// statement.
type extensionRead struct {
	version, reason string
}

// extensionPins is where the test Postgres (bazel/postgres) pins the version of each extension
// the migrations create, from the module's root, and the pattern its version is read by; btree_gin
// is PostgreSQL's own, so its pin is the server's major, which postgresMajors holds.
const extensionPins = "../../bazel/postgres/extensions.bzl"

var extensionPin = map[string]*regexp.Regexp{
	"btree_gin":     regexp.MustCompile(`_POSTGRESQL\.format\(version = "([0-9]+)\.`),
	"pg_textsearch": regexp.MustCompile(`/postgresql-[0-9]+-pg-textsearch_([0-9.]+)-`),
	"vector":        regexp.MustCompile(`/postgresql-[0-9]+-pgvector_([0-9.]+)-`),
}

// Each extension migrationExtensions names was read at each version the test Postgres installs, so
// a pin moved to another version fails here until it is read again; btree_gin, which PostgreSQL
// ships, was read in the contrib of each major of postgresMajors, and each server the test
// Postgres pins is read.
func TestEachExtensionIsReadAtItsPinnedVersion(t *testing.T) {
	t.Parallel()
	pins, err := os.ReadFile(linttest.FromTest(extensionPins))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(slices.Sorted(maps.Keys(extensionPin)), slices.Sorted(maps.Keys(migrationExtensions))) {
		t.Fatalf("migrationExtensions names %q, and the test reads the pins of %q", slices.Sorted(maps.Keys(migrationExtensions)), slices.Sorted(maps.Keys(extensionPin)))
	}
	for name, pattern := range extensionPin {
		matches := pattern.FindAllSubmatch(pins, -1)
		if len(matches) == 0 {
			t.Errorf("%s pins no version of %s that %s reads", extensionPins, name, pattern)
		}
		for _, match := range matches {
			switch {
			case name == "btree_gin" && !slices.Contains(postgresMajors, string(match[1])):
				t.Errorf("the test Postgres runs PostgreSQL %s, whose btree_gin was not read: read it, and add the major to postgresMajors", match[1])
			case name != "btree_gin" && string(match[1]) != migrationExtensions[name].version:
				t.Errorf("migrationExtensions read %s at %s, and the test Postgres installs %s: read its install script at that version, and set the entry to it",
					name, migrationExtensions[name].version, match[1])
			}
		}
	}
}

// migrationsRead is what readMigrations reads of a directory of migrations: each view, as the
// latest migration to define it leaves it, with each call of its query, and of each view it
// reads, that provenCall cannot prove; each function they create that the census proves only
// reads (readOnlyFunctions), sorted; each extension they create, sorted; and each fault of a
// migration TestViewCallsAreTheMigrations names, and of a view whose query takes a lock, ends a
// transaction or is no text the scanner reads.
type migrationsRead struct {
	views                         map[string][]string
	functions, extensions, faults []string
}

// readMigrations reads the *.up.sql migrations of dir, in name order, as the census reads them. A
// function is proven where no function Postgres or an extension defines has its name
// (postgresFunctions), which a call by the name alone could resolve to, and each of its
// definitions the migrations leave only reads (readsOnly), the functions proven so far read as
// proven, until no more is.
func readMigrations(t *testing.T, dir string) migrationsRead {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "*.up.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) == 0 {
		t.Fatalf("no migrations under %s", dir)
	}
	slices.Sort(paths)
	var read migrationsRead
	state := migrationState{queries: map[string]string{}, created: map[string]bool{}, functions: map[string][]migrationFunction{}}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		statements, err := migrationStatements(string(data))
		if err != nil {
			read.faults = append(read.faults, filepath.Base(path)+" is no text Postgres's scanner reads: "+err.Error())
			continue
		}
		for _, statement := range statements {
			if fault := state.read(statement); fault != "" {
				read.faults = append(read.faults, filepath.Base(path)+" "+fault)
			}
		}
	}
	defined := postgresFunctions(t)
	proven := map[string]bool{}
	for changed := true; changed; {
		changed = false
		functions := slices.Sorted(maps.Keys(proven))
		views, _ := viewCallsOf(state.queries, functions)
		for name, definitions := range state.functions {
			if !proven[name] && !defined[name] && readsOnly(definitions, functions, views) {
				proven[name], changed = true, true
			}
		}
	}
	read.functions = slices.Sorted(maps.Keys(proven))
	views, faults := viewCallsOf(state.queries, read.functions)
	read.views, read.faults = views, append(read.faults, faults...)
	read.extensions = slices.Sorted(maps.Keys(state.created))
	return read
}

// viewCallsOf is each view of queries, the query of each by its name, with each call of its
// query, and of each view it reads, that provenCall cannot prove, functions read as proven, none
// where it makes none; and the fault of each view whose query takes a lock, ends a transaction or
// is no text the scanner reads.
func viewCallsOf(queries map[string]string, functions []string) (map[string][]string, []string) {
	var faults []string
	reads := map[string]sqlRead{}
	views := map[string][]string{}
	for _, name := range slices.Sorted(maps.Keys(queries)) {
		read := scanSQL(queries[name], functions)
		switch {
		case read.unread != "":
			faults = append(faults, "the query of the view "+name+" "+read.unread+", so the census cannot tell the functions a read of the view calls")
		case read.takes():
			faults = append(faults, "the query of the view "+name+" takes a lock, notifies, or begins or ends a transaction, as a read of the view does")
		}
		reads[name], views[name] = read, slices.Clone(read.unproven)
	}
	for changed := true; changed; {
		changed = false
		for name, read := range reads {
			for _, other := range read.names {
				for _, call := range views[other] {
					if other != name && !slices.Contains(views[name], call) {
						views[name], changed = append(views[name], call), true
					}
				}
			}
		}
	}
	for name, calls := range views {
		slices.Sort(calls)
		views[name] = slices.Compact(calls)
	}
	return views, faults
}

// readsOnly reports whether each of definitions, a function's, only reads: it is written in SQL
// with no SET clause, which would change how its body's names resolve, and its body is statements
// the scanner reads, each a read that takes no lock, calls only what provenCall proves, functions
// read as proven, and names no view of views, whose calls provenCall cannot prove.
func readsOnly(definitions []migrationFunction, functions []string, views map[string][]string) bool {
	if len(definitions) == 0 {
		return false
	}
	for _, definition := range definitions {
		if !definition.sql || len(definition.body) == 0 {
			return false
		}
		for _, statement := range definition.body {
			read := scanSQL(statement, functions)
			if read.unread != "" || read.takes() || !read.reads || len(read.unproven) > 0 ||
				slices.ContainsFunc(read.names, func(name string) bool { return len(views[name]) > 0 }) {
				return false
			}
		}
	}
	return true
}

// postgresFunctionsFile is each function and aggregate name Postgres defines in pg_catalog, at
// each major of postgresMajors, and each the extensions migrationExtensions names define, at the
// versions it read, after the lines that name those majors and versions; '#' starts a comment.
const postgresFunctionsFile = "testdata/postgres_functions.txt"

// postgresFunctions is each name postgresFunctionsFile lists, where its majors are postgresMajors
// and its extensions migrationExtensions at their versions.
func postgresFunctions(t *testing.T) map[string]bool {
	t.Helper()
	data, err := os.ReadFile(postgresFunctionsFile)
	if err != nil {
		t.Fatal(err)
	}
	var extensions []string
	for _, name := range slices.Sorted(maps.Keys(migrationExtensions)) {
		extensions = append(extensions, name, migrationExtensions[name].version)
	}
	names := map[string]bool{}
	var majors, versions []string
	for _, line := range strings.Split(string(data), "\n") {
		switch fields := strings.Fields(line); {
		case len(fields) == 0 || strings.HasPrefix(fields[0], "#"):
		case fields[0] == "majors":
			majors = fields[1:]
		case fields[0] == "extensions":
			versions = fields[1:]
		default:
			names[fields[0]] = true
		}
	}
	if !slices.Equal(majors, postgresMajors) || !slices.Equal(versions, extensions) {
		t.Fatalf("%s lists the functions of Postgres %q and of the extensions %q, and the census reads Postgres %q and the extensions %q: list theirs",
			postgresFunctionsFile, majors, versions, postgresMajors, extensions)
	}
	return names
}

// migrationStatements is each statement of a migration's text: its tokens, past its comments,
// joined by a space, each collapsed as the fold collapses a statement but a string literal, which
// keeps its text, so a do block's body is read with the line ends that end its comments.
func migrationStatements(text string) ([]string, error) {
	scanned, err := pgquery.Scan(text)
	if err != nil {
		return nil, err
	}
	var statements, words []string
	for _, token := range scanned.GetTokens() {
		word := text[token.GetStart():token.GetEnd()]
		switch token.GetToken() {
		case pg_query.Token_SQL_COMMENT, pg_query.Token_C_COMMENT:
		case pg_query.Token_ASCII_59:
			statements, words = append(statements, strings.Join(words, " ")), nil
		case pg_query.Token_SCONST:
			words = append(words, word)
		default:
			words = append(words, sqltext.Collapse(word))
		}
	}
	if len(words) > 0 {
		statements = append(statements, strings.Join(words, " "))
	}
	return statements, nil
}

// migrationState is what readMigrations has read of the migrations so far: the query of each view
// by its name, each extension created, and each definition of each function and aggregate by its
// name, each in public (dynamicFault, publicAlone).
type migrationState struct {
	queries   map[string]string
	created   map[string]bool
	functions map[string][]migrationFunction
}

// migrationFunction is one definition of a function a migration creates: its signature
// (functionSignature); whether it is written in SQL with no SET clause and its body a string
// literal; and the statements of that body (migrationStatements), none where it has none the
// scanner reads. An aggregate's definition is none written in SQL.
type migrationFunction struct {
	signature string
	sql       bool
	body      []string
}

// read reads one statement of a migration into state: a create of a view, a drop of views and a
// rename of one; a create of an extension; and a create of a function or an aggregate, which
// replaces the definition of its name of the same signature, a drop of one, which takes off each
// definition of its signature or, where it names none, of its name, and an alter of one, which
// leaves each definition of its name written in no SQL the census reads. And it answers the
// statement's fault: a create of a function, a procedure or an aggregate named as a built-in of
// readOnlyBuiltins, of a cast, of an operator, or of an extension migrationExtensions does not
// name or with cascade; a rule, a row-level security policy or a domain's check whose text calls
// what provenCall cannot prove, takes a lock or notifies, or is no text the scanner reads, since a
// statement runs it where its text does not show it (a domain's check where it casts to the
// domain, or pg_input_is_valid reads it); a string literal whose text, read as a migration's,
// creates an object (stringCreate); dynamic SQL the census does not read (dynamicFault); and a
// create of a schema, or of an object in a schema other than public.
func (state migrationState) read(statement string) string {
	scanned, err := pgquery.Scan(statement)
	if err != nil {
		return "holds a statement Postgres's scanner does not read: " + err.Error()
	}
	tokens := scanned.GetTokens()
	if object := stringCreate(statement, tokens, 0); object != "" {
		return "holds a string literal whose text creates " + object + ", which a do block, an execute or a function that runs it would create where the " +
			"census does not read it: create it in a statement of its own"
	}
	if fault := dynamicFault(statement, tokens, 0); fault != "" {
		return fault
	}
	is := func(index int, kinds ...pg_query.Token) bool {
		return index < len(tokens) && slices.Contains(kinds, tokens[index].GetToken())
	}
	// name is the name that starts at index, past any schema's, and the index after it.
	name := func(index int) (string, int) {
		for is(index+1, pg_query.Token_ASCII_46) {
			index += 2
		}
		if index >= len(tokens) {
			return "", index
		}
		return tokenName(statement, tokens[index]), index + 1
	}
	ifExists := func(index int) int {
		switch {
		case is(index, pg_query.Token_IF_P) && is(index+1, pg_query.Token_EXISTS):
			return index + 2
		case is(index, pg_query.Token_IF_P) && is(index+1, pg_query.Token_NOT) && is(index+2, pg_query.Token_EXISTS):
			return index + 3
		}
		return index
	}
	// outside is the fault of a create of the object whose name starts at index, where the name
	// names a schema other than public.
	outside := func(index int) string {
		schema := ""
		for is(index+1, pg_query.Token_ASCII_46) {
			schema, index = tokenName(statement, tokens[index]), index+2
		}
		if schema == "" || schema == "public" || index >= len(tokens) {
			return ""
		}
		return "creates " + tokenName(statement, tokens[index]) + " in the schema " + schema + ", and " + publicAlone
	}
	routines := []pg_query.Token{pg_query.Token_FUNCTION, pg_query.Token_AGGREGATE, pg_query.Token_ROUTINE}
	// check is the fault of the domain check the statement holds, "" where it holds none.
	check := func() string {
		for at := 0; at+1 < len(tokens); at++ {
			if is(at, pg_query.Token_CHECK) {
				return expressionFault("domain check", statement[tokens[at+1].GetStart():])
			}
		}
		return ""
	}
	switch {
	case is(0, pg_query.Token_ALTER) && is(1, pg_query.Token_DOMAIN_P):
		return check()
	case is(0, pg_query.Token_CREATE):
		index := 1
		if is(index, pg_query.Token_OR) && is(index+1, pg_query.Token_REPLACE) {
			index += 2
		}
		for is(index, pg_query.Token_TEMP, pg_query.Token_TEMPORARY, pg_query.Token_RECURSIVE, pg_query.Token_UNLOGGED) {
			index++
		}
		if is(index, pg_query.Token_SCHEMA) {
			return "creates a schema, and " + publicAlone
		}
		if is(index, pg_query.Token_VIEW, pg_query.Token_TABLE, pg_query.Token_SEQUENCE, pg_query.Token_FUNCTION, pg_query.Token_PROCEDURE, pg_query.Token_AGGREGATE,
			pg_query.Token_DOMAIN_P, pg_query.Token_TYPE_P) {
			if fault := outside(ifExists(index + 1)); fault != "" {
				return fault
			}
		}
		switch {
		case is(index, pg_query.Token_DOMAIN_P):
			return check()
		case is(index, pg_query.Token_RULE):
			for at := index; at+1 < len(tokens); at++ {
				if is(at, pg_query.Token_AS) {
					return expressionFault("rule", statement[tokens[at+1].GetStart():])
				}
			}
			return "creates a rule with no text the census finds"
		case is(index, pg_query.Token_POLICY):
			for at := index; at+1 < len(tokens); at++ {
				if is(at, pg_query.Token_ON) {
					return expressionFault("row-level security policy", statement[tokens[at+1].GetStart():])
				}
			}
			return "creates a row-level security policy with no text the census finds"
		case is(index, pg_query.Token_VIEW):
			view, after := name(index + 1)
			depth := 0
			for at := after; at+1 < len(tokens); at++ {
				switch {
				case is(at, pg_query.Token_ASCII_40):
					depth++
				case is(at, pg_query.Token_ASCII_41):
					depth--
				case is(at, pg_query.Token_AS) && depth == 0:
					state.queries[view] = statement[tokens[at+1].GetStart():]
					return ""
				}
			}
			return "creates the view " + view + " with no query the census finds"
		case is(index, pg_query.Token_FUNCTION, pg_query.Token_PROCEDURE, pg_query.Token_AGGREGATE):
			function, after := name(index + 1)
			if readOnlyBuiltins[function] != "" {
				return "creates a function named " + function + ", which a call of the built-in readOnlyBuiltins names can resolve to: name it otherwise"
			}
			if !is(after, pg_query.Token_ASCII_40) {
				break
			}
			switch definition := functionDefinition(statement, tokens, after); {
			case is(index, pg_query.Token_FUNCTION):
				state.define(function, definition)
			case is(index, pg_query.Token_AGGREGATE):
				state.define(function, migrationFunction{signature: definition.signature})
			}
		case is(index, pg_query.Token_CAST):
			return "creates a cast, which a statement runs where it casts, naming no function: the census reads no cast"
		case is(index, pg_query.Token_OPERATOR) && !is(index+1, pg_query.Token_CLASS, pg_query.Token_FAMILY):
			return "creates an operator, which a statement runs where it uses it, naming no function: the census reads no operator"
		case is(index, pg_query.Token_EXTENSION):
			extension, after := name(ifExists(index + 1))
			state.created[extension] = true
			for at := after; at < len(tokens); at++ {
				switch {
				case is(at, pg_query.Token_SCHEMA) && at+1 < len(tokens) && tokenName(statement, tokens[at+1]) != "public":
					return "creates " + extension + " in the schema " + tokenName(statement, tokens[at+1]) + ", and " + publicAlone
				case is(at, pg_query.Token_CASCADE):
					return "creates the extension " + extension + " with cascade, which creates each extension it needs where no migration names it: " +
						"create each in a statement of its own"
				}
			}
			if migrationExtensions[extension].reason == "" {
				return "creates the extension " + extension + ", whose functions, casts and operators no migration shows: name it in migrationExtensions, " +
					"with why nothing of it a statement of the capability route can reach changes anything outside the statement"
			}
		}
	case is(0, pg_query.Token_DROP) && is(1, pg_query.Token_VIEW):
		for index := ifExists(2); index < len(tokens); index++ {
			view, after := name(index)
			delete(state.queries, view)
			if !is(after, pg_query.Token_ASCII_44) {
				break
			}
			index = after
		}
	case is(0, pg_query.Token_DROP) && is(1, routines...):
		for index := ifExists(2); index < len(tokens); index++ {
			function, after := name(index)
			signature := ""
			if is(after, pg_query.Token_ASCII_40) {
				closing := matchingParenthesis(tokens, after)
				signature, after = functionSignature(statement, tokens[after+1:min(closing, len(tokens))]), closing+1
			}
			state.drop(function, signature)
			if !is(after, pg_query.Token_ASCII_44) {
				break
			}
			index = after
		}
	case is(0, pg_query.Token_ALTER) && is(1, routines...):
		function, _ := name(2)
		for index := range state.functions[function] {
			state.functions[function][index].sql = false
		}
	case is(0, pg_query.Token_ALTER) && is(1, pg_query.Token_VIEW, pg_query.Token_TABLE):
		view, after := name(ifExists(2))
		if query, ok := state.queries[view]; ok && is(after, pg_query.Token_RENAME) && is(after+1, pg_query.Token_TO) {
			renamed, _ := name(after + 2)
			delete(state.queries, view)
			state.queries[renamed] = query
		}
	}
	return ""
}

// define makes definition one of function's, in place of its definition of the same signature.
func (state migrationState) define(function string, definition migrationFunction) {
	definitions := state.functions[function]
	if at := slices.IndexFunc(definitions, func(each migrationFunction) bool { return each.signature == definition.signature }); at >= 0 {
		definitions[at] = definition
		return
	}
	state.functions[function] = append(definitions, definition)
}

// drop takes off function's definition of signature, each of its definitions where signature is
// "", as a drop that names no signature drops the one function of the name.
func (state migrationState) drop(function, signature string) {
	state.functions[function] = slices.DeleteFunc(state.functions[function], func(each migrationFunction) bool {
		return signature == "" || each.signature == signature
	})
	if len(state.functions[function]) == 0 {
		delete(state.functions, function)
	}
}

// functionDefinition is the definition of a function a create of tokens, of text, makes, whose
// argument list opens at tokens[open]: past that list, written in SQL where a language clause
// names sql and no clause sets a parameter, and its body where it is one string literal, not a
// standard body (begin atomic), whose statements the scanner reads.
func functionDefinition(text string, tokens []*pg_query.ScanToken, open int) migrationFunction {
	closing := min(matchingParenthesis(tokens, open), len(tokens))
	definition := migrationFunction{signature: functionSignature(text, tokens[open+1:closing])}
	language, set, atomic, bodies := "", false, false, 0
	var body string
	for at := closing + 1; at < len(tokens); at++ {
		switch kind := tokens[at].GetToken(); {
		case kind == pg_query.Token_LANGUAGE && at+1 < len(tokens) && tokens[at+1].GetToken() == pg_query.Token_SCONST:
			language = strings.ToLower(literalText(text[tokens[at+1].GetStart():tokens[at+1].GetEnd()]))
		case kind == pg_query.Token_LANGUAGE && at+1 < len(tokens):
			language = tokenName(text, tokens[at+1])
		case kind == pg_query.Token_SET:
			set = true
		case kind == pg_query.Token_ATOMIC:
			atomic = true
		case kind == pg_query.Token_SCONST && tokens[at-1].GetToken() == pg_query.Token_AS:
			body, bodies = literalText(text[tokens[at].GetStart():tokens[at].GetEnd()]), bodies+1
			if at+1 < len(tokens) && tokens[at+1].GetToken() == pg_query.Token_ASCII_44 {
				bodies++
			}
		}
	}
	if language != "sql" || set || atomic || bodies != 1 {
		return definition
	}
	statements, err := migrationStatements(body)
	if err != nil {
		return definition
	}
	definition.sql, definition.body = true, statements
	return definition
}

// functionSignature is the signature arguments, the tokens of text within a function's argument
// list, gives, as Postgres tells two functions of one name apart: the type of each argument but
// an out one, past its mode and its name, with no default, each type's words joined by a space,
// the types by a comma. A type two spellings name reads as two, so a drop by the other spelling
// takes off no definition, which the census then still reads.
func functionSignature(text string, arguments []*pg_query.ScanToken) string {
	modes := []pg_query.Token{pg_query.Token_IN_P, pg_query.Token_OUT_P, pg_query.Token_INOUT, pg_query.Token_VARIADIC}
	var signature []string
	for len(arguments) > 0 {
		end, depth := 0, 0
		for ; end < len(arguments) && (depth > 0 || arguments[end].GetToken() != pg_query.Token_ASCII_44); end++ {
			switch arguments[end].GetToken() {
			case pg_query.Token_ASCII_40, pg_query.Token_ASCII_91:
				depth++
			case pg_query.Token_ASCII_41, pg_query.Token_ASCII_93:
				depth--
			}
		}
		argument := arguments[:end]
		arguments = arguments[min(end+1, len(arguments)):]
		if at := slices.IndexFunc(argument, func(token *pg_query.ScanToken) bool {
			return token.GetToken() == pg_query.Token_DEFAULT || token.GetToken() == pg_query.Token_ASCII_61
		}); at >= 0 {
			argument = argument[:at]
		}
		out := false
		mode := func() {
			if len(argument) > 0 && slices.Contains(modes, argument[0].GetToken()) {
				out = out || argument[0].GetToken() == pg_query.Token_OUT_P
				argument = argument[1:]
			}
		}
		mode()
		if len(argument) > 1 && (argument[0].GetToken() == pg_query.Token_IDENT || argument[0].GetKeywordKind() == pg_query.KeywordKind_UNRESERVED_KEYWORD) &&
			!slices.Contains([]pg_query.Token{pg_query.Token_ASCII_46, pg_query.Token_ASCII_91, pg_query.Token_ASCII_40, pg_query.Token_ASCII_37}, argument[1].GetToken()) &&
			(argument[0].GetToken() != pg_query.Token_DOUBLE_P || argument[1].GetToken() != pg_query.Token_PRECISION) {
			argument = argument[1:]
			mode()
		}
		if out {
			continue
		}
		var words []string
		for _, token := range argument {
			words = append(words, text[token.GetStart():token.GetEnd()])
		}
		signature = append(signature, strings.Join(words, " "))
	}
	return strings.Join(signature, ", ")
}

// expressionFault is the fault of a migration's create of what, a rule or a policy whose text is
// text, which a statement runs where it reads or writes the rule's or the policy's table: a call
// provenCall cannot prove, no function of the migrations read as proven, a lock or a notify, or a
// text the scanner does not read; "" for none.
func expressionFault(what, text string) string {
	read := scanSQL(text, nil)
	takes := read.takes()
	if scanned, err := pgquery.Scan(text); err == nil {
		takes = takes || slices.ContainsFunc(scanned.GetTokens(), func(token *pg_query.ScanToken) bool {
			return slices.Contains(lockKeywords, token.GetToken())
		})
	}
	switch {
	case read.unread != "":
		return "creates a " + what + " whose text " + read.unread + ", so the census cannot tell the functions it calls where a statement runs it"
	case takes:
		return "creates a " + what + " whose text takes a lock or notifies, which a statement runs where its text does not show it"
	case len(read.unproven) > 0:
		return "creates a " + what + " whose text calls " + strings.Join(read.unproven, ", ") + ", which the census cannot show changes nothing outside the " +
			"statement that runs it, and a statement runs it where its text does not show it"
	}
	return ""
}

// stringCreate is what the text of a string literal of text, a statement whose tokens are
// tokens, creates where Postgres runs it, as a do block's body, an execute's argument or a
// function's body is run, read as a migration's statements are, past their comments: "a function",
// "a view", "a cast", "an operator", "a rule", "a policy", "an extension", "a domain" or "a type",
// the first such create the census meets in a literal or a literal within one; "" where it meets
// none.
func stringCreate(text string, tokens []*pg_query.ScanToken, depth int) string {
	objects := map[pg_query.Token]string{pg_query.Token_FUNCTION: "a function", pg_query.Token_PROCEDURE: "a function", pg_query.Token_AGGREGATE: "a function",
		pg_query.Token_VIEW: "a view", pg_query.Token_CAST: "a cast", pg_query.Token_OPERATOR: "an operator", pg_query.Token_RULE: "a rule", pg_query.Token_POLICY: "a policy",
		pg_query.Token_EXTENSION: "an extension", pg_query.Token_DOMAIN_P: "a domain", pg_query.Token_TYPE_P: "a type"}
	tokens = codeTokens(tokens)
	for index, token := range tokens {
		if depth > 0 && token.GetToken() == pg_query.Token_CREATE {
			at := index + 1
			for at < len(tokens) && slices.Contains([]pg_query.Token{pg_query.Token_OR, pg_query.Token_REPLACE, pg_query.Token_TEMP, pg_query.Token_TEMPORARY,
				pg_query.Token_RECURSIVE, pg_query.Token_MATERIALIZED}, tokens[at].GetToken()) {
				at++
			}
			if at < len(tokens) && objects[tokens[at].GetToken()] != "" && tokens[at].GetToken() != pg_query.Token_OPERATOR ||
				at+1 < len(tokens) && tokens[at].GetToken() == pg_query.Token_OPERATOR && !slices.Contains([]pg_query.Token{pg_query.Token_CLASS, pg_query.Token_FAMILY}, tokens[at+1].GetToken()) {
				return objects[tokens[at].GetToken()]
			}
		}
		if token.GetToken() != pg_query.Token_SCONST || depth > 8 {
			continue
		}
		inner := literalText(text[token.GetStart():token.GetEnd()])
		if scanned, err := pgquery.Scan(inner); err == nil {
			if object := stringCreate(inner, scanned.GetTokens(), depth+1); object != "" {
				return object
			}
		}
	}
	return ""
}

// publicAlone ends the fault of a migration that makes an object outside public, or can: the
// census keys each object by its name alone, so one of another schema would read as public's.
const publicAlone = "the census reads each object the migrations create by its name alone, as public's: keep every one in public"

// dynamicFault is the fault of the SQL text runs where the census reads no statement of its own:
// text is a migration's statement, or, at depth > 0, the text of a string literal within one,
// which a do block, an execute or a function's body runs, or an execute's SQL; tokens are its
// tokens. The faults are a do block in a language other than PL/pgSQL, or whose body Postgres's
// scanner does not read; an execute, within a literal, whose SQL the census cannot put together
// (executeText), the scanner does not read, or that creates an object (stringCreate); a set of the
// search path, by a set that starts a statement or is within a literal, or by set_config, under
// which a name with no schema makes an object outside public; a move of an object into a schema
// other than public; and, within a literal, a rename. "" where it holds none.
func dynamicFault(text string, tokens []*pg_query.ScanToken, depth int) string {
	const (
		searchPath = "sets the search path, under which a name with no schema can make an object outside public, and " + publicAlone
		renames    = "runs, in a do block, an execute or a function's body, SQL that renames an object, which the census does not read there: " +
			"rename it in a statement of its own"
	)
	tokens = codeTokens(tokens)
	is := func(index int, kinds ...pg_query.Token) bool {
		return index < len(tokens) && slices.Contains(kinds, tokens[index].GetToken())
	}
	named := func(index int) string {
		if index >= len(tokens) {
			return ""
		}
		if is(index, pg_query.Token_SCONST) {
			return strings.ToLower(literalText(text[tokens[index].GetStart():tokens[index].GetEnd()]))
		}
		return foldedName(text, tokens[index])
	}
	for index, token := range tokens {
		switch kind := token.GetToken(); {
		case kind == pg_query.Token_DO && is(index+1, pg_query.Token_SCONST, pg_query.Token_LANGUAGE):
			body, language := index+1, "plpgsql"
			if is(index+1, pg_query.Token_LANGUAGE) {
				body, language = index+3, named(index+2)
			} else if is(index+2, pg_query.Token_LANGUAGE) {
				language = named(index + 3)
			}
			if language != "plpgsql" {
				return "holds a do block in the language " + language + ", whose body the census does not read: write it in PL/pgSQL"
			}
			if !is(body, pg_query.Token_SCONST) {
				return "holds a do block with no body the census finds"
			}
			if _, err := pgquery.Scan(literalText(text[tokens[body].GetStart():tokens[body].GetEnd()])); err != nil {
				return "holds a do block whose body Postgres's scanner does not read: " + err.Error()
			}
		case depth > 0 && kind == pg_query.Token_EXECUTE && !is(index+1, pg_query.Token_FUNCTION, pg_query.Token_PROCEDURE):
			sql, why := executeText(text, tokens, index+1)
			if why != "" {
				return "holds an execute whose SQL the census cannot put together, since " + why + ": join it with || from string literals and calls of format " +
					"whose text is a literal and whose every %s takes a literal or an integer variable the body declares once, or run it as a statement of its own"
			}
			scanned, err := pgquery.Scan(sql)
			if err != nil {
				return "holds an execute whose SQL Postgres's scanner does not read: " + strconv.Quote(sql)
			}
			if object := stringCreate(sql, scanned.GetTokens(), depth+1); object != "" {
				return "holds an execute whose SQL creates " + object + ", which the census does not read where a do block or a function runs it: " +
					"create it in a statement of its own"
			}
			if fault := dynamicFault(sql, scanned.GetTokens(), depth+1); fault != "" {
				return fault
			}
		case kind == pg_query.Token_SET:
			at := index + 1
			if is(at, pg_query.Token_SESSION, pg_query.Token_LOCAL) {
				at++
			}
			switch {
			case (depth > 0 || index == 0) && (named(at) == "search_path" || is(at, pg_query.Token_SCHEMA) && is(at+1, pg_query.Token_SCONST)):
				return searchPath
			case is(at, pg_query.Token_SCHEMA) && at+1 < len(tokens) && named(at+1) != "public":
				return "moves an object into the schema " + named(at+1) + ", and " + publicAlone
			}
		case named(index) == "set_config" && is(index+1, pg_query.Token_ASCII_40) && named(index+2) == "search_path":
			return searchPath
		case depth > 0 && kind == pg_query.Token_RENAME:
			return renames
		case kind == pg_query.Token_SCONST && depth <= 8:
			inner := literalText(text[token.GetStart():token.GetEnd()])
			if scanned, err := pgquery.Scan(inner); err == nil {
				if fault := dynamicFault(inner, scanned.GetTokens(), depth+1); fault != "" {
					return fault
				}
			}
		}
	}
	return ""
}

// executeText is the SQL of the execute whose argument starts at tokens[from], of text, a body
// whose tokens past their comments are tokens: string literals and calls of format (formatText)
// joined by ||, up to the semicolon, into, using or loop after them. why says what else the
// argument holds, which the census cannot put together, "" where it holds nothing else.
func executeText(text string, tokens []*pg_query.ScanToken, from int) (sql, why string) {
	word := func(at int) string {
		if at >= len(tokens) {
			return "nothing"
		}
		return strconv.Quote(text[tokens[at].GetStart():tokens[at].GetEnd()])
	}
	var parts []string
	for at := from; ; at++ {
		switch {
		case at < len(tokens) && tokens[at].GetToken() == pg_query.Token_SCONST:
			parts = append(parts, literalText(text[tokens[at].GetStart():tokens[at].GetEnd()]))
		case at+1 < len(tokens) && tokens[at].GetToken() == pg_query.Token_FORMAT && tokens[at+1].GetToken() == pg_query.Token_ASCII_40:
			formatted, closing, why := formatText(text, tokens, at+1)
			if why != "" {
				return "", why
			}
			parts, at = append(parts, formatted), closing
		default:
			return "", "its argument holds " + word(at) + ", which is neither a string literal nor a call of format"
		}
		next := at + 1
		switch {
		case next < len(tokens) && tokens[next].GetToken() == pg_query.Token_Op && text[tokens[next].GetStart():tokens[next].GetEnd()] == "||":
			at = next
		case next >= len(tokens) || slices.Contains([]pg_query.Token{pg_query.Token_ASCII_59, pg_query.Token_INTO, pg_query.Token_USING}, tokens[next].GetToken()) ||
			foldedName(text, tokens[next]) == "loop":
			return strings.Join(parts, ""), ""
		default:
			return "", "its argument holds " + word(next) + " after a string literal or a call of format, which only || joins"
		}
	}
}

// formatText is the text the call of format whose argument list opens at tokens[open], of text,
// gives, and the index of the parenthesis that closes the list: each argument is one token, the
// first a string literal whose every directive is %% or %s, and each %s takes the next argument,
// a string literal, as its text, or an integer variable the body declares once
// (integerVariables), as builtPart, which digits or nothing stand for. why says what else the call
// holds, "" where it holds nothing else.
func formatText(text string, tokens []*pg_query.ScanToken, open int) (formatted string, closing int, why string) {
	closing = matchingParenthesis(tokens, open)
	if closing >= len(tokens) {
		return "", closing, "a call of format in it has no closing parenthesis"
	}
	var arguments []*pg_query.ScanToken
	for at := open + 1; at < closing; at++ {
		if (at-open)%2 == 1 {
			arguments = append(arguments, tokens[at])
		} else if tokens[at].GetToken() != pg_query.Token_ASCII_44 {
			return "", closing, "a call of format in it takes an argument of more than one token"
		}
	}
	if len(arguments) == 0 || arguments[0].GetToken() != pg_query.Token_SCONST {
		return "", closing, "a call of format in it has no string literal for its text"
	}
	integers := integerVariables(text, tokens)
	format := literalText(text[arguments[0].GetStart():arguments[0].GetEnd()])
	var out strings.Builder
	next := 1
	for at := 0; at < len(format); at++ {
		if format[at] != '%' {
			out.WriteByte(format[at])
			continue
		}
		directive := format[at:min(at+2, len(format))]
		at++
		switch {
		case directive == "%%":
			out.WriteByte('%')
		case directive != "%s":
			return "", closing, "a call of format in it has the directive " + strconv.Quote(directive) + ", of which the census reads %% and %s alone"
		case next >= len(arguments):
			return "", closing, "a call of format in it has more directives than arguments"
		case arguments[next].GetToken() == pg_query.Token_SCONST:
			out.WriteString(literalText(text[arguments[next].GetStart():arguments[next].GetEnd()]))
			next++
		case integers[foldedName(text, arguments[next])]:
			out.WriteString(builtPart)
			next++
		default:
			return "", closing, "a call of format in it gives a %s " + strconv.Quote(text[arguments[next].GetStart():arguments[next].GetEnd()]) +
				", which is neither a string literal nor an integer variable the body declares once"
		}
	}
	return out.String(), closing, ""
}

// integerVariables are the variables of an integer type that a body, text whose tokens past their
// comments are tokens, declares once, in the declare section it starts with, where it holds no
// other declare section, whose declaration of the same name would hide one.
func integerVariables(text string, tokens []*pg_query.ScanToken) map[string]bool {
	integers := map[string]bool{}
	if len(tokens) == 0 || tokens[0].GetToken() != pg_query.Token_DECLARE ||
		slices.ContainsFunc(tokens[1:], func(token *pg_query.ScanToken) bool { return token.GetToken() == pg_query.Token_DECLARE }) {
		return integers
	}
	types := []pg_query.Token{pg_query.Token_INTEGER, pg_query.Token_INT_P, pg_query.Token_BIGINT, pg_query.Token_SMALLINT}
	ends := []pg_query.Token{pg_query.Token_ASCII_59, pg_query.Token_COLON_EQUALS, pg_query.Token_DEFAULT, pg_query.Token_ASCII_61, pg_query.Token_NOT}
	declared := map[string]int{}
	start := 1
	for at := 1; at < len(tokens) && tokens[at].GetToken() != pg_query.Token_BEGIN_P; at++ {
		if tokens[at].GetToken() != pg_query.Token_ASCII_59 {
			continue
		}
		declaration := tokens[start : at+1]
		start = at + 1
		name := foldedName(text, declaration[0])
		declared[name]++
		if len(declaration) >= 3 && slices.Contains(types, declaration[1].GetToken()) && slices.Contains(ends, declaration[2].GetToken()) {
			integers[name] = true
		}
	}
	for name, count := range declared {
		if count > 1 {
			delete(integers, name)
		}
	}
	return integers
}

// codeTokens is tokens less their comments.
func codeTokens(tokens []*pg_query.ScanToken) []*pg_query.ScanToken {
	return slices.DeleteFunc(slices.Clone(tokens), func(token *pg_query.ScanToken) bool {
		return token.GetToken() == pg_query.Token_SQL_COMMENT || token.GetToken() == pg_query.Token_C_COMMENT
	})
}

// foldedName is the name token names in text as Postgres folds it: a quoted identifier's within
// its quotes, any other word lower-cased.
func foldedName(text string, token *pg_query.ScanToken) string {
	if word := text[token.GetStart():token.GetEnd()]; !strings.HasPrefix(word, `"`) {
		return strings.ToLower(word)
	}
	return tokenName(text, token)
}

// literalText is the text a string literal, a constant's token as the scanner reads it, holds: a
// dollar-quoted one's between its tags, a quoted one's with each doubled quote one, and an
// escaped one's with each backslash escape of a quote or a backslash undone.
func literalText(literal string) string {
	if strings.HasPrefix(literal, "$") {
		tag := literal[:strings.Index(literal[1:], "$")+2]
		return strings.TrimSuffix(strings.TrimPrefix(literal, tag), tag)
	}
	escaped := strings.HasPrefix(literal, "e") || strings.HasPrefix(literal, "E")
	inner := strings.TrimSuffix(literal[strings.IndexByte(literal, '\'')+1:], "'")
	inner = strings.ReplaceAll(inner, "''", "'")
	if escaped {
		inner = strings.NewReplacer(`\'`, `'`, `\\`, `\`).Replace(inner)
	}
	return inner
}

// stringConstant is the value of the string constant name the Go file at path, from the module's
// root, declares.
func stringConstant(t *testing.T, path, name string) string {
	t.Helper()
	if text, ok := stringLiteral(declaredValue(t, path, token.CONST, name)); ok {
		return text
	}
	t.Fatalf("%s declares %s other than as a string literal", path, name)
	return ""
}

// stringList is each element of the slice of strings the package-level variable name, of the Go
// file at path from the module's root, holds: a composite literal of string literals.
func stringList(t *testing.T, path, name string) []string {
	t.Helper()
	literal, ok := declaredValue(t, path, token.VAR, name).(*ast.CompositeLit)
	if !ok {
		t.Fatalf("%s declares %s other than as a composite literal", path, name)
	}
	var list []string
	for _, element := range literal.Elts {
		text, ok := stringLiteral(element)
		if !ok {
			t.Fatalf("%s lists %s in %s, which is no string literal", path, types.ExprString(element), name)
		}
		list = append(list, text)
	}
	return list
}

// declaredValue is the value the Go file at path, from the module's root, gives name in a
// declaration of kind tok.
func declaredValue(t *testing.T, path string, tok token.Token, name string) ast.Expr {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), linttest.FromTest(path), nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != tok {
			continue
		}
		for _, spec := range gen.Specs {
			value := spec.(*ast.ValueSpec)
			for index, ident := range value.Names {
				if ident.Name == name && index < len(value.Values) {
					return value.Values[index]
				}
			}
		}
	}
	t.Fatalf("%s declares no %s %s", path, tok, name)
	return nil
}

// stringLiteral is the text of expression where it is a string literal.
func stringLiteral(expression ast.Expr) (string, bool) {
	literal, ok := expression.(*ast.BasicLit)
	if !ok || literal.Kind != token.STRING {
		return "", false
	}
	text, err := strconv.Unquote(literal.Value)
	return text, err == nil
}
