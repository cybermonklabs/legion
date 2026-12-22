package outbox

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/recipients"
	"github.com/sjawhar/envoy/internal/dispatch/recipients/recipientstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestEveryEventThatHadARecipientLookupWritesItsRecipientsAtCommit is the walking row beside the
// API's test of the same name, which drives each entry of recipientstest.Rows through the route
// that writes it.
//
// The pairs need no database: every event type, under each actor, payload and routing, through
// selectEventDestinations over a lookup that answers sessions of its own for each read, reaches
// each session and role by an arm (destination.route, destination.reason), and the pairs of a route
// and a type it takes are the pairs the list names, none more and none fewer, the route arm's
// aside, which every notifying type takes.
//
// The arms need no database either: over the same walk, the arms recipients.Arms admits for each
// type, actor and payload are the arms the lookup path takes under either routing, since the arms
// read the routing in SQL at the commit, and the route arm is admitted exactly where the event
// notifies and is not a targeted message. A reply whose reply_to is no uuid gets no arm that reads
// it, as the lookups read no thread for it.
//
// The whole set appends every type, by four actors, through the broker on the two issues of one
// fixture world (seedStaticWorld), and holds the rows each write recorded at its commit to what
// the lookup path chooses for the same event once its mark and rows are gone: the same session
// and role addressees in SelectWriteDestinations' answer, each with the reason the lookup path
// gives it, so a row of the lookup path can carry only a reason that event_recipients admits; and
// the rows' place order is the order of the lookup path's list, since the outbox sends a marked
// event's rows in place order. Every pair the list names is written by some event of it.
//
// A copy that addPostIntentCopy builds, behind a mention intent of an event an older build wrote,
// carries its arm too, and the batch that publishes that event writes its rows.
func TestEveryEventThatHadARecipientLookupWritesItsRecipientsAtCommit(t *testing.T) {
	t.Parallel()
	t.Run("the pairs", func(t *testing.T) {
		t.Parallel()
		walkThePairs(t)
	})
	t.Run("the arms", func(t *testing.T) {
		t.Parallel()
		walkTheArms(t)
	})
	t.Run("the whole set", func(t *testing.T) {
		t.Parallel()
		walkTheWholeSet(t)
	})
	t.Run("a copy behind a mention intent", func(t *testing.T) {
		t.Parallel()
		walkACopyBehindAMentionIntent(t)
	})
}

// staticPair is one pair of the route table and the reason its rows carry: an arm's number, its
// reason and an event type.
type staticPair struct{ route, reason, eventType string }

func (p staticPair) String() string {
	return fmt.Sprintf("route %s (%s) for %s", p.route, p.reason, p.eventType)
}

// listedPairs is every pair recipientstest.Rows names, by the cases of the entries that name it.
func listedPairs() map[staticPair]string {
	listed := map[staticPair]string{}
	for _, row := range recipientstest.Rows {
		if row.Route == "" {
			continue
		}
		pair := staticPair{row.Route, row.Reason, row.Type}
		if cases, ok := listed[pair]; ok {
			listed[pair] = cases + ", " + row.Case
		} else {
			listed[pair] = row.Case
		}
	}
	return listed
}

func sortedPairs[V any](pairs map[staticPair]V) []staticPair {
	return slices.SortedFunc(maps.Keys(pairs), func(a, b staticPair) int {
		return cmp.Or(cmp.Compare(a.route, b.route), cmp.Compare(a.reason, b.reason), cmp.Compare(a.eventType, b.eventType))
	})
}

// staticAddressee is the session or role dest reaches, as event_recipients names it, and false for
// an owner subject and a relay intent, which no arm chooses.
func staticAddressee(dest destination) (kind, addressee string, ok bool) {
	switch {
	case dest.intent != nil:
		return "", "", false
	case dest.role != "":
		return "role", dest.role, true
	}
	session, ok := strings.CutPrefix(dest.subject, contracts.AgentTopicPrefix)
	return "session", session, ok
}

// probeLookup answers each recipient read with sessions of its own, named for the read, so an arm
// that reads one names a session no earlier arm of the event took: destinations adds a subject
// once, and the first arm that names it keeps it. A reply's thread answers a writer of the thread
// and a credit of its document alone, the two reasons of that arm.
type probeLookup struct{}

func (probeLookup) followers(string) ([]string, error) { return []string{"probe-follower"}, nil }

func (probeLookup) rootCommentAuthor(string) (model.Actor, bool, error) {
	return model.Actor{Kind: "session", ID: "probe-root-author"}, true, nil
}

func (probeLookup) messageAuthor(string) (model.Actor, bool, error) {
	return model.Actor{Kind: "session", ID: "probe-message-author"}, true, nil
}

func (probeLookup) documentAuthors(string) ([]string, error) {
	return []string{"probe-document-credit"}, nil
}

