package sessionanswers

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

const (
	answersReader = "session-reader"
	answersAsker  = "session-asker"
)

func noiseSession(n int) string { return fmt.Sprintf("session-noise-%02d", n) }

var personWordTypes = []string{"ask.answered", "comment.created", "message.created", "message.answered", "ask.resolved"}

var (
	alice  = model.Actor{Kind: "user", ID: "alice"}
	bob    = model.Actor{Kind: "user", ID: "bob"}
	reader = model.Actor{Kind: "session", ID: answersReader}
	asker  = model.Actor{Kind: "session", ID: answersAsker}
)

const roleTopic = contracts.RoleTopicPrefix + "reviewer"

func agentTopic(session string) string { return contracts.LegacyAgentSubject(session) }

type answersFixture struct {
	t        failer
	database *store.Store
	batch    *pgx.Batch
	// Backfill tests need events with no recipient rows, or write those rows themselves.
	rowless bool
	answersValues
}

type answersValues struct {
	now    time.Time
	seqs   map[string]int
	events []fixtureEvent
	items  answersItems
}

type fixtureEvent struct {
	eventType string
	actor     model.Actor
	at        time.Time
	topics    []string
}

type eventOwner struct {
	issueKey, artifactID *string
	key, topicStem       string
}

func issueOwner(key string) eventOwner {
	return eventOwner{issueKey: &key, key: key, topicStem: contracts.DispatchIssueTopicPrefix + key + "."}
}

type fixtureDocument struct {
	id, slug, name string
}

func (d fixtureDocument) owner() eventOwner {
	return eventOwner{artifactID: &d.id, key: d.id, topicStem: "notifications.dispatch.document.AN." + d.slug + "."}
}

var answersTemplate = storetest.Filled{Key: "the answers fixture", Fill: writeAnswersFixture}

var answersWritten answersValues

func newAnswersFixture(t *testing.T) *answersFixture {
	t.Helper()
	database := storetest.OpenFilled(t, answersTemplate)
	return &answersFixture{t: t, database: database, batch: &pgx.Batch{}, answersValues: answersWritten.copy()}
}

func (v answersValues) copy() answersValues {
	asks := map[*fixtureAsk]*fixtureAsk{}
	ask := func(original *fixtureAsk) *fixtureAsk {
		if original == nil {
			return nil
		}
		if copied, ok := asks[original]; ok {
			return copied
		}
		copied := *original
		asks[original] = &copied
		return &copied
	}
	comment := func(original *writtenComment) *writtenComment {
		copied := *original
		copied.ask = ask(original.ask)
		return &copied
	}
	message := func(original *writtenMessage) *writtenMessage {
		copied := *original
		return &copied
	}
	return answersValues{
		now:    v.now,
		seqs:   maps.Clone(v.seqs),
		events: slices.Clone(v.events),
		items: answersItems{
			answered:        ask(v.items.answered),
			inAnswersThread: comment(v.items.inAnswersThread),
			declined:        ask(v.items.declined),
			open:            ask(v.items.open),
			inOpenThread:    comment(v.items.inOpenThread),
			onIssue:         comment(v.items.onIssue),
			mention:         comment(v.items.mention),
			onIssueMessage:  message(v.items.onIssueMessage),
			aimed:           message(v.items.aimed),
		},
	}
}

func writeAnswersFixture(ctx context.Context, database *store.Store) (err error) {
	defer func() {
		recovered := recover()
		if recovered == nil {
			return
		}
		failure, ok := recovered.(fillFailure)
		if !ok {
			panic(recovered)
		}
		err = failure.err
	}()
	f := &answersFixture{t: fillFailer{}, database: database, batch: &pgx.Batch{}, answersValues: answersValues{seqs: map[string]int{}}}
	if err := f.database.Pool.QueryRow(ctx, `select now()`).Scan(&f.now); err != nil {
		f.t.Fatalf("read the fixture's now: %v", err)
	}
	f.exec(`insert into projects (key, name, default_assignee) values ('AN', 'Answers', 'alice')`)
	f.issue("AN-1", 1, "The queue's database", new("session:"+answersReader), nil)
	f.issue("AN-2", 2, "The queue's pool", new("role:reviewer"), &reader)
	f.issue("AN-3", 3, "The other sessions' work", new("role:reviewer"), nil)
	f.issue("AN-4", 4, "The reader's earlier work", new("session:"+answersReader), nil)
	f.issue("AN-5", 5, "The other sessions' earlier work", new("role:reviewer"), nil)
	f.writeEarlierNoise()
	f.items = f.writeItems()
	f.writeNoise()
	f.placeOtherSessions()
	f.send()
	pass, err := f.database.CatchUpRecipients(ctx, model.PersonWordsEventTypesSQL)
	switch {
	case err != nil:
		f.t.Fatalf("run the catch-up pass over the fixture: %v", err)
	case pass.Hidden || pass.Bound.IsZero():
		f.t.Fatalf("the catch-up pass over the fixture computed no bound, so it set no cursor: %+v", pass)
	case pass.Written != 0:
		f.t.Fatalf("the catch-up pass wrote %d rows the fixture had not written beside its events", pass.Written)
	}
	if err := testdb.ExecSetupMaintenance(ctx, f.database.Pool, `vacuum (analyze)`); err != nil {
		f.t.Fatalf("vacuum and analyze the fixture: %v", err)
	}
	answersWritten = f.answersValues
	return nil
}

