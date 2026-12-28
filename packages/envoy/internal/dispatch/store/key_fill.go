package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/poolguard"
)

// ErrKeyFillsGone is key_fills or key_fill_control not being there to read, which no later try mends.
var ErrKeyFillsGone = errors.New("the key fill cannot read its progress or its pause")

type keyFill struct {
	table     string
	over      string
	statement string
	progress  string
	run       func(context.Context, pgx.Tx, string, string) (int64, error)
	firstUses string
	around    aroundBatch
	// indexed says that an index finds the rows of the fill, so that it reads no block of a long table.
	indexed bool
}

var errKeyFillFirstUseHeld = errors.New("a session's first use holds a key needed by the fill, or another batch moved its progress")

func rowSecurityKeyFills() []keyFill {
	fills := RowSecurityClasses.keyFills()
	retain, repair := joinedRowSecurityKeyFills(fills)
	return slices.Concat(fills, sourceRuleKeyFills(fills), retain, liveRowSecurityKeyFills(fills), repair)
}

func (l RowSecurityList) keyFills() []keyFill {
	fills := []keyFill{{table: "agent_sessions", over: "events", statement: sessionsOfEvents, firstUses: newSessionsOfEvents}}
	fills = append(fills, keyFill{table: "agent_sessions", progress: "agent_sessions_keys"})
	fills = append(fills, keyFill{table: "session_titles", progress: "session_titles_writer", statement: sessionTitleWritersOfEvents})
	seen := map[string]bool{"agent_sessions": true}
	var add func(string)
	add = func(name string) {
		table, found := l[name]
		if !found || seen[name] || !table.installed() {
			return
		}
		seen[name] = true
		for _, parent := range table.edges() {
			if parent.Copy && !undeliveredSource(name, parent) {
				add(parent.Table)
			}
		}
		for _, parent := range table.edges() {
			// The rows that copy these have a fill of their own, after the fills of all that they copy.
			if table.SourceRuleFor != "" && l[parent.Table].SourceRule && !parent.Copy || undeliveredSource(name, parent) {
				continue
			}
			add(parent.Table)
		}
		if name == "search_opened_hits" {
			add("search_records")
		}
		fill := keyFill{table: name}
		if len(table.CustomKeyColumns) != 0 {
			fill.statement = `with changed as (
				update public.` + name + ` set maker_key = maker_key
				where ctid >= $1::tid and ctid < $2::tid and (maker_key is null or filter_project_keys is null) returning 1
			) select count(*) from changed`
		}
		fills = append(fills, fill)
	}
	for _, name := range []string{"artifact_versions", "artifacts", "asks", "comments", "messages", "broadcasts", "check_results", "check_result_retractions", "handoffs", "definitions", "going_requests", "going_runs", "going_plans", "going_plan_rows", "going_request_posts", "going_events", "going_run_steps", "going_run_events", "comment_deliveries", "message_deliveries", "events"} {
		add(name)
	}
	fills = append(fills, repositoryItemKeyFills()...)
	for _, name := range slices.Sorted(maps.Keys(l)) {
		if name != filledLast {
			add(name)
		}
	}
	add(filledLast)
	return fills
}

// undeliveredSource is whether edge gives a row of name keys through an undelivered event alone. A message, such an event
// and its note copy from each other in a circle, so no order fills each source first, and liveRowSecurityKeyFills fill
// what these edges give after all of them.
func undeliveredSource(name string, edge RowSecurityParent) bool {
	return slices.Contains(liveRowSecurityChanges[name].addedTargets, edge)
}

// filledLast is the largest table, and no other table takes its keys from it. The fill has one pause for all tables, so
// an operator who wants to leave this one for later can only do so while it comes after every other one.
const filledLast = "graph_tuples"

const (
	keyFillBlocks             = int64(64)
	keyFillRows               = int64(64)
	keyFillPause              = time.Second
	keyFillProgressEvery      = time.Minute
	keyFillSettings           = `set local lock_timeout = '500ms'; set local statement_timeout = '5s'; set local plan_cache_mode = force_custom_plan`
	keyFillTransactionSetting = `select set_config('transaction_timeout',
		(greatest(1, floor(extract(epoch from current_setting('deadlock_timeout')::interval) * 500))::bigint)::text, true)`
	keyFillRoomToGrow = `select clock_timestamp() - transaction_timestamp() < current_setting('transaction_timeout')::interval / 2`
)

