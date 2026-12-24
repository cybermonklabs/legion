package sessionanswers

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Position is where an answers read took up to in the event log, which its cursor carries to the
// next read (Changes). ID is the newest event at or below the read's horizon, every event at or
// below which is final, 0 for a log that held none; CreatedAt is that event's created_at, which
// tells the event from another the id names once the log is reset. Unsettled is the oldest time
// from which the session's rows of event_recipients, of events the reader may read, can still
// change below ID after the read took the position, zero where none can (positionQuery): the
// outbox's lookup path and the catch-up pass write such a row after its event, with no event that
// an after read walks. A post's own delivery intent changes the list only at events that name the
// post, its own and its attempt's receipt (pendingIntents), so no intent keeps a position unsettled.
type Position struct {
	ID        int64
	CreatedAt time.Time
	Unsettled time.Time
}

// Change is what an after read answers: the items it touched that the session's list renders now,
// at their current words and in the list's order; the items it touched that the session reached
// and its list no longer renders, by kind and id; and the position the next read takes up from.
type Change struct {
	Changed []model.SessionAnswer
	Removed []model.SessionAnswerRef
	Next    Position
}

// ErrCursorStale is a cursor with incompatible membership semantics or one the event log no longer
// holds: its event is gone, the id names an event of another created_at, the following events reach
// before the read's window, or more events follow it than an after read walks (maxAfterEvents).
var ErrCursorStale = errors.New("the answers cursor names a place the event log no longer holds")

// ErrCursorMalformed is a text no answers read wrote as a cursor.
var ErrCursorMalformed = errors.New("not a cursor an answers read answered")

var cursorPattern = regexp.MustCompile(`^(0|[1-9][0-9]{0,18})\.(0|[1-9][0-9]{0,18})(?:\.([1-9][0-9]{0,18}))?$`)

const cursorPrefix = "r1:"

// Cursor is the text of the position a client hands back as ?after= (ParseCursor). It is opaque to
// a client: only this package reads it.
func (p Position) Cursor() string {
	cursor := cursorPrefix + strconv.FormatInt(p.ID, 10) + "." + strconv.FormatInt(microseconds(p.CreatedAt), 10)
	if !p.Unsettled.IsZero() {
		cursor += "." + strconv.FormatInt(microseconds(p.Unsettled), 10)
	}
	return cursor
}

// ParseCursor refuses a well-formed cursor with incompatible membership semantics as ErrCursorStale
// and malformed text as ErrCursorMalformed.
func ParseCursor(cursor string) (Position, error) {
	text, current := strings.CutPrefix(cursor, cursorPrefix)
	parts := cursorPattern.FindStringSubmatch(text)
	if parts == nil {
		return Position{}, ErrCursorMalformed
	}
	var numbers [3]int64
	for index, part := range parts[1:] {
		if part == "" {
			continue
		}
		number, err := strconv.ParseInt(part, 10, 64)
		if err != nil {
			return Position{}, ErrCursorMalformed
		}
		numbers[index] = number
	}
	if !current {
		return Position{}, ErrCursorStale
	}
	return Position{ID: numbers[0], CreatedAt: fromMicroseconds(numbers[1]), Unsettled: fromMicroseconds(numbers[2])}, nil
}

func microseconds(at time.Time) int64 {
	if at.IsZero() {
		return 0
	}
	return at.UnixMicro()
}

func fromMicroseconds(us int64) time.Time {
	if us == 0 {
		return time.Time{}
	}
	return time.UnixMicro(us).UTC()
}

