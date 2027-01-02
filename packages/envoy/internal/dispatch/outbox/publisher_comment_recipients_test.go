package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func seedThreadComment(t *testing.T, database *store.Store, issueKey, anchoredOn string, author model.Actor, replyTo *string) string {
	t.Helper()
	authorJSON, err := json.Marshal(author)
	if err != nil {
		t.Fatalf("encode comment author: %v", err)
	}
	var anchor []byte
	if anchoredOn != "" {
		if anchor, err = json.Marshal(anchorOn(anchoredOn)); err != nil {
			t.Fatalf("encode comment anchor: %v", err)
		}
	}
	var id string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into comments (issue_key, author, body, anchor, reply_to) values ($1, $2, 'In the thread.', $3, $4)
		returning id::text
	`, issueKey, authorJSON, anchor, replyTo).Scan(&id); err != nil {
		t.Fatalf("create thread comment: %v", err)
	}
	return id
}

func appendCommentEvent(t *testing.T, database *store.Store, broker *events.Broker, eventType string, actor model.Actor, comment model.Comment, mentioned ...string) model.Event {
	t.Helper()
	return appendIssueCommentEvent(t, database, broker, "T-1", eventType, actor, comment, mentioned...)
}

func appendIssueCommentEvent(t *testing.T, database *store.Store, broker *events.Broker, issueKey, eventType string, actor model.Actor, comment model.Comment, mentioned ...string) model.Event {
	t.Helper()
	comment.IssueKey = new(issueKey)
	comment.Author = actor
	for _, sessionID := range mentioned {
		comment.Mentions = append(comment.Mentions, mentionOf(sessionID)...)
	}
	return appendEvent(t, database, broker, model.Event{
		IssueKey: new(issueKey),
		Type:     eventType,
		Actor:    actor,
		Payload:  model.CommentEventPayload{Comment: comment},
	})
}

func makePrimary(t *testing.T, database *store.Store, artifactID string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `update artifacts set is_primary = true where id = $1`, artifactID); err != nil {
		t.Fatalf("make document %s primary: %v", artifactID, err)
	}
}

func seedSecondIssue(t *testing.T, database *store.Store, key string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, 'TT', 2, 'Second issue', '{"kind":"user","id":"alice"}', 'V')
	`, key); err != nil {
		t.Fatalf("create issue %s: %v", key, err)
	}
}

type recipientCheck struct {
	event model.Event
	want  []string
}