type failer interface {
	Helper()
	Fatalf(format string, args ...any)
}

type fillFailer struct{}

func (fillFailer) Helper() {}

func (fillFailer) Fatalf(format string, args ...any) {
	panic(fillFailure{err: fmt.Errorf(format, args...)})
}

type fillFailure struct{ err error }

type answersItems struct {
	answered              *fixtureAsk
	inAnswersThread       *writtenComment
	declined              *fixtureAsk
	open                  *fixtureAsk
	inOpenThread          *writtenComment
	onIssue, mention      *writtenComment
	onIssueMessage, aimed *writtenMessage
}

func (f *answersFixture) writeItems() answersItems {
	minutes := func(n int) time.Time { return f.now.Add(-time.Duration(n) * time.Minute) }
	toReader, toAsker := agentTopic(answersReader), agentTopic(answersAsker)
	issueDocument := f.document(new("AN-1"), "spec", "Spec", answersReader)
	notes := f.document(nil, "queue-notes", "Queue notes", answersReader)
	var items answersItems

	items.answered = f.ask(issueOwner("AN-1"), reader, "Which database backs the queue?", minutes(120))
	f.answer(items.answered, alice, "Postgres.", minutes(50), toReader)
	f.answer(f.ask(issueOwner("AN-2"), asker, "How large is the pool?", minutes(118)), alice, "Eight connections.", minutes(48),
		roleTopic, toReader, toAsker)
	items.declined = f.ask(issueOwner("AN-1"), asker, "May the queue drop old jobs?", minutes(116))
	f.follow(items.declined, answersReader)
	f.decline(items.declined, alice, "Ask the owner of the jobs.", minutes(46), toReader, toAsker)
	f.decline(f.ask(notes.owner(), asker, "Should the notes list each queue?", minutes(114)), alice, "", minutes(44), toReader, toAsker)
	items.inAnswersThread = f.comment(fixtureComment{issue: "AN-1", author: alice, body: "Postgres 18, to be exact.", ask: items.answered, at: minutes(42)})
	f.commentCreated(items.inAnswersThread, toReader)
	items.open = f.ask(issueOwner("AN-1"), reader, "Which jobs may wait?", minutes(41))
	items.inOpenThread = f.comment(fixtureComment{issue: "AN-1", author: alice, body: "Which queue do you mean?", ask: items.open, at: minutes(40)})
	f.commentCreated(items.inOpenThread, toReader)

	items.onIssue = f.comment(fixtureComment{issue: "AN-1", author: alice, body: "The queue needs an index.", at: minutes(38)})
	f.commentCreated(items.onIssue, toReader)
	root := f.comment(fixtureComment{issue: "AN-2", author: reader, body: "I sized the pool at 4.", at: minutes(37)})
	f.commentCreated(root)
	f.commentCreated(f.comment(fixtureComment{issue: "AN-2", author: alice, body: "Make it 8.", replyTo: root, at: minutes(36)}),
		roleTopic, toReader)
	f.commentCreated(f.comment(fixtureComment{document: &notes, author: alice, body: "Add the retry queue.", at: minutes(35)}), toReader)
	f.commentCreated(f.comment(fixtureComment{issue: "AN-1", author: alice, body: "This paragraph is out of date.", at: minutes(34),
		anchor: &model.Anchor{ArtifactID: issueDocument.id, MarkID: "mark-1", Version: 1, Quote: "The queue"}}), toReader)
	items.mention = f.comment(fixtureComment{issue: "AN-2", author: alice, body: "@session-reader, look at the pool.", at: minutes(32)})
	f.commentCreated(items.mention, roleTopic)
	f.commentDelivery(items.mention, answersReader, "sent", minutes(32))

	items.onIssueMessage = f.message(fixtureMessage{issue: "AN-1", author: alice, body: "Ship it today.", at: minutes(30)})
	f.messageCreated(items.onIssueMessage, toReader)
	items.aimed = f.message(fixtureMessage{issue: "AN-2", author: alice, body: "Please resize the pool.", target: new("session:" + answersReader), at: minutes(28)})
	f.messageCreated(items.aimed)
	f.baseDelivery(items.aimed, answersReader, "steer", "sent", minutes(28))
	direct := f.message(fixtureMessage{author: alice, body: "Are you free?", target: new("session:" + answersReader), at: minutes(26)})
	f.messageCreated(direct)
	f.baseDelivery(direct, answersReader, "btw", "queued", minutes(26))
	asked := f.message(fixtureMessage{issue: "AN-1", author: reader, body: "Shall I ship it?", at: minutes(25)})
	f.messageCreated(asked)
	f.messageCreated(f.message(fixtureMessage{issue: "AN-1", author: alice, body: "Yes.", inReplyTo: asked, at: minutes(24)}), toReader)
	answer := f.message(fixtureMessage{author: reader, body: "I am.", target: new("session:" + answersReader), inReplyTo: direct, at: minutes(23)})
	f.messageCreated(answer)
	followUp := f.message(fixtureMessage{author: alice, body: "Then resize the pool.", target: new("session:" + answersReader), inReplyTo: answer, at: minutes(22)})
	f.messageCreated(followUp)
	f.baseDelivery(followUp, answersReader, "btw", "sent", minutes(22))
	return items
}

