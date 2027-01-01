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
	"github.com/sjawhar/envoy/internal/dispatch/recipients"
)

type pendingEvent struct {
	event          model.Event
	owner          string
	due            bool
	nextAttempt    *time.Time
	attempts       int
	destinations   []string
	marked         bool
	recipients     []eventRecipient
	refused        map[string]string
	slug           string
	routing        routing
	candidates     []int64
	windowSize     int
	ownerSeq       int
	failure        error
	failureLog     string
	record         *recordIssue
	mayBeSent      bool
	asksUnfollow   bool
	reachesNobody  bool
	anyPrivate     bool
	private        bool
	somebodyMisses bool
	roleTriedFor   map[string]float64
	readAt         time.Time
	earlierTrace   bool
	protected      access.ProtectedProjects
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

// batchProjectSQL is the project of an event of readBatchSQL (pendingEvent.project).
const batchProjectSQL = `coalesce(e.project_key, i.project_key, ar.project_key, ri.project_key)`

const controllerFeedOwnerPrefix = "controller-feed:"
const controllerFeedSQL = `type = '` + model.ControllerFeedEventType + `'`
const inFlightOwnerSQL = `(case when ` + controllerFeedSQL + ` then $5 else '' end || coalesce(issue_key, artifact_id::text, project_key, ''))`

type routing struct {
	route    *string
	claimant string
}

var readBatchSQL = `
	with held as materialized (
		select exists (
			select from duty_holds
			where name = $6 and holder = $7 and token_write = $8 and expires_at > now()
		) as mine
	), fresh as (
		select id, coalesce(issue_key, artifact_id::text, project_key) as owner, next_attempt_at, ` + controllerFeedSQL + ` as feed
		from events
		where (select mine from held) and published_at is null and next_attempt_at is null
		  and (payload ->> 'pending') is distinct from 'true'
		  and ` + inFlightOwnerSQL + ` <> all($2::text[])
		  and ($4 || id::text) <> all($2::text[])
		order by id
		limit $1
	), retried as (
		select id, coalesce(issue_key, artifact_id::text, project_key) as owner, next_attempt_at, ` + controllerFeedSQL + ` as feed
		from events
		where (select mine from held) and published_at is null and next_attempt_at is not null
		  and (payload ->> 'pending') is distinct from 'true'
		  and ` + inFlightOwnerSQL + ` <> all($2::text[])
		  and ($4 || id::text) <> all($2::text[])
		  and next_attempt_at <= now()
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
	), ` + access.HiddenProjectsCTE + `
	select e.id, coalesce(i.last_seq, ar.last_seq, p.last_seq, 0),
	       e.issue_key, e.artifact_id::text, coalesce(e.project_key, i.project_key, ar.project_key, ''),
	       e.seq, e.type, e.actor, e.notify, e.created_at, e.payload, e.attempt_count,
	       e.published_destinations, e.refused_destinations, coalesce(ar.slug, ''), coalesce(i.route, ai.route),
	       ` + recipients.IssueSessionClaimantSQL + `,
	       coalesce(e.issue_key, e.artifact_id::text, e.project_key), r.due, r.next_attempt_at, r.candidates,
	       r.window_size, ri.key, ri.project_key, ` + eventRecipientsSQL + `,
	       ` + access.AnyPrivateProjectSQL + `, ` + access.PrivateProjectSQL(batchProjectSQL) + `, ` + access.SomebodyMissesSQL(batchProjectSQL) + `,
	       ` + roleTriedForSQL + `,
	       e.attempt_count <> 0 or coalesce(cardinality(e.published_destinations), 0) <> 0
	           or coalesce(e.refused_destinations, '{}'::jsonb) <> '{}'::jsonb,
	       ` + access.ProtectedProjectsSQL("e.subject_project", "e.owner", "e.target_project_keys", "e.copied_project_keys") + `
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

// The rows of a marked event are its recipients whoever recorded them: its write at the commit, or
// a holder of a later build that settles an event at its first read, which this build must obey
// while it can take the hold beside that one. Catch-up rows describe prior deliveries and decide
// nothing; including them would add copies.
const eventRecipientsSQL = `exists (select from event_recipients_written w where w.event_id = e.id),
	       (select jsonb_agg(jsonb_build_object('addressee_kind', r.addressee_kind, 'addressee', r.addressee, 'reason', r.reason,
	                                            'follows_thread', r.follows_thread)
	                         order by r.place, r.addressee_kind, r.addressee)
	        from event_recipients r where r.event_id = e.id and r.reason <> '` + model.RecipientReasonPublished + `')`

type eventRecipient struct {
	Kind      string `json:"addressee_kind"`
	Addressee string `json:"addressee"`
	Reason    string `json:"reason"`
	Follows   bool   `json:"follows_thread"`
	Place     int    `json:"-"`
	// Batched marks a row whose destination this batch reached by a fast batch's answer alone.
	Batched bool `json:"-"`

	try *roleTry
}

func decodeRecipients(raw []byte, recipients *[]eventRecipient) error {
	if raw == nil {
		return nil
	}
	return json.Unmarshal(raw, recipients)
}

func readBatch(ctx context.Context, deps Deps, holder uuid.UUID) (pending []pendingEvent, stopped, excluded bool, err error) {
	return deps.lanes.reserve(func(inFlight []string) ([]pendingEvent, bool, error) {
		return readRows(ctx, deps, holder, inFlight)
	})
}

func readRows(ctx context.Context, deps Deps, holder uuid.UUID, inFlight []string) (pending []pendingEvent, stopped bool, err error) {
	deps.lanes.lock()
	defer deps.lanes.unlock()
	readAt := deps.now()
	rows, err := deps.Store.Pool.Query(ctx, readBatchSQL, batchSize, inFlight, model.RecordEventTypes, recordLanePrefix, controllerFeedOwnerPrefix,
		publisherHold, holder, deps.take)
	if err != nil {
		return nil, false, fmt.Errorf("read the outbox's batch: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		item := pendingEvent{readAt: readAt}
		var actor, payload, refused, recorded []byte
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
			&item.marked,
			&recorded,
			&item.anyPrivate,
			&item.private,
			&item.somebodyMisses,
			&item.roleTriedFor,
			&item.earlierTrace,
			&item.protected.Keys,
			&item.protected.Undecided,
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
		if item.failure == nil {
			if err := decodeRecipients(recorded, &item.recipients); err != nil {
				item.failure = fmt.Errorf("decode event recipients: %w", err)
				item.failureLog = "dispatch outbox: decode event recipients"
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
