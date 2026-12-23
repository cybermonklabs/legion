package capabilitycensus

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

// migrationsDir is the store's migrations, from the module's root.
const migrationsDir = "internal/dispatch/store/migrations"

// A statement that reads a view runs the calls of the view's query, which its text does not show,
// so viewCalls holds each view the migrations leave, with each call of it that provenCall cannot
// prove, none where it makes none; readOnlyFunctions holds each function the migrations create
// that the census proves only reads (readMigrations); Census.Triggers names each trigger they
// leave that can fire on a write Census.Resolution admits (triggerFaults); and a migration that
// makes a statement run what the census does not read fails here: a function or an aggregate
// named as a built-in of readOnlyBuiltins, which a call of that built-in could resolve to, a cast,
// an operator, an extension migrationExtensions does not name, which names no other, dynamic SQL
// the census cannot put together, and an object outside public.
func TestViewCallsAreTheMigrations(t *testing.T) {
	t.Parallel()
	read := readMigrations(t, linttest.FromTest(migrationsDir))
	for _, fault := range append(read.faults, triggerFaults(read.triggers, Stops.Resolution, Stops.Triggers)...) {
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

// A trigger the migrations leave on a table an entry of Census.Resolution writes, as their latest
// create, rename and drop of it and of its table and columns leave it, reports where it can fire
// on an entry's write and Census.Triggers does not name it: a trigger for each statement, the
// default, an insert or a delete trigger, and an update trigger with no OF list or whose OF list
// names a column the entry writes. An update trigger whose OF list names no such column, a
// trigger on a table no entry writes, one dropped alone or with its table, and one named with the
// code its reason reads are none; a name whose code moved, and a name of no such trigger, report.
func TestTheMigrationsNameEachTriggerThatCanFireOnAnAdmittedWrite(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	migration := `create function people_signin_epoch_advance() returns trigger language plpgsql as $$
begin
  new.signin_epoch := old.signin_epoch + 1;
  return new;
end $$;
create trigger people_signin_epoch_advance before update of signed_in_at, signin_epoch on people
  for each row execute function people_signin_epoch_advance();
create function audited() returns trigger language plpgsql as $$ begin insert into audit values (new.email); return new; end $$;
create trigger people_confirmed_audit after update of confirmed_at on people for each row execute function audited();
create trigger people_signed_in after update of signed_in_at on people for each row execute function audited();
create trigger people_renamed_column after update of confirmed_on on people for each row execute function audited();
alter table people rename column confirmed_on to confirmed_at;
create trigger tokens_inserted after insert on agent_tokens for each row execute function audited();
create trigger tokens_moved after update of last_used_at on agent_tokens for each row execute function audited();
alter trigger tokens_moved on agent_tokens rename to tokens_kept;
create trigger read_tokens_deleted after delete on old_read_tokens for each row execute function audited();
alter table old_read_tokens rename to agent_read_tokens;
create trigger proofs_statement after update of other on dpop_proofs execute function audited();
create trigger proofs_dropped after insert on dpop_proofs for each row execute function audited();
drop trigger if exists proofs_dropped on dpop_proofs;
create trigger sessions_before after insert on user_sessions for each row execute function audited();
drop table user_sessions;
create trigger sessions_updated before update on public.user_sessions for each row execute procedure audited();
create trigger steps_inserted after insert on steps for each row execute function audited();`
	if err := os.WriteFile(filepath.Join(dir, "0001_triggers.up.sql"), []byte(migration), 0o600); err != nil {
		t.Fatal(err)
	}
	writes := []ResolutionWrite{
		{Site: SiteKey{Function: "api.server.personalTokenActor", Form: "Exec", Ordinal: 1}, Table: "agent_read_tokens", Columns: []string{"last_used_at"}},
		{Site: SiteKey{Function: "api.server.personalTokenActor", Form: "Exec", Ordinal: 1}, Table: "agent_tokens", Columns: []string{"last_used_at"}},
		{Site: SiteKey{Function: "dpopreplay.DPoPProofs.CheckAndSetDPoPProofUsed", Form: "QueryRow", Ordinal: 1}, Table: "dpop_proofs", Columns: []string{"expires_at", "htu", "jti"}},
		{Site: SiteKey{Function: "peoplestore.PgPeopleStore.Confirm", Form: "Exec", Ordinal: 1}, Table: "people", Columns: []string{"confirmed_at", "refresh_token"}},
		{Site: SiteKey{Function: "peoplestore.PgSessionStore.RevokeSessions", Form: "Exec", Ordinal: 1}, Table: "user_sessions", Columns: []string{"generation", "login"}},
		{Site: SiteKey{Function: "peoplestore.PgPeopleStore.EndSubject", Form: "Begin", Ordinal: 1}},
	}
	named := map[string]Trigger{
		"people.people_signin_epoch_advance": {Code: "30ebbb1a363030ae",
			Reason: "it fires on an update that writes signed_in_at or signin_epoch, which no entry writes, and only sets NEW.signin_epoch"},
		"agent_read_tokens.read_tokens_deleted": {Code: "2fba94eb54e1c984", Reason: "a delete of a token's row, which no entry makes"},
		"agent_tokens.tokens_kept":              {Code: "0123456789abcdef", Reason: "a pin of code the trigger no longer hashes to"},
		"people.people_gone":                    {Code: "0123456789abcdef", Reason: "a name of a trigger the migrations do not leave"},
	}
	faults := triggerFaults(readMigrations(t, dir).triggers, writes, named)
	wantFaults := []string{
		"the trigger agent_tokens.tokens_inserted can fire on the write of api.server.personalTokenActor (Exec 1), and runs audited",
		"Census.Triggers pins agent_tokens.tokens_kept as 0123456789abcdef",
		"the trigger dpop_proofs.proofs_statement can fire on the write of dpopreplay.DPoPProofs.CheckAndSetDPoPProofUsed (QueryRow 1), and runs audited",
		"the trigger people.people_confirmed_audit can fire on the write of peoplestore.PgPeopleStore.Confirm (Exec 1), and runs audited",
		"the trigger people.people_renamed_column can fire on the write of peoplestore.PgPeopleStore.Confirm (Exec 1), and runs audited",
		"the trigger user_sessions.sessions_updated can fire on the write of peoplestore.PgSessionStore.RevokeSessions (Exec 1), and runs audited",
		"Census.Triggers names people.people_gone, and the migrations leave no such trigger",
	}
	if len(faults) != len(wantFaults) {
		t.Fatalf("the migrations give the faults %q, want those starting %q", faults, wantFaults)
	}
	for index, want := range wantFaults {
		if !strings.HasPrefix(faults[index], want) {
			t.Errorf("the migrations' fault %d is %q, want one starting %q", index, faults[index], want)
		}
	}
}

// migrationsRead is what readMigrations reads of a directory of migrations: each view, as the
// latest migration to define it leaves it, with each call of its query, and of each view it
// reads, that provenCall cannot prove; each function they create that the census proves only
// reads (readOnlyFunctions), sorted; each extension they create, sorted; each trigger they leave,
// by "<table>.<trigger>"; and each fault of a migration TestViewCallsAreTheMigrations names, and of
// a view whose query takes a lock, ends a transaction or is no text the scanner reads.
type migrationsRead struct {
	views                         map[string][]string
	functions, extensions, faults []string
	triggers                      map[string]migrationTrigger
}

// migrationTrigger is a trigger the migrations leave, as the latest create, rename and drop of it,
// of its table and of its columns leave it: its table and its name; the events it fires on
// (CreateTrigStmt.Events); each column of its update's OF list, none where it has none; whether it
// fires for each row, where it fires for each statement otherwise; its function, by name; its
// statement; and, once readMigrations has read every migration, the text of each definition of its
// function they leave.
type migrationTrigger struct {
	table, name, function, statement string
	events                           int32
	columns, functions               []string
	row                              bool
}

// The events a trigger fires on, as CreateTrigStmt.Events holds them (Postgres's pg_trigger.h).
const (
	triggerInsert = 1 << 2
	triggerDelete = 1 << 3
	triggerUpdate = 1 << 4
)

// key is trigger's name in Census.Triggers.
func (trigger migrationTrigger) key() string {
	return trigger.table + "." + trigger.name
}

// fires reports whether trigger can fire on a write of columns of its table: it fires for each
// statement, on an insert or a delete, or on an update with no OF list or one that names one of
// columns.
func (trigger migrationTrigger) fires(columns []string) bool {
	switch {
	case !trigger.row || trigger.events&(triggerInsert|triggerDelete) != 0:
		return true
	case trigger.events&triggerUpdate != 0:
		return len(trigger.columns) == 0 || slices.ContainsFunc(trigger.columns, func(column string) bool { return slices.Contains(columns, column) })
	}
	return false
}

// code is the hash of what an entry of Census.Triggers for trigger reads: its statement, each
// definition of its function, and the table and columns of each of writes, the entries of
// Census.Resolution of its table.
func (trigger migrationTrigger) code(writes []ResolutionWrite) string {
	lines := map[string]bool{"trigger " + trigger.key() + " " + trigger.statement: true}
	for _, definition := range trigger.functions {
		lines["function "+trigger.function+" "+definition] = true
	}
	for _, write := range writes {
		lines["writes "+write.Table+" "+strings.Join(write.Columns, ", ")] = true
	}
	return linesHash(lines)
}

// triggerFaults is the fault of each trigger of triggers on a table an entry of writes
// (Census.Resolution) writes: one that can fire on such an entry's write (fires) that named
// (Census.Triggers) does not name, and one named whose code is not what its entry pins; and of each
// entry of named that names no such trigger.
func triggerFaults(triggers map[string]migrationTrigger, writes []ResolutionWrite, named map[string]Trigger) []string {
	var faults []string
	listed := map[string]bool{}
	for _, key := range slices.Sorted(maps.Keys(triggers)) {
		trigger := triggers[key]
		var admitted []ResolutionWrite
		var firing []string
		for _, write := range writes {
			if write.Table != trigger.table {
				continue
			}
			admitted = append(admitted, write)
			if trigger.fires(write.Columns) {
				firing = append(firing, write.Site.Function+" ("+write.Site.Form+" "+strconv.Itoa(write.Site.Ordinal)+")")
			}
		}
		if len(admitted) == 0 {
			continue
		}
		listed[key] = true
		code := trigger.code(admitted)
		switch entry, ok := named[key]; {
		case !ok && len(firing) > 0:
			faults = append(faults, "the trigger "+key+" can fire on the write of "+strings.Join(firing, ", ")+", and runs "+trigger.function+
				", whose code the census does not read: name it in Census.Triggers, with what it does where it fires and why a caller's resolution may do "+
				"that, pinning "+code)
		case ok && entry.Code != code:
			faults = append(faults, "Census.Triggers pins "+key+" as "+entry.Code+", and the trigger, each definition of its function and the writes "+
				"Census.Resolution admits of its table now hash to "+code+": read its reason again against them, and pin the new hash where it holds")
		}
	}
	for _, key := range slices.Sorted(maps.Keys(named)) {
		if !listed[key] {
			faults = append(faults, "Census.Triggers names "+key+", and the migrations leave no such trigger on a table Census.Resolution writes: take it off")
		}
	}
	return faults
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
		triggers: map[string]migrationTrigger{}}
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
	for key, trigger := range state.triggers {
		for _, definition := range state.functions[trigger.function] {
			trigger.functions = append(trigger.functions, definition.text)
		}
		state.triggers[key] = trigger
	}
	read.triggers = state.triggers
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
// by its name, each extension created, each definition of each function and aggregate by its
// name, each in public (dynamicFault, publicAlone), and each trigger by "<table>.<trigger>".
type migrationState struct {
	queries   map[string]string
	created   map[string]bool
	functions map[string][]migrationFunction
	triggers  map[string]migrationTrigger
}

// migrationFunction is one definition of a function a migration creates: its signature
// (functionSignature); whether it is written in SQL with no SET clause and its body a string
// literal; the statements of that body (migrationStatements), none where it has none the scanner
// reads; and its statement, with each later alter of its name. An aggregate's definition is none
// written in SQL.
type migrationFunction struct {
	signature, text string
	sql             bool
	body            []string
}

// read reads one statement of a migration into state: a create (create), a drop of views and a
// rename of one, a drop of a function or an aggregate, which takes off each definition of its
// signature or, where it names none, of its name, and an alter of one, which leaves each
// definition of its name written in no SQL the census reads; and an alter or a drop of a trigger,
// a drop of a table and a rename of a table or of its column (trigger). And it answers the
// statement's fault: a create's, a trigger's, an alter of a domain's check (domainCheck), a string
// literal whose text, read as a migration's, creates an object (stringCreate), and dynamic SQL the
// census does not read (dynamicFault).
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
	is := tokenIs(tokens)
	routines := []pg_query.Token{pg_query.Token_FUNCTION, pg_query.Token_AGGREGATE, pg_query.Token_ROUTINE}
	switch {
	case is(0, pg_query.Token_ALTER) && is(1, pg_query.Token_DOMAIN_P):
		return domainCheck(statement, tokens)
	case is(0, pg_query.Token_CREATE):
		return state.create(statement, tokens)
	case is(0, pg_query.Token_ALTER, pg_query.Token_DROP) && is(1, pg_query.Token_TRIGGER) || is(0, pg_query.Token_DROP) && is(1, pg_query.Token_TABLE):
		return state.trigger(statement)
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
		if is(1, pg_query.Token_TABLE) && slices.ContainsFunc(tokens, func(token *pg_query.ScanToken) bool { return token.GetToken() == pg_query.Token_RENAME }) {
			return state.trigger(statement)
		}
	}
	return ""
}

// create reads a create statement of a migration, whose tokens are tokens, into state: of a
// view, of an extension, of a function or an aggregate, which replaces the definition of its name
// of the same signature, and of a trigger (trigger). And it answers the statement's fault: a
// create of a function, a procedure or an aggregate named as a built-in of readOnlyBuiltins, of a
// cast, of an operator, or of an extension migrationExtensions does not name or with cascade; a
// rule, a row-level security policy or a domain's check whose text calls what provenCall cannot
// prove, takes a lock or notifies, or is no text the scanner reads (expressionFault), since a
// statement runs it where its text does not show it (a domain's check where it casts to the
// domain, or pg_input_is_valid reads it); a trigger's; and a create of a schema, or of an object in
// a schema other than public.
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
	case is(index, pg_query.Token_TRIGGER) || is(index, pg_query.Token_CONSTRAINT) && is(index+1, pg_query.Token_TRIGGER):
		return state.trigger(statement)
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

// trigger reads, by Postgres's parser, a statement of a migration that creates, renames or drops
// a trigger, that renames a table or a column, whose triggers keep to them, or that drops a table,
// and its triggers with it, into state.triggers. It answers the fault of one the parser does not
// read, since the census then cannot tell the triggers a write of the table fires.
func (state migrationState) trigger(statement string) string {
	tree, err := pgquery.Parse(statement)
	if err != nil || len(tree.GetStmts()) != 1 {
		return "holds a statement on a trigger, a table's name or a column's name that Postgres's parser does not read as one statement, so the census " +
			"cannot tell the triggers a write of the table fires"
	}
	switch node := tree.GetStmts()[0].GetStmt().GetNode().(type) {
	case *pg_query.Node_CreateTrigStmt:
		created := node.CreateTrigStmt
		function := nodeNames(created.GetFuncname())
		trigger := migrationTrigger{table: created.GetRelation().GetRelname(), name: created.GetTrigname(), function: function[len(function)-1],
			statement: statement, events: created.GetEvents(), columns: nodeNames(created.GetColumns()), row: created.GetRow()}
		state.triggers[trigger.key()] = trigger
	case *pg_query.Node_DropStmt:
		for _, object := range node.DropStmt.GetObjects() {
			names := nodeNames(object.GetList().GetItems())
			switch removes := node.DropStmt.GetRemoveType(); {
			case removes == pg_query.ObjectType_OBJECT_TRIGGER && len(names) >= 2:
				delete(state.triggers, names[len(names)-2]+"."+names[len(names)-1])
			case removes == pg_query.ObjectType_OBJECT_TABLE && len(names) >= 1:
				maps.DeleteFunc(state.triggers, func(_ string, trigger migrationTrigger) bool { return trigger.table == names[len(names)-1] })
			}
		}
	case *pg_query.Node_RenameStmt:
		renamed := node.RenameStmt
		for _, key := range slices.Sorted(maps.Keys(state.triggers)) {
			trigger := state.triggers[key]
			if trigger.table != renamed.GetRelation().GetRelname() {
				continue
			}
			switch renamed.GetRenameType() {
			case pg_query.ObjectType_OBJECT_TRIGGER:
				if trigger.name != renamed.GetSubname() {
					continue
				}
				trigger.name = renamed.GetNewname()
			case pg_query.ObjectType_OBJECT_TABLE:
				trigger.table = renamed.GetNewname()
			case pg_query.ObjectType_OBJECT_COLUMN:
				trigger.columns = slices.Clone(trigger.columns)
				if at := slices.Index(trigger.columns, renamed.GetSubname()); at >= 0 {
					trigger.columns[at] = renamed.GetNewname()
				}
			}
			delete(state.triggers, key)
			state.triggers[trigger.key()] = trigger
		}
	}
	return ""
}

// nodeNames is the name each of nodes, String nodes of a parse tree, holds.
func nodeNames(nodes []*pg_query.Node) []string {
	names := make([]string, 0, len(nodes))
	for _, node := range nodes {
		names = append(names, node.GetString_().GetSval())
	}
	return names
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
