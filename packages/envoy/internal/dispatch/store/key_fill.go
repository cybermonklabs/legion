package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/poolguard"
)

// ErrKeyFillsGone is key_fills or key_fill_control not being there to read, which no later try mends.
var ErrKeyFillsGone = errors.New("the key fill cannot read its progress or its pause")

type keyFill struct {
	table     string
	over      string
	statement string
	// rows selects the rows whose keys the walk compares, where the fill of the table passes over them.
	rows      string
	progress  string
	firstUses string
	places    string
	// unsourced is the condition over row t that its key_fills row counts in unsourced. Empty counts nothing.
	unsourced string
	around    aroundBatch
	// last says that the fill waits while any table is left out, because it takes keys from the rows of another.
	last bool
}

var errKeyFillFirstUseHeld = errors.New("a session's first use holds a key needed by the fill, or another batch moved its progress")

func rowSecurityKeyFills() []keyFill {
	fills := RowSecurityClasses.keyFills()
	// The rows that wait for the walk of their source rule stay without it until then, and the graph's tuples take days.
	tuples := len(fills) - 1
	return slices.Concat(fills[:tuples], sourceRuleKeyFills(fills), fills[tuples:],
		[]keyFill{{table: "write_suggestions", progress: "write_suggestions_nodes", rows: suggestionsOfNodes, last: true}})
}

// suggestionsOfNodes selects the suggestions of graph nodes. The first stamps of the table were installed before a node had
// keys, so a suggestion from then holds complete keys without those of its node, and the fill of its table passes over it.
const suggestionsOfNodes = `select t.ctid as row_place, t.* from public.write_suggestions t
	where exists (select from public.graph_nodes p
		where p.kind = case t.suggested_kind when 'lens_block' then 'block' else t.suggested_kind end and p.id = t.suggested_id)`

// statementOf writes only the rows whose keys change: a walk that writes a row each time never ends.
func (l RowSecurityList) statementOf(fill keyFill) (string, error) {
	switch {
	case fill.statement != "":
		return fill.statement, nil
	case fill.rows != "":
		return l.keyStatement(fill.table, fill.rows, false)
	}
	return l.fillStatement(fill.table)
}

