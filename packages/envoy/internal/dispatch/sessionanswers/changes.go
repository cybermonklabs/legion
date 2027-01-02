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
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Position is where an answers read took up to in the event log, which its cursor carries to the
// next read (Changes). ID is the newest event at or below the read's horizon, every event at or
// below which is final, 0 for a log that held none; CreatedAt is that event's created_at, which
// tells the event from another the id names once the log is reset. The list the cursor carries is
// the list as of ID (itemSources), which an after read reaches with no window (Changes): it names
// removed an item that list held whatever start the read's since gave its own list. Unsettled is
// the oldest time from which the session's rows of event_recipients, of events the reader may
// read, can still change below ID after the read took the position, but for one late write, zero
// where none can (positionQuery): the outbox's lookup path and the catch-up pass write such a row
// after its event, with no event that an after read walks. The late write is of a process that
// could not record a session's copy in time: it names the session and writes its row once the event
// is published (outbox's late_copies.go), and a position taken after the catch-up pass went by the
// event can miss it. A time of an event the reader may not read would tell the reader of it, so the
// position holds none, and a project that the reader gains after the position ends its cursor
// (Changes). A post's own delivery intent adds or removes its item only at events that name
// the post, its own and an attempt's receipt (pendingIntents), so no intent keeps a position
// unsettled. A Retry in another mode of an attempt that names no session yet changes that attempt
// in place, with no event: a full read shows the command outcome of the new mode at once, and an
// after read once an event names the post, as the attempt's receipt does.
type Position struct {
	ID        int64
	CreatedAt time.Time
	Unsettled time.Time
}

// Change is what an after read answers: the items it touched that the session's list renders now,
// at their current words and in the list's order; the items it touched that the list as of the
// cursor held and the list now does not, by kind and id; and the position the next read takes up
// from.
type Change struct {
	Changed []model.SessionAnswer
	Removed []model.SessionAnswerRef
	Next    Position
}

// ErrCursorStale is a cursor with incompatible membership semantics, one of a reader who has gained a
// project since, or one the event log no longer holds: its event is gone, the id names an event of
// another created_at, the following events reach before the read's window, or more events follow it
// than an after read walks (maxAfterEvents).
var ErrCursorStale = errors.New("the answers cursor names a place the event log no longer holds")

// ErrCursorMalformed is a text no answers read wrote as a cursor.
var ErrCursorMalformed = errors.New("not a cursor an answers read answered")

var cursorPattern = regexp.MustCompile(`^(0|[1-9][0-9]{0,18})\.(0|[1-9][0-9]{0,18})(?:\.([1-9][0-9]{0,18}))?$`)

const cursorPrefix = "r1:"

// Cursor is the text of the position a client hands back as ?after= (ParseCursor): r1: and the
// position's ID, CreatedAt and Unsettled, each time in microseconds, the last left out where zero.
// It is opaque to a client: only this package reads it.
func (p Position) Cursor() string {
	cursor := cursorPrefix + strconv.FormatInt(p.ID, 10) + "." + strconv.FormatInt(microseconds(p.CreatedAt), 10)
	if !p.Unsettled.IsZero() {
		cursor += "." + strconv.FormatInt(microseconds(p.Unsettled), 10)
	}
	return cursor
}

// ParseCursor refuses a well-formed cursor with incompatible membership semantics as ErrCursorStale
// and malformed text as ErrCursorMalformed: a cursor of the same parts with no prefix, which a
// build before r1 wrote, is stale.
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

// The times are of events on an issue or a file alone (readableEvent). Whether an unsent event is a
// person's of the five types is a column of unsent and not a test of its read: as a test it implies
// the predicate of events_person_words_with_declines, and the planner can then read that index whole.
var positionBounds = `
	from (select 1) one
	left join lateral (
		select e.id, e.created_at from events e where e.id <= $1 order by e.id desc limit 1
	) p on true
	cross join lateral (
		select greatest($2::timestamptz, p.created_at - ` + fmt.Sprintf("interval '%d seconds'", int64(Window/time.Second)) + `) as event_from
	) f`

