package asks

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// SuggestionSource is the text that a writer sent, for which Dispatch looked for related items.
type SuggestionSource struct {
	Kind                                 string
	IssueKey, ArtifactID, AskID, BlockID string
	Writer                               model.Actor
}

// Suggestion is an item that Dispatch offered the writer of a source.
type Suggestion struct {
	Role     string
	Rank     int
	Kind, ID string
	IssueKey *string
}

// QueueSuggestions queues the insert of what a writer was offered.
func QueueSuggestions(batch *pgx.Batch, source SuggestionSource, offered []Suggestion) {
	for _, item := range offered {
		batch.Queue(`
			insert into write_suggestions
				(source_kind, source_issue_key, source_artifact_id, source_ask_id, actor_kind, actor_id,
				 role, rank, suggested_kind, suggested_id, suggested_issue_key)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
		`,
			source.Kind, orNull(source.IssueKey), orNull(source.ArtifactID), orNull(source.AskID),
			source.Writer.Kind, source.Writer.ID, item.Role, item.Rank, item.Kind, item.ID, item.IssueKey,
		)
	}
}

// RelatedCheck is one search for the items related to a source. CrossProject is nil for a check that
// did not look at other projects.
type RelatedCheck struct {
	ID                      uuid.UUID
	Project                 string
	Source                  SuggestionSource
	Outcome, Search, Reason string
	Terms                   []string
	KeywordMS, MeaningMS    *int
	TotalMS, Related        int
	CrossProject            *CrossProject
}

// CrossProject is how a check's look at the answered questions of other projects went. DropReason is
// why the check left out what it found there, or "". LeftOut is how many of those projects it did not
// read, because their vectors were on their way into or out of their partitions of meaning_vectors.
type CrossProject struct {
	MS         *int
	DropReason string
	LeftOut    int
}

func (c *CrossProject) columns() (took *int, dropped, reason, leftOut any) {
	switch {
	case c == nil:
		return nil, nil, nil, nil
	case c.DropReason != "":
		return c.MS, true, c.DropReason, nil
	}
	return c.MS, false, nil, c.LeftOut
}

const relatedCheckInsert = `
	insert into related_checks
		(id, project_key, source_kind, source_issue_key, source_artifact_id, source_ask_id, source_block_id,
		 actor_kind, actor_id, outcome, search, reason, terms, keyword_ms, meaning_ms, total_ms, related_count,
		 cross_project_ms, cross_project_dropped, cross_project_drop_reason, cross_project_left_out)
	values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21)
	on conflict (id) do nothing
`

// QueueRelatedCheck stores the check. A check that is stored already stays as it is.
func QueueRelatedCheck(b *pgx.Batch, check RelatedCheck) {
	source := check.Source
	crossMS, crossDropped, crossReason, crossLeftOut := check.CrossProject.columns()
	b.Queue(relatedCheckInsert,
		check.ID, check.Project, source.Kind, orNull(source.IssueKey), orNull(source.ArtifactID),
		orNull(source.AskID), orNull(source.BlockID), source.Writer.Kind, source.Writer.ID,
		check.Outcome, orNull(check.Search), orNull(check.Reason), check.Terms,
		check.KeywordMS, check.MeaningMS, check.TotalMS, check.Related,
		crossMS, crossDropped, crossReason, crossLeftOut,
	)
}

func orNull(value string) any {
	if value == "" {
		return nil
	}
	return value
}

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

// JudgeSuggestions gives an outcome to each suggestion that a page of events after the cursor
// decides, and moves the cursor past the page. safe is the last event that no open transaction can
// still precede. An event or a suggestion younger than settle waits, and settlesIn says how long.
// full says that another page can follow.
func JudgeSuggestions(ctx context.Context, tx pgx.Tx, safe int64, page int, settle time.Duration) (full bool, settlesIn time.Duration, err error) {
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

const relatedChecksReportQuery = `
with checks as (
  select source_kind, outcome, search, reason, keyword_ms, total_ms
    from related_checks
   where ($1::text[] is null or project_key = any($1))
     and ($2::timestamptz is null or created_at >= $2)
     and ($3::timestamptz is null or created_at < $3)
     and ($4::text is null or source_kind = $4)
)
select
  (select count(*) from checks),
  (select coalesce(jsonb_object_agg(source_kind, n), '{}') from (select source_kind, count(*) as n from checks group by 1) c),
  (select coalesce(jsonb_object_agg(outcome, n), '{}') from (select outcome, count(*) as n from checks group by 1) c),
  (select coalesce(jsonb_object_agg(mode, n), '{}') from (select coalesce(search, 'not_made') as mode, count(*) as n from checks group by 1) c),
  (select coalesce(jsonb_object_agg(reason, n), '{}') from (select reason, count(*) as n from checks where reason is not null group by 1) c),
  (select count(*) from checks where outcome in ('found', 'none')),
  (select count(*) from checks where reason = 'timeout'),
  count(keyword_ms), percentile_disc(0.5) within group (order by keyword_ms),
  percentile_disc(0.95) within group (order by keyword_ms), max(keyword_ms), count(*) filter (where keyword_ms > 300),
  count(total_ms), percentile_disc(0.5) within group (order by total_ms),
  percentile_disc(0.95) within group (order by total_ms), max(total_ms), count(*) filter (where total_ms > 300)
from checks`

const relatedChecksOffersQuery = `
select count(distinct ws.source_ask_id)
  from write_suggestions ws
  left join issues i on i.key = ws.source_issue_key
  left join artifacts a on a.id = ws.source_artifact_id
 where ws.role = 'other_project'
   and ($1::text[] is null or coalesce(i.project_key, a.project_key) = any($1))
   and ($2::timestamptz is null or ws.created_at >= $2)
   and ($3::timestamptz is null or ws.created_at < $3)
   and ($4::text is null or ws.source_kind = $4)`

// ReportRelatedChecksUnchecked counts the searches for related items that report names, by its window and
// its kind of source, in the projects named, or in all where projects is nil.
func ReportRelatedChecksUnchecked(ctx context.Context, q store.Queryer, report *model.RelatedChecksReport, projects []string) error {
	keyword, total := &report.KeywordMS, &report.TotalMS
	if err := q.QueryRow(ctx, relatedChecksReportQuery,
		projects, report.From, report.To, report.SourceKind,
	).Scan(
		&report.Total, &report.BySourceKind, &report.ByOutcome, &report.BySearch, &report.ByReason,
		&report.Completed, &report.SkippedForTime,
		&keyword.Count, &keyword.P50, &keyword.P95, &keyword.Max, &keyword.Over300MS,
		&total.Count, &total.P50, &total.P95, &total.Max, &total.Over300MS,
	); err != nil {
		return err
	}
	return q.QueryRow(ctx, relatedChecksOffersQuery,
		projects, report.From, report.To, report.SourceKind,
	).Scan(&report.OtherProjectOffers)
}
