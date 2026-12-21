package lockwaits

import (
	"slices"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// testHelperSites are the helper sites of the tree at testdata.
var testHelperSites = map[string][]string{
	"internal/dispatch/api/helpers.go": {
		"builders.lock", "goneHelper", "liftByHand", "lockByVariable", "lockDelivered", "lockLocal", "lockStatements", "lockThings",
		"lockThingsSQL", "lockTwice", "ownersLockWell", "queueByHand", "queueTooEarly", "unlockedHelper"},
	"internal/dispatch/dashboard/dashboard.go": {"lockAssets"},
	"internal/dispatch/store/ownerlock.go":     {"OwnerLockStatement", "OwnersLock", "QueueLockOwner", "ownerLockExclusive", "ownersLock"},
}

// testExemptions are the exemptions of the tree at testdata.
var testExemptions = map[string]map[string][]exemption{
	"internal/dispatch/api/exempt.go": {
		"readAnswer":           {{"select body from messages where id = $1 for update", rowLockReadsItsAnswer}},
		"readWhetherAnswered":  {{"select 1 from project_controllers", rowLockReadsWhetherARowAnswered}},
		"lockAhead":            {{"with locked as (select id from messages", lockInsideALargerStatement}},
		"writeFromLockedRows":  {{"insert into archived (id) select id from messages", lockInsideALargerStatement}},
		"tieUnderItsStatement": {{"with locked as ( ), written as (insert into ties", lockInsideALargerStatement}},
		"countUnderItsBound":   {{"set local statement_timeout = ?;", lockUnderItsOwnStatementTimeout}},
		"embeddedWithNoBound":  {{"select 2;", lockUnderItsOwnStatementTimeout}},
		"tryInItsSelect":       {{"select id from messages where", embeddedTryWaitsForNothing}},
		"tryBesideARowLock":    {{"select m.id from (select id from messages for update) m where", embeddedTryWaitsForNothing}},
		"tryAndAnotherEmbed":   {{"select id from messages where", embeddedTryWaitsForNothing}},
		"readTwoAnswers":       {{"where id = $1 for update", rowLockReadsItsAnswer}},
		"readWithTwoEntries": {
			{"select body from messages", rowLockReadsItsAnswer},
			{"where id = $1 for update", rowLockReadsItsAnswer}},
		"constantRead":  {{"select 1 from messages", rowLockReadsItsAnswer}},
		"wrongConstant": {{"select body from messages", rowLockReadsWhetherARowAnswered}},
		"notWith":       {{"select body from messages for update", lockInsideALargerStatement}},
		"notMigration":  {{"lock table issues", migrationLockWait}},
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

// testLockFunctions are the lock functions of the tree at testdata's migrations.
var testLockFunctions = []string{"planted_lock", "priority_members_lock"}

// Each lock that waits outside the lock-wait helpers and on neither list is reported: an advisory
// lock, a row lock, a table lock in each spelling Postgres takes (with and without its table word,
// its names filled at run time, a semicolon after them, after another statement), a call of a lock
// function, the owner lock function, a row lock clause held in a folded local, a lock's constant,
// a registry take embedded in a statement of the caller's (a try among them), and a lock planted in
// an exempt function that no entry names, a table lock, an advisory lock from a list and a registry
// take embedded beside a listed try. A helper site that runs its lock through a call that is no
// helper (tx.Exec, a Queue before the lift) or holds it in a local the rule does not fold is
// reported, and so is each call of a builder (a function, a function that builds several, a
// field's function literal, and another package's function, through its fact) whose answer reaches
// no helper, and each call that passes a lock value (this package's, and another package's, through
// its fact) to no helper. An exemption whose reason its statement does not bear out (an embedded
// take as a lock behind its own statement_timeout whose statement sets none, and an embedded try
// whose statement locks rows beside it, among them), two entries that name one lock, an entry that
// names two, a site on both lists, and an entry of either list that names no lock (its function's,
// its function gone, its file gone) are reported, and so is a package with a helper site whose test
// files declare no test whose name ends in PastTheRolesDefault, or that has no test file. The
// helpers themselves, a Queue after a lift of the default, a registry take sent through its take
// path, a builder whose answer reaches a helper (as an argument, or through a range each element of
// which reaches one), a value that is not text, the exemptions whose reasons hold (an insert from
// rows it locks, an embedded take inside the statement that writes from it, one behind its own
// statement_timeout, and an embedded try in the where of its select among them), locks that wait
// for nothing (a try, skip locked, nowait), the two spellings of a table lock beyond the rule's
// reach, a test file, test support, the registry's own statements and a package outside the scope
// roots are not.
//
// api's plain pass, which holds none of its test files, cannot see its lock-wait test, and reports
// the package as one with none; go vet runs no such pass, since it runs a package's analyzers once,
// over its own test files too.
func TestALockOutsideTheLockWaitHelpersIsReported(t *testing.T) {
	t.Parallel()
	const module = report.ModulePath + "/internal/"
	got := linttest.Reported(t, analysistest.TestData(), newAnalyzer(testHelperSites, testExemptions, testLockFunctions), linttest.Unmatched,
		module+"dispatch/api", module+"dispatch/dashboard", module+"dispatch/legion", module+"dispatch/store", module+"dispatch/store/advisorystore",
		module+"dispatch/store/storetest", module+"other", module+"pgmigrate")
	linttest.Expect(t, got,
		"internal/dispatch/api: internal/dispatch/api/exempt.go:1: lockwaits: internal/dispatch/api holds a site of lockwaits.HelperSites (internal/dispatch/api/helpers.go builders.lock), "+
			"and no test file of package api itself declares a test whose name ends in PastTheRolesDefault")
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
		// internal/pgmigrate's first lock, whose list of tables the source builds at runtime.
		{`lock table , in share update exclusive mode`, true},
		{`select 1; lock table issues in share mode`, true},
		{`perform 1; lock issues in share mode`, true},
		// fmt.Sprintf("lock %s in exclusive mode", table), the table's name filled at run time.
		{`lock in exclusive mode`, true},
		// fmt.Sprintf("LOCK ONLY %s IN SHARE ROW EXCLUSIVE MODE", table).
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
		// The two spellings of a table lock beyond the rule's reach: `lock issues`, and
		// "lock table " + name, which renders as `lock table`.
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

// Each file HelperSites or Exemptions names is a file of the module, packages/envoy, so an entry
// whose file was moved or deleted fails here rather than in the pass of a package that is gone.
func TestEveryEntryNamesAFileOfTheModule(t *testing.T) {
	t.Parallel()
	for path := range HelperSites {
		linttest.RequireFiles(t, "lockwaits.HelperSites", path)
	}
	for path := range Exemptions {
		linttest.RequireFiles(t, "lockwaits.Exemptions", path)
	}
}