var positionQueue = `
		with unsent as materialized (
			select e.created_at, e.issue_key, e.artifact_id, e.project_key, e.type, e.actor, e.caused_by, e.payload, (` + personWords + `) as person_words
			from event_delivery_outstanding q
			cross join lateral (
				select e.* from event_delivery e where e.id = q.id offset 0
			) e
			where q.id <= $1 and e.published_at is null and (e.payload ->> 'pending') is distinct from 'true'
			  and e.id <= $1
		)`

var positionUncaughtFilter = `
		from (select catch_up.published_at, catch_up.event_id from event_recipients_catch_up catch_up limit 1) k
		join event_delivery_published d on (d.published_at, d.id) > (k.published_at, k.event_id)
		cross join lateral (
			select e.* from event_delivery e where e.id = d.id offset 0
		) e
		where ` + personWords + `
		  and d.published_at is not null and e.id <= $1
		  and d.published_at >= f.event_from and e.created_at >= f.event_from
		  `

var positionUncursoredFilter = `
		from event_delivery_published d
		cross join lateral (
			select e.* from event_delivery e where e.id = d.id offset 0
		) e
		where not exists (select from event_recipients_catch_up)
		  and ` + personWords + `
		  and d.published_at is not null and e.id <= $1
		  and d.created_at >= f.event_from `

var positionUnpublished = `
	left join lateral (` + positionQueue + `
		select e.created_at as unpublished
		from (select * from unsent where person_words order by created_at offset 0) e
		where ` + readableEvent("$3") + `
		order by e.created_at limit 1
	) u on true`

var positionUncaught = `
	cross join lateral (
		select min(e.created_at) as uncaught` + positionUncaughtFilter + `and ` + readableEvent("$3") + `
	) c`

var positionUncursored = `
	left join lateral (
		select e.created_at as uncursored` + positionUncursoredFilter + `and ` + readableEvent("$3") + `
		order by d.created_at limit 1
	) n on true`

var unpublishedExists = `` + positionQueue + `
		select from unsent where person_words`

var uncaughtExists = `
		select
		from (select catch_up.published_at, catch_up.event_id from event_recipients_catch_up catch_up limit 1) k
		cross join lateral (
			select d.id from event_delivery_published d
			where (d.published_at, d.id) > (k.published_at, k.event_id)
			  and d.published_at is not null and d.published_at >= f.event_from
			order by d.published_at, d.id offset 0
		) d
		cross join lateral (
			select e.* from event_delivery e where e.id = d.id offset 0
		) e
		where ` + personWords + ` and e.id <= $1 and e.created_at >= f.event_from`

var uncursoredExists = `
		select
		from (
			select d.id from event_delivery_published d
			where d.published_at is not null and d.created_at >= f.event_from
			order by d.created_at offset 0
		) d
		cross join lateral (
			select e.* from event_delivery e where e.id = d.id offset 0
		) e
		where not exists (select from event_recipients_catch_up)
		  and ` + personWords + ` and e.id <= $1`

type positionBranch struct {
	value, join, exists string
}

var positionBranches = [...]positionBranch{
	{"u.unpublished", positionUnpublished, unpublishedExists},
	{"c.uncaught", positionUncaught, uncaughtExists},
	{"n.uncursored", positionUncursored, uncursoredExists},
}

var positionCandidates = positionSelection(false, 0)
var positionQueries = func() [1 << len(positionBranches)]string {
	var queries [1 << len(positionBranches)]string
	for mask := 1; mask < len(queries); mask++ {
		queries[mask] = positionSelection(true, mask)
	}
	return queries
}()
var positionQuery = positionQueries[len(positionQueries)-1]