// positionQuery reads the position at the horizon $1 (Position) for after reads that render the
// window from $2 (Changes' since), as the viewer $3 reads them (access.VisibilityArgument): the
// newest event at or below the horizon, read backward along the primary key, and the oldest of the
// times from which a session's rows can still change below it. Each is the time of an event the
// viewer may read (readableEvent): the viewer's list never holds another, and its time in the
// cursor would tell the viewer of an item it may not see.
//
//   - A person's event of the five types at or below it that the outbox has not published, read
//     through the outbox's own index of the events it has not published (events_outbox_owner,
//     which holds every unpublished event that is no pending subscription command, migration
//     20261101143203), a handful where the outbox keeps up: the outbox's lookup path records the
//     rows of an older build's event at each attempt that it records (outbox.recordBatch), and the
//     catch-up pass records the rows of an older build's unpublished events too.
//   - A person's published event of the five types at or below it that the catch-up pass has not
//     passed, marked or not: an older outbox can publish a marked event to a session its commit-time
//     rows do not name. Both published arms stop at the later of that window's start and Window
//     before the cursor's event, since an after read re-reads no older row. The cursored arm also
//     bounds published_at from below through events_person_words_published; with no cursor, the
//     oldest candidate is read through events_person_words_with_declines. Marks are not evidence
//     that catch-up cannot add a row, and maintenance removes old marks altogether.
var positionQuery = `
	select coalesce(p.id, 0), p.created_at, least(u.unpublished, c.uncaught, n.uncursored)
	from (select 1) one
	left join lateral (
		select e.id, e.created_at from events e where e.id <= $1 order by e.id desc limit 1
	) p on true
	cross join lateral (
		select greatest($2::timestamptz, p.created_at - ` + fmt.Sprintf("interval '%d seconds'", int64(Window/time.Second)) + `) as event_from
	) f
	cross join lateral (
		select min(e.created_at) as unpublished
		from events e
		where e.published_at is null and (e.payload ->> 'pending') is distinct from 'true'
		  and ` + personWords + `
		  and e.id <= $1 and ` + readableEvent("$3") + `
	) u
	cross join lateral (
		select min(e.created_at) as uncaught
		from event_recipients_catch_up k
		join events e on (e.published_at, e.id) > (k.published_at, k.event_id)
		where ` + personWords + `
		  and e.published_at is not null and e.id <= $1
		  and e.published_at >= f.event_from and e.created_at >= f.event_from
		  and ` + readableEvent("$3") + `
	) c
	left join lateral (
		select e.created_at as uncursored
		from events e
		where not exists (select from event_recipients_catch_up)
		  and ` + personWords + `
		  and e.published_at is not null and e.id <= $1
		  and e.created_at >= f.event_from and ` + readableEvent("$3") + `
		order by e.created_at limit 1
	) n on true`

// readableEvent is the SQL predicate, on the event e, that the viewer viewer may read what e
// carries, as the list reads its posts (readablePost, readableMessage): an event of no owner, as a
// direct message's is, or one whose owner's project the viewer sees, or a session's file that
// belongs to no project.
func readableEvent(viewer string) string {
	return `(e.issue_key is null and e.artifact_id is null and e.project_key is null or exists (
			select from (select 1) one
			left join issues ei on ei.key = e.issue_key
			left join artifacts ea on ea.id = e.artifact_id
			where ` + access.ConversationFilePostClause("coalesce(e.project_key, ei.project_key, ea.project_key)", "ea.session_id", viewer) + `))`
}

// PositionAt is the position at horizon, an event id at or below which every event is final (api's
// sinceHorizon), for an answers list as viewer reads it, as a read of the present takes it before it
// reads the list: a row that changes after this read reached the list's read, or changes from the
// position's Unsettled on. since is the start of the window the cursor's after reads render
// (Changes' since), not a full read's own start: an after read lists an item from that window
// whatever start the read that took its cursor named. An after read takes its next position in its
// own snapshot (Changes).
func PositionAt(ctx context.Context, db queryRower, viewer model.Viewer, horizon int64, since time.Time) (Position, error) {
	var position Position
	var createdAt, unsettled *time.Time
	if err := db.QueryRow(ctx, positionQuery, horizon, since, access.VisibilityArgument(viewer)).Scan(&position.ID, &createdAt, &unsettled); err != nil {
		return Position{}, fmt.Errorf("read the answers position at event %d: %w", horizon, err)
	}
	if createdAt != nil {
		position.CreatedAt = createdAt.UTC()
	}
	if unsettled != nil {
		position.Unsettled = unsettled.UTC()
	}
	return position, nil
}

