package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/poolguard"
)

const historyFillWidth int64 = 10_000

const historyFillTimeout = 30 * time.Second

const historyFillHeldRest = time.Second

const historyFillPassedRetry = 5 * time.Minute

const historyFillRetry = 30 * time.Second

// HistoryFillOptions are the range width and the statement timeout of a history fill, each zero
// for its production value (historyFillWidth, historyFillTimeout). A range that fails halves its
// width, and one that runs in under half the timeout doubles it again, up to Width.
type HistoryFillOptions struct {
	Width   int64
	Timeout time.Duration

	ranges int

	progressEvery time.Duration

	passedRetry time.Duration

	picked  func(ctx context.Context, entity string)
	holding func(ctx context.Context, tx pgx.Tx, entity string, from, to int64)
	write   func(ctx context.Context, tx pgx.Tx, sql string, from, to int64) (pgconn.CommandTag, error)
	ranged  func(historyRange)
}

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

func historyFillLine(entity, what string) string {
	return "dispatch: the " + entity + " history fill " + what
}

func historyFillTable(entity string) string {
	return "public." + entity + "_history_fill"
}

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

type historyFiller struct {
	store      *Store
	gate       *HistoryGate
	opts       HistoryFillOptions
	candidates []int
	one        bool
	rowsQuery  string
	fills      [len(HistoryEntities)]historyFillProgress
}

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
	historyRan historyStepKind = iota
	historyWrote
	historyDone
	historyRest
	historyPassed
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

type historyFillRow struct {
	present   bool
	done      bool
	passedAt  *time.Time
	restUntil *time.Time
	past      bool
	now       time.Time
}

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
		timedOut := ReadSQLState(writeErr).Is(pgerrcode.QueryCanceled)
		slog.Warn(historyFillLine(entity, "failed a range, which runs again at half its width"),
			"from", from, "to", to, "width", state.width, "timed_out", timedOut, "error", writeErr)
	}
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

func historyConnectionLost(err error, conn *pgconn.PgConn) bool {
	if conn.IsClosed() {
		return true
	}
	state := ReadSQLState(err)
	return state.ConnectionException() || state.Is(pgerrcode.AdminShutdown, pgerrcode.CrashShutdown, pgerrcode.CannotConnectNow)
}