// FillKeys gives the rows stored before their table had key columns what they belong to.
// It commits batches of blocks, or parts of a block that does not fit, and records each batch's
// counts and completed blocks in key_fills. A later call repeats any partly filled block.
// A table is done after a walk over all its blocks finds no row left to fill. Where an index finds the
// rows, a batch takes some of them and no block, and the table is done after a batch that finds none.
func (s *Store) FillKeys(ctx context.Context, log *slog.Logger) error {
	if err := s.SettleItemClaimMarks(ctx, ""); err != nil {
		return err
	}
	if err := s.fillKeys(ctx, log, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
		return err
	}
	return s.SettleItemClaimMarks(ctx, "")
}

// RowSecurityOwedTables returns the sorted canonical table names whose rows are unfinished repairs of stored keys.
func RowSecurityOwedTables() []string {
	var tables []string
	for name, table := range RowSecurityClasses {
		if table.Owes {
			tables = append(tables, name)
		}
	}
	slices.Sort(tables)
	return tables
}

// KeyFillsDone says whether every key fill has its done_at, the fill is not paused,
// and no class-declared stored-key repair mark remains.
func (s *Store) KeyFillsDone(ctx context.Context) (bool, error) {
	keyFills := rowSecurityKeyFills()
	tables := make([]string, len(keyFills))
	for index, fill := range keyFills {
		tables[index] = fill.table
		if fill.progress != "" {
			tables[index] = fill.progress
		}
	}
	statement := `select exists (select from key_fill_control where not paused)
		and (select count(*) = cardinality($1::text[]) from key_fills where table_name = any($1) and done_at is not null)`
	for _, table := range RowSecurityOwedTables() {
		statement += " and not exists (select from " + pgx.Identifier{"public", table}.Sanitize() + ")"
	}
	var done bool
	if err := s.Pool.QueryRow(ctx, statement, tables).Scan(&done); err != nil {
		return false, fmt.Errorf("read whether the key fills are done: %w", progressRowGone(ErrKeyFillsGone, err))
	}
	return done, nil
}

func (s *Store) fillKeys(ctx context.Context, log *slog.Logger, classes RowSecurityList, fills []keyFill) error {
	for _, fill := range fills {
		if err := s.fillTable(ctx, log, classes, fill); err != nil {
			return fmt.Errorf("fill the keys of %s: %w", fill.table, err)
		}
	}
	return nil
}

func (s *Store) fillTable(ctx context.Context, log *slog.Logger, classes RowSecurityList, fill keyFill) error {
	progress := fill.progress
	if progress == "" {
		progress = fill.table
	}
	if fill.over == "" {
		fill.over = fill.table
	}
	if fill.statement == "" && fill.run == nil {
		render := classes.fillStatement
		if fill.indexed {
			render = classes.sourceRuleFillStatement
		}
		var err error
		if fill.statement, err = render(fill.table); err != nil {
			return err
		}
	}
	if done, err := s.prepareKeyFill(ctx, fill, progress); err != nil || done {
		return err
	}
	said := s.clk().Now()
	var peek func(context.Context, pgx.Tx) (blockPlace, error)
	var prepare func(context.Context, pgx.Tx, string, string) error
	if fill.firstUses != "" {
		peek = func(ctx context.Context, tx pgx.Tx) (place blockPlace, err error) {
			err = tx.QueryRow(ctx, `select next_block, stale, done_at is not null, filled from key_fills where table_name = $1`, progress).
				Scan(&place.next, &place.stale, &place.done, &place.filled)
			return place, progressRowGone(ErrKeyFillsGone, err)
		}
		prepare = func(ctx context.Context, tx pgx.Tx, first, past string) error {
			var sessions []string
			if err := tx.QueryRow(ctx, fill.firstUses, first, past).Scan(&sessions); err != nil {
				return err
			}
			held, err := tryLockFirstUses(ctx, tx, sessions)
			if err != nil {
				return err
			}
			if !held {
				return errKeyFillFirstUseHeld
			}
			return nil
		}
	}
	var take func(context.Context, pgx.Tx, int64) (int64, error)
	if fill.indexed {
		take = func(ctx context.Context, tx pgx.Tx, most int64) (stale int64, err error) {
			err = tx.QueryRow(ctx, fill.statement, most).Scan(&stale)
			return stale, err
		}
	}
	return s.walkBlocks(ctx, blockWalk{
		take:    take,
		over:    fill.over,
		peek:    peek,
		prepare: prepare,
		around:  fill.around,
		load: func(ctx context.Context, tx pgx.Tx) (place blockPlace, err error) {
			err = tx.QueryRow(ctx, `select next_block, stale, done_at is not null, filled from key_fills where table_name = $1 for update`, progress).
				Scan(&place.next, &place.stale, &place.done, &place.filled)
			return place, progressRowGone(ErrKeyFillsGone, err)
		},
		run: func(ctx context.Context, tx pgx.Tx, first, past string) (stale int64, err error) {
			if fill.run != nil {
				stale, err = fill.run(ctx, tx, first, past)
			} else {
				err = tx.QueryRow(ctx, fill.statement, first, past).Scan(&stale)
			}
			return stale, err
		},
		save: func(ctx context.Context, tx pgx.Tx, reached blockPlace) error {
			if _, err := tx.Exec(ctx, `
				update key_fills set next_block = $2, stale = $3, filled = $4, done_at = case when $5 then now() end where table_name = $1`,
				progress, reached.next, reached.stale, reached.filled, reached.done); err != nil {
				return err
			}
			if now := s.clk().Now(); reached.done || now.Sub(said) >= keyFillProgressEvery {
				said = now
				log.Info("dispatch: key fill", "table", fill.table, "rows", reached.filled, "block", reached.next, "done", reached.done)
			}
			return nil
		},
	})
}

