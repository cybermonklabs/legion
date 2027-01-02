package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/poolguard"
)

// ErrKeyFillsGone is key_fills or key_fill_control not being there to read, which no later try mends.
var ErrKeyFillsGone = errors.New("the key fill cannot read its progress or its pause")

// keyFill is a step of the fill. Where it runs a statement of its own, the count of the keys has to know which rows that
// would still change: picks is the beginning of the statement, which names them in picked, or compared says that the count
// finds each of them by itself, because their keys are not those of KeysOwedSQL or RowSecurityStoredKeys. restamps says that
// a row's stamp gives what the step adds, once the row has lost its keys (KeyRepair).
type keyFill struct {
	table         string
	over          string
	picks, picked string
	compared      bool
	restamps      bool
	statement     string
	progress      string
	firstUses     string
	places        string
	unsourced     string
	counts        []string
	around        aroundBatch
	rowLimit      time.Duration
	afterMarks    bool
	turn          string
	writes        []string
	render        func(RowSecurityList) (string, error)
	waitsFor      func(*Store, context.Context) (string, error)
}

var errKeyFillFirstUseHeld = errors.New("a session's first use holds a key needed by the fill, or another batch moved its progress")

var errSessionTupleMarkLeft = errors.New("a session tuple mark is left")

func rowSecurityKeyFills() []keyFill { return RowSecurityClasses.keyFills() }

