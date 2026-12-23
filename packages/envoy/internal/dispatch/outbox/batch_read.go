package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox/threadreach"
)

// A batch's read: the rows of pending events it plans from, each with its owner's routing and
// last_seq, read out whole before anything is sent (readBatch). batch.go plans and sends them.

// pendingEvent is one row of a batch, read out before anything is published: an open cursor holds
// its pooled connection until it closes, and publishing a batch reads followers and authors through
// the same pool, so the rows are drained first and the work done after.
type pendingEvent struct {
	event model.Event
	owner string
	// due is whether the event may be sent now: it was never tried, or its back-off has passed.
	// An event that is not due is read only as a blocker of its owner's later events
	// (planChains): it is never sent, and the record writes nothing for it but what it owes now
	// and the owner's last_seq it read (owed_keys, owed_seq, owedAgain).
	due bool
	// nextAttempt is when an event that is not due falls due, on the database's clock.
	nextAttempt  *time.Time
	attempts     int
	destinations []string
	// refused is the event's refused_destinations: each subject NATS refused for good, with the
	// error it was refused with (sendState refused). The event sends nothing to it again.
	refused map[string]string
	slug    string
	routing routing
	// candidates are the owner's events that are due and that the batch's choice of owners found
	// (readBatch), and windowSize how many of the owner's events the batch read before it kept the
	// first batchSize due ones: a candidate a window read whole does not hold is one past it.
	candidates []int64
	windowSize int
	// ownerSeq is the owner's last_seq as the batch's read saw it (readBatchSQL): the read sees
	// every event of the owner with a seq at most this and the routing they were written with, and
	// every event written after it has a higher one. The record writes it beside what the event
	// owes (events.owed_seq, recordBatch), so a copy of a mention reads whether a write came after
	// that record (model.MentionCopyHolderSQL). It is read beside the event's id, before every
	// column a row can fail to scan, so a row that did not scan has it too (readRows).
	ownerSeq int
	// failure is why the row cannot be published as it was read - it did not scan, or its actor or
	// payload JSON did not decode - and failureLog is the predicate it reports under. Such an
	// event has no destinations: it is backed off, and holds back no other event.
	failure    error
	failureLog string
	// record is the issue a Legion record row (model.RecordEventTypes) is about, nil for every
	// other row and for a record whose issue is gone. The row is one no issue owns, so the event
	// keeps no issue key and no project, and every path that reads those sees an ownerless row;
	// only its owner (recordLanePrefix) and its envelope read this.
	record *recordIssue
}

// recordIssue is the issue a record row names in its payload (`issue`), as readBatchSQL joins it:
// its key and its project, which the record's subject names (contracts.DispatchRecordSubject) and
// the event it carries states as issue_key and project.
type recordIssue struct {
	key     string
	project string
}

// recordLanePrefix is the prefix of a record row's lane key, "record-event:" + the event's id
// (readRows): each record is a chain of its own, which one batch holds in flight at a time, and
// readBatchSQL leaves a row another batch holds alone by this key ($4).
const recordLanePrefix = "record-event:"

const controllerFeedLanePrefix = "controller-feed:"
const controllerFeedLaneSQL = `type = '` + model.ControllerFeedEventType + `'`

// routing is what the batch read off the event's issue when it publishes, not what it was when the
// event was written: the owner's route (the issue's, or the issue's whose document the event is
// about), and the session holding the issue's claim ("" when the issue is unclaimed or a person
// holds it, since a person has no Envoy topic). Every batch reads them again (readBatchSQL), so a
// retry after the route or the claim moved reaches the new destination.
type routing struct {
	route    *string
	claimant string
}

