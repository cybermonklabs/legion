package capabilitycensus

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"

	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
	"github.com/sjawhar/envoy/testcheckout"
)

// migrationsDir is the store's migrations, from the module's root.
const migrationsDir = "internal/dispatch/store/migrations"

// A statement that reads a view runs the calls of the view's query, which its text does not show,
// so viewCalls holds each view the migrations leave, with each call of it that provenCall cannot
// prove, none where it makes none; readOnlyFunctions holds each function the migrations create
// that the census proves only reads (readMigrations); Census.Triggers names each trigger, rule and
// child table they leave that runs where a write Census.Resolution admits runs (writeRunFaults);
// and a migration that makes a statement run what the census does not read fails here: a function
// or an aggregate named as a built-in of readOnlyBuiltins, which a call of that built-in could
// resolve to, a cast, an operator, an extension migrationExtensions does not name, which names no
// other, dynamic SQL the census cannot put together, and an object outside public.
func TestViewCallsAreTheMigrations(t *testing.T) {
	t.Parallel()
	read := readMigrations(t, testcheckout.In(t, filepath.Join("../../..", migrationsDir)))
	for _, fault := range append(read.faults, writeRunFaults(read, Stops.Resolution, Stops.Triggers)...) {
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

func TestRoutineAttachmentsDoNotDependOnTheSharedSchema(t *testing.T) {
	t.Parallel()
	const (
		table    = "create table tester_tokens_child (like agent_tokens);\n"
		inherit  = "alter table tester_tokens_child inherit agent_tokens;\n"
		remove   = "alter table tester_tokens_child no inherit agent_tokens;\n"
		adopt    = "create or replace function tester_adopt() returns void language plpgsql as $$ begin " + inherit + "end $$;\n"
		stays    = "makes tester_tokens_child no longer inherit agent_tokens, which the routine tester_adopt() the migrations leave"
		uncalled = "runs, in a do block, an execute or a function's body, which need not run, SQL that drops or renames the routine tester_adopt()"
		replaced = `create table tester_tokens_child (like agent_tokens);
create function tester_adopt() returns void language plpgsql as $$
begin
  alter table tester_tokens_child inherit agent_tokens;
end $$;
create or replace function tester_adopt() returns void language plpgsql as $$
begin
  alter table tester_tokens_child inherit agent_tokens;
end $$;
alter table tester_tokens_child inherit agent_tokens;
alter table tester_tokens_child no inherit agent_tokens;
`
		cleanup = `create table tester_tokens_child (like agent_tokens);
create function tester_adopt() returns void language plpgsql as $$
begin
  alter table tester_tokens_child inherit agent_tokens;
end $$;
create function tester_cleanup() returns void language plpgsql as $$
begin
  if false then
    drop function tester_adopt();
  end if;
end $$;
alter table tester_tokens_child inherit agent_tokens;
alter table tester_tokens_child no inherit agent_tokens;
`
	)
	for _, row := range []struct {
		name, migration string
		want            []string
	}{
		{"already inherited", table + inherit + adopt + remove, []string{stays}},
		{"same body replaced after inheritance", table + adopt + inherit + adopt + remove, []string{stays}},
		{"tester replacement fixture", replaced, []string{stays}},
		{"two attaching routines", table + adopt + strings.ReplaceAll(adopt, "tester_adopt", "tester_other") +
			inherit + "drop function tester_adopt();\n" + remove, []string{strings.ReplaceAll(stays, "tester_adopt", "tester_other")}},
		{"tester uncalled cleanup fixture", cleanup, []string{uncalled, stays}},
		{"conditional cleanup", table + adopt + inherit +
			"do $$ begin if false then drop function tester_adopt(); end if; end $$;\n" + remove, []string{uncalled, stays}},
		{"already inherited and routine dropped", table + inherit + adopt + "drop function tester_adopt();\n" + remove, nil},
		{"same body replaced and routine dropped", table + adopt + inherit + adopt + "drop function tester_adopt();\n" + remove, nil},
		{"routine replaced with no attachment", table + adopt + inherit +
			"create or replace function tester_adopt() returns void language sql as $$ select 1 $$;\n" + remove, nil},
		{"both routines dropped", table + adopt + strings.ReplaceAll(adopt, "tester_adopt", "tester_other") + inherit +
			"drop function tester_adopt(), tester_other();\n" + remove, nil},
		{"cleanup actually removes routine", table + adopt + inherit + "drop function tester_adopt();\n" + remove, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "0001_routine.up.sql"), []byte(row.migration), 0o600); err != nil {
				t.Fatal(err)
			}
			faults := readMigrations(t, dir).faults
			if len(faults) != len(row.want) {
				t.Fatalf("the migration gives faults %q, want faults starting %q", faults, row.want)
			}
			for at, want := range row.want {
				if !strings.HasPrefix(faults[at], "0001_routine.up.sql "+want) {
					t.Errorf("fault %d is %q, want one starting %q", at, faults[at], want)
				}
			}
		})
	}
}

