package sessionanswers

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type answerItem struct {
	kind, id string
}

func (i answerItem) String() string { return i.kind + " " + i.id }

func itemSet(items ...answerItem) map[answerItem]bool {
	set := make(map[answerItem]bool, len(items))
	for _, item := range items {
		set[item] = true
	}
	return set
}

func listedItems(items []model.SessionAnswer) map[answerItem]bool {
	set := make(map[answerItem]bool, len(items))
	for _, item := range items {
		set[answerItem{item.Kind, item.ID}] = true
	}
	return set
}

func sortedItems(items map[answerItem]bool) []answerItem {
	return slices.SortedFunc(maps.Keys(items), func(a, b answerItem) int { return strings.Compare(a.String(), b.String()) })
}

func requireListedItems(t *testing.T, read string, got, want map[answerItem]bool) {
	t.Helper()
	for _, item := range sortedItems(want) {
		if !got[item] {
			t.Errorf("%s lost %s", read, item)
		}
	}
	for _, item := range sortedItems(got) {
		if !want[item] {
			t.Errorf("%s added %s", read, item)
		}
	}
}

func listItems(t *testing.T, ctx context.Context, f *answersFixture, session string, since time.Time) map[answerItem]bool {
	t.Helper()
	items, err := List(ctx, f.database.Pool, *model.ServerViewer, session, since, false, false)
	if err != nil {
		t.Fatalf("list session %s's answers since %s: %v", session, since, err)
	}
	return listedItems(items)
}

func (o eventOwner) topic(eventType string) string { return o.topicStem + eventType }

type recipientsEvent struct {
	owner        eventOwner
	eventType    string
	actor        model.Actor
	payload      any
	at           time.Time
	publishedAt  *time.Time
	destinations []string
	refused      map[string]string
}

func (f *answersFixture) writeEvent(e recipientsEvent) {
	seq := 0
	if e.owner.key != "" {
		f.seqs[e.owner.key]++
		seq = f.seqs[e.owner.key]
	}
	destinations := e.destinations
	if destinations == nil {
		destinations = []string{}
	}
	var refused []byte
	if e.refused != nil {
		refused = f.encode(e.refused)
	}
	f.exec(`
		with written as (
			insert into events (issue_key, artifact_id, seq, type, actor, payload, notify, created_at)
			values ($1, $2, $3, $4, $5, $6, $7, $8)
			returning id
		)
		insert into event_delivery_state (id, published_at, published_destinations, refused_destinations) select id, $9::timestamptz, $10::text[], $11::jsonb from written
	`, e.owner.issueKey, e.owner.artifactID, seq, e.eventType, f.encode(e.actor), f.encode(e.payload), e.actor.Kind == "user",
		e.at, e.publishedAt, destinations, refused)
}

func (f *answersFixture) mark(eventType, id string) {
	f.exec(`
		insert into event_recipients_written (event_id) select e.id from events e where e.type = $1 and e.payload->>'id' = $2
	`, eventType, id)
}

func (f *answersFixture) recipient(eventType, id, kind, addressee, reason string, place int, atCommit bool) {
	f.exec(`
		insert into event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at)
		select e.id, $3, $4, $5, $6, e.actor->>'kind' = 'user' and e.type in `+model.PersonWordsEventTypesSQL+`, $7, e.created_at
		from events e where e.type = $1 and e.payload->>'id' = $2
	`, eventType, id, kind, addressee, reason, place, atCommit)
}

func (f *answersFixture) intent(postKind, id, target, addressee, reason, delivery, state string, createdAt time.Time, settledAt *time.Time) {
	key := id + ":" + delivery
	if postKind == "comment" {
		key = model.CommentMentionIdempotencyKey(id, target, delivery, 1)
	}
	f.exec(`
		insert into delivery_intents (post_kind, post_id, target, attempt, event_id, addressee, reason, delivery, dedupe_id,
		                              state, created_at, settled_at)
		values ($1, $2::uuid, $3, 1,
		        (select e.id from events e where e.type in ('comment.created', 'message.created', 'message.answered') and e.payload->>'id' = $2::text),
		        $4, $5, $6, $7, $8, $9, $10)
	`, postKind, id, target, addressee, reason, delivery, key, state, createdAt, settledAt)
}

func (f *answersFixture) mentionedComment(issue, body, target string, at time.Time, publishedAt *time.Time, destinations ...string) *writtenComment {
	comment := f.comment(fixtureComment{issue: issue, author: alice, body: body, at: at})
	comment.Mentions = []model.Mention{{Target: target, Delivery: "steer"}}
	f.exec(`insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'steer')`, comment.ID, target)
	f.writeEvent(recipientsEvent{
		owner: comment.owner, eventType: "comment.created", actor: alice, payload: f.commentPayload(comment), at: at,
		publishedAt: publishedAt, destinations: destinations,
	})
	f.mark("comment.created", comment.ID)
	return comment
}

