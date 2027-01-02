package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/recipients"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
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
	private        bool
	somebodyMisses bool
	roleTriedFor   map[string]float64
	readAt         time.Time
	earlierTrace   bool
	protected      access.ProtectedProjects
	// replacesLimited says that the event's answer took the place of a limited member's, which the event carries too.
	replacesLimited             bool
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

const batchProjectSQL = `coalesce(e.project_key, i.project_key, ar.project_key, ri.project_key)`

const controllerFeedOwnerPrefix = "controller-feed:"

type routing struct {
	route    *string
	claimant string
}

const architectFactOnly = `array['` + model.OwedIssueArchitect + `']`

// architectOnlyEvent finds the event that e stands for when the event is owed to the issue's
// architect alone. The partial index event_delivery_state_owed_issue_architect_only (migration
// 20270102021635) holds those rows and no others, so for any other event the claim pays a probe
// that finds no entry and reads no row of events. It reads event_delivery_state and events by id,
// not event_delivery: a join of the outstanding rows to event_delivery made the claim read events
// whole (TestTheClaimSkipsPendingCommandsAndBackedOffRows). Until the background job has built the
// index, the probe reads the state by its primary key and checks owed_keys on the row.
const architectOnlyEvent = `select from event_delivery_state owed_state join events a on a.id = owed_state.id
	where owed_state.id = e.id and owed_state.owed_keys = ` + architectFactOnly
const architectFactEligibility = `not exists (` + architectOnlyEvent + `
	and not exists (` + selectIssueArchitect + `a.issue_key` + eligibleIssueArchitect
const architectFactReady = architectFactEligibility + `))`
const architectFactNotOwed = `not exists (` + architectOnlyEvent + `)`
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

var readBatchSQL = readBatchQuery(architectFactReady, "null::text[]", "null::jsonb")
var readBatchWithArchitectHandoversSQL = readBatchQuery(architectHandoverFactReady,
	"case when e.issue_key is not null and e.notify then array("+architectHandoverSubjectsSQL+") end",
	"case when e.issue_key is not null and e.notify then ("+architectReoffersSQL+") end")
var readBatchBeforeArchitectCustodySQL = readBatchQuery(architectFactNotOwed, "null::text[]", "null::jsonb")

func readBatchQuery(architectReady, handovers, reoffers string) string {
	return strings.NewReplacer("%[1]s", architectReady, "%[2]s", handovers, "%[3]s", reoffers).Replace(readBatchTemplate)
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
	       ` + access.AnyPrivateProjectSQL + `, ` + access.PrivateProjectSQL(batchProjectSQL) + `, ` + access.SomebodyMissesSQL(batchProjectSQL) + `,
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

var readBatchTemplate = `
	with held as materialized (
		select exists (
			select from duty_holds
			where name = $6 and holder = $7 and token_write = $8 and expires_at > now()
		) as mine
	), fresh as (
		select id, owner, next_attempt_at, feed
		from event_delivery_outstanding e
		where (select mine from held) and next_attempt_at is null
		  and (case when feed then $5 else '' end || coalesce(owner, '')) <> all($2::text[])
		  and ($4 || id::text) <> all($2::text[])
		  and %[1]s
		order by id
		limit $1
	), retried as (
		select id, owner, next_attempt_at, feed
		from event_delivery_outstanding e
		where (select mine from held) and next_attempt_at is not null
		  and (case when feed then $5 else '' end || coalesce(owner, '')) <> all($2::text[])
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
			from event_delivery_outstanding e
			where e.owner = o.owner and e.feed = o.feed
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
	), ` + access.HiddenProjectsCTE + `, ` + access.LimitedPeopleCTE + eventRowsSQL("ranked", "$3",
	access.ProtectedProjectsSQL("item.subject_project", "item.owner", "item.target_project_keys", "item.copied_project_keys")+`,
	       `+eventLoginsSQL("coalesce(e.project_key, i.project_key, ar.project_key, ri.project_key)")+`,
	       exists (select from limited_people replaced where replaced.email = `+replacedAnswererSQL+`),
	       coalesce(e.owed_keys = `+architectFactOnly+`, false), %[2]s, %[3]s,
	       coalesce((select s.xmin::text from event_delivery_state s where s.id = e.id), '')`) + `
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
	WhileHeld bool   `json:"-"`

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
	readAt := deps.now()
	rows, err := deps.Store.Pool.Query(ctx, query, batchSize, inFlight, model.RecordEventTypes, recordLanePrefix, controllerFeedOwnerPrefix,
		publisherHold, holder, deps.take)
	if err != nil {
		return nil, false, fmt.Errorf("read the outbox's batch: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var architectOnly bool
		var handovers []string
		var reoffers []architectReoffer
		var rowVersion string
		item, scanned := scanEvent(rows, &architectOnly, &handovers, &reoffers, &rowVersion)
		item.readAt = readAt
		item.architectOnly, item.architectHandoverSubjects, item.architectReoffers = architectOnly, handovers, reoffers
		item.rowVersion, item.architectCustodyUnavailable = rowVersion, architectCustodyUnavailable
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

func decodeStoredPayload(kind string, raw []byte) (any, error) {
	payload, err := model.DecodeEventPayload(kind, raw)
	if err != nil {
		return model.UndecodedEventPayload(raw), err
	}
	return payload, nil
}

func scanEvent(rows pgx.Rows, extra ...any) (item pendingEvent, scanned bool) {
	var actor, payload, refused, recorded []byte
	var destinations []pgtype.Text
	var owner, recordKey, recordProject *string
	if err := rows.Scan(append([]any{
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
		&item.protected.Login,
		&item.protected.Own,
		&item.replacesLimited,
	}, extra...)...); err != nil {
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
