package store

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// The functions whose mode of priority_members_lock the catalog test reads by their names rather
// than by what they call: priority_members_lock takes the lock exclusive; priority_members_lock_shared
// takes it shared, and exclusive only in a transaction a twin marked; priority_members_trigger_lock
// takes it in the mode its second argument names.
const (
	priorityMembersLockFunction        = "priority_members_lock"
	priorityMembersLockSharedFunction  = "priority_members_lock_shared"
	priorityMembersTriggerLockFunction = "priority_members_trigger_lock"
	priorityMembersMarkFunction        = "priority_members_mark_exclusive"
)

// exclusiveTriggerLockCall is a call of priority_members_trigger_lock that asks for the lock
// exclusive: its second argument true.
var exclusiveTriggerLockCall = regexp.MustCompile(`(?is)\b` + priorityMembersTriggerLockFunction + `\s*\([^;]*?,\s*true\s*\)`)

// triggerWhen is the deparsed WHEN condition of a trigger's definition (pg_get_triggerdef).
var triggerWhen = regexp.MustCompile(`(?s) WHEN (\(.*\)) EXECUTE (?:FUNCTION|PROCEDURE) `)

// exclusiveLockFunctions names every function of source, a function's name to its text, that takes
// priority_members_lock exclusive, itself or through a function it calls: priority_members_lock,
// each function that calls priority_members_trigger_lock with true, and each function that calls one
// of those, to every depth. priority_members_lock_shared and priority_members_trigger_lock call
// priority_members_lock only in the mode their caller decides, so a call of them takes it exclusive
// only as the rule above reads it.
func exclusiveLockFunctions(source map[string]string) map[string]bool {
	exclusive := map[string]bool{priorityMembersLockFunction: true}
	byMode := map[string]bool{priorityMembersLockSharedFunction: true, priorityMembersTriggerLockFunction: true}
	for grew := true; grew; {
		grew = false
		for name, text := range source {
			if exclusive[name] || byMode[name] {
				continue
			}
			takes := exclusiveTriggerLockCall.MatchString(text)
			for callee := range exclusive {
				if !takes && regexp.MustCompile(`(?i)\b`+regexp.QuoteMeta(callee)+`\s*\(`).MatchString(text) {
					takes = true
				}
			}
			if takes {
				exclusive[name] = true
				grew = true
			}
		}
	}
	return exclusive
}

// catalogTrigger is one trigger of the schema as the catalog test reads it.
type catalogTrigger struct {
	name, table, function, columns, when string
	timing                               int16
	deferred                             bool
}

// writes is what a twin must share with the trigger it twins: the table, the timing and events
// (tgtype), the columns of an update (tgattr) and the WHEN condition.
func (c catalogTrigger) writes() string {
	return fmt.Sprintf("%s tgtype=%d columns=[%s] when=%s", c.table, c.timing, c.columns, c.when)
}