func (s *Store) prepareKeyFill(ctx context.Context, fill keyFill, progress string) (bool, error) {
	attempt := fill.around
	if attempt == nil {
		attempt = func(_ context.Context, batch func() (bool, error)) (bool, error) { return batch() }
	}
	var own string
	done, err := attempt(ctx, func() (bool, error) {
		var marked, finished bool
		if err := s.Pool.QueryRow(ctx, `select exists (select from key_fills where table_name = $1 and started_at is not null),
			exists (select from key_fills where table_name = $2 and done_at is not null)`, fill.table, progress).Scan(&marked, &finished); err != nil {
			return false, progressRowGone(ErrKeyFillsGone, err)
		}
		if marked && finished {
			return true, nil
		}
		if !marked {
			if _, err := s.Pool.Exec(ctx, `insert into key_fills (table_name, started_at) values ($1, now())
				on conflict (table_name) do update set started_at = excluded.started_at where key_fills.started_at is null`, fill.table); err != nil {
				return false, progressRowGone(ErrKeyFillsGone, err)
			}
		}
		if progress != fill.table {
			if _, err := s.Pool.Exec(ctx, `insert into key_fills (table_name) values ($1) on conflict (table_name) do nothing`, progress); err != nil {
				return false, progressRowGone(ErrKeyFillsGone, err)
			}
		}
		return false, s.Pool.QueryRow(ctx, `select pg_current_xact_id()::text`).Scan(&own)
	})
	if err != nil || done {
		return done, err
	}
	for {
		ended, err := attempt(ctx, func() (ended bool, err error) {
			err = s.Pool.QueryRow(ctx, `select pg_snapshot_xmin(pg_current_snapshot()) > $1::text::xid8`, own).Scan(&ended)
			return ended, err
		})
		if err != nil || ended {
			return false, err
		}
		if err := s.clk().Sleep(ctx, cursorFillXidPoll); err != nil {
			return false, err
		}
	}
}

type blockPlace struct {
	next, stale, filled int64
	done                bool
}

type blockStep struct {
	blocks, rows int64
	place        blockPlace
	row          int64
}

type blockSpan struct {
	first, past string
	next, row   int64
}

func (step *blockStep) span(ctx context.Context, tx pgx.Tx, over string, place blockPlace) (blockSpan, error) {
	span := blockSpan{
		first: fmt.Sprintf("(%d,0)", place.next),
		past:  fmt.Sprintf("(%d,0)", place.next+step.blocks),
		next:  place.next + step.blocks,
	}
	if step.rows == 0 {
		return span, nil
	}
	row := int64(1)
	if step.place == place {
		row = max(step.row, 1)
	}
	span.first = fmt.Sprintf("(%d,%d)", place.next, row)
	span.past = fmt.Sprintf("(%d,0)", place.next+1)
	span.next = place.next + 1
	past := fmt.Sprintf("(%d,%d)", place.next, row+step.rows)
	var more bool
	if err := tx.QueryRow(ctx, `select exists (select from `+pgx.Identifier{"public", over}.Sanitize()+` where ctid >= $1::tid and ctid < $2::tid)`,
		past, span.past).Scan(&more); err != nil {
		return blockSpan{}, err
	}
	if more {
		span.past, span.next, span.row = past, place.next, row+step.rows
	}
	return span, nil
}

func (step *blockStep) shrink() bool {
	switch {
	case step.blocks > 1:
		step.blocks /= 2
	case step.rows == 0:
		step.rows = keyFillRows
	case step.rows > 1:
		step.rows /= 2
	default:
		return false
	}
	return true
}

func (step *blockStep) full() bool { return step.rows == 0 && step.blocks == keyFillBlocks }