func (f *answersFixture) placeOtherSessions() {
	for _, table := range []string{"session_projects", "session_reached_projects"} {
		f.exec(`insert into ` + table + ` (session_id, project_key) select 'session-elsewhere-' || n, 'AN' from generate_series(1, 5000) n`)
	}
	f.exec(`insert into session_owners (session_id, login) select 'session-elsewhere-' || n, 'carol' from generate_series(1, 5000) n`)
}

func (f *answersFixture) writeNoise() {
	followed := f.ask(issueOwner("AN-1"), asker, "Should the queue retry?", f.now.Add(-61*time.Hour))
	f.follow(followed, answersReader)
	for i := range 40 {
		at := f.now.Add(-time.Duration(i+1) * 90 * time.Minute)
		f.commentCreated(f.comment(fixtureComment{issue: "AN-1", author: asker, body: fmt.Sprintf("Still looking (%d).", i), ask: followed, at: at}),
			agentTopic(answersReader))
		f.event(issueOwner("AN-1"), "issue.updated", alice, map[string]any{"key": "AN-1", "changed": []string{"status"}},
			at.Add(time.Minute), agentTopic(answersReader))
	}

	for i := range 800 {
		session := model.Actor{Kind: "session", ID: noiseSession(i % 20)}
		at := f.now.Add(-time.Duration(i+1) * 5 * time.Minute)
		topics := []string{roleTopic, agentTopic(session.ID)}
		f.answer(f.ask(issueOwner("AN-3"), session, fmt.Sprintf("Which shard (%d)?", i), at.Add(-time.Hour)), bob, fmt.Sprintf("Shard %d.", i), at, topics...)
		f.decline(f.ask(issueOwner("AN-3"), session, fmt.Sprintf("May I drop shard %d?", i), at.Add(-time.Hour)), bob, "", at, topics...)
		f.commentCreated(f.comment(fixtureComment{issue: "AN-3", author: bob, body: fmt.Sprintf("Shard %d is full.", i), at: at}), topics...)
		f.messageCreated(f.message(fixtureMessage{issue: "AN-3", author: bob, body: fmt.Sprintf("Look at shard %d.", i), at: at}), topics...)
		moved := f.message(fixtureMessage{issue: "AN-3", author: session, body: fmt.Sprintf("Shard %d moved.", i), at: at.Add(-time.Hour)})
		f.messageCreated(f.message(fixtureMessage{issue: "AN-3", author: bob, body: "Thanks.", inReplyTo: moved, at: at}), topics...)
	}

	topics := []string{agentTopic(answersReader)}
	moved := f.message(fixtureMessage{issue: "AN-4", author: reader, body: "The old shard moved.", at: f.now.Add(-150 * time.Hour)})
	for i := range 60 {
		at := f.now.Add(-96*time.Hour - time.Duration(i)*48*time.Hour/60)
		f.answer(f.ask(issueOwner("AN-4"), asker, fmt.Sprintf("Which old shard (%d)?", i), at.Add(-time.Hour)), alice, fmt.Sprintf("Old shard %d.", i), at, topics...)
		f.decline(f.ask(issueOwner("AN-4"), asker, fmt.Sprintf("May I drop old shard %d?", i), at.Add(-time.Hour)), alice, "Not now.", at, topics...)
		f.commentCreated(f.comment(fixtureComment{issue: "AN-4", author: alice, body: fmt.Sprintf("Old shard %d is full.", i), at: at}), topics...)
		f.messageCreated(f.message(fixtureMessage{issue: "AN-4", author: alice, body: fmt.Sprintf("Look at old shard %d.", i), at: at}), topics...)
		f.messageCreated(f.message(fixtureMessage{issue: "AN-4", author: alice, body: fmt.Sprintf("Thanks (%d).", i), inReplyTo: moved, at: at}), topics...)
	}
}