// TestEveryTriggerThatTakesThePriorityMembersLockExclusiveHasAFlagTwin reads the functions, by
// their text bodies (prosrc) and their stored ones (pg_get_function_sqlbody), and the triggers of a
// database with every migration applied. A deferred trigger whose function takes
// priority_members_lock exclusive (exclusiveLockFunctions) must have an immediate twin, a trigger
// that runs priority_members_mark_exclusive, on the same table, with the same timing and events, the
// same columns and the same WHEN condition: the twin marks the transaction on the very writes that
// queue the deferred trigger, so the transaction's first trigger at its commit takes the lock
// exclusive and no later one asks to raise a shared hold (cmd/dispatch/README.md, "Database
// migrations", the paragraphs of the lock of priority_members). Each twin must twin such a
// trigger, so no write marks a transaction that queues no exclusive trigger. A trigger added later
// whose function reaches the lock exclusive, through priority_members_recompute or another
// function, fails here until its twin is created. It holds the analysis to what it must find: the
// three deferred triggers of 20261203101732 and 20261203101733, the project trigger of
// 20261218171510 (issues_priority_members_project), whose twin is
// issues_priority_members_project_exclusive, and the four of issue_resolved (20261205103100,
// 20261205103101), whose issue_resolved_recompute takes the lock exclusive, and the three of
// 20261206010101, the rank's of 20261206095643 and events_session_title not.
//
// Negative controls: 20261206010000 without priority_tuples_priority_members_exclusive, and the
// test fails naming priority_tuples_priority_members as a trigger with no twin; 20261218171510
// without issues_priority_members_project_exclusive, and it fails naming
// issues_priority_members_project.
func TestEveryTriggerThatTakesThePriorityMembersLockExclusiveHasAFlagTwin(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openMigratedTestStore(t, latestVersion)

	rows, err := db.Pool.Query(ctx, `
		select p.proname, p.prosrc || coalesce(pg_get_function_sqlbody(p.oid), '')
		from pg_proc p
		join pg_language l on l.oid = p.prolang
		where p.pronamespace = current_schema()::regnamespace and l.lanname in ('plpgsql', 'sql')`)
	if err != nil {
		t.Fatalf("read the schema's functions: %v", err)
	}
	source := map[string]string{}
	for rows.Next() {
		var name, text string
		if err := rows.Scan(&name, &text); err != nil {
			rows.Close()
			t.Fatalf("read a function: %v", err)
		}
		source[name] += text + "\n"
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the schema's functions: %v", err)
	}
	exclusive := exclusiveLockFunctions(source)
	if !exclusive["priority_members_recompute"] {
		t.Fatalf("the analysis finds priority_members_recompute takes no exclusive lock; it reads these as exclusive: %v", exclusive)
	}

	rows, err = db.Pool.Query(ctx, `
		select t.tgname, c.relname, p.proname, t.tgattr::text, pg_get_triggerdef(t.oid), t.tgtype, t.tgdeferrable and t.tginitdeferred
		from pg_trigger t
		join pg_class c on c.oid = t.tgrelid
		join pg_proc p on p.oid = t.tgfoid
		where not t.tgisinternal and c.relnamespace = current_schema()::regnamespace
		order by c.relname, t.tgname`)
	if err != nil {
		t.Fatalf("read the schema's triggers: %v", err)
	}
	var exclusiveTriggers, twins, notExclusive []catalogTrigger
	for rows.Next() {
		var trigger catalogTrigger
		var definition string
		if err := rows.Scan(&trigger.name, &trigger.table, &trigger.function, &trigger.columns, &definition, &trigger.timing, &trigger.deferred); err != nil {
			rows.Close()
			t.Fatalf("read a trigger: %v", err)
		}
		if when := triggerWhen.FindStringSubmatch(definition); when != nil {
			trigger.when = when[1]
		}
		switch {
		case trigger.function == priorityMembersMarkFunction:
			twins = append(twins, trigger)
		case trigger.deferred && exclusive[trigger.function]:
			exclusiveTriggers = append(exclusiveTriggers, trigger)
		case trigger.deferred:
			notExclusive = append(notExclusive, trigger)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the schema's triggers: %v", err)
	}

	names := func(triggers []catalogTrigger) []string {
		var named []string
		for _, trigger := range triggers {
			named = append(named, trigger.name)
		}
		return named
	}
	for _, want := range []string{
		"issues_priority_members_insert", "issues_priority_members_parent", "issues_priority_members_project", "priority_tuples_priority_members",
		"issues_issue_resolved_insert", "issues_issue_resolved_update", "issue_components_issue_resolved", "issue_components_issue_resolved_moved",
	} {
		if !slices.Contains(names(exclusiveTriggers), want) {
			t.Errorf("the analysis does not read %s as a trigger that takes the lock exclusive; it reads these: %v", want, names(exclusiveTriggers))
		}
	}
	for _, want := range []string{"issues_priority_members_fields", "issues_priority_members_pair", "issues_priority_members_delete", "issues_priority_members_rank", "events_session_title"} {
		if !slices.Contains(names(notExclusive), want) {
			t.Errorf("the analysis does not read %s as a deferred trigger that takes the lock shared or not at all; it reads these as exclusive: %v", want, names(exclusiveTriggers))
		}
	}

	for _, trigger := range exclusiveTriggers {
		if !slices.ContainsFunc(twins, func(twin catalogTrigger) bool { return !twin.deferred && twin.writes() == trigger.writes() }) {
			t.Errorf("%s on %s runs %s, which takes priority_members_lock exclusive, and no immediate trigger running %s fires on its writes (%s); the twins are: %s",
				trigger.name, trigger.table, trigger.function, priorityMembersMarkFunction, trigger.writes(), describeTriggers(twins))
		}
	}
	project := slices.IndexFunc(exclusiveTriggers, func(trigger catalogTrigger) bool { return trigger.name == "issues_priority_members_project" })
	if project >= 0 && !slices.ContainsFunc(twins, func(twin catalogTrigger) bool {
		return twin.name == "issues_priority_members_project_exclusive" && twin.writes() == exclusiveTriggers[project].writes()
	}) {
		t.Errorf("issues_priority_members_project has no twin named issues_priority_members_project_exclusive on its writes (%s); the twins are: %s",
			exclusiveTriggers[project].writes(), describeTriggers(twins))
	}
	for _, twin := range twins {
		if twin.deferred {
			t.Errorf("%s on %s runs %s deferred, so it marks the transaction only at its commit, after a trigger before it may have taken the lock shared", twin.name, twin.table, priorityMembersMarkFunction)
		}
		if !slices.ContainsFunc(exclusiveTriggers, func(trigger catalogTrigger) bool { return trigger.writes() == twin.writes() }) {
			t.Errorf("%s on %s marks the transaction to take priority_members_lock exclusive on writes (%s) that queue no trigger that takes it exclusive; those triggers are: %s",
				twin.name, twin.table, twin.writes(), describeTriggers(exclusiveTriggers))
		}
	}
}

// describeTriggers names each trigger with the writes it fires on.
func describeTriggers(triggers []catalogTrigger) string {
	var described []string
	for _, trigger := range triggers {
		described = append(described, trigger.name+" ("+trigger.writes()+")")
	}
	if len(described) == 0 {
		return "none"
	}
	return strings.Join(described, "; ")
}

// TestThePriorityMembersExclusiveFlagLastsItsTransactionAlone holds the setting a twin writes
// (dispatch.priority_members_exclusive) to its transaction, on one connection of a database with
// every migration applied. A transaction that makes an issue under another, which fires
// issues_priority_members_insert_exclusive, reads the setting on and takes the lock exclusive
// through priority_members_lock_shared; after its commit, and after the rollback of a second such
// transaction, the connection reads the setting as nothing set, and a third transaction that
// writes no twin's write takes the lock shared through the same function. So nothing of a marked
// transaction stays on a pooled connection for the next transaction that runs on it.
//
// Negative control: priority_members_mark_exclusive calling set_config with is_local false, which
// sets the setting for the session, and the test fails with `after the commit the connection reads
// dispatch.priority_members_exclusive = "on", want nothing set`.
func TestThePriorityMembersExclusiveFlagLastsItsTransactionAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openMigratedTestStore(t, latestVersion)
	if _, err := db.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('FLAG', 'FLAG', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('FLAG-1', 'FLAG', 1, 'The parent', '{"kind":"user","id":"alice"}', '00000001')`); err != nil {
		t.Fatalf("seed the parent: %v", err)
	}
	conn, err := db.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection: %v", err)
	}
	defer conn.Release()

	setting := func(q interface {
		QueryRow(context.Context, string, ...any) pgx.Row
	}) string {
		t.Helper()
		var value string
		if err := q.QueryRow(ctx, `select coalesce(current_setting('dispatch.priority_members_exclusive', true), '')`).Scan(&value); err != nil {
			t.Fatalf("read dispatch.priority_members_exclusive: %v", err)
		}
		return value
	}
	// lockMode takes the lock through priority_members_lock_shared in tx and answers the mode
	// pg_locks shows the transaction holding it in.
	lockMode := func(tx pgx.Tx) string {
		t.Helper()
		if _, err := tx.Exec(ctx, `select public.priority_members_lock_shared()`); err != nil {
			t.Fatalf("take the lock: %v", err)
		}
		rows, err := tx.Query(ctx, `
			select mode from pg_locks
			where locktype = 'advisory' and pid = pg_backend_pid() and granted
			  and database = (select oid from pg_database where datname = current_database())
			  and classid = hashtext('dispatch-priority-members')::oid and objid = 0 and objsubid = 2
			order by mode`)
		if err != nil {
			t.Fatalf("read the lock's mode: %v", err)
		}
		modes, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the lock's mode: %v", err)
		}
		return strings.Join(modes, ",")
	}
	makeChild := func(tx pgx.Tx, number int) {
		t.Helper()
		if _, err := tx.Exec(ctx, `
			insert into issues (key, project_key, number, title, parent_key, created_by, rank)
			values ($1, 'FLAG', $2, 'A child', 'FLAG-1', '{"kind":"user","id":"alice"}', $3)`,
			fmt.Sprintf("FLAG-%d", number), number, fmt.Sprintf("%08d", number)); err != nil {
			t.Fatalf("make FLAG-%d under FLAG-1: %v", number, err)
		}
	}

	if got := setting(conn); got != "" {
		t.Fatalf("before any transaction the connection reads dispatch.priority_members_exclusive = %q, want nothing set", got)
	}
	marked, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	makeChild(marked, 2)
	if got := setting(marked); got != "on" {
		t.Fatalf("after a child's making the transaction reads dispatch.priority_members_exclusive = %q, want on", got)
	}
	if got := lockMode(marked); got != "ExclusiveLock" {
		t.Fatalf("a marked transaction holds the lock as %q through priority_members_lock_shared, want ExclusiveLock", got)
	}
	if err := marked.Commit(ctx); err != nil {
		t.Fatalf("commit the child's making: %v", err)
	}
	if got := setting(conn); got != "" {
		t.Fatalf("after the commit the connection reads dispatch.priority_members_exclusive = %q, want nothing set", got)
	}

	rolledBack, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	makeChild(rolledBack, 3)
	if err := rolledBack.Rollback(ctx); err != nil {
		t.Fatalf("roll back the second child's making: %v", err)
	}
	if got := setting(conn); got != "" {
		t.Fatalf("after the rollback the connection reads dispatch.priority_members_exclusive = %q, want nothing set", got)
	}

	unmarked, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer unmarked.Rollback(ctx)
	if _, err := unmarked.Exec(ctx, `update issues set status = 'in_progress' where key = 'FLAG-1'`); err != nil {
		t.Fatalf("move FLAG-1's status: %v", err)
	}
	if got := lockMode(unmarked); got != "ShareLock" {
		t.Fatalf("a transaction that wrote no twin's write, on the connection a marked one committed on, holds the lock as %q, want ShareLock", got)
	}
}