// Each item addressed to a session is in its list once its write commits, before the outbox sends
// anything, and once: a routed comment, a mention, and each message to the session, a / or ! command
// among them. A pending command has the outcome not_known, as it has once the session takes it, and
// a / message that no session runs as a command, a btw one or a reply in a broadcast copy's thread,
// has none, as an ordinary message has none. So it is in the read, in the read as of a position, in
// a read at a cut, and in the after read from a cursor that precedes them all. Each message is listed
// as the comment of its id, and a reader that declares targetedComments gets each item that its own
// write's delivery lists marked targeted, where any other reader gets no mark before a receipt.
func TestASessionItemIsReadableInItsAnswersBeforeItsHintIsPublished(t *testing.T) {
	t.Parallel()
	f := newCommandAnswersFixture(t)
	const session = "session-before-publish"
	target := "session:" + session
	at := f.now.Add(-time.Minute)
	cursor := f.position(t)
	f.exec(`insert into projects (key, name, default_assignee) values ('AN', 'Answers', 'alice')`)
	f.issue("AN-1", 1, "Routed to the session", &target, nil)
	f.issue("AN-2", 2, "Routed nowhere", nil, nil)

	type expected struct {
		name      string
		outcome   model.SessionAnswerCommandOutcome
		delivered bool
	}
	want := map[answerItem]expected{}

	routed := f.comment(fixtureComment{issue: "AN-1", author: alice, body: "The pool needs a resize.", at: at})
	f.writeEvent(recipientsEvent{owner: routed.owner, eventType: "comment.created", actor: alice, payload: f.commentPayload(routed), at: at})
	f.mark("comment.created", routed.ID)
	f.recipient("comment.created", routed.ID, "session", session, "route", 1, true)
	want[answerItem{"comment", routed.ID}] = expected{name: "a routed comment"}

	mention := f.mentionedComment("AN-2", "Can you read the plan?", target, at.Add(time.Second), nil)
	f.commentDelivery(mention, session, "pending", mention.CreatedAt)
	f.intent("comment", mention.ID, target, session, "mention", "steer", "pending", mention.CreatedAt, nil)
	want[answerItem{"comment", mention.ID}] = expected{name: "a mention", delivered: true}

	pending := func(name, body, postKind, delivery string, inReplyTo *writtenMessage, outcome model.SessionAnswerCommandOutcome) *writtenMessage {
		at = at.Add(2 * time.Second)
		written := fixtureMessage{author: alice, body: body, target: &target, inReplyTo: inReplyTo, at: at}
		if postKind == model.IntentPostBroadcast {
			written.broadcast = f.broadcast(alice, body, delivery)
		}
		message := f.message(written)
		eventType := "message.created"
		if inReplyTo != nil {
			eventType = "message.answered"
		}
		f.writeEvent(recipientsEvent{
			owner: message.owner, eventType: eventType, actor: alice, payload: model.MessageEventPayload{Message: message.Message}, at: at,
		})
		f.mark(eventType, message.ID)
		f.messageDelivery(message, session, delivery, "pending", at)
		f.intent(postKind, message.ID, target, session, "direct", delivery, "pending", at, nil)
		want[answerItem{"comment", message.ID}] = expected{name: name, outcome: outcome, delivered: true}
		return message
	}
	direct := pending("an ordinary message", "Are you free?", model.IntentPostMessage, "aside", nil, "")
	pending("an ordinary steer message", "Please look at the queue.", model.IntentPostMessage, "steer", nil, "")
	pending("a / command", "/cost", model.IntentPostMessage, "steer", nil, model.SessionAnswerCommandNotKnown)
	pending("a ! command", "!ls", model.IntentPostMessage, "aside", nil, model.SessionAnswerCommandNotKnown)
	pending("a / message sent as a btw", "/tmp is full", model.IntentPostMessage, "btw", nil, "")
	pending("a / command in a direct message's thread", "/context", model.IntentPostMessage, "steer", direct, model.SessionAnswerCommandNotKnown)
	broadcast := pending("a / broadcast copy", "/etc/hosts moved.", model.IntentPostBroadcast, "steer", nil, "")
	pending("a / reply in a broadcast copy's thread", "/etc/hosts is back.", model.IntentPostMessage, "steer", broadcast, "")
	f.send()

	window := f.now.Add(-Window)
	week := f.now.Add(-7 * 24 * time.Hour)
	for _, flags := range readers {
		for _, read := range []struct {
			name string
			list func() ([]model.SessionAnswer, error)
		}{
			{"the read", func() ([]model.SessionAnswer, error) {
				return List(t.Context(), f.database.Pool, *model.ServerViewer, session, window, flags.commandOutcomes, flags.targetedComments)
			}},
			{"the read as of a position", func() ([]model.SessionAnswer, error) {
				_, items, err := ListAsOf(t.Context(), f.database.Pool, *model.ServerViewer, session, f.newest(t), window, week, flags.commandOutcomes, flags.targetedComments)
				return items, err
			}},
			{"the read at a cut", func() ([]model.SessionAnswer, error) {
				return List(asof.WithCut(t.Context(), asof.CutAt(f.now)), f.database.Pool, *model.ServerViewer, session, window, flags.commandOutcomes, flags.targetedComments)
			}},
			{"the after read", func() ([]model.SessionAnswer, error) {
				change, err := Changes(t.Context(), f.database.Pool, *model.ServerViewer, session, false, cursor, f.newest(t), week, flags.commandOutcomes, flags.targetedComments)
				if len(change.Removed) != 0 {
					t.Errorf("the after read with %+v names %v removed, want nothing", flags, change.Removed)
				}
				return change.Changed, err
			}},
		} {
			name := fmt.Sprintf("%s with %+v", read.name, flags)
			items, err := read.list()
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			listed := map[answerItem]int{}
			for _, item := range items {
				key := answerItem{item.Kind, item.ID}
				listed[key]++
				wanted, ok := want[key]
				switch {
				case !ok:
					t.Errorf("%s lists %s, which no write addressed to the session", name, key)
				case item.CommandOutcome != wanted.outcome:
					t.Errorf("%s lists %s with the outcome %q, want %q", name, wanted.name, item.CommandOutcome, wanted.outcome)
				case item.Targeted != (flags.targetedComments && wanted.delivered):
					t.Errorf("%s lists %s marked targeted: %t, want the mark on what its own delivery lists, for a reader of targetedComments alone",
						name, wanted.name, item.Targeted)
				}
			}
			for key, wanted := range want {
				if listed[key] != 1 {
					t.Errorf("%s lists %s %d times, want once", name, wanted.name, listed[key])
				}
			}
		}
	}
}