// queryRower is what PositionAt reads through: a pool, or an after read's transaction.
type queryRower interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// cursorCheckQuery reads what the event log holds at the cursor's event $1: that event's
// created_at, the created_at of the first event after it, and how many events follow it up to the
// horizon $2, counted along the primary key to at most $3 (maxAfterEvents + 1).
const cursorCheckQuery = `
	select (select e.created_at from events e where e.id = $1),
	       (select e.created_at from events e where e.id > $1 order by e.id limit 1),
	       (select count(*) from (select from events e where e.id > $1 and e.id <= $2 limit $3) walked)`

// touchedQuery lists the items an after read touched, by kind and id: 'ask' for an ask's answer
// and decline, 'comment' and 'message'. It reads two sources.
//
// The events after the cursor's event $1 up to the horizon $2, read along the primary key, of any
// type and any actor: every event whose payload names an item or what an item renders from. An
// ask's events name the ask (its answer, its decline, its wording, its owner), and an
// ask.edited or a change of its followers names every comment in its thread too, which renders
// the ask's question and whether the session owns the ask; a comment's or a suggestion's events
// name the comment, and a mention's receipt (comment.delivery) the comment it delivered; a
// message's events name the message and the message it replies to, whose command outcome a reply
// decides, and a delivery's receipt, an accept and a withdrawal name the message delivered. The
// read names an event's items whoever wrote it and wherever the outbox published it, so it is held
// to no topic: the edit of a comment a mention delivered reaches only the comment's route, and a
// retraction a document's settlement writes reaches only the ask's followers, yet either changes
// what a session the comment or the answer reached reads. Which items are the session's is the
// render's to say (renderQuery, reachQuery).
//
// The session's own events, the session $4 their actor, change items their payloads name only
// through a row: a follow-up under a command's waiting notice decides the command's outcome, so
// a message the session writes names its parent's in_reply_to too, read through messages; a
// comment the session writes in an ask's thread makes the session a follower of the ask
// (asks.PlanFollowAuthor), which writes no ask.follower_added, so it names the ask and its thread;
// a session that renews another session's approval request hands it back (ask.handed_back) and
// follows it with no ask.follower_added either, so each of the session's own events of an ask
// names the ask's thread; and a session's reply to a mention brings the mentioned comment into
// its list (the reply route pins the mention's attempt to the session and marks it sent), which
// its comment.answered names only as answers. These arms read own, the walked events of the types
// they read whose actor is the session.
//
// The session's rows of event_recipients can change with no event the walk reads: the outbox's
// lookup path and the catch-up pass write the rows of an event at or below the cursor's event after
// the read that took the cursor, and such a row counts only once its event is published or its copy
// reached the session's subject (recipientsArm, publishedToSession), which no event marks either.
// So the walk names the items of the session's rows of such events at or below the cursor's event
// that the write did not record at its commit, of an event_at from $3 on, the cursor's Unsettled
// held to the window (null reads none, readTouched), read through event_recipients_session as the
// full read reads the session's window, from $3 rather than from the window's start. An event whose
// copy reached the session while it owes others holds the cursor's Unsettled until it is published,
// so each after read until then names its item again, as the list renders it. A row the write
// recorded at its commit, of an event at or below the cursor's, was read with its event by the read
// that took the cursor, so reading it again would name an item that did not change, on every after
// read while the catch-up pass lags the event's publish and holds the cursor's Unsettled. The rows
// that did not change are named too, which the render then names as the list renders them. The
// session's delivery intents need no read of their own: a post's own intent changes the list only
// at the post's event and at its attempt's receipt, both of which name the post, and a Retry's or
// an adoption's intent lists nothing (pendingIntents).
var touchedQuery = `
	with logged as materialized (
		select e.type, e.actor, e.payload from events e where e.id > $1 and e.id <= $2
	), own as (
		select type, payload from logged
		where actor->>'kind' = 'session' and actor->>'id' = $4
		  and (type in ('message.created', 'message.answered', 'comment.created', 'comment.answered')
		       or (type like 'ask.%' and type not in ('ask.follower_added', 'ask.follower_removed')))
	), named as (
		select 'ask' as kind, payload->>'id' as id from logged
		where type like 'ask.%' and type not in ('ask.follower_added', 'ask.follower_removed')
		union all
		select 'ask', payload->>'ask_id' from logged where type in ('ask.follower_added', 'ask.follower_removed')
		union all
		select 'thread', payload->>'id' from logged where type = 'ask.edited'
		union all
		select 'thread', payload->>'ask_id' from logged where type in ('ask.follower_added', 'ask.follower_removed')
		union all
		select 'comment', payload->>'id' from logged
		where (type like 'comment.%' and type <> 'comment.delivery') or type like 'suggestion.%'
		union all
		select 'comment', payload->>'comment_id' from logged where type = 'comment.delivery'
		union all
		select 'message', payload->>'id' from logged
		where type in ('message.created', 'message.answered', 'message.edited', 'message.deleted')
		union all
		select 'message', payload->>'in_reply_to' from logged where type in ('message.created', 'message.answered')
		union all
		select 'message', payload->>'message_id' from logged
		where type in ('message.delivery', 'message.accepted', 'message.withdrawn')
		union all
		select 'message', p.in_reply_to::text
		from own o join messages p on p.id::text = o.payload->>'in_reply_to'
		where o.type in ('message.created', 'message.answered') and p.in_reply_to is not null
		union all
		select k.kind, o.payload->>'ask_id'
		from own o cross join (values ('ask'), ('thread')) k(kind)
		where o.type in ('comment.created', 'comment.answered')
		union all
		select 'comment', payload->>'answers' from own where type = 'comment.answered'
		union all
		select 'thread', payload->>'id' from own where type like 'ask.%'
		union all
		select case when e.type in ('ask.answered', 'ask.resolved') then 'ask'
		            when e.type = 'comment.created' then 'comment' else 'message' end,
		       e.payload->>'id'
		from event_recipients r
		join events e on e.id = r.event_id
		where r.addressee_kind = '` + model.RecipientKindSession + `' and r.person_words
		  and r.addressee = $4 and r.event_at >= $3 and r.event_id <= $1 and not r.at_commit
		  and ` + publishedToSession("$4") + `
	)
	select kind, id from named where kind <> 'thread' and id is not null
	union
	select 'comment', c.id::text from comments c
	where c.ask_id::text in (select id from named where kind = 'thread' and id is not null)`