func (probeLookup) commentRecipients(string) ([]threadRecipient, error) {
	return []threadRecipient{{sessionID: "probe-thread-member", fromThread: true}, {sessionID: "probe-thread-credit"}}, nil
}

func (probeLookup) primaryDocumentAuthors(string) ([]string, error) {
	return []string{"probe-primary-credit"}, nil
}

func (probeLookup) mentionDeliveries(string) (mentionDeliveries, error) {
	return newMentionDeliveries(), nil
}

func (probeLookup) mentionFallbackKeys(string) (map[string]string, error) { return nil, nil }

func (probeLookup) threadLeaves(string) ([]string, error) { return nil, nil }

func (probeLookup) intentsOfEvent(int64) []eventIntent { return nil }

// namedPayload is a payload an event is sent with, and what it names, for a failure to say.
type namedPayload struct {
	name    string
	payload any
}

// pairPayloads are the payloads each type of the walk is sent with: one that names nothing a
// route reads but the event's own id, each key a route reads, one at a time beside that id, a
// message's target among them, and a quiet one.
func pairPayloads() []namedPayload {
	const (
		id       = "00000000-0000-0000-0000-00000000e001"
		thread   = "00000000-0000-0000-0000-00000000e002"
		document = "00000000-0000-0000-0000-00000000e003"
		message  = "00000000-0000-0000-0000-00000000e004"
		ask      = "00000000-0000-0000-0000-00000000e005"
	)
	with := func(key string, value any) map[string]any { return map[string]any{"id": id, key: value} }
	return []namedPayload{
		{"no key a route reads", map[string]any{"id": id}},
		{"ask_id", with("ask_id", ask)},
		{"reply_to", with("reply_to", thread)},
		{"anchor.artifact_id", with("anchor", map[string]any{"artifact_id": document})},
		{"in_reply_to", with("in_reply_to", message)},
		{"session_id", with("session_id", "probe-named-session")},
		{"named_targets", with("named_targets", []any{"session:probe-answer-party", "role:probe-role"})},
		{"previous_claim", with("previous_claim", map[string]any{"actor": map[string]any{"kind": "session", "id": "probe-previous-claimant"}})},
		{"artifact_id", with("artifact_id", document)},
		{"target", with("target", "session:probe-target")},
		{"quiet", with("quiet", true)},
	}
}

// pairActors are the actors of the pairs' walk: a person, and an agent, whose child.* events are
// the only ones of an agent that notify.
var pairActors = []struct {
	name  string
	actor model.Actor
}{
	{"a person's", model.Actor{Kind: "user", ID: "alice"}},
	{"an agent's", model.Actor{Kind: "session", ID: "probe-actor"}},
}

// pairRoutings are the two routings of the pairs' walk: an issue routed to a session and claimed
// by another, and one neither routed nor claimed.
var pairRoutings = []struct {
	name    string
	routing routing
}{
	{"routed to a session and claimed by another", routing{route: new("session:probe-route"), claimant: "probe-claimant"}},
	{"neither routed nor claimed", routing{}},
}

// walkThePairs runs selectEventDestinations over every type of contracts.DispatchEventTypes, by
// each of pairActors, with each payload of pairPayloads, under each of pairRoutings, and holds the
// pairs it takes to recipientstest.Rows.
func walkThePairs(t *testing.T) {
	broker := events.NewBroker()
	taken := map[staticPair]string{}
	for _, eventType := range contracts.DispatchEventTypes {
		for _, actor := range pairActors {
			for _, variant := range pairPayloads() {
				for _, routed := range pairRoutings {
					event := model.Event{ID: 1, IssueKey: new("T-1"), Project: "TT", Type: eventType, Actor: actor.actor, Payload: variant.payload}
					event.Notify = broker.Notify(event)
					walked := fmt.Sprintf("%s %s with %s, %s", actor.name, eventType, variant.name, routed.name)
					item := &batchEvent{pendingEvent: pendingEvent{event: event, routing: routed.routing}, delivered: map[string]struct{}{}}
					selected, err := selectEventDestinations(item, probeLookup{})
					if err != nil {
						t.Fatalf("%s: select its destinations: %v", walked, err)
					}
					for _, dest := range selected.list {
						kind, addressee, ok := staticAddressee(dest)
						if !ok {
							continue
						}
						if dest.route == "" || dest.reason == "" {
							t.Errorf("%s reaches the %s %s by no arm (route %q, reason %q)", walked, kind, addressee, dest.route, dest.reason)
							continue
						}
						pair := staticPair{dest.route, dest.reason, eventType}
						if _, ok := taken[pair]; !ok {
							taken[pair] = walked
						}
					}
				}
			}
		}
	}
	listed := listedPairs()
	for _, pair := range sortedPairs(taken) {
		if _, ok := listed[pair]; !ok && pair.route != "1" {
			t.Errorf("%s takes %s, which recipientstest.Rows does not list", taken[pair], pair)
		}
	}
	for _, pair := range sortedPairs(listed) {
		if _, ok := taken[pair]; !ok {
			t.Errorf("recipientstest.Rows lists %q, %s, which no event of the walk takes", listed[pair], pair)
		}
	}
}

