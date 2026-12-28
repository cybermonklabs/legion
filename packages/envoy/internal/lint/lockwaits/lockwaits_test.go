package lockwaits

import (
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

var testHelperSites = map[string][]string{
	"internal/dispatch/api/helpers.go": {
		"builders.lock", "goneHelper", "lockByVariable", "lockDelivered", "lockLocal", "lockStatements", "lockThings", "lockThingsSQL",
		"lockTwice", "ownersLockWell", "queueByHand", "queueTooEarly", "unlockedHelper"},
	"internal/dispatch/dashboard/dashboard.go": {"lockAssets"},
	"internal/dispatch/store/ownerlock.go":     {"OwnerLockStatement", "OwnersLock", "QueueLockOwner", "ownerLockExclusive", "ownersLock"},
}

var testExemptions = map[string]map[string][]exemption{
	"internal/dispatch/api/exempt.go": {
		"readAnswer":          {{"select body from messages where id = $1 for update", rowLockReadsItsAnswer}},
		"readWhetherAnswered": {{"select 1 from project_controllers", rowLockReadsWhetherARowAnswered}},
		"lockAhead":           {{"with locked as (select id from messages", lockInsideALargerStatement}},
		"lockUnderItsBound":   {{"select pg_advisory_xact_lock(hashtext($1))", lockUnderABoundOfItsOwn}},
		"readTwoAnswers":      {{"where id = $1 for update", rowLockReadsItsAnswer}},
		"readWithTwoEntries": {
			{"select body from messages", rowLockReadsItsAnswer},
			{"where id = $1 for update", rowLockReadsItsAnswer}},
		"constantRead":  {{"select 1 from messages", rowLockReadsItsAnswer}},
		"wrongConstant": {{"select body from messages", rowLockReadsWhetherARowAnswered}},
		"notWith":       {{"select body from messages for update", lockInsideALargerStatement}},
		"noTimeout":     {{"select pg_advisory_xact_lock(hashtext($1))", lockUnderABoundOfItsOwn}},
		"notMigration":  {{"lock table issues", migrationLockWait}},
		"migrationText": {{"create function public.settle()", migrationFunctionText}},
		"sentStatement": {{"select pg_advisory_xact_lock(hashtext($1))", migrationFunctionText}},
		"staleEntry":    {{"for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/api/gone.go": {
		"goneFunction": {{"for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/api/helpers.go": {
		"lockTwice": {{"select pg_advisory_xact_lock(12)", rowLockReadsItsAnswer}}},
	"internal/dispatch/legion/store.go": {
		"writeSetting": {{"select state_url from legion_settings where project = $1 for update", rowLockReadsItsAnswer}}},
	"internal/pgmigrate/lock.go": {
		"takeFirstLocks": {{"lock table , in share update exclusive mode", migrationLockWait}}},
}

var testLockFunctions = []string{"planted_lock", "priority_members_lock"}

// Each lock that waits outside the lock-wait helpers and on neither list is reported: an advisory
// lock, a row lock, a table lock in each spelling Postgres takes (with and without its table word,
// its names filled at run time, a semicolon after them, after another statement), a call of a lock
// function, the owner lock function, a row lock clause held in a folded local, a lock's constant,
// and a lock planted in an exempt function that no entry names, a table lock and an advisory lock
// from a list. A helper site that runs its lock through a call that is no helper (tx.Exec, a Queue
// before the lift) or holds it in a local the rule does not fold is reported, and so is each call
// of a builder (a function, a function that builds several, a field's function literal, and
// another package's function, through its fact) whose answer reaches no helper, and each call that
// passes a lock value (this package's, and another package's, through its fact) to no helper. An
// exemption whose reason its statement does not bear out, two entries that name one lock, an entry
// that names two, a site on both lists, and an entry of either list that names no lock (its
// function's, its function gone, its file gone) are reported, and so is a package with a helper
// site whose test files declare no test whose name ends in PastTheRolesDefault, in the pass that
// holds those test files. The helpers themselves, a Queue after a lift of the default, a builder
// whose answer reaches a helper (as an argument, or through a range each element of which reaches
// one), a value that is not text, the exemptions whose reasons hold, locks that wait for nothing (a
// try, skip locked, nowait), the two spellings of a table lock beyond the rule's reach, a test file,
// test support, the text of a function that a migration installs, a package outside the scope roots, a pass
// that holds none of its package's test files (api's plain pass) and a helper-site package with no test
// file are not.
func TestALockOutsideTheLockWaitHelpersIsReported(t *testing.T) {
	t.Parallel()
	const module = report.ModulePath + "/internal/"
	got := linttest.Reported(t, analysistest.TestData(), newAnalyzer(testHelperSites, testExemptions, testLockFunctions), linttest.Unmatched,
		module+"dispatch/api", module+"dispatch/dashboard", module+"dispatch/delivery", module+"dispatch/legion", module+"dispatch/store",
		module+"dispatch/store/storetest",
		module+"other", module+"pgmigrate")
	linttest.Expect(t, got)
}

// takesALockThatWaits reads each spelling Postgres takes of a table lock that waits, with or
// without its table word and its only, its names a gap or a semicolon after them, alone or after
// another statement, and texts that take no such lock: the words `lock table` alone, English that
// starts with lock, a lock with nowait, which waits for nothing, and the two spellings of a table
// lock beyond its reach. A rendered row is the text the rule reads in the Go source beside it.
func TestEachSpellingOfATableLockThatWaitsIsALock(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		statement string
		waits     bool
	}{
		{`lock issues in share row exclusive mode`, true},
		{`lock only public.issues in access exclusive mode`, true},
		{`lock table a, b`, true},
		{`lock table issue_facts_cursor in share row exclusive mode`, true},
		{`lock "odd" in row exclusive mode`, true},
		{`lock table issues in exclusive mode;`, true},
		{`lock table , in share update exclusive mode`, true},
		{`select 1; lock table issues in share mode`, true},
		{`perform 1; lock issues in share mode`, true},
		{`lock in exclusive mode`, true},
		{`lock only in share row exclusive mode`, true},
		{`lock issues;`, true},
		{`lock only public.issues, b;`, true},
		{`set local statement_timeout = 0; lock table issues in share mode`, true},
		{`lock table`, false},
		{`select 1; lock table`, false},
		{`lock owners`, false},
		{`lock the room`, false},
		{`lock document room: %w`, false},
		{`lock issues in access share mode nowait`, false},
		{`lock table issues nowait`, false},
		{`select 1; lock table issues nowait`, false},
		{`select 1; lock issues in share mode nowait`, false},
		{`set local statement_timeout = 0; lock table issues nowait`, false},
		{`lock issues`, false},
		{normalSQL("lock table " + "  "), false},
	} {
		if waits := takesALockThatWaits(row.statement, nil); waits != row.waits {
			t.Errorf("takesALockThatWaits(%q) = %t, want %t", row.statement, waits, row.waits)
		}
	}
}

// LockFunctionsIn reads a lock function a migration defines, after a nested comment and an E
// string, and one whose body calls another lock function; it reads no function that does more
// than take a lock, none whose language it does not read, and none a later migration redefines to
// do more.
func TestTheLockFunctionsOfPlantedMigrationsAreRead(t *testing.T) {
	t.Parallel()
	migrations := []string{`
-- planted_lock takes one advisory lock and does nothing else.
create or replace function public.planted_lock() returns void language plpgsql as $planted$
begin
  perform pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('planted'), 0); -- the lock alone
end $planted$;
`, `
select E'it\'s; still a string';
/* outer /* inner */ still a comment; */
create or replace function public.planted_nested_lock() returns void language plpgsql as $$
begin
  perform pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('planted-nested'), 0);
end $$;
create function planted_lock_of_locks() returns void language sql as $$ select planted_lock() $$;
create function planted_table_lock() returns void language plpgsql as $$ begin lock table issues in exclusive mode; end $$;
create function planted_work() returns void language plpgsql as $$ begin perform pg_advisory_xact_lock(1); delete from issues; end $$;
create function planted_c_lock() returns void language c as $$ select pg_advisory_xact_lock(1) $$;
create function planted_redefined() returns void language sql as $$ select pg_advisory_xact_lock(1) $$;
`, `
create or replace function planted_redefined() returns void language sql as $$ select pg_advisory_xact_lock(1), 2 $$;
`}
	want := []string{"planted_lock", "planted_lock_of_locks", "planted_nested_lock", "planted_table_lock"}
	if got := LockFunctionsIn(migrations); !slices.Equal(got, want) {
		t.Errorf("LockFunctionsIn of the planted migrations = %q, want %q", got, want)
	}
}

// A function that returns void is a lock function too where its body only holds the rows and the
// sessions its input names, in the forms store.RowSecurityLockBodySQL writes. A body that could
// write, lock harder or lock something else beside them is none.
func TestAFunctionThatHoldsTheRowsItsInputNamesIsALockFunction(t *testing.T) {
	t.Parallel()
	const (
		declared = "declare session_id text; begin "
		sessions = `for session_id in select distinct named.id from (select t.id from unnest(ids) as t(id) where t.id <> 'delete (x) for') named
			loop perform 1 from public.agent_sessions named where named.id = session_id for key share;
			if not found then perform pg_advisory_xact_lock_shared(7, hashtext(session_id)); end if; end loop; `
		rows = `perform 1 from "public"."comments" p join (select nullif(input.id, '') as id from unnest(ids) as input(id)) named on ((p.id::text = named.id))
			order by p."id" for key share of p; `
		guard = "if exists (select from unnest(ids) as t(id) where case when (t.id is null) then (false) else true end) then "
	)
	for _, row := range []struct {
		name, returns, body string
		want                bool
	}{
		{"the sessions, then the rows", "void", declared + sessions + rows + "end", true},
		{"the rows alone", "void", "begin " + rows + "end", true},
		{"both behind a guard", "void", declared + guard + sessions + "end if; " + guard + rows + "end if; end", true},
		{"another answer where the guard fails", "void", "begin " + guard + rows + "else update issues set title = ''; end if; end", false},
		{"a guard that could write", "void", "begin " + strings.Replace(guard, "unnest(ids)", "settled(ids)", 1) + rows + "end if; end", false},
		{"an answer beside the locks", "text", "begin " + rows + "return 'held'; end", false},
		{"another return type", "text", "begin " + rows + "end", false},
		{"a write after the locks", "void", "begin " + rows + "update issues set title = ''; end", false},
		{"a write inside the read", "void", "begin perform 1 from (with gone as (delete from asks returning id) select id from gone) p for key share of p; end", false},
		{"a function that could write", "void", "begin " + strings.Replace(rows, "unnest(ids)", "unnest(settled(ids))", 1) + "end", false},
		{"a function of another schema", "void", "begin " + strings.Replace(rows, "unnest(ids)", "other.unnest(ids)", 1) + "end", false},
		{"a stronger lock", "void", "begin " + strings.Replace(rows, "for key share", "for update", 1) + "end", false},
		{"a loop that locks another session", "void", declared + strings.Replace(sessions, "named.id = session_id", "named.id = other_id", 1) + "end", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			migration := "create function planted(ids text[]) returns " + row.returns + " language plpgsql security definer as $$ " + row.body + " $$;"
			if got := slices.Contains(LockFunctionsIn([]string{migration}), "planted"); got != row.want {
				t.Errorf("the function is a lock function: %t, want %t:\n%s", got, row.want, migration)
			}
		})
	}
}