func (l RowSecurityList) keyFills() []keyFill {
	fills := []keyFill{{table: "agent_sessions", over: "events", picks: staleSessionsOfEvents, picked: "stale", statement: sessionsOfEvents, firstUses: newSessionsOfEvents}}
	fills = append(fills, keyFill{table: "agent_sessions", progress: "agent_sessions_projects", places: sessionsToPlace})
	fills = append(fills, keyFill{table: "agent_sessions", progress: "agent_sessions_keys"})
	fills = append(fills, keyFill{table: "session_titles", progress: "session_titles_writer", picks: titlesWithoutWriter, picked: "sources", statement: sessionTitleWritersOfEvents, writes: []string{"writer_actor"}})
	seen := map[string]bool{"agent_sessions": true}
	var add func(string)
	add = func(name string) {
		table, found := l[name]
		if !found || seen[name] || !table.installed() || table.Leaving != "" {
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
		for _, source := range l.takesKeysFrom(name) {
			if !later(source) {
				add(source)
			}
		}
		if receipt, written := errorReceipts[name]; written {
			fills = append(fills, receipt.authorsIn(name))
		}
		if name == "definitions" {
			fills = append(fills, keyFill{table: name, progress: "definitions_answer_author", picks: answersWithoutProject, picked: "owed", restamps: true, statement: projectsOfAnswers})
		}
		if name == "events" && l.judgesReplyPreviews() {
			fills = append(fills, l.replyPreviews())
		}
		fill := keyFill{table: name, rowLimit: table.FillRowLimit, unsourced: l.unsourcedRow(name)}
		if len(table.CustomKeyColumns) != 0 {
			fill.compared, fill.statement = true, `with changed as (
				update public.`+name+` set maker_key = maker_key
				where ctid >= $1::tid and ctid < $2::tid and (maker_key is null or filter_project_keys is null) returning 1
			) select count(*), count(*), 0 from changed`
		}
		fills = append(fills, fill)
		if receipt, written := errorReceipts[name]; written {
			fills = append(fills, receipt.projectsFrom(name))
		}
		if step, found := l.directPostStep(name); found {
			fills = append(fills, step)
		}
	}
	for _, name := range []string{"artifact_versions", "artifacts", "asks", "ask_followers", "comments", "messages", "broadcasts", "check_results", "check_result_retractions", "handoffs", "definitions", "going_requests", "going_runs", "going_plans", "going_plan_rows", "going_request_posts", "going_request_sources", "going_events", "going_run_steps", "going_run_events", "comment_deliveries", "message_deliveries", "events"} {
		add(name)
	}
	for _, name := range slices.Sorted(maps.Keys(l)) {
		if name != filledLast {
			add(name)
		}
	}
	if l.holdDirectPosts() {
		fills = append(fills, l.directPostsStep())
	}
	add(filledLast)
	l.countAfterTheLastSource(fills)
	return fills
}

func (l RowSecurityList) countAfterTheLastSource(fills []keyFill) {
	place := map[string]int{}
	for index, fill := range fills {
		if _, found := place[fill.table]; !found || fill.unsourced != "" {
			place[fill.table] = index
		}
	}
	for index := range fills {
		name := fills[index].table
		if fills[index].unsourced == "" || place[name] != index {
			continue
		}
		last := index
		for _, source := range l[name].edges() {
			last = max(last, place[source.Table])
		}
		if last != index {
			fills[index].unsourced = ""
			fills[last].counts = append(fills[last].counts, name)
		}
	}
}

const filledLast = "graph_tuples"

const (
	keyFillBlocks             = int64(64)
	keyFillRows               = int64(64)
	keyFillPause              = time.Second
	keyFillProgressEvery      = time.Minute
	keyFillSameWalks          = 3
	keyFillSettings           = `set local lock_timeout = '500ms'; set local statement_timeout = '5s'; set local plan_cache_mode = force_custom_plan`
	keyFillTransactionSetting = `select set_config('transaction_timeout',
		(greatest(1, floor(extract(epoch from current_setting('deadlock_timeout')::interval) * 500))::bigint)::text, true)`
	keyFillRowTransactionSetting = `select set_config('transaction_timeout', $1, true)`
	keyFillRoomToGrow            = `select clock_timestamp() - transaction_timestamp() < current_setting('transaction_timeout')::interval / 3`
	keyFillLockSetting           = `select set_config('lock_timeout',
		(greatest(1, floor(extract(epoch from current_setting('deadlock_timeout')::interval) * 250))::bigint)::text, true)`
	keyFillHeldTries        = 60
	keyFillXidPoll          = 50 * time.Millisecond
	keyFillRowTries         = 8
	keyFillStatementSetting = `select case when remaining >= 10
		then set_config('statement_timeout', floor(remaining * 0.9)::bigint::text, true) is not null
			and (lock_limit <= remaining * 0.8 or set_config('lock_timeout', ceil(remaining * 0.6)::bigint::text, true) is not null)
		else false end
		from (select 1000 * extract(epoch from current_setting('transaction_timeout')::interval
			- (clock_timestamp() - transaction_timestamp())) as remaining,
			1000 * extract(epoch from current_setting('lock_timeout')::interval) as lock_limit) held`
)

var keyFillRanOut = []string{pgerrcode.QueryCanceled, pgerrcode.LockNotAvailable, TransactionTimeout}

var errKeyFillOutOfTime error = &pgconn.PgError{Severity: "ERROR", Code: pgerrcode.QueryCanceled,
	Message: "the fill's transaction has no time left for its next statement"}

// boundStatement gives the next statement what the transaction has left, and a wait for a lock less than that. PostgreSQL
// would else end the wait by the statement's limit, and a row that another transaction holds would count as one that is
// too slow, which has fewer tries (rowTries).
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

func ranOutOfTime(ctx context.Context, err error) bool {
	return ctx.Err() == nil && ReadSQLState(err).Is(pgerrcode.QueryCanceled, TransactionTimeout)
}

func prepareBounded(ctx context.Context, tx pgx.Tx, statement string) error {
	if err := boundStatement(ctx, tx); err != nil {
		return err
	}
	if _, err := pgxConnOf(tx).Prepare(ctx, statement, statement); err != nil {
		return err
	}
	return boundStatement(ctx, tx)
}

type rowTries struct{ held, ranOut int }

func (tries *rowTries) again(err error) bool {
	if ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		tries.held++
		return tries.held <= keyFillHeldTries
	}
	tries.ranOut++
	return tries.ranOut < keyFillRowTries
}