func positionSelection(readVisibility bool, mask int) string {
	var fields, joins []string
	var prefix string
	if readVisibility {
		prefix = "\n\twith " + access.LimitedPeopleCTE
	}
	for i, branch := range positionBranches {
		switch {
		case !readVisibility:
			fields = append(fields, "exists ("+branch.exists+")")
		case mask&(1<<i) != 0:
			fields = append(fields, branch.value)
			joins = append(joins, branch.join)
		default:
			fields = append(fields, "null::timestamptz")
		}
	}
	selection := strings.Join(fields, ", ")
	if readVisibility {
		selection = "least(" + selection + ")"
	}
	return prefix + "\n\tselect coalesce(p.id, 0), p.created_at, " + selection + positionBounds + strings.Join(joins, "")
}

// readableEvent is the SQL predicate, on the event e, that e has an owner whose posts the viewer
// viewer may read, as the list judges a post (readablePost): the viewer sees the project of e's
// owner, or e's owner is a session's file that belongs to no project, unless that session is out of
// the viewer's sight (OutOfSight), and an event that shows words of a limited member only where an
// agent's login gets its item (loginJoin). It is false of an event with no owner, as a direct message's is,
// whoever may read the message (readableMessage): the outbox sends such an event to nobody, so no
// row of it is written after its commit and a cursor that waited for it would wait for nothing.
func readableEvent(viewer string) string {
	project, session := "coalesce(e.project_key, ei.project_key, ea.project_key)", "ea.session_id"
	return `exists (
			select from (select 1) one
			left join issues ei on ei.key = e.issue_key
			left join artifacts ea on ea.id = e.artifact_id
			` + access.ShownJoin(askrows.EventAskersSQL("null")) + outOfSightJoin(project, session, viewer) +
		loginJoin(askrows.EventWriterLoginsSQL+` || `+access.OthersLoginsSQL(`shown.authors`, viewer+`::jsonb->>'session'`), project, viewer) + `
			where ` + access.ConversationFilePostClause(project, session, viewer) + ` and out_of_sight.hides is null and not_for_login.hides is null)`
}

// PositionAt is the position at horizon, an event id at or below which every event is final (api's
// sinceHorizon), for an answers list as viewer reads it, as a read of the present takes it before it
// reads the list: a row that changes after this read reached the list's read, or changes from the
// position's Unsettled on. floor is the earliest start an after read renders (Changes' floor), not
// a full read's own start: an after read lists an item from that window whatever start the read
// that took its cursor named. An after read takes its next position in its own snapshot (Changes).
func PositionAt(ctx context.Context, db queryRower, viewer model.Viewer, horizon int64, floor time.Time) (Position, error) {
	return scanPosition(db.QueryRow(ctx, positionQuery, horizon, floor, access.VisibilityArgument(viewer)), horizon)
}

// The existence check and the visibility read see the same repeatable-read snapshot.
func positionInSnapshot(ctx context.Context, tx pgx.Tx, viewer model.Viewer, horizon int64, floor time.Time) (Position, error) {
	var position Position
	var createdAt *time.Time
	var present [len(positionBranches)]bool
	if err := tx.QueryRow(ctx, positionCandidates, horizon, floor).Scan(&position.ID, &createdAt, &present[0], &present[1], &present[2]); err != nil {
		return Position{}, fmt.Errorf("read the answers position candidates at event %d: %w", horizon, err)
	}
	var mask int
	for i, found := range present {
		if found {
			mask |= 1 << i
		}
	}
	if mask != 0 {
		return scanPosition(tx.QueryRow(ctx, positionQueries[mask], horizon, floor, access.VisibilityArgument(viewer)), horizon)
	}
	if createdAt != nil {
		position.CreatedAt = createdAt.UTC()
	}
	return position, nil
}