func TestAPersonsCommentReachesTheClaimantAndTheThreadsSessions(t *testing.T) {
	t.Parallel()
	sami := model.Actor{Kind: "user", ID: "sami"}
	alice := model.Actor{Kind: "user", ID: "alice"}
	claimant := model.Actor{Kind: "session", ID: "session-claimant"}
	writer := model.Actor{Kind: "session", ID: "session-writer"}
	rooter := model.Actor{Kind: "session", ID: "session-rooter"}
	replier := model.Actor{Kind: "session", ID: "session-replier"}
	for _, tc := range []struct {
		name    string
		route   *string
		arrange func(t *testing.T, database *store.Store, broker *events.Broker) []recipientCheck
	}{
		{
			name: "a person's reply on a claimed unrouted issue reaches the claimant alone, not the document's writer",
			arrange: func(t *testing.T, database *store.Store, broker *events.Broker) []recipientCheck {
				claimIssue(t, database, "T-1", claimant)
				spec := seedDocument(t, database, new("T-1"), "spec", writer, []model.Actor{writer}, []model.Actor{claimant})
				root := seedThreadComment(t, database, "T-1", spec, sami, nil)
				seedThreadComment(t, database, "T-1", "", claimant, &root)
				reply := seedThreadComment(t, database, "T-1", "", sami, &root)
				reopened := appendCommentEvent(t, database, broker, "comment.reopened", sami, model.Comment{ID: root, Anchor: &model.Anchor{ArtifactID: spec}})
				created := appendCommentEvent(t, database, broker, "comment.created", sami, model.Comment{ID: reply, ReplyTo: &root})
				return []recipientCheck{
					{event: reopened, want: []string{claimant.ID}},
					{event: created, want: []string{claimant.ID}},
				}
			},
		},
		{
			name: "a claimant who also wrote in the thread gets one copy of a person's reply",
			arrange: func(t *testing.T, database *store.Store, broker *events.Broker) []recipientCheck {
				claimIssue(t, database, "T-1", claimant)
				root := seedThreadComment(t, database, "T-1", "", claimant, nil)
				seedThreadComment(t, database, "T-1", "", replier, &root)
				seedThreadComment(t, database, "T-1", "", claimant, &root)
				reply := seedThreadComment(t, database, "T-1", "", sami, &root)
				created := appendCommentEvent(t, database, broker, "comment.created", sami, model.Comment{ID: reply, ReplyTo: &root})
				return []recipientCheck{{event: created, want: []string{claimant.ID, replier.ID}}}
			},
		},
		{
			name: "a reply reaches the session that started the thread once and every session that replied",
			arrange: func(t *testing.T, database *store.Store, broker *events.Broker) []recipientCheck {
				root := seedThreadComment(t, database, "T-1", "", rooter, nil)
				seedThreadComment(t, database, "T-1", "", replier, &root)
				seedThreadComment(t, database, "T-1", "", rooter, &root)
				reply := seedThreadComment(t, database, "T-1", "", alice, &root)
				created := appendCommentEvent(t, database, broker, "comment.created", alice, model.Comment{ID: reply, ReplyTo: &root})
				return []recipientCheck{{event: created, want: []string{rooter.ID, replier.ID}}}
			},
		},
		{
			name:  "a reply on a routed claimed issue reaches the route's holder, the claimant and the thread's sessions",
			route: new("session:session-holder"),
			arrange: func(t *testing.T, database *store.Store, broker *events.Broker) []recipientCheck {
				claimIssue(t, database, "T-1", claimant)
				root := seedThreadComment(t, database, "T-1", "", alice, nil)
				seedThreadComment(t, database, "T-1", "", replier, &root)
				reply := seedThreadComment(t, database, "T-1", "", alice, &root)
				created := appendCommentEvent(t, database, broker, "comment.created", alice, model.Comment{ID: reply, ReplyTo: &root})
				return []recipientCheck{{event: created, want: []string{"session-holder", claimant.ID, replier.ID}}}
			},
		},
		{
			name:  "a reply on a routed unclaimed issue reaches the route's holder, the thread's sessions and the document's writer",
			route: new("session:session-holder"),
			arrange: func(t *testing.T, database *store.Store, broker *events.Broker) []recipientCheck {
				spec := seedDocument(t, database, new("T-1"), "spec", writer, []model.Actor{writer})
				root := seedThreadComment(t, database, "T-1", spec, rooter, nil)
				reply := seedThreadComment(t, database, "T-1", "", alice, &root)
				created := appendCommentEvent(t, database, broker, "comment.created", alice, model.Comment{ID: reply, ReplyTo: &root})
				return []recipientCheck{{event: created, want: []string{"session-holder", rooter.ID, writer.ID}}}
			},
		},
		{
			name: "a thread session the reply mentions is left to the mention once it delivered, and published to when it failed",
			arrange: func(t *testing.T, database *store.Store, broker *events.Broker) []recipientCheck {
				claimIssue(t, database, "T-1", claimant)
				root := seedThreadComment(t, database, "T-1", "", alice, nil)
				seedThreadComment(t, database, "T-1", "", claimant, &root)
				seedThreadComment(t, database, "T-1", "", replier, &root)
				seedThreadComment(t, database, "T-1", "", rooter, &root)
				reply := seedThreadComment(t, database, "T-1", "", alice, &root)
				seedMentionDelivery(t, database, reply, claimant.ID, "sent")
				seedMentionDelivery(t, database, reply, replier.ID, "sent")
				seedMentionDelivery(t, database, reply, rooter.ID, "failed")
				created := appendCommentEvent(t, database, broker, "comment.created", alice, model.Comment{ID: reply, ReplyTo: &root},
					claimant.ID, replier.ID, rooter.ID)
				seedIntents(t, database, created, reply)
				return []recipientCheck{{event: created, want: []string{rooter.ID}}}
			},
		},
		{
			name: "a person's claim adds no recipient",
			arrange: func(t *testing.T, database *store.Store, broker *events.Broker) []recipientCheck {
				claimIssue(t, database, "T-1", model.Actor{Kind: "user", ID: "bob"})
				root := seedThreadComment(t, database, "T-1", "", alice, nil)
				seedThreadComment(t, database, "T-1", "", replier, &root)
				reply := seedThreadComment(t, database, "T-1", "", alice, &root)
				created := appendCommentEvent(t, database, broker, "comment.created", alice, model.Comment{ID: reply, ReplyTo: &root})
				return []recipientCheck{{event: created, want: []string{replier.ID}}}
			},
		},
		{
			name: "a person's claim leaves the credits of the thread's document in",
			arrange: func(t *testing.T, database *store.Store, broker *events.Broker) []recipientCheck {
				claimIssue(t, database, "T-1", model.Actor{Kind: "user", ID: "bob"})
				spec := seedDocument(t, database, new("T-1"), "spec", writer, []model.Actor{writer})
				root := seedThreadComment(t, database, "T-1", spec, alice, nil)
				reply := seedThreadComment(t, database, "T-1", "", alice, &root)
				created := appendCommentEvent(t, database, broker, "comment.created", alice, model.Comment{ID: reply, ReplyTo: &root})
				return []recipientCheck{{event: created, want: []string{writer.ID}}}
			},
		},
		{
			name: "the reopening a reply makes reaches the claimant and the thread's root author, and the reply the thread's sessions",
			arrange: func(t *testing.T, database *store.Store, broker *events.Broker) []recipientCheck {
				claimIssue(t, database, "T-1", claimant)
				spec := seedDocument(t, database, new("T-1"), "spec", writer, []model.Actor{writer})
				root := seedThreadComment(t, database, "T-1", spec, rooter, nil)
				seedThreadComment(t, database, "T-1", "", replier, &root)
				reply := seedThreadComment(t, database, "T-1", "", alice, &root)
				reopened := appendCommentEvent(t, database, broker, "comment.reopened", alice, model.Comment{ID: root, Anchor: &model.Anchor{ArtifactID: spec}})
				created := appendCommentEvent(t, database, broker, "comment.created", alice, model.Comment{ID: reply, ReplyTo: &root})
				return []recipientCheck{
					{event: reopened, want: []string{claimant.ID, rooter.ID}},
					{event: created, want: []string{claimant.ID, rooter.ID, replier.ID}},
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			broker := events.NewBroker()
			seedIssue(t, database, "T-1", tc.route)
			checkSessionRecipients(t, database, tc.arrange(t, database, broker))
		})
	}
}

func checkSessionRecipients(t *testing.T, database *store.Store, checks []recipientCheck) {
	t.Helper()
	publisher := &recordingPublisher{}
	deps := Deps{Store: database, Publisher: publisher, Broker: events.NewBroker()}
	if _, err := scanBatch(context.Background(), deps, unfenced{}, holding(t, deps).instance); err != nil {
		t.Fatalf("scan batch: %v", err)
	}
	byEvent := map[string][]string{}
	for _, item := range publisher.all() {
		byEvent[item.SourceEventID] = append(byEvent[item.SourceEventID], item.Topic)
	}
	for _, check := range checks {
		row := readEventRow(t, database, check.event.ID)
		if row.publishedAt == nil {
			t.Fatalf("%s event %d was not published", check.event.Type, check.event.ID)
		}
		if sent := byEvent[fmt.Sprint(check.event.ID)]; !slices.Equal(slices.Sorted(slices.Values(sent)), slices.Sorted(slices.Values(row.destinations))) {
			t.Fatalf("%s event %d was sent to %v and recorded %v", check.event.Type, check.event.ID, sent, row.destinations)
		}
		want := make([]string, 0, len(check.want))
		for _, sessionID := range check.want {
			want = append(want, contracts.LegacyAgentSubject(sessionID))
		}
		topics := row.destinations
		if got := agentTopics(topics); !slices.Equal(got, want) {
			t.Fatalf("%s event %d reached sessions %v, want %v (every topic: %v)", check.event.Type, check.event.ID, got, want, topics)
		}
	}
}

func seedSpec(t *testing.T, database *store.Store, issueKey string, creator model.Actor, versions ...[]model.Actor) string {
	t.Helper()
	spec := seedDocument(t, database, new(issueKey), "spec", creator, versions...)
	makePrimary(t, database, spec)
	return spec
}

func TestAPersonsCommentOnAnIssueNobodyRoutesOrClaimsReachesItsSpecsSessions(t *testing.T) {
	t.Parallel()
	sami := model.Actor{Kind: "user", ID: "sami"}
	alice := model.Actor{Kind: "user", ID: "alice"}
	specWriter := model.Actor{Kind: "session", ID: "session-spec"}
	editor := model.Actor{Kind: "session", ID: "session-editor"}
	claimant := model.Actor{Kind: "session", ID: "session-claimant"}
	replier := model.Actor{Kind: "session", ID: "session-replier"}
	specSessions := []string{specWriter.ID, editor.ID}
	for _, tc := range []struct {
		name    string
		route   *string
		arrange func(t *testing.T, database *store.Store, broker *events.Broker, spec string) []recipientCheck
	}{
		{
			name: "a person's conversation comment, its edit and its delete reach the spec's sessions, and a reopening does not",
			arrange: func(t *testing.T, database *store.Store, broker *events.Broker, spec string) []recipientCheck {
				root := seedThreadComment(t, database, "T-1", "", alice, nil)
				comment := seedThreadComment(t, database, "T-1", "", sami, nil)
				created := appendCommentEvent(t, database, broker, "comment.created", sami, model.Comment{ID: comment})
				edited := appendCommentEvent(t, database, broker, "comment.edited", sami, model.Comment{ID: comment})
				deleted := appendCommentEvent(t, database, broker, "comment.deleted", sami, model.Comment{ID: comment})
				reopened := appendCommentEvent(t, database, broker, "comment.reopened", sami, model.Comment{ID: root})
				return []recipientCheck{
					{event: created, want: specSessions},
					{event: edited, want: specSessions},
					{event: deleted, want: specSessions},
					{event: reopened, want: []string{}},
				}
			},
		},
		{
			name: "a person's reply in a conversation thread with no session reaches the spec's sessions",
			arrange: func(t *testing.T, database *store.Store, broker *events.Broker, spec string) []recipientCheck {
				root := seedThreadComment(t, database, "T-1", "", alice, nil)
				reply := seedThreadComment(t, database, "T-1", "", sami, &root)
				created := appendCommentEvent(t, database, broker, "comment.created", sami, model.Comment{ID: reply, ReplyTo: &root})
				return []recipientCheck{{event: created, want: specSessions}}
			},
		},
		{
			name: "a person's reply reaches the spec's sessions, then the thread's",
			arrange: func(t *testing.T, database *store.Store, broker *events.Broker, spec string) []recipientCheck {
				root := seedThreadComment(t, database, "T-1", "", alice, nil)
				seedThreadComment(t, database, "T-1", "", replier, &root)
				reply := seedThreadComment(t, database, "T-1", "", sami, &root)
				created := appendCommentEvent(t, database, broker, "comment.created", sami, model.Comment{ID: reply, ReplyTo: &root})
				return []recipientCheck{{event: created, want: append(slices.Clone(specSessions), replier.ID)}}
			},
		},
		{
			name: "a person's comment on a passage of the spec reaches each of its sessions once",
			arrange: func(t *testing.T, database *store.Store, broker *events.Broker, spec string) []recipientCheck {
				comment := seedThreadComment(t, database, "T-1", spec, sami, nil)
				created := appendCommentEvent(t, database, broker, "comment.created", sami, model.Comment{ID: comment, Anchor: &model.Anchor{ArtifactID: spec}})
				return []recipientCheck{{event: created, want: specSessions}}
			},
		},
		{
			name: "a person's comment in an ask's thread reaches the spec's sessions and the followers",
			arrange: func(t *testing.T, database *store.Store, broker *events.Broker, spec string) []recipientCheck {
				askID := seedAsk(t, database, "T-1", model.Actor{Kind: "session", ID: "session-asker"}, "Ship it?")
				created := appendCommentEvent(t, database, broker, "comment.created", sami,
					model.Comment{ID: "8f14e45f-ceea-467a-9c1e-1b4d9a3f1c2b", AskID: &askID})
				return []recipientCheck{{event: created, want: append(slices.Clone(specSessions), "session-asker")}}
			},
		},
		{
			name: "on an issue a person claimed, a person's comment reaches the spec's sessions",
			arrange: func(t *testing.T, database *store.Store, broker *events.Broker, spec string) []recipientCheck {
				claimIssue(t, database, "T-1", model.Actor{Kind: "user", ID: "bob"})
				comment := seedThreadComment(t, database, "T-1", "", sami, nil)
				created := appendCommentEvent(t, database, broker, "comment.created", sami, model.Comment{ID: comment})
				return []recipientCheck{{event: created, want: specSessions}}
			},
		},
		{
			name: "on an issue a session claimed, a person's comment reaches the claimant and not the spec's sessions",
			arrange: func(t *testing.T, database *store.Store, broker *events.Broker, spec string) []recipientCheck {
				claimIssue(t, database, "T-1", claimant)
				comment := seedThreadComment(t, database, "T-1", "", sami, nil)
				created := appendCommentEvent(t, database, broker, "comment.created", sami, model.Comment{ID: comment})
				return []recipientCheck{{event: created, want: []string{claimant.ID}}}
			},
		},
		{
			name:  "on a routed issue, a person's comment reaches the route and not the spec's sessions",
			route: new("session:session-holder"),
			arrange: func(t *testing.T, database *store.Store, broker *events.Broker, spec string) []recipientCheck {
				comment := seedThreadComment(t, database, "T-1", "", sami, nil)
				created := appendCommentEvent(t, database, broker, "comment.created", sami, model.Comment{ID: comment})
				return []recipientCheck{{event: created, want: []string{"session-holder"}}}
			},
		},
		{
			name: "a spec session the comment mentions is left to the mention once it delivered, and published to when it failed",
			arrange: func(t *testing.T, database *store.Store, broker *events.Broker, spec string) []recipientCheck {
				delivered := seedThreadComment(t, database, "T-1", "", sami, nil)
				seedMentionDelivery(t, database, delivered, editor.ID, "sent")
				failed := seedThreadComment(t, database, "T-1", "", sami, nil)
				seedMentionDelivery(t, database, failed, editor.ID, "failed")
				onDelivered := appendCommentEvent(t, database, broker, "comment.created", sami, model.Comment{ID: delivered}, editor.ID)
				onFailed := appendCommentEvent(t, database, broker, "comment.created", sami, model.Comment{ID: failed}, editor.ID)
				seedIntents(t, database, onDelivered, delivered)
				seedIntents(t, database, onFailed, failed)
				return []recipientCheck{
					{event: onDelivered, want: []string{specWriter.ID}},
					{event: onFailed, want: specSessions},
				}
			},
		},
		{
			name: "in one batch, a comment on each of two issues reaches that issue's spec's sessions",
			arrange: func(t *testing.T, database *store.Store, broker *events.Broker, spec string) []recipientCheck {
				seedSecondIssue(t, database, "T-2")
				seedSpec(t, database, "T-2", model.Actor{Kind: "session", ID: "session-other"})
				first := seedThreadComment(t, database, "T-1", "", sami, nil)
				second := seedThreadComment(t, database, "T-2", "", sami, nil)
				onFirst := appendCommentEvent(t, database, broker, "comment.created", sami, model.Comment{ID: first})
				onSecond := appendIssueCommentEvent(t, database, broker, "T-2", "comment.created", sami, model.Comment{ID: second})
				return []recipientCheck{
					{event: onFirst, want: specSessions},
					{event: onSecond, want: []string{"session-other"}},
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			broker := events.NewBroker()
			seedIssue(t, database, "T-1", tc.route)
			spec := seedSpec(t, database, "T-1", specWriter,
				[]model.Actor{specWriter}, []model.Actor{alice, {Kind: "session"}}, []model.Actor{editor, specWriter})
			checkSessionRecipients(t, database, tc.arrange(t, database, broker, spec))
		})
	}
}

type eventRow struct {
	destinations []string
	attempts     int
	nextAttempt  *time.Time
	publishedAt  *time.Time
}

func readEventRow(t *testing.T, database *store.Store, eventID int64) eventRow {
	t.Helper()
	var row eventRow
	if err := database.Pool.QueryRow(context.Background(), `
		select published_destinations, attempt_count, next_attempt_at, published_at from event_delivery where id = $1
	`, eventID).Scan(&row.destinations, &row.attempts, &row.nextAttempt, &row.publishedAt); err != nil {
		t.Fatalf("read event %d: %v", eventID, err)
	}
	return row
}

func appendIssueMessage(t *testing.T, database *store.Store, broker *events.Broker) model.Event {
	t.Helper()
	return appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{Message: model.Message{ID: "message-1", IssueKey: new("T-1"), Body: "Next"}},
	})
}

