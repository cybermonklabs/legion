package api

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

const suggestionOutcomePage = 1000

type suggestionSchedule struct {
	minGap  time.Duration
	settle  time.Duration
	page    int
	clock   clock.Clock
	waiting func(at time.Time, ok bool)
}

func (s suggestionSchedule) timerClock() clock.Clock {
	if s.clock != nil {
		return s.clock
	}
	return clock.Real()
}

var suggestionOutcomeSchedule = suggestionSchedule{minGap: time.Minute, settle: time.Minute, page: suggestionOutcomePage}

const everySuggestion = `select * from write_suggestions`

const touchedSuggestions = `
select * from write_suggestions where id = any($1::text[]::uuid[])
union
select * from write_suggestions
 where outcome = 'ignored' and source_issue_key = any($2::text[])
   and created_at <= now() - $4::float8 * interval '1 second'
union
select * from write_suggestions
 where outcome = 'ignored' and suggested_issue_key is not null and suggested_issue_key = any($2::text[])
   and created_at <= now() - $4::float8 * interval '1 second'
union
select * from write_suggestions
 where outcome = 'ignored' and source_artifact_id is not null and source_artifact_id = any($3::text[]::uuid[])
   and created_at <= now() - $4::float8 * interval '1 second'`

const suggestionActedOnByCitation = `
with candidates as (%s),
pending as (
  select id, source_issue_key, source_artifact_id, suggested_kind, suggested_id, created_at
    from candidates
   where outcome = 'ignored'
)
update write_suggestions ws
   set outcome = 'acted_on', outcome_at = now(),
       outcome_detail = 'cited from a ' || c.from_kind || ' on the source'
  from pending p
  join lateral (
    select r.from_kind
      from refs r
     where r.to_kind = p.suggested_kind and r.to_id = p.suggested_id and r.created_at > p.created_at
       and (
         (r.from_kind = 'artifact' and exists(select 1 from artifacts a where a.id::text = r.from_id
            and (a.issue_key = p.source_issue_key or a.id = p.source_artifact_id)))
         or (r.from_kind = 'ask' and exists(select 1 from asks k where k.id::text = r.from_id
            and (k.issue_key = p.source_issue_key or k.artifact_id = p.source_artifact_id)))
         or (r.from_kind = 'comment' and exists(select 1 from comments c2 where c2.id::text = r.from_id
            and (c2.issue_key = p.source_issue_key or c2.artifact_id = p.source_artifact_id)))
         or (r.from_kind = 'message' and exists(select 1 from messages m where m.id::text = r.from_id and m.issue_key = p.source_issue_key))
       )
     limit 1
  ) c on true
 where ws.id = p.id
`

const suggestionActedOnByDirectUpdate = `
with candidates as (%s),
pending as (
  select id, suggested_issue_key, actor_kind, actor_id, created_at
    from candidates
   where outcome = 'ignored' and suggested_issue_key is not null
)
update write_suggestions ws
   set outcome = 'acted_on', outcome_at = now(),
       outcome_detail = 'the suggested issue was updated directly'
  from pending p
  -- A lateral with LIMIT, not a bare EXISTS: the planner flattens an EXISTS here into a semi
  -- join and hashes the whole events table (measured on a seeded copy: a sequential scan of
  -- 1,000,000 rows, 784 ms, where this shape is single-digit ms), since its estimate follows
  -- events' size rather than the handful of pending rows the join actually probes with.
  join lateral (
    select 1 from events e
     where e.issue_key = p.suggested_issue_key
       and e.created_at > p.created_at
       and e.actor ->> 'kind' = p.actor_kind
       and e.actor ->> 'id' = p.actor_id
     limit 1
  ) touched on true
 where ws.id = p.id
`

