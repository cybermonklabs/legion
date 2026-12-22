package upkeeptest

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/indexupkeep"
)

// Cases are the cases of cf-rebuild, in Verification's order.
var Cases = []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k", "l", "m", "n", "o", "p", "q"}

// schema holds every table a case makes, so no case reads or writes a table of the server's own.
const schema = "upkeep_proof"

func qualified(name string) string { return schema + "." + name }

// passRan is the line duty writes at the end of each leased pass; its lease field names the loop.
const passRan = "dispatch duty: leased pass ran"

// Rebuild drives exactly one case of cf-rebuild on the harness's fresh migrated database.
func (h Harness) Rebuild(ctx context.Context, which string) error {
	if h.GaugeFile == "" {
		return errors.New("the harness names no fixed gauge file")
	}
	if err := WriteGauge(h.GaugeFile, Passing()); err != nil {
		return err
	}
	if err := h.exec(ctx, `create schema `+schema); err != nil {
		return err
	}
	cases := map[string]func(context.Context) error{
		"a": h.caseA, "b": h.caseB, "c": h.caseC, "d": h.caseD, "e": h.caseE, "f": h.caseF, "g": h.caseG,
		"h": h.caseH, "i": h.caseI, "j": h.caseJ, "k": h.caseK, "l": h.caseL, "m": h.caseM, "n": h.caseN,
		"o": h.caseO, "p": h.caseP, "q": h.caseQ,
	}
	run, ok := cases[which]
	if !ok {
		return fmt.Errorf("unknown case %q", which)
	}
	return run(ctx)
}

// table is a table a case makes: id, kind and a three-dimensional vector, with no primary key, so
// its btree indexes are exactly the ones named here.
type table struct {
	name string
	// hnsw HNSW indexes <name>_h1 to <name>_hN: h1 over every row, h2 over even ids, h3 over ids
	// divisible by 4, h4 over ids divisible by 8, so each is smaller than the one before.
	hnsw int
	// btree btree indexes <name>_b1 to <name>_bN.
	btree     int
	rows      int
	optionOff bool // vacuum_index_cleanup off before the server first reads the table
	parallel  int  // the parallel_workers reloption, 0 for none
	// dims is the vector's width, 3 where it is 0; a wider vector makes a slow graph build.
	dims int
}

var hnswPredicates = []string{"", " where id % 2 = 0", " where id % 4 = 0", " where id % 8 = 0"}

func (h Harness) makeTable(ctx context.Context, t table) error {
	name := qualified(t.name)
	options := []string{"autovacuum_enabled = false"}
	if t.optionOff {
		options = append(options, "vacuum_index_cleanup = off")
	}
	if t.parallel > 0 {
		options = append(options, "parallel_workers = "+strconv.Itoa(t.parallel))
	}
	dims := max(t.dims, 3)
	statements := []string{
		fmt.Sprintf(`create table %s (id integer not null, kind text not null, embedding vector(%d) not null, padding text)
			with (%s)`, name, dims, strings.Join(options, ", ")),
		fmt.Sprintf(`insert into %s select i, case when i %% 10 = 0 then 'out' else 'in' end,
			(select array_agg(random()) from generate_series(1, %d) where i > 0)::vector(%d), repeat('p', 200)
			from generate_series(1, %d) i`, name, dims, dims, t.rows),
	}
	for i := 1; i <= t.hnsw; i++ {
		statements = append(statements, fmt.Sprintf(`create index %s_h%d on %s using hnsw (embedding vector_l2_ops)%s`,
			t.name, i, name, hnswPredicates[i-1]))
	}
	for i := 1; i <= t.btree; i++ {
		statements = append(statements, fmt.Sprintf(`create index %s_b%d on %s (id, kind)`, t.name, i, name))
	}
	return h.exec(ctx, append(statements, `analyze `+name)...)
}

// hnswNames is a table's HNSW index names, h1 first.
func (t table) hnswNames() []string {
	names := make([]string, t.hnsw)
	for i := range names {
		names[i] = fmt.Sprintf("%s_h%d", t.name, i+1)
	}
	return names
}

