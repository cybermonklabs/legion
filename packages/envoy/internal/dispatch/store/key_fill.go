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

// ErrKeyFillsGone is key_fills not being there to read, which no later try mends.
var ErrKeyFillsGone = errors.New("the key fills have no key_fills table to record their places in")

type keyFill struct {
	table     string
	over      string
	statement string
	progress  string
	run       func(context.Context, pgx.Tx, string, string) (int64, error)
	firstUses string
}

var errKeyFillFirstUseHeld = errors.New("a session's first use holds a key needed by the fill, or another batch moved its progress")

func rowSecurityKeyFills() []keyFill {
	fills := []keyFill{{table: "agent_sessions", over: "events", statement: sessionsOfEvents, firstUses: newSessionsOfEvents}}
	fills = append(fills, keyFill{table: "agent_sessions", progress: "agent_sessions_keys"})
	fills = append(fills, keyFill{table: "session_titles", progress: "session_titles_writer", statement: sessionTitleWritersOfEvents})
	seen := map[string]bool{"agent_sessions": true}
	var add func(string)
	add = func(name string) {
		table, found := RowSecurityClasses[name]
		if !found || seen[name] || !table.installed() {
			return
		}
		seen[name] = true
		for _, parent := range table.edges() {
			if parent.Copy {
				add(parent.Table)
			}
		}
		for _, parent := range table.edges() {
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
		if name == "comments" {
			fills = append(fills, keyFill{table: "comment_list_mark_sources", over: "comments", progress: "comment_list_mark_sources", run: fillRetainedCommentSources})
		}
	}
	for _, name := range []string{"artifact_versions", "artifacts", "asks", "comments", "messages", "broadcasts", "check_results", "check_result_retractions", "handoffs", "definitions", "going_requests", "going_runs", "going_plans", "going_plan_rows", "going_request_posts", "going_events", "going_run_steps", "going_run_events", "comment_deliveries", "message_deliveries", "events"} {
		add(name)
	}
	for _, name := range slices.Sorted(maps.Keys(RowSecurityClasses)) {
		add(name)
	}
	fills = append(fills, liveRowSecurityKeyFills(fills)...)
	return fills
}

const (
	keyFillBlocks             = int64(64)
	keyFillPause              = time.Second
	keyFillProgressEvery      = time.Minute
	keyFillSettings           = `set local lock_timeout = '500ms'; set local statement_timeout = '5s'; set local plan_cache_mode = force_custom_plan`
	keyFillTransactionSetting = `select set_config('transaction_timeout',
		(greatest(1, floor(extract(epoch from current_setting('deadlock_timeout')::interval) * 500))::bigint)::text, true)`
)

// FillKeys gives the rows that were stored before their table had its key columns what they belong
// to. It fills one table after another, in committed batches of a few blocks, and records in key_fills
// how far each table has got, so a later call goes on from there. A table is done after a walk over
// all its blocks finds no row left to fill, and it then has its done_at.
func (s *Store) FillKeys(ctx context.Context, log *slog.Logger) error {
	return s.fillKeys(ctx, log, RowSecurityClasses, rowSecurityKeyFills())
}

// KeyFillsDone says whether every table that FillKeys fills has its done_at.
func (s *Store) KeyFillsDone(ctx context.Context) (bool, error) {
	keyFills := rowSecurityKeyFills()
	tables := make([]string, len(keyFills))
	for index, fill := range keyFills {
		tables[index] = fill.table
		if fill.progress != "" {
			tables[index] = fill.progress
		}
	}
	var done bool
	if err := s.Pool.QueryRow(ctx, `select count(*) = cardinality($1::text[]) from key_fills where table_name = any($1) and done_at is not null`,
		tables).Scan(&done); err != nil {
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
		var err error
		if fill.statement, err = classes.fillStatement(fill.table); err != nil {
			return err
		}
	}
	if _, err := s.Pool.Exec(ctx, `insert into key_fills (table_name) values ($1) on conflict (table_name) do nothing`, progress); err != nil {
		return progressRowGone(ErrKeyFillsGone, err)
	}
	var filled int64
	said := s.clk().Now()
	var prepare func(context.Context, pgx.Tx, int64) (int64, error)
	if fill.firstUses != "" {
		prepare = func(ctx context.Context, tx pgx.Tx, size int64) (int64, error) {
			var next int64
			if err := tx.QueryRow(ctx, `select next_block from key_fills where table_name = $1`, progress).Scan(&next); err != nil {
				return 0, progressRowGone(ErrKeyFillsGone, err)
			}
			var sessions []string
			if err := tx.QueryRow(ctx, fill.firstUses, fmt.Sprintf("(%d,0)", next), fmt.Sprintf("(%d,0)", next+size)).Scan(&sessions); err != nil {
				return 0, err
			}
			held, err := tryLockFirstUses(ctx, tx, sessions)
			if err != nil {
				return 0, err
			}
			if !held {
				return 0, errKeyFillFirstUseHeld
			}
			return next, nil
		}
	}
	return s.walkBlocks(ctx, blockWalk{
		over:    fill.over,
		prepare: prepare,
		load: func(ctx context.Context, tx pgx.Tx) (place blockPlace, err error) {
			err = tx.QueryRow(ctx, `select next_block, stale, done_at is not null, filled from key_fills where table_name = $1 for update`, progress).
				Scan(&place.next, &place.stale, &place.done, &filled)
			return place, progressRowGone(ErrKeyFillsGone, err)
		},
		run: func(ctx context.Context, tx pgx.Tx, first, past string) (stale int64, err error) {
			if fill.run != nil {
				stale, err = fill.run(ctx, tx, first, past)
			} else {
				err = tx.QueryRow(ctx, fill.statement, first, past).Scan(&stale)
			}
			filled += stale
			return stale, err
		},
		save: func(ctx context.Context, tx pgx.Tx, reached blockPlace) error {
			if _, err := tx.Exec(ctx, `
				update key_fills set next_block = $2, stale = $3, filled = $4, done_at = case when $5 then now() end where table_name = $1`,
				progress, reached.next, reached.stale, filled, reached.done); err != nil {
				return err
			}
			if now := s.clk().Now(); reached.done || now.Sub(said) >= keyFillProgressEvery {
				said = now
				log.Info("dispatch: key fill", "table", fill.table, "rows", filled, "block", reached.next, "done", reached.done)
			}
			return nil
		},
	})
}

type blockPlace struct {
	next  int64
	stale int64
	done  bool
}

type blockWalk struct {
	over      string
	prepare   func(context.Context, pgx.Tx, int64) (int64, error)
	load      func(context.Context, pgx.Tx) (blockPlace, error)
	run       func(ctx context.Context, tx pgx.Tx, first, past string) (int64, error)
	save      func(context.Context, pgx.Tx, blockPlace) error
	committed func(blockPlace)
}

func (s *Store) walkBlocks(ctx context.Context, walk blockWalk) error {
	size := keyFillBlocks
	for {
		done, err := s.walkBatch(ctx, walk, size)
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
			if size == 1 {
				if ReadSQLState(err).Is("25P04") {
					return fmt.Errorf("one block of %s could not finish within half the server's deadlock_timeout: %w", walk.over, err)
				}
				return err
			}
			size = max(size/2, 1)
			if err := s.clk().Sleep(ctx, keyFillPause); err != nil {
				return err
			}
		default:
			return err
		}
	}
}

