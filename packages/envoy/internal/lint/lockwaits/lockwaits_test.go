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
	"internal/dispatch/store/copied_rows.go":   {"lockCopiedRows", "lockCopiedSources", "sendCopiedRows"},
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
		"staleEntry":    {{"for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/api/gone.go": {
		"goneFunction": {{"for update", rowLockReadsItsAnswer}}},
	"internal/dispatch/api/helpers.go": {
		"lockTwice": {{"select pg_advisory_xact_lock(12)", rowLockReadsItsAnswer}}},
	"internal/dispatch/legion/store.go": {
		"writeSetting": {{"select state_url from legion_settings where project = $1 for update", rowLockReadsItsAnswer}}},
	"internal/pgmigrate/lock.go": {
		"takeFirstLocks": {{"lock table , in share update exclusive mode", migrationLockWait}}},
	"internal/dispatch/store/session_trigger.go": {
		"stampSessionSteps": {
			{"perform 1 from public.agent_sessions named where named.id = %s for key share", triggerFunctionText},
			{"perform pg_advisory_xact_lock_shared(%d, hashtext(%s))", absentSessionLock}},
		"firstUseTrigger": {{"function public.first_use(", firstUseTriggerLock}},
		"sharedOnAnotherID": {
			{"for key share", triggerFunctionText}, {"pg_advisory_xact_lock_shared", absentSessionLock}},
		"sharedInAnotherClass": {
			{"for key share", triggerFunctionText}, {"pg_advisory_xact_lock_shared", absentSessionLock}},
		"sharedWithOneInteger": {
			{"for key share", triggerFunctionText}, {"pg_advisory_xact_lock_shared", absentSessionLock}},
		"exclusiveInAStamp": {
			{"for key share", triggerFunctionText}, {"pg_advisory_xact_lock", absentSessionLock}},
		"sharedWithNoLook": {{"pg_advisory_xact_lock_shared", absentSessionLock}},
		"sharedAfterAnotherTablesLook": {
			{"for key share", triggerFunctionText}, {"pg_advisory_xact_lock_shared", absentSessionLock}},
		"sharedForEverySession": {
			{"for key share", triggerFunctionText}, {"pg_advisory_xact_lock_shared", absentSessionLock}},
		"sharedTwice": {
			{"for key share", triggerFunctionText}, {"hashtext(new.session_id)", absentSessionLock}},
		"sharedThenSent": {
			{"for key share", triggerFunctionText}, {"pg_advisory_xact_lock_shared", absentSessionLock}},
		"firstUseInAnotherClass":  {{"function public.other_class(", firstUseTriggerLock}},
		"firstUseForEverySession": {{"function public.unguarded(", firstUseTriggerLock}},
		"sharedFirstUse":          {{"function public.shared_first(", firstUseTriggerLock}},
		"firstUseAfterTheInsert":  {{"function public.after_first(", firstUseTriggerLock}},
		"firstUseOnUpdates":       {{"function public.on_updates(", firstUseTriggerLock}},
		"firstUseOfAnotherTable":  {{"function public.of_messages(", firstUseTriggerLock}},
		"firstUseWithASecondLock": {{"function public.second_lock(", firstUseTriggerLock}},
		"firstUseThenSent":        {{"function public.sent_first(", firstUseTriggerLock}}},
	"internal/dispatch/store/trigger_text.go": {
		"revisionsFunctionSQL": {{"function public.artifacts_revisions(", triggerFunctionText}},
		"pairFunctionsSQL": {
			{"function public.recompute_pair(", triggerFunctionText},
			{"function public.pair_inserted(", triggerFunctionText}},
		"bumpSQL": {{"perform 1 from public.artifacts source where source.id = $1 for key share", triggerFunctionText}},
		"noteSourceGuard": {
			{"perform 1 from public.outbox_notes p where p.role = new.undelivered_role for key share", triggerFunctionText},
			{"if tg_op = 'insert' or copy_replacing then perform 1 from public.events p", triggerFunctionText}},
		"noteSourceAlways": {
			{"if tg_op = 'insert' or copy_replacing then perform 1 from public.events p", triggerFunctionText}},
		"stampSQL": {
			{"perform 1 from public.comments parent", triggerFunctionText},
			{"perform 1 from public.asks parent", triggerFunctionText}},
		"propagateSQL": {
			{"function public.%s_propagate(", generatedSelfRowUpgrade},
			{"function public. _propagate(", generatedSelfRowUpgrade}},
		"TriggerSQL": {
			{"function public.artifacts_revisions(", triggerFunctionText},
			{"function public.recompute_pair(", triggerFunctionText},
			{"function public.pair_inserted(", triggerFunctionText}},
		"rendererStages":               {{"function public.artifacts_revisions(", triggerFunctionText}},
		"unnamedFunctionsSQL":          {{"function public.named(", triggerFunctionText}},
		"renamedFunctionSQL":           {{"create function public.old_name(", triggerFunctionText}},
		"sentTriggerFunction":          {{"function public.sent(", triggerFunctionText}},
		"builtThenSent":                {{"function public.built(", triggerFunctionText}},
		"keptInAField":                 {{"function public.kept(", triggerFunctionText}},
		"ordinaryKeyShare":             {{"select 1 from public.issues", triggerFunctionText}},
		"quotedPerform":                {{"for key share", triggerFunctionText}},
		"quotedBodyPerform":            {{"function public.quoted_body(", triggerFunctionText}},
		"functionBesideAStatement":     {{"for key share", triggerFunctionText}},
		"anonymousBlockLock":           {{"for key share", triggerFunctionText}},
		"strongerTriggerLock":          {{"function public.stronger(", triggerFunctionText}},
		"twoTriggerLocks":              {{"function public.twice(", triggerFunctionText}},
		"beforeTrigger":                {{"function public.before_row(", generatedSelfRowUpgrade}},
		"anotherFunctionsTrigger":      {{"function public.untriggered(", generatedSelfRowUpgrade}},
		"selfRowKeyShare":              {{"function public.shared_row(", generatedSelfRowUpgrade}},
		"rowByItsID":                   {{"function public.by_id(", generatedSelfRowUpgrade}},
		"standaloneUpgrade":            {{"for update", generatedSelfRowUpgrade}},
		"secondWaitingLock":            {{"function public.second(", generatedSelfRowUpgrade}},
		"sentUpgrade":                  {{"function public.sent_row(", generatedSelfRowUpgrade}},
		"sentThroughAReceiver":         {{"function public.received(", triggerFunctionText}},
		"writtenToABuilder":            {{"function public.written(", triggerFunctionText}},
		"sentThroughALocalFunction":    {{"function public.staged(", triggerFunctionText}},
		"sentThroughAReboundFunction":  {{"function public.rebound(", triggerFunctionText}},
		"sentThroughACallback":         {{"function public.called_back(", triggerFunctionText}},
		"sentThroughAnUnknownCallback": {{"function public.handed_on(", triggerFunctionText}},
		"sentAsACallbacksAnswer":       {{"function public.answered(", triggerFunctionText}}},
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
// test support, a package outside the scope roots, a pass that holds none of its package's test
// files (api's plain pass) and a helper-site package with no test file are not.
//
// In trigger_text.go, a trigger function's lock is reported where no entry names its own function,
// where Go can send its text (at once, built in another function, through a builder, a receiver, a
// local function or a field, and from another package), and where it is not the lock its reason
// says. A trigger function's text that only builds a migration's text is not.
func TestALockOutsideTheLockWaitHelpersIsReported(t *testing.T) {
	t.Parallel()
	const module = report.ModulePath + "/internal/"
	got := linttest.Reported(t, analysistest.TestData(), newAnalyzer(testHelperSites, testExemptions, testLockFunctions), linttest.Unmatched,
		module+"dispatch/api", module+"dispatch/dashboard", module+"dispatch/legion", module+"dispatch/store", module+"dispatch/store/storetest",
		module+"other", module+"pgmigrate")
	linttest.Expect(t, got)
}

// takesALockThatWaits reads each spelling Postgres takes of a table lock that waits, with or
// without its table word and its only, its names a gap, a fmt verb or a semicolon after them, alone
// or after another statement, and texts that take no such lock: the words `lock table` alone,
// English that starts with lock, a lock with nowait, which waits for nothing, and the two spellings
// of a table lock beyond its reach. A rendered row is the text the rule reads in the Go source
// beside it.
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
		{`lock table only %s in access exclusive mode`, true},
		{`set local lock_timeout = '500ms'; lock table only %s in access exclusive mode;`, true},
		{`lock table %s in share mode;`, true},
		{`lock table only public.issues in access exclusive mode;`, true},
		{`lock table only %s in access exclusive mode nowait;`, false},
		{`lock table only %[1]s in access exclusive mode nowait;`, false},
		{`set local lock_timeout = '500ms'; lock table only public.%s in access exclusive mode nowait; alter table public.%s`, false},
		{`lock table only public.issues in access exclusive mode nowait;`, false},
		{`lock table only %s in access exclusive mode nowait; lock table only public.issues in share mode;`, true},
		{`lock table only public.issues in share mode; lock table only %s in access exclusive mode nowait;`, true},
		{`lock table only %s in access exclusive mode nowait; lock table only public.issues in share mode nowait;`, false},
		{`lock group %s: %w`, false},
		{`lock %s %s`, false},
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

func TestQuotedLocksDoNotQualifyForATriggerKeyShareExemption(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, text string
	}{
		{"quotedPerform", "select 'perform 1 from public.artifacts source where source.id = $1 for key share;'"},
		{"quotedBodyPerform", "create function fixture() returns trigger language plpgsql as $$ begin raise notice 'perform 1 from public.artifacts source where source.id = new.id for key share;'; return new; end $$;"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			for _, lock := range TriggerLocks(row.text) {
				if fault := lock.KeyShareFault(); fault == "" {
					t.Errorf("quoted lock text qualifies for a trigger-key-share exemption: %s", lock.Statement)
				}
			}
		})
	}
}