// The event of a comment and of a message is earlier than the item, since it has the start of their
// transaction. An answer's event has the time of the answer.
func TestAnItemIsListedFromItsOwnTime(t *testing.T) {
	t.Parallel()
	f := newCommandAnswersFixture(t)
	ctx := t.Context()
	f.exec(`insert into projects (key, name, default_assignee) values ('AN', 'Answers', 'alice')`)
	f.issue("AN-1", 1, "An agent's question", nil, nil)
	posted := f.now.Add(-2 * time.Hour)
	asked := func() *fixtureAsk { return f.ask(issueOwner("AN-1"), reader, "Which pool?", posted.Add(-time.Hour)) }
	open, toReader := asked(), agentTopic(answersReader)
	var touches []func()
	want := itemSet()
	for _, row := range []struct {
		kind  string
		write func(at time.Time) string
	}{
		{model.SessionAnswerKindComment, func(at time.Time) string {
			reply := f.comment(fixtureComment{issue: "AN-1", author: alice, body: "The large one.", ask: open, at: at})
			f.event(reply.owner, "comment.created", alice, f.commentPayload(reply), at.Add(-8*time.Millisecond), toReader)
			touches = append(touches, func() { f.editComment(reply, "The large one, by the window.", f.now) })
			return reply.ID
		}},
		{model.SessionAnswerKindAnswer, func(at time.Time) string {
			ask := asked()
			f.answer(ask, alice, "The large one.", at, toReader)
			touches = append(touches, func() { f.rewordAsk(ask, "Which of the two pools?", f.now) })
			return ask.ID
		}},
		{model.SessionAnswerKindComment, func(at time.Time) string {
			message := f.message(fixtureMessage{issue: "AN-1", author: alice, body: "Take the large one.", at: at})
			f.event(message.owner, "message.created", alice, model.MessageEventPayload{Message: message.Message}, at.Add(-8*time.Millisecond), toReader)
			touches = append(touches, func() { f.editMessage(message, "Take the large one, by the window.", f.now) })
			return message.ID
		}},
	} {
		row.write(posted.Add(-time.Microsecond))
		want[answerItem{row.kind, row.write(posted)}] = true
	}
	f.send()

	requireListedItems(t, "the list at the present", listItems(t, ctx, f, answersReader, posted), want)
	requireListedItems(t, "the list at a past time", listItems(t, asof.WithCut(ctx, asof.CutAt(posted.Add(time.Hour))), f, answersReader, posted), want)
	position, items, err := ListAsOf(ctx, f.database.Pool, *model.ServerViewer, answersReader, f.newest(t), posted, posted, false, false)
	if err != nil {
		t.Fatalf("list as of the newest event: %v", err)
	}
	requireListedItems(t, "the list as of a position", listedItems(items), want)
	later := posted.Add(time.Nanosecond)
	requireListedItems(t, "the list from a nanosecond later", listItems(t, ctx, f, answersReader, later), itemSet())
	requireListedItems(t, "the list at a past time from a nanosecond later", listItems(t, asof.WithCut(ctx, asof.CutAt(posted.Add(time.Hour))), f, answersReader, later), itemSet())

	for _, touch := range touches {
		touch()
	}
	f.send()
	change, err := Changes(ctx, f.database.Pool, *model.ServerViewer, answersReader, false, position, f.newest(t), posted, false, false)
	if err != nil {
		t.Fatalf("read the changes after %+v: %v", position, err)
	}
	requireListedItems(t, "the changes after a position", listedItems(change.Changed), want)
	change, err = Changes(ctx, f.database.Pool, *model.ServerViewer, answersReader, false, position, f.newest(t), later, false, false)
	if err != nil {
		t.Fatalf("read the changes after %+v from a nanosecond later: %v", position, err)
	}
	requireListedItems(t, "the changes after a position from a nanosecond later", listedItems(change.Changed), itemSet())
}

