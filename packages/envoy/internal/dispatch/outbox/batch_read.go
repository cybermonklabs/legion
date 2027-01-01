package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox/threadreach"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
)

type pendingEvent struct {
	event                       model.Event
	owner                       string
	due                         bool
	nextAttempt                 *time.Time
	attempts                    int
	destinations                []string
	refused                     map[string]string
	slug                        string
	routing                     routing
	candidates                  []int64
	windowSize                  int
	ownerSeq                    int
	failure                     error
	failureLog                  string
	record                      *recordIssue
	mayBeSent                   bool
	asksUnfollow                bool
	reachesNobody               bool
	anyPrivate                  bool
	somebodyMisses              bool
	architectOnly               bool
	architectCustodyUnavailable bool
	rowVersion                  string

	architectHandoverSubjects []string
	architectReoffers         []architectReoffer
}

type architectReoffer struct {
	Subject  string `json:"subject"`
	StreamID string `json:"stream_id"`
	Sequence uint64 `json:"sequence"`
	Due      bool   `json:"due"`
}

func (e *pendingEvent) project() string {
	if e.record != nil {
		return e.record.project
	}
	return e.event.Project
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
const architectFactNotOwed = `e.owed_keys is distinct from ` + architectFactOnly
const architectHandoverSubjectsSQL = `select r.subject from public.outbox_architect_returns r
	where r.event_id = e.id and r.handover and r.processed_at is not null`

var architectHandoverFactReady = architectFactEligibility + `
	and not exists (` + architectHandoverSubjectsSQL + ` and ` + subjectnames.AgentSessionSQL("r.subject") + ` = h.session)))`

const architectReoffersSQL = `
	select jsonb_agg(jsonb_build_object('subject', latest.subject, 'stream_id', latest.stream_id,
		'sequence', latest.stream_sequence, 'due', latest.returned_at <= now() - interval '1 minute'))
	from (
		select distinct on (r.subject) r.subject, r.stream_id, r.stream_sequence, r.returned_at
		from public.outbox_architect_returns r
		where r.event_id = e.id and r.retry_reason is not null and r.processed_at is not null
		order by r.subject, r.returned_at desc, r.stream_id desc, r.stream_sequence desc
	) latest`

var readBatchSQL = fmt.Sprintf(readBatchTemplate, architectFactReady, "null::text[]", "null::jsonb")
var readBatchWithArchitectHandoversSQL = fmt.Sprintf(readBatchTemplate, architectHandoverFactReady,
	"case when e.issue_key is not null and e.notify then array("+architectHandoverSubjectsSQL+") end",
	"case when e.issue_key is not null and e.notify then ("+architectReoffersSQL+") end")
var readBatchBeforeArchitectCustodySQL = fmt.Sprintf(readBatchTemplate, architectFactNotOwed, "null::text[]", "null::jsonb")

var readBatchTemplate = `
	with held as materialized (
		select exists (
			select from duty_holds
			where name = $6 and holder = $7 and token_write = $8 and expires_at > now()
		) as mine
	), fresh as (
		select id, coalesce(issue_key, artifact_id::text, project_key) as owner, next_attempt_at, ` + controllerFeedSQL + ` as feed
		from events e
		where (select mine from held) and published_at is null and next_attempt_at is null
		  and (payload ->> 'pending') is distinct from 'true'
		  and ` + inFlightOwnerSQL + ` <> all($2::text[])
		  and ($4 || id::text) <> all($2::text[])
		  and %[1]s
		order by id
		limit $1
	), retried as (
		select id, coalesce(issue_key, artifact_id::text, project_key) as owner, next_attempt_at, ` + controllerFeedSQL + ` as feed
		from events e
		where (select mine from held) and published_at is null and next_attempt_at is not null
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
	       r.window_size, ri.key, ri.project_key, ` + access.AnyPrivateProjectSQL + `, ` + access.SomebodyMissesSQL("coalesce(e.project_key, i.project_key, ar.project_key, ri.project_key)") + `,
	       coalesce(e.owed_keys = ` + architectFactOnly + `, false), %[2]s, %[3]s, e.xmin::text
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

func readBatch(ctx context.Context, deps Deps, holder uuid.UUID) (pending []pendingEvent, stopped, excluded bool, err error) {
	return deps.lanes.reserve(func(inFlight []string) ([]pendingEvent, bool, error) {
		return readRows(ctx, deps, holder, inFlight)
	})
}

func readRows(ctx context.Context, deps Deps, holder uuid.UUID, inFlight []string) (pending []pendingEvent, stopped bool, err error) {
	deps.lanes.lock()
	defer deps.lanes.unlock()
	query := readBatchSQL
	var architectCustodyUnavailable bool
	if deps.ControllerDeliveryGate {
		ready, err := architectCustodyReady(ctx, deps.Store.Pool)
		if err != nil {
			return nil, false, fmt.Errorf("read whether architect custody is available: %w", err)
		}
		if ready {
			query = readBatchWithArchitectHandoversSQL
		} else {
			query = readBatchBeforeArchitectCustodySQL
			architectCustodyUnavailable = true
		}
	}
	rows, err := deps.Store.Pool.Query(ctx, query, batchSize, inFlight, model.RecordEventTypes, recordLanePrefix, controllerFeedOwnerPrefix,
		publisherHold, holder, deps.take)
	if err != nil {
		return nil, false, fmt.Errorf("read the outbox's batch: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		item := pendingEvent{architectCustodyUnavailable: architectCustodyUnavailable}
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
			&item.anyPrivate,
			&item.somebodyMisses,
			&item.architectOnly,
			&item.architectHandoverSubjects,
			&item.architectReoffers,
			&item.rowVersion,
		); err != nil {
			item.failure = fmt.Errorf("read event: %w", err)
			item.failureLog = "dispatch outbox: read event"
			item.due = true
			pending = append(pending, item)
			stopped = true
			continue
		}
		item.mayBeSent = deps.prior.mayInclude(item.event.ID)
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
			} else {
				var decodeErr error
				item.event.Payload, decodeErr = model.DecodeEventPayload(item.event.Type, payload)
				if decodeErr != nil {
					if item.due {
						deps.log().Error("dispatch outbox: decode event payload", "event_id", item.event.ID, "event_type", item.event.Type, "error", decodeErr)
					}
					item.event.Payload = model.UndecodedEventPayload(payload)
				}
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
	if len(pending) == 0 {
		var held bool
		if err := deps.Store.Pool.QueryRow(ctx, `
			select exists (select from duty_holds where name = $1 and holder = $2 and token_write = $3)
		`, publisherHold, holder, deps.take).Scan(&held); err != nil {
			return nil, false, fmt.Errorf("read the publisher hold's take: %w", err)
		}
		if !held {
			return nil, false, errNotTheHolder
		}
	}
	return pending, stopped, nil
}
