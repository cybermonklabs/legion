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

const longestBusyWait = 500 * time.Millisecond

// A standingRelation is a table or view that a migration finds. root is itself, or the partitioned table that it belongs to.
type standingRelation struct {
	oid         uint32
	root        string
	partitioned bool
	pointsTo    []string
}

func readStandingRelations(t *testing.T, ctx context.Context, db *Store) map[string]standingRelation {
	t.Helper()
	rows, err := db.Pool.Query(ctx, `
		select c.relname, c.oid, coalesce(root.relname, c.relname), c.relkind = 'p',
			array(select distinct r.relname::text from pg_constraint k join pg_class r on r.oid = k.confrelid where k.conrelid = c.oid and k.contype = 'f')
		from pg_class c left join pg_class root on root.oid = pg_partition_root(c.oid)
		where c.relnamespace = current_schema()::regnamespace and c.relkind in ('r', 'p', 'v') and c.relname <> 'schema_migrations'`)
	if err != nil {
		t.Fatal(err)
	}
	standing := map[string]standingRelation{}
	var name string
	var relation standingRelation
	if _, err := pgx.ForEachRow(rows, []any{&name, &relation.oid, &relation.root, &relation.partitioned, &relation.pointsTo}, func() error {
		standing[name] = relation
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return standing
}

// readRelationShapes gives the shape of each named table and view in the current schema, or all of them if names is nil.
// Shapes include columns, options, policies, triggers and view definitions. Rights are left out: a grant takes no lock on the relation.
func readRelationShapes(t *testing.T, ctx context.Context, q Queryer, names []string) map[string]string {
	t.Helper()
	rows, err := q.Query(ctx, `
		select c.relname::text, concat_ws(' ', c.relrowsecurity, c.relforcerowsecurity, c.reloptions,
			(select string_agg(concat_ws(' ', a.attname, a.atttypid, a.attnotnull, a.atthasdef, a.attisdropped), ', ' order by a.attnum) from pg_attribute a where a.attrelid = c.oid),
			(select string_agg(concat_ws(' ', p.polname, md5(p.polqual::text), md5(p.polwithcheck::text)), ', ' order by p.polname) from pg_policy p where p.polrelid = c.oid),
			(select string_agg(g.tgname, ', ' order by g.tgname) from pg_trigger g where g.tgrelid = c.oid and not g.tgisinternal),
			case when c.relkind = 'v' then pg_get_viewdef(c.oid) end)
		from pg_class c where c.relnamespace = current_schema()::regnamespace and c.relkind in ('r', 'p', 'v')
		  and ($1::name[] is null or c.relname = any($1))`, names)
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

func droppedRelations(t *testing.T, ctx context.Context, q Queryer, standing map[string]standingRelation) map[string]bool {
	t.Helper()
	rows, err := q.Query(ctx, `select oid from pg_class where relkind in ('r', 'p', 'v')`)
	if err != nil {
		t.Fatal(err)
	}
	remaining, err := pgx.CollectRows(rows, pgx.RowTo[uint32])
	if err != nil {
		t.Fatal(err)
	}
	stands := map[uint32]bool{}
	for _, oid := range remaining {
		stands[oid] = true
	}
	dropped := map[string]bool{}
	for name, relation := range standing {
		if !stands[relation.oid] {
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
// (busy_tables.txt), which is seldom free, and README.md says when it may wait for one. A partitioned table is several
// relations. Postgres takes the lock of an "add column if not exists" before it looks for the column, so a migration names
// no table that it leaves as it was.
type lockTrace struct {
	// wait is the lock_timeout under which the first of these locks was asked for.
	wait time.Duration
	// worked is true where a statement other than a setting ran before the one that took the first of these locks.
	worked             bool
	workedBetweenLocks bool
	first, locks       map[string]string
	// late are the relations that it locks, or locks more strongly, after the first statement that took such a lock.
	late []string
	// strengthened are the relations of which it takes more than one such mode.
	strengthened []string
	// idle are the relations whose reads it stops although it leaves them as they were.
	idle      []string
	givenBack []string
	dropped   map[string]bool
	waitsFor  string
}

// A lockProbe runs a migration alone and behind holders of its relations, and takes each run back.
type lockProbe struct {
	ctx    context.Context
	db     *Store
	runner *pgx.Conn
	locks  func(pid int32) (map[string][]string, error)
	timing *lockFormProbeTiming
}

type lockFormProbeTiming struct {
	alone, before, after, behind time.Duration
	dropped, sql, timeout, locks time.Duration
	standing, setup, apply       time.Duration
	traces, holders, statements  int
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
	began := time.Now()
	if p.timing != nil {
		p.timing.traces++
		defer func() { p.timing.alone += time.Since(began) }()
	}
	tx := p.begin(t)
	defer func() { _ = tx.Rollback(context.WithoutCancel(p.ctx)) }()
	pid := int32(p.runner.PgConn().PID())
	beforeBegan := time.Now()
	before := readRelationShapes(t, p.ctx, tx, nil)
	if p.timing != nil {
		p.timing.before += time.Since(beforeBegan)
	}
	var trace lockTrace
	var between bool
	modes := map[string][]string{}
	for _, statement := range pgmigrate.Statements(sql) {
		var wait int64
		timeoutBegan := time.Now()
		if err := tx.QueryRow(p.ctx, `select (extract(epoch from current_setting('lock_timeout')::interval) * 1000)::bigint`).Scan(&wait); err != nil {
			t.Fatal(err)
		}
		if p.timing != nil {
			p.timing.statements++
			p.timing.timeout += time.Since(timeoutBegan)
		}
		sqlBegan := time.Now()
		if _, err := tx.Exec(p.ctx, statement); err != nil {
			t.Fatalf("run %.80s alone: %v", statement, err)
		}
		if p.timing != nil {
			p.timing.sql += time.Since(sqlBegan)
		}
		locksBegan := time.Now()
		held, err := p.locks(pid)
		if p.timing != nil {
			p.timing.locks += time.Since(locksBegan)
		}
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range slices.Sorted(maps.Keys(trace.locks)) {
			if !slices.Contains(held[name], trace.locks[name]) {
				trace.givenBack = append(trace.givenBack, name)
			}
		}
		strong := strongLocks(held, standing)
		switch {
		case !maps.Equal(strong, trace.locks):
			if trace.first == nil {
				trace.first, trace.wait = strong, time.Duration(wait)*time.Millisecond
			}
			trace.workedBetweenLocks = between
		case settingStatement.MatchString(statement):
		case trace.first == nil:
			trace.worked = true
		default:
			between = true
		}
		trace.locks, modes = strong, held
	}
	lockedForReads := make([]string, 0, len(trace.locks))
	for name, mode := range trace.locks {
		if mode == "AccessExclusiveLock" {
			lockedForReads = append(lockedForReads, name)
		}
	}
	afterBegan := time.Now()
	after := readRelationShapes(t, p.ctx, tx, lockedForReads)
	if p.timing != nil {
		p.timing.after += time.Since(afterBegan)
	}
	droppedBegan := time.Now()
	trace.dropped = droppedRelations(t, p.ctx, tx, standing)
	if p.timing != nil {
		p.timing.dropped += time.Since(droppedBegan)
	}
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
	if p.timing != nil {
		began := time.Now()
		p.timing.holders++
		defer func() { p.timing.behind += time.Since(began) }()
	}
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
	switch several := name != trace.waitsFor; {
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
