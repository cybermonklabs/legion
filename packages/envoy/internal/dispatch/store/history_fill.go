package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/poolguard"
)

// historyFillWidth is how many ids of events a history fill's range walks at most. A range is one
// transaction that holds back the vacuum horizon of every table for as long as it runs, so its
// width keeps it short: over 60,000 mixed events on a test server, a range of 10,000 took about
// 0.1 s for the issues history, which writes a row for nearly every event, and at most 0.33 s for
// the posts' histories, which read each post's later edits, far inside historyFillTimeout. A
// denser stretch that does not fit halves (HistoryFillOptions).
const historyFillWidth int64 = 10_000

// historyFillTimeout is the statement timeout of a range's write, and of that statement alone: past
// it the range halves rather than holding its transaction open longer.
const historyFillTimeout = 30 * time.Second

// historyFillHeldRest is how long a process that finds a fill's progress row held by another
// process's range rests before it reads the rows again. It does not wait on the lock, which would
// hold a connection of the shared pool for as long as the other's range runs; a second is short
// beside a range and its rest, and long beside the read of the twelve one-row tables.
const historyFillHeldRest = time.Second

// historyFillPassedRetry is how long after a fill passed over an event RunHistoryFills tries that
// fill again, once no fill that no process has passed over is owed. An event that failed at every
// width down to its own id fails the same way until its payload or the code changes, so each try
// logs its ERROR again; a try every five minutes keeps it in the log without flooding it.
const historyFillPassedRetry = 5 * time.Minute

// historyFillRetry is how long RunHistoryFills waits after a range that failed outside its write,
// such as a database it cannot reach, before it tries again.
const historyFillRetry = 30 * time.Second

// HistoryFillOptions are the range width and the statement timeout of a history fill, each zero
// for its production value (historyFillWidth, historyFillTimeout). A range that fails halves its
// width, and one that runs in under half the timeout doubles it again, up to Width.
type HistoryFillOptions struct {
	Width   int64
	Timeout time.Duration

	// ranges, above zero, ends FillHistory after that many ranges have written, the fill still owed
	// where they did not reach its end: a test's fill stopped part way (RangesForTest).
	ranges int

	// progressEvery is how often a running fill logs that it is filling, cursorFillProgressEvery
	// where it is zero: a test shortens it to see the line in a fill of a few ranges.
	progressEvery time.Duration

	// passedRetry is how long after a fill passed over an event RunHistoryFills tries it again,
	// historyFillPassedRetry where it is zero: a test shortens it to see the retry.
	passedRetry time.Duration

	// picked runs in each range's transaction once the range has read the progress rows and picked
	// its fill, before it takes that fill's row; holding runs once the range holds the row and its
	// write's timeout is set, before the write; write, where it is set, runs the range's write in
	// place of tx.Exec; and ranged after each range commits or records its rest, and for each find
	// of the row held by another process: the package's tests hold a range open, fail its write
	// with an error of their own and read each range's times through them.
	picked  func(ctx context.Context, entity string)
	holding func(ctx context.Context, tx pgx.Tx, entity string, from, to int64)
	write   func(ctx context.Context, tx pgx.Tx, sql string, from, to int64) (pgconn.CommandTag, error)
	ranged  func(historyRange)
}

// historyRange is one range of a history fill as the tests' ranged hook reads it: its ids, its
// start and end on the database's clock, the rows its write inserted, and its write's error, or
// held where the process found the progress row held and ran no range.
type historyRange struct {
	entity         string
	from, to       int64
	started, ended time.Time
	rows           int64
	err            error
	held           bool
}

// FillHistory runs the history fill of entity alone, range by range, as RunHistoryFills runs each
// fill, until its progress row records done, and marks gate at once. It is the seam the fill's tests
// drive, and no server calls it: it works on entity's fill whether or not its row records a pass
// (historyFiller's one), and it alone acts on a range written (historyWrote, which RangesForTest
// counts) and on an event passed over (historyPassed), where RunHistoryFills goes on to the next
// range. It answers the error that stopped it: a statement outside a range's write that failed, or
// the one event the fill could not write, which leaves the fill owed with its row recording the
// pass.
func (s *Store) FillHistory(ctx context.Context, entity string, gate *HistoryGate, opts HistoryFillOptions) error {
	index := HistoryIndex(entity)
	if index < 0 {
		return fmt.Errorf("%s has no history fill", entity)
	}
	filler := newHistoryFiller(s, gate, opts, []int{index}, true)
	wrote := 0
	for {
		step, err := filler.step(ctx)
		if err != nil {
			return err
		}
		switch step.kind {
		case historyDone:
			return nil
		case historyPassed:
			return step.passed
		case historyRest:
			if err := clock.Real().Sleep(ctx, step.rest); err != nil {
				return err
			}
		case historyWrote:
			wrote++
			if opts.ranges > 0 && wrote >= opts.ranges {
				return nil
			}
		}
	}
}