// recipientRules are the model's rules as the write reads them, in SQL (recipients.Rules).
var recipientRules = recipients.Rules{
	MentionSession:      model.MentionSessionSQL,
	MentionAbandoned:    model.MentionAbandonedSQL,
	RoleRoutePattern:    model.RoleRoutePattern,
	SessionRoutePattern: model.SessionRoutePattern,
	PersonWordsTypes:    model.PersonWordsEventTypesSQL,
}

// writtenEvent is event as the write reads it (recipients.Event), its payload decoded from the
// JSON its insert writes.
func writtenEvent(t *testing.T, event model.Event) recipients.Event {
	t.Helper()
	raw, err := json.Marshal(event.Payload)
	if err != nil {
		t.Fatalf("encode the %s's payload: %v", event.Type, err)
	}
	payload, err := recipients.DecodePayload(raw)
	if err != nil {
		t.Fatalf("decode the %s's payload %s: %v", event.Type, raw, err)
	}
	return recipients.Event{
		Type: event.Type, Notify: event.Notify, ActorKind: event.Actor.Kind, ActorID: event.Actor.ID,
		IssueKey: event.IssueKey, ArtifactID: event.ArtifactID, Payload: payload,
	}
}

// admittedArms is the route of each arm recipients.Arms admits for event, each value it binds a
// parameter of its own.
func admittedArms(t *testing.T, event model.Event) map[string]bool {
	t.Helper()
	bound := 0
	bind := func(any) string {
		bound++
		return "$" + strconv.Itoa(bound)
	}
	routes := map[string]bool{}
	for _, arm := range recipients.Arms(writtenEvent(t, event), recipientRules, bind) {
		routes[arm.Route] = true
	}
	return routes
}

// walkTheArms holds the arms recipients.Arms admits for every type, actor and payload of the pairs'
// walk to the arms selectEventDestinations takes for the same event under either of pairRoutings,
// and to the route arm's own gate; then holds that a reply to an id that is no uuid gets no arm
// that reads it.
func walkTheArms(t *testing.T) {
	broker := events.NewBroker()
	for _, eventType := range contracts.DispatchEventTypes {
		for _, actor := range pairActors {
			for _, variant := range pairPayloads() {
				event := model.Event{ID: 1, IssueKey: new("T-1"), Project: "TT", Type: eventType, Actor: actor.actor, Payload: variant.payload}
				event.Notify = broker.Notify(event)
				walked := fmt.Sprintf("%s %s with %s", actor.name, eventType, variant.name)
				taken := map[string]bool{}
				for _, routed := range pairRoutings {
					item := &batchEvent{pendingEvent: pendingEvent{event: event, routing: routed.routing}, delivered: map[string]struct{}{}}
					selected, err := selectEventDestinations(item, probeLookup{})
					if err != nil {
						t.Fatalf("%s, %s: select its destinations: %v", walked, routed.name, err)
					}
					for _, dest := range selected.list {
						if _, _, ok := staticAddressee(dest); ok {
							taken[dest.route] = true
						}
					}
				}
				admitted := admittedArms(t, event)
				for _, route := range slices.Sorted(maps.Keys(admitted)) {
					if !taken[route] {
						t.Errorf("%s: recipients.Arms admits arm %s, which the lookup path takes under neither routing", walked, route)
					}
				}
				for _, route := range slices.Sorted(maps.Keys(taken)) {
					if !admitted[route] {
						t.Errorf("%s: the lookup path takes arm %s, which recipients.Arms does not admit", walked, route)
					}
				}
				targeted := (eventType == "message.created" || eventType == "message.answered") && payloadString(event.Payload, "target") != ""
				if want := event.Notify && !targeted; admitted["1"] != want {
					t.Errorf("%s (notifies: %t, targeted: %t): recipients.Arms admits the route arm: %t, want %t",
						walked, event.Notify, targeted, admitted["1"], want)
				}
			}
		}
	}
	for _, eventType := range []string{"comment.created", "comment.edited", "comment.deleted"} {
		event := model.Event{ID: 1, IssueKey: new("T-1"), Project: "TT", Type: eventType, Actor: pairActors[0].actor,
			Payload: map[string]any{"id": "00000000-0000-0000-0000-00000000e001", "reply_to": "not-a-uuid"}}
		event.Notify = broker.Notify(event)
		admitted := admittedArms(t, event)
		for _, route := range []string{"4a", "4b"} {
			if admitted[route] {
				t.Errorf("a person's %s replying to an id that is no uuid gets arm %s, which would read that id as a uuid", eventType, route)
			}
		}
		if !admitted["1"] {
			t.Errorf("a person's %s replying to an id that is no uuid loses the route arm with the thread's", eventType)
		}
	}
}