// touchedEvents reads the events that name the items an after read touched, by those ids alone:
// $3 the touched asks, $4 the touched comments, $5 the touched messages, each kind through the
// index of its events' payload ids, by the types of that index's predicate: events_ask_payload_id
// (migration 0030), events_comment_created_id, events_message_state. reached says whether the
// event is one of query's S1 for the session: a row of event_recipients addresses the session $1
// as a session, of a person's words, from the window's start $2, written at the event's commit or,
// any other row, of an event that is published or whose copy reached the session's subject
// (recipientsArm, publishedToSession), read by event_recipients_key, whose md5(addressee) the test
// names. The test sits in the select list, and touchedSources materializes these rows before it
// reads it, so none of it reaches the scan, whose where clause then implies the predicate of no
// partial index of events that it could AND in and read whole: a where clause that held the
// person's actor implies those of events_person_words_destinations and
// events_person_words_with_declines, which hold the session's whole window, and one that held the
// asks' types to ask.answered and ask.resolved implies that of events_issue_ask_turns, which holds
// every ask turn of every issue.
var touchedEvents = touchedEventsOf(`('ask.opened', 'ask.answered', 'ask.resolved', 'ask.edited')`, "$3") + `
		union all` + touchedEventsOf(`('comment.created')`, "$4") + `
		union all` + touchedEventsOf(`('message.created', 'message.answered', 'message.edited', 'message.deleted')`, "$5")

// touchedEventsOf is touchedEvents' read of the events of types whose payload id is one of ids.
func touchedEventsOf(types, ids string) string {
	return `
		select e.type, e.payload->>'id' as id, e.payload->'resolution' as resolution,
		       exists (select from event_recipients r
		               where r.event_id = e.id and r.addressee_kind = '` + model.RecipientKindSession + `'
		                 and md5(r.addressee) = md5($1) and r.addressee = $1
		                 and r.person_words and r.event_at >= $2
		                 and (r.at_commit or ` + publishedToSession("$1") + `)) as reached
		from events e
		where e.type in ` + types + ` and e.payload->>'id' = any(` + ids + `::text[])`
}