// start starts a server that names tables (a comma-separated setting, empty for none) with the
// case defaults: the fixed gauge, a one-second pass, builds with no workers and 64 MB, a freeze
// threshold no scratch table reaches, and one signing key for every server of the run, as every
// process of a deployment carries: a server refuses to start beside a live one whose key set it does
// not share, and waits out a killed one's registry row (processes.Register). A value of extra
// replaces a default, and an empty one drops it.
func (h Harness) start(label, tables string, extra map[string]string) (Process, error) {
	env := map[string]string{
		"DISPATCH_TEST_DATABASE_GAUGE_FILE":   h.GaugeFile,
		"DISPATCH_TEST_INDEX_UPKEEP_INTERVAL": "1s",
		"DISPATCH_INDEX_UPKEEP_BUILD_WORKERS": "0",
		"DISPATCH_INDEX_UPKEEP_BUILD_MEMORY":  "64MB",
		"DISPATCH_TEST_HNSW_FREEZE_THRESHOLD": "1000000000",
		"DISPATCH_SIGNING_KEY":                "upkeep-proof-signing-key",
	}
	if tables != "" {
		env["DISPATCH_INDEX_UPKEEP_TABLES"] = tables
	}
	for key, value := range extra {
		if value == "" {
			delete(env, key)
		} else {
			env[key] = value
		}
	}
	return h.Start(label, env)
}

// stopped stops p as a case's deferred call does, joining its error to the case's.
func stopped(err *error, p Process) {
	*err = errors.Join(*err, p.Stop())
}

// from is the length of p's log now: a later read of the lines after it reads only what follows.
func from(p Process) int { return len(p.Logs()) }

// after is every complete line of p's log after mark with message and, where table is not empty,
// that table.
func after(p Process, mark int, message, table string) []Line {
	raw := p.Logs()
	return Lines(raw[min(mark, len(raw)):], message, table)
}

// passes counts the upkeep's passes p ended after mark.
func passes(p Process, mark int) int {
	n := 0
	for _, l := range after(p, mark, passRan, "") {
		if l.Field("lease") == indexupkeep.Lease {
			n++
		}
	}
	return n
}

// waitPasses waits for n passes of the upkeep after mark.
func (h Harness) waitPasses(ctx context.Context, p Process, mark, n int) error {
	return h.wait(ctx, fmt.Sprintf("%d passes of the upkeep", n), func() (bool, error) { return passes(p, mark) >= n, nil })
}

// waitLine waits for the first line after mark with message and table that match accepts, and
// returns it.
func (h Harness) waitLine(ctx context.Context, what string, p Process, mark int, message, table string, match func(Line) bool) (Line, error) {
	var found Line
	err := h.wait(ctx, what, func() (bool, error) {
		for _, l := range after(p, mark, message, table) {
			if match == nil || match(l) {
				found = l
				return true, nil
			}
		}
		return false, nil
	})
	return found, err
}

// field is a match of a line whose key holds value.
func field(key, value string) func(Line) bool {
	return func(l Line) bool { return l.Field(key) == value }
}

// fields is a match of a line that holds every key and value of pairs.
func fields(pairs ...string) func(Line) bool {
	return func(l Line) bool {
		for i := 0; i+1 < len(pairs); i += 2 {
			if l.Field(pairs[i]) != pairs[i+1] {
				return false
			}
		}
		return true
	}
}

// read is a table's state as pg_class, pg_index and its reloptions hold it now.
func (h Harness) read(ctx context.Context, name string) (TableState, error) {
	option, err := h.Option(ctx, qualified(name))
	if err != nil {
		return TableState{}, err
	}
	indexes, err := h.Indexes(ctx, qualified(name))
	if err != nil {
		return TableState{}, err
	}
	return stateOf(option, indexes), nil
}