func TestAReplyToAnIDThatIsNoUUIDReachesNoThreadSessionAndPublishes(t *testing.T) {
	t.Parallel()
	sami := model.Actor{Kind: "user", ID: "sami"}
	claimant := model.Actor{Kind: "session", ID: "session-claimant"}
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", new("role:reviewer"))
	claimIssue(t, database, "T-1", claimant)
	comment := seedThreadComment(t, database, "T-1", "", sami, nil)
	replied := appendCommentEvent(t, database, broker, "comment.created", sami, model.Comment{ID: comment, ReplyTo: new("not-a-uuid")})
	message := appendIssueMessage(t, database, broker)

	deps := withHeldRoles(Deps{Store: database, Publisher: &recordingPublisher{}})
	if _, err := scanBatch(context.Background(), deps, unfenced{}, holding(t, deps).instance); err != nil {
		t.Fatalf("scan batch: %v", err)
	}
	got := readEventRow(t, database, replied.ID)
	want := []string{"notifications.dispatch.issue.TT.T-1.comment.created", roleTopic, contracts.LegacyAgentSubject(claimant.ID)}
	if got.publishedAt == nil || got.attempts != 0 || got.nextAttempt != nil || !slices.Equal(got.destinations, want) {
		t.Fatalf("the reply to a non-uuid id has published_at %v, attempt_count %d, next_attempt_at %v and published_destinations %v, want it published to %v with no attempt counted",
			got.publishedAt, got.attempts, got.nextAttempt, got.destinations, want)
	}
	if other := readEventRow(t, database, message.ID); other.publishedAt == nil || other.attempts != 0 {
		t.Fatalf("the issue's later message has published_at %v and attempt_count %d, want it published", other.publishedAt, other.attempts)
	}
}

