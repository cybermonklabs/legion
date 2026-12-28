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

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Position is where an answers read took up to in the event log, which its cursor carries to the
// next read (Changes). ID is the newest event at or below the read's horizon, every event at or
// below which is final, 0 for a log that held none; CreatedAt is that event's created_at, which
// tells the event from another the id names once the log is reset. Unsettled is the created_at of
// the oldest event at or below ID of the destination arm's kind (a person's, of the five types
// that carry a person's words) whose publication the outbox had not settled when the read took
// the position, zero where none was: the outbox records each destination it reached as it reaches
// it (outbox.recordBatch), and stops changing an event's destinations only once it sets
// published_at, so such an event can reach the session after the read, below ID.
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

// ErrCursorStale is a cursor the event log no longer holds: its event is gone, or the id names an
// event of another created_at, as it does once the log is reset and fills again; or the log's
// events after it reach back further than the oldest window an after read renders, which a read
// would walk whole; or more events follow it than an after read walks (maxAfterEvents).
var ErrCursorStale = errors.New("the answers cursor names a place the event log no longer holds")

// ErrCursorMalformed is a text no answers read wrote as a cursor.
var ErrCursorMalformed = errors.New("not a cursor an answers read answered")

// cursorPattern is a cursor's text: the position's ID, its CreatedAt and, where one is set, its
// Unsettled, each a decimal without a sign or a leading zero, the times in microseconds since the
// Unix epoch (0 for the zero time), joined by dots.
var cursorPattern = regexp.MustCompile(`^(0|[1-9][0-9]{0,18})\.(0|[1-9][0-9]{0,18})(?:\.([1-9][0-9]{0,18}))?$`)

// Cursor is the text of the position a client hands back as ?after= (ParseCursor). It is opaque to
// a client: only this package reads it.
func (p Position) Cursor() string {
	cursor := strconv.FormatInt(p.ID, 10) + "." + strconv.FormatInt(microseconds(p.CreatedAt), 10)
	if !p.Unsettled.IsZero() {
		cursor += "." + strconv.FormatInt(microseconds(p.Unsettled), 10)
	}
	return cursor
}