// RunHistoryFills runs the history fills of the progress tables the database holds, in the order
// of HistoryEntities, until none is owed or ctx ends, marking gate as each reads done. It takes no
// lease and holds no connection between ranges: each range is one short transaction on the shared
// pool that reads every progress row, works on the first owed fill whose row records no pass (a
// passed fill only once none such is owed), and locks that fill's row with skip locked, so two
// processes never work on two fills at once, and one waits on another only where its rest after a
// failed write waits for the range that took the row first. A range that failed outside its write
// is logged, and the loop tries again historyFillRetry later.
func RunHistoryFills(ctx context.Context, s *Store, gate *HistoryGate) {
	runHistoryFills(ctx, s, gate, HistoryFillOptions{})
}

// runHistoryFills is RunHistoryFills with opts, whose hooks a test sets to see each range.
func runHistoryFills(ctx context.Context, s *Store, gate *HistoryGate, opts HistoryFillOptions) {
	var filler *historyFiller
	for filler == nil {
		present, err := s.presentHistoryFills(ctx)
		switch {
		case err == nil && len(present) == 0:
			return
		case err == nil:
			filler = newHistoryFiller(s, gate, opts, present, false)
			continue
		case ctx.Err() != nil:
			return
		}
		slog.Error(historyFillsFailedLine, "error", err)
		if clock.Real().Sleep(ctx, historyFillRetry) != nil {
			return
		}
	}
	for {
		step, err := filler.step(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			slog.Error(historyFillsFailedLine, "error", err)
			if clock.Real().Sleep(ctx, historyFillRetry) != nil {
				return
			}
			continue
		}
		switch step.kind {
		case historyNoneOwed:
			return
		case historyRest:
			if clock.Real().Sleep(ctx, step.rest) != nil {
				return
			}
		}
	}
}

const historyFillsFailedLine = "dispatch: the history fills failed outside a range's write; they run again"

// historyFillLine is a line of entity's fill, which names the fill as the priority_members fills'
// lines name theirs.
func historyFillLine(entity, what string) string {
	return "dispatch: the " + entity + " history fill " + what
}

func historyFillTable(entity string) string {
	return "public." + entity + "_history_fill"
}

// presentHistoryFills are the places in HistoryEntities of the fills whose progress table the
// database holds.
func (s *Store) presentHistoryFills(ctx context.Context) ([]int, error) {
	tables := make([]string, len(HistoryEntities))
	for index, entity := range HistoryEntities {
		tables[index] = historyFillTable(entity)
	}
	rows, err := s.Pool.Query(ctx, `
		select (t.ordinality - 1)::int from unnest($1::text[]) with ordinality t(name, ordinality)
		where to_regclass(t.name) is not null
		order by t.ordinality`, tables)
	if err != nil {
		return nil, fmt.Errorf("read which history fill progress tables exist: %w", err)
	}
	present, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		return nil, fmt.Errorf("read which history fill progress tables exist: %w", err)
	}
	return present, nil
}

// historyFiller is one process's walk of the history fills it was given: the progress rows it
// reads in each range, and what it holds of each fill between ranges.
type historyFiller struct {
	store *Store
	gate  *HistoryGate
	opts  HistoryFillOptions
	// candidates are the fills it reads; one, FillHistory's, where one is set, which it works on
	// whether or not its row records a pass.
	candidates []int
	one        bool
	rowsQuery  string
	fills      [len(HistoryEntities)]historyFillProgress
}

// historyFillProgress is what a process holds of one fill: the width its next range takes, the
// lines it has logged, and its own ranges' totals, which its filling and finished lines carry.
type historyFillProgress struct {
	width    int64
	waitSaid bool
	began    time.Time
	said     time.Time
	ended    bool
	cursor   int64
	rows     int64
	ranges   int64
	slowest  time.Duration
}

type historyStepKind int

const (
	// historyRan: a range failed and recorded its rest, which the row holds.
	historyRan historyStepKind = iota
	historyWrote
	historyDone
	historyRest
	historyPassed
	// historyRepick: the row of the fill the range picked recorded a pass after the range read
	// the rows, so the range wrote nothing and the next one reads them again.
	historyRepick
	historyNoneOwed
)

