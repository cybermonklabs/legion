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
	"time"

	wireevents "github.com/sjawhar/envoy/dispatchwire/events"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/recipients"
	"github.com/sjawhar/envoy/internal/dispatch/recipients/recipientstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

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

type staticPair struct{ route, reason, eventType string }

func (p staticPair) String() string {
	return fmt.Sprintf("route %s (%s) for %s", p.route, p.reason, p.eventType)
}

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

func staticAddressee(dest destination) (kind, addressee string, ok bool) {
	switch {
	case dest.intent != nil:
		return "", "", false
	case dest.role != "":
		return model.RecipientKindRole, dest.role, true
	}
	session, ok := strings.CutPrefix(dest.subject, contracts.AgentTopicPrefix)
	return model.RecipientKindSession, session, ok
}

var labelArms = map[string][]string{
	"publish route":                            {"1"},
	"publish claimant route to":                {"2"},
	"publish primary document author route to": {"3"},
	"publish author route to":                  {"4a", "4b", "4c", "4d", "4e", "4f", "4g", "9"},
	"publish follower route to":                {"5"},
	"publish answer party route to":            {"6"},
	"publish claim change to":                  {"7"},
	"controller feed":                          {"8"},
	"publish unsubscribe request to":           {"9"},
	"publish check-in change to":               {"10"},
}

// armOf is the arm of the route table that chose dest: its label's arm, or, for the author label,
// the one author arm admitted admits for its event.
func armOf(dest destination, admitted map[string]bool) (string, bool) {
	arms := labelArms[dest.label]
	if len(arms) == 1 {
		return arms[0], true
	}
	var chosen []string
	for _, arm := range arms {
		if admitted[arm] {
			chosen = append(chosen, arm)
		}
	}
	if len(chosen) != 1 {
		return "", false
	}
	return chosen[0], true
}

// Distinct sessions keep earlier arms' deduplication from hiding a later arm.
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

func (probeLookup) mentionOutcomes(string) (mentionOutcomes, error) {
	return mentionOutcomes{}, nil
}

func (probeLookup) threadLeaves(string) ([]string, error) { return nil, nil }

func (probeLookup) intentsOfEvent(int64) []eventIntent { return nil }

func (probeLookup) withdrawnAnswer(int64) withdrawnAnswer {
	return withdrawnAnswer{
		reached: []eventRecipient{
			{Kind: model.RecipientKindSession, Addressee: "probe-answer-route", Reason: model.RecipientReasonRoute},
			{Kind: model.RecipientKindSession, Addressee: "probe-answer-claimant", Reason: model.RecipientReasonClaimant},
			{Kind: model.RecipientKindSession, Addressee: "probe-answer-follower", Reason: model.RecipientReasonFollower},
		},
		parties: []string{"session:probe-answer-party", "role:probe-answer-role"},
	}
}

type namedPayload struct {
	name    string
	payload any
}

func declaredPayload(t *testing.T, eventType string, payload any) (any, error) {
	t.Helper()
	members, ok := payload.(map[string]any)
	if !ok {
		return payload, nil
	}
	raw, err := json.Marshal(members)
	if err != nil {
		t.Fatalf("encode the members of a %s: %v", eventType, err)
	}
	stored, err := model.DecodeEventPayload(eventType, raw)
	if err != nil {
		return nil, fmt.Errorf("the members %s of a %s: %w", raw, eventType, err)
	}
	return model.DecodedEventPayload(model.Event{Type: eventType, Payload: stored}), nil
}