// The list holds an ask with its current answer. Here the first answer reached the session, and the one that
// replaced it reached a role alone. So the ask is the session's to read from the time of the first answer.
func TestAnAskIsListedWithItsCurrentAnswerWhileOneThatReachedTheSessionIsInTheWindow(t *testing.T) {
	t.Parallel()
	f := newCommandAnswersFixture(t)
	ctx := t.Context()
	f.exec(`insert into projects (key, name, default_assignee) values ('AN', 'Answers', 'alice')`)
	f.issue("AN-1", 1, "An agent's question", nil, nil)
	since := f.now.Add(-2 * time.Hour)
	var asked []*fixtureAsk
	answeredFirst := func(at time.Time) *fixtureAsk {
		ask := f.ask(issueOwner("AN-1"), asker, "Which pool?", since.Add(-time.Hour))
		f.answer(ask, alice, "The small one.", at, agentTopic(answersReader))
		f.answer(ask, alice, "The large one.", since.Add(30*time.Minute), roleTopic)
		asked = append(asked, ask)
		return ask
	}
	answeredFirst(since.Add(-30 * time.Minute))
	answeredFirst(since.Add(-time.Microsecond))
	listed := answeredFirst(since)
	f.send()

	requireTheListed := func(name string, items []model.SessionAnswer, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(items) != 1 || items[0].ID != listed.ID || items[0].Text != "The large one." || !items[0].Replaced {
			t.Errorf("%s holds %+v, want the ask %s alone, with its newer answer, marked as replaced", name, items, listed.ID)
		}
	}
	items, err := List(ctx, f.database.Pool, *model.ServerViewer, answersReader, since, false, false)
	requireTheListed("the list at the present", items, err)
	items, err = List(asof.WithCut(ctx, asof.CutAt(since.Add(time.Hour))), f.database.Pool, *model.ServerViewer, answersReader, since, false, false)
	requireTheListed("the list at a past time", items, err)
	position, items, err := ListAsOf(ctx, f.database.Pool, *model.ServerViewer, answersReader, f.newest(t), since, since, false, false)
	requireTheListed("the list as of a position", items, err)

	for _, ask := range asked {
		f.rewordAsk(ask, "Which of the two pools?", f.now)
	}
	f.send()
	change, err := Changes(ctx, f.database.Pool, *model.ServerViewer, answersReader, false, position, f.newest(t), since, false, false)
	requireTheListed("the changes after a position", change.Changed, err)
}

// A message stays in the list through a Retry in another mode: its own intent lists it while its
// attempt has no receipt, and still once that receipt is a superseded one, until a later attempt
// has a receipt that is not. A command's outcome follows the mode of its newest attempt. Each case
// is a /cost sent as a steer and then, a second apart, its attempts' receipts, read at a cut after
// each, as of the position of each, and now. The read as of a position gives the outcome the
// attempts hold now, so only its membership is held.
func TestAMessageStaysListedThroughARetryInAnotherMode(t *testing.T) {
	t.Parallel()
	f := newCommandAnswersFixture(t)
	target := "session:" + answersReader
	start := f.now.Add(-time.Minute)
	const superseded = "superseded by a retry in another mode; it may already have been delivered"
	const notKnown = model.SessionAnswerCommandNotKnown
	type state struct {
		listed  bool
		outcome model.SessionAnswerCommandOutcome
	}
	type receipt struct {
		attempt      int
		state, error string
		// retriedAs is the mode of the next attempt, which the transaction of this receipt opens,
		// or "" where it opens none.
		retriedAs string
		want      state
	}
	cases := []struct {
		name     string
		receipts []receipt
		id       string
		events   []int64
	}{
		{name: "retried as a btw that the session takes", receipts: []receipt{
			{attempt: 1, state: "failed", error: superseded, retriedAs: "btw", want: state{listed: true}},
			{attempt: 2, state: "sent", want: state{listed: true}},
		}},
		{name: "retried as an aside that fails, then again", receipts: []receipt{
			{attempt: 1, state: "failed", error: superseded, retriedAs: "aside", want: state{true, notKnown}},
			{attempt: 2, state: "failed", error: "the session's host refused the frame", retriedAs: "steer", want: state{}},
		}},
		{name: "retried twice in another mode", receipts: []receipt{
			{attempt: 1, state: "failed", error: superseded, retriedAs: "btw", want: state{listed: true}},
			{attempt: 2, state: "failed", error: "not sent: replaced by a retry in another mode", retriedAs: "aside", want: state{true, notKnown}},
		}},
		{name: "retried before the relay tried it", receipts: []receipt{
			{attempt: 1, state: "failed", error: "not sent: replaced by a retry in another mode", retriedAs: "btw", want: state{listed: true}},
			{attempt: 2, state: "sent", want: state{listed: true}},
		}},
		{name: "retried after a failure of its own", receipts: []receipt{
			{attempt: 1, state: "failed", error: "the session's host refused the frame", retriedAs: "aside", want: state{}},
		}},
	}
	openAttempt := func(message *writtenMessage, attempt int, mode string, at time.Time) {
		f.exec(`
			insert into message_deliveries (message_id, attempt, delivery, session_id, state, created_at)
			values ($1, $2, $3, $4, 'pending', $5)
		`, message.ID, attempt, mode, answersReader, at)
		f.exec(`
			insert into delivery_intents (post_kind, post_id, target, attempt, event_id, addressee, reason, delivery, dedupe_id, created_at)
			select 'message', $1::uuid, $2, $3, e.id, $4, 'direct', $5, $1::text || ':' || $5, $6
			from events e where e.type = 'message.created' and e.payload->>'id' = $1::text
		`, message.ID, target, attempt, answersReader, mode, at)
	}
	for i := range cases {
		tc := &cases[i]
		message := f.message(fixtureMessage{author: alice, body: "/cost", target: &target, at: start})
		tc.id = message.ID
		f.messageCreated(message)
		mode := "steer"
		openAttempt(message, 1, mode, start)
		for n, r := range tc.receipts {
			at := start.Add(time.Duration(n+1) * time.Second)
			f.exec(`update message_deliveries set state = $3, error = nullif($4, '') where message_id = $1 and attempt = $2`,
				message.ID, r.attempt, r.state, r.error)
			f.event(message.owner, "message.delivery", relay, model.MessageDeliveryEventPayload{
				MessageID: message.ID, Attempt: r.attempt, Delivery: mode, SessionID: answersReader, State: r.state, Error: r.error,
			}, at)
			if r.retriedAs != "" {
				mode = r.retriedAs
				openAttempt(message, r.attempt+1, mode, at)
			}
		}
	}
	f.send()
	for i := range cases {
		tc := &cases[i]
		rows, err := f.database.Pool.Query(t.Context(), `
			select id from events where payload->>'id' = $1 or payload->>'message_id' = $1 order by id
		`, tc.id)
		if err != nil {
			t.Fatal(err)
		}
		if tc.events, err = pgx.CollectRows(rows, pgx.RowTo[int64]); err != nil {
			t.Fatal(err)
		}
	}

	window, week := f.now.Add(-Window), f.now.Add(-7*24*time.Hour)
	require := func(read, id string, items []model.SessionAnswer, err error, want state, outcome bool) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", read, err)
		}
		at := slices.IndexFunc(items, func(item model.SessionAnswer) bool { return item.ID == id })
		switch {
		case (at >= 0) != want.listed:
			t.Errorf("%s lists the message: %t, want %t", read, at >= 0, want.listed)
		case at >= 0 && outcome && items[at].CommandOutcome != want.outcome:
			t.Errorf("%s gives the message the outcome %q, want %q", read, items[at].CommandOutcome, want.outcome)
		}
	}
	for _, tc := range cases {
		states := []state{{true, notKnown}}
		for _, r := range tc.receipts {
			states = append(states, r.want)
		}
		if len(tc.events) != len(states) {
			t.Fatalf("%s: the log holds the events %v of the message, want its create and %d receipts", tc.name, tc.events, len(tc.receipts))
		}
		for n, want := range states {
			name := fmt.Sprintf("%s, after %d receipts: ", tc.name, n)
			cut := asof.CutAt(start.Add(time.Duration(n)*time.Second + time.Second/2))
			items, err := List(asof.WithCut(t.Context(), cut), f.database.Pool, *model.ServerViewer, answersReader, window, false, false)
			require(name+"the read at a cut", tc.id, items, err, want, true)
			_, items, err = ListAsOf(t.Context(), f.database.Pool, *model.ServerViewer, answersReader, tc.events[n], window, week, false, false)
			require(name+"the read as of a position", tc.id, items, err, want, false)
		}
		items, err := List(t.Context(), f.database.Pool, *model.ServerViewer, answersReader, window, false, false)
		require(tc.name+": the read now", tc.id, items, err, states[len(states)-1], true)
	}
}