type historyStep struct {
	kind   historyStepKind
	rest   time.Duration
	passed error
}

func newHistoryFiller(s *Store, gate *HistoryGate, opts HistoryFillOptions, candidates []int, one bool) *historyFiller {
	if opts.Width <= 0 {
		opts.Width = historyFillWidth
	}
	if opts.Timeout <= 0 {
		opts.Timeout = historyFillTimeout
	}
	if opts.progressEvery <= 0 {
		opts.progressEvery = cursorFillProgressEvery
	}
	if opts.passedRetry <= 0 {
		opts.passedRetry = historyFillPassedRetry
	}
	arms := make([]string, len(candidates))
	for place, index := range candidates {
		arms[place] = fmt.Sprintf(
			"select %d, done, passed_at, rest_until, pg_snapshot_xmin(pg_current_snapshot()) > migration_xid, clock_timestamp() from %s",
			index, historyFillTable(HistoryEntities[index]))
	}
	return &historyFiller{
		store: s, gate: gate, opts: opts, candidates: candidates, one: one,
		rowsQuery: strings.Join(arms, " union all "),
	}
}

// historyFillRow is a fill's progress row as a range's first statement reads it, unlocked: past
// says every transaction at or below its migration_xid has ended, restUntil is the time before
// which the fill's last range lets no range start, and now is the database's clock.
type historyFillRow struct {
	present   bool
	done      bool
	passedAt  *time.Time
	restUntil *time.Time
	past      bool
	now       time.Time
}