const (
	earlierNoiseEvents   = 20_000
	earlierNoiseBatch    = 4_000
	earlierNoiseSessions = 2_000
	earlierNoiseReceipts = 4_000
)

// Older deliveries to many sessions prevent this small fixture from favoring a scan of every event,
// and the receipts of older mentions a scan of every mention's receipts.
// Tests count no delivery older than a week, so these rows need not be retained in f.events.
func (f *answersFixture) writeEarlierNoise() {
	owner := issueOwner("AN-5")
	f.seqs[owner.key] = earlierNoiseEvents
	for first := 1; first <= earlierNoiseEvents; first += earlierNoiseBatch {
		f.exec(`
			with noise as (
				select n, (array['ask.answered', 'comment.created', 'message.created', 'message.answered', 'ask.resolved'])[1 + n % 5] as type,
				       'session-earlier-' || lpad((n % $9::int)::text, 4, '0') as session,
				       $2::timestamptz - interval '8 days' - make_interval(mins => n * 3) as at
				from generate_series($1::int, $10::int) n
			), written as (
				insert into events (issue_key, seq, type, actor, payload, notify, created_at)
				select $3, n, type, $4::jsonb, jsonb_build_object('id', gen_random_uuid()::text), true, at
				from noise
				returning id, seq, created_at
			), delivered as (
				insert into event_delivery_state (id, published_at, published_destinations)
				select written.id, noise.at, array[$5 || noise.type, $6 || noise.session]
				from written join noise on noise.n = written.seq
			)
			insert into event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at)
			select written.id, $7, noise.session, $8, 1, true, false, written.created_at
			from written join noise on noise.n = written.seq
		`, first, f.now, owner.key, f.encode(bob), owner.topicStem, contracts.AgentTopicPrefix,
			model.RecipientKindSession, model.RecipientReasonPublished, earlierNoiseSessions, first+earlierNoiseBatch-1)
	}
	f.exec(`
		with written as (
			insert into events (seq, type, actor, payload, notify, created_at)
			select 0, 'comment.delivery', $1::jsonb,
			       jsonb_build_object('comment_id', gen_random_uuid()::text, 'target', 'session:' || session, 'attempt', 1,
			                          'delivery', 'steer', 'session_id', session, 'state', 'sent'),
			       false, at
			from generate_series(1, $2::int) n
			cross join lateral (
				select 'session-earlier-' || lpad((n % $3::int)::text, 4, '0') as session,
				       $4::timestamptz - interval '8 days' - make_interval(mins => n * 3) as at
			) old
			returning id, created_at
		)
		insert into event_delivery_state (id, published_at) select id, created_at from written
	`, f.encode(bob), earlierNoiseReceipts, earlierNoiseSessions, f.now)
}

func (f *answersFixture) delivered(session string, since, until time.Time) int {
	count := 0
	for _, event := range f.events {
		if event.actor.Kind == "user" && slices.Contains(personWordTypes, event.eventType) &&
			!event.at.Before(since) && !event.at.After(until) && slices.Contains(event.topics, agentTopic(session)) {
			count++
		}
	}
	return count
}