// A comment that mentions two sessions has an attempt at each, and both are its first. A receipt that
// fails the one decides nothing of the other: the other session's list holds the comment by the
// write's own intent, in the read, as of a position, at a cut and in the after read from a cursor
// before the comment, and the failed session's list holds it in none of them.
func TestOneMentionsFailureLeavesTheOtherMentionUndecided(t *testing.T) {
	t.Parallel()
	f := newCommandAnswersFixture(t)
	cursor := f.position(t)
	f.exec(`insert into projects (key, name, default_assignee) values ('AN', 'Answers', 'alice')`)
	f.issue("AN-1", 1, "Routed nowhere", nil, nil)
	f.event(issueOwner("AN-1"), "issue.created", alice, map[string]any{"title": "Routed nowhere", "status": "backlog"}, f.now.Add(-2*time.Hour))
	at := f.now.Add(-time.Minute)
	comment := f.comment(fixtureComment{issue: "AN-1", author: alice, body: "Which of you has the pool?", at: at})
	sessions := []string{answersReader, answersAsker}
	for _, session := range sessions {
		comment.Mentions = append(comment.Mentions, model.Mention{Target: "session:" + session, Delivery: "steer"})
		f.exec(`insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'steer')`, comment.ID, "session:"+session)
	}
	f.writeEvent(recipientsEvent{owner: comment.owner, eventType: "comment.created", actor: alice, payload: f.commentPayload(comment), at: at})
	f.mark("comment.created", comment.ID)
	for session, state := range map[string]string{answersReader: model.DeliveryStatePending, answersAsker: model.DeliveryStateFailed} {
		f.commentDelivery(comment, session, state, at)
		f.intent(model.IntentPostComment, comment.ID, "session:"+session, session, "mention", "steer", model.IntentPending, at, nil)
	}
	f.send()

	window, week := f.now.Add(-Window), f.now.Add(-7*24*time.Hour)
	for _, session := range sessions {
		want := itemSet()
		if session == answersReader {
			want = itemSet(answerItem{model.SessionAnswerKindComment, comment.ID})
		}
		requireListedItems(t, "the read of "+session, listItems(t, t.Context(), f, session, window), want)
		requireListedItems(t, "the read at a cut of "+session, listItems(t, asof.WithCut(t.Context(), asof.CutAt(f.now)), f, session, window), want)
		_, asOf, err := ListAsOf(t.Context(), f.database.Pool, *model.ServerViewer, session, f.newest(t), window, week, false, false)
		if err != nil {
			t.Fatalf("read %s's list as of the newest event: %v", session, err)
		}
		requireListedItems(t, "the read as of a position of "+session, listedItems(asOf), want)
		change := f.changesSince(t, session, cursor)
		requireListedItems(t, "the after read of "+session, listedItems(change.Changed), want)
		if len(change.Removed) != 0 {
			t.Errorf("the after read of %s names %v removed, want nothing", session, change.Removed)
		}
	}
}

