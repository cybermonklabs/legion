package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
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
	undecoded      error
	record         *recordIssue
	mayBeSent      bool
	asksUnfollow   bool
	reachesNobody  bool
	anyPrivate     bool
	somebodyMisses bool
	roleTriedFor   map[string]float64
	readAt         time.Time
	earlierTrace   bool
	protected      access.ProtectedProjects
	// replacesLimited says that the event's answer took the place of a limited member's, which the event carries too.
	replacesLimited bool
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

type routing struct {
	route    *string
	claimant string
}

// protectionUnread stands for the columns of access.ProtectedProjectsSQL and access.LoginsSQL, and for replacesLimited, in a
// read whose events are not sent.
const protectionUnread = `'{}'::text[], false, null::text[], null::jsonb, false`

func eventRowsSQL(from, recordTypes, protection string) string {
	return eventRowsWithPayloadSQL(from, recordTypes, "*", "e.payload", "e.payload ->> 'issue'", protection)
}

func eventRowsWithPayloadSQL(from, recordTypes, columns, payload, recordKey, protection string) string {
	return `
	select e.id, coalesce(i.last_seq, ar.last_seq, p.last_seq, 0),
	       e.issue_key, e.artifact_id::text, coalesce(e.project_key, i.project_key, ar.project_key, ''),
	       e.seq, e.type, e.actor, e.notify, e.created_at, ` + payload + `, e.attempt_count,
	       e.published_destinations, e.refused_destinations, coalesce(ar.slug, ''), coalesce(i.route, ai.route),
	       ` + recipients.IssueSessionClaimantSQL + `,
	       coalesce(e.issue_key, e.artifact_id::text, e.project_key), r.due, r.next_attempt_at, r.candidates,
	       r.window_size, ri.key, ri.project_key, ` + eventRecipientsSQL + `,
	       ` + access.AnyPrivateProjectSQL + `, ` + access.SomebodyMissesSQL("coalesce(e.project_key, i.project_key, ar.project_key, ri.project_key)") + `,
	       ` + roleTriedForSQL + `,
	       e.attempt_count <> 0 or coalesce(cardinality(e.published_destinations), 0) <> 0
	           or coalesce(e.refused_destinations, '{}'::jsonb) <> '{}'::jsonb,
	       ` + protection + `
	from ` + from + ` r
	cross join lateral (select ` + columns + ` from event_delivery where id = r.id limit 1) e
	left join issues i on i.key = e.issue_key
	left join artifacts ar on ar.id = e.artifact_id
	left join issues ai on ai.key = ar.issue_key
	left join projects p on p.key = e.project_key
	left join issues ri on e.issue_key is null and e.artifact_id is null and e.project_key is null
	  and e.type = any(` + recordTypes + `::text[]) and ri.key = ` + recordKey + `
`
}

const dueBatchCTEs = `
	with held as materialized (
		select exists (
			select from duty_holds
			where name = $5 and holder = $6 and token_write = $7 and expires_at > now()
		) as mine
	), fresh as (
		select id, owner, next_attempt_at, feed
		from event_delivery_outstanding
		where (select mine from held) and next_attempt_at is null
		  and (case when feed then $4 else '' end || coalesce(owner, '')) <> all($2::text[])
		  and ($3 || id::text) <> all($2::text[])
		order by id
		limit $1
	), retried as (
		select id, owner, next_attempt_at, feed
		from event_delivery_outstanding
		where (select mine from held) and next_attempt_at is not null
		  and (case when feed then $4 else '' end || coalesce(owner, '')) <> all($2::text[])
		  and ($3 || id::text) <> all($2::text[])
		  and next_attempt_at <= now()
		order by next_attempt_at, id
		limit $1
	), due as (
		select id, owner, next_attempt_at, feed from fresh
		union all
		select id, owner, next_attempt_at, feed from retried
	)`

const readBatchDueSQL = dueBatchCTEs + `
	select exists (select from due)
`

var readBatchSQL = dueBatchCTEs + `, owners as (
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
			from event_delivery_outstanding e
			where e.owner = o.owner and e.feed = o.feed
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
	), ` + access.HiddenProjectsCTE + `, ` + access.LimitedPeopleCTE + eventRowsSQL("ranked", "$8",
	access.ProtectedProjectsSQL("item.subject_project", "item.owner", "item.target_project_keys", "item.copied_project_keys")+`,
	       `+eventLoginsSQL("coalesce(e.project_key, i.project_key, ar.project_key, ri.project_key)")+`,
	       exists (select from limited_people replaced where replaced.email = `+replacedAnswererSQL+`)`) + `
	cross join lateral (
		select subject_project, owner, target_project_keys, copied_project_keys from events where id = r.id limit 1
	) item
	` + eventShownJoin + `
	where r.sendable - r.due::int < $1
	order by r.first, r.id
`