// touchedFilter holds the delivery and intent arms of itemSources to the touched items: the
// mentions to the touched comments $6, read by comment_deliveries' primary key, the message
// deliveries to the touched messages $7, read by message_deliveries' primary key, the failed
// receipts to the touched messages $5, and the pending intents to the touched comments $6 and
// messages $7, read by delivery_intents_attempt.
var touchedFilter = sourceFilter{
	mentions:       ` and cd.comment_id = any($6::uuid[])`,
	deliveries:     ` and md.message_id = any($7::uuid[])`,
	failedReceipts: ` and e.payload->>'message_id' = any($5::text[])`,
	mentionIntents: ` and i.post_id = any($6::uuid[])`,
	messageIntents: ` and i.post_id = any($7::uuid[])`,
}

// touchedSources is the sources of query held to the touched items: $1 the session, $2 the
// window's start, and $3 to $7 the touched items (touchedEvents, touchedFilter). Its S1 is the
// touched events that reached the session.
func touchedSources(commandOutcomes bool) string {
	return `
	with touched_events as materialized (
		` + touchedEvents + `
	), reached_by_destination as (
		select type, id, resolution from touched_events where reached
	), ` + itemSources(presentAnswerEvents, commandOutcomes, false, touchedFilter)
}

// renderStatement renders the touched items the session's list holds, as query renders its
// window: every row query would read for a touched item, and no other.
func renderStatement(commandOutcomes bool) string {
	return touchedSources(commandOutcomes) + itemRows("$8", false) + itemOrder
}

// reachStatement lists the touched items the session reached, by kind and id, that the list held
// at the read that took the cursor or at an event since: each its sources name that a person
// wrote, whatever the list renders of it, since the list renders a person's words alone
// (itemRows); each touched comment or message with a delivery intent to the session that its own
// write committed (ownWrite), whose attempt is pending or moved since the cursor, since while that
// attempt was pending the intent listed it and once the attempt left pending it no longer does -
// but no command a person sent to the session itself, which no intent lists (noDirectCommand); and
// each touched comment or message of which the session holds an attempt that reached it
// (reachedSession) and moved since the cursor, read by comment_deliveries' and message_deliveries'
// primary keys: such an attempt listed its item while it was taken, and once the session fails it
// no other source names it - a command, or a mention a Retry's attempt delivered. An attempt moved
// since the cursor where the events after the cursor's event $9 up to the horizon $10 hold its
// receipt (comment.delivery, message.delivery), which every writer that moves an attempt commits
// beside the move (movedSinceTheCursor). An attempt that left pending at or below the cursor's
// event and holds its state since listed its item at that read only if a source still lists it,
// and the after read its receipt touched named any removal already, so reaching through it would
// name removed an item the list no longer held. The walk reads its events along events_pkey,
// materialized as touchedQuery's is, so the planner tests the receipts' types on the walked rows
// rather than read a partial index of every event of those types. A Retry's or an adoption's intent
// listed no item (pendingIntents). Answers and declines are a person's already (a row of a
// person's words); a comment or a message is read by its id through comments_id_text or
// messages_id_text for its author. A reached item the caller may read, but the list does not
// render, is one it no longer holds.
func reachStatement(commandOutcomes bool) string {
	return touchedSources(commandOutcomes) + `, receipts as materialized (
		select receipt_walk.type, receipt_walk.payload from events receipt_walk
		where receipt_walk.id > $9 and receipt_walk.id <= $10
	), moved as (
		select type, coalesce(payload->>'comment_id', payload->>'message_id') as post_id,
		       payload->>'target' as target, payload->>'attempt' as attempt
		from receipts where type in ('comment.delivery', 'message.delivery')
	)
	select x.kind, x.id
	from (
		select 'answer' as kind, id from answer_ids
		union all
		select 'declined', id from decline_ids
	) x join asks a on a.id::text = x.id` + postOwnerJoins("a", false) + `
	where ` + readablePost("$8", false) + `
	union all
	select 'comment', x.id
	from (
		select id from comment_ids
		union
		select i.post_id::text from delivery_intents i
		where i.target = 'session:' || $1 and i.post_kind = '` + model.IntentPostComment + `'
		  and i.post_id = any($6::uuid[]) and i.created_at >= $2 - interval '1 hour'` + ownWrite + `
		  and ((` + mentionAttempt + `) = '` + model.DeliveryStatePending + `'
		       or ` + movedSinceTheCursor("comment.delivery", "i.post_id", "i.target", "i.attempt") + `)
		union
		select cd.comment_id::text from comment_deliveries cd
		where cd.comment_id = any($6::uuid[]) and cd.session_id = $1 and cd.created_at >= $2 - interval '1 hour'
		  and ` + reachedSession("cd") + `
		  and ` + movedSinceTheCursor("comment.delivery", "cd.comment_id", "cd.target", "cd.attempt") + `
	) x join comments c on c.id::text = x.id` + postOwnerJoins("c", false) + `
	where c.author->>'kind' = 'user' and ` + readablePost("$8", false) + `
	union all
	select 'message', x.id
	from (
		select id from message_ids
		union all
		select id from failed_receipt_ids
		union all
		select i.post_id::text from delivery_intents i
		where i.target = 'session:' || $1 and i.post_kind in ('` + model.IntentPostMessage + `', '` + model.IntentPostBroadcast + `')
		  and i.post_id = any($7::uuid[]) and i.created_at >= $2 - interval '1 hour'` + ownWrite + noDirectCommand + `
		  and ((` + messageAttempt + `) = '` + model.DeliveryStatePending + `'
		       or ` + movedSinceTheCursor("message.delivery", "i.post_id", "", "i.attempt") + `)
		union all
		select md.message_id::text from message_deliveries md
		where md.message_id = any($7::uuid[]) and md.session_id = $1 and md.created_at >= $2 - interval '1 hour'
		  and ` + reachedSession("md") + `
		  and ` + movedSinceTheCursor("message.delivery", "md.message_id", "", "md.attempt") + `
	) x join messages m on m.id::text = x.id
	left join issues i on i.key = m.issue_key
	where m.author->>'kind' = 'user' and ` + readableMessage("$8", false)
}