// waitRebuilt reads a table until each index of names has an OID other than before's, keeping
// every read, and returns the reads, the last one last.
func (h Harness) waitRebuilt(ctx context.Context, name string, before TableState, names []string) ([]TableState, error) {
	var polls []TableState
	err := h.wait(ctx, fmt.Sprintf("%s's indexes %v rebuilt", name, names), func() (bool, error) {
		s, err := h.read(ctx, name)
		if err != nil {
			return false, err
		}
		polls = append(polls, s)
		for _, index := range names {
			if s.HNSW[index] == before.HNSW[index] {
				return false, nil
			}
		}
		return true, nil
	})
	return polls, err
}

// rebuildLine waits for the first rebuild line after mark of a table's index whose outcome is
// outcome.
func (h Harness) rebuildLine(ctx context.Context, p Process, mark int, name, index string, outcome indexupkeep.Outcome) (Line, error) {
	return h.waitLine(ctx, fmt.Sprintf("the %s rebuild line of %s", outcome, index), p, mark, indexupkeep.LineRebuild,
		qualified(name), fields("index", qualified(index), "outcome", string(outcome)))
}

// checkOIDs judges each completed rebuild line after mark of names against the harness's own
// reads of pg_class before and after.
func (h Harness) checkOIDs(ctx context.Context, p Process, mark int, name string, names []string, before, after TableState) error {
	for _, index := range names {
		l, err := h.rebuildLine(ctx, p, mark, name, index, indexupkeep.OutcomeCompleted)
		if err != nil {
			return err
		}
		if err = judgeRebuildOIDs("rebuild_oids", l, before.HNSW[index], after.HNSW[index]); err != nil {
			return err
		}
	}
	return nil
}

// holdSnapshot opens a repeatable-read transaction with its snapshot taken, so every concurrent
// index build of this database waits for it at its old-snapshot wait, and returns the function that
// ends it. A rebuild waits there under its lock_timeout, the rebuild wait.
func (h Harness) holdSnapshot(ctx context.Context) (func() error, error) {
	tx, err := h.DB.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return nil, err
	}
	if _, err = tx.Exec(ctx, `select 1`); err != nil {
		_ = tx.Rollback(context.Background())
		return nil, err
	}
	return func() error { return tx.Commit(context.Background()) }, nil
}

// backendOf waits for the backend running a maintenance statement named application whose query
// names name, and returns its pid. The leftover check's drops run under the same identity and name
// the table's index, so a drop is never taken for the statement.
func (h Harness) backendOf(ctx context.Context, application, name string) (int32, error) {
	var pid int32
	err := h.wait(ctx, "a "+application+" backend on "+name, func() (bool, error) {
		err := h.DB.Pool.QueryRow(ctx, `select pid from pg_catalog.pg_stat_activity
			where application_name = $1 and state = 'active' and query like '%' || $2 || '%'
			and query !~* '^\s*drop\s' limit 1`, application, name).Scan(&pid)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return err == nil, err
	})
	return pid, err
}

// running samples every maintenance statement of this database that runs now.
func (h Harness) running(ctx context.Context) ([]Running, error) {
	rows, err := h.DB.Pool.Query(ctx, `select pid, application_name, coalesce(query, '') from pg_catalog.pg_stat_activity
		where datname = pg_catalog.current_database() and state = 'active' and application_name like 'dispatch-maintenance:%'`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Running, error) {
		var r Running
		return r, row.Scan(&r.PID, &r.Application, &r.Table)
	})
}

// indexRecords is index_upkeep's rows of one table.
func (h Harness) indexRecords(ctx context.Context, name string) ([]IndexRecord, error) {
	all, err := h.IndexRecords(ctx)
	var mine []IndexRecord
	for _, r := range all {
		if r.Table == qualified(name) {
			mine = append(mine, r)
		}
	}
	return mine, err
}

// waitRecorded waits until index_upkeep records every index of names, the server's first sight.
func (h Harness) waitRecorded(ctx context.Context, name string, names []string) ([]IndexRecord, error) {
	var records []IndexRecord
	err := h.wait(ctx, "the baselines of "+name, func() (bool, error) {
		var err error
		if records, err = h.indexRecords(ctx, name); err != nil {
			return false, err
		}
		return len(records) >= len(names), nil
	})
	return records, err
}

