package store

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

const longestLockWait = 3 * time.Second

const longestBusyWait = time.Second

// A standingRelation is a table or view that a migration finds. root is itself, or the partitioned table that it belongs to.
type standingRelation struct {
	root        string
	partitioned bool
}

func readStandingRelations(t *testing.T, ctx context.Context, db *Store) map[string]standingRelation {
	t.Helper()
	rows, err := db.Pool.Query(ctx, `
		select c.relname, coalesce(root.relname, c.relname), c.relkind = 'p'
		from pg_class c left join pg_class root on root.oid = pg_partition_root(c.oid)
		where c.relnamespace = current_schema()::regnamespace and c.relkind in ('r', 'p', 'v') and c.relname <> 'schema_migrations'`)
	if err != nil {
		t.Fatal(err)
	}
	standing := map[string]standingRelation{}
	var name string
	var relation standingRelation
	if _, err := pgx.ForEachRow(rows, []any{&name, &relation.root, &relation.partitioned}, func() error {
		standing[name] = relation
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return standing
}

// readRelationShapes gives each table and view in the current schema as its columns, its options, its policies, its
// triggers and the foreign keys that point to it. Rights are left out: a grant takes no lock on the relation.
func readRelationShapes(t *testing.T, ctx context.Context, q Queryer) map[string]string {
	t.Helper()
	rows, err := q.Query(ctx, `
		select c.relname::text, concat_ws(' ', c.relrowsecurity, c.relforcerowsecurity, c.reloptions,
			(select string_agg(concat_ws(' ', a.attname, a.atttypid, a.attnotnull, a.atthasdef, a.attisdropped), ', ' order by a.attnum) from pg_attribute a where a.attrelid = c.oid),
			(select string_agg(p.polname, ', ' order by p.polname) from pg_policy p where p.polrelid = c.oid),
			(select string_agg(g.tgname, ', ' order by g.tgname) from pg_trigger g where g.tgrelid = c.oid and not g.tgisinternal),
			(select string_agg(k.conname, ', ' order by k.conname) from pg_constraint k where k.confrelid = c.oid and k.contype = 'f'))
		from pg_class c where c.relnamespace = current_schema()::regnamespace and c.relkind in ('r', 'p', 'v')`)
	if err != nil {
		t.Fatal(err)
	}
	shapes := map[string]string{}
	var name, shape string
	if _, err := pgx.ForEachRow(rows, []any{&name, &shape}, func() error {
		shapes[name] = shape
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return shapes
}

func droppedRelations(standing map[string]standingRelation, after map[string]string) map[string]bool {
	dropped := map[string]bool{}
	for name := range standing {
		if _, stands := after[name]; !stands {
			dropped[name] = true
		}
	}
	return dropped
}

// saveStoppingModes are the lock modes that hold up a save, each stronger than the one before. The last stops reads too.
var saveStoppingModes = []string{"ShareLock", "ShareRowExclusiveLock", "ExclusiveLock", "AccessExclusiveLock"}

func strongLocks(locks map[string][]string, standing map[string]standingRelation) map[string]string {
	strong := map[string]string{}
	for relation, modes := range locks {
		if _, stands := standing[relation]; !stands {
			continue
		}
		for _, mode := range saveStoppingModes {
			if slices.Contains(modes, mode) {
				strong[relation] = mode
			}
		}
	}
	return strong
}

// A lockTrace is what a migration that ran alone locked, of the relations that stand before it: those whose saves or reads
// it holds up, each with its strongest mode.
//
// While such a lock waits, every later request for the relation waits behind it. So a migration that locks one relation
// waits for it longestLockWait at most, and asks for its strongest lock there first. A migration that holds one relation
// and waits for the next can close a circle with a save, and Postgres may end the save. So a migration that locks several
// never waits: it is refused at once, which frees what it held, and the runner tries it again. Each try costs what the
// migration does before that, so its first statement that locks one takes them all. It stops the reads of no busy table
// (busy_tables.txt), which is seldom free. A partitioned table is several relations. Postgres takes the lock of an "add
// column if not exists" before it looks for the column, so a migration names no table that it leaves as it was.
//
// The drop of a table that points to a busy one locks both. So a migration may wait for one busy table, longestBusyWait at
// most and while it holds no other, and then drop tables beside it, each of which it takes without a wait. A table that the
// migration drops is not busy, whatever its name.
type lockTrace struct {
	// wait is the lock_timeout under which the first of these locks was asked for.
	wait time.Duration
	// worked is true where a statement other than a setting ran before the one that took the first of these locks.
	worked bool
	// split is true where such a statement ran after the first of these locks and before the last.
	split bool
	// first are the locks of the first statement that took one, and locks those of the whole migration.
	first, locks map[string]string
	// late are the relations that it locks, or locks more strongly, after the first statement that took such a lock.
	late []string
	// strengthened are the relations of which it takes more than one such mode.
	strengthened []string
	// idle are the relations whose reads it stops although it leaves them as they were.
	idle []string
	// dropped are the relations that it drops.
	dropped map[string]bool
}

func (l lockTrace) several(standing map[string]standingRelation) bool {
	several := len(l.locks) > 1
	for name := range l.locks {
		several = several || standing[name].partitioned
	}
	return several
}

// besideDrops is the busy table that a migration locks alone first, where it drops every table that it locks after it, and
// else empty.
func (l lockTrace) besideDrops(standing map[string]standingRelation) string {
	if len(l.first) != 1 || len(l.locks) == 1 {
		return ""
	}
	var busy string
	for name := range l.locks {
		_, first := l.first[name]
		if first == l.dropped[name] || first && !busyTable(standing[name].root) {
			return ""
		}
		if first {
			busy = name
		}
	}
	return busy
}

// alone names what is wrong with the locks of a migration that ran alone.
func (l lockTrace) alone(standing map[string]standingRelation) []string {
	roots := map[string]bool{}
	for name := range l.locks {
		roots[standing[name].root] = true
	}
	several, busy := l.several(standing), l.besideDrops(standing)
	var failures []string
	for _, name := range slices.Sorted(maps.Keys(l.locks)) {
		if len(roots) > 1 && busy == "" && !l.dropped[name] && l.locks[name] == "AccessExclusiveLock" && busyTable(standing[name].root) {
			failures = append(failures, fmt.Sprintf("stops the reads of the busy table %s beside other relations", name))
		}
	}
	for _, name := range l.idle {
		failures = append(failures, fmt.Sprintf("stops the reads of %s and leaves it as it was", name))
	}
	if l.worked && several {
		failures = append(failures, fmt.Sprintf("runs a command before it asks for the %d relations that it locks, and again on each try", len(l.locks)))
	}
	if busy != "" && l.split {
		failures = append(failures, fmt.Sprintf("runs a command between its lock of %s and those of the tables that it drops, and again on each try", busy))
	}
	late := slices.DeleteFunc(slices.Clone(l.late), func(name string) bool { return busy != "" && name != busy })
	if len(late) > 0 && several {
		failures = append(failures, fmt.Sprintf("does not lock %s with its first lock, and loses what it did before on each refusal", strings.Join(late, ", ")))
	}
	longest := longestLockWait
	if busy != "" {
		longest = longestBusyWait
	}
	if len(l.locks) > 0 && (!several || busy != "") && (l.wait <= 0 || l.wait > longest) {
		failures = append(failures, fmt.Sprintf("asks for %s under a lock_timeout of %s, want one above 0 and at most %s", strings.Join(slices.Collect(maps.Keys(l.first)), ", "), l.wait, longest))
	}
	return failures
}

// A lockProbe runs a migration alone and behind holders of its relations, and takes each run back.
type lockProbe struct {
	ctx    context.Context
	db     *Store
	runner *pgx.Conn
	locks  func(pid int32) (map[string][]string, error)
}

// failures runs sql alone, then while another connection holds each relation that it locks as a save does, and as a read
// does where it stops the reads. Where it takes a second mode there, a holder that the first one passes shows a wait for
// the second. It names what breaks the lock form.
func (p lockProbe) failures(t *testing.T, sql string, standing map[string]standingRelation) []string {
	t.Helper()
	trace := p.trace(t, sql, standing)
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

func (p lockProbe) begin(t *testing.T) pgx.Tx {
	t.Helper()
	tx, err := p.runner.Begin(p.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(p.ctx, fmt.Sprintf("set local lock_timeout = %d", pgmigrate.LockTimeout.Milliseconds())); err != nil {
		t.Fatal(err)
	}
	return tx
}

var settingStatement = regexp.MustCompile(`(?i)^set\s`)

func (p lockProbe) trace(t *testing.T, sql string, standing map[string]standingRelation) lockTrace {
	t.Helper()
	tx := p.begin(t)
	defer func() { _ = tx.Rollback(context.WithoutCancel(p.ctx)) }()
	pid := int32(p.runner.PgConn().PID())
	before := readRelationShapes(t, p.ctx, tx)
	var trace lockTrace
	var between bool
	modes := map[string][]string{}
	for _, statement := range pgmigrate.Statements(sql) {
		var wait int64
		if err := tx.QueryRow(p.ctx, `select (extract(epoch from current_setting('lock_timeout')::interval) * 1000)::bigint`).Scan(&wait); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(p.ctx, statement); err != nil {
			t.Fatalf("run %.80s alone: %v", statement, err)
		}
		held, err := p.locks(pid)
		if err != nil {
			t.Fatal(err)
		}
		strong := strongLocks(held, standing)
		switch {
		case !maps.Equal(strong, trace.locks):
			if trace.first == nil {
				trace.first, trace.wait = strong, time.Duration(wait)*time.Millisecond
			}
			trace.split = between
		case settingStatement.MatchString(statement):
		case trace.first == nil:
			trace.worked = true
		default:
			between = true
		}
		trace.locks, modes = strong, held
	}
	after := readRelationShapes(t, p.ctx, tx)
	trace.dropped = droppedRelations(standing, after)
	for _, name := range slices.Sorted(maps.Keys(trace.locks)) {
		if trace.locks[name] == "AccessExclusiveLock" && before[name] == after[name] {
			trace.idle = append(trace.idle, name)
		}
		if trace.first[name] != trace.locks[name] {
			trace.late = append(trace.late, name)
		}
		if len(slices.DeleteFunc(slices.Clone(saveStoppingModes), func(mode string) bool { return !slices.Contains(modes[name], mode) })) > 1 {
			trace.strengthened = append(trace.strengthened, name)
		}
	}
	return trace
}

// behind runs sql while another connection holds name in mode.
func (p lockProbe) behind(t *testing.T, sql, name, mode string, trace lockTrace, standing map[string]standingRelation) []string {
	t.Helper()
	holder, err := p.db.Pool.Begin(p.ctx)
	if err != nil {
		t.Fatal(err)
	}
	release := sync.OnceFunc(func() { _ = holder.Rollback(context.WithoutCancel(p.ctx)) })
	defer release()
	relation := pgx.Identifier{"public", name}.Sanitize()
	if _, err := holder.Exec(p.ctx, "lock table "+relation+" in "+mode+" mode"); err != nil {
		t.Fatalf("hold %s: %v", name, err)
	}
	pid := int32(p.runner.PgConn().PID())
	tx := p.begin(t)
	defer func() { _ = tx.Rollback(context.WithoutCancel(p.ctx)) }()
	done := make(chan error, 1)
	go func() {
		_, err := tx.Exec(p.ctx, sql)
		done <- err
	}()
	var ended error
	waited := testwait.Until(t, "a migration to wait for "+name+" or to end", func() (bool, bool) {
		select {
		case ended = <-done:
			return false, true
		default:
		}
		var waits bool
		if err := p.db.Pool.QueryRow(p.ctx, `select exists (select from pg_locks where pid = $1 and not granted and relation = $2::regclass)`,
			pid, relation).Scan(&waits); err != nil {
			t.Fatal(err)
		}
		return waits, waits
	})
	granted, err := p.granted(pid)
	if err != nil {
		t.Fatal(err)
	}
	held := slices.Sorted(maps.Keys(strongLocks(granted, standing)))
	holding := strings.Join(held[:min(len(held), 5)], ", ")
	if more := len(held) - 5; more > 0 {
		holding += fmt.Sprintf(" and %d more", more)
	}
	if waited {
		release()
		ended = testwait.Receive(t, "a migration to end after "+name+" was free", done)
	}
	refused := ReadSQLState(ended).Is(pgerrcode.LockNotAvailable) && strings.Contains(ended.Error(), "could not obtain lock")
	beside := fmt.Sprintf("while another connection holds %s in %s mode", name, mode)
	switch several := trace.several(standing) && name != trace.besideDrops(standing); {
	case waited && holding != "":
		return []string{fmt.Sprintf("waits for %s while it holds %s", name, holding)}
	case several && !refused:
		return []string{fmt.Sprintf("is not refused at once %s, one of the %d relations that it locks: it waited %t and ended with %v", beside, len(trace.locks), waited, ended)}
	case several && holding != "":
		return []string{fmt.Sprintf("holds %s after it was refused %s", holding, name)}
	case !several && refused:
		return []string{fmt.Sprintf("is refused at once %s, want it to wait for that relation", beside)}
	case !several && ended != nil && !ReadSQLState(ended).Is(pgerrcode.LockNotAvailable):
		return []string{fmt.Sprintf("ended with %v after it waited for %s", ended, name)}
	}
	return nil
}

func (p lockProbe) granted(pid int32) (map[string][]string, error) {
	rows, err := p.db.Pool.Query(p.ctx, `select c.relname, l.mode from pg_locks l join pg_class c on c.oid = l.relation
		where l.pid = $1 and l.granted and l.locktype = 'relation' and c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p', 'v')`, pid)
	if err != nil {
		return nil, err
	}
	locks := map[string][]string{}
	var name, mode string
	_, err = pgx.ForEachRow(rows, []any{&name, &mode}, func() error {
		locks[name] = append(locks[name], mode)
		return nil
	})
	return locks, err
}

// TestALockFormWaitsForOneRelationOrTakesSeveralAtOnce runs files of each kind through the probe that judges the
// migrations.
func TestALockFormWaitsForOneRelationOrTakesSeveralAtOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openEmptyTestStore(t)
	if _, err := db.Pool.Exec(ctx, `
		create table comments (a text); create table quiet (a text); create table quiet_too (a text); create table quiet_third (a text); create view seen as select a from quiet;
		create table projects (key text primary key); create table marks (project_key text references projects); create table marks_too (project_key text references projects); create table merge_bot_one (a text); create table merge_bot_two (a text);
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
		{"a view, 3 s", `set local lock_timeout = '3s'; alter view seen set (security_invoker = on)`, ""},
		{"one, the runner's 5 s", `alter table comments add column b text`, "asks for comments under a lock_timeout of 5s"},
		{"one, bounded too late", `alter table comments add column b text; set local lock_timeout = '3s'; alter table comments add column c text`, "asks for comments under a lock_timeout of 5s"},
		{"one, bounded after its lock", `create policy p on comments using (true); set local lock_timeout = '3s'`, "asks for comments under a lock_timeout of 5s"},
		{"one, locked by hand", `set local lock_timeout = '3s'; lock table comments in access exclusive mode; alter table comments add column b text`, ""},
		{"one, first weak and then strong", `set local lock_timeout = '3s'; lock table comments in share row exclusive mode; alter table comments add column b text`, "waits for comments while it holds comments"},
		{"one, not waited for", `lock table comments in access exclusive mode nowait; alter table comments add column b text`, "is refused at once while another connection holds comments in row exclusive mode"},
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
		{"several at once, each of which it drops", `lock table merge_bot_one, merge_bot_two in access exclusive mode nowait; drop table merge_bot_one, merge_bot_two`, ""},
		{"a busy table, 1 s, beside a table that it drops", `set local lock_timeout = '1s'; lock table projects in access exclusive mode; lock table marks in access exclusive mode nowait; drop table marks`, ""},
		{"a busy table, 1 s, beside several that it drops", `set local lock_timeout = '1s'; lock table projects in access exclusive mode; lock table marks, marks_too in access exclusive mode nowait; drop table marks; drop table marks_too`, ""},
		{"a busy table, 1 s, beside several that it drops, each locked by its own statement", `set local lock_timeout = '1s'; lock table projects in access exclusive mode; lock table marks in access exclusive mode nowait; lock table marks_too in access exclusive mode nowait; drop table marks, marks_too`, ""},
		{"a busy table, 3 s, beside a table that it drops", `set local lock_timeout = '3s'; lock table projects in access exclusive mode; lock table marks in access exclusive mode nowait; drop table marks`, "asks for projects under a lock_timeout of 3s, want one above 0 and at most 1s"},
		{"a busy table at once beside a table that it drops", `lock table projects, marks in access exclusive mode nowait; drop table marks`, "stops the reads of the busy table projects beside other relations"},
		{"a busy table, not waited for, beside a table that it drops", `set local lock_timeout = '1s'; lock table projects in access exclusive mode nowait; lock table marks in access exclusive mode nowait; drop table marks`, "is refused at once while another connection holds projects in access share mode"},
		{"a busy table beside a table that it drops and waits for", `set local lock_timeout = '1s'; lock table projects in access exclusive mode; drop table marks`, "waits for marks while it holds projects"},
		{"a busy table beside a table that it drops, with no lock by hand", `set local lock_timeout = '1s'; drop table marks`, "waits for projects while it holds marks"},
		{"a busy table beside a table that it drops, first weak and then strong", `set local lock_timeout = '1s'; lock table projects in share row exclusive mode; lock table marks in access exclusive mode nowait; drop table marks`, "waits for projects while it holds marks, projects"},
		{"a busy table beside a table that it drops, behind a command", `create table fresh (a text); set local lock_timeout = '1s'; lock table projects in access exclusive mode; lock table marks in access exclusive mode nowait; drop table marks`, "runs a command before it asks for the 2 relations"},
		{"a busy table beside a table that it drops, a command between the locks", `set local lock_timeout = '1s'; lock table projects in access exclusive mode; create table fresh (a text); lock table marks in access exclusive mode nowait; drop table marks`, "runs a command between its lock of projects and those of the tables that it drops"},
		{"a busy table beside a table that it drops and one that stays", `set local lock_timeout = '1s'; lock table projects in access exclusive mode; lock table marks, quiet in access exclusive mode nowait; drop table marks; alter table quiet add column b text`, "stops the reads of the busy table projects beside other relations"},
		{"a busy table beside a table that it drops and that does not point there", `set local lock_timeout = '1s'; lock table comments in access exclusive mode; lock table quiet_too in access exclusive mode nowait; drop table quiet_too`, "stops the reads of comments and leaves it as it was"},
		{"a table that is not busy, waited for, beside a table that it drops", `set local lock_timeout = '1s'; lock table quiet in access exclusive mode; lock table quiet_too in access exclusive mode nowait; alter table quiet add column b text; drop table quiet_too`, "does not lock quiet_too with its first lock"},
		{"a partitioned table at once", `lock table meaning_vectors in access exclusive mode nowait; alter table meaning_vectors add column b text`, ""},
		{"a partitioned table, waited for", `set local lock_timeout = '3s'; alter table meaning_vectors add column b text`, "waits for meaning_vectors_default while it holds meaning_vectors"},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := strings.Join(probe.failures(t, test.sql, standing), "\n")
			if test.want == "" && got != "" || !strings.Contains(got, test.want) {
				t.Fatalf("the probe says %q, want %q", got, test.want)
			}
		})
	}
}

func heldRelationLockErrors(locks map[string][]string, existing, dropped, held map[string]bool) []string {
	var relations int
	for relation := range locks {
		if existing[relation] && !dropped[relation] {
			relations++
		}
	}
	if relations <= 1 {
		return nil
	}
	var failures []string
	for relation, modes := range locks {
		if existing[relation] && !dropped[relation] && held[relation] && slices.Contains(modes, "AccessExclusiveLock") {
			failures = append(failures, relation)
		}
	}
	slices.Sort(failures)
	return failures
}

func TestHeldRelationLockRuleAllowsOnlyOneExistingRelation(t *testing.T) {
	t.Parallel()
	existing := map[string]bool{"comments": true, "messages": true, "asks": true}
	held := map[string]bool{"comments": true}
	for _, test := range []struct {
		name    string
		locks   map[string][]string
		dropped map[string]bool
		want    []string
	}{
		{"held alone", map[string][]string{"comments": {"AccessExclusiveLock"}}, nil, nil},
		{"held beside new table", map[string][]string{"comments": {"AccessExclusiveLock"}, "new_table": {"AccessExclusiveLock"}}, nil, nil},
		{"held beside existing read", map[string][]string{"comments": {"AccessExclusiveLock"}, "messages": {"AccessShareLock"}}, nil, []string{"comments"}},
		{"held beside existing write", map[string][]string{"comments": {"AccessExclusiveLock"}, "messages": {"ShareRowExclusiveLock"}}, nil, []string{"comments"}},
		{"trigger beside existing read", map[string][]string{"comments": {"ShareRowExclusiveLock"}, "messages": {"AccessShareLock"}}, nil, nil},
		{"held beside the table that it drops", map[string][]string{"comments": {"AccessExclusiveLock"}, "messages": {"AccessExclusiveLock"}}, map[string]bool{"messages": true}, nil},
		{"held beside the table that it drops and another read", map[string][]string{"comments": {"AccessExclusiveLock"}, "messages": {"AccessExclusiveLock"}, "asks": {"AccessShareLock"}}, map[string]bool{"messages": true}, []string{"comments"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := heldRelationLockErrors(test.locks, existing, test.dropped, held); !slices.Equal(got, test.want) {
				t.Fatalf("held-relation violations = %v, want %v", got, test.want)
			}
		})
	}
}