func pairPayloads(t *testing.T, eventType string) []namedPayload {
	t.Helper()
	const (
		id       = "00000000-0000-0000-0000-00000000e001"
		thread   = "00000000-0000-0000-0000-00000000e002"
		document = "00000000-0000-0000-0000-00000000e003"
		message  = "00000000-0000-0000-0000-00000000e004"
		ask      = "00000000-0000-0000-0000-00000000e005"
	)
	with := func(key string, value any) map[string]any { return map[string]any{"id": id, key: value} }
	var declared []namedPayload
	for _, variant := range []namedPayload{
		{"no key a route reads", map[string]any{"id": id}},
		{"ask_id", with("ask_id", ask)},
		{"reply_to", with("reply_to", thread)},
		{"anchor.artifact_id", with("anchor", map[string]any{"artifact_id": document})},
		{"in_reply_to", with("in_reply_to", message)},
		{"session_id", with("session_id", "probe-named-session")},
		{"check-in sessions", map[string]any{
			"check_in_id": id, "thread_id": thread, "session_id": "probe-current-session",
			"previous_session_id": "probe-previous-session", "state": "active", "change": "agent",
		}},
		{"named_targets", with("named_targets", []any{"session:probe-answer-party", "role:probe-role"})},
		{"previous_claim", with("previous_claim", map[string]any{"actor": map[string]any{"kind": "session", "id": "probe-previous-claimant"}})},
		{"artifact_id", with("artifact_id", document)},
		{"target", with("target", "session:probe-target")},
		{"quiet", with("quiet", true)},
		{"under", with("under", "dispatch://T-1")},
		{"under and asked_of", map[string]any{"id": id, "under": "dispatch://T-1", "asked_of": "bob"}},
		{"withdrawn_answer", with("withdrawn_answer", map[string]any{"user": "alice", "selected": []any{}, "text": nil, "at": "2027-01-02T03:04:05Z"})},
		{"nodes a person changed", map[string]any{
			"by_person": true,
			"nodes":     []any{map[string]any{"author": map[string]any{"kind": "session", "id": "probe-node-author"}}},
		}},
	} {
		if payload, err := declaredPayload(t, eventType, variant.payload); err == nil {
			declared = append(declared, namedPayload{variant.name, payload})
		}
	}
	return declared
}

var pairActors = []struct {
	name  string
	actor model.Actor
}{
	{"a person's", model.Actor{Kind: "user", ID: "alice"}},
	{"an agent's", model.Actor{Kind: "session", ID: "probe-actor"}},
}

var pairRoutings = []struct {
	name    string
	routing routing
}{
	{"routed to a session and claimed by another", routing{route: new("session:probe-route"), claimant: "probe-claimant"}},
	{"neither routed nor claimed", routing{}},
}