func TestABodyCannotReplaceOrRenameAnAttachingRoutine(t *testing.T) {
	t.Parallel()
	for _, statement := range []string{
		"create or replace function tester_adopt() returns void language plpgsql as $$ begin return; end $$",
		"alter function tester_adopt() rename to tester_other",
	} {
		dir := t.TempDir()
		seed := "create function tester_adopt() returns void language sql as $$ alter table tester_tokens_child inherit agent_tokens $$;\n" +
			"alter table tester_tokens_child inherit agent_tokens;\n"
		if err := os.WriteFile(filepath.Join(dir, "0001_seed.up.sql"), []byte(seed), 0o600); err != nil {
			t.Fatal(err)
		}
		read := readMigrations(t, dir)
		if len(read.faults) != 0 {
			t.Fatal(read.faults)
		}
		state := migrationState{triggers: read.triggers, rules: read.rules, children: read.children,
			routines: map[string][]childLink{"tester_adopt()": {{child: "tester_tokens_child", parent: "agent_tokens"}}}}
		if fault := state.bodyRuns([]string{statement}); fault == "" {
			t.Errorf("body statement %q changed a callable routine without a fault", statement)
		}
		if links := state.routines["tester_adopt()"]; len(links) != 1 {
			t.Errorf("body statement %q erased the callable routine's attachments: %v", statement, state.routines)
		}
	}
}

func TestPossiblePartitionCycleTraversalTerminates(t *testing.T) {
	graph := migrationState{children: map[string]migrationChild{
		"tokens_a": {table: "tokens_a", parents: []string{"tokens_b"}, partition: true},
		"tokens_b": {table: "tokens_b", parents: []string{"tokens_a"}, partition: true},
	}}
	if descendants := graph.partitions("tokens_a"); !slices.Equal(descendants, []string{"tokens_b"}) {
		t.Fatalf("cyclic possible descendants are %q, want tokens_b once", descendants)
	}
}

func TestPossiblePartitionCyclesTerminateAndReport(t *testing.T) {
	dir := t.TempDir()
	migration := `create table tokens_a (like agent_tokens);
create table tokens_b (like agent_tokens);
create function possible_attach() returns void language plpgsql as $$
begin
  alter table tokens_a attach partition tokens_b for values in ('b');
end $$;
alter table tokens_b attach partition tokens_a for values in ('a');
alter table agent_tokens attach partition tokens_a for values in ('a');`
	if err := os.WriteFile(filepath.Join(dir, "0001_cycle.up.sql"), []byte(migration), 0o600); err != nil {
		t.Fatal(err)
	}
	read := readMigrations(t, dir)
	if len(read.faults) != 0 {
		t.Fatal(read.faults)
	}
	faults := writeRunFaults(read, admittedWrites, nil)
	if len(faults) != 3 {
		t.Fatalf("the possible cycle gives faults %q, want its three child relationships", faults)
	}
	for _, want := range []string{"child tokens_a of agent_tokens", "child tokens_a of tokens_b", "child tokens_b of tokens_a"} {
		if !slices.ContainsFunc(faults, func(fault string) bool { return strings.Contains(fault, `"`+want+`"`) }) {
			t.Errorf("the possible cycle gives faults %q, want %s reported", faults, want)
		}
	}
}