// reachedSession is the SQL predicate, on the delivery attempt that the alias attempt names, of an
// attempt that reached the session: its envelope_id is set, by a send or a queue that landed (api's
// settleRelayIntent, queueForUnknownSession); its duplicate is set, by a send or a queue that a
// frame under the same key had already landed for; or its reply_id is set, by the session's reply.
// An attempt that failed at its resolution or its send has none of the three, nor has one only
// accepted, which no source lists while it is pending.
func reachedSession(attempt string) string {
	return `(` + attempt + `.envelope_id is not null or ` + attempt + `.duplicate or ` + attempt + `.reply_id is not null)`
}

// movedSinceTheCursor is the SQL predicate that holds where reachStatement's walk since the cursor
// holds a receipt of the type receipt for the attempt that the SQL expressions post and attempt
// key, and target too for a mention's attempt, whose key holds it (an empty target tests none).
func movedSinceTheCursor(receipt, post, target, attempt string) string {
	condition := `exists (select from moved where moved.type = '` + receipt + `'
		         and moved.post_id = ` + post + `::text and moved.attempt = ` + attempt + `::text`
	if target != "" {
		condition += ` and moved.target = ` + target
	}
	return condition + `)`
}

var (
	renderQuery        = renderStatement(false)
	commandRenderQuery = renderStatement(true)
	reachQuery         = reachStatement(false)
	commandReachQuery  = reachStatement(true)
)