// The sessions and the role of the fixture world (seedStaticWorld), each the answer of one read.
const (
	worldRoute       = "session-r"
	worldClaimant    = "session-c"
	worldSpecCredit  = "session-d"
	worldNotesCredit = "session-e"
	worldWriter      = "session-w"
	worldFollower    = "session-f"
	worldLeaver      = "session-l"
	worldAskFollower = "session-a"
	worldMessenger   = "session-m"
	worldNamed       = "session-n"
	worldParty       = "session-p"
	worldPrevious    = "session-v"
	worldRole        = "r"
)

// worldIssue is one issue of the fixture world and what its events name: its primary spec, which
// worldSpecCredit wrote; a notes document, which worldNotesCredit wrote, so a thread on it is
// credited by a session the primary spec's arm does not take first; a thread on the notes, whose
// root worldWriter wrote, which worldFollower follows and worldLeaver wrote in and then left, and
// a person's reply in it; a person's comment heading a thread of its own on the notes; an ask,
// which worldAskFollower follows, and a person's comment in its thread; and a message
// worldMessenger wrote.
type worldIssue struct {
	key, spec, notes, root, reply, head, ask, askComment, message string
}

// seedStaticWorld builds the fixture world on database: I-1, routed to worldRoute and claimed by
// worldClaimant, and I-2, neither routed nor claimed, each a worldIssue. Its role worldRole is held
// where the test's Deps are withHeldRoles.
func seedStaticWorld(t *testing.T, database *store.Store) []worldIssue {
	t.Helper()
	route := "session:" + worldRoute
	seedIssue(t, database, "I-1", &route)
	seedSecondIssue(t, database, "I-2")
	claimIssue(t, database, "I-1", model.Actor{Kind: "session", ID: worldClaimant})
	return []worldIssue{seedWorldIssue(t, database, "I-1", 1), seedWorldIssue(t, database, "I-2", 2)}
}

func seedWorldIssue(t *testing.T, database *store.Store, key string, number int) worldIssue {
	t.Helper()
	alice := model.Actor{Kind: "user", ID: "alice"}
	session := func(id string) model.Actor { return model.Actor{Kind: "session", ID: id} }
	w := worldIssue{key: key}
	w.spec = seedDocument(t, database, &key, fmt.Sprintf("spec-%d", number), session(worldSpecCredit), []model.Actor{session(worldSpecCredit)})
	makePrimary(t, database, w.spec)
	w.notes = seedDocument(t, database, &key, fmt.Sprintf("notes-%d", number), session(worldNotesCredit), []model.Actor{session(worldNotesCredit)})
	w.root = seedThreadComment(t, database, key, w.notes, session(worldWriter), nil)
	seedThreadComment(t, database, key, "", session(worldLeaver), &w.root)
	chooseThread(t, database, w.root, worldFollower, true)
	chooseThread(t, database, w.root, worldLeaver, false)
	w.reply = seedThreadComment(t, database, key, "", alice, &w.root)
	w.head = seedThreadComment(t, database, key, w.notes, alice, nil)
	w.ask = seedAsk(t, database, key, alice, "Ship it?")
	seedFollower(t, database, w.ask, worldAskFollower)
	w.askComment = seedAskComment(t, database, key, w.ask, alice)
	w.message = seedMessage(t, database, key, session(worldMessenger), "A message.", nil)
	return w
}