func makeDue(t *testing.T, database *store.Store, events ...model.Event) {
	t.Helper()
	ids := make([]int64, 0, len(events))
	for _, event := range events {
		ids = append(ids, event.ID)
	}
	if _, err := database.Pool.Exec(context.Background(),
		`update event_delivery_state set next_attempt_at = now() where id = any($1) and next_attempt_at is not null`, ids); err != nil {
		t.Fatalf("make events %v due: %v", ids, err)
	}
}

func waitOut(t *testing.T, database *store.Store, event model.Event, reached ...string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		update event_delivery_state set next_attempt_at = now() + interval '1 hour', attempt_count = 1, published_destinations = $2
		where id = $1
	`, event.ID, reached); err != nil {
		t.Fatalf("back event %d off: %v", event.ID, err)
	}
}

func TestAnEventBehindAnotherThatIsNotDueIsHeldOnlyOnTheKeysTheOtherCouldStillOwe(t *testing.T) {
	t.Parallel()
	sami := model.Actor{Kind: "user", ID: "sami"}
	reached := model.Actor{Kind: "session", ID: "session-reached"}
	unreached := model.Actor{Kind: "session", ID: "session-unreached"}
	stalled := model.Actor{Kind: "session", ID: "session-stalled"}
	topic := "notifications.dispatch.issue.TT.T-1.comment.created"
	reply := func(t *testing.T, database *store.Store, broker *events.Broker, author model.Actor, members ...model.Actor) model.Event {
		t.Helper()
		root := seedThreadComment(t, database, "T-1", "", author, nil)
		for _, member := range members {
			seedThreadComment(t, database, "T-1", "", member, &root)
		}
		comment := seedThreadComment(t, database, "T-1", "", sami, &root)
		return appendCommentEvent(t, database, broker, "comment.created", sami, model.Comment{ID: comment, ReplyTo: &root})
	}
	for _, tc := range []struct {
		name    string
		route   *string
		arrange func(t *testing.T, database *store.Store, broker *events.Broker) (earlier, later model.Event)
		want    []string
	}{
		{
			name: "the earlier event's send to one session failed",
			arrange: func(t *testing.T, database *store.Store, broker *events.Broker) (model.Event, model.Event) {
				earlier := reply(t, database, broker, reached, stalled)
				waitOut(t, database, earlier, topic, contracts.LegacyAgentSubject(reached.ID))
				return earlier, reply(t, database, broker, reached, unreached, stalled)
			},
			want: []string{topic, contracts.LegacyAgentSubject(reached.ID), contracts.LegacyAgentSubject(unreached.ID)},
		},
		{
			name:  "the earlier event's role route is pending",
			route: new("role:reviewer"),
			arrange: func(t *testing.T, database *store.Store, broker *events.Broker) (model.Event, model.Event) {
				earlier := reply(t, database, broker, reached)
				waitOut(t, database, earlier, topic, contracts.LegacyAgentSubject(reached.ID))
				return earlier, reply(t, database, broker, reached, unreached)
			},
			want: []string{topic, contracts.LegacyAgentSubject(reached.ID), contracts.LegacyAgentSubject(unreached.ID)},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			broker := events.NewBroker()
			seedIssue(t, database, "T-1", tc.route)
			earlier, later := tc.arrange(t, database, broker)
			before := readEventRow(t, database, earlier.ID)

			publisher := &recordingPublisher{}
			deps := withHeldRoles(Deps{Store: database, Publisher: publisher})
			if _, err := scanBatch(context.Background(), deps, unfenced{}, holding(t, deps).instance); err != nil {
				t.Fatalf("scan batch: %v", err)
			}
			var sent []string
			for _, item := range publisher.all() {
				if item.SourceEventID == fmt.Sprint(later.ID) {
					sent = append(sent, item.Topic)
				}
			}
			if !slices.Equal(sent, tc.want) {
				t.Fatalf("the later event was sent to %v, want %v", sent, tc.want)
			}
			got := readEventRow(t, database, later.ID)
			if !slices.Equal(got.destinations, tc.want) {
				t.Fatalf("the later event recorded published_destinations %v, want %v", got.destinations, tc.want)
			}
			if got.publishedAt != nil || got.attempts != 0 || got.nextAttempt == nil || !got.nextAttempt.Equal(*before.nextAttempt) {
				t.Fatalf("the later event has published_at %v, attempt_count %d and next_attempt_at %v, want it held back until the earlier event's retry at %v",
					got.publishedAt, got.attempts, got.nextAttempt, *before.nextAttempt)
			}
			if after := readEventRow(t, database, earlier.ID); !reflect.DeepEqual(after, before) {
				t.Fatalf("the earlier event, not due, has %+v after the batch, want it left as it was: %+v", after, before)
			}
		})
	}
}

func TestAnEarlierEventsReachedRoleRouteDoesNotNameTheRolesCurrentHolder(t *testing.T) {
	t.Parallel()
	sami := model.Actor{Kind: "user", ID: "sami"}
	holder := model.Actor{Kind: "session", ID: roleHolder}
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", new("role:reviewer"))
	spec := seedDocument(t, database, new("T-1"), "spec", holder, []model.Actor{holder})
	root := seedThreadComment(t, database, "T-1", spec, sami, nil)
	reply := seedThreadComment(t, database, "T-1", "", sami, &root)
	earlier := appendCommentEvent(t, database, broker, "comment.created", sami, model.Comment{ID: reply, ReplyTo: &root})
	waitOut(t, database, earlier, "notifications.dispatch.issue.TT.T-1.comment.created", roleTopic)
	later := appendIssueMessage(t, database, broker)
	before := readEventRow(t, database, earlier.ID)

	publisher := &recordingPublisher{}
	deps := withHeldRoles(Deps{Store: database, Publisher: publisher})
	if _, err := scanBatch(context.Background(), deps, unfenced{}, holding(t, deps).instance); err != nil {
		t.Fatalf("scan batch: %v", err)
	}
	want := []string{"notifications.dispatch.issue.TT.T-1.message.created"}
	var sent []string
	for _, item := range publisher.all() {
		if item.SourceEventID == fmt.Sprint(later.ID) {
			sent = append(sent, item.Topic)
		}
	}
	if !slices.Equal(sent, want) {
		t.Fatalf("the later event was sent to %v, want %v: its role forward to %s waits for the earlier event's retry", sent, want, roleHolder)
	}
	got := readEventRow(t, database, later.ID)
	if !slices.Equal(got.destinations, want) {
		t.Fatalf("the later event recorded published_destinations %v, want %v", got.destinations, want)
	}
	if got.publishedAt != nil || got.attempts != 0 || got.nextAttempt == nil || got.nextAttempt.After(*before.nextAttempt) {
		t.Fatalf("the later event has published_at %v, attempt_count %d and next_attempt_at %v, want it held back no later than the earlier event's retry at %v",
			got.publishedAt, got.attempts, got.nextAttempt, *before.nextAttempt)
	}
	if after := readEventRow(t, database, earlier.ID); !reflect.DeepEqual(after, before) {
		t.Fatalf("the earlier event, not due, has %+v after the batch, want it left as it was: %+v", after, before)
	}
}

func TestAStoppingBatchReleasesAnEventWhoseDependentIssuesItCouldNotRead(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	closed := appendEvent(t, database, events.NewBroker(), laneBothEvent(1))
	// With its owner's topic reached, the event has nothing else to send, so no send that the stop ends can release it.
	if _, err := database.Pool.Exec(context.Background(), `update event_delivery_state set published_destinations = array[$2] where id = $1`,
		closed.ID, contracts.DispatchIssueSubject("TT", "T-1", closed.Type)); err != nil {
		t.Fatalf("record the event's owner subject reached: %v", err)
	}

	deps := Deps{Store: database, Publisher: &recordingPublisher{}}
	holder := holding(t, deps).instance
	pending, _, _, err := readBatch(context.Background(), deps, holder)
	if err != nil {
		t.Fatalf("scan the batch: %v", err)
	}
	stopped, stop := context.WithCancel(context.Background())
	stop()
	if _, err := publishBatch(stopped, deps, unfenced{}, holder, pending, false); err != nil {
		t.Fatalf("publish the batch: %v", err)
	}
	if got := readEventRow(t, database, closed.ID); got.publishedAt != nil || got.attempts != 0 || got.nextAttempt != nil {
		t.Errorf("the event has published_at %v, attempt_count %d and next_attempt_at %v, want it released: none, 0 and none",
			got.publishedAt, got.attempts, got.nextAttempt)
	}
}
