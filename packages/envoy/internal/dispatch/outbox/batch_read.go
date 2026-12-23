package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox/threadreach"
)

type pendingEvent struct {
	event        model.Event
	owner        string
	due          bool
	nextAttempt  *time.Time
	attempts     int
	destinations []string
	refused      map[string]string
	slug         string
	routing      routing
	candidates   []int64
	windowSize   int
	ownerSeq     int
	failure      error
	failureLog   string
	record       *recordIssue
}

type recordIssue struct {
	key     string
	project string
}

const ownerlessLanePrefix = "ownerless-event:"

type routing struct {
	route    *string
	claimant string
}

const readBatchSQL = `
	with fresh as (
		select id, coalesce(issue_key, artifact_id::text, project_key) as owner, next_attempt_at
		from events
		where published_at is null and next_attempt_at is null
		  and (payload ->> 'pending') is distinct from 'true'
		  /* test publication hold */
		  and coalesce(issue_key, artifact_id::text, project_key, '') <> all($2::text[])
		  and ($4 || id::text) <> all($2::text[])
		order by id
		limit $1
	), retried as (
		select id, coalesce(issue_key, artifact_id::text, project_key) as owner, next_attempt_at
		from events
		where published_at is null and next_attempt_at is not null
		  and (payload ->> 'pending') is distinct from 'true'
		  /* test publication hold */
		  and coalesce(issue_key, artifact_id::text, project_key, '') <> all($2::text[])
		  and ($4 || id::text) <> all($2::text[])
		  and next_attempt_at <= now()
		order by next_attempt_at, id
		limit $1
	), due as (
		select id, owner, next_attempt_at from fresh
		union all
		select id, owner, next_attempt_at from retried
	), owners as (
		select owner, min(id) as first, array_agg(id order by id) as candidates
		from due
		where owner is not null
		group by owner
		order by first
		limit $1
	), chosen as (
		select o.first, o.candidates, w.id, w.next_attempt_at
		from owners o
		cross join lateral (
			select e.id, e.next_attempt_at
			from events e
			where coalesce(e.issue_key, e.artifact_id::text, e.project_key) = o.owner
			  and e.published_at is null
			  and (e.payload ->> 'pending') is distinct from 'true'
			order by e.id
			limit $1
		) w
		union all
		select d.id, array[d.id], d.id, d.next_attempt_at
		from due d
		where d.owner is null
	), ranked as (
		select chosen.*,
		       (next_attempt_at is null or next_attempt_at <= now()) as due,
		       count(*) filter (where next_attempt_at is null or next_attempt_at <= now())
		           over (order by id) as sendable,
		       count(*) over (partition by first) as window_size
		from chosen
	)
	select e.id, coalesce(i.last_seq, ar.last_seq, p.last_seq, 0),
	       e.issue_key, e.artifact_id::text, coalesce(e.project_key, i.project_key, ar.project_key, ''),
	       e.seq, e.type, e.actor, e.notify, e.created_at, e.payload, e.attempt_count,
	       e.published_destinations, e.refused_destinations, coalesce(ar.slug, ''), coalesce(i.route, ai.route),
	       ` + threadreach.IssueSessionClaimantSQL + `,
	       coalesce(e.issue_key, e.artifact_id::text, e.project_key), r.due, r.next_attempt_at, r.candidates,
	       r.window_size, ri.key, ri.project_key, e.engine_payload, coalesce(e.engine_project, ''), e.engine_issue_key
	from ranked r
	cross join lateral (select * from events where id = r.id limit 1) e
	left join issues i on i.key = e.issue_key
	left join artifacts ar on ar.id = e.artifact_id
	left join issues ai on ai.key = ar.issue_key
	left join projects p on p.key = e.project_key
	left join issues ri on e.issue_key is null and e.artifact_id is null and e.project_key is null
	  and e.type = any($3::text[]) and ri.key = e.payload ->> 'issue'
	where r.sendable - r.due::int < $1
	order by r.first, r.id
`

