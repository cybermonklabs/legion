//go:build testhooks

package store

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func (l lockTrace) mayWaitFor(standing map[string]standingRelation) string {
	if len(l.first) != 1 {
		return ""
	}
	name := slices.Collect(maps.Keys(l.first))[0]
	if standing[name].partitioned || len(l.locks) > 1 && (l.gone[name] || !busyTable(standing[name].root)) {
		return ""
	}
	for other := range l.locks {
		if other != name && !l.gone[other] {
			return ""
		}
	}
	return name
}

func (l lockTrace) dropsWhatPointsTo(name string, standing map[string]standingRelation) bool {
	for dropped := range l.dropped {
		if slices.Contains(standing[dropped].pointsTo, name) {
			return true
		}
	}
	return false
}

// alone names what is wrong with the locks of a migration that ran alone.
func (l lockTrace) alone(standing map[string]standingRelation) []string {
	roots := map[string]bool{}
	for name := range l.locks {
		roots[standing[name].root] = true
	}
	var failures []string
	for _, name := range slices.Sorted(maps.Keys(l.locks)) {
		if len(roots) > 1 && l.waitsFor == "" && !l.gone[name] && l.locks[name] == "AccessExclusiveLock" && busyTable(standing[name].root) {
			failures = append(failures, fmt.Sprintf("stops the reads of the busy table %s beside other relations", name))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(l.locks)) {
		if l.waitsFor != "" && name != l.waitsFor && !slices.Contains(standing[name].pointsTo, l.waitsFor) {
			failures = append(failures, fmt.Sprintf("drops %s beside the busy table %s, to which it does not point", name, l.waitsFor))
		}
	}
	for _, name := range l.idle {
		if !l.dropsWhatPointsTo(name, standing) {
			failures = append(failures, fmt.Sprintf("stops the reads of %s and leaves it as it was", name))
		}
	}
	for _, name := range l.givenBack {
		failures = append(failures, fmt.Sprintf("gives back its lock of %s before it ends", name))
	}
	if l.worked && len(l.locks) > 0 && (l.waitsFor == "" || len(l.locks) > 1) {
		failures = append(failures, fmt.Sprintf("runs a command before it asks for the %d relations that it locks, and again on each try", len(l.locks)))
	}
	if l.workedBetweenLocks && l.waitsFor != "" && len(l.locks) > 1 {
		failures = append(failures, fmt.Sprintf("runs a command between its lock of %s and those of the tables that it drops, and again on each try", l.waitsFor))
	}
	if len(l.late) > 0 && l.waitsFor == "" {
		failures = append(failures, fmt.Sprintf("does not lock %s with its first lock, and loses what it did before on each refusal", strings.Join(l.late, ", ")))
	}
	longest := longestLockWait
	if len(l.locks) > 1 {
		longest = longestBusyWait
	}
	if l.waitsFor != "" && (l.wait <= 0 || l.wait > longest) {
		failures = append(failures, fmt.Sprintf("asks for %s under a lock_timeout of %s, want one above 0 and at most %s", l.waitsFor, l.wait, longest))
	}
	return failures
}

// failures runs sql alone, then while another connection holds each relation that it locks as a save does, and as a read
// does where it stops the reads. Where it takes a second mode there, a holder that the first one passes shows a wait for
// the second. It names what breaks the lock form.
func (p lockProbe) failures(t *testing.T, sql string, standing map[string]standingRelation) []string {
	t.Helper()
	trace := p.trace(t, sql, standing)
	trace.waitsFor = trace.mayWaitFor(standing)
	failures := trace.alone(standing)
	for _, name := range slices.Sorted(maps.Keys(trace.locks)) {
		holders := []string{"row exclusive"}
		if trace.locks[name] == "AccessExclusiveLock" {
			holders = append(holders, "access share")
		}
		if slices.Contains(trace.strengthened, name) {
			holders = append(holders, "share", "row share")
		}
		for _, mode := range holders {
			failures = append(failures, p.behind(t, sql, name, mode, trace, standing)...)
		}
	}
	return failures
}

// TestALockFormWaitsForOneRelationOrTakesSeveralAtOnce runs files of each kind through the probe that judges the
// migrations.
func TestALockFormWaitsForOneRelationOrTakesSeveralAtOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openEmptyTestStore(t)
	if _, err := db.Pool.Exec(ctx, `
		create table comments (a text); create table quiet (a text); create table quiet_too (a text); create table quiet_third (a text); create view seen as select a from quiet;
		create table projects (key text primary key); create table marks (project_key text references projects); create table triggers (project_key text references projects); create table merge_bot_one (a text); create table merge_bot_two (a text);
		create table older (key text primary key); create table old (older_key text references older);
		create function noted() returns trigger language plpgsql as 'begin return null; end'; create trigger note after insert on quiet for each row when (new.a <> '') execute function noted();
		create table meaning_vectors (a text) partition by list (a); create table meaning_vectors_default partition of meaning_vectors default;`); err != nil {
		t.Fatal(err)
	}
	runner, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer runner.Close(ctx)
	probe := lockProbe{ctx: ctx, db: db, runner: runner}
	probe.locks = probe.granted
	standing := readStandingRelations(t, ctx, db)
	for _, test := range []struct{ name, sql, want string }{
		{"no lock", `create table fresh (a text); alter table fresh add column b text`, ""},
		{"one, 3 s", `set local lock_timeout = '3s'; alter table comments add column b text`, ""},
		{"one, for a column that stands", `set local lock_timeout = '3s'; alter table comments add column if not exists a text`, "stops the reads of comments and leaves it as it was"},
		{"one, for a column that stands, and a new table that points to it", `set local lock_timeout = '3s'; alter table projects add column if not exists key text; create table fresh (project_key text references projects)`, "stops the reads of projects and leaves it as it was"},
		{"a view, 3 s", `set local lock_timeout = '3s'; alter view seen set (security_invoker = on)`, ""},
		{"a view's new predicate, 3 s", `set local lock_timeout = '3s'; create or replace view seen as select a from quiet where a <> ''`, ""},
		{"a view replaced as it was", `set local lock_timeout = '3s'; create or replace view seen as select a from quiet`, "stops the reads of seen and leaves it as it was"},
		{"a trigger's new condition, 3 s", `set local lock_timeout = '3s'; drop trigger note on quiet; create trigger note after insert on quiet for each row when (new.a <> 'b') execute function noted()`, ""},
		{"a trigger made again as it was", `set local lock_timeout = '3s'; drop trigger note on quiet; create trigger note after insert on quiet for each row when (new.a <> '') execute function noted()`, "stops the reads of quiet and leaves it as it was"},
		{"one, the runner's 5 s", `alter table comments add column b text`, "asks for comments under a lock_timeout of 5s"},
		{"one, bounded too late", `alter table comments add column b text; set local lock_timeout = '3s'; alter table comments add column c text`, "asks for comments under a lock_timeout of 5s"},
		{"one, bounded after its lock", `create policy p on comments using (true); set local lock_timeout = '3s'`, "asks for comments under a lock_timeout of 5s"},
		{"one, locked by hand", `set local lock_timeout = '3s'; lock table comments in access exclusive mode; alter table comments add column b text`, ""},
		{"one, first weak and then strong", `set local lock_timeout = '3s'; lock table comments in share row exclusive mode; alter table comments add column b text`, "waits for comments while it holds comments"},
		{"one, not waited for", `lock table comments in access exclusive mode nowait; alter table comments add column b text`, "is refused at once while another connection holds comments in row exclusive mode"},
		{"one, given back", `savepoint attempt; lock table comments in access exclusive mode; rollback to savepoint attempt`, "gives back its lock of comments before it ends"},
		{"one, its stronger lock given back", `set local lock_timeout = '3s'; lock table comments in share row exclusive mode; savepoint attempt; lock table comments in access exclusive mode; rollback to savepoint attempt`, "gives back its lock of comments before it ends"},
		{"several, each waited for", `set local lock_timeout = '3s'; alter table quiet add column b text; alter table quiet_too add column b text`, "waits for quiet_too while it holds quiet"},
		{"several at once", `lock table quiet, quiet_too in access exclusive mode nowait; alter table quiet add column b text; alter table quiet_too add column b text`, ""},
		{"several at once, one for a column that stands", `lock table quiet, quiet_too in access exclusive mode nowait; alter table quiet add column b text; alter table quiet_too add column if not exists a text`, "stops the reads of quiet_too and leaves it as it was"},
		{"several at once, behind a command", `create table fresh (a text); lock table quiet, quiet_too in access exclusive mode nowait; alter table quiet add column b text`, "runs a command before it asks for the 2 relations"},
		{"several at once, behind a row", `insert into quiet values ('work'); lock table quiet, quiet_too in access exclusive mode nowait; alter table quiet add column b text`, "runs a command before it asks for the 2 relations"},
		{"several, one behind the others", `lock table quiet in access exclusive mode nowait; alter table quiet add column b text; alter table quiet_too add column b text`, "waits for quiet_too while it holds quiet"},
		{"several, each refused at once in a statement of its own", `lock table quiet in access exclusive mode nowait; alter table quiet add column b text; lock table quiet_too in access exclusive mode nowait; alter table quiet_too add column b text`, "does not lock quiet_too with its first lock"},
		{"the first and the third at once, the second waited for", `set local lock_timeout = '3s'; lock table quiet, quiet_too in access exclusive mode nowait; alter table quiet_third add column b text; alter table quiet add column b text`, "waits for quiet_third while it holds quiet, quiet_too"},
		{"several at once, a stronger lock later", `lock table quiet, quiet_too in share row exclusive mode nowait; create table fresh (a text); alter table quiet add column b text`, "waits for quiet while it holds quiet, quiet_too"},
		{"several at once in a weak mode, a stronger one later", `set local lock_timeout = '3s'; lock table quiet, quiet_too in share mode nowait; lock table quiet in exclusive mode`, "waits for quiet while it holds quiet, quiet_too"},
		{"a busy table's reads beside others", `lock table comments, quiet in access exclusive mode nowait; alter table quiet add column b text`, "stops the reads of the busy table comments"},
		{"a busy table's saves beside others", `lock table comments, quiet in share row exclusive mode nowait`, ""},
		{"a busy table that another takes the name of, beside others", `lock table comments, quiet in access exclusive mode nowait; drop table comments; create view comments as select a from quiet; alter table quiet add column b text`, "stops the reads of the busy table comments beside other relations"},
		{"several at once, each of which it drops", `lock table merge_bot_one, merge_bot_two in access exclusive mode nowait; drop table merge_bot_one, merge_bot_two`, ""},
		{"several at once, a table that it drops and the one to which that points", `lock table older, old in access exclusive mode nowait; drop table old`, ""},
		{"several at once, a table that a view takes the name of and the one to which that points", `lock table older, old in access exclusive mode nowait; drop table old; create view old as select key as older_key from older`, ""},
		{"a busy table, 500 ms, beside a table that it drops", `set local lock_timeout = '500ms'; lock table projects in access exclusive mode; lock table marks in access exclusive mode nowait; drop table marks`, ""},
		{"a busy table, 500 ms, beside several that it drops, each locked by its own statement", `set local lock_timeout = '500ms'; lock table projects in access exclusive mode; lock table marks in access exclusive mode nowait; lock table triggers in access exclusive mode nowait; drop table marks, triggers`, ""},
		{"a busy table, 500 ms, beside a table that it drops, a name that information_schema has too", `set local lock_timeout = '500ms'; lock table projects in access exclusive mode; lock table triggers in access exclusive mode nowait; drop table triggers`, ""},
		{"a busy table, 1 s, beside a table that it drops", `set local lock_timeout = '1s'; lock table projects in access exclusive mode; lock table marks in access exclusive mode nowait; drop table marks`, "asks for projects under a lock_timeout of 1s, want one above 0 and at most 500ms"},
		{"a busy table at once beside a table that it drops", `lock table projects, marks in access exclusive mode nowait; drop table marks`, "stops the reads of the busy table projects beside other relations"},
		{"a busy table, not waited for, beside a table that it drops", `set local lock_timeout = '500ms'; lock table projects in access exclusive mode nowait; lock table marks in access exclusive mode nowait; drop table marks`, "is refused at once while another connection holds projects in access share mode"},
		{"a busy table beside a table that it drops and waits for", `set local lock_timeout = '500ms'; lock table projects in access exclusive mode; drop table marks`, "waits for marks while it holds projects"},
		{"a busy table beside a table that it drops, with no lock by hand", `set local lock_timeout = '500ms'; drop table marks`, "waits for projects while it holds marks"},
		{"a busy table beside a table that it drops, first weak and then strong", `set local lock_timeout = '500ms'; lock table projects in share row exclusive mode; lock table marks in access exclusive mode nowait; drop table marks`, "waits for projects while it holds marks, projects"},
		{"a busy table beside a table that it drops, behind a command", `create table fresh (a text); set local lock_timeout = '500ms'; lock table projects in access exclusive mode; lock table marks in access exclusive mode nowait; drop table marks`, "runs a command before it asks for the 2 relations"},
		{"a busy table beside a table that it drops, a command between the locks", `set local lock_timeout = '500ms'; lock table projects in access exclusive mode; create table fresh (a text); lock table marks in access exclusive mode nowait; drop table marks`, "runs a command between its lock of projects and those of the tables that it drops"},
		{"a busy table beside a table that it drops and one that stays", `set local lock_timeout = '500ms'; lock table projects in access exclusive mode; lock table marks, quiet in access exclusive mode nowait; drop table marks; alter table quiet add column b text`, "stops the reads of the busy table projects beside other relations"},
		{"a busy table beside a table that it renames", `set local lock_timeout = '500ms'; lock table projects in access exclusive mode; lock table marks in access exclusive mode nowait; alter table marks rename to marks_before`, "stops the reads of the busy table projects beside other relations"},
		{"a busy table that goes too, beside the tables that it drops", `set local lock_timeout = '500ms'; lock table projects in access exclusive mode; lock table marks, triggers in access exclusive mode nowait; drop table marks, triggers, projects`, "does not lock marks, triggers with its first lock"},
		{"a busy table beside two tables that it drops, one of which does not point there", `set local lock_timeout = '500ms'; lock table projects in access exclusive mode; lock table marks, quiet_too in access exclusive mode nowait; drop table marks; drop table quiet_too`, "drops quiet_too beside the busy table projects, to which it does not point"},
		{"a table that is not busy, waited for, beside a table that it drops", `set local lock_timeout = '500ms'; lock table quiet in access exclusive mode; lock table quiet_too in access exclusive mode nowait; alter table quiet add column b text; drop table quiet_too`, "does not lock quiet_too with its first lock"},
		{"a partitioned table at once", `lock table meaning_vectors in access exclusive mode nowait; alter table meaning_vectors add column b text`, ""},
		{"a partitioned table, waited for", `set local lock_timeout = '3s'; alter table meaning_vectors add column b text`, "waits for meaning_vectors_default while it holds meaning_vectors"},
		{"a partitioned table without its partitions, waited for", `set local lock_timeout = '3s'; lock table only meaning_vectors in share row exclusive mode`, "is not refused at once"},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := strings.Join(probe.failures(t, test.sql, standing), "\n")
			if test.want == "" && got != "" || !strings.Contains(got, test.want) {
				t.Fatalf("the probe says %q, want %q", got, test.want)
			}
		})
	}
	t.Run("one, not waited for, in a migration marked nowait", func(t *testing.T) {
		const sql = `set local lock_timeout = '3s'; lock table comments in access exclusive mode nowait; alter table comments add column b text`
		for marked, want := range map[bool]int{true: 0, false: 2} {
			probe.atOnce = marked
			if got := probe.failures(t, sql, standing); len(got) != want {
				t.Errorf("marked %t: the probe says %q, want %d failures", marked, got, want)
			}
		}
	})
}