// grow updates every row of a table inside the predicate of index h1 with a new vector, once per
// round, and analyzes it, so h1 gains an element per row and round at an unchanged population.
func (h Harness) grow(ctx context.Context, name string, rounds int, where string) error {
	for range rounds {
		if err := h.exec(ctx, `update `+qualified(name)+` set embedding = array[random(), random(), random()]::vector(3)`+where); err != nil {
			return err
		}
		if err := h.analyze(ctx, qualified(name)); err != nil {
			return err
		}
	}
	return nil
}

// analyze refreshes a table's statistics. A round of grow can make the table's graph due, and the
// rebuild the server then starts holds the table's lock: a concurrent index build waits for every
// session that holds or awaits a lock it conflicts with, the waiting ANALYZE among them, so
// PostgreSQL's deadlock check ends one of the two. An ANALYZE it ends is tried again until the
// build no longer holds the lock; a rebuild it ends is the server's to retry.
func (h Harness) analyze(ctx context.Context, name string) error {
	for {
		_, err := h.DB.Pool.Exec(ctx, `analyze `+name)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "40P01" {
			if err != nil {
				return fmt.Errorf("fixture SQL analyze %s: %w", name, err)
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("fixture SQL analyze %s: %w", name, errors.Join(err, ctx.Err()))
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// bounded runs a wait under its own bound, so a case that waits for something that must not
// happen ends at the bound rather than at the run's deadline.
func bounded(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, d)
}

// caseA: configuration and cutover.
func (h Harness) caseA(ctx context.Context) (err error) {
	absent := table{name: "a_absent", hnsw: 2, rows: 400}
	off := table{name: "a_off", hnsw: 4, rows: 400, optionOff: true}
	// The table no setting names has its option off, as a named table's would make every graph due
	// at once: a server that took it for named would rebuild it at its first pass.
	other := table{name: "a_other", hnsw: 1, rows: 200, optionOff: true}
	for _, t := range []table{absent, off, other} {
		if err = h.makeTable(ctx, t); err != nil {
			return err
		}
	}
	beforeAbsent, err := h.read(ctx, absent.name)
	if err != nil {
		return err
	}
	beforeOff, err := h.read(ctx, off.name)
	if err != nil {
		return err
	}
	beforeOther, err := h.read(ctx, other.name)
	if err != nil {
		return err
	}
	p, err := h.start("a-first", qualified(absent.name)+","+qualified(off.name), nil)
	if err != nil {
		return err
	}
	defer stopped(&err, p)
	// A table whose option was off at first sight has every graph due at once; its option stays off.
	polls, err := h.waitRebuilt(ctx, off.name, beforeOff, off.hnswNames())
	if err != nil {
		return failed("off_rebuilt_at_once", "%v", err)
	}
	if err = judgeRebuiltAtOnce(beforeOff, polls); err != nil {
		return err
	}
	if err = h.checkOIDs(ctx, p, 0, off.name, off.hnswNames(), beforeOff, polls[len(polls)-1]); err != nil {
		return err
	}
	// The table whose option is absent is only recorded at first sight.
	records, err := h.waitRecorded(ctx, absent.name, absent.hnswNames())
	if err != nil {
		return err
	}
	seen, err := h.read(ctx, absent.name)
	if err != nil {
		return err
	}
	if err = judgeFirstSight(beforeAbsent, seen, records); err != nil {
		return err
	}
	// Its h1 grows past twice its size at an unchanged population: the cycle rebuilds both its graphs,
	// and only then is its option off.
	mark := from(p)
	if err = h.grow(ctx, absent.name, 3, ""); err != nil {
		return err
	}
	polls = nil
	err = h.wait(ctx, "a_absent's cycle and its cutover", func() (bool, error) {
		s, err := h.read(ctx, absent.name)
		if err != nil {
			return false, err
		}
		polls = append(polls, s)
		return s.Option == "off" && len(changed(seen.HNSW, s.HNSW)) == len(seen.HNSW), nil
	})
	if err != nil {
		return failed("option_after_rebuilds", "%v; reads %+v", err, polls)
	}
	if err = judgeOptionAfterRebuilds(seen.HNSW, polls); err != nil {
		return err
	}
	if err = h.checkOIDs(ctx, p, mark, absent.name, absent.hnswNames(), seen, polls[len(polls)-1]); err != nil {
		return err
	}
	firstLogs := p.Logs()
	if err = p.Stop(); err != nil {
		return err
	}
	afterFirst, err := h.read(ctx, other.name)
	if err != nil {
		return err
	}
	if err = judgeUntouched(beforeOther, afterFirst, upkeepLines(naming(firstLogs, qualified(other.name)))); err != nil {
		return err
	}
	// a_off leaves the setting: no server stamps it once the first has stopped, and the record dates
	// its last stamp an hour back, past the settle. Another session holds a lock its option's reset
	// waits for: the change waits its 30 s, leaves the option, and the next pass after the lock is
	// gone resets it.
	if err = h.stampedAgo(ctx, qualified(off.name), time.Hour); err != nil {
		return err
	}
	lock, err := h.DB.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Rollback(context.Background()) }()
	if _, err = lock.Exec(ctx, `lock table `+qualified(off.name)+` in share update exclusive mode`); err != nil {
		return err
	}
	second, err := h.start("a-second", qualified(absent.name), nil)
	if err != nil {
		return err
	}
	defer stopped(&err, second)
	var waitFrom time.Time
	err = h.wait(ctx, "the option's change waiting for a_off's lock", func() (bool, error) {
		var waiting bool
		err := h.DB.Pool.QueryRow(ctx, `select exists (select 1 from pg_catalog.pg_locks
			where relation = $1::regclass and not granted)`, qualified(off.name)).Scan(&waiting)
		return waiting, err
	})
	if err != nil {
		return failed("option_lock_bounded", "%v", err)
	}
	waitFrom = time.Now()
	if _, err = h.waitLine(ctx, "the option change's lock_not_taken", second, 0, indexupkeep.LineOption, qualified(off.name),
		field("outcome", "lock_not_taken")); err != nil {
		return failed("option_lock_bounded", "%v", err)
	}
	waited := time.Since(waitFrom)
	during, err := h.Option(ctx, qualified(off.name))
	if err != nil {
		return err
	}
	if err = lock.Rollback(ctx); err != nil {
		return err
	}
	var reset string
	resetCtx, cancel := bounded(ctx, 2*time.Minute)
	defer cancel()
	err = h.wait(resetCtx, "a_off's option reset", func() (bool, error) {
		var err error
		reset, err = h.Option(ctx, qualified(off.name))
		return err == nil && reset == "", err
	})
	if err != nil {
		return failed("option_reset", "%v", err)
	}
	optionLines := after(second, 0, indexupkeep.LineOption, qualified(off.name))
	if err = judgeOptionLockBounded(waited, during, optionLines, reset); err != nil {
		return err
	}
	if err = judgeOptionReset(reset, optionLines); err != nil {
		return err
	}
	// The table no setting named kept its option and indexes, and no line names it.
	nowOther, err := h.read(ctx, other.name)
	if err != nil {
		return err
	}
	named := append(naming(firstLogs, qualified(other.name)), naming(second.Logs(), qualified(other.name))...)
	if err = judgeUntouched(beforeOther, nowOther, upkeepLines(named)); err != nil {
		return err
	}
	return h.record("a", map[string]any{"off_reads": len(polls), "lock_wait_seconds": waited.Seconds(), "option_lines": optionLines})
}

// upkeepLines is the lines among lines that the upkeep wrote: each message of indexupkeep/lines.go.
func upkeepLines(lines []Line) []Line {
	var mine []Line
	for _, l := range lines {
		if strings.HasPrefix(l.Field("msg"), "dispatch: index upkeep") {
			mine = append(mine, l)
		}
	}
	return mine
}

// naming is every complete line of raw, whatever its message, whose table field is table.
func naming(raw, table string) []Line {
	var result []Line
	for line := range strings.Lines(raw) {
		l := Line(strings.TrimSuffix(line, "\n"))
		if strings.HasSuffix(line, "\n") && l.Field("table") == table {
			result = append(result, l)
		}
	}
	return result
}

// caseB: size by population.
func (h Harness) caseB(ctx context.Context) (err error) {
	name := "b_pop"
	if err = h.exec(ctx,
		`create table `+qualified(name)+` (id integer not null, kind text not null, embedding vector(3) not null)
			with (autovacuum_enabled = false)`,
		`insert into `+qualified(name)+` select i, 'in', array[random(), random(), random()]::vector(3)
			from generate_series(1, 2000) i`,
		`create index b_pop_h1 on `+qualified(name)+` using hnsw (embedding vector_l2_ops) where kind = 'in'`,
		`analyze `+qualified(name)); err != nil {
		return err
	}
	p, err := h.start("b", qualified(name), nil)
	if err != nil {
		return err
	}
	defer stopped(&err, p)
	records, err := h.waitRecorded(ctx, name, []string{"b_pop_h1"})
	if err != nil {
		return err
	}
	baseline := records[0].Bytes
	before, err := h.read(ctx, name)
	if err != nil {
		return err
	}
	// Rows outside the predicate triple the table and leave the index as it is: below every bound.
	mark := from(p)
	if err = h.exec(ctx, `insert into `+qualified(name)+` select i, 'out', array[random(), random(), random()]::vector(3)
		from generate_series(2001, 6000) i`, `analyze `+qualified(name)); err != nil {
		return err
	}
	if err = h.waitPasses(ctx, p, mark, 5); err != nil {
		return err
	}
	below, err := h.read(ctx, name)
	if err != nil {
		return err
	}
	if err = judgeNoStart("size_by_predicate", after(p, mark, indexupkeep.LineStarted, qualified(name)), before, below); err != nil {
		return err
	}
	// Updates inside the predicate grow the index past twice its size by its population, which
	// stays 2000, and below the six times that scaling by the table's rows would ask for. The server
	// may rebuild it at the pass after it passes twice, before the harness reads it, so the rounds
	// stop at a rebuild or at two and a half times, and the size the rebuild started from, which its
	// line names, is what is judged.
	mark = from(p)
	var size int64
	rebuiltEarly := false
	for range 6 {
		if err = h.grow(ctx, name, 1, ` where kind = 'in'`); err != nil {
			return err
		}
		now, err := h.read(ctx, name)
		if err != nil {
			return err
		}
		if rebuiltEarly = now.HNSW["b_pop_h1"] != below.HNSW["b_pop_h1"]; rebuiltEarly {
			break
		}
		if err = h.DB.Pool.QueryRow(ctx, `select pg_catalog.pg_relation_size('upkeep_proof.b_pop_h1')`).Scan(&size); err != nil {
			return err
		}
		if size > baseline*5/2 {
			break
		}
	}
	if !rebuiltEarly && (size <= baseline*5/2 || size >= baseline*6) {
		return fmt.Errorf("the index grew to %d bytes from its baseline %d, not between 2.5 and 6 times it", size, baseline)
	}
	waitCtx, cancel := bounded(ctx, 2*time.Minute)
	defer cancel()
	polls, waitErr := h.waitRebuilt(waitCtx, name, below, []string{"b_pop_h1"})
	last := below
	if len(polls) > 0 {
		last = polls[len(polls)-1]
	}
	var line Line
	if len(changed(below.HNSW, last.HNSW)) > 0 {
		line, _ = h.rebuildLine(waitCtx, p, mark, name, "b_pop_h1", indexupkeep.OutcomeCompleted)
	}
	if err = judgeRebuiltBySize(below, last, "b_pop_h1", line, baseline); err != nil {
		return errors.Join(err, waitErr)
	}
	return h.record("b", map[string]any{"baseline_bytes": baseline, "grown_bytes": size, "rebuild": line})
}

// partition makes a partition of public.meaning_vectors for project key, with rows rows and, where
// graph is set, an HNSW index named <partition>_hnsw on its stored prefix as the server builds one.
// Its key names no project, so the server's own meaning vector work never writes it.
func (h Harness) partition(ctx context.Context, key string, rows int, graph bool) (string, error) {
	name := "meaning_vectors_p_" + strings.ToLower(key)
	statements := []string{
		`create table public.` + name + ` partition of public.meaning_vectors for values in ('` + key + `')`,
		`alter table public.` + name + ` set (autovacuum_enabled = false)`,
		fmt.Sprintf(`insert into public.meaning_vectors (project_key, kind, id, owner_id, model, embedding)
			select '%s', 'issue', '%s-' || i, 'owner-' || i, 'model',
			(select array_agg(random())::real[] from generate_series(1, 1536) where i > 0)::halfvec(1536)
			from generate_series(1, %d) i`, key, key, rows),
	}
	if graph {
		statements = append(statements, `create index `+name+`_hnsw on public.`+name+` using hnsw (embedding_prefix halfvec_cosine_ops)`)
	}
	return name, h.exec(ctx, append(statements, `analyze public.`+name)...)
}

// readPublic is read for a table of public.
func (h Harness) readPublic(ctx context.Context, name string) (TableState, error) {
	option, err := h.Option(ctx, "public."+name)
	if err != nil {
		return TableState{}, err
	}
	indexes, err := h.Indexes(ctx, "public."+name)
	if err != nil {
		return TableState{}, err
	}
	return stateOf(option, indexes), nil
}

// caseC: partitions.
func (h Harness) caseC(ctx context.Context) (err error) {
	if _, err = h.partition(ctx, "UPKEEPA", 200, false); err != nil {
		return err
	}
	b, err := h.partition(ctx, "UPKEEPB", 500, true)
	if err != nil {
		return err
	}
	c, err := h.partition(ctx, "UPKEEPC", 500, true)
	if err != nil {
		return err
	}
	// c takes updates and deletes before the server first sees it, so its baseline counters are above
	// zero and the reset below takes them under it; a reset of zero counters changes nothing. They
	// are 3% of its rows, below the partition bound.
	if err = h.exec(ctx,
		`update public.`+c+` set author_kind = 'agent' where id in (select id from public.`+c+` order by id limit 10)`,
		`delete from public.`+c+` where id in (select id from public.`+c+` order by id desc limit 5)`); err != nil {
		return err
	}
	if err = h.wait(ctx, c+"'s update and delete counted", func() (bool, error) {
		counters, err := h.TableCounters(ctx, "public."+c)
		return counters.Upd > 0 && counters.Del > 0, err
	}); err != nil {
		return err
	}
	beforeB, err := h.readPublic(ctx, b)
	if err != nil {
		return err
	}
	beforeC, err := h.readPublic(ctx, c)
	if err != nil {
		return err
	}
	p, err := h.start("c", "public.meaning_vectors_p_upkeep*", nil)
	if err != nil {
		return err
	}
	defer stopped(&err, p)
	// First sight: both graphs are recorded and neither is rebuilt.
	var records []IndexRecord
	err = h.wait(ctx, "the baselines of both graphs", func() (bool, error) {
		var err error
		records, err = h.IndexRecords(ctx)
		return len(records) >= 2, err
	})
	if err != nil {
		return err
	}
	mark := from(p)
	if err = h.waitPasses(ctx, p, mark, 3); err != nil {
		return err
	}
	seenB, err := h.readPublic(ctx, b)
	if err != nil {
		return err
	}
	if err = judgeFirstSight(beforeB, seenB, records); err != nil {
		return err
	}
	// Inserts alone, 100 rows, a sixth of b's population after them, start nothing: counted as
	// writes they would pass the 10% bound. The passes are counted once pg_stat_user_tables holds
	// all 600 of b's inserts, since a backend's counts reach it only when it flushes them.
	if err = h.exec(ctx, `insert into public.meaning_vectors (project_key, kind, id, owner_id, model, embedding)
		select 'UPKEEPB', 'issue', 'UPKEEPB-new-' || i, 'owner', 'model',
		(select array_agg(random())::real[] from generate_series(1, 1536) where i > 0)::halfvec(1536)
		from generate_series(1, 100) i`, `analyze public.`+b); err != nil {
		return err
	}
	if err = h.wait(ctx, b+"'s inserts counted", func() (bool, error) {
		counters, err := h.TableCounters(ctx, "public."+b)
		return counters.Ins >= 600, err
	}); err != nil {
		return err
	}
	mark = from(p)
	if err = h.waitPasses(ctx, p, mark, 5); err != nil {
		return err
	}
	inserted, err := h.readPublic(ctx, b)
	if err != nil {
		return err
	}
	if err = judgeNoStart("inserts_start_nothing", after(p, mark, indexupkeep.LineStarted, "public."+b), seenB, inserted); err != nil {
		return err
	}
	// Updates and deletes of more than 10% of b's 600 rows start b's cycle and not c's.
	if err = h.exec(ctx,
		`update public.`+b+` set author_kind = 'agent' where id in (select id from public.`+b+` order by id limit 40)`,
		`delete from public.`+b+` where id in (select id from public.`+b+` order by id desc limit 30)`); err != nil {
		return err
	}
	waitCtx, cancel := bounded(ctx, 2*time.Minute)
	defer cancel()
	err = h.wait(waitCtx, b+"'s graph rebuilt", func() (bool, error) {
		s, err := h.readPublic(ctx, b)
		return err == nil && s.HNSW[b+"_hnsw"] != inserted.HNSW[b+"_hnsw"], err
	})
	nowB, readErr := h.readPublic(ctx, b)
	nowC, readErrC := h.readPublic(ctx, c)
	if readErr != nil || readErrC != nil {
		return errors.Join(readErr, readErrC)
	}
	both := TableState{HNSW: map[string]uint32{b + "_hnsw": inserted.HNSW[b+"_hnsw"], c + "_hnsw": beforeC.HNSW[c+"_hnsw"]}}
	now := TableState{HNSW: map[string]uint32{b + "_hnsw": nowB.HNSW[b+"_hnsw"], c + "_hnsw": nowC.HNSW[c+"_hnsw"]}}
	if judged := judgeRebuilt("partition_due", both, now, b+"_hnsw", []string{c + "_hnsw"}); judged != nil {
		return errors.Join(judged, err)
	}
	// A reset of c's counters makes its graph due; a failing gauge refuses it, and it stays due
	// until the gauge answers, when it is rebuilt.
	failing := Passing()
	failing.Error = "the fixed gauge answers an error"
	if err = WriteGauge(h.GaugeFile, failing); err != nil {
		return err
	}
	mark = from(p)
	if err = h.exec(ctx, `select pg_catalog.pg_stat_reset_single_table_counters('public.`+c+`'::regclass)`); err != nil {
		return err
	}
	refusalCtx, cancelRefusal := bounded(ctx, 2*time.Minute)
	defer cancelRefusal()
	if _, err = h.waitLine(refusalCtx, "a refusal of "+c+"'s rebuild", p, mark, indexupkeep.LineRefused, "public."+c,
		field("guard", string(indexupkeep.GuardGauge))); err != nil {
		return failed("counters_reset_due", "%v", err)
	}
	if err = h.waitPasses(ctx, p, from(p), 2); err != nil {
		return err
	}
	if err = judgeRefusal("counters_reset_due", indexupkeep.GuardGauge, after(p, mark, indexupkeep.LineRefused, "public."+c),
		after(p, mark, indexupkeep.LineStarted, "public."+c), nil); err != nil {
		return err
	}
	if err = WriteGauge(h.GaugeFile, Passing()); err != nil {
		return err
	}
	resetCtx, cancelReset := bounded(ctx, 2*time.Minute)
	defer cancelReset()
	err = h.wait(resetCtx, c+"'s graph rebuilt once the gauge answers", func() (bool, error) {
		s, err := h.readPublic(ctx, c)
		return err == nil && s.HNSW[c+"_hnsw"] != beforeC.HNSW[c+"_hnsw"], err
	})
	if err != nil {
		return failed("counters_reset_due", "%v", err)
	}
	return h.record("c", map[string]any{"records": records})
}