func (s *Store) walkBatch(ctx context.Context, walk blockWalk, size int64) (bool, error) {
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
	var preparedNext int64
	if walk.prepare != nil {
		preparedNext, err = walk.prepare(ctx, tx, size)
		if err != nil {
			return false, err
		}
	}
	place, err := walk.load(ctx, tx)
	if err != nil || place.done {
		return place.done, err
	}
	if walk.prepare != nil && place.next != preparedNext {
		return false, errKeyFillFirstUseHeld
	}
	var blocks int64
	var leaf bool
	if err := tx.QueryRow(ctx, `select pg_relation_size(c.oid) / current_setting('block_size')::bigint,
		c.relkind = 'r' and not exists (select from pg_inherits i where i.inhparent = c.oid)
		from pg_class c where c.oid = ('public.' || $1)::regclass`, walk.over).Scan(&blocks, &leaf); err != nil {
		return false, err
	}
	past := place.next + size
	var stale int64
	if blocks > 0 || !leaf {
		if stale, err = walk.run(ctx, tx, fmt.Sprintf("(%d,0)", place.next), fmt.Sprintf("(%d,0)", past)); err != nil {
			return false, err
		}
	}
	place.next, place.stale = past, place.stale+stale
	if past >= blocks {
		place = blockPlace{done: place.stale == 0}
	}
	if walk.save != nil {
		if err := walk.save(ctx, tx, place); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	if walk.committed != nil {
		walk.committed(place)
	}
	return place.done, nil
}