func (step *blockStep) grow() {
	if step.rows != 0 {
		if step.rows *= 2; step.rows > keyFillRows {
			step.rows = 0
		}
		return
	}
	step.blocks = min(step.blocks*2, keyFillBlocks)
}

// most is how many rows a batch takes that reads no block. It shrinks and grows as the blocks of the others do.
func (step *blockStep) most() int64 {
	if step.rows != 0 {
		return step.rows
	}
	return step.blocks * keyFillRows
}

type blockWalk struct {
	over      string
	peek      func(context.Context, pgx.Tx) (blockPlace, error)
	prepare   func(ctx context.Context, tx pgx.Tx, first, past string) error
	around    aroundBatch
	load      func(context.Context, pgx.Tx) (blockPlace, error)
	run       func(ctx context.Context, tx pgx.Tx, first, past string) (int64, error)
	save      func(context.Context, pgx.Tx, blockPlace) error
	committed func(blockPlace)
	// take replaces run and its blocks where an index finds the rows: it takes at most so many of them, wherever they
	// stand in over, and the walk ends with the batch that takes none.
	take func(ctx context.Context, tx pgx.Tx, most int64) (int64, error)
}

func (s *Store) walkBlocks(ctx context.Context, walk blockWalk) error {
	step := blockStep{blocks: keyFillBlocks}
	if walk.take != nil {
		// A batch that overruns loses its connection, and nothing says how many such rows fit in one.
		step.blocks = 1
	}
	for {
		done, err := s.walkAttempt(ctx, walk, &step)
		switch {
		case err == nil && done:
			return nil
		case err == nil:
		case ctx.Err() != nil:
			return ctx.Err()
		case errors.Is(err, errKeyFillFirstUseHeld):
			if err := s.clk().Sleep(ctx, keyFillPause); err != nil {
				return err
			}
		case ReadSQLState(err).Is(pgerrcode.QueryCanceled, pgerrcode.LockNotAvailable, "25P04"):
			if !step.shrink() {
				if ReadSQLState(err).Is("25P04") {
					return fmt.Errorf("one row of %s could not finish within half the server's deadlock_timeout: %w", walk.over, err)
				}
				return err
			}
			if err := s.clk().Sleep(ctx, keyFillPause); err != nil {
				return err
			}
		default:
			return err
		}
	}
}

func (s *Store) walkBatch(ctx context.Context, walk blockWalk, step *blockStep) (bool, error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, keyFillSettings); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `set local transaction_timeout = 0`); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, keyFillTransactionSetting); err != nil {
		return false, err
	}
	var prepared blockPlace
	var span blockSpan
	if walk.prepare != nil {
		prepared, err = walk.peek(ctx, tx)
		if err != nil || prepared.done {
			return prepared.done, err
		}
		span, err = step.span(ctx, tx, walk.over, prepared)
		if err != nil {
			return false, err
		}
		if err := walk.prepare(ctx, tx, span.first, span.past); err != nil {
			return false, err
		}
	}
	place, err := walk.load(ctx, tx)
	if err != nil || place.done {
		return place.done, err
	}
	if walk.prepare != nil && place != prepared {
		return false, errKeyFillFirstUseHeld
	}
	var blocks int64
	var leaf bool
	if err := tx.QueryRow(ctx, `select pg_relation_size(c.oid) / current_setting('block_size')::bigint,
		c.relkind = 'r' and not exists (select from pg_inherits i where i.inhparent = c.oid)
		from pg_class c where c.oid = ('public.' || $1)::regclass`, walk.over).Scan(&blocks, &leaf); err != nil {
		return false, err
	}
	if walk.prepare == nil && walk.take == nil {
		span, err = step.span(ctx, tx, walk.over, place)
		if err != nil {
			return false, err
		}
	}
	if walk.take != nil {
		stale, err := walk.take(ctx, tx, step.most())
		if err != nil {
			return false, err
		}
		place = blockPlace{filled: place.filled + stale, done: stale == 0}
	} else {
		if blocks > 0 || !leaf {
			stale, err := walk.run(ctx, tx, span.first, span.past)
			if err != nil {
				return false, err
			}
			place.stale += stale
			place.filled += stale
		}
		place.next = span.next
		if span.row == 0 && place.next >= blocks {
			place = blockPlace{filled: place.filled, done: place.stale == 0}
		}
	}
	if walk.save != nil {
		if err := walk.save(ctx, tx, place); err != nil {
			return false, err
		}
	}
	var quick bool
	if span.row == 0 && !step.full() {
		if err := tx.QueryRow(ctx, keyFillRoomToGrow).Scan(&quick); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	step.place, step.row = place, span.row
	if quick {
		step.grow()
	}
	if walk.committed != nil {
		walk.committed(place)
	}
	return place.done, nil
}