// A held row stops its owner from being selected at all. Treating it as absent
// from the owner window would let later rows overtake it and settle its chain.
// An ownerless row still holds only itself.
func withTestPublishHold(query, typesArg string) string {
	filter := strings.ReplaceAll(`
		  and events.type <> all(HOLD_TYPES::text[])
		  and not exists (
			select 1 from events held
			where held.published_at is null
			  and (held.payload ->> 'pending') is distinct from 'true'
			  and held.type = any(HOLD_TYPES::text[])
			  and coalesce(held.issue_key, held.artifact_id::text, held.project_key)
			      = coalesce(events.issue_key, events.artifact_id::text, events.project_key)
		  )`, "HOLD_TYPES", typesArg)
	return strings.ReplaceAll(query, "/* test publication hold */", filter)
}

var readHeldBatchSQL = withTestPublishHold(readBatchSQL, "$5")

func readBatch(ctx context.Context, deps Deps) (pending []pendingEvent, stopped, excluded bool, err error) {
	return deps.lanes.reserve(func(inFlight []string) ([]pendingEvent, bool, error) {
		return readRows(ctx, deps, inFlight)
	})
}

func readRows(ctx context.Context, deps Deps, inFlight []string) (pending []pendingEvent, stopped bool, err error) {
	deps.lanes.lock()
	defer deps.lanes.unlock()
	var rows pgx.Rows
	if len(deps.HoldPublishTypes) == 0 {
		rows, err = deps.Store.Pool.Query(ctx, readBatchSQL, batchSize, inFlight, model.RecordEventTypes, ownerlessLanePrefix)
	} else {
		rows, err = deps.Store.Pool.Query(ctx, readHeldBatchSQL, batchSize, inFlight, model.RecordEventTypes, ownerlessLanePrefix, deps.HoldPublishTypes)
	}
	if err != nil {
		return nil, false, fmt.Errorf("read the outbox's batch: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var item pendingEvent
		var actor, payload, refused []byte
		var destinations []pgtype.Text
		var owner, recordKey, recordProject *string
		var engine json.RawMessage
		if err := rows.Scan(
			&item.event.ID,
			&item.ownerSeq,
			&item.event.IssueKey,
			&item.event.ArtifactID,
			&item.event.Project,
			&item.event.Seq,
			&item.event.Type,
			&actor,
			&item.event.Notify,
			&item.event.CreatedAt,
			&payload,
			&item.attempts,
			&destinations,
			&refused,
			&item.slug,
			&item.routing.route,
			&item.routing.claimant,
			&owner,
			&item.due,
			&item.nextAttempt,
			&item.candidates,
			&item.windowSize,
			&recordKey,
			&recordProject,
			&engine,
			&item.event.EngineProject,
			&item.event.EngineIssueKey,
		); err != nil {
			item.failure = fmt.Errorf("read event: %w", err)
			item.failureLog = "dispatch outbox: read event"
			item.due = true
			pending = append(pending, item)
			stopped = true
			continue
		}
		if len(engine) != 0 {
			item.event.Engine = engine
		}
		if owner != nil {
			item.owner = *owner
		}
		if recordKey != nil && recordProject != nil {
			item.record = &recordIssue{key: *recordKey, project: *recordProject}
		}
		if item.record != nil || item.event.EngineIssueKey != nil {
			item.owner = ownerlessLanePrefix + strconv.FormatInt(item.event.ID, 10)
		}
		for _, destination := range destinations {
			if !destination.Valid {
				item.failure = errors.New("read event: published_destinations holds a null")
				item.failureLog = "dispatch outbox: read event"
				break
			}
			item.destinations = append(item.destinations, destination.String)
		}
		if item.failure == nil {
			if err := json.Unmarshal(actor, &item.event.Actor); err != nil {
				item.failure = fmt.Errorf("decode event actor: %w", err)
				item.failureLog = "dispatch outbox: decode event actor"
			} else if err := json.Unmarshal(payload, &item.event.Payload); err != nil {
				item.failure = fmt.Errorf("decode event payload: %w", err)
				item.failureLog = "dispatch outbox: decode event payload"
			} else if refused != nil {
				if err := json.Unmarshal(refused, &item.refused); err != nil {
					item.failure = fmt.Errorf("decode event refused destinations: %w", err)
					item.failureLog = "dispatch outbox: decode event refused destinations"
				}
			}
		}
		pending = append(pending, item)
	}
	rows.Close()
	if err := rows.Err(); err != nil && !stopped {
		return nil, false, fmt.Errorf("read the outbox's batch: %w", err)
	}
	return pending, stopped, nil
}