// Changes is session's after read: what changed in its answers since the read that took the
// position after, up to horizon upTo, an event id at or below which every event is final. Each item
// an event after after.ID names (touchedQuery), and each item of the session's rows below it that
// can have changed since that read (after.Unsettled), is rendered as List renders it with since as
// the window's start: rendered, it is Changed; not rendered but reached by the session through one
// of List's sources, it is Removed. An item a change reached through no event that names it - the
// title of its issue, the name of its document - keeps what the session last read until the
// session reads its whole list again, and so does an item whose delivery attempt or intent a
// process of an older build changes with no receipt or event, such as an older build's reply to a
// mention whose comment.answered a successor session wrote. A horizon below after.ID, a process
// whose horizon is behind the one that answered the cursor, reads up to after.ID: every event at or
// below it was final then.
//
// It refuses a cursor the log no longer holds (ErrCursorStale): one whose event is gone or has
// another created_at, one whose log after it reaches back before since, which is no window the
// read renders, and one that more than maxAfterEvents events follow up to upTo (checkCursor). It
// reads in one repeatable-read snapshot, which every event at or below upTo is in, so the next
// position's Unsettled covers each row this read did not see settled.
func Changes(ctx context.Context, pool *store.Pool, viewer model.Viewer, session string, after Position, upTo int64, since time.Time, commandOutcomes bool) (Change, error) {
	upTo = max(upTo, after.ID)
	var change Change
	err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error
		if err = checkCursor(ctx, tx, after, upTo, since); err != nil {
			return err
		}
		if change.Next, err = PositionAt(ctx, tx, viewer, upTo, since); err != nil {
			return err
		}
		touched, err := readTouched(ctx, tx, session, after, upTo, since)
		if err != nil {
			return err
		}
		if touched.empty() {
			return nil
		}
		change.Changed, change.Removed, err = renderTouched(ctx, tx, viewer, session, since, touched, after.ID, upTo, commandOutcomes)
		return err
	})
	if err != nil {
		return Change{}, fmt.Errorf("read session %q answers after %s: %w", session, after.Cursor(), err)
	}
	if change.Changed == nil {
		change.Changed = []model.SessionAnswer{}
	}
	if change.Removed == nil {
		change.Removed = []model.SessionAnswerRef{}
	}
	return change, nil
}

// maxAfterEvents is the most events an after read walks past its cursor; a cursor further behind
// the horizon is refused as stale, and the caller reads the whole list. The read's cost follows
// the events it walks (touchedQuery reads each, of any type) and the items they name (the render
// reads each), not the ids they span, so a bound in ids would not bound it: production's event
// ids are sparse, about a hundred to an event, but come in dense bursts. Measured on production's
// event mix, a walk of 250 events cost at most half the cheapest full read of a session's list,
// whether one event in three named an item, as in a burst of comments, or almost none; 500 events
// cost about as much as that full read. In a unit test on this package's answers fixture, where
// three events in four named an item, 250 events cost about what the full read of the fixture's
// reader did (18.0 ms against 16.9 ms), so the bound must not be raised.
const maxAfterEvents = 250

// checkCursor refuses after where the log no longer holds it, or where more than maxAfterEvents
// events follow it up to upTo (ErrCursorStale).
func checkCursor(ctx context.Context, tx pgx.Tx, after Position, upTo int64, since time.Time) error {
	var createdAt, next *time.Time
	var following int64
	if err := tx.QueryRow(ctx, cursorCheckQuery, after.ID, upTo, maxAfterEvents+1).Scan(&createdAt, &next, &following); err != nil {
		return fmt.Errorf("read the cursor's event: %w", err)
	}
	switch {
	case after.ID > 0 && createdAt == nil:
		return fmt.Errorf("%w: the log holds no event %d", ErrCursorStale, after.ID)
	case after.ID > 0 && createdAt.UnixMicro() != after.CreatedAt.UnixMicro():
		return fmt.Errorf("%w: event %d was created at %s, not %s", ErrCursorStale, after.ID, createdAt.UTC(), after.CreatedAt)
	case next != nil && next.Before(since):
		return fmt.Errorf("%w: the event after %d was created at %s, before %s", ErrCursorStale, after.ID, next.UTC(), since)
	case following > maxAfterEvents:
		return fmt.Errorf("%w: more than %d events follow event %d up to the horizon %d, more than an after read walks",
			ErrCursorStale, maxAfterEvents, after.ID, upTo)
	}
	return nil
}

// touchedItems are the ids touchedQuery named, by kind.
type touchedItems struct {
	asks, comments, messages []string
}

func (t touchedItems) empty() bool {
	return len(t.asks) == 0 && len(t.comments) == 0 && len(t.messages) == 0
}