const suggestionOverridden = `
with candidates as (%s),
pending as (
  select id, source_issue_key, source_artifact_id, actor_kind, actor_id, created_at
    from candidates
   where outcome = 'ignored'
)
update write_suggestions ws
   set outcome = 'overridden', outcome_at = now(),
       outcome_detail = 'further activity on the source did not address the suggestion'
  from pending p
  join lateral (
    (select 1 from events e
      where e.issue_key = p.source_issue_key
        and e.created_at > p.created_at
        and e.actor ->> 'kind' = p.actor_kind
        and e.actor ->> 'id' = p.actor_id
      limit 1)
    union all
    (select 1 from events e
      where e.artifact_id = p.source_artifact_id
        and e.created_at > p.created_at
        and e.actor ->> 'kind' = p.actor_kind
        and e.actor ->> 'id' = p.actor_id
      limit 1)
    limit 1
  ) touched on true
 where ws.id = p.id
`

func suggestionRules(candidates string) [3]string {
	return [3]string{
		fmt.Sprintf(suggestionActedOnByCitation, candidates),
		fmt.Sprintf(suggestionActedOnByDirectUpdate, candidates),
		fmt.Sprintf(suggestionOverridden, candidates),
	}
}

var (
	everySuggestionRules   = suggestionRules(everySuggestion)
	touchedSuggestionRules = suggestionRules(touchedSuggestions)
)

const startSuggestionCursor = `
select coalesce((select max(id) from events where id <= $2::bigint), 0),
       array(select id::text from write_suggestions where not swept order by created_at limit $1)`

const readSuggestionPage = `
with page as (
  select id, issue_key, artifact_id, created_at from events
   where id > $1 and id <= $4::bigint order by id limit $2
),
young as (
  select id, created_at from page
   where created_at > now() - $3::float8 * interval '1 second'
   order by id limit 1
),
settled as (
  select * from page where not exists (select 1 from young where page.id >= young.id)
),
fresh as (
  select id, created_at from write_suggestions where not swept order by created_at limit $2
)
select (select max(id) from settled),
       (select count(*) from settled),
       array(select distinct issue_key from settled where issue_key is not null),
       array(select distinct artifact_id::text from settled where artifact_id is not null),
       array(select id::text from fresh where created_at <= now() - $3::float8 * interval '1 second'),
       extract(epoch from least(
         (select created_at from young),
         (select min(created_at) from fresh where created_at > now() - $3::float8 * interval '1 second')
       ) + $3::float8 * interval '1 second' - now())::float8`

const advanceSuggestionCursor = `
with swept as (
  update write_suggestions set swept = true where id = any($1::text[]::uuid[])
)
update suggestion_outcome_cursor set event_id = coalesce($2::bigint, event_id)`

func sweepSuggestionOutcomePages(ctx context.Context, pool *store.Pool, safe int64, page int, settle time.Duration) (settlesIn time.Duration, err error) {
	for {
		full, settlesIn, err := judgeSuggestionPageInTransaction(ctx, pool, safe, page, settle)
		if err != nil {
			return 0, err
		}
		if !full {
			return settlesIn, nil
		}
	}
}