var eventShownJoin = access.ShownJoin(askrows.EventAskersSQL("e.id"), askrows.EventCommentersSQL, askrows.EventQuotedSQL)

const replacedAnswererSQL = `public.user_threads_login(e.payload->'previous_answer'->>'user')`

func eventLoginsSQL(project string) string {
	return access.LoginsSQL(askrows.EventWriterLoginsSQL, "array["+replacedAnswererSQL+"]", project)
}

// Catch-up rows describe prior deliveries and decide nothing; including them would add copies.
const eventRecipientsSQL = `exists (select from event_recipients_written w where w.event_id = e.id),
	       (select jsonb_agg(jsonb_build_object('addressee_kind', r.addressee_kind, 'addressee', r.addressee, 'reason', r.reason,
	                                            'follows_thread', r.follows_thread, 'undecided', r.place < 0)
	                         order by abs(r.place), r.addressee_kind, r.addressee)
	        from event_recipients r where r.event_id = e.id and r.reason <> '` + model.RecipientReasonPublished + `')`

type eventRecipient struct {
	Kind      string `json:"addressee_kind"`
	Addressee string `json:"addressee"`
	Reason    string `json:"reason"`
	Follows   bool   `json:"follows_thread"`
	Undecided bool   `json:"undecided"`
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
	pending, stopped, err = readDueEvents(ctx, deps, holder, inFlight)
	if err != nil {
		return nil, false, err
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

// readDueEvents uses one snapshot for the due check and projection, including the
// publisher hold and the database clock if the projection waits on an event lock.
func readDueEvents(ctx context.Context, deps Deps, holder uuid.UUID, inFlight []string) (pending []pendingEvent, stopped bool, err error) {
	readAt := deps.now()
	args := []any{batchSize, inFlight, recordLanePrefix, controllerFeedOwnerPrefix, publisherHold, holder, deps.take}
	var due bool
	first := &pgx.Batch{}
	first.Queue(readBatchDueSQL, args...).QueryRow(func(row pgx.Row) error { return row.Scan(&due) })
	snapshot, err := deps.Store.Pool.ReadSnapshot(ctx, first)
	if err != nil {
		return nil, false, fmt.Errorf("check for due outbox events: %w", err)
	}
	defer snapshot.Release(ctx)
	if !due {
		return nil, false, nil
	}
	rows, err := snapshot.Query(ctx, readBatchSQL, append(args, model.RecordEventTypes)...)
	if err != nil {
		return nil, false, fmt.Errorf("read the outbox's batch: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		item, scanned := scanEvent(rows)
		item.readAt = readAt
		if scanned {
			item.mayBeSent = deps.prior.mayInclude(item.event.ID)
			if item.undecoded != nil && item.due {
				deps.log().Error("dispatch outbox: decode event payload", "event_id", item.event.ID, "event_type", item.event.Type, "error", item.undecoded)
			}
		} else {
			stopped = true
		}
		pending = append(pending, item)
	}
	rows.Close()
	if err := rows.Err(); err != nil && !stopped {
		return nil, false, fmt.Errorf("read the outbox's batch: %w", err)
	}
	return pending, stopped, nil
}

func decodeStoredPayload(kind string, raw []byte) (any, error) {
	payload, err := model.DecodeEventPayload(kind, raw)
	if err != nil {
		return model.UndecodedEventPayload(raw), err
	}
	return payload, nil
}

func scanEvent(rows pgx.Rows) (item pendingEvent, scanned bool) {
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
		&item.somebodyMisses,
		&item.roleTriedFor,
		&item.earlierTrace,
		&item.protected.Keys,
		&item.protected.Undecided,
		&item.protected.Login,
		&item.protected.Own,
		&item.replacesLimited,
	); err != nil {
		item.failure = fmt.Errorf("read event: %w", err)
		item.failureLog = "dispatch outbox: read event"
		item.due = true
		return item, false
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
			return item, true
		}
		item.destinations = append(item.destinations, destination.String)
	}
	if err := json.Unmarshal(actor, &item.event.Actor); err != nil {
		item.failure = fmt.Errorf("decode event actor: %w", err)
		item.failureLog = "dispatch outbox: decode event actor"
		return item, true
	}
	item.event.Payload, item.undecoded = decodeStoredPayload(item.event.Type, payload)
	item.event, item.asksUnfollow = asPublished(item.event)
	if refused != nil {
		if err := json.Unmarshal(refused, &item.refused); err != nil {
			item.failure = fmt.Errorf("decode event refused destinations: %w", err)
			item.failureLog = "dispatch outbox: decode event refused destinations"
		}
	}
	if item.failure == nil {
		if err := decodeRecipients(recorded, &item.recipients); err != nil {
			item.failure = fmt.Errorf("decode event recipients: %w", err)
			item.failureLog = "dispatch outbox: decode event recipients"
		}
	}
	return item, true
}
