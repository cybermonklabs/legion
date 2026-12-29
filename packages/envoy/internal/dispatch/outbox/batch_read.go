package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox/threadreach"
)

type pendingEvent struct {
	event         model.Event
	owner         string
	due           bool
	nextAttempt   *time.Time
	attempts      int
	destinations  []string
	refused       map[string]string
	slug          string
	routing       routing
	candidates    []int64
	windowSize    int
	ownerSeq      int
	failure       error
	failureLog    string
	record        *recordIssue
	asksUnfollow  bool
	architectOnly bool
	rowVersion    string

	architectHandoverSubjects []string
}

type recordIssue struct {
	key     string
	project string
}

const recordLanePrefix = "record-event:"

const controllerFeedOwnerPrefix = "controller-feed:"
const controllerFeedSQL = `type = '` + model.ControllerFeedEventType + `'`
const inFlightOwnerSQL = `(case when ` + controllerFeedSQL + ` then $5 else '' end || coalesce(issue_key, artifact_id::text, project_key, ''))`

type routing struct {
	route    *string
	claimant string
}

const architectFactOnly = `array['` + model.OwedIssueArchitect + `']`
const architectFactEligibility = `(e.owed_keys is distinct from ` + architectFactOnly + `
	or exists (` + selectIssueArchitect + `e.issue_key` + eligibleIssueArchitect
const architectFactReady = architectFactEligibility + `))`
const architectHandoverSubjectsSQL = `select r.subject from public.outbox_architect_returns r
	where r.event_id = e.id and r.handover and r.processed_at is not null`
const architectHandoverFactReady = architectFactEligibility + `
	and ('` + contracts.AgentTopicPrefix + `' || h.session) not in (` + architectHandoverSubjectsSQL + `)))`

var readBatchSQL = fmt.Sprintf(readBatchTemplate, architectFactReady, "null::text[]")
var readBatchWithArchitectHandoversSQL = fmt.Sprintf(readBatchTemplate, architectHandoverFactReady,
	"case when e.issue_key is not null and e.notify then array("+architectHandoverSubjectsSQL+") end")

const readBatchTemplate = `
	with fresh as (
		select id, coalesce(issue_key, artifact_id::text, project_key) as owner, next_attempt_at, ` + controllerFeedSQL + ` as feed
		from events e
		where published_at is null and next_attempt_at is null
		  and (payload ->> 'pending') is distinct from 'true'
		  and ` + inFlightOwnerSQL + ` <> all($2::text[])
		  and ($4 || id::text) <> all($2::text[])
		  and %[1]s
		order by id
		limit $1
	), retried as (
		select id, coalesce(issue_key, artifact_id::text, project_key) as owner, next_attempt_at, ` + controllerFeedSQL + ` as feed
		from events e
		where published_at is null and next_attempt_at is not null
		  and (payload ->> 'pending') is distinct from 'true'
		  and ` + inFlightOwnerSQL + ` <> all($2::text[])
		  and ($4 || id::text) <> all($2::text[])
		  and next_attempt_at <= now()
		  and %[1]s
		order by next_attempt_at, id
		limit $1
	), due as (
		select id, owner, next_attempt_at, feed from fresh
		union all
		select id, owner, next_attempt_at, feed from retried
	), owners as (
		select owner, feed, min(id) as first, array_agg(id order by id) as candidates
		from due
		where owner is not null
		group by owner, feed
		order by first
		limit $1
	), chosen as (
		select o.first, o.candidates, w.id, w.next_attempt_at
		from owners o
		cross join lateral (
			select e.id, e.next_attempt_at
			from events e
			where coalesce(e.issue_key, e.artifact_id::text, e.project_key) = o.owner
			  and (e.` + controllerFeedSQL + `) = o.feed
			  and e.published_at is null
			  and (e.payload ->> 'pending') is distinct from 'true'
			  and %[1]s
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
	       r.window_size, ri.key, ri.project_key, coalesce(e.owed_keys = ` + architectFactOnly + `, false),
	       %[2]s, e.xmin::text
	from ranked r
	cross join lateral (select candidate.*, candidate.xmin from events candidate where candidate.id = r.id limit 1) e
	left join issues i on i.key = e.issue_key
	left join artifacts ar on ar.id = e.artifact_id
	left join issues ai on ai.key = ar.issue_key
	left join projects p on p.key = e.project_key
	left join issues ri on e.issue_key is null and e.artifact_id is null and e.project_key is null
	  and e.type = any($3::text[]) and ri.key = e.payload ->> 'issue'
	where r.sendable - r.due::int < $1
	order by r.first, r.id
`

func readBatch(ctx context.Context, deps Deps) (pending []pendingEvent, stopped, excluded bool, err error) {
	return deps.lanes.reserve(func(inFlight []string) ([]pendingEvent, bool, error) {
		return readRows(ctx, deps, inFlight)
	})
}

func readRows(ctx context.Context, deps Deps, inFlight []string) (pending []pendingEvent, stopped bool, err error) {
	deps.lanes.lock()
	defer deps.lanes.unlock()
	query := readBatchSQL
	if deps.ControllerDeliveryGate {
		query = readBatchWithArchitectHandoversSQL
	}
	rows, err := deps.Store.Pool.Query(ctx, query, batchSize, inFlight, model.RecordEventTypes, recordLanePrefix, controllerFeedOwnerPrefix)
	if err != nil {
		return nil, false, fmt.Errorf("read the outbox's batch: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var item pendingEvent
		var actor, payload, refused []byte
		var destinations []pgtype.Text
		var owner, recordKey, recordProject *string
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
			&item.architectOnly,
			&item.architectHandoverSubjects,
			&item.rowVersion,
		); err != nil {
			item.failure = fmt.Errorf("read event: %w", err)
			item.failureLog = "dispatch outbox: read event"
			item.due = true
			pending = append(pending, item)
			stopped = true
			continue
		}
		if owner != nil {
			item.owner = *owner
			if item.event.Type == model.ControllerFeedEventType {
				item.owner = controllerFeedOwnerPrefix + item.owner
			}
		}
		if recordKey != nil && recordProject != nil {
			item.record = &recordIssue{key: *recordKey, project: *recordProject}
			item.owner = recordLanePrefix + strconv.FormatInt(item.event.ID, 10)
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
			} else {
				item.event, item.asksUnfollow = asPublished(item.event)
				if refused != nil {
					if err := json.Unmarshal(refused, &item.refused); err != nil {
						item.failure = fmt.Errorf("decode event refused destinations: %w", err)
						item.failureLog = "dispatch outbox: decode event refused destinations"
					}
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