// step runs one range of the fill it picks, in a transaction of its own, or answers why it ran
// none: the fill done, a rest it owes, or no fill owed.
func (f *historyFiller) step(ctx context.Context) (historyStep, error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := f.store.Pool.Begin(ctx)
	if err != nil {
		return historyStep{}, fmt.Errorf("begin a range of the history fills: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var rows [len(HistoryEntities)]historyFillRow
	var restUntil *time.Time
	read, err := tx.Query(ctx, f.rowsQuery)
	if err != nil {
		return historyStep{}, fmt.Errorf("read the history fills' progress rows: %w", err)
	}
	for read.Next() {
		var index int
		var row historyFillRow
		if err := read.Scan(&index, &row.done, &row.passedAt, &row.restUntil, &row.past, &row.now); err != nil {
			read.Close()
			return historyStep{}, fmt.Errorf("read the history fills' progress rows: %w", err)
		}
		row.present = true
		rows[index] = row
		if row.restUntil != nil && (restUntil == nil || row.restUntil.After(*restUntil)) {
			restUntil = row.restUntil
		}
	}
	if err := read.Err(); err != nil {
		return historyStep{}, fmt.Errorf("read the history fills' progress rows: %w", err)
	}
	for _, index := range f.candidates {
		if rows[index].present && rows[index].done {
			f.sawDone(index)
		}
	}

	index, rest := f.pick(&rows)
	switch {
	case index < 0 && rest > 0:
		return historyStep{kind: historyRest, rest: rest}, nil
	case index < 0:
		return historyStep{kind: historyNoneOwed}, nil
	}
	entity := HistoryEntities[index]
	if !rows[index].present {
		return historyStep{}, fmt.Errorf("the %s history fill has no progress row", entity)
	}
	if rows[index].done {
		return historyStep{kind: historyDone}, nil
	}
	state := &f.fills[index]
	if !rows[index].past {
		if !state.waitSaid {
			state.waitSaid = true
			slog.Info(historyFillLine(entity, "is waiting for transactions older than the migration"))
		}
		return historyStep{kind: historyRest, rest: cursorFillXidPoll}, nil
	}

	table := historyFillTable(entity)
	if f.opts.picked != nil {
		f.opts.picked(ctx, entity)
	}
	var cursor, endID, restMillis int64
	var done, passedSince bool
	var started time.Time
	// The rest the range owes is the latest rest_until of every row the first statement read and of
	// the row it now holds, which another process's range may have moved since: a fill's first range
	// rests after the last range of the fill before it as one range rests after another, so the
	// fills together take at most half of one connection's time.
	err = tx.QueryRow(ctx, `
		select f.cursor, f.end_id, f.done, f.passed_at is distinct from $2::timestamptz, n.now,
		       coalesce(ceil(extract(epoch from greatest(f.rest_until, $1::timestamptz) - n.now) * 1000), 0)::bigint
		from `+table+` f, (select clock_timestamp() as now) n
		for update of f skip locked`, restUntil, rows[index].passedAt).Scan(&cursor, &endID, &done, &passedSince, &started, &restMillis)
	if errors.Is(err, pgx.ErrNoRows) {
		f.observe(historyRange{entity: entity, held: true})
		return historyStep{kind: historyRest, rest: historyFillHeldRest}, nil
	}
	if err != nil {
		return historyStep{}, fmt.Errorf("take the %s history fill's progress row: %w", entity, err)
	}
	if done {
		f.sawDone(index)
		return historyStep{kind: historyDone}, nil
	}
	// The range picked its fill by the pass the first statement read. Another process's range on
	// that fill may since have passed over an event, after its rollback, and gone on to the next
	// fill; a range written here would then run beside that one.
	if passedSince && !f.one {
		return historyStep{kind: historyRepick}, nil
	}
	if restMillis > 0 {
		return historyStep{kind: historyRest, rest: time.Duration(restMillis) * time.Millisecond}, nil
	}

	if state.began.IsZero() {
		state.began = time.Now()
		state.said = state.began
		state.cursor = cursor
		state.width = f.opts.Width
		slog.Info(historyFillLine(entity, "began"), "cursor", cursor, "end_id", endID, "width", state.width)
	}
	from, to := cursor+1, min(cursor+state.width, endID)
	if _, err := tx.Exec(ctx, StatementTimeoutSetting(f.opts.Timeout)); err != nil {
		return historyStep{}, fmt.Errorf("bound the write of a range of the %s history fill: %w", entity, err)
	}
	if f.opts.holding != nil {
		f.opts.holding(ctx, tx, entity, from, to)
	}
	var written pgconn.CommandTag
	if f.opts.write != nil {
		written, err = f.opts.write(ctx, tx, historyFillWrites[entity], from, to)
	} else {
		written, err = tx.Exec(ctx, historyFillWrites[entity], from, to)
	}
	if err != nil {
		lost := historyConnectionLost(err, tx.Conn().PgConn())
		_ = tx.Rollback(ctx)
		return f.failed(ctx, index, from, to, started, err, lost)
	}
	if _, err := tx.Exec(ctx, "set local statement_timeout = default"); err != nil {
		return historyStep{}, fmt.Errorf("unbind a range of the %s history fill: %w", entity, err)
	}
	var ended time.Time
	var finished bool
	// A range that writes the event its fill passed over ends the pass, so its row stops naming an
	// event it now holds and pick takes the fill as one that no process has passed over.
	if err := tx.QueryRow(ctx, `
		update `+table+`
		set cursor = $1,
		    done = $1 >= end_id,
		    completed_at = case when $1 >= end_id then n.now end,
		    rest_until = n.now + (n.now - $2),
		    passed_at = case when passed_id <= $1 then null else passed_at end,
		    passed_id = case when passed_id <= $1 then null else passed_id end
		from (select clock_timestamp() as now) n
		returning n.now, done`, to, started).Scan(&ended, &finished); err != nil {
		return historyStep{}, fmt.Errorf("advance the %s history fill's cursor: %w", entity, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return historyStep{}, fmt.Errorf("commit a range of the %s history fill: %w", entity, err)
	}

	took := ended.Sub(started)
	state.cursor = to
	state.rows += written.RowsAffected()
	state.ranges++
	state.slowest = max(state.slowest, took)
	if took < f.opts.Timeout/2 {
		state.width = min(state.width*2, f.opts.Width)
	}
	f.observe(historyRange{entity: entity, from: from, to: to, started: started, ended: ended, rows: written.RowsAffected()})
	if finished {
		f.sawDone(index)
		return historyStep{kind: historyDone}, nil
	}
	if now := time.Now(); now.Sub(state.said) >= f.opts.progressEvery {
		state.said = now
		slog.Info(historyFillLine(entity, "is filling"), "cursor", state.cursor, "rows", state.rows, "ranges", state.ranges,
			"elapsed", now.Sub(state.began), "slowest_range", state.slowest)
	}
	return historyStep{kind: historyWrote}, nil
}

// pick is the fill the range works on, or -1 with how long to rest where every owed fill passed
// over an event too recently to try again, or -1 alone where none is owed. Of the passed fills it
// takes the one passed longest ago, so each passed fill has its turn.
func (f *historyFiller) pick(rows *[len(HistoryEntities)]historyFillRow) (int, time.Duration) {
	if f.one {
		return f.candidates[0], 0
	}
	passed := -1
	for _, index := range f.candidates {
		row := rows[index]
		switch {
		case !row.present || row.done:
		case row.passedAt == nil:
			return index, 0
		case passed < 0 || row.passedAt.Before(*rows[passed].passedAt):
			passed = index
		}
	}
	if passed < 0 {
		return -1, 0
	}
	if rest := rows[passed].passedAt.Add(f.opts.passedRetry).Sub(rows[passed].now); rest > 0 {
		return -1, rest
	}
	return passed, 0
}

// failed handles a range whose write failed, after its rollback: where lost says the range's
// connection was lost (historyConnectionLost), it runs the same range again; any other error halves
// it, down to one id, which the fill passes over, logging the id at ERROR and recording it on the
// row while the fill stays owed. Either way the range records its rest in a transaction of its own.
func (f *historyFiller) failed(ctx context.Context, index int, from, to int64, started time.Time, writeErr error, lost bool) (historyStep, error) {
	if ctx.Err() != nil {
		return historyStep{}, ctx.Err()
	}
	entity := HistoryEntities[index]
	state := &f.fills[index]
	passing := false
	switch {
	case lost:
		slog.Warn(historyFillLine(entity, "lost its connection in a range, which runs again"), "from", from, "to", to, "error", writeErr)
	case to <= from:
		passing = true
		state.width = f.opts.Width
		slog.Error(historyFillLine(entity, "cannot write an event, so it stays owed and the next fill runs"), "id", from, "error", writeErr)
	default:
		state.width = (to - from + 2) / 2
		var refused *pgconn.PgError
		timedOut := errors.As(writeErr, &refused) && refused.Code == "57014"
		slog.Warn(historyFillLine(entity, "failed a range, which runs again at half its width"),
			"from", from, "to", to, "width", state.width, "timed_out", timedOut, "error", writeErr)
	}
	// The pass is recorded only while the event is still above the cursor: another process's
	// range may have written it since this one failed.
	var ended time.Time
	err := f.store.Pool.QueryRow(ctx, `
		update `+historyFillTable(entity)+`
		set rest_until = greatest(rest_until, n.now + (n.now - $1)),
		    passed_at = case when $2 and cursor < $3 then n.now else passed_at end,
		    passed_id = case when $2 and cursor < $3 then $3 else passed_id end
		from (select clock_timestamp() as now) n
		returning n.now`, started, passing, from).Scan(&ended)
	f.observe(historyRange{entity: entity, from: from, to: to, started: started, ended: ended, err: writeErr})
	if err != nil {
		return historyStep{}, fmt.Errorf("record the rest of a failed range of the %s history fill: %w", entity, err)
	}
	if passing {
		return historyStep{kind: historyPassed, passed: fmt.Errorf("the %s history fill cannot write event %d and stays owed: %w", entity, from, writeErr)}, nil
	}
	return historyStep{kind: historyRan}, nil
}

// sawDone marks gate with a fill that reads done and logs, once, the line that says so: finished
// where this process worked on it, else nothing to do.
func (f *historyFiller) sawDone(index int) {
	f.gate.MarkDone(1 << index)
	state := &f.fills[index]
	if state.ended {
		return
	}
	state.ended = true
	entity := HistoryEntities[index]
	if state.began.IsZero() {
		slog.Info(historyFillLine(entity, "has nothing to do: every event stored before its trigger has its row"))
		return
	}
	slog.Info(historyFillLine(entity, "finished"), "cursor", state.cursor, "rows", state.rows, "ranges", state.ranges,
		"duration", time.Since(state.began), "slowest_range", state.slowest)
}

func (f *historyFiller) observe(r historyRange) {
	if f.opts.ranged != nil {
		f.opts.ranged(r)
	}
}

// historyConnectionLost answers whether err, the failure of a range's write on conn, is the loss of
// the range's connection rather than a refusal of its write: Postgres's connection exception
// (class 08), its end of the session or its refusal of one (admin_shutdown, crash_shutdown,
// cannot_connect_now), or any failure after which pgx has closed conn, as pgx v5 does when a
// statement's send or read fails and on every FATAL error (pgconn's asyncClose and its default
// OnPgError). The range that met it would meet the same rows again on a connection that holds. Any
// other error, Postgres's refusal or one pgx raises before it sends, such as an argument it cannot
// encode, halves the range.
func historyConnectionLost(err error, conn *pgconn.PgConn) bool {
	if conn.IsClosed() {
		return true
	}
	var refused *pgconn.PgError
	return errors.As(err, &refused) &&
		(strings.HasPrefix(refused.Code, "08") || refused.Code == "57P01" || refused.Code == "57P02" || refused.Code == "57P03")
}