// readTouched lists the items touchedQuery names after after, up to upTo. It re-reads the
// session's rows from after's Unsettled, but from no earlier than since or than Window before
// after's event.
func readTouched(ctx context.Context, tx pgx.Tx, session string, after Position, upTo int64, since time.Time) (touchedItems, error) {
	var rowsFrom *time.Time
	if !after.Unsettled.IsZero() {
		rowsFrom = new(notBefore(after.Unsettled, since, after.CreatedAt.Add(-Window)))
	}
	rows, err := tx.Query(ctx, touchedQuery, after.ID, upTo, rowsFrom, session)
	if err != nil {
		return touchedItems{}, fmt.Errorf("read the touched items: %w", err)
	}
	var touched touchedItems
	var kind, id string
	if _, err := pgx.ForEachRow(rows, []any{&kind, &id}, func() error {
		switch kind {
		case "ask":
			touched.asks = append(touched.asks, id)
		case "comment":
			touched.comments = append(touched.comments, id)
		case "message":
			touched.messages = append(touched.messages, id)
		}
		return nil
	}); err != nil {
		return touchedItems{}, fmt.Errorf("read the touched items: %w", err)
	}
	return touched, nil
}

// renderTouched renders touched as List does (renderQuery) and names each touched item the session
// reached that the render left out (reachQuery), whose delivery attempts it reads as moved by the
// receipts after the cursor's event cursor up to the horizon upTo, in kind and id order
// (compareRefs).
//
// Both statements run under their generic plans, for the transaction alone (plan_cache_mode
// force_generic_plan): planning the render costs several times running it for a few touched
// items, and PostgreSQL plans a prepared statement afresh for each of a connection's first five
// runs, and for every run after them where it prices the generic plan dearer than the plans made
// for the values. With the generic plan a connection plans each statement once. That plan reads
// the touched items by their ids (TestAnAfterReadRendersTheTouchedItemsByTheirIDs).
func renderTouched(ctx context.Context, tx pgx.Tx, viewer model.Viewer, session string, since time.Time, touched touchedItems, cursor, upTo int64, commandOutcomes bool) ([]model.SessionAnswer, []model.SessionAnswerRef, error) {
	render, reach := renderQuery, reachQuery
	if commandOutcomes {
		render, reach = commandRenderQuery, commandReachQuery
	}
	arguments := []any{
		session, since,
		touched.asks, touched.comments, touched.messages, uuids(touched.comments), uuids(touched.messages),
		access.VisibilityArgument(viewer),
	}
	batch := &pgx.Batch{}
	batch.Queue(`select set_config('plan_cache_mode', 'force_generic_plan', true)`)
	var items []model.SessionAnswer
	batch.Queue(render, arguments...).Query(func(rows pgx.Rows) error {
		var err error
		items, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.SessionAnswer, error) {
			return scan(row, session)
		})
		return err
	})
	var reachedRefs []model.SessionAnswerRef
	batch.Queue(reach, append(arguments, cursor, upTo)...).Query(func(rows pgx.Rows) error {
		var err error
		reachedRefs, err = pgx.CollectRows(rows, pgx.RowToStructByPos[model.SessionAnswerRef])
		return err
	})
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return nil, nil, fmt.Errorf("render the touched items: %w", err)
	}
	named := make(map[model.SessionAnswerRef]bool, len(items)+len(reachedRefs))
	for _, item := range items {
		named[model.SessionAnswerRef{Kind: item.Kind, ID: item.ID}] = true
	}
	var removed []model.SessionAnswerRef
	for _, ref := range reachedRefs {
		if !named[ref] {
			named[ref] = true
			removed = append(removed, ref)
		}
	}
	slices.SortFunc(removed, compareRefs)
	return items, removed, nil
}

// compareRefs orders refs by kind, then by id.
func compareRefs(a, b model.SessionAnswerRef) int {
	return cmp.Or(strings.Compare(a.Kind, b.Kind), strings.Compare(a.ID, b.ID))
}

// uuids is each of ids that is a UUID, as the delivery tables key their items: an event's payload
// can name an id that is none, which no delivery row holds.
func uuids(ids []string) []uuid.UUID {
	parsed := make([]uuid.UUID, 0, len(ids))
	for _, id := range ids {
		if value, err := uuid.Parse(id); err == nil {
			parsed = append(parsed, value)
		}
	}
	return parsed
}

func notBefore(at time.Time, floors ...time.Time) time.Time {
	for _, floor := range floors {
		if at.Before(floor) {
			at = floor
		}
	}
	return at
}
