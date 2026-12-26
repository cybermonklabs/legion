package lockwaits

import (
	"slices"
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
	"internal/dispatch/typedstore/typed.go":    {"Lock", "composed", "noLongerLocks"},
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
		"staleEntry":    {{"for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/api/gone.go": {
		"goneFunction": {{"for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/api/helpers.go": {
		"lockTwice": {{"select pg_advisory_xact_lock(12)", rowLockReadsItsAnswer}}},
	"internal/dispatch/legion/store.go": {
		"writeSetting": {{"select state_url from legion_settings where project = $1 for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/typedstore/typed.go": {
		"rowRead":   {{"select id from issues for update", rowLockReadsItsAnswer}},
		"badReason": {{"select pg_advisory_xact_lock(72)", rowLockReadsItsAnswer}}},
	"internal/pgmigrate/lock.go": {
		"takeFirstLocks": {{"lock table , in share update exclusive mode", migrationLockWait}}},
}

var testLockFunctions = []string{"planted_lock", "priority_members_lock"}

func TestALockOutsideTheLockWaitHelpersIsReported(t *testing.T) {
	t.Parallel()
	const module = report.ModulePath + "/internal/"
	got := linttest.Reported(t, analysistest.TestData(), newAnalyzer(testHelperSites, testExemptions, testLockFunctions), linttest.Unmatched,
		module+"dispatch/api", module+"dispatch/dashboard", module+"dispatch/legion", module+"dispatch/store", module+"dispatch/store/storetest",
		module+"dispatch/typedstore", module+"dispatch/typedcaller", module+"other", module+"pgmigrate")
	linttest.Expect(t, got)
}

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