func (f *answersFixture) exec(statement string, arguments ...any) {
	f.batch.Queue(statement, arguments...)
}

func (f *answersFixture) send() {
	f.t.Helper()
	queued := f.batch.QueuedQueries
	results := f.database.Pool.SendBatch(context.Background(), f.batch)
	for _, statement := range queued {
		if _, err := results.Exec(); err != nil {
			results.Close()
			f.t.Fatalf("write the fixture: %s: %v", statement.SQL, err)
		}
	}
	if err := results.Close(); err != nil {
		f.t.Fatalf("write the fixture: %v", err)
	}
	f.batch = &pgx.Batch{}
}

func (f *answersFixture) encode(value any) []byte {
	f.t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		f.t.Fatalf("encode %T: %v", value, err)
	}
	return encoded
}

func (f *answersFixture) issue(key string, number int, title string, route *string, claimant *model.Actor) {
	var claim []byte
	var claimedAt *time.Time
	if claimant != nil {
		claim = f.encode(claimant)
		claimedAt = new(f.now.Add(-70 * time.Hour))
	}
	f.exec(`
		insert into issues (key, project_key, number, title, route, created_by, rank, claimed_by, claimed_at)
		values ($1, 'AN', $2, $3, $4, $5, $6, $7, $8)
	`, key, number, title, route, f.encode(alice), fmt.Sprintf("U%d", number), claim, claimedAt)
}

func (f *answersFixture) document(issueKey *string, slug, name, session string) fixtureDocument {
	document := fixtureDocument{id: uuid.NewString(), slug: slug, name: name}
	f.exec(`
		insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ($1, $2, 'AN', $3, $4, 'doc', $2::text is not null, $5)
	`, document.id, issueKey, slug, name, f.encode(model.Actor{Kind: "session", ID: session}))
	return document
}

func (f *answersFixture) event(owner eventOwner, eventType string, actor model.Actor, payload any, at time.Time, topics ...string) {
	seq := 0
	destinations := []string{}
	var publishedAt *time.Time
	if owner.key != "" {
		f.seqs[owner.key]++
		seq = f.seqs[owner.key]
		destinations = append(destinations, owner.topicStem+eventType)
		publishedAt = &at
	}
	destinations = append(destinations, topics...)
	f.exec(`
		with written as (
			insert into events (issue_key, artifact_id, seq, type, actor, payload, notify, created_at)
			values ($1, $2, $3, $4, $5, $6, $7, $8)
			returning id
		)
		insert into event_delivery_state (id, published_at, published_destinations) select id, $9::timestamptz, $10::text[] from written
	`, owner.issueKey, owner.artifactID, seq, eventType, f.encode(actor), f.encode(payload), actor.Kind == "user", at, publishedAt, destinations)
	if sessions := publishedSessions(destinations); !f.rowless && len(sessions) > 0 && actor.Kind == "user" && slices.Contains(personWordTypes, eventType) {
		f.exec(`
			insert into event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at)
			select `+store.LatestEventID+`, $2, s.addressee, $3, s.place, true, false, $4
			from unnest($1::text[]) with ordinality s (addressee, place)
		`, sessions, model.RecipientKindSession, model.RecipientReasonPublished, at)
	}
	f.events = append(f.events, fixtureEvent{eventType: eventType, actor: actor, at: at, topics: destinations})
}

func publishedSessions(destinations []string) []string {
	var sessions []string
	for _, topic := range destinations {
		if session, ok := subjectnames.SessionOfSubject(topic); ok && !slices.Contains(sessions, session) {
			sessions = append(sessions, session)
		}
	}
	return sessions
}

func (f *answersFixture) sendReceipt(kind, post, target string, at time.Time) {
	f.exec(`
		insert into delivery_intents (post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id, state, created_at, settled_at, receipt_event_id)
		values ($1, $2, $3, 1, $3, 'direct', 'steer', $2::uuid::text || ':steer', 'sent', $4, $4, (select max(id) from events))
	`, kind, post, target, at)
}

type fixtureAsk struct {
	model.Ask
	owner eventOwner
}

