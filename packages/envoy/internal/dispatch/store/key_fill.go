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
	places    string
	around    aroundBatch
}

var errKeyFillFirstUseHeld = errors.New("a session's first use holds a key needed by the fill, or another batch moved its progress")

func rowSecurityKeyFills() []keyFill {
	fills := RowSecurityClasses.keyFills()
	return slices.Concat(fills, []keyFill{fillOfEarlierStamp("write_suggestions")}, liveRowSecurityKeyFills(fills))
}

// fillOfEarlierStamp takes the rows of name that got their keys from an earlier form of its stamp. The fill of the table
// passes over them, since they have keys, and the stamp gives them those of its last form on this write.
func fillOfEarlierStamp(name string) keyFill {
	return keyFill{table: name, progress: name + "_added_sources", run: func(ctx context.Context, tx pgx.Tx, first, past string) (changed int64, err error) {
		metadata, err := RowSecurityMetadataFor(RowSecurityClasses, name)
		if err != nil {
			return 0, err
		}
		key := pgx.Identifier{metadata.Columns[0].Name}.Sanitize()
		err = tx.QueryRow(ctx, `with changed as (
				update public.`+pgx.Identifier{name}.Sanitize()+` t set `+key+` = t.`+key+`
				where t.ctid >= $1::tid and t.ctid < $2::tid and `+rowSecurityExpectedKeyDifferenceSQL(metadata)+` returning 1
			) select count(*) from changed`, first, past).Scan(&changed)
		return changed, err
	}}
}

func (l RowSecurityList) keyFills() []keyFill {
	fills := []keyFill{{table: "agent_sessions", over: "events", statement: sessionsOfEvents, firstUses: newSessionsOfEvents}}
	fills = append(fills, keyFill{table: "agent_sessions", progress: "agent_sessions_projects", places: sessionsToPlace})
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
		later := func(source string) bool {
			return l.changeStamps(source, name) && slices.Contains(l.takesKeysFrom(source), name)
		}
		for _, parent := range table.edges() {
			if parent.Copy && parent.RepairedBy == "" && !later(parent.Table) {
				add(parent.Table)
			}
		}
		for _, parent := range table.edges() {
			if parent.RepairedBy == "" && !later(parent.Table) {
				add(parent.Table)
			}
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
	for _, name := range slices.Sorted(maps.Keys(l)) {
		if name != filledLast {
			add(name)
		}
	}
	add(filledLast)
	return fills
}

const filledLast = "graph_tuples"

const (
	keyFillBlocks             = int64(64)
	keyFillRows               = int64(64)
	keyFillPause              = time.Second
	keyFillProgressEvery      = time.Minute
	keyFillSettings           = `set local lock_timeout = '500ms'; set local statement_timeout = '5s'; set local plan_cache_mode = force_custom_plan`
	keyFillTransactionSetting = `select set_config('transaction_timeout',
		(greatest(1, floor(extract(epoch from current_setting('deadlock_timeout')::interval) * 500))::bigint)::text, true)`
	keyFillRoomToGrow  = `select clock_timestamp() - transaction_timestamp() < current_setting('transaction_timeout')::interval / 2`
	keyFillTable       = "dispatch.key_fill"
	keyFillLockSetting = `select set_config('lock_timeout',
		(greatest(1, floor(extract(epoch from current_setting('deadlock_timeout')::interval) * 250))::bigint)::text, true)`
	keyFillHeldTries = 60
	keyFillXidPoll   = 50 * time.Millisecond
)

var keyFillRanOut = []string{pgerrcode.QueryCanceled, pgerrcode.LockNotAvailable, "25P04"}

type heldRow int

func (h *heldRow) again(err error) bool {
	if !ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		return false
	}
	*h++
	return *h <= keyFillHeldTries
}

func keyFillTableSetting(table string) string {
	return "set local " + keyFillTable + " = '" + table + "'"
}