func walkThePairs(t *testing.T) {
	broker := events.NewBroker().RecordRecipients()
	taken := map[staticPair]string{}
	for _, eventType := range contracts.DispatchEventTypes {
		for _, actor := range pairActors {
			for _, variant := range pairPayloads(t, eventType) {
				for _, routed := range pairRoutings {
					event := model.Event{ID: 1, IssueKey: new("T-1"), Project: "TT", Type: eventType, Actor: actor.actor, Payload: variant.payload}
					event.Notify = broker.Notify(event)
					admitted := admittedArms(t, event)
					walked := fmt.Sprintf("%s %s with %s, %s", actor.name, eventType, variant.name, routed.name)
					item := &batchEvent{pendingEvent: pendingEvent{routing: routed.routing}, delivered: map[string]struct{}{}}
					item.event, item.asksUnfollow = asPublished(event)
					selected, err := eventDestinations(item, probeLookup{})
					if err != nil {
						t.Fatalf("%s: select its destinations: %v", walked, err)
					}
					for _, dest := range selected.list {
						kind, addressee, ok := staticAddressee(dest)
						if !ok {
							continue
						}
						arm, ok := armOf(dest, admitted)
						if !ok || dest.reason == "" {
							t.Errorf("%s reaches the %s %s by no arm (label %q, reason %q)", walked, kind, addressee, dest.label, dest.reason)
							continue
						}
						pair := staticPair{arm, dest.reason, eventType}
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

func admittedArms(t *testing.T, event model.Event) map[string]bool {
	t.Helper()
	bound := 0
	bind := func(any) string {
		bound++
		return "$" + strconv.Itoa(bound)
	}
	arms, err := recipients.Arms(writtenEvent(t, event), events.StaticRecipientsRules, bind)
	if err != nil {
		t.Fatalf("the arms of the %s: %v", event.Type, err)
	}
	routes := map[string]bool{}
	for _, arm := range arms {
		routes[arm.Route] = true
	}
	return routes
}

func walkTheArms(t *testing.T) {
	broker := events.NewBroker().RecordRecipients()
	for _, eventType := range contracts.DispatchEventTypes {
		for _, actor := range pairActors {
			for _, variant := range pairPayloads(t, eventType) {
				event := model.Event{ID: 1, IssueKey: new("T-1"), Project: "TT", Type: eventType, Actor: actor.actor, Payload: variant.payload}
				event.Notify = broker.Notify(event)
				walked := fmt.Sprintf("%s %s with %s", actor.name, eventType, variant.name)
				admitted := admittedArms(t, event)
				taken := map[string]bool{}
				for _, routed := range pairRoutings {
					item := &batchEvent{pendingEvent: pendingEvent{routing: routed.routing}, delivered: map[string]struct{}{}}
					item.event, item.asksUnfollow = asPublished(event)
					selected, err := eventDestinations(item, probeLookup{})
					if err != nil {
						t.Fatalf("%s, %s: select its destinations: %v", walked, routed.name, err)
					}
					for _, dest := range selected.list {
						if _, _, ok := staticAddressee(dest); !ok {
							continue
						}
						arm, ok := armOf(dest, admitted)
						if !ok {
							t.Errorf("%s, %s: the lookup path takes the label %q, which names no arm recipients.Arms admits", walked, routed.name, dest.label)
							continue
						}
						taken[arm] = true
					}
				}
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
				message, _ := messageOf(event)
				targeted := (eventType == "message.created" || eventType == "message.answered") && textOf(message.Target) != ""
				if want := event.Notify && !targeted && eventType != model.ControllerFeedEventType; admitted["1"] != want {
					t.Errorf("%s (notifies: %t, targeted: %t): recipients.Arms admits the route arm: %t, want %t",
						walked, event.Notify, targeted, admitted["1"], want)
				}
			}
		}
	}
	for _, eventType := range []string{"comment.created", "comment.edited", "comment.deleted"} {
		event := model.Event{ID: 1, IssueKey: new("T-1"), Project: "TT", Type: eventType, Actor: pairActors[0].actor,
			Payload: model.CommentEventPayload{Comment: model.Comment{ID: "00000000-0000-0000-0000-00000000e001", ReplyTo: new("not-a-uuid")}}}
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
	worldProposer    = "session-o"
	worldActing      = "session-i"
	worldPoster      = "session-q"
	worldRole        = "r"
)

// worldAnsweredAt is when a person answered each world issue's ask (answerWorldAsks), the time by
// which the ask's take-back in the walk names that answer.
var worldAnsweredAt = time.Date(2027, time.January, 2, 3, 4, 5, 0, time.UTC)

// answerWorldAsks writes a person's answer of each world issue's ask, naming worldParty and
// worldRole, with recipients recorded at its commit, so that the walk's take-back of it has whom
// the answer reached to go to.
func answerWorldAsks(t *testing.T, database *store.Store, broker *events.Broker, world []worldIssue) {
	t.Helper()
	for _, w := range world {
		answer := model.AskAnswer{User: "alice", Selected: []string{}, At: worldAnsweredAt}
		appendWorldEvent(t, database, broker, "the answer of the ask on "+w.key, model.Event{
			IssueKey: new(w.key), Type: "ask.answered", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: answeredPayload(model.Ask{ID: w.ask, IssueKey: new(w.key), State: "answered", Answer: &answer},
				"session:"+worldParty, "role:"+worldRole),
		})
	}
}

// Separate spec and notes credits keep the primary-spec arm from masking
// the thread's document-credit arm.
type worldIssue struct {
	key, spec, notes, root, reply, head, ask, askComment, message string
}

// Tests that deliver worldRole must use withHeldRoles.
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

var declaredPayloads = map[string]any{
	"access_group.changed":                      model.AccessGroupEventPayload{},
	"architecture.sync_failed":                  model.ArchitectureSyncFailedEventPayload{},
	"architecture.synced":                       model.ArchitectureSyncedEventPayload{},
	"deploy.recorded":                           model.DeployRecordedEventPayload{},
	"deploy.written":                            model.DeployWrittenEventPayload{},
	"github_repository.invalidated":             wireevents.GitHubRepositoryInvalidatedEventPayload{},
	"merge_bot.group_recorded":                  model.GroupRecordedPayload{},
	"merge_window.stack_lending_changed":        model.StackLendingChangedPayload{},
	"priority.updated":                          model.PriorityEventPayload{},
	"project.access_changed":                    model.ProjectAccessEventPayload{},
	"project.controller_changed":                model.ProjectControllerEventPayload{},
	"project.created":                           model.ProjectCreatedPayload{},
	"project.updated":                           model.ProjectUpdatedEventPayload{},
	"settings.architecture_source.updated":      model.ArchitectureSourceEventPayload{},
	"settings.project_default_assignee.updated": model.ProjectDefaultAssigneeEventPayload{},
	"settings.repo_project.updated":             model.RepoProjectEventPayload{},
	"settings.spec_source.updated":              model.SpecSourceEventPayload{},
	"user_agent_state.updated":                  model.UserAgentStateEventPayload{},
	"user_state.updated":                        model.UserStateEventPayload{},
	"user_thread_state.updated":                 model.UserThreadStateEventPayload{},
}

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
		opened := model.NewAskOpenedEventPayload(model.Ask{ID: w.ask, IssueKey: new(w.key)}, model.ReferenceChanges{}, "")
		underIssue := opened
		underIssue.Under = "dispatch://" + w.key
		askedOfPerson := underIssue
		askedOfPerson.AskedOf = new("bob")
		takenBack := opened
		takenBack.WithdrawnAnswer = &model.AskAnswer{User: "alice", Selected: []string{}, At: worldAnsweredAt}
		return []namedPayload{
			{"the ask", opened},
			{"the ask under the issue", underIssue},
			{"the ask of a person under the issue", askedOfPerson},
			{"the ask, its answer taken back", takenBack},
		}
	case model.NodeChangedEventType:
		var nodes []model.ChangedNode
		for _, author := range []model.Actor{
			{Kind: "session", ID: worldProposer},
			{Kind: "user", ID: "alice"},
			{Kind: "user", ID: "alice", Act: &model.ActorAct{Session: worldActing}},
			{Kind: "session", ID: worldProposer},
			{Kind: "session", ID: worldWriter},
		} {
			nodes = append(nodes, model.ChangedNode{Kind: "requirement", Text: "Writes keep their order.", Act: model.NodeActEdited, Author: author})
		}
		for _, moved := range []string{"ask", "comment"} {
			nodes = append(nodes, model.ChangedNode{Kind: moved, Text: "Which order do writes keep?", Act: model.NodeActMoved, Author: model.Actor{Kind: "session", ID: worldPoster}})
		}
		return []namedPayload{
			{"nodes a person changed", model.NodeChangedEventPayload{Nodes: nodes, ByPerson: true}},
			{"nodes no person changed", model.NodeChangedEventPayload{Nodes: nodes}},
		}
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
	case "subscription.removed", "subscription.remove_requested":
		return []namedPayload{{"a session", map[string]any{"session_id": worldNamed}}}
	case "message.created", "message.answered", "message.edited", "message.deleted":
		return []namedPayload{{"a reply to the message", map[string]any{"in_reply_to": w.message}}}
	case "issue.claimed", "issue.released":
		return []namedPayload{{"the previous claim", map[string]any{
			"previous_claim": map[string]any{"actor": map[string]any{"kind": "session", "id": worldPrevious}},
		}}}
	case model.CheckInChanged:
		return []namedPayload{{"a reassigned check-in", model.CheckInChangedPayload{
			CheckInID: w.notes, ThreadID: w.root, SessionID: worldNamed,
			PreviousSessionID: worldPrevious, State: "active", Change: model.CheckInChangeAgent,
		}}}
	case "artifact.human_edited":
		return []namedPayload{{"the notes", map[string]any{"artifact_id": w.notes}}}
	}
	payload, declared := declaredPayloads[eventType]
	if !declared {
		payload = map[string]any{}
	}
	return []namedPayload{{"no key a route reads", payload}}
}

var worldActors = []model.Actor{
	{Kind: "user", ID: "alice"},
	{Kind: "session", ID: "session-x"},
	{Kind: "session", ID: worldWriter},
	{Kind: "session", ID: worldRoute},
}

type recipientKey struct{ kind, addressee string }

func (k recipientKey) String() string { return k.kind + " " + k.addressee }

func sortedRecipients[V any](recipients map[recipientKey]V) []recipientKey {
	return slices.SortedFunc(maps.Keys(recipients), func(a, b recipientKey) int {
		return cmp.Or(cmp.Compare(a.kind, b.kind), cmp.Compare(a.addressee, b.addressee))
	})
}

func walkTheWholeSet(t *testing.T) {
	ctx := t.Context()
	database := storetest.Open(t)
	world := seedStaticWorld(t, database)
	broker := events.NewBroker().RecordRecipients()
	answerWorldAsks(t, database, broker, world)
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

	recorded := storetest.ReadRecipientRows(t, database, ids)
	storetest.ForgetRecipients(t, database, ids...)
	answers, err := SelectWriteDestinations(ctx, t.Context, withHeldRoles(Deps{Store: database}), ids)
	if err != nil {
		t.Fatalf("the lookup path's answer for the whole set's events: %v", err)
	}
	answered := make(map[int64]model.WriteEventDestinations, len(answers))
	for _, answer := range answers {
		answered[answer.Event.ID] = answer
	}
	chosen := lookupPathDestinations(t, database, ids)

	reached, said := map[staticPair]bool{}, map[bool]bool{}
	for _, item := range appended {
		rows, follows := map[recipientKey]string{}, map[recipientKey]bool{}
		var inPlace []recipientKey
		for _, row := range recorded[item.event.ID] {
			rows[recipientKey{row.Kind, row.Addressee}] = row.Reason
			follows[recipientKey{row.Kind, row.Addressee}] = row.FollowsThread
			inPlace = append(inPlace, recipientKey{row.Kind, row.Addressee})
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
		admitted := admittedArms(t, item.event)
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
			arm, ok := armOf(dest, admitted)
			if !ok {
				t.Errorf("%s: the lookup path chose the %s by the label %q, which names no arm recipients.Arms admits", item.walked, key, dest.label)
				continue
			}
			if reason != dest.reason {
				t.Errorf("%s: its write recorded the %s for the reason %q, where the lookup path chose it by route %s for %q",
					item.walked, key, reason, arm, dest.reason)
			}
			if follows[key] != dest.followsThread {
				t.Errorf("%s: its write recorded that the %s follows the thread: %t, where the lookup path says %t",
					item.walked, key, follows[key], dest.followsThread)
			}
			said[dest.followsThread] = true
			reached[staticPair{arm, dest.reason, item.event.Type}] = true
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
	if !said[true] || !said[false] {
		t.Errorf("the whole set's rows say of follows_thread only %v, want rows that say each", said)
	}
}

func appendWorldEvent(t *testing.T, database *store.Store, broker *events.Broker, walked string, event model.Event) model.Event {
	t.Helper()
	ctx := t.Context()
	payload, err := declaredPayload(t, event.Type, event.Payload)
	if err != nil {
		t.Fatalf("%s: %v", walked, err)
	}
	event.Payload = payload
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

func lookupPathDestinations(t *testing.T, database *store.Store, ids []int64) map[int64][]destination {
	t.Helper()
	items := readLookupPathEvents(t, database, ids)
	want := newWanted()
	for _, item := range items {
		_, _ = eventDestinations(item, want)
	}
	found, err := loadLookups(t.Context(), database.Pool, nil, want)
	if err != nil {
		t.Fatalf("read the lookups of %d events: %v", len(items), err)
	}
	chosen := make(map[int64][]destination, len(items))
	for _, item := range items {
		selected, err := eventDestinations(item, found)
		if err != nil {
			t.Errorf("select the destinations of %s event %d: %v", item.event.Type, item.event.ID, err)
		}
		chosen[item.event.ID] = selected.list
	}
	return chosen
}

func requireRecordedAsLookedUp(t *testing.T, database *store.Store, event model.Event, want []string) {
	t.Helper()
	event = appendWorldEvent(t, database, events.NewBroker().RecordRecipients(), "the case's "+event.Type, event)
	ids := []int64{event.ID}
	type choice struct {
		recipient recipientKey
		reason    string
	}
	var recorded, chosen []choice
	for _, row := range storetest.ReadRecipientRows(t, database, ids)[event.ID] {
		recorded = append(recorded, choice{recipientKey{row.Kind, row.Addressee}, row.Reason})
	}
	storetest.ForgetRecipients(t, database, ids...)
	for _, dest := range lookupPathDestinations(t, database, ids)[event.ID] {
		if kind, addressee, ok := staticAddressee(dest); ok {
			chosen = append(chosen, choice{recipientKey{kind, addressee}, dest.reason})
		}
	}
	if !slices.Equal(recorded, chosen) {
		t.Errorf("the write of the %s recorded %v, where the lookup path chooses %v", event.Type, recorded, chosen)
	}
	for _, topic := range want {
		session, ok := strings.CutPrefix(topic, contracts.AgentTopicPrefix)
		if ok && !slices.ContainsFunc(recorded, func(c choice) bool { return c.recipient == recipientKey{model.RecipientKindSession, session} }) {
			t.Errorf("the write of the %s recorded %v, without the session %s", event.Type, recorded, session)
		}
	}
}

// Ignore stored recipient marks so the comparison exercises lookup selection.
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
		if item.event.Payload, err = model.DecodeEventPayload(item.event.Type, payload); err != nil {
			t.Fatalf("decode the payload of event %d: %v", item.event.ID, err)
		}
		item.event, item.asksUnfollow = asPublished(item.event)
		if item.item, err = envelope(item.event, item.slug, nil); err != nil {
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
	appended := make([]model.Event, len(mentions))
	ids := make([]int64, len(mentions))
	for index, mention := range mentions {
		appended[index] = insertUnmarkedEvent(t, database, model.Event{IssueKey: new(w.key), Type: mention.eventType, Actor: alice, Payload: map[string]any{
			"id": w.reply, "reply_to": w.root,
			"mentions": []any{map[string]any{"target": "session:" + mention.session, "delivery": "steer", "session_id": mention.session}},
		}})
		insertPendingMentionIntent(t, database, appended[index], w.reply, mention.session)
		ids[index] = appended[index].ID
	}

	chosen := lookupPathDestinations(t, database, ids)
	for index, mention := range mentions {
		admitted := admittedArms(t, appended[index])
		copied := false
		for _, dest := range chosen[ids[index]] {
			kind, addressee, ok := staticAddressee(dest)
			if !ok {
				continue
			}
			arm, ok := armOf(dest, admitted)
			if !ok || dest.reason == "" {
				t.Errorf("the %s reaches the %s %s by no arm (label %q, reason %q)", mention.eventType, kind, addressee, dest.label, dest.reason)
			}
			if kind != "session" || addressee != mention.session {
				continue
			}
			copied = true
			if dest.postIntentComment != w.reply {
				t.Errorf("the %s's copy for %s is no copy behind its mention intent: %+v", mention.eventType, mention.session, dest)
			}
			if arm != mention.route || dest.reason != mention.reason {
				t.Errorf("the %s's copy for %s carries route %q for %q, want route %s for %q",
					mention.eventType, mention.session, arm, dest.reason, mention.route, mention.reason)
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
	recorded := storetest.ReadRecipientRows(t, database, ids)
	for index, mention := range mentions {
		type choice struct {
			reason  string
			follows bool
		}
		want := map[recipientKey]choice{}
		for _, dest := range chosen[ids[index]] {
			if kind, addressee, ok := staticAddressee(dest); ok {
				want[recipientKey{kind, addressee}] = choice{dest.reason, dest.followsThread}
			}
		}
		got := map[recipientKey]choice{}
		for _, row := range recorded[ids[index]] {
			if row.AtCommit {
				t.Errorf("the batch recorded the %s's row %+v as written at the commit, which its build did not write", mention.eventType, row)
			}
			got[recipientKey{row.Kind, row.Addressee}] = choice{row.Reason, row.FollowsThread}
		}
		if !maps.Equal(got, want) {
			t.Errorf("the batch recorded the %s's rows %v, want the recipients the lookups chose, %v", mention.eventType, got, want)
		}
	}
}

func insertPendingMentionIntent(t *testing.T, database *store.Store, event model.Event, comment, sessionID string) {
	t.Helper()
	target := "session:" + sessionID
	if _, err := database.Pool.Exec(t.Context(), `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_id, event_owner, event_seq,
			addressee, reason, delivery, dedupe_id)
		values ('comment', $1, $2, 1, $3, 'issue:' || $4, $5, $6, 'mention', 'steer', $7)
	`, comment, target, event.ID, *event.IssueKey, event.Seq, sessionID,
		model.CommentMentionIdempotencyKey(comment, target, "steer", 1)); err != nil {
		t.Fatalf("write the pending intent of event %d's mention of %s: %v", event.ID, sessionID, err)
	}
}

// Bypass the broker so recipient selection happens at publish, not commit.
func insertUnmarkedEvent(t *testing.T, database *store.Store, event model.Event) model.Event {
	t.Helper()
	declared, err := declaredPayload(t, event.Type, event.Payload)
	if err != nil {
		t.Fatal(err)
	}
	event.Payload = declared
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