func (f *answersFixture) ask(owner eventOwner, author model.Actor, question string, at time.Time) *fixtureAsk {
	ask := &fixtureAsk{owner: owner, Ask: model.Ask{
		ID: uuid.NewString(), IssueKey: owner.issueKey, ArtifactID: owner.artifactID, Author: author,
		Kind: "question", Question: question, Options: []model.AskOption{}, Urgency: "med", State: "open", CreatedAt: at,
	}}
	f.exec(`
		insert into asks (id, issue_key, artifact_id, author, question, created_at) values ($1, $2, $3, $4, $5, $6)
	`, ask.ID, ask.IssueKey, ask.ArtifactID, f.encode(author), question, at)
	if author.Kind == "session" {
		f.follow(ask, author.ID)
	}
	return ask
}

func (f *answersFixture) follow(ask *fixtureAsk, session string) {
	f.exec(`insert into ask_followers (ask_id, session_id, since) values ($1, $2, $3)`, ask.ID, session, ask.CreatedAt)
}

func (f *answersFixture) answer(ask *fixtureAsk, person model.Actor, text string, at time.Time, topics ...string) {
	previous := ask.Answer
	ask.State = "answered"
	ask.Answer = &model.AskAnswer{User: person.ID, Selected: []string{}, Text: &text, At: at}
	f.exec(`select by_hand.settle($1, 'answered', $2)`, ask.ID, f.encode(ask.Answer))
	f.event(ask.owner, "ask.answered", person, model.AskAnsweredEventPayload{
		AskEventPayload: model.NewAskEventPayload(ask.Ask, model.ReferenceChanges{}, ""),
		PreviousAnswer:  previous,
	}, at, topics...)
}

func (f *answersFixture) decline(ask *fixtureAsk, person model.Actor, note string, at time.Time, topics ...string) {
	ask.State = "resolved"
	ask.Resolution = &model.AskResolution{
		Kind: model.AskResolutionDeclined, Reason: note, DispatchWords: model.DeclineDispatchWords, Actor: person, At: at,
	}
	f.exec(`select by_hand.settle($1, 'resolved', null, $2)`, ask.ID, f.encode(ask.Resolution))
	f.event(ask.owner, "ask.resolved", person, model.NewAskEventPayload(ask.Ask, model.ReferenceChanges{}, ""), at, topics...)
}

type fixtureComment struct {
	issue    string
	document *fixtureDocument
	author   model.Actor
	body     string
	replyTo  *writtenComment
	ask      *fixtureAsk
	anchor   *model.Anchor
	at       time.Time
}

type writtenComment struct {
	model.Comment
	owner    eventOwner
	ask      *fixtureAsk
	document *fixtureDocument
}

func (f *answersFixture) comment(c fixtureComment) *writtenComment {
	written := &writtenComment{ask: c.ask, document: c.document, Comment: model.Comment{
		ID: uuid.NewString(), Author: c.author, Body: c.body, Anchor: c.anchor, CreatedAt: c.at,
		Mentions: []model.Mention{}, Deliveries: []model.CommentDelivery{},
	}}
	if c.document != nil {
		written.owner = c.document.owner()
		written.ArtifactID = &c.document.id
	} else {
		written.owner = issueOwner(c.issue)
		written.IssueKey = &c.issue
	}
	if c.replyTo != nil {
		written.ReplyTo = &c.replyTo.ID
		written.Answers = &c.replyTo.ID
	}
	if c.ask != nil {
		written.AskID = &c.ask.ID
	}
	var anchor []byte
	if c.anchor != nil {
		anchor = f.encode(c.anchor)
	}
	f.exec(`
		insert into comments (id, issue_key, artifact_id, author, body, reply_to, answers, ask_id, anchor, created_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
	`, written.ID, written.IssueKey, written.ArtifactID, f.encode(c.author), c.body, written.ReplyTo, written.Answers,
		written.AskID, anchor, c.at)
	return written
}

func (f *answersFixture) commentCreated(c *writtenComment, topics ...string) {
	f.event(c.owner, "comment.created", c.Author, f.commentPayload(c), c.CreatedAt, topics...)
}

func (f *answersFixture) commentPayload(c *writtenComment) model.CommentEventPayload {
	payload := model.CommentEventPayload{Comment: c.Comment}
	if c.document != nil {
		payload.ArtifactName, payload.ProjectKey, payload.ArtifactSlug = c.document.name, "AN", c.document.slug
	}
	if c.ask != nil {
		payload.AskQuestion, payload.AskState = c.ask.Question, c.ask.State
	}
	return payload
}