func TestARoleDeliveryAddsNoItemToAnySessionsAnswers(t *testing.T) {
	t.Parallel()
	f := newCommandAnswersFixture(t)
	const holder = "session-role-holder"
	role := strings.TrimPrefix(roleTopic, contracts.RoleTopicPrefix)
	toRole := "role:" + role
	at := f.now.Add(-time.Minute)
	f.exec(`insert into projects (key, name, default_assignee) values ('AN', 'Answers', 'alice')`)
	f.issue("AN-1", 1, "Routed to the role", &toRole, nil)
	f.issue("AN-2", 2, "Routed nowhere", nil, nil)

	routed := f.comment(fixtureComment{issue: "AN-1", author: alice, body: "The review is due.", at: at})
	f.writeEvent(recipientsEvent{
		owner: routed.owner, eventType: "comment.created", actor: alice, payload: f.commentPayload(routed), at: at,
		publishedAt: new(at.Add(time.Second)), destinations: []string{routed.owner.topic("comment.created"), roleTopic},
	})
	f.mark("comment.created", routed.ID)
	f.recipient("comment.created", routed.ID, "role", role, "route", 1, true)

	taken := f.mentionedComment("AN-2", "Reviewer, please look.", toRole, at.Add(time.Second), new(at.Add(2*time.Second)),
		issueOwner("AN-2").topic("comment.created"))
	f.exec(`
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, created_at)
		values ($1, $2, 1, 'steer', $3, 'sent', $4)
	`, taken.ID, toRole, holder, at.Add(2*time.Second))
	f.intent("comment", taken.ID, toRole, role, "mention", "steer", "sent", taken.CreatedAt, new(at.Add(2*time.Second)))

	pending := f.mentionedComment("AN-2", "Reviewer, one more.", toRole, at.Add(3*time.Second), nil)
	f.exec(`
		insert into comment_deliveries (comment_id, target, attempt, delivery, state, created_at)
		values ($1, $2, 1, 'steer', 'pending', $3)
	`, pending.ID, toRole, pending.CreatedAt)
	f.intent("comment", pending.ID, toRole, role, "mention", "steer", "pending", pending.CreatedAt, nil)
	f.send()

	since := f.now.Add(-72 * time.Hour)
	requireListedItems(t, "the holder's list", listItems(t, t.Context(), f, holder, since), itemSet(answerItem{"comment", taken.ID}))
	requireListedItems(t, "the list of the session named "+role, listItems(t, t.Context(), f, role, since), itemSet())
}

const (
	backfillReader = "session-backfill-reader"
	backfillOther  = "session-backfill-other"
)

func (f *answersFixture) writeBaseShapes(read time.Time) (reader, other map[answerItem]bool) {
	rowless := f.rowless
	f.rowless = true
	defer func() { f.rowless = rowless }()
	since := read.Add(-72 * time.Hour)
	at := read.Add(-2 * time.Hour)
	toReader, toOther := agentTopic(backfillReader), agentTopic(backfillOther)
	asker := model.Actor{Kind: "session", ID: backfillOther}
	routedOwner, roleOwner, quietOwner := issueOwner("AN-1"), issueOwner("AN-2"), issueOwner("AN-3")
	comment := func(owner eventOwner, author model.Actor, body string, at time.Time, publishedAt *time.Time, refused map[string]string, topics ...string) *writtenComment {
		written := f.comment(fixtureComment{issue: *owner.issueKey, author: author, body: body, at: at})
		f.writeEvent(recipientsEvent{
			owner: owner, eventType: "comment.created", actor: author, payload: f.commentPayload(written), at: at,
			publishedAt: publishedAt, destinations: append([]string{owner.topic("comment.created")}, topics...), refused: refused,
		})
		return written
	}
	published := func(at time.Time) *time.Time { return new(at.Add(time.Second)) }

	routed := comment(routedOwner, alice, "The pool needs a resize.", at, published(at), nil, toReader, toOther)
	message := f.message(fixtureMessage{issue: "AN-1", author: alice, body: "Ship it today.", at: at.Add(time.Second)})
	f.writeEvent(recipientsEvent{
		owner: routedOwner, eventType: "message.created", actor: alice, payload: model.MessageEventPayload{Message: message.Message},
		at: message.CreatedAt, publishedAt: published(message.CreatedAt), destinations: []string{routedOwner.topic("message.created"), toReader},
	})
	answered := f.ask(routedOwner, asker, "Which region takes the pool?", at.Add(-time.Hour))
	f.answer(answered, alice, "The west one.", at.Add(2*time.Second), toOther, toReader)
	declined := f.ask(routedOwner, asker, "May I drop the cache?", at.Add(-time.Hour))
	f.decline(declined, alice, "Not this week.", at.Add(3*time.Second), toOther, toReader)

	mention := comment(quietOwner, alice, "Can the reader look at the plan?", at.Add(4*time.Second), published(at.Add(4*time.Second)), nil)
	delivered := at.Add(5 * time.Second)
	f.commentDelivery(mention, backfillReader, "sent", delivered)
	f.event(quietOwner, "comment.delivery", alice, model.CommentDeliveryEventPayload{
		CommentID: mention.ID, Target: "session:" + backfillReader, Attempt: 1, Delivery: "steer", SessionID: new(backfillReader), State: "sent",
	}, delivered)

	comment(quietOwner, alice, "The relay owes this one.", at.Add(6*time.Second), published(at.Add(6*time.Second)), nil, "intent:"+uuid.NewString())
	comment(roleOwner, alice, "The reviewer reads this.", at.Add(7*time.Second), published(at.Add(7*time.Second)), nil, roleTopic)
	comment(routedOwner, alice, "This one was too large to send.", at.Add(8*time.Second), published(at.Add(8*time.Second)),
		map[string]string{toReader: "nats: maximum payload exceeded"})
	comment(routedOwner, asker, "An agent's note.", at.Add(9*time.Second), published(at.Add(9*time.Second)), nil, toReader)
	f.writeEvent(recipientsEvent{
		owner: routedOwner, eventType: "issue.updated", actor: alice, payload: map[string]any{}, at: at.Add(10 * time.Second),
		publishedAt: published(at.Add(10 * time.Second)), destinations: []string{routedOwner.topic("issue.updated"), toReader},
	})
	extraHour := since.Add(-30 * time.Minute)
	comment(routedOwner, alice, "Written in the extra hour.", extraHour, published(extraHour), nil, toReader)
	outside := since.Add(-61 * time.Minute)
	comment(routedOwner, alice, "Written just before the extra hour.", outside, published(outside), nil, toReader)

	reader = itemSet(answerItem{"comment", routed.ID}, answerItem{"comment", message.ID}, answerItem{"answer", answered.ID},
		answerItem{"declined", declined.ID}, answerItem{"comment", mention.ID})
	other = itemSet(answerItem{"comment", routed.ID}, answerItem{"answer", answered.ID}, answerItem{"declined", declined.ID})
	return reader, other
}