const sessionTitleWritersOfEvents = `
	with sources as materialized (
		select title.ctid as row_place, title.session_id, title.title, title.titled_at, source.actor
		from public.session_titles title
		cross join lateral (
			select event.actor
			from public.events event
			where event.actor->>'kind' = 'session' and event.actor->>'id' = title.session_id
				and event.created_at = title.titled_at
				and event.actor->'origin'->>'session_title' = title.title
			order by event.id
			limit 1
		) source
		where title.ctid >= $1::tid and title.ctid < $2::tid and title.writer_actor is null
	), changed as (
		update public.session_titles title set writer_actor = source.actor
		from sources source
		where title.ctid = source.row_place and title.writer_actor is null
			and title.session_id = source.session_id and title.title = source.title and title.titled_at = source.titled_at
		returning 1
	)
	select count(*) from changed
`

const keyFillMarkSeen = `select not exists (
	select from pg_snapshot_xip(pg_current_snapshot()) earlier(id)
	where earlier.id < $1::text::xid8 and not exists (
		select from (
			select backend_xid, datname from pg_stat_activity
			union all select transaction, database from pg_prepared_xacts
		) held(id, database) where held.id = earlier.id::xid and held.database <> current_database()))`

// FillKeys gives the rows stored before their table had key columns what they belong to.
// It commits batches of blocks, or parts of a block that does not fit, and records each batch's
// counts and completed blocks in key_fills. A later call repeats any partly filled block.
// A table is done after a walk over all its blocks finds no row left to fill.
func (s *Store) FillKeys(ctx context.Context, log *slog.Logger) error {
	return s.fillKeys(ctx, log, RowSecurityClasses, rowSecurityKeyFills())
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
	left, err := keyFillsLeft(ctx, s.Pool)
	return err == nil && len(left) == 0, err
}

// keyFillsLeft answers why the key fills are not done, in words for the operator, and nothing where they are.
func keyFillsLeft(ctx context.Context, q Queryer) ([]string, error) {
	keyFills := rowSecurityKeyFills()
	steps := make([]string, len(keyFills))
	for index, fill := range keyFills {
		steps[index] = fill.table
		if fill.progress != "" {
			steps[index] = fill.progress
		}
	}
	statement := `select array(select 'the key fill is paused'::text where not exists (select from key_fill_control where not paused))
		|| array(select 'the key fill of ' || step || ' has not ended' from unnest($1::text[]) with ordinality as named(step, place)
			where not exists (select from key_fills where table_name = step and done_at is not null) order by place)`
	for _, table := range RowSecurityOwedTables() {
		statement += ` || array(select ` + QuoteLiteral(table+" holds a row whose keys are still to be repaired") +
			`::text where exists (select from ` + pgx.Identifier{"public", table}.Sanitize() + `))`
	}
	var left []string
	if err := q.QueryRow(ctx, statement, steps).Scan(&left); err != nil {
		return nil, fmt.Errorf("read whether the key fills are done: %w", progressRowGone(ErrKeyFillsGone, err))
	}
	return left, nil
}

func (s *Store) fillKeys(ctx context.Context, log *slog.Logger, classes RowSecurityList, fills []keyFill) error {
	var failed []error
	held := map[string]bool{}
	for _, fill := range fills {
		if held[fill.table] {
			continue
		}
		err := s.fillTable(ctx, log, classes, fill)
		if err == nil {
			continue
		}
		failed = append(failed, fmt.Errorf("fill the keys of %s: %w", fill.table, err))
		if ctx.Err() != nil || errors.Is(err, ErrKeyFillsGone) || ReadSQLState(err).PgError() == nil {
			break
		}
		held[fill.table] = true
		classes.holdDependents(held)
		log.Error("dispatch: the key fill goes on without a table that it could not finish and the tables that take keys from it",
			"error", err, "table", fill.table, "left_out", slices.Sorted(maps.Keys(held)))
	}
	return errors.Join(failed...)
}

func (l RowSecurityList) changeStamps(source, name string) bool {
	return slices.ContainsFunc(l[source].Changes, func(changed RowSecurityParent) bool { return changed.Table == name })
}

func (l RowSecurityList) takesKeysFrom(name string) []string {
	var tables []string
	for _, edge := range l[name].edges() {
		tables = append(tables, edge.Table)
	}
	if l[name].Writer || l[name].Recipient != "" {
		tables = append(tables, "agent_sessions")
	}
	if name == "search_opened_hits" {
		tables = append(tables, "search_records")
	}
	return tables
}