// seedAskComment inserts a comment author wrote in the thread of askID, and returns its id.
func seedAskComment(t *testing.T, database *store.Store, issueKey, askID string, author model.Actor) string {
	t.Helper()
	authorJSON, err := json.Marshal(author)
	if err != nil {
		t.Fatalf("encode comment author: %v", err)
	}
	var id string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into comments (issue_key, author, body, ask_id) values ($1, $2, 'In the ask.', $3) returning id::text
	`, issueKey, authorJSON, askID).Scan(&id); err != nil {
		t.Fatalf("create a comment in ask %s: %v", askID, err)
	}
	return id
}

// worldPayloads are the payloads an event of eventType is written with on w: each names what of
// the fixture its type reads, and a type whose routes read one of several things gets one payload
// for each of them.
func worldPayloads(eventType string, w worldIssue) []namedPayload {
	inTheAsk := map[string]any{"id": w.askComment, "ask_id": w.ask}
	switch eventType {
	case "comment.created", "comment.edited", "comment.deleted":
		return []namedPayload{
			{"a reply in the thread", map[string]any{"id": w.reply, "reply_to": w.root}},
			{"a comment heading a thread on the notes", map[string]any{"id": w.head, "anchor": anchorOn(w.notes)}},
			{"a comment in the ask's thread", inTheAsk},
		}
	case "comment.resolved", "comment.reopened":
		return []namedPayload{
			{"the thread", map[string]any{"id": w.root}},
			{"the ask's thread", inTheAsk},
		}
	case "ask.opened":
		return []namedPayload{{"the ask", model.AskEventPayload{Ask: model.Ask{ID: w.ask, IssueKey: new(w.key)}}}}
	case "ask.edited", "ask.resolved":
		return []namedPayload{
			{"the ask", map[string]any{"id": w.ask}},
			{"the ask, quiet", map[string]any{"id": w.ask, "quiet": true}},
		}
	case "ask.answered":
		return []namedPayload{{"the ask and the parties its answer names", map[string]any{
			"id": w.ask, "named_targets": []any{"session:" + worldParty, "role:" + worldRole},
		}}}
	case "ask.handed_back":
		return []namedPayload{{"the ask", map[string]any{"id": w.ask}}}
	case "ask.follower_added", "ask.follower_removed":
		return []namedPayload{{"the ask and a session", map[string]any{"id": w.ask, "session_id": worldNamed}}}
	case "thread.follower_added", "thread.follower_removed":
		return []namedPayload{{"the thread and a session", map[string]any{"id": w.root, "session_id": worldNamed}}}
	case "subscription.removed":
		return []namedPayload{{"a session", map[string]any{"session_id": worldNamed}}}
	case "message.created", "message.answered", "message.edited", "message.deleted":
		return []namedPayload{{"a reply to the message", map[string]any{"in_reply_to": w.message}}}
	case "issue.claimed", "issue.released":
		return []namedPayload{{"the previous claim", map[string]any{
			"previous_claim": map[string]any{"actor": map[string]any{"kind": "session", "id": worldPrevious}},
		}}}
	case "artifact.human_edited":
		return []namedPayload{{"the notes", map[string]any{"artifact_id": w.notes}}}
	}
	return []namedPayload{{"no key a route reads", map[string]any{}}}
}

// worldActors are the four actors of the whole set: a person; an agent no arm names; the thread's
// writer, whom the arms that leave the actor out leave out; and the route's session, whom the
// route arm keeps.
var worldActors = []model.Actor{
	{Kind: "user", ID: "alice"},
	{Kind: "session", ID: "session-x"},
	{Kind: "session", ID: worldWriter},
	{Kind: "session", ID: worldRoute},
}

// recipientKey is an addressee of event_recipients: a session's id or a role's name, by its kind.
type recipientKey struct{ kind, addressee string }

func (k recipientKey) String() string { return k.kind + " " + k.addressee }

func sortedRecipients[V any](recipients map[recipientKey]V) []recipientKey {
	return slices.SortedFunc(maps.Keys(recipients), func(a, b recipientKey) int {
		return cmp.Or(cmp.Compare(a.kind, b.kind), cmp.Compare(a.addressee, b.addressee))
	})
}

// walkTheWholeSet appends every type by each of worldActors with each of its worldPayloads on both
// issues of the fixture world, reads the rows each write recorded, takes them and the marks away,
// and holds the rows, in place order, to what the lookup path then chooses for each event, in the
// order of its list.
func walkTheWholeSet(t *testing.T) {
	ctx := t.Context()
	database := storetest.Open(t)
	world := seedStaticWorld(t, database)
	broker := events.NewBroker()
	type written struct {
		event  model.Event
		walked string
	}
	var appended []written
	var ids []int64
	for _, w := range world {
		for _, eventType := range contracts.DispatchEventTypes {
			for _, variant := range worldPayloads(eventType, w) {
				for _, actor := range worldActors {
					walked := fmt.Sprintf("%s (%s) by %s %s on %s", eventType, variant.name, actor.Kind, actor.ID, w.key)
					event := appendWorldEvent(t, database, broker, walked, model.Event{IssueKey: new(w.key), Type: eventType, Actor: actor, Payload: variant.payload})
					appended = append(appended, written{event: event, walked: walked})
					ids = append(ids, event.ID)
				}
			}
		}
	}

	recorded := readRecipientRows(t, database, ids)
	forgetRecipients(t, database, ids)
	answers, err := SelectWriteDestinations(ctx, withHeldRoles(Deps{Store: database}), ids)
	if err != nil {
		t.Fatalf("the lookup path's answer for the whole set's events: %v", err)
	}
	answered := make(map[int64]model.WriteEventDestinations, len(answers))
	for _, answer := range answers {
		answered[answer.Event.ID] = answer
	}
	chosen := lookupPathDestinations(t, database, ids)

	reached := map[staticPair]bool{}
	for _, item := range appended {
		rows := map[recipientKey]string{}
		var inPlace []recipientKey
		for _, row := range recorded[item.event.ID] {
			rows[recipientKey{row.kind, row.addressee}] = row.reason
			inPlace = append(inPlace, recipientKey{row.kind, row.addressee})
		}
		named := map[recipientKey]bool{}
		for _, recipient := range answered[item.event.ID].Items {
			named[recipientKey{recipient.Kind, recipient.ID}] = true
		}
		for _, key := range sortedRecipients(rows) {
			if !named[key] {
				t.Errorf("%s: its write recorded the %s, which the lookup path does not name", item.walked, key)
			}
		}
		for _, key := range sortedRecipients(named) {
			if _, ok := rows[key]; !ok {
				t.Errorf("%s: the lookup path names the %s, which its write did not record", item.walked, key)
			}
		}
		var inList []recipientKey
		for _, dest := range chosen[item.event.ID] {
			kind, addressee, ok := staticAddressee(dest)
			if !ok {
				continue
			}
			key := recipientKey{kind, addressee}
			inList = append(inList, key)
			reason, ok := rows[key]
			if !ok {
				continue
			}
			if reason != dest.reason {
				t.Errorf("%s: its write recorded the %s for the reason %q, where the lookup path chose it by route %s for %q",
					item.walked, key, reason, dest.route, dest.reason)
			}
			reached[staticPair{dest.route, dest.reason, item.event.Type}] = true
		}
		if !slices.Equal(inPlace, inList) {
			t.Errorf("%s: its write recorded its rows in the place order %q, where the lookup path lists them %q", item.walked, inPlace, inList)
		}
	}
	listed := listedPairs()
	for _, pair := range sortedPairs(listed) {
		if !reached[pair] {
			t.Errorf("recipientstest.Rows lists %q, %s, and no event of the whole set has a row of it", listed[pair], pair)
		}
	}
}

// appendWorldEvent appends event through broker in a transaction of its own, as appendEvent does,
// and fails naming walked where the append fails.
func appendWorldEvent(t *testing.T, database *store.Store, broker *events.Broker, walked string, event model.Event) model.Event {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the append of %s: %v", walked, err)
	}
	defer tx.Rollback(context.Background())
	var appended model.Event
	if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
		return broker.QueueAppend(batch, event, func(written model.Event) { appended = written })
	}); err != nil {
		t.Fatalf("append %s: %v", walked, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit %s: %v", walked, err)
	}
	return appended
}

// lookupPathDestinations is what the lookup path chooses for each event of ids, keyed by its id:
// each event and its routing read as SelectWriteDestinations reads them (readLookupPathEvents), and
// its destinations selected over the lookups a batch reads for them all (loadLookups).
func lookupPathDestinations(t *testing.T, database *store.Store, ids []int64) map[int64][]destination {
	t.Helper()
	items := readLookupPathEvents(t, database, ids)
	want := newWanted()
	for _, item := range items {
		_, _ = selectEventDestinations(item, want)
	}
	found, err := loadLookups(t.Context(), database.Pool, want)
	if err != nil {
		t.Fatalf("read the lookups of %d events: %v", len(items), err)
	}
	chosen := make(map[int64][]destination, len(items))
	for _, item := range items {
		selected, err := selectEventDestinations(item, found)
		if err != nil {
			t.Errorf("select the destinations of %s event %d: %v", item.event.Type, item.event.ID, err)
		}
		chosen[item.event.ID] = selected.list
	}
	return chosen
}

// readLookupPathEvents reads each event of ids with its routing as SelectWriteDestinations reads
// it, and none of what a mark would add: each is a batchEvent with no mark, whose destinations the
// lookups choose.
func readLookupPathEvents(t *testing.T, database *store.Store, ids []int64) []*batchEvent {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select e.id, e.issue_key, e.artifact_id::text, e.project_key,
		       coalesce(e.project_key, i.project_key, ar.project_key, ''),
		       e.seq, e.type, e.actor, e.notify, e.created_at, e.payload,
		       coalesce(ar.slug, ''), coalesce(i.route, ai.route),
		       coalesce(case when i.claimed_by->>'kind' = 'session' then i.claimed_by->>'id' end, '')
		from events e
		left join issues i on i.key = e.issue_key
		left join artifacts ar on ar.id = e.artifact_id
		left join issues ai on ai.key = ar.issue_key
		where e.id = any($1::bigint[])
		order by e.id
	`, ids)
	if err != nil {
		t.Fatalf("read %d events: %v", len(ids), err)
	}
	defer rows.Close()
	var items []*batchEvent
	for rows.Next() {
		item := &batchEvent{delivered: map[string]struct{}{}}
		var actor, payload []byte
		if err := rows.Scan(&item.event.ID, &item.event.IssueKey, &item.event.ArtifactID, &item.event.ProjectKey,
			&item.event.Project, &item.event.Seq, &item.event.Type, &actor, &item.event.Notify,
			&item.event.CreatedAt, &payload, &item.slug, &item.routing.route, &item.routing.claimant); err != nil {
			t.Fatalf("read an event: %v", err)
		}
		if err := json.Unmarshal(actor, &item.event.Actor); err != nil {
			t.Fatalf("decode the actor of event %d: %v", item.event.ID, err)
		}
		if err := json.Unmarshal(payload, &item.event.Payload); err != nil {
			t.Fatalf("decode the payload of event %d: %v", item.event.ID, err)
		}
		if item.item, err = envelope(item.event, item.slug); err != nil {
			t.Fatalf("the envelope of event %d: %v", item.event.ID, err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read %d events: %v", len(ids), err)
	}
	if len(items) != len(ids) {
		t.Fatalf("read %d of %d events", len(items), len(ids))
	}
	return items
}

// walkACopyBehindAMentionIntent writes, as an older build writes them, a person's reply and an
// edit of it on I-1, each mentioning a session a static arm names, with the pending intent of that
// mention beside the event: the reply mentions the thread's writer, whom arm 4a names, and the
// edit the claimant, whom arm 2 names. Each session's copy is one addPostIntentCopy builds behind
// the intent, and it carries its arm, as every other session and role copy of the two events
// does. One batch, whose relay settles each intent failed, publishes both events, and records
// their rows as the lookup path chose them, none written at the commit.
func walkACopyBehindAMentionIntent(t *testing.T) {
	ctx := t.Context()
	database := storetest.Open(t)
	w := seedStaticWorld(t, database)[0]
	alice := model.Actor{Kind: "user", ID: "alice"}
	mentions := []struct {
		eventType, session, route, reason string
	}{
		{"comment.created", worldWriter, "4a", "author"},
		{"comment.edited", worldClaimant, "2", "claimant"},
	}
	ids := make([]int64, len(mentions))
	for index, mention := range mentions {
		event := insertUnmarkedEvent(t, database, model.Event{IssueKey: new(w.key), Type: mention.eventType, Actor: alice, Payload: map[string]any{
			"id": w.reply, "reply_to": w.root,
			"mentions": []any{map[string]any{"target": "session:" + mention.session, "delivery": "steer", "session_id": mention.session}},
		}})
		insertPendingMentionIntent(t, database, event, w.reply, mention.session)
		ids[index] = event.ID
	}

	chosen := lookupPathDestinations(t, database, ids)
	for index, mention := range mentions {
		copied := false
		for _, dest := range chosen[ids[index]] {
			kind, addressee, ok := staticAddressee(dest)
			if !ok {
				continue
			}
			if dest.route == "" || dest.reason == "" {
				t.Errorf("the %s reaches the %s %s by no arm (route %q, reason %q)", mention.eventType, kind, addressee, dest.route, dest.reason)
			}
			if kind != "session" || addressee != mention.session {
				continue
			}
			copied = true
			if dest.postIntentComment != w.reply {
				t.Errorf("the %s's copy for %s is no copy behind its mention intent: %+v", mention.eventType, mention.session, dest)
			}
			if dest.route != mention.route || dest.reason != mention.reason {
				t.Errorf("the %s's copy for %s carries route %q for %q, want route %s for %q",
					mention.eventType, mention.session, dest.route, dest.reason, mention.route, mention.reason)
			}
		}
		if !copied {
			t.Errorf("the %s has no copy for %s, whom it mentions: %+v", mention.eventType, mention.session, chosen[ids[index]])
		}
	}

	deps := withHeldRoles(Deps{Store: database, Publisher: &recordingPublisher{}, Broker: events.NewBroker(),
		Intents: func(ctx context.Context, intent model.DeliveryIntent, _ *model.SendTurn, _ model.Fence) (model.IntentOutcome, error) {
			if _, err := database.Pool.Exec(ctx, `update delivery_intents set state = $2, settled_at = now() where id = $1`,
				intent.ID, model.IntentFailed); err != nil {
				return model.IntentOutcome{}, err
			}
			return model.IntentOutcome{Settled: true, State: model.IntentFailed}, nil
		}})
	if _, err := scanBatch(ctx, deps, unfenced{}, holding(t, deps).instance); err != nil {
		t.Fatalf("scan batch: %v", err)
	}
	for index, mention := range mentions {
		if publishedAt(t, database, ids[index]) == nil {
			t.Fatalf("one batch did not publish the %s, event %d: %+v", mention.eventType, ids[index], readEventRow(t, database, ids[index]))
		}
	}
	recorded := readRecipientRows(t, database, ids)
	for index, mention := range mentions {
		want := map[recipientKey]string{}
		for _, dest := range chosen[ids[index]] {
			if kind, addressee, ok := staticAddressee(dest); ok {
				want[recipientKey{kind, addressee}] = dest.reason
			}
		}
		got := map[recipientKey]string{}
		for _, row := range recorded[ids[index]] {
			if row.atCommit {
				t.Errorf("the batch recorded the %s's row %+v as written at the commit, which its build did not write", mention.eventType, row)
			}
			got[recipientKey{row.kind, row.addressee}] = row.reason
		}
		if !maps.Equal(got, want) {
			t.Errorf("the batch recorded the %s's rows %v, want the recipients the lookups chose, %v", mention.eventType, got, want)
		}
	}
}

// insertPendingMentionIntent writes the pending first attempt of event's mention of sessionID in
// comment, as the comment's write commits it beside its event (delivery_intents).
func insertPendingMentionIntent(t *testing.T, database *store.Store, event model.Event, comment, sessionID string) {
	t.Helper()
	target := "session:" + sessionID
	if _, err := database.Pool.Exec(t.Context(), `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_id, event_owner, event_seq,
			addressee, reason, delivery, dedupe_id)
		values ('comment', $1, $2, 1, $3, 'issue:' || $4, $5, $6, 'mention', 'steer', $7)
	`, comment, target, event.ID, *event.IssueKey, event.Seq, sessionID,
		model.CommentMentionIdempotencyKey(comment, target, "steer")); err != nil {
		t.Fatalf("write the pending intent of event %d's mention of %s: %v", event.ID, sessionID, err)
	}
}

// insertUnmarkedEvent writes event as a build before the static recipients writes it: the event's
// row alone, at its issue's next seq, with no mark and no event_recipients row. Its notify is the
// broker's rule, and it answers the event with its id, seq and time.
func insertUnmarkedEvent(t *testing.T, database *store.Store, event model.Event) model.Event {
	t.Helper()
	event.Notify = events.NewBroker().Notify(event)
	actor, err := json.Marshal(event.Actor)
	if err != nil {
		t.Fatalf("encode the %s's actor: %v", event.Type, err)
	}
	payload, err := json.Marshal(event.Payload)
	if err != nil {
		t.Fatalf("encode the %s's payload: %v", event.Type, err)
	}
	if err := database.Pool.QueryRow(t.Context(), `
		with appended as (
			insert into events (issue_key, seq, type, actor, payload, notify)
			values ($1, (select last_seq + 1 from issues where key = $1), $2, $3, $4, $5)
			returning id, seq, created_at
		), owner as (
			update issues set last_seq = appended.seq from appended where issues.key = $1
		)
		select id, seq, created_at from appended
	`, *event.IssueKey, event.Type, actor, payload, event.Notify).Scan(&event.ID, &event.Seq, &event.CreatedAt); err != nil {
		t.Fatalf("insert the %s on %s: %v", event.Type, *event.IssueKey, err)
	}
	return event
}

// recipientRow is one event_recipients row, as a test reads and writes it.
type recipientRow struct {
	kind, addressee, reason string
	place                   int64
	personWords, atCommit   bool
}

// readRecipientRows reads the event_recipients rows of ids, each event's in place order.
func readRecipientRows(t *testing.T, database *store.Store, ids []int64) map[int64][]recipientRow {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select event_id, addressee_kind, addressee, reason, place, person_words, at_commit
		from event_recipients where event_id = any($1::bigint[])
		order by event_id, place
	`, ids)
	if err != nil {
		t.Fatalf("read the event_recipients rows of %d events: %v", len(ids), err)
	}
	defer rows.Close()
	recorded := map[int64][]recipientRow{}
	for rows.Next() {
		var eventID int64
		var row recipientRow
		if err := rows.Scan(&eventID, &row.kind, &row.addressee, &row.reason, &row.place, &row.personWords, &row.atCommit); err != nil {
			t.Fatalf("read an event_recipients row: %v", err)
		}
		recorded[eventID] = append(recorded[eventID], row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the event_recipients rows of %d events: %v", len(ids), err)
	}
	return recorded
}

// forgetRecipients deletes the marks and the rows of ids, which leaves each event as a build
// before the static recipients wrote it, whose recipients the lookups choose.
func forgetRecipients(t *testing.T, database *store.Store, ids []int64) {
	t.Helper()
	for _, statement := range []string{
		`delete from event_recipients_written where event_id = any($1::bigint[])`,
		`delete from event_recipients where event_id = any($1::bigint[])`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement, ids); err != nil {
			t.Fatalf("%s: %v", strings.TrimSpace(statement), err)
		}
	}
}

// markWithRows writes eventID's mark and rows as a write records them at its commit: each row
// written at the commit, with its event's time and whether its event is a person's words
// (model.PersonWordsEventTypesSQL).
func markWithRows(t *testing.T, database *store.Store, eventID int64, rows []recipientRow) {
	t.Helper()
	batch := &pgx.Batch{}
	batch.Queue(`insert into event_recipients_written (event_id) values ($1)`, eventID)
	for _, row := range rows {
		batch.Queue(`
			insert into event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at)
			select id, $2, $3, $4, $5, actor->>'kind' = 'user' and type in `+model.PersonWordsEventTypesSQL+`, true, created_at
			from events where id = $1
		`, eventID, row.kind, row.addressee, row.reason, row.place)
	}
	if err := database.Pool.SendBatch(t.Context(), batch).Close(); err != nil {
		t.Fatalf("write the mark and the rows of event %d: %v", eventID, err)
	}
}