// oracleItems is what the base's read statement lists, with each message as the comment of its id, as
// the list gives a message that no message frame brought to the session.
func oracleItems(t *testing.T, ctx context.Context, f *answersFixture, statement string, args ...any) map[answerItem]bool {
	t.Helper()
	rows, err := f.database.Pool.Query(ctx, statement, args...)
	if err != nil {
		t.Fatalf("run the base's read: %v", err)
	}
	defer rows.Close()
	items := map[answerItem]bool{}
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			t.Fatalf("read a row of the base's read: %v", err)
		}
		kind, kindOK := values[0].(string)
		id, idOK := values[1].(string)
		if !kindOK || !idOK {
			t.Fatalf("the base's read answered a row whose kind and id are %v and %v", values[0], values[1])
		}
		if kind == model.SessionAnswerKindMessage {
			kind = model.SessionAnswerKindComment
		}
		items[answerItem{kind, id}] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("run the base's read: %v", err)
	}
	return items
}

func TestTheAnswersReadIsTheSameBeforeAndAfterTheBackfill(t *testing.T) {
	t.Parallel()
	f := newCommandAnswersFixture(t)
	role := strings.TrimPrefix(roleTopic, contracts.RoleTopicPrefix)
	toReader, toRole := "session:"+backfillReader, "role:"+role
	f.exec(`insert into projects (key, name, default_assignee) values ('AN', 'Answers', 'alice')`)
	f.issue("AN-1", 1, "Routed to the reader", &toReader, nil)
	f.issue("AN-2", 2, "Routed to the role", &toRole, nil)
	f.issue("AN-3", 3, "Routed nowhere", nil, nil)
	present, firstCut, secondCut := f.now, f.now.Add(-96*time.Hour), f.now.Add(-192*time.Hour)

	type baseRead struct {
		name          string
		at            time.Time
		cut           bool
		reader, other map[answerItem]bool
		beyondTheBase map[answerItem]bool
	}
	reads := []*baseRead{{name: "at the present", at: present}, {name: "at the first cut", at: firstCut, cut: true}, {name: "at the second cut", at: secondCut, cut: true}}
	for _, read := range reads {
		read.reader, read.other = f.writeBaseShapes(read.at)
		read.beyondTheBase = itemSet()
	}
	routedOwner := issueOwner("AN-1")
	writeComment := func(body string, at time.Time, publishedAt *time.Time, topic string) *writtenComment {
		comment := f.comment(fixtureComment{issue: "AN-1", author: alice, body: body, at: at})
		f.writeEvent(recipientsEvent{
			owner: routedOwner, eventType: "comment.created", actor: alice, payload: f.commentPayload(comment), at: at,
			publishedAt: publishedAt, destinations: []string{routedOwner.topic("comment.created"), topic},
		})
		return comment
	}
	unpublished := writeComment("Still owed its other copies.", present.Add(-5*time.Minute), nil, agentTopic(backfillReader))
	reads[0].reader[answerItem{"comment", unpublished.ID}] = true
	projectForm := writeComment("Published in the project form.", present.Add(-4*time.Minute), new(present.Add(-4*time.Minute+time.Second)),
		contracts.AgentSubject("AN", backfillReader))
	reads[0].beyondTheBase[answerItem{"comment", projectForm.ID}] = true
	writeComment("Published after the first cut.", firstCut.Add(-time.Hour), new(firstCut.Add(time.Hour)), agentTopic(backfillReader))
	f.send()

	sessions := []string{backfillReader, backfillOther, role}
	oracles := map[string]map[string]map[answerItem]bool{}
	for _, read := range reads {
		oracles[read.name] = map[string]map[answerItem]bool{}
		for _, session := range sessions {
			since := read.at.Add(-72 * time.Hour)
			if read.cut {
				cut := asof.CutAt(read.at)
				oracles[read.name][session] = oracleItems(t, asof.WithCut(t.Context(), cut), f, mainCutQuery, session, since, agentTopic(session), cut.Time(), serverVisibility)
			} else {
				oracles[read.name][session] = oracleItems(t, t.Context(), f, mainQuery, session, since, agentTopic(session), serverVisibility)
			}
		}
		for _, seeded := range []struct {
			session string
			items   map[answerItem]bool
		}{{backfillReader, read.reader}, {backfillOther, read.other}} {
			for _, item := range sortedItems(seeded.items) {
				if !oracles[read.name][seeded.session][item] {
					t.Fatalf("the base's read %s for %s does not list %s, which the fixture wrote for it", read.name, seeded.session, item)
				}
			}
		}
		for _, item := range sortedItems(read.beyondTheBase) {
			if oracles[read.name][backfillReader][item] {
				t.Fatalf("the base's read %s for %s lists %s, whose only subject is in the project form", read.name, backfillReader, item)
			}
		}
	}

	catchUp(t, f)
	for _, read := range reads {
		for _, session := range sessions {
			since := read.at.Add(-72 * time.Hour)
			ctx := t.Context()
			if read.cut {
				ctx = asof.WithCut(ctx, asof.CutAt(read.at))
			}
			want := maps.Clone(oracles[read.name][session])
			if session == backfillReader {
				maps.Copy(want, read.beyondTheBase)
			}
			requireListedItems(t, fmt.Sprintf("the list of %s %s", session, read.name), listItems(t, ctx, f, session, since), want)
		}
	}
}