func (l RowSecurityList) holdDependents(held map[string]bool) {
	for grown := true; grown; {
		grown = false
		for name := range l {
			if !held[name] && slices.ContainsFunc(l.takesKeysFrom(name), func(source string) bool { return held[source] }) {
				held[name], grown = true, true
			}
		}
	}
}

func (s *Store) fillTable(ctx context.Context, log *slog.Logger, classes RowSecurityList, fill keyFill) error {
	progress := fill.progress
	if progress == "" {
		progress = fill.table
	}
	if fill.over == "" {
		fill.over = fill.table
	}
	var follow followerStatements
	var followed bool
	if fill.statement == "" && fill.places == "" && fill.run == nil {
		var err error
		if follow, followed, err = classes.followers(fill.table); err != nil {
			return err
		}
		if fill.statement, err = classes.fillStatement(fill.table); err != nil {
			return err
		}
	}
	var changed []string
	var passed string
	placing := sessionPlacing{looked: map[string]bool{}}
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
	settings := "; " + keyFillTableSetting(fill.table)
	if fill.run != nil {
		// Under the setting a table's propagation leaves the table's own rows to fillFollowers, which such a step has none of.
		settings = ""
	}
	if err := s.walkBlocks(ctx, blockWalk{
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
			if fill.places != "" {
				var candidates []string
				err = tx.QueryRow(ctx, fill.places, first, past).Scan(&candidates)
				return placing.take(candidates), err
			}
			if fill.run != nil {
				return fill.run(ctx, tx, first, past)
			}
			if !followed {
				err = tx.QueryRow(ctx, fill.statement, first, past).Scan(&stale)
				return stale, err
			}
			passed = past
			err = tx.QueryRow(ctx, follow.walk, first, past).Scan(&stale, &changed)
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
				log.Info("dispatch: key fill", "table", fill.table, "step", progress, "rows", reached.filled, "block", reached.next, "done", reached.done)
			}
			return nil
		},
		after: func(ctx context.Context) error {
			if fill.places != "" {
				return placing.place(ctx, s, fill.around)
			}
			reached := changed
			changed = nil
			return s.fillFollowers(ctx, fill, progress, follow, reached, passed)
		},
		settings: settings,
	}); err != nil {
		return err
	}
	if fill.places != "" {
		s.logSessionsWithoutProject(ctx, log)
	}
	return nil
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
			err = s.Pool.QueryRow(ctx, keyFillMarkSeen, own).Scan(&ended)
			return ended, err
		})
		if err != nil || ended {
			return false, err
		}
		if err := s.clk().Sleep(ctx, keyFillXidPoll); err != nil {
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
	first        string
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

type blockWalk struct {
	over      string
	peek      func(context.Context, pgx.Tx) (blockPlace, error)
	prepare   func(ctx context.Context, tx pgx.Tx, first, past string) error
	around    aroundBatch
	load      func(context.Context, pgx.Tx) (blockPlace, error)
	run       func(ctx context.Context, tx pgx.Tx, first, past string) (int64, error)
	save      func(context.Context, pgx.Tx, blockPlace) error
	committed func(blockPlace)
	after     func(context.Context) error
	settings  string
}

func (s *Store) walkBlocks(ctx context.Context, walk blockWalk) error {
	step, held := blockStep{blocks: keyFillBlocks}, heldRow(0)
	for {
		done, err := s.walkAttempt(ctx, walk, &step)
		if err == nil && walk.after != nil {
			if err := walk.after(ctx); err != nil {
				return err
			}
		}
		switch {
		case err == nil && done:
			return nil
		case err == nil:
			held = 0
		case ctx.Err() != nil:
			return ctx.Err()
		case errors.Is(err, errKeyFillFirstUseHeld):
			if err := s.clk().Sleep(ctx, keyFillPause); err != nil {
				return err
			}
		case ReadSQLState(err).Is(keyFillRanOut...):
			if !step.shrink() && !held.again(err) {
				return unfinishedRow(walk.over, s.rowAt(ctx, walk.over, step.first), err)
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
	if _, err := tx.Exec(ctx, keyFillSettings+walk.settings); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `set local transaction_timeout = 0`); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, keyFillLockSetting); err != nil {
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
	if walk.prepare == nil {
		span, err = step.span(ctx, tx, walk.over, place)
		if err != nil {
			return false, err
		}
	}
	if blocks > 0 || !leaf {
		step.first = span.first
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