func (l RowSecurityList) keyFills() []keyFill {
	fills := []keyFill{{table: "agent_sessions", over: "events", statement: sessionsOfEvents, firstUses: newSessionsOfEvents}}
	fills = append(fills, keyFill{table: "agent_sessions", progress: "agent_sessions_projects", places: sessionsToPlace})
	fills = append(fills, keyFill{table: "agent_sessions", progress: "agent_sessions_keys"})
	fills = append(fills, keyFill{table: "session_titles", progress: "session_titles_writer", statement: sessionTitleWritersOfEvents})
	// A new item stamps every event that names it, unless the fill of the events has not begun.
	fills = append(fills, repositoryItemKeyFills()...)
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
			if parent.Copy && !later(parent.Table) {
				add(parent.Table)
			}
		}
		for _, parent := range table.edges() {
			if !later(parent.Table) {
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
		if slices.Contains(sourcedLinks, name) {
			fill.unsourced = table.keepsOwnMarker()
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

// sourcedLinks are the links that hold a marker of their own while their source is not found.
var sourcedLinks = []string{"graph_tuples", "priority_tuples", "refs"}

const (
	keyFillBlocks             = int64(64)
	keyFillRows               = int64(64)
	keyFillPause              = time.Second
	keyFillProgressEvery      = time.Minute
	keyFillSettings           = `set local lock_timeout = '500ms'; set local statement_timeout = '5s'; set local plan_cache_mode = force_custom_plan`
	keyFillTransactionSetting = `select set_config('transaction_timeout',
		(greatest(1, floor(extract(epoch from current_setting('deadlock_timeout')::interval) * 500))::bigint)::text, true),
		set_config('dispatch.key_fill_bounded', clock_timestamp()::text, true)`
	// keyFillBounded is the time since transaction_timeout was set, which is when PostgreSQL starts to count it. The plan of
	// a batch is made before that.
	keyFillBounded = `(clock_timestamp() - coalesce(nullif(current_setting('dispatch.key_fill_bounded', true), '')::timestamptz,
		transaction_timestamp()))`
	keyFillStatement   = "dispatch_key_fill"
	keyFillRoomToGrow  = `select ` + keyFillBounded + ` < current_setting('transaction_timeout')::interval / 2`
	keyFillTable       = "dispatch.key_fill"
	keyFillLockSetting = `select set_config('lock_timeout',
		(greatest(1, floor(extract(epoch from current_setting('deadlock_timeout')::interval) * 250))::bigint)::text, true)`
	keyFillHeldTries = 60
	keyFillXidPoll   = 50 * time.Millisecond
	keyFillRowTries  = 8
	// The server cancels the next statement within nine tenths of what the transaction has left. Under 10 ms it sets
	// nothing, so that the limit never rounds to 0, which is no limit.
	keyFillStatementSetting = `select case when remaining >= 10
		then set_config('statement_timeout', floor(remaining * 0.9)::bigint::text, true) is not null else false end
		from (select 1000 * extract(epoch from current_setting('transaction_timeout')::interval - ` + keyFillBounded + `) as remaining) held`
)

var keyFillRanOut = []string{pgerrcode.QueryCanceled, pgerrcode.LockNotAvailable, "25P04"}

// errKeyFillOutOfTime ends a try before a statement that its transaction has no time for. It has the state of the
// cancellation that would end that statement, since each reader of a run-out does the same after either.
var errKeyFillOutOfTime error = &pgconn.PgError{Severity: "ERROR", Code: pgerrcode.QueryCanceled,
	Message: "the fill's transaction has no time left for its next statement"}

// boundStatement has the server cancel the next statement of tx before transaction_timeout ends the transaction. That
// timeout closes the connection, so each later try would read the catalog and compile its triggers anew, and on a slow
// server none would finish. A cancelled statement leaves the connection, with what it has read, to the next try.
func boundStatement(ctx context.Context, tx pgx.Tx) error {
	var bounded bool
	if err := tx.QueryRow(ctx, keyFillStatementSetting).Scan(&bounded); err != nil {
		return err
	}
	if !bounded {
		return errKeyFillOutOfTime
	}
	return nil
}

// ranOutOfTime is whether err ended a try that took too long. A row that another transaction holds ends one with its
// lock's error, and a caller that left ends one for good.
func ranOutOfTime(ctx context.Context, err error) bool {
	return ctx.Err() == nil && ReadSQLState(err).Is(pgerrcode.QueryCanceled, "25P04")
}

// prepareBounded prepares statement and then bounds its run. On a new connection the server reads the catalog to parse a
// long statement, which can take the whole limit on a slow server, so the preparation has a bound of its own.
func prepareBounded(ctx context.Context, tx pgx.Tx, statement string) error {
	if err := boundStatement(ctx, tx); err != nil {
		return err
	}
	if _, err := tx.Prepare(ctx, statement, statement); err != nil {
		return err
	}
	return boundStatement(ctx, tx)
}

type rowTries struct{ held, ranOut int }

// again counts a failed try of one row and says whether to try the row once more in this pass.
func (tries *rowTries) again(err error) bool {
	if ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		tries.held++
		return tries.held <= keyFillHeldTries
	}
	tries.ranOut++
	return tries.ranOut < keyFillRowTries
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
	if err := s.SettleItemClaimMarks(ctx, ""); err != nil {
		return err
	}
	if err := s.fillKeys(ctx, log, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
		return err
	}
	if err := s.SettleItemClaimMarks(ctx, ""); err != nil {
		return err
	}
	_, err := s.SettleLandedCommits(ctx)
	return err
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
		if held[fill.table] || fill.last && len(held) != 0 {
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
	if fill.statement == "" && fill.places == "" {
		var err error
		if follow, followed, err = classes.followers(fill.table); err != nil {
			return err
		}
		if fill.statement, err = classes.statementOf(fill); err != nil {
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
	var unsourced func(ctx context.Context, tx pgx.Tx, first, past string) (int64, error)
	if fill.unsourced != "" {
		count := `select count(*) from ` + pgx.Identifier{"public", fill.over}.Sanitize() + ` t
			where t.ctid >= $1::tid and t.ctid < $2::tid and (` + fill.unsourced + `)`
		unsourced = func(ctx context.Context, tx pgx.Tx, first, past string) (found int64, err error) {
			err = tx.QueryRow(ctx, count, first, past).Scan(&found)
			return found, err
		}
	}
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
	statement := cmp.Or(fill.statement, fill.places)
	if followed {
		statement = follow.walk
	}
	if err := s.walkBlocks(ctx, blockWalk{
		over:      fill.over,
		peek:      peek,
		prepare:   prepare,
		around:    fill.around,
		statement: statement,
		load: func(ctx context.Context, tx pgx.Tx) (place blockPlace, err error) {
			err = tx.QueryRow(ctx, `select next_block, stale, done_at is not null, filled, coalesce(unsourced, 0) from key_fills where table_name = $1 for update`, progress).
				Scan(&place.next, &place.stale, &place.done, &place.filled, &place.unsourced)
			return place, progressRowGone(ErrKeyFillsGone, err)
		},
		run: func(ctx context.Context, tx pgx.Tx, first, past string) (stale int64, err error) {
			if fill.places != "" {
				var candidates []string
				err = tx.QueryRow(ctx, keyFillStatement, first, past).Scan(&candidates)
				return placing.take(candidates), err
			}
			if !followed {
				err = tx.QueryRow(ctx, keyFillStatement, first, past).Scan(&stale)
				return stale, err
			}
			passed = past
			err = tx.QueryRow(ctx, keyFillStatement, first, past).Scan(&stale, &changed)
			return stale, err
		},
		unsourced: unsourced,
		save: func(ctx context.Context, tx pgx.Tx, reached blockPlace) error {
			var counted *int64
			if unsourced != nil {
				counted = &reached.unsourced
			}
			if _, err := tx.Exec(ctx, `
				update key_fills set next_block = $2, stale = $3, filled = $4, done_at = case when $5 then now() end, unsourced = $6 where table_name = $1`,
				progress, reached.next, reached.stale, reached.filled, reached.done, counted); err != nil {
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
		settings: "; " + keyFillTableSetting(fill.table),
		committed: func(reached blockPlace) {
			if reached.done && unsourced != nil {
				log.Info("dispatch: the key fill leaves links without their source", "table", fill.table, "links", reached.unsourced)
			}
		},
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
		var finished bool
		if err := s.Pool.QueryRow(ctx, `select exists (select from key_fills where table_name = $1 and started_at is not null)
			and exists (select from key_fills where table_name = $2 and done_at is not null)`, fill.table, progress).Scan(&finished); err != nil {
			return false, progressRowGone(ErrKeyFillsGone, err)
		}
		if finished {
			return true, nil
		}
		if _, err := s.Pool.Exec(ctx, `insert into key_fills (table_name, started_at) select distinct name, now() from unnest(array[$1, $2]::text[]) name
			on conflict (table_name) do update set started_at = excluded.started_at where key_fills.started_at is null`, fill.table, progress); err != nil {
			return false, progressRowGone(ErrKeyFillsGone, err)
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
	next, stale, filled, unsourced int64
	done                           bool
}

type blockStep struct {
	blocks, rows int64
	place        blockPlace
	row          int64
	first        string
	ran          time.Duration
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
	over    string
	peek    func(context.Context, pgx.Tx) (blockPlace, error)
	prepare func(ctx context.Context, tx pgx.Tx, first, past string) error
	around  aroundBatch
	load    func(context.Context, pgx.Tx) (blockPlace, error)
	// statement is what run runs under the name keyFillStatement. A run without one sends its own statements, and they are
	// planned inside the bound.
	statement string
	run       func(ctx context.Context, tx pgx.Tx, first, past string) (int64, error)
	unsourced func(ctx context.Context, tx pgx.Tx, first, past string) (int64, error)
	save      func(context.Context, pgx.Tx, blockPlace) error
	committed func(blockPlace)
	after     func(context.Context) error
	settings  string
}

// plan makes the plan that each run on the connection uses, by a run over no row. PostgreSQL drops a kept plan where
// ANALYZE or a change of the schema has made it old, and this run then makes the new one. A source that grows without an
// ANALYZE leaves the old one, so a batch that runs out of time drops the statement.
func (walk blockWalk) plan(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `set local plan_cache_mode = force_generic_plan`); err != nil {
		return err
	}
	kept := tx.Conn().PgConn().CustomData()
	if kept[keyFillStatement] != walk.statement {
		if err := dropFillStatement(ctx, tx.Conn()); err != nil {
			return err
		}
	}
	// The connection answers for a statement that it holds already without asking the server.
	if _, err := tx.Prepare(ctx, keyFillStatement, walk.statement); err != nil {
		return err
	}
	kept[keyFillStatement] = walk.statement
	_, err := walk.run(ctx, tx, "(0,0)", "(0,0)")
	return err
}

func dropFillStatement(ctx context.Context, conn *pgx.Conn) error {
	kept := conn.PgConn().CustomData()
	if kept[keyFillStatement] == nil {
		return nil
	}
	delete(kept, keyFillStatement)
	return conn.Deallocate(ctx, keyFillStatement)
}

// dropFillStatements drops what a walk leaves on the connections of the pool. The batches of one walk can run on several.
func (s *Store) dropFillStatements(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	for _, conn := range s.Pool.AcquireAllIdle(ctx) {
		_ = dropFillStatement(ctx, conn.Conn())
		conn.Release()
	}
}

func (s *Store) walkBlocks(ctx context.Context, walk blockWalk) error {
	defer s.dropFillStatements(ctx)
	step, tries := blockStep{blocks: keyFillBlocks}, rowTries{}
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
			tries = rowTries{}
		case ctx.Err() != nil:
			return ctx.Err()
		case errors.Is(err, errKeyFillFirstUseHeld):
			if err := s.clk().Sleep(ctx, keyFillPause); err != nil {
				return err
			}
		case ReadSQLState(err).Is(keyFillRanOut...):
			if !step.shrink() && !tries.again(err) {
				return unfinishedRow(walk.over, s.rowAt(ctx, walk.over, step.first), step.ran, err)
			}
			if err := s.clk().Sleep(ctx, keyFillPause); err != nil {
				return err
			}
		default:
			return err
		}
	}
}

func (s *Store) walkBatch(ctx context.Context, walk blockWalk, step *blockStep) (_ bool, err error) {
	began := time.Now()
	defer func() { step.ran = time.Since(began) }()
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	defer func() {
		if ranOutOfTime(ctx, err) {
			_ = dropFillStatement(ctx, tx.Conn())
		}
	}()
	if _, err := tx.Exec(ctx, keyFillSettings+walk.settings); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `set local transaction_timeout = 0`); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, keyFillLockSetting); err != nil {
		return false, err
	}
	var blocks int64
	var leaf bool
	if err := tx.QueryRow(ctx, `select pg_relation_size(c.oid) / current_setting('block_size')::bigint,
		c.relkind = 'r' and not exists (select from pg_inherits i where i.inhparent = c.oid)
		from pg_class c where c.oid = ('public.' || $1)::regclass`, walk.over).Scan(&blocks, &leaf); err != nil {
		return false, err
	}
	if walk.statement != "" && (blocks > 0 || !leaf) {
		// To plan the statement of a table with many sources can take longer than the bound allows for a batch of any
		// size. It locks no row, and the bound is there for the locks.
		if err := walk.plan(ctx, tx); err != nil {
			return false, err
		}
	}
	if _, err := tx.Exec(ctx, keyFillTransactionSetting); err != nil {
		return false, err
	}
	if err := boundStatement(ctx, tx); err != nil {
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
	if walk.prepare == nil {
		span, err = step.span(ctx, tx, walk.over, place)
		if err != nil {
			return false, err
		}
	}
	if blocks > 0 || !leaf {
		step.first = span.first
		if err := boundStatement(ctx, tx); err != nil {
			return false, err
		}
		stale, err := walk.run(ctx, tx, span.first, span.past)
		if err != nil {
			return false, err
		}
		place.stale += stale
		place.filled += stale
		// A process that stops inside a block takes that block again, so a block is counted once it is whole.
		if walk.unsourced != nil && span.row == 0 {
			if err := boundStatement(ctx, tx); err != nil {
				return false, err
			}
			found, err := walk.unsourced(ctx, tx, fmt.Sprintf("(%d,0)", place.next), span.past)
			if err != nil {
				return false, err
			}
			place.unsourced += found
		}
	}
	place.next = span.next
	if span.row == 0 && place.next >= blocks {
		done := place.stale == 0
		if !done {
			place.unsourced = 0
		}
		place = blockPlace{filled: place.filled, unsourced: place.unsourced, done: done}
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