func (s *Store) fillBriefly(ctx context.Context, guard *keyFillGuard, fill func(pgx.Tx) error) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, keyFillSettings+`; set local transaction_timeout = 0; `+keyFillLockSetting+`; `+keyFillTransactionSetting); err != nil {
		return err
	}
	if err := boundStatement(ctx, tx); err != nil {
		return err
	}
	if err := guard.begin(ctx, tx); err != nil {
		return err
	}
	if err := fill(tx); err != nil {
		return err
	}
	if err := guard.end(ctx, tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func keyFillTableSetting(table string) string {
	return "set local " + keyFillTable + " = '" + table + "'"
}

const titlesWithoutWriter = `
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
	)`

const sessionTitleWritersOfEvents = titlesWithoutWriter + `, changed as (
		update public.session_titles title set writer_actor = source.actor
		from sources source
		where title.ctid = source.row_place and title.writer_actor is null
			and title.session_id = source.session_id and title.title = source.title and title.titled_at = source.titled_at
		returning 1
	)
	select count(*), count(*), 0 from changed
`

const answersWithoutProject = `
	with owed as materialized (
		select definition.ctid as row_place, held.project_key as project
		from public.definitions definition
		join public.agent_sessions held on held.id = definition.writer and held.placed_by_broker
		where definition.ctid >= $1::tid and definition.ctid < $2::tid
			and definition.agent_answer is not null and definition.copied_project_keys is not null
			and held.project_key is not null and not definition.copied_project_keys @> array[held.project_key]
	)`

// projectsOfAnswers gives a definition whose keys are whole the project of the agent that answered it. The step of
// definitions passes over such a row, which lacks that project where the answer came before the agent's use was recorded.
const projectsOfAnswers = answersWithoutProject + `, changed as (
		update public.definitions definition set copied_project_keys = definition.copied_project_keys || owed.project
		from owed
		where definition.ctid = owed.row_place
		returning 1
	)
	select (select count(*) from owed), (select count(*) from changed), 0
`

// errorReceipt says which events hold the errors of a table's attempts. An attempt that began as one of a message has its
// events under that name.
type errorReceipt struct {
	events []string
	post   string
}

var errorReceipts = map[string]errorReceipt{
	"comment_deliveries": {events: []string{"comment.delivery", "message.delivery"}, post: "comment_id"},
	"message_deliveries": {events: []string{"message.delivery"}, post: "message_id"},
}

func (r errorReceipt) of(delivery, event string) string {
	return r.ofAttempt(delivery, event) + " and " + event + ".payload ->> 'error' = " + delivery + ".error"
}

// ofAttempt joins the receipts of an attempt. A message's receipt is of the attempt at the message's own target alone: the
// first ones name no target, and the same comment can have an attempt of that number at another.
func (r errorReceipt) ofAttempt(delivery, event string) string {
	on := event + ".type in (" + QuoteLiterals(r.events) + ") and coalesce(" + event + ".payload ->> 'comment_id', " + event + ".payload ->> 'message_id') = " + delivery + "." + r.post + "::text" +
		" and " + event + ".payload ->> 'attempt' = " + delivery + ".attempt::text"
	if r.post == "comment_id" {
		on += " and case " + event + ".type when 'comment.delivery' then " + event + ".payload ->> 'target' = " + delivery + ".target" +
			" else exists (select from public.messages moved where moved.id = " + delivery + ".comment_id and moved.target = " + delivery + ".target) end"
	}
	return on
}

// authorsIn names the author of a delivery's error, and gives the delivery the projects of whoever wrote an error of the
// attempt: a receipt in events keeps such a text after a later state cleared or replaced it, and takes its projects from
// the delivery.
func (r errorReceipt) authorsIn(table string) keyFill {
	const unnamed = `delivery.error is not null and delivery.error_author is null`
	picks := `
	with named as materialized (
		select delivery.ctid as row_place, delivery.error, receipt.actor, texts.projects
		from public.` + table + ` delivery
		left join lateral (
			select event.actor
			from public.events event
			where ` + r.of("delivery", "event") + `
			order by event.id desc
			limit 1
		) receipt on true
		cross join lateral (
			select coalesce(array_agg(distinct placed.project), '{}') as projects
			from public.events event
			cross join lateral (
				select p.key as project from public.projects p where p.key = event.actor ->> 'project'
				union all
				select held.project_key from public.agent_sessions held
				where event.actor ->> 'kind' = 'session' and held.id = event.actor ->> 'id' and held.placed_by_broker
					and not exists (select from public.projects p where p.key = event.actor ->> 'project')
			) placed
			where ` + r.ofAttempt("delivery", "event") + ` and event.payload ->> 'error' is not null and placed.project is not null
		) texts
		where delivery.ctid >= $1::tid and delivery.ctid < $2::tid
			and (` + unnamed + ` and (receipt.actor is not null or array_position(delivery.copied_project_keys, '` + EveryProjectTarget + `') is null)
				or not texts.projects <@ coalesce(delivery.copied_project_keys, '{}'))
			and ` + plannedAsFewRows("delivery") + `
	)`
	return keyFill{table: table, progress: errorAuthorStepOf(table), picks: picks, picked: "named", writes: []string{"error_author"},
		unsourced: "t.error is not null and t.error_author is null", statement: picks + `, changed as (
		update public.` + table + ` delivery set error_author = case when ` + unnamed + ` then named.actor else delivery.error_author end,
			copied_project_keys = array(select distinct project from unnest(delivery.copied_project_keys || named.projects
				|| case when ` + unnamed + ` and named.actor is null then array['` + EveryProjectTarget + `'] end) project)
		from named
		where delivery.ctid = named.row_place and delivery.error is not distinct from named.error
		returning 1
	)
	select (select count(*) from named), (select count(*) from changed), 0
`}
}

// projectsFrom gives a receipt that holds an error's text the projects of its delivery. The step of events passes over a
// receipt with its keys, and a server from before error_author wrote such a one without the project of the error's author.
// A mark for a missing source stays with the delivery, which loses it once the source is there.
func (r errorReceipt) projectsFrom(table string) keyFill {
	picks := `
	with owed as materialized (
		select event.ctid as row_place, event.id, array_remove(delivery.target_project_keys, '` + NobodyTarget + `') as projects
		from public.` + table + ` delivery
		join public.events event on ` + r.ofAttempt("delivery", "event") + `
		where delivery.ctid >= $1::tid and delivery.ctid < $2::tid
			and event.payload ->> 'error' is not null
			and not array_remove(delivery.target_project_keys, '` + NobodyTarget + `') <@ event.copied_project_keys
			and ` + plannedAsFewRows("delivery") + `
	)`
	return keyFill{table: "events", over: table, progress: errorReceiptsStep(table), picks: picks, picked: "owed", statement: picks + `, changed as (
		update public.events event set copied_project_keys = array(select distinct project from unnest(event.copied_project_keys || owed.projects) project)
		from owed
		where event.ctid = owed.row_place and event.id = owed.id
		returning 1
	)
	select (select count(*) from owed), (select count(*) from changed), 0
`}
}

const keyFillMarkSeen = `select not exists (
	select from pg_snapshot_xip(pg_current_snapshot()) earlier(id)
	where earlier.id < $1::text::xid8 and not exists (
		select from (
			select backend_xid, datname from pg_stat_activity
			union all select transaction, database from pg_prepared_xacts
		) held(id, database) where held.id = earlier.id::xid and held.database <> current_database()))`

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

// KeyFillStepsEnded says whether every step of the key fill that this release knows has its done_at.
func (s *Store) KeyFillStepsEnded(ctx context.Context) (ended bool, err error) {
	if err := s.Pool.QueryRow(ctx, `select not exists (select `+fromKeyFillStepsLeft+`)`, keyFillSteps()).Scan(&ended); err != nil {
		return false, fmt.Errorf("read whether the key fill's steps have ended: %w", ProgressRowGone(ErrKeyFillsGone, err))
	}
	return ended, nil
}

// KeyFillsDone says whether every key fill has its done_at, a step that only another release knows included, the fill is not paused,
// and no class-declared stored-key repair mark remains. A watch that has ended does not count as a pause here, because
// whoever watches the fill leaves once it is done. A session tuple mark is such a mark, so the answer can go from true back
// to false: a session that names more than 200 tuples gets a mark each time its keys change, also long after the fill.
//
// It says that the walks have ended, not that every row has its keys: a row that names a source which nothing knows yet
// stays without keys, and key_fills.unsourced counts it. The checks of the stored keys that a later release adds are the
// proof, once they are validated.
func (s *Store) KeyFillsDone(ctx context.Context) (bool, error) {
	left, err := keyFillsLeft(ctx, s.Pool)
	return err == nil && len(left) == 0, err
}

func keyFillSteps() []string {
	keyFills := rowSecurityKeyFills()
	steps := make([]string, len(keyFills))
	for index, fill := range keyFills {
		steps[index] = fill.table
		if fill.progress != "" {
			steps[index] = fill.progress
		}
	}
	return steps
}

func keyFillStepsOver(tables []string) []string {
	var steps []string
	for _, fill := range rowSecurityKeyFills() {
		if slices.Contains(tables, fill.table) {
			steps = append(steps, cmp.Or(fill.progress, fill.table))
		}
	}
	return steps
}

func endKeyFillStep(step string) string {
	return `insert into public.key_fills as fill (table_name, started_at, done_at, unsourced) values (` + QuoteLiteral(step) + `, now(), now(), 0)
		on conflict (table_name) do update set started_at = coalesce(fill.started_at, now()), done_at = coalesce(fill.done_at, now()),
			next_block = 0, stale = 0, unsourced = 0`
}

// endStepsOfLeavingTables ends each row of key_fills that a restore opened again although no step walks its table any more:
// the table left the key fill, or its name is a view now. It also takes the rows of such a table out of waits_for, because no
// batch walks over them again.
func (s *Store) endStepsOfLeavingTables(ctx context.Context, classes RowSecurityList) error {
	var leaving []string
	for name, table := range classes {
		if table.Leaving != "" || table.View {
			leaving = append(leaving, name)
		}
	}
	if len(leaving) == 0 {
		return nil
	}
	if _, err := s.Pool.Exec(ctx, `update key_fills set started_at = coalesce(started_at, now()), done_at = now(), next_block = 0, stale = 0, unsourced = 0
		where table_name = any($1::text[]) and done_at is null`, leaving); err != nil {
		return fmt.Errorf("end the key fill of the tables that left it: %w", ProgressRowGone(ErrKeyFillsGone, err))
	}
	const ofLeaving = `exists (select from unnest($1::text[]) gone where starts_with(line, '` + waitsForRowOf + `' || gone || ', ('))`
	if _, err := s.Pool.Exec(ctx, `update key_fill_control set waits_for = (
			select string_agg(line, E'\n' order by place) from unnest(string_to_array(waits_for, E'\n')) with ordinality held(line, place) where not `+ofLeaving+`)
		where exists (select from unnest(string_to_array(waits_for, E'\n')) line where `+ofLeaving+`)`, leaving); err != nil {
		return fmt.Errorf("drop the rows that the key fill waits for in tables that left it: %w", ProgressRowGone(ErrKeyFillsGone, err))
	}
	return nil
}

const fromKeyFillStepsLeft = `from unnest($1::text[]) with ordinality as named(step, place)
	where not exists (select from public.key_fills where table_name = step and done_at is not null)`

// NameKeyFillSteps stores a row in key_fills for each step of the key fill that has none, so that whoever watches the
// fill knows every step before the first one begins. Such a row is no beginning: started_at stays null in it.
func (s *Store) NameKeyFillSteps(ctx context.Context) error {
	if _, err := s.Pool.Exec(ctx, `insert into key_fills (table_name) select step from unnest($1::text[]) step
		where not exists (select from key_fills where table_name = step) on conflict (table_name) do nothing`, keyFillSteps()); err != nil {
		return fmt.Errorf("name the steps of the key fill: %w", err)
	}
	return nil
}

func keyFillsLeft(ctx context.Context, q Queryer) ([]string, error) {
	statement := `select array(select 'the key fill is paused'::text where not exists (select from key_fill_control where not paused))
		|| array(select 'the key fill of ' || step || ' has not ended' ` + fromKeyFillStepsLeft + ` order by place)
		|| array(select 'the key fill of ' || table_name || ', a step of another release, has not ended'
			from public.key_fills where done_at is null and table_name <> all($1) and table_name <> $2 order by table_name)
		|| array(select 'the release pass moved-post-writers-copy left something open (` + MovedPostWritersStep + ` in key_fills), and the next release runs it again'
			from public.key_fills where done_at is null and table_name = $2)`
	for _, table := range RowSecurityOwedTables() {
		statement += ` || array(select ` + QuoteLiteral(table+" holds a row whose keys are still to be repaired") +
			`::text where exists (select from ` + pgx.Identifier{"public", table}.Sanitize() + `))`
	}
	var left []string
	if err := q.QueryRow(ctx, statement, keyFillSteps(), MovedPostWritersStep).Scan(&left); err != nil {
		return nil, fmt.Errorf("read whether the key fills are done: %w", ProgressRowGone(ErrKeyFillsGone, err))
	}
	return left, nil
}

func (fill keyFill) countUnsourced() string {
	return `select count(*) from ` + pgx.Identifier{"public", fill.over}.Sanitize() + ` t
		where t.ctid >= $1::tid and t.ctid < $2::tid and (` + fill.unsourced + `)`
}

func (l RowSecurityList) unsourcedRow(name string) string {
	if name == "search_records" {
		return "t.maker_project_key = '" + EveryProjectTarget + "'"
	}
	table := l[name]
	if table.ClosedUnplaced {
		return "(" + l.unfilledRow(name, "t") + ") or " + table.holdsMarker("t."+table.TargetColumn(), []string{NobodyTarget})
	}
	var counted []string
	if len(table.CustomKeyColumns) == 0 {
		counted = append(counted, "("+l.unfilledRow(name, "t")+")")
	}
	if len(table.ownMarkers()) != 0 {
		counted = append(counted, table.keepsOwnMarker())
	}
	if missing := l.missingSource(table.Parents, inPlace{}); missing != "" && !table.TargetOnly {
		counted = append(counted, "(t."+table.KeyColumn()+" = '"+NobodyTarget+"') and ("+missing+")")
	}
	if missing := l.missingTarget(name, inPlace{}); missing != "" && table.HasTargets() {
		counted = append(counted, "("+table.holdsMarker("t."+table.TargetColumn(), []string{NobodyTarget})+") and ("+missing+")")
	}
	return strings.Join(counted, " or ")
}

func (s *Store) countUnsourcedRows(ctx context.Context, log *slog.Logger, classes RowSecurityList, tables []string) error {
	for _, table := range tables {
		var found int64
		err := s.Pool.QueryRow(ctx, `update public.key_fills set unsourced = counted.found
			from (select count(*) as found from `+pgx.Identifier{"public", table}.Sanitize()+` t where `+classes.unsourcedRow(table)+`) counted
			where table_name = $1 and done_at is not null and unsourced is distinct from counted.found
			returning unsourced`, table).Scan(&found)
		switch {
		case errors.Is(err, pgx.ErrNoRows), ReadSQLState(err).Is(pgerrcode.UndefinedTable):
		case err != nil:
			return fmt.Errorf("count the rows of %s without their source: %w", table, err)
		case found > 0:
			log.Info(unsourcedRowsLeft, "table", table, "rows", found)
		}
	}
	return nil
}

const unsourcedRowsLeft = "dispatch: the key fill leaves rows without their source"

func (s *Store) fillKeys(ctx context.Context, log *slog.Logger, classes RowSecurityList, fills []keyFill) error {
	if err := s.endStepsOfLeavingTables(ctx, classes); err != nil {
		return err
	}
	var failed []error
	held := map[string]bool{}
	for _, fill := range fills {
		if held[fill.table] {
			continue
		}
		if waits, err := s.stepWaits(ctx, log, fill); err != nil {
			failed = append(failed, err)
			break
		} else if waits {
			continue
		}
		err := s.fillTable(ctx, log, classes, fill)
		for tries := 1; tries < keyFillFaultTries && fill.faulted(err) != ""; tries++ {
			if s.clk().Sleep(ctx, keyFillPause) != nil {
				break
			}
			err = s.fillTable(ctx, log, classes, fill)
		}
		if err == nil {
			if err := s.countUnsourcedRows(ctx, log, classes, fill.counts); err != nil {
				failed = append(failed, err)
			}
			continue
		}
		failed = append(failed, fmt.Errorf("fill the keys of %s: %w", fill.table, err))
		reason := fill.faulted(err)
		if stopsKeyFill(err) {
			reason = err.Error()
		}
		if reason != "" {
			return errors.Join(append(failed, s.stopKeyFill(ctx, reason))...)
		}
		if ctx.Err() != nil || errors.Is(err, ErrKeyFillsGone) || ReadSQLState(err).PgError() == nil {
			break
		}
		held[fill.table] = true
		classes.holdDependents(held)
		log.Error("dispatch: the key fill goes on without a table that it could not finish and the tables that take keys from it",
			"error", err, "table", fill.table, "left_out", slices.Sorted(maps.Keys(held)))
		if unfinished, passed := errors.AsType[*unfinishedRowError](err); passed && fill.turn != "" {
			if err := s.waitForRow(ctx, unfinished, fill.table); err != nil {
				failed = append(failed, err)
			}
		}
	}
	return errors.Join(failed...)
}

func (l RowSecurityList) changeStamps(source, name string) bool {
	return slices.ContainsFunc(l[source].Changes, func(changed RowSecurityParent) bool { return changed.Table == name })
}

// takesKeysFrom are the tables that are filled before this one, and without which it is left out of a round: a row written
// before its source has keys gets none, so a walk would find and write it again without end.
func (l RowSecurityList) takesKeysFrom(name string) []string {
	var tables []string
	for _, edge := range l[name].edges() {
		tables = append(tables, edge.Table)
	}
	for _, twin := range []string{l[name].WriterFactsFrom, l[name].ErrorAuthorFrom} {
		if twin != "" {
			tables = append(tables, twin)
		}
	}
	if l[name].Writer || l[name].Recipient != "" || name == "search_records" {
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
	if fill.render != nil {
		var err error
		if fill.statement, err = fill.render(classes); err != nil {
			return err
		}
	}
	var follow followerStatements
	var followed bool
	ownStatement := fill.walksItsTable()
	if ownStatement {
		var err error
		if follow, followed, err = classes.followers(fill.table); err != nil {
			return err
		}
		if fill.statement, err = classes.batchStatement(fill.table); err != nil {
			return err
		}
	}
	guard := classes.guardKeyFill(fill.table, ownStatement, fill.writes...)
	guard.turn = fill.turn
	var changed []string
	var passed string
	placing := sessionPlacing{looked: map[string]bool{}}
	if done, err := s.prepareKeyFill(ctx, fill, progress); err != nil || done {
		return err
	}
	fill.around = s.besideRecordingServers(fill.around)
	said := s.clk().Now()
	var filledBefore, lastWalk int64
	sameWalks := 0
	var unsourced func(ctx context.Context, tx pgx.Tx, first, past string) (int64, error)
	if fill.unsourced != "" {
		count := fill.countUnsourced()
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
			return place, ProgressRowGone(ErrKeyFillsGone, err)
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
	var ready func(context.Context) error
	if fill.afterMarks {
		ready = s.noSessionTupleMark(log, fill.table)
	}
	if err := s.walkBlocks(ctx, blockWalk{
		over:     fill.over,
		peek:     peek,
		prepare:  prepare,
		around:   fill.around,
		guard:    guard,
		ready:    ready,
		rowLimit: fill.rowLimit,
		load: func(ctx context.Context, tx pgx.Tx) (place blockPlace, err error) {
			err = tx.QueryRow(ctx, `select next_block, stale, done_at is not null, filled, coalesce(unsourced, 0) from key_fills where table_name = $1 for update`, progress).
				Scan(&place.next, &place.stale, &place.done, &place.filled, &place.unsourced)
			return place, ProgressRowGone(ErrKeyFillsGone, err)
		},
		run: func(ctx context.Context, tx pgx.Tx, first, past string) (stale int64, err error) {
			if fill.places != "" {
				if err := prepareBounded(ctx, tx, fill.places); err != nil {
					return 0, err
				}
				var candidates []string
				err = tx.QueryRow(ctx, fill.places, first, past).Scan(&candidates)
				return placing.take(candidates), err
			}
			statement := fill.statement
			if followed {
				statement = follow.walk
			}
			if err := prepareBounded(ctx, tx, statement); err != nil {
				return 0, err
			}
			if !followed {
				err = tx.QueryRow(ctx, statement, first, past).Scan(&stale, &guard.changed, &guard.strayed)
				return stale, err
			}
			passed = past
			err = tx.QueryRow(ctx, statement, first, past).Scan(&stale, &changed, &guard.strayed)
			guard.changed = int64(len(changed))
			return stale, err
		},
		unsourced: unsourced,
		save: func(ctx context.Context, tx pgx.Tx, reached blockPlace) error {
			if len(placing.waiting) != 0 {
				guard.walked = walkedBlocks{}
			}
			var counted *int64
			if unsourced != nil {
				counted = &reached.unsourced
			}
			if _, err := tx.Exec(ctx, `
				update key_fills set next_block = $2, stale = $3, filled = $4, done_at = case when $5 then now() end, unsourced = $6 where table_name = $1`,
				progress, reached.next, reached.stale, reached.filled, reached.done, counted); err != nil {
				return err
			}
			if written := reached.filled - filledBefore; written != 0 && reached.next == 0 && reached.stale == 0 && !reached.done {
				if written != lastWalk {
					sameWalks = 0
				}
				filledBefore, lastWalk, sameWalks = reached.filled, written, sameWalks+1
				if sameWalks == keyFillSameWalks {
					log.Warn("dispatch: a step of the key fill writes as many rows in each pass as in the one before, so it may never end", "table", fill.table, "step", progress, "rows", written)
				}
			}
			if now := s.clk().Now(); reached.done || now.Sub(said) >= keyFillProgressEvery {
				said = now
				log.Info("dispatch: key fill", "table", fill.table, "step", progress, "rows", reached.filled, "block", reached.next, "done", reached.done)
			}
			return nil
		},
		after: func(ctx context.Context) error {
			if fill.places != "" {
				return placing.place(ctx, s, fill)
			}
			reached := changed
			changed = nil
			return s.fillFollowers(ctx, fill, guard, progress, follow, reached, passed)
		},
		settings: "; " + keyFillTableSetting(fill.table),
		committed: func(reached blockPlace) {
			if reached.done && reached.unsourced > 0 {
				log.Info(unsourcedRowsLeft, "table", fill.table, "rows", reached.unsourced)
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
	marks := slices.Compact([]string{fill.table, progress})
	done, err := attempt(ctx, func() (bool, error) {
		var marked, finished bool
		if err := s.Pool.QueryRow(ctx, `select (select count(*) from key_fills where table_name = any($1::text[]) and started_at is not null) = cardinality($1::text[]),
			exists (select from key_fills where table_name = $2 and done_at is not null)`, marks, progress).Scan(&marked, &finished); err != nil {
			return false, ProgressRowGone(ErrKeyFillsGone, err)
		}
		if marked && finished {
			return true, nil
		}
		if err := s.everyServerRecordsSessions(ctx); err != nil {
			return false, err
		}
		if !marked {
			if _, err := s.Pool.Exec(ctx, `insert into key_fills (table_name, started_at) select mark, now() from unnest($1::text[]) mark
				on conflict (table_name) do update set started_at = excluded.started_at where key_fills.started_at is null`, marks); err != nil {
				return false, ProgressRowGone(ErrKeyFillsGone, err)
			}
		}
		return false, s.Pool.QueryRow(ctx, `select pg_current_xact_id()::text`).Scan(&own)
	})
	if err != nil || done {
		return done, err
	}
	for range 2 {
		var next string
		for {
			ended, err := attempt(ctx, func() (ended bool, err error) {
				err = s.Pool.QueryRow(ctx, `select (`+keyFillMarkSeen+`), pg_current_xact_id()::text`, own).Scan(&ended, &next)
				return ended, err
			})
			if err != nil {
				return false, err
			}
			if ended {
				break
			}
			if err := s.clk().Sleep(ctx, keyFillXidPoll); err != nil {
				return false, err
			}
		}
		own = next
	}
	return false, nil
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
	tries        rowTries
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
	guard     *keyFillGuard
	ready     func(context.Context) error
	load      func(context.Context, pgx.Tx) (blockPlace, error)
	run       func(ctx context.Context, tx pgx.Tx, first, past string) (int64, error)
	unsourced func(ctx context.Context, tx pgx.Tx, first, past string) (int64, error)
	save      func(context.Context, pgx.Tx, blockPlace) error
	committed func(blockPlace)
	after     func(context.Context) error
	settings  string
	rowLimit  time.Duration
}

func (s *Store) walkBlocks(ctx context.Context, walk blockWalk) error {
	step := blockStep{blocks: keyFillBlocks}
	for {
		step.first = ""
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
			step.tries = rowTries{}
		case stopsKeyFill(err):
			return err
		case ctx.Err() != nil:
			return ctx.Err()
		case errors.Is(err, errKeyFillFirstUseHeld), errors.Is(err, errSessionTupleMarkLeft):
			if err := s.clk().Sleep(ctx, keyFillPause); err != nil {
				return err
			}
		case ReadSQLState(err).Is(keyFillRanOut...):
			if !step.shrink() && !step.tries.again(err) {
				return unfinishedRow(walk.over, s.rowAt(ctx, walk.over, step.first), walk.rowLimit, step.ran, err)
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
	began := time.Now()
	defer func() { step.ran = time.Since(began) }()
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
	if walk.rowLimit != 0 && step.tries.ranOut != 0 {
		_, err = tx.Exec(ctx, keyFillRowTransactionSetting, strconv.FormatInt(walk.rowLimit.Milliseconds(), 10))
	} else {
		_, err = tx.Exec(ctx, keyFillTransactionSetting)
	}
	if err != nil {
		return false, err
	}
	if err := boundStatement(ctx, tx); err != nil {
		return false, err
	}
	if err := walk.guard.begin(ctx, tx); err != nil {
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
		if err := boundStatement(ctx, tx); err != nil {
			return false, err
		}
		stale, err := walk.run(ctx, tx, span.first, span.past)
		if err != nil {
			return false, err
		}
		place.stale += stale
		place.filled += stale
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
	if walk.guard != nil && span.row == 0 {
		walk.guard.walked = walkedBlocks{table: walk.over, first: fmt.Sprintf("(%d,0)", place.next), past: span.past}
		if span.next >= blocks {
			walk.guard.walked.past = pastRowPlaces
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
	if err := boundStatement(ctx, tx); err != nil {
		return false, err
	}
	if err := walk.guard.end(ctx, tx); err != nil {
		return false, err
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