type fixtureMessage struct {
	issue     string
	author    model.Actor
	body      string
	target    *string
	inReplyTo *writtenMessage
	at        time.Time
	broadcast string
	position  int
}

type writtenMessage struct {
	model.Message
	owner     eventOwner
	replyBody string
	head      string
	session   *string
}

func (f *answersFixture) broadcast(author model.Actor, body, delivery string) string {
	id := uuid.NewString()
	f.exec(`insert into broadcasts (id, author, body, delivery) values ($1, $2, $3, $4)`, id, f.encode(author), body, delivery)
	return id
}

func (f *answersFixture) message(m fixtureMessage) *writtenMessage {
	written := &writtenMessage{Message: model.Message{
		ID: uuid.NewString(), Author: m.author, Body: m.body, Target: m.target, CreatedAt: m.at,
		Deliveries: []model.MessageDelivery{},
	}}
	written.head = written.ID
	if m.issue != "" {
		written.owner = issueOwner(m.issue)
		written.IssueKey = &m.issue
	} else if session, ok := strings.CutPrefix(*m.target, "session:"); ok {
		written.session = &session
	}
	var answerTarget *string
	if m.inReplyTo != nil {
		written.InReplyTo = &m.inReplyTo.ID
		written.replyBody = m.inReplyTo.Body
		written.head, written.session = m.inReplyTo.head, m.inReplyTo.session
		if m.author.Kind == "session" {
			answerTarget = m.target
		}
	}
	if m.broadcast != "" {
		written.BroadcastID = &m.broadcast
	}
	f.exec(`
		insert into comments (id, issue_key, direct_session_id, author, body, answer_target, answers, reply_to, created_at,
		                      broadcast_id, broadcast_position, moved)
		values ($1, $2, $3, $4, $5, $6, $7, nullif($8::uuid, $1::uuid), $9, $10, case when $10::uuid is not null then $11::integer end, true)
	`, written.ID, written.IssueKey, written.session, f.encode(m.author), m.body, answerTarget, written.InReplyTo, written.head,
		m.at, written.BroadcastID, m.position)
	return written
}

func (f *answersFixture) messageCreated(m *writtenMessage, topics ...string) {
	eventType := "message.created"
	if m.InReplyTo != nil {
		eventType = "message.answered"
	}
	f.event(m.owner, eventType, m.Author, model.MessageEventPayload{Message: m.Message, ReplyBody: m.replyBody}, m.CreatedAt, topics...)
}

func (f *answersFixture) commentDelivery(c *writtenComment, session, state string, at time.Time) {
	f.exec(`
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, created_at)
		values ($1, $2, 1, 'steer', $3, $4, $5)
	`, c.ID, "session:"+session, session, state, at)
	if state != model.DeliveryStatePending {
		f.event(c.owner, "comment.delivery", relay, model.CommentDeliveryEventPayload{
			CommentID: c.ID, Target: "session:" + session, Attempt: 1, Delivery: "steer", SessionID: &session, State: state,
		}, at)
	}
}

func (f *answersFixture) commentReceipt(c *writtenComment, session, state string, at time.Time) {
	f.event(c.owner, "comment.delivery", c.Author, model.CommentDeliveryEventPayload{
		CommentID: c.ID, Target: "session:" + session, Attempt: 1, Delivery: "steer", SessionID: &session, State: state,
	}, at)
}

func (f *answersFixture) mentionTarget(m *writtenMessage, delivery string) {
	f.exec(`
		insert into comment_mentions (comment_id, target, delivery, resolved_session_id)
		values ($1, $2, $3, case when $2::text like 'session:%' then substring($2::text from 9) end)
		on conflict (comment_id, target) do nothing
	`, m.ID, m.Target, delivery)
}

func (f *answersFixture) messageAttempt(m *writtenMessage, session, delivery, state string, at time.Time) {
	f.mentionTarget(m, delivery)
	f.exec(`
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, created_at)
		values ($1, $2, 1, $3, nullif($4, ''), $5, $6)
	`, m.ID, m.Target, delivery, session, state, at)
}

func (f *answersFixture) messageDelivery(m *writtenMessage, session, delivery, state string, at time.Time) {
	f.messageAttempt(m, session, delivery, state, at)
	if state != model.DeliveryStatePending {
		f.event(m.owner, "message.delivery", relay, model.MessageDeliveryEventPayload{
			MessageID: m.ID, Attempt: 1, Delivery: delivery, SessionID: session, State: state,
		}, at)
	}
}