func judgeSuggestionPageInTransaction(ctx context.Context, pool *store.Pool, safe int64, page int, settle time.Duration) (full bool, settlesIn time.Duration, err error) {
	tx, err := beginSuggestionPage(ctx, pool)
	if err != nil {
		return false, 0, err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	full, settlesIn, err = judgeSuggestionPage(ctx, tx, safe, page, settle)
	if err != nil {
		return false, 0, err
	}
	return full, settlesIn, tx.Commit(ctx)
}

const suggestionPageStatementTimeout = 140 * time.Second

func beginSuggestionPage(ctx context.Context, pool *store.Pool) (pgx.Tx, error) {
	return beginBounded(ctx, pool, suggestionPageStatementTimeout)
}

func judgeSuggestionPage(ctx context.Context, tx pgx.Tx, safe int64, page int, settle time.Duration) (full bool, settlesIn time.Duration, err error) {
	var cursor *int64
	if err := tx.QueryRow(ctx, `select event_id from suggestion_outcome_cursor for update`).Scan(&cursor); err != nil {
		return false, 0, fmt.Errorf("read the suggestion outcome cursor: %w", err)
	}
	if cursor == nil {
		var high int64
		var fresh []string
		if err := tx.QueryRow(ctx, startSuggestionCursor, page, safe).Scan(&high, &fresh); err != nil {
			return false, 0, fmt.Errorf("read where the first suggestion outcome pass starts: %w", err)
		}
		if err := runSuggestionRules(ctx, tx, everySuggestionRules); err != nil {
			return false, 0, err
		}
		if _, err := tx.Exec(ctx, advanceSuggestionCursor, fresh, high); err != nil {
			return false, 0, fmt.Errorf("advance the suggestion outcome cursor: %w", err)
		}
		return len(fresh) == page, 0, nil
	}
	var (
		last                     *int64
		events                   int
		issues, documents, fresh []string
		settlesInSeconds         *float64
	)
	if err := tx.QueryRow(ctx, readSuggestionPage, *cursor, page, settle.Seconds(), safe).Scan(
		&last, &events, &issues, &documents, &fresh, &settlesInSeconds,
	); err != nil {
		return false, 0, fmt.Errorf("read the events and suggestions after the outcome cursor: %w", err)
	}
	if settlesInSeconds != nil {
		settlesIn = max(time.Duration(*settlesInSeconds*float64(time.Second)), time.Millisecond)
	}
	if events == 0 && len(fresh) == 0 {
		return false, settlesIn, nil
	}
	if err := runSuggestionRules(ctx, tx, touchedSuggestionRules, fresh, issues, documents, settle.Seconds()); err != nil {
		return false, 0, err
	}
	if _, err := tx.Exec(ctx, advanceSuggestionCursor, fresh, last); err != nil {
		return false, 0, fmt.Errorf("advance the suggestion outcome cursor: %w", err)
	}
	return events == page || len(fresh) == page, settlesIn, nil
}

func runSuggestionRules(ctx context.Context, tx pgx.Tx, rules [3]string, args ...any) error {
	for _, rule := range rules {
		if _, err := tx.Exec(ctx, rule, args...); err != nil {
			return fmt.Errorf("judge suggestion outcomes: %w", err)
		}
	}
	return nil
}

func suggestionOutcomePass(ctx context.Context, pool *store.Pool, horizon *events.Horizon, schedule suggestionSchedule) (time.Time, error) {
	safe, err := horizon.SafeOrAwait(ctx)
	if err != nil {
		return time.Time{}, err
	}
	if err := pool.QueryRow(ctx, `select coalesce(max(id), 0) from events`).Scan(&safe); err != nil {
		return time.Time{}, err
	}
	settlesIn, err := sweepSuggestionOutcomePages(ctx, pool, safe, schedule.page, schedule.settle)
	if err != nil {
		return time.Time{}, err
	}
	if horizon.HeldBack(safe) {
		return schedule.timerClock().Now().Add(schedule.minGap), nil
	}
	if settlesIn == 0 {
		return time.Time{}, nil
	}
	return schedule.timerClock().Now().Add(settlesIn), nil
}

func RunSuggestionOutcomeSweep(ctx context.Context, pool *store.Pool, horizon *events.Horizon, wake <-chan struct{}, period time.Duration) {
	schedule := suggestionOutcomeSchedule
	if period > 0 {
		schedule.minGap, schedule.settle = period, period
	}
	runSuggestionOutcomeSweep(ctx, pool, horizon, wake, schedule)
}

func runSuggestionOutcomeSweep(ctx context.Context, pool *store.Pool, horizon *events.Horizon, wake <-chan struct{}, schedule suggestionSchedule) {
	ctx = poolguard.WithTransactionTracking(ctx)
	duty.RunWoken(ctx, duty.WokenLoop{
		Wake:    wake,
		MinGap:  schedule.minGap,
		Clock:   schedule.clock,
		Waiting: schedule.waiting,
		Pass: func(ctx context.Context) time.Time {
			next, err := suggestionOutcomePass(ctx, pool, horizon, schedule)
			if err != nil && ctx.Err() == nil {
				slog.Warn("dispatch: suggestion outcome sweep failed", "error", err)
				next = schedule.timerClock().Now().Add(schedule.minGap)
			}
			if ctx.Err() != nil {
				return time.Time{}
			}
			return next
		},
	})
}