// Controller feeds and ordinary events have separate candidate budgets and owner prefixes.
// Otherwise a vacant project's feed backlog could fill every candidate or its ordinary batch.
// Both lanes use the events' physical owner and keep their own id order.
//
// readBatchSQL chooses a batch and reads it, writing nothing. It chooses owners that have a due
// event in each lane: the lowest-id events never tried and the earliest back-offs now due
// (events_outbox_delivery_lane_due). Each chosen owner reads its own unpublished events in id
// order (events_outbox_delivery_lane_owner), up to batchSize, due or not. An event not due holds
// back only the later events that still need its destinations. A row with no owner is read alone.
// The read leaves out the lane keys $2 names, the lanes the
// batches running beside this one hold in flight (lanes), so no two batches ever take one owner
// and an owner waiting on a send holds back only its own events; nor a record row whose lane key
// ($4, recordLanePrefix, and its id) $2 names. A pending subscription command
// (api/subscribers.go) is in no index this reads, and neither is a backed-off event of an owner
// the batch does not choose. The pending predicate matches the indexes so Postgres can use them.
//
// The first batchSize due rows set the budget, in id order within each delivery lane and alternating
// between lanes while both have work. An owner's earlier non-due rows may be read as blockers.
// The choice carries only each row's id and back-off: the event's
// own columns, and the issue (its route and claim, routing), document and project columns a
// publish needs, are joined onto the kept rows, the owner's last_seq among them (ownerSeq), read
// in this same statement and so as of the routing it reads. The event's id and that last_seq are
// its first two columns, which no row fails to scan, so a row that fails a later one is known by
// both (readRows). A kept row's event is read by its id in a lateral subquery with a limit, which
// Postgres does not flatten into a join, so each is one lookup of events_pkey: as a join, the
// planner, which expects many more kept rows than a batch keeps, merges them with a walk of every
// event's id.
//
// A Legion record row (a type of $3, model.RecordEventTypes) has no owner column, so it is read
// as every ownerless row is; its last two columns are the key and project of the issue its
// payload names (recordIssue), null for every other row and for a record whose issue is gone.
const readBatchSQL = `
	with fresh as (
		select w.*, lane.feed
		from (values (false), (true)) lane(feed)
		cross join lateral (
			select id, coalesce(issue_key, artifact_id::text, project_key) as owner, next_attempt_at
			from events
			where published_at is null and next_attempt_at is null
			  and (payload ->> 'pending') is distinct from 'true'
			  and (` + controllerFeedLaneSQL + `) = lane.feed
			  and ((case when lane.feed then $5 else '' end) || coalesce(issue_key, artifact_id::text, project_key, '')) <> all($2::text[])
			  and ($4 || id::text) <> all($2::text[])
			order by id
			limit $1
		) w
	), retried as (
		select w.*, lane.feed
		from (values (false), (true)) lane(feed)
		cross join lateral (
			select id, coalesce(issue_key, artifact_id::text, project_key) as owner, next_attempt_at
			from events
			where published_at is null and next_attempt_at is not null
			  and (payload ->> 'pending') is distinct from 'true'
			  and (` + controllerFeedLaneSQL + `) = lane.feed
			  and ((case when lane.feed then $5 else '' end) || coalesce(issue_key, artifact_id::text, project_key, '')) <> all($2::text[])
			  and ($4 || id::text) <> all($2::text[])
			  and next_attempt_at <= now()
			order by next_attempt_at, id
			limit $1
		) w
	), due as (
		select id, owner, next_attempt_at, feed from fresh
		union all
		select id, owner, next_attempt_at, feed from retried
	), owners as (
		select owner, feed, min(id) as first, array_agg(id order by id) as candidates
		from due
		where owner is not null
		group by owner, feed
		order by row_number() over (partition by feed order by min(id)), feed
		limit $1
	), chosen as (
		select o.first, o.candidates, w.id, w.next_attempt_at, o.feed
		from owners o
		cross join lateral (
			select e.id, e.next_attempt_at
			from events e
			where coalesce(e.issue_key, e.artifact_id::text, e.project_key) = o.owner
			  and e.published_at is null
			  and (e.payload ->> 'pending') is distinct from 'true'
			  and (` + controllerFeedLaneSQL + `) = o.feed
			order by e.id
			limit $1
		) w
		union all
		select d.id, array[d.id], d.id, d.next_attempt_at, d.feed
		from due d
		where d.owner is null
	), ranked as (
		select chosen.*,
		       (next_attempt_at is null or next_attempt_at <= now()) as due,
		       count(*) filter (where next_attempt_at is null or next_attempt_at <= now())
		           over (partition by feed order by id) as lane_sendable,
		       count(*) over (partition by first) as window_size
		from chosen
	), balanced as (
		select ranked.*,
		       count(*) filter (where due)
		           over (order by lane_sendable - due::int, feed, id) as sendable
		from ranked
	)
	select e.id, coalesce(i.last_seq, ar.last_seq, p.last_seq, 0),
	       e.issue_key, e.artifact_id::text, coalesce(e.project_key, i.project_key, ar.project_key, ''),
	       e.seq, e.type, e.actor, e.notify, e.created_at, e.payload, e.attempt_count,
	       e.published_destinations, e.refused_destinations, coalesce(ar.slug, ''), coalesce(i.route, ai.route),
	       ` + threadreach.IssueSessionClaimantSQL + `,
	       coalesce(e.issue_key, e.artifact_id::text, e.project_key), r.due, r.next_attempt_at, r.candidates,
	       r.window_size, ri.key, ri.project_key
	from balanced r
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

// readBatch reads a batch (readBatchSQL), in owner order and each owner's events in id order. It
// writes no row. stopped reports a row that failed to scan, which ends pgx's cursor: the rows after
// it are not read, and the batch is the rows before it and that row, backed off. The read leaves
// the owners the batches running beside this one hold alone, and takes the owners of the rows it
// read, both under the lanes' one lock (lanes.reserve): publishBatch gives each of them back.
// excluded reports that owners were left out of it, which the scan reads as a batch that may have
// read past their events (batchResult.excluded).
func readBatch(ctx context.Context, deps Deps) (pending []pendingEvent, stopped, excluded bool, err error) {
	return deps.lanes.reserve(func(inFlight []string) ([]pendingEvent, bool, error) {
		return readRows(ctx, deps, inFlight)
	})
}

// readRows is readBatch's statement, run with no other batch's statement beside it (lanes), and
// its rows drained before it gives the gate back: an open cursor holds one of the outbox pool's
// two connections.
func readRows(ctx context.Context, deps Deps, inFlight []string) (pending []pendingEvent, stopped bool, err error) {
	deps.lanes.lock()
	defer deps.lanes.unlock()
	rows, err := deps.Store.Pool.Query(ctx, readBatchSQL, batchSize, inFlight, model.RecordEventTypes, recordLanePrefix, controllerFeedLanePrefix)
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
		); err != nil {
			// pgx scans positionally and treats a failure as fatal to the cursor, so this row ends
			// the batch and rows.Err() below repeats the same error. e.id and the owner's last_seq
			// are the first two columns, which no row fails to scan - a created_at of infinity, which
			// no time.Time holds, fails a later one - so the row is known by both: it is carried on
			// as a failure, backed off like any other event that cannot be published, and recorded
			// as of that last_seq owing nothing (owedKeys), so it holds no copy of a mention.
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
				item.owner = controllerFeedLanePrefix + item.owner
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
			} else if refused != nil {
				if err := json.Unmarshal(refused, &item.refused); err != nil {
					item.failure = fmt.Errorf("decode event refused destinations: %w", err)
					item.failureLog = "dispatch outbox: decode event refused destinations"
				}
			}
		}
		pending = append(pending, item)
	}
	// Closed before anything else reads the pool: a cursor still open holds one of its
	// connections, and a caller asking for a second is refused (poolguard.ErrNestedAcquire). Close is
	// idempotent, so the deferred one above still stands.
	rows.Close()
	if err := rows.Err(); err != nil && !stopped {
		return nil, false, fmt.Errorf("read the outbox's batch: %w", err)
	}
	return pending, stopped, nil
}