// ParseCursor reads the position a cursor carries (Position.Cursor), refusing any other text
// (ErrCursorMalformed).
func ParseCursor(cursor string) (Position, error) {
	parts := cursorPattern.FindStringSubmatch(cursor)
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

// positionOf reads the position at the horizon $1 (Position): the newest event at or below it that holds seen,
// read backward along the primary key, and the oldest created_at of the destination arm's events
// at or below it whose publication is not settled, read through the outbox's own indexes of the
// events it has not published (events_outbox_owner, which holds every unpublished event that is no
// pending subscription command, migration 20261101143203), a handful where the outbox keeps up.
func positionOf(seen string) string {
	return `
	select coalesce(p.id, 0), p.created_at, u.unsettled
	from (select 1) one
	left join lateral (
		select e.id, e.created_at from events e where e.id <= $1` + seen + ` order by e.id desc limit 1
	) p on true
	cross join lateral (
		select min(e.created_at) as unsettled
		from events e
		where e.published_at is null and (e.payload ->> 'pending') is distinct from 'true'
		  and ` + personWords + `
		  and e.id <= $1
	) u`
}

var (
	positionQuery        = positionOf("")
	positionOnReadIssues = positionOf(` and ` + access.EventIssueClause("e", "$2"))
)

// PositionAt is viewer's position at horizon, an event id at or below which every event is final (api's
// sinceHorizon), as a read of the present takes it before it reads the list: a publication the
// outbox settles after this read reached the list's read, or is the position's Unsettled. An after
// read takes its next position in its own snapshot (Changes).
func PositionAt(ctx context.Context, db queryRower, viewer model.Viewer, horizon int64) (Position, error) {
	query, args := positionQuery, []any{horizon}
	if !access.SeesEveryRow(viewer) {
		query, args = positionOnReadIssues, append(args, access.VisibilityArgument(viewer))
	}
	var position Position
	var createdAt, unsettled *time.Time
	if err := db.QueryRow(ctx, query, args...).Scan(&position.ID, &createdAt, &unsettled); err != nil {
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

// cursorCheckOf reads what the event log holds at the cursor's event $1: that event's created_at, and of
// the events that hold seen the created_at of the first after it, and how many follow it up to the
// horizon $2, counted along the primary key to at most $3 (maxAfterEvents + 1).
func cursorCheckOf(seen string) string {
	return `
	select (select e.created_at from events e where e.id = $1),
	       (select e.created_at from events e where e.id > $1` + seen + ` order by e.id limit 1),
	       (select count(*) from (select from events e where e.id > $1 and e.id <= $2` + seen + ` limit $3) walked)`
}

var (
	cursorCheckQuery        = cursorCheckOf("")
	cursorCheckOnReadIssues = cursorCheckOf(` and ` + access.EventIssueClause("e", "$4"))
)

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
// The session's own events, the session $5 their actor, change items their payloads name only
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
// The destination arm's events at or below the cursor's event whose publication was not settled
// at the cursor's read, from their created_at $3 (Position.Unsettled, held to Window before the
// cursor's event at the earliest, readTouched; null reads none), whose published_destinations
// now hold the session's topic $4 (destinationPredicate): an event the outbox published to the
// session after that read, found as the full read finds the session's window, from $3 rather than
// from the window's start.
var touchedQuery = `
	with logged as materialized (
		select e.type, e.actor, e.payload from events e where e.id > $1 and e.id <= $2
	), own as (
		select type, payload from logged
		where actor->>'kind' = 'session' and actor->>'id' = $5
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
		from own o` + itemJoin("messages", "p", "o.payload->>'in_reply_to'") + `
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
		       e.payload->>'id'` + destinationPredicate("$3", "$4") + ` and e.id <= $1
	)
	select kind, id from named where kind <> 'thread' and id is not null
	union
	select 'comment', c.id::text from comments c
	where c.ask_id = any(array(select ` + store.CanonicalUUID("id") + ` from named where kind = 'thread' and id is not null))`

var formsTouchedQuery = formsDestination(`distinct case when f.type in ('ask.answered', 'ask.resolved') then 'ask'
		            when f.type = 'comment.created' then 'comment' else 'message' end, f.id`, "$2", "$1", ` and f.id is not null and f.event <= $3`)

// touchedEvents reads the events that name the items an after read touched, by those ids alone:
// $4 the touched asks, $5 the touched comments, $6 the touched messages, each kind by the event ids
// that the function of its events' payload ids finds, by the types of that function's index:
// events_ask_payload_id (migration 0030), events_comment_created_id, events_message_state. reached
// says whether the event is one of query's S1 for the session (destinationTest, with the window's
// start $2 and the session's topic $3), or one of the same events whose published_destinations hold
// one of Dispatch's forms of its copy $10 (dispatchForms). The test sits in the select list, and
// touchedSources materializes these rows before it reads it, so none of it reaches the scan,
// whose where clause then implies the predicate of no partial index of events that it could
// AND in and read whole: a where clause that held the person's actor implies those of
// events_person_words_destinations and events_person_words_with_declines, which hold the
// session's whole window, and one that held the asks' types to ask.answered and ask.resolved
// implies that of events_issue_ask_turns, which holds every ask turn of every issue.
var touchedEvents = touchedEventsOf("dispatch_ask_event_keys", "$4") + `
		union all` + touchedEventsOf("dispatch_comment_created_event_keys", "$5") + `
		union all` + touchedEventsOf("dispatch_message_state_event_keys", "$6")

// touchedEventsOf is touchedEvents' read of the events that the function keys finds for ids.
func touchedEventsOf(keys, ids string) string {
	return `
		select e.type, e.payload->>'id' as id, e.payload->'resolution' as resolution,
		       ((` + destinationTest("$2", "$3") + `)
		        or (` + onForms("$10") + ` and e.created_at >= $2)) as reached
		from events e
		where e.id = any(array(select found.id from public.` + keys + `(` + ids + `::text[]) found))`
}

// touchedFilter holds the delivery arms of itemSources to the touched items: the mentions to the
// touched comments $7, read by comment_deliveries' primary key, the message deliveries to the
// touched messages $8, read by message_deliveries' primary key, and the failed receipts to the
// touched messages $6.
var touchedFilter = sourceFilter{
	mentions: ` and cd.comment_id = any($7::uuid[])`,
	deliveries: `(select message_id, session_id, state, created_at
			from message_deliveries where message_id = any($8::uuid[]) offset 0)`,
	failedReceipts: ` and e.payload->>'message_id' = any($6::text[])`,
}

// touchedSources is the sources of query held to the touched items: $1 the session, $2 the
// window's start, $3 the session's topic, $4 to $8 the touched items (touchedEvents,
// touchedFilter) and $10 Dispatch's forms of its copy. Its destination arm is the touched events
// that reached the session.
func touchedSources(commandOutcomes bool) string {
	return `
	with touched_events as materialized (
		` + touchedEvents + `
	), reached_by_destination as (
		select type, id, resolution from touched_events where reached
	), ` + itemSources(presentAnswerEvents, commandOutcomes, touchedFilter)
}

// renderStatement renders the touched items the session's list holds, as query renders its
// window: every row query would read for a touched item, and no other.
func renderStatement(commandOutcomes bool) string {
	return touchedSources(commandOutcomes) + itemRows("$9") + itemOrder
}

// reachStatement lists the touched items the session reached, by kind and id: each its sources
// name that a person wrote, whatever the list renders of it, since the list renders a person's
// words alone (itemRows). Answers and declines are a person's already (destinationTest); a comment
// or a message is read by its id through its table's primary key for its author.
// A reached item the caller may read, but the list does not render, is one it no longer holds.
func reachStatement(commandOutcomes bool) string {
	return touchedSources(commandOutcomes) + `
	select x.kind, x.id
	from (
		select 'answer' as kind, id from answer_ids
		union all
		select 'declined', id from decline_ids
	) x` + itemJoin("asks", "a", "x.id") + `
	where ` + readablePost("$9") + `
	union all
	select 'comment', x.id from comment_ids x` + itemJoin("comments", "c", "x.id") + `
	where c.author->>'kind' = 'user' and ` + readableComment("$9") + `
	union all
	select 'message', x.id
	from (
		select id from message_ids
		union all
		select id from failed_receipt_ids
	) x` + itemJoin("messages", "m", "x.id") + `
	where m.author->>'kind' = 'user' and ` + readableMessage("$9")
}

var (
	renderQuery        = renderStatement(false)
	commandRenderQuery = renderStatement(true)
	reachQuery         = reachStatement(false)
	commandReachQuery  = reachStatement(true)
)

// Reader gives who makes an after read and the session that its statements read for them, both as tx has them, the
// snapshot of the read. The next position is past every event of that snapshot, so a change that an older view of the
// caller hid would never reach a caller who has just gained its project.
type Reader func(ctx context.Context, tx pgx.Tx, session string) (viewer model.Viewer, judge Judge, read string, err error)

// Changes is session's after read: what changed in its answers since the read that took the
// position after, up to horizon upTo, an event id at or below which every event is final. Each item
// an event after after.ID names (touchedQuery), and each item of an event at or below it that the
// outbox published to the session after that read, is rendered as List renders it with since as
// the window's start: rendered, it is Changed; not rendered but reached by the session through one
// of List's sources, it is Removed. An item that nothing the caller sees explains (Tie) is neither,
// since Removed would name it to them. An item a change reached through no event that names it - the
// title of its issue, the name of its document - keeps what the session last read until the
// session reads its whole list again. A horizon below after.ID, a process whose horizon is behind
// the one that answered the cursor, reads up to after.ID: every event at or below it was final
// then.
//
// It refuses a cursor the log no longer holds (ErrCursorStale): one whose event is gone or has
// another created_at, one whose log after it reaches back before since, which is no window the
// read renders, and one that more than maxAfterEvents events follow up to upTo (checkCursor). It
// reads in one repeatable-read snapshot, which every event at or below upTo is in, so the next
// position's Unsettled names each publication this read did not see settled.
func Changes(ctx context.Context, pool *store.Pool, reader Reader, session string, after Position, upTo int64, since time.Time, commandOutcomes bool) (Change, error) {
	upTo = max(upTo, after.ID)
	var change Change
	err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		viewer, judge, read, err := reader(ctx, tx, session)
		if err != nil {
			return err
		}
		if err = checkCursor(ctx, tx, viewer, after, upTo, since); err != nil {
			return err
		}
		if change.Next, err = PositionAt(ctx, tx, viewer, upTo); err != nil {
			return err
		}
		forms, err := readDispatchForms(ctx, tx, read)
		if err != nil {
			return err
		}
		touched, err := readTouched(ctx, tx, read, forms, after, upTo, since)
		if err != nil {
			return err
		}
		if touched.empty() {
			return nil
		}
		change.Changed, change.Removed, err = renderTouched(ctx, tx, viewer, judge, read, forms, since, touched, commandOutcomes)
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
func checkCursor(ctx context.Context, tx pgx.Tx, viewer model.Viewer, after Position, upTo int64, since time.Time) error {
	var createdAt, next *time.Time
	var following int64
	query, args := cursorCheckQuery, []any{after.ID, upTo, maxAfterEvents + 1}
	if !access.SeesEveryRow(viewer) {
		query, args = cursorCheckOnReadIssues, append(args, access.VisibilityArgument(viewer))
	}
	if err := tx.QueryRow(ctx, query, args...).Scan(&createdAt, &next, &following); err != nil {
		return fmt.Errorf("read the cursor's event: %w", err)
	}
	if after.ID > 0 && createdAt == nil {
		if err := store.AsOwnerIn(ctx, tx, store.OwnerChecksAnswersCursor, func(owner store.Queryer) error {
			return owner.QueryRow(ctx, `select (select e.created_at from events e where e.id = $1)`, after.ID).Scan(&createdAt)
		}); err != nil {
			return fmt.Errorf("read the cursor's event for the owner: %w", err)
		}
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

// readTouched lists the items touchedQuery names after after, up to upTo, and the late
// publications on Dispatch's forms of the session's copy, forms, that formsTouchedQuery names. It
// re-reads late publications from after's Unsettled, but from no earlier than since or than
// Window before after's event.
func readTouched(ctx context.Context, tx pgx.Tx, session string, forms []string, after Position, upTo int64, since time.Time) (touchedItems, error) {
	var unsettled *time.Time
	if !after.Unsettled.IsZero() {
		from := after.Unsettled
		for _, floor := range []time.Time{since, after.CreatedAt.Add(-Window)} {
			if from.Before(floor) {
				from = floor
			}
		}
		unsettled = &from
	}
	rows, err := tx.Query(ctx, touchedQuery, after.ID, upTo, unsettled, contracts.LegacyAgentSubject(session), session)
	if err != nil {
		return touchedItems{}, fmt.Errorf("read the touched items: %w", err)
	}
	var touched touchedItems
	seen := map[model.SessionAnswerRef]bool{}
	var kind, id string
	add := func() error {
		ref := model.SessionAnswerRef{Kind: kind, ID: id}
		if seen[ref] {
			return nil
		}
		seen[ref] = true
		switch kind {
		case "ask":
			touched.asks = append(touched.asks, id)
		case "comment":
			touched.comments = append(touched.comments, id)
		case "message":
			touched.messages = append(touched.messages, id)
		}
		return nil
	}
	if _, err := pgx.ForEachRow(rows, []any{&kind, &id}, add); err != nil {
		return touchedItems{}, fmt.Errorf("read the touched items: %w", err)
	}
	if unsettled == nil {
		return touched, nil
	}
	rows, err = tx.Query(ctx, formsTouchedQuery, forms, *unsettled, after.ID)
	if err != nil {
		return touchedItems{}, fmt.Errorf("read the touched items on Dispatch's forms: %w", err)
	}
	if _, err := pgx.ForEachRow(rows, []any{&kind, &id}, add); err != nil {
		return touchedItems{}, fmt.Errorf("read the touched items on Dispatch's forms: %w", err)
	}
	return touched, nil
}

// renderTouched renders touched as List does (renderQuery) and names each touched item the session
// reached that the render left out (reachQuery), in kind and id order (compareRefs).
//
// Both statements run under their generic plans, for the transaction alone (plan_cache_mode
// force_generic_plan): planning the render costs several times running it for a few touched
// items, and PostgreSQL plans a prepared statement afresh for each of a connection's first five
// runs, and for every run after them where it prices the generic plan dearer than the plans made
// for the values. With the generic plan a connection plans each statement once. That plan reads
// the touched items by their ids (TestAnAfterReadRendersTheTouchedItemsByTheirIDs).
func renderTouched(ctx context.Context, tx pgx.Tx, viewer model.Viewer, judge Judge, session string, forms []string, since time.Time, touched touchedItems, commandOutcomes bool) ([]model.SessionAnswer, []model.SessionAnswerRef, error) {
	render, reach := renderQuery, reachQuery
	if commandOutcomes {
		render, reach = commandRenderQuery, commandReachQuery
	}
	arguments := []any{
		session, since, contracts.LegacyAgentSubject(session),
		touched.asks, touched.comments, touched.messages, uuids(touched.comments), uuids(touched.messages),
		access.VisibilityArgument(viewer), forms,
	}
	batch := &pgx.Batch{}
	batch.Queue(`select set_config('plan_cache_mode', 'force_generic_plan', true)`)
	var rendered []listedRow
	batch.Queue(render, arguments...).Query(func(rows pgx.Rows) error {
		var err error
		rendered, err = pgx.CollectRows(rows, scan)
		return err
	})
	var reachedRefs []model.SessionAnswerRef
	batch.Queue(reach, arguments...).Query(func(rows pgx.Rows) error {
		var err error
		reachedRefs, err = pgx.CollectRows(rows, pgx.RowToStructByPos[model.SessionAnswerRef])
		return err
	})
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return nil, nil, fmt.Errorf("render the touched items: %w", err)
	}
	refs := refsOf(rendered)
	named := make(map[model.SessionAnswerRef]bool, len(refs)+len(reachedRefs))
	for _, ref := range refs {
		named[ref] = true
	}
	var removed []model.SessionAnswerRef
	for _, ref := range reachedRefs {
		if !named[ref] {
			named[ref] = true
			removed = append(removed, ref)
		}
	}
	ties, err := judge.ties(ctx, tx, slices.Concat(refs, removed))
	if err != nil {
		return nil, nil, err
	}
	items, err := itemsOf(rendered, session, ties)
	if err != nil {
		return nil, nil, fmt.Errorf("render the touched items: %w", err)
	}
	removed = slices.DeleteFunc(removed, func(ref model.SessionAnswerRef) bool { return ties[ref].Unexplained })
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