func TestAnIntentCountsAtACutWhereItsEventDoes(t *testing.T) {
	t.Parallel()
	f := newCommandAnswersFixture(t)
	f.rowless = true
	const session = "session-at-a-cut"
	target := "session:" + session
	cut := f.now.Add(-2 * time.Hour)
	f.exec(`insert into projects (key, name, default_assignee) values ('AN', 'Answers', 'alice')`)
	f.issue("AN-1", 1, "Routed to the session", &target, nil)
	f.issue("AN-2", 2, "Routed nowhere", nil, nil)
	owner := issueOwner("AN-1")
	routedComment := func(body string, at, publishedAt time.Time) *writtenComment {
		comment := f.comment(fixtureComment{issue: "AN-1", author: alice, body: body, at: at})
		f.writeEvent(recipientsEvent{
			owner: owner, eventType: "comment.created", actor: alice, payload: f.commentPayload(comment), at: at,
			publishedAt: &publishedAt, destinations: []string{owner.topic("comment.created"), agentTopic(session)},
		})
		return comment
	}

	atCommit := routedComment("Written before the cut, published after it.", cut.Add(-30*time.Minute), cut.Add(10*time.Minute))
	f.mark("comment.created", atCommit.ID)
	f.recipient("comment.created", atCommit.ID, "session", session, "route", 1, true)
	publishedBefore := routedComment("Published by an older build before the cut.", cut.Add(-40*time.Minute), cut.Add(-39*time.Minute))
	f.recipient("comment.created", publishedBefore.ID, "session", session, "published", 1, false)
	publishedAfter := routedComment("Published by an older build after the cut.", cut.Add(-35*time.Minute), cut.Add(5*time.Minute))
	f.recipient("comment.created", publishedAfter.ID, "session", session, "published", 1, false)

	mentionedAt, failedAt := cut.Add(-20*time.Minute), cut.Add(15*time.Minute)
	mention := f.mentionedComment("AN-2", "Can you read the plan?", target, mentionedAt, new(mentionedAt.Add(time.Minute)),
		issueOwner("AN-2").topic("comment.created"))
	f.exec(`
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, error, created_at)
		values ($1, $2, 1, 'steer', $3, 'failed', 'the session refused the send', $4)
	`, mention.ID, target, session, mentionedAt)
	f.event(mention.owner, "comment.delivery", alice, model.CommentDeliveryEventPayload{
		CommentID: mention.ID, Target: target, Attempt: 1, Delivery: "steer", SessionID: new(session), State: "failed",
	}, failedAt)
	f.intent("comment", mention.ID, target, session, "mention", "steer", "failed", mentionedAt, &failedAt)

	ask := f.ask(owner, model.Actor{Kind: "session", ID: "session-asker"}, "May I drop the cache?", cut.Add(-3*time.Hour))
	f.decline(ask, alice, "Not this week.", cut.Add(20*time.Minute), agentTopic(session))
	f.mark("ask.resolved", ask.ID)
	f.recipient("ask.resolved", ask.ID, "session", session, "route", 1, true)
	f.send()

	requireListedItems(t, "the list at the cut", listItems(t, asof.WithCut(t.Context(), asof.CutAt(cut)), f, session, cut.Add(-72*time.Hour)),
		itemSet(answerItem{"comment", atCommit.ID}, answerItem{"comment", publishedBefore.ID}, answerItem{"comment", mention.ID}))
	requireListedItems(t, "the list at the present", listItems(t, t.Context(), f, session, f.now.Add(-72*time.Hour)),
		itemSet(answerItem{"comment", atCommit.ID}, answerItem{"comment", publishedBefore.ID}, answerItem{"comment", publishedAfter.ID},
			answerItem{"declined", ask.ID}))
}