// migrationsRead is what readMigrations reads of a directory of migrations: each view, as the
// latest migration to define it leaves it, with each call of its query, and of each view it
// reads, that provenCall cannot prove; each function they create that the census proves only
// reads (readOnlyFunctions), sorted; each extension they create, sorted; each trigger and each
// rule they leave, by "<table>.<name>", and each partition and inheritance child, by its name
// (writeRuns); and each fault of a migration TestViewCallsAreTheMigrations names, and of a view
// whose query takes a lock, ends a transaction or is no text the scanner reads.
type migrationsRead struct {
	views                         map[string][]string
	functions, extensions, faults []string
	triggers                      map[string]migrationTrigger
	rules                         map[string]migrationRule
	children                      map[string]migrationChild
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
	state := migrationState{queries: map[string]string{}, created: map[string]bool{}, functions: map[string][]migrationFunction{},
		triggers: map[string]migrationTrigger{}, rules: map[string]migrationRule{}, children: map[string]migrationChild{}, routines: map[string][]childLink{}}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		statements, err := migrationStatements(string(data))
		if err != nil {
			read.faults = append(read.faults, filepath.Base(path)+" is no text Postgres's parser reads: "+err.Error())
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
	for key, trigger := range state.triggers {
		for _, definition := range state.functions[trigger.function] {
			trigger.functions = append(trigger.functions, definition.text)
		}
		state.triggers[key] = trigger
	}
	read.triggers, read.rules, read.children = state.triggers, state.rules, state.children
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

// migrationStatements is each statement of a migration's text, as Postgres's parser splits it, so
// a standard body's semicolons stay within its function's statement: its tokens, past its
// comments, joined by a space, each collapsed as the fold collapses a statement but a string
// literal, which keeps its text, so a do block's body is read with the line ends that end its
// comments.
func migrationStatements(text string) ([]string, error) {
	tree, err := pgquery.Parse(text)
	if err != nil {
		return nil, err
	}
	scanned, err := pgquery.Scan(text)
	if err != nil {
		return nil, err
	}
	tokens := scanned.GetTokens()
	statements := make([]string, 0, len(tree.GetStmts()))
	at := 0
	for _, raw := range tree.GetStmts() {
		end := int32(len(text))
		if raw.GetStmtLen() > 0 {
			end = raw.GetStmtLocation() + raw.GetStmtLen()
		}
		var words []string
		for ; at < len(tokens) && tokens[at].GetStart() < end; at++ {
			switch token := tokens[at]; {
			case token.GetStart() < raw.GetStmtLocation(), token.GetToken() == pg_query.Token_SQL_COMMENT, token.GetToken() == pg_query.Token_C_COMMENT:
			case token.GetToken() == pg_query.Token_SCONST:
				words = append(words, text[token.GetStart():token.GetEnd()])
			default:
				words = append(words, sqltext.Collapse(text[token.GetStart():token.GetEnd()]))
			}
		}
		// The parser counts the semicolon of an empty statement after this one as this one's.
		for len(words) > 0 && words[len(words)-1] == ";" {
			words = words[:len(words)-1]
		}
		statements = append(statements, strings.Join(words, " "))
	}
	return statements, nil
}

// migrationState is what readMigrations has read of the migrations so far: the query of each view
// by its name, each extension created, each definition of each function and aggregate by its
// name, each in public (dynamicFault, publicAlone), each trigger and each rule by
// "<table>.<name>", each partition and inheritance child by its name, and each child the body of
// a routine the migrations leave can attach, by the routine (routineKey).
type migrationState struct {
	queries   map[string]string
	created   map[string]bool
	functions map[string][]migrationFunction
	triggers  map[string]migrationTrigger
	rules     map[string]migrationRule
	children  map[string]migrationChild
	routines  map[string][]childLink
	// A routine records attachment statements even when the shared schema already has the link.
	attachments *[]childLink
}

// migrationFunction is one definition of a function a migration creates: its signature
// (functionSignature); whether it is written in SQL with no SET clause and its body a string
// literal; the statements of that body (migrationStatements), none where it has none the parser
// reads; and its statement, with each later alter of its name. An aggregate's definition is none
// written in SQL.
type migrationFunction struct {
	signature, text string
	sql             bool
	body            []string
}

// read reads one statement of a migration into state: what it changes of what runs where a write
// of a table runs, by Postgres's parser (writeRuns); and, by its tokens, a create (create), a drop
// of views and a rename of one, a drop of a function or an aggregate, which takes off each
// definition of its signature or, where it names none, of its name, and an alter of one, which
// leaves each definition of its name written in no SQL the census reads. And it answers the
// statement's fault: a string literal whose text, read as a migration's, creates an object
// (stringCreate), dynamic SQL the census does not read (dynamicFault), writeRuns', a child taken
// off that a routine the migrations leave adds again (routineTakes), a create's, and an alter of a
// domain's check (domainCheck).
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
	before := childLinks(state.children)
	if fault := state.writeRuns(statement); fault != "" {
		return fault
	}
	if fault := state.routineTakes(before); fault != "" {
		return fault
	}
	is := tokenIs(tokens)
	routines := []pg_query.Token{pg_query.Token_FUNCTION, pg_query.Token_AGGREGATE, pg_query.Token_ROUTINE}
	switch {
	case is(0, pg_query.Token_ALTER) && is(1, pg_query.Token_DOMAIN_P):
		return domainCheck(statement, tokens)
	case is(0, pg_query.Token_CREATE):
		return state.create(statement, tokens)
	case is(0, pg_query.Token_DROP) && is(1, pg_query.Token_VIEW):
		for index := pastIfExists(tokens, 2); index < len(tokens); index++ {
			view, after := statementName(statement, tokens, index)
			delete(state.queries, view)
			if !is(after, pg_query.Token_ASCII_44) {
				break
			}
			index = after
		}
	case is(0, pg_query.Token_DROP) && is(1, routines...):
		for index := pastIfExists(tokens, 2); index < len(tokens); index++ {
			function, after := statementName(statement, tokens, index)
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
		function, _ := statementName(statement, tokens, 2)
		for index := range state.functions[function] {
			state.functions[function][index].sql = false
			state.functions[function][index].text += "\n" + statement
		}
	case is(0, pg_query.Token_ALTER) && is(1, pg_query.Token_VIEW, pg_query.Token_TABLE):
		view, after := statementName(statement, tokens, pastIfExists(tokens, 2))
		if query, ok := state.queries[view]; ok && is(after, pg_query.Token_RENAME) && is(after+1, pg_query.Token_TO) {
			renamed, _ := statementName(statement, tokens, after+2)
			delete(state.queries, view)
			state.queries[renamed] = query
		}
	}
	return ""
}

// create reads a create statement of a migration, whose tokens are tokens, into state: of a
// view, of an extension, and of a function or an aggregate, which replaces the definition of its
// name of the same signature. And it answers the statement's fault: a create of a function, a
// procedure or an aggregate named as a built-in of readOnlyBuiltins, of a cast, of an operator, or
// of an extension migrationExtensions does not name or with cascade; a rule, a row-level security
// policy or a domain's check whose text calls what provenCall cannot prove, takes a lock or
// notifies, or is no text the scanner reads (expressionFault), since a statement runs it where its
// text does not show it (a domain's check where it casts to the domain, or pg_input_is_valid reads
// it); and a create of a schema, or of an object in a schema other than public.
func (state migrationState) create(statement string, tokens []*pg_query.ScanToken) string {
	is := tokenIs(tokens)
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
		if fault := outside(pastIfExists(tokens, index+1)); fault != "" {
			return fault
		}
	}
	switch {
	case is(index, pg_query.Token_DOMAIN_P):
		return domainCheck(statement, tokens)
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
		view, after := statementName(statement, tokens, index+1)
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
		function, after := statementName(statement, tokens, index+1)
		if readOnlyBuiltins[function] != "" {
			return "creates a function named " + function + ", which a call of the built-in readOnlyBuiltins names can resolve to: name it otherwise"
		}
		if !is(after, pg_query.Token_ASCII_40) {
			return ""
		}
		switch definition := functionDefinition(statement, tokens, after); {
		case is(index, pg_query.Token_FUNCTION):
			definition.text = statement
			state.define(function, definition)
		case is(index, pg_query.Token_AGGREGATE):
			state.define(function, migrationFunction{signature: definition.signature, text: statement})
		}
	case is(index, pg_query.Token_CAST):
		return "creates a cast, which a statement runs where it casts, naming no function: the census reads no cast"
	case is(index, pg_query.Token_OPERATOR) && !is(index+1, pg_query.Token_CLASS, pg_query.Token_FAMILY):
		return "creates an operator, which a statement runs where it uses it, naming no function: the census reads no operator"
	case is(index, pg_query.Token_EXTENSION):
		extension, after := statementName(statement, tokens, pastIfExists(tokens, index+1))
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
	return ""
}

// statementName is the name that starts at tokens[index], of statement, past any schema's, and
// the index after it.
func statementName(statement string, tokens []*pg_query.ScanToken, index int) (string, int) {
	for tokenIs(tokens)(index+1, pg_query.Token_ASCII_46) {
		index += 2
	}
	if index >= len(tokens) {
		return "", index
	}
	return tokenName(statement, tokens[index]), index + 1
}

// pastIfExists is the index past the if exists or the if not exists at tokens[index], index
// where neither is there.
func pastIfExists(tokens []*pg_query.ScanToken, index int) int {
	is := tokenIs(tokens)
	switch {
	case is(index, pg_query.Token_IF_P) && is(index+1, pg_query.Token_EXISTS):
		return index + 2
	case is(index, pg_query.Token_IF_P) && is(index+1, pg_query.Token_NOT) && is(index+2, pg_query.Token_EXISTS):
		return index + 3
	}
	return index
}

// domainCheck is the fault of the domain check statement holds, whose tokens are tokens
// (expressionFault), "" where it holds none.
func domainCheck(statement string, tokens []*pg_query.ScanToken) string {
	for at := 0; at+1 < len(tokens); at++ {
		if tokens[at].GetToken() == pg_query.Token_CHECK {
			return expressionFault("domain check", statement[tokens[at+1].GetStart():])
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
// standard body (begin atomic), whose statements the parser reads.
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