func (f *answersFixture) baseDelivery(m *writtenMessage, session, delivery, state string, at time.Time) {
	f.messageDelivery(m, session, delivery, state, at)
	f.sendReceipt(model.IntentPostMessage, m.ID, *m.Target, at)
}

var relay = model.Actor{Kind: "system", ID: "dispatch"}

func newCommandAnswersFixture(t *testing.T) *answersFixture {
	t.Helper()
	return &answersFixture{t: t, database: storetest.Open(t), now: time.Now().UTC().Truncate(time.Microsecond),
		batch: &pgx.Batch{}, seqs: map[string]int{}}
}

type commandAttempt struct {
	mode, state, failure string
	acceptedAt           *time.Time
	reply                *writtenMessage
	receiptAt            time.Time
}

func (f *answersFixture) commandDelivery(m *writtenMessage, attempt int, a commandAttempt) {
	var replyID *string
	if a.reply != nil {
		replyID = &a.reply.ID
	}
	f.mentionTarget(m, a.mode)
	f.exec(`
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state,
		                                error, reply_id, accepted_at, accepted_as, requested_by, created_at)
		values ($1, $2, $3, $4, $5, $6, nullif($7, ''), $8, $9,
		        case when $9::timestamptz is not null then 'user_turn' end, $10, $11)
	`, m.ID, m.Target, attempt, a.mode, answersReader, a.state, a.failure, replyID, a.acceptedAt,
		f.encode(m.Author), m.CreatedAt)
	actor := m.Author
	if a.failure != "" {
		actor = reader
	}
	f.event(m.owner, "message.delivery", actor, model.MessageDeliveryEventPayload{
		MessageID: m.ID, Attempt: attempt, Delivery: a.mode, SessionID: answersReader, State: a.state, Error: a.failure,
	}, a.receiptAt)
}

func (f *answersFixture) editComment(c *writtenComment, body string, at time.Time, topics ...string) {
	c.Body = body
	c.EditedAt = new(at.Format(time.RFC3339Nano))
	f.exec(`update comments set body = $2, edited_at = $3 where id = $1`, c.ID, body, at)
	f.event(c.owner, "comment.edited", c.Author, f.commentPayload(c), at, topics...)
}

func (f *answersFixture) deleteComment(c *writtenComment, at time.Time, topics ...string) {
	c.Body, c.DeletedAt, c.DeletedBy = "", &at, &c.Author
	f.exec(`update comments set body = '', deleted_at = $2, deleted_by = $3 where id = $1`, c.ID, at, f.encode(c.Author))
	f.event(c.owner, "comment.deleted", c.Author, f.commentPayload(c), at, topics...)
}

func (f *answersFixture) editMessage(m *writtenMessage, body string, at time.Time, topics ...string) {
	m.Body, m.EditedAt = body, &at
	f.exec(`update comments set body = $2, edited_at = $3 where id = $1`, m.ID, body, at)
	f.event(m.owner, "message.edited", m.Author, model.MessageEventPayload{Message: m.Message, ReplyBody: m.replyBody}, at, topics...)
}

func (f *answersFixture) deleteMessage(m *writtenMessage, at time.Time, topics ...string) {
	m.Body, m.DeletedAt, m.DeletedBy = "", &at, &m.Author
	f.exec(`update comments set body = '', deleted_at = $2, deleted_by = $3 where id = $1`, m.ID, at, f.encode(m.Author))
	f.event(m.owner, "message.deleted", m.Author, model.MessageEventPayload{Message: m.Message}, at, topics...)
}

func (f *answersFixture) rewordAsk(ask *fixtureAsk, question string, at time.Time, topics ...string) {
	f.rewordAskBy(ask.Author, ask, question, at, topics...)
}

func (f *answersFixture) rewordAskBy(editor model.Actor, ask *fixtureAsk, question string, at time.Time, topics ...string) {
	ask.Question = question
	ask.EditedAt = new(at.Format(time.RFC3339Nano))
	f.exec(`update asks set question = $2, edited_at = $3 where id = $1`, ask.ID, question, at)
	f.event(ask.owner, "ask.edited", editor, model.NewAskEventPayload(ask.Ask, model.ReferenceChanges{}, ""), at, topics...)
}