func scanPosition(row pgx.Row, horizon int64) (Position, error) {
	var position Position
	var createdAt, unsettled *time.Time
	if err := row.Scan(&position.ID, &createdAt, &unsettled); err != nil {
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
// (asks.FollowAuthor), which writes no ask.follower_added, so it names the ask and its thread;
// a session that renews another session's approval request hands it back (ask.handed_back) and
// follows it with no ask.follower_added either, so each of the session's own events of an ask
// names the ask's thread; and a session's reply to a mention brings the mentioned comment into
// its list (the reply route pins the mention's attempt to the session and marks it sent), which
// its comment.answered names only as answers. These arms read own, the walked events of the types
// they read whose actor is the session.
//
// The session's rows of event_recipients can change with no event the walk reads: the outbox and the
// catch-up pass write the rows of an event at or below the cursor's event after the read that took
// the cursor, on the lookup path once a copy of the event reached the session, and the row counts
// from its write (recipientsArm), which no event the walk reads marks. So the walk names the
// items of the session's rows of such events at or below the cursor's event that the write did not
// record at its commit, of an event_at from $3 on, the cursor's Unsettled held to the window (null
// reads none, readTouched), read through event_recipients_session as the full read reads the
// session's window, from $3 rather than from the window's start. An event whose copy reached the
// session while it owes others holds the cursor's Unsettled until it is published, so each after
// read until then names its item again, as the list renders it. A row the write recorded at its
// commit, of an event at or below the cursor's, was read with its event by the read that took the
// cursor, so reading it again would name an item that did not change, on every after read while
// the catch-up pass lags the event's publish and holds the cursor's Unsettled. The rows that did
// not change are named too, which the render then names as the list renders them. The session's
// delivery intents need no read of their own: a post's own intent adds or removes its item only at
// the post's event and at an attempt's receipt, both of which name the post, and a Retry's or an
// adoption's intent lists nothing (pendingIntents). A touched thread's comments are read by an
// array of the thread ids, which Postgres reads through comments_ask_id_text whatever it estimates
// of named: as a semi join it can hash every comment.
//
// An event of a direct message names nothing for a viewer $5 who may not read it (access.DirectEventClause): a message that they
// may read would come back unchanged, and that alone tells them that somebody they may not see answered it.
var touchedQuery = `
	with logged as materialized (
		select e.type, e.actor, e.payload from events e where e.id > $1 and e.id <= $2 and ` + readableDirectEvent("$5") + `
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
		  and r.addressee = $4 and r.event_at >= $3 and r.event_id <= $1 and not r.at_commit and ` + readableDirectEvent("$5") + `
	)
	select kind, id from named where kind <> 'thread' and id is not null
	union
	select 'comment', c.id::text from comments c
	where c.ask_id::text = any(array(select id from named where kind = 'thread' and id is not null))`

func readableDirectEvent(viewerParam string) string {
	return `(e.type not like 'message.%' or e.issue_key is not null
		or ` + access.DirectEventClause("e.type", `coalesce(e.payload->>'message_id', e.payload->>'id')`, viewerParam) + `)`
}

// touchedEvents reads the events that name the items an after read touched, by those ids alone:
// $3 the touched asks, $4 the touched comments, $5 the touched messages, each kind through the
// index of its events' payload ids, by the types of that index's predicate: events_ask_payload_id
// (migration 0030), events_comment_created_id, events_message_state. reached says whether the
// event is one of query's S1 for the session as of the position $9: a row of event_recipients
// addresses the session $1 as a session, of a person's words, from an hour before the window's
// start $2, of an answer's or a decline's event only at or below $9 (recipientsArm, answerBound),
// read by event_recipients_key, whose md5(addressee) the test names. The offset keeps that read a
// probe of each touched event's rows: without it Postgres can read the session's rows from that
// hour once, hashed by event, which from the reach's start, -infinity, is every row the session
// holds. The test sits in the select list, and touchedSources materializes these rows before it
// reads it, so none of it reaches the scan, whose where clause then implies the predicate of no
// partial index of events that it could AND in and read whole: a where clause that held the
// person's actor implies those of events_person_words_destinations and
// events_person_words_with_declines, which hold the
// session's whole window, and one that held the asks' types to ask.answered and ask.resolved
// implies that of events_issue_ask_turns, which holds every ask turn of every issue.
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
		                 and r.person_words and r.event_at >= ` + deliveredSince + `
		               offset 0) and ` + answerBound("e", "$9") + ` as reached
		from events e
		where e.type in ` + types + ` and e.payload->>'id' = any(` + ids + `::text[])`
}

// touchedFilter holds the delivery and intent arms of itemSources to the touched items: the
// mentions to the touched comments $6, read by comment_deliveries' primary key, the message
// deliveries to the touched messages $7, read by message_deliveries' primary key, the attempts
// that receipts after the position name to those of the touched comments $4 and messages $5, read
// by their posts through events_delivery_receipts (movedAttempts), the failed receipts to those of
// the touched messages $5, read by their messages through events_delivery_receipts
// (failedReceiptIDs), and the pending intents to the touched comments $6 and messages $7, read by
// delivery_intents_attempt.
var touchedFilter = sourceFilter{
	mentions:       ` and cd.comment_id = any($6::uuid[])`,
	deliveries:     ` and md.message_id = any($7::uuid[])`,
	movedPosts:     `$4::text[] || $5::text[]`,
	failedMessages: `$5::text[]`,
	mentionIntents: ` and i.post_id = any($6::uuid[])`,
	messageIntents: ` and i.post_id = any($7::uuid[])`,
}

// touchedSources is the sources of query held to the touched items, as of the position $9: $1 the
// session, $2 the window's start, and $3 to $7 the touched items (touchedEvents, touchedFilter).
// Its S1 is the touched events that reached the session.
func touchedSources(commandOutcomes bool) string {
	return `
	with ` + access.LimitedPeopleCTE + `, touched_events as materialized (
		` + touchedEvents + `
	), reached_by_destination as (
		select type, id, resolution from touched_events where reached
	), ` + itemSources(presentAnswerEvents, commandOutcomes, false, touchedFilter, "$9")
}

// renderStatement renders the touched items the session's list holds as of the position $9 with
// the window's start $2, as query renders the list: every row query would read for a touched item,
// and no other.
func renderStatement(commandOutcomes bool) string {
	return touchedSources(commandOutcomes) + itemRows("$8", false, "$9") + itemOrder
}

// reachStatement lists, by kind and id, the touched items the session's list held as of the
// cursor's position $9 from the window's start $2, which an after read passes as -infinity
// (unbounded): the same sources as of that position (touchedSources, itemSources) held to the
// tests by which itemRows lists them, with no word of any. An item only needs to have been in the
// list, so the arms read no current answer or body: an answer counts where the ask's latest answer
// at the position falls in the window (answer_ids' answer_at), a decline where its resolution
// does, a comment or a message where it was written in the window, and a message that only a
// failed receipt names where the session's accepted attempt of the command had failed with an
// outcome or stopped at the position (failedCommandAt), as itemRows lists it. A comment or a
// message is read by its id through comments_id_text or messages_id_text for its author, and the ask
// whose thread a comment is in only while a limited member exists. A reached item the caller may
// read, but the list as of the next position does not hold, is one it no longer holds (Changes).
func reachStatement(commandOutcomes bool) string {
	asked := askedBy("$8")
	askedAbove := `(select ` + asked + ` from ` + askrows.Judged(askrows.ID, askrows.Author, askrows.EditedAt) + ` a where a.id = c.ask_id)`
	return touchedSources(commandOutcomes) + `
	select 'answer' as kind, x.id
	from answer_ids x join ` + askrows.Judged(askrows.ID, askrows.IssueKey, askrows.ArtifactID, askrows.Author, askrows.EditedAt) + ` a on a.id::text = x.id` +
		postOwnerJoins("a", access.WriterLoginsSQL(answeredBy("x.answer_by"), asked), "$8", false) + `
	where x.answer_at::timestamptz >= $2 and ` + readablePost("$8", false) + `
	union all
	select 'declined', x.id
	from decline_ids x join ` + askrows.Judged(askrows.ID, askrows.IssueKey, askrows.ArtifactID, askrows.Author, askrows.EditedAt) + ` a on a.id::text = x.id` +
		postOwnerJoins("a", access.WriterLoginsSQL("x.resolution->'actor'", asked), "$8", false) + `
	where (x.resolution->>'at')::timestamptz >= $2 and ` + readablePost("$8", false) + `
	union all
	select 'comment', x.id
	from comment_ids x join comments c on c.id::text = x.id` + postOwnerJoins("c", access.WriterLoginsSQL("c.author", askedAbove), "$8", false) + `
	where c.author->>'kind' = 'user' and c.created_at >= $2 and ` + readablePost("$8", false) + `
	union all
	select 'message', m.id::text
	from message_ids x
	full join failed_receipt_ids s on s.id = x.id
	join messages m on m.id::text = coalesce(x.id, s.id)
	left join issues i on i.key = m.issue_key` + messageLoginJoin("$8", false) + `
	where m.author->>'kind' = 'user' and m.created_at >= $2
	  and (x.id is not null or exists (
		select from message_deliveries d
		where d.message_id = m.id and d.accepted_at is not null and d.session_id = $1
		  and ` + failedCommandAt("m.id::text", "d.attempt::text", "d.command_outcome_at", "$9") + `
		  and m.issue_key is null and m.broadcast_id is null and m.target = 'session:' || $1
		  and not (m.author ? 'act') and ` + model.CommandHeadSQL("m.body") + ` is not null))
	  and ` + readableMessage("$8", false)
}

var (
	renderQuery        = renderStatement(false)
	commandRenderQuery = renderStatement(true)
	reachQuery         = reachStatement(false)
	commandReachQuery  = reachStatement(true)
)

// Changes is session's after read: what changed in its answers since the read that took the
// position after, up to horizon upTo, an event id at or below which every event is final. Its list
// is the list as of its next position from floor, the earliest start an after read renders (api's
// 7 days before the read), whatever since the full read that took the first cursor named. after's
// list is the list as of after with no window (Position), so an item that list held is named
// removed once the next list leaves it out, whenever it was written: one that aged out of the
// window, and one the full read's since left out, which a client deletes though it does not hold
// it. Each item an event after after.ID names (touchedQuery), and each item of the session's rows
// below it that can have changed since that read (after.Unsettled), is touched: a touched item the
// next list holds is Changed, rendered as List renders it, and a touched item after's list held
// and the next one does not is Removed (reachQuery). Every change to the list commits with an event
// at or below the next position that names the item, so the two lists differ in touched items
// alone. An item a change reached through no event that names it - the title of its issue, the name
// of its document, its age past the window - keeps what the session last read until the session
// reads its whole list again or an event touches it, and so does an item whose delivery attempt or
// intent a process of an older build changes with no receipt or event, such as an older build's
// reply to a mention whose comment.answered a successor session wrote. A horizon below after.ID, a
// process whose horizon is behind the one that answered the cursor, reads up to after.ID: every
// event at or below it was final then.
//
// It refuses a cursor the log no longer holds (ErrCursorStale): one whose event is gone or has
// another created_at, one whose log after it reaches back before floor, which is no window the
// read renders, and one that more than maxAfterEvents events follow up to upTo (checkCursor). It
// refuses as well a cursor after which an event up to upTo gave the viewer a project
// (access.GainedBetween), whose items no later event names; upTo is to be read before the viewer. It
// reads in one repeatable-read snapshot, which every event at or below upTo is in, so the next
// position's Unsettled covers each row this read did not see settled, but for the one late write
// that Position names.
//
// hidden says that the caller found the session out of viewer's sight (Unfound). Such a read answers the next position alone, as one of a
// session that leaves viewer's sight before the snapshot does (OutOfSight).
func Changes(
	ctx context.Context, pool *store.Pool, viewer model.Viewer, session string, hidden bool, after Position, upTo int64, floor time.Time,
	commandOutcomes bool,
) (Change, error) {
	upTo = max(upTo, after.ID)
	var change Change
	err := pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		var err error
		if err = checkCursor(ctx, tx, after, upTo, floor); err != nil {
			return err
		}
		if gained, err := access.GainedBetween(ctx, tx, viewer, after.ID, upTo); err != nil {
			return err
		} else if gained {
			return fmt.Errorf("%w: the reader gained a project after event %d", ErrCursorStale, after.ID)
		}
		if change.Next, err = positionInSnapshot(ctx, tx, viewer, upTo, floor); err != nil {
			return err
		}
		unseen := hidden
		if !unseen {
			unseen, err = OutOfSight(ctx, tx, viewer, session)
		}
		if err != nil || unseen {
			return err
		}
		touched, err := readTouched(ctx, tx, viewer, session, after, upTo, floor)
		if err != nil {
			return err
		}
		if touched.empty() {
			return nil
		}
		change.Changed, change.Removed, err = renderTouched(ctx, tx, viewer, session, touched, after.ID, change.Next.ID, floor, commandOutcomes)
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
func readTouched(ctx context.Context, tx pgx.Tx, viewer model.Viewer, session string, after Position, upTo int64, since time.Time) (touchedItems, error) {
	var rowsFrom *time.Time
	if !after.Unsettled.IsZero() {
		rowsFrom = new(notBefore(after.Unsettled, since, after.CreatedAt.Add(-Window)))
	}
	rows, err := tx.Query(ctx, touchedQuery, after.ID, upTo, rowsFrom, session, access.VisibilityArgument(viewer))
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

// renderTouched renders touched as the list as of the event id next holds it from floor
// (renderQuery), and names each touched item that the list as of the event id after held, from no
// window's start (unbounded), and the render left out (reachQuery), in kind and id order
// (compareRefs).
//
// Both statements run under their generic plans, for the transaction alone (plan_cache_mode
// force_generic_plan): planning the render costs several times running it for a few touched
// items, and PostgreSQL plans a prepared statement afresh for each of a connection's first five
// runs, and for every run after them where it prices the generic plan dearer than the plans made
// for the values. With the generic plan a connection plans each statement once. That plan reads
// the touched items by their ids (TestAnAfterReadRendersTheTouchedItemsByTheirIDs).
func renderTouched(ctx context.Context, tx pgx.Tx, viewer model.Viewer, session string, touched touchedItems, after, next int64, floor time.Time, commandOutcomes bool) ([]model.SessionAnswer, []model.SessionAnswerRef, error) {
	render, reach := renderQuery, reachQuery
	if commandOutcomes {
		render, reach = commandRenderQuery, commandReachQuery
	}
	arguments := func(start any, position int64) []any {
		return []any{
			session, start,
			touched.asks, touched.comments, touched.messages, uuids(touched.comments), uuids(touched.messages),
			access.VisibilityArgument(viewer), position,
		}
	}
	batch := &pgx.Batch{}
	batch.Queue(`select set_config('plan_cache_mode', 'force_generic_plan', true)`)
	var items []model.SessionAnswer
	batch.Queue(render, arguments(floor, next)...).Query(func(rows pgx.Rows) error {
		var err error
		items, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.SessionAnswer, error) {
			return scan(row, session)
		})
		return err
	})
	var reachedRefs []model.SessionAnswerRef
	batch.Queue(reach, arguments(unbounded, after)...).Query(func(rows pgx.Rows) error {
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

// unbounded is the window's start of a list that has none: -infinity, before every time.
var unbounded = pgtype.Timestamptz{InfinityModifier: pgtype.NegativeInfinity, Valid: true}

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
