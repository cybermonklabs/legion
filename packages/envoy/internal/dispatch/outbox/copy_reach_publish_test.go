package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/poolguard"
)

func TestPublishedAskReplyOnlyReachesAllowedFollowers(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", new("session:restricted-follower"))
	writer := model.Actor{Kind: "user", ID: "writer"}
	askID := seedAsk(t, database, "T-1", writer, "Which region goes first?")
	seedFollower(t, database, askID, "reachable-follower")
	seedFollower(t, database, askID, "restricted-follower")
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: writer, Notify: true,
		Payload: map[string]any{"id": "00000000-0000-4000-8000-000000000001", "ask_id": askID, "body": "Start with the west."},
	})
	publisher := &recordingPublisher{}
	var factories, reachable, restricted atomic.Int32
	deps := Deps{Store: database, Publisher: publisher, Broker: broker}
	deps.WriterJudge = func(_ context.Context, actor model.Actor, issue, artifact *string) func(model.Route) (bool, error) {
		factories.Add(1)
		return func(route model.Route) (bool, error) {
			if !actor.SameAs(writer) || issue == nil || *issue != "T-1" || artifact != nil {
				return false, fmt.Errorf("wrong writer or event owner: %v, %v, %v", actor, issue, artifact)
			}
			switch route {
			case (model.Route{Kind: "session", ID: "reachable-follower"}):
				reachable.Add(1)
				return true, nil
			case (model.Route{Kind: "session", ID: "restricted-follower"}):
				restricted.Add(1)
				return false, nil
			default:
				return false, fmt.Errorf("unexpected route %v", route)
			}
		}
	}
	if _, err := scanBatch(t.Context(), deps, unfenced{}, holding(t, deps).instance); err != nil {
		t.Fatalf("scan batch: %v", err)
	}
	if publishedAt(t, database, event.ID) == nil {
		t.Fatal("reply was not marked published")
	}
	topics := reachTopicsOf(publisher, event.ID)
	if got, want := agentTopics(topics), []string{"notifications.agent.reachable-follower"}; !slices.Equal(got, want) {
		t.Errorf("reply reached session topics %v, want %v (all topics: %v)", got, want, topics)
	}
	if !slices.Contains(topics, contracts.LegacyDispatchIssueSubject("T-1", "comment.created")) ||
		!slices.Contains(topics, contracts.DispatchIssueSubject("TT", "T-1", "comment.created")) {
		t.Errorf("reply did not reach both owner subjects: %v", topics)
	}
	if factories.Load() != 1 || reachable.Load() != 1 || restricted.Load() != 1 {
		t.Errorf("judge requests: factory=%d reachable=%d restricted=%d, want one each", factories.Load(), reachable.Load(), restricted.Load())
	}
}

func reachTopicsOf(publisher *recordingPublisher, eventID int64) []string {
	sourceID := fmt.Sprint(eventID)
	var topics []string
	for _, sent := range publisher.all() {
		if sent.SourceEventID == sourceID {
			topics = append(topics, sent.Topic)
		}
	}
	return topics
}

func TestStoredRecipientCopiesUseTheEventWriter(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	const role = "legion-tt-t-1-reviewer"
	seedIssue(t, database, "T-1", new("role:"+role))
	if _, err := database.Pool.Exec(t.Context(), `
		insert into issues (key, project_key, number, title, created_by, rank, claimed_by, claimed_at)
		values ('T-2', 'TT', 2, 'Second', '{"kind":"user","id":"alice"}', 'V', '{"kind":"session","id":"claimant"}', now())
	`); err != nil {
		t.Fatalf("seed claimed issue: %v", err)
	}
	agent := model.Actor{Kind: "session", ID: "thread-author"}
	root := seedComment(t, database, "T-1", agent, "Which region goes first?", nil)
	documentAuthor := model.Actor{Kind: "session", ID: "document-author"}
	document := seedDocument(t, database, new("T-1"), "notes", documentAuthor, []model.Actor{documentAuthor})
	message := seedMessage(t, database, "T-1", model.Actor{Kind: "session", ID: "message-author"}, "Status?", nil)
	askID := seedAsk(t, database, "T-1", model.Actor{Kind: "user", ID: "asker"}, "Which region goes first?")
	const commentID = "00000000-0000-4000-8000-000000000001"
	type published struct {
		id   int64
		want []string
	}
	var cases []published
	for _, writer := range []string{"restricted", "reachable"} {
		actor := model.Actor{Kind: "user", ID: writer}
		for _, tc := range []struct {
			issue   string
			kind    string
			payload map[string]any
			want    []string
		}{
			{"T-1", "comment.created", map[string]any{"id": commentID, "reply_to": root, "body": "A reply."}, []string{"notifications.agent.thread-author"}},
			{"T-1", "comment.resolved", map[string]any{"id": root}, []string{"notifications.agent.thread-author"}},
			{"T-1", "comment.created", map[string]any{"id": commentID, "anchor": anchorOn(document), "body": "A note."}, []string{"notifications.agent.document-author"}},
			{"T-1", "artifact.human_edited", map[string]any{"artifact_id": document, "name": "notes.md", "from_version": 1, "to_version": 2, "editors": []any{writer}}, []string{"notifications.agent.document-author"}},
			{"T-1", "message.created", map[string]any{"id": commentID, "in_reply_to": message, "body": "An update."}, []string{"notifications.agent.message-author"}},
			{"T-1", "ask.follower_removed", map[string]any{"ask_id": askID, "session_id": "ask-follower", "by": actor}, []string{"notifications.agent.ask-follower"}},
			{"T-1", "thread.follower_added", map[string]any{"comment_id": root, "session_id": "thread-follower", "by": actor}, []string{"notifications.agent.thread-follower"}},
			{"T-1", "ask.answered", map[string]any{"id": askID, "body": "West.", "named_targets": []any{"session:answer-party", "role:" + role}}, []string{"notifications.agent.answer-party"}},
			{"T-2", "comment.created", map[string]any{"id": commentID, "body": "A note for the claimant."}, []string{"notifications.agent.claimant"}},
			{"T-2", "issue.released", map[string]any{"previous_claim": map[string]any{"actor": model.Actor{Kind: "session", ID: "previous-claimant"}}}, []string{"notifications.agent.previous-claimant"}},
		} {
			event := appendEvent(t, database, broker, model.Event{IssueKey: new(tc.issue), Type: tc.kind, Actor: actor, Notify: true, Payload: tc.payload})
			var want []string
			if writer == "reachable" {
				want = tc.want
				if tc.issue == "T-1" {
					want = append(want, "notifications.role."+role)
				}
			}
			cases = append(cases, published{id: event.ID, want: want})
		}
	}
	publisher := &recordingPublisher{}
	deps := withHeldRoles(Deps{Store: database, Publisher: publisher, Broker: broker})
	deps.WriterJudge = func(_ context.Context, writer model.Actor, _, _ *string) func(model.Route) (bool, error) {
		return func(model.Route) (bool, error) { return writer.ID == "reachable", nil }
	}
	if _, err := scanBatch(t.Context(), deps, unfenced{}, holding(t, deps).instance); err != nil {
		t.Fatalf("scan batch: %v", err)
	}
	for _, tc := range cases {
		if publishedAt(t, database, tc.id) == nil {
			t.Errorf("event %d was not marked published", tc.id)
		}
		topics := reachTopicsOf(publisher, tc.id)
		got := slices.DeleteFunc(topics, func(topic string) bool {
			return !strings.HasPrefix(topic, "notifications.agent.") && !strings.HasPrefix(topic, "notifications.role.")
		})
		slices.Sort(got)
		if !slices.Equal(got, tc.want) {
			t.Errorf("event %d reached direct topics %v, want %v", tc.id, got, tc.want)
		}
	}
}

func TestCopyJudgeErrorRetriesWithoutResendingOwnerTopics(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	const role = "legion-tt-t-1-reviewer"
	seedIssue(t, database, "T-1", new("role:"+role))
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Notify: true, Actor: model.Actor{Kind: "user", ID: "writer"},
		Payload: map[string]any{"id": "00000000-0000-4000-8000-000000000001", "body": "A note."},
	})
	publisher := &recordingPublisher{}
	var answers atomic.Bool
	deps := withHeldRoles(Deps{Store: database, Broker: broker, Publisher: publisher})
	deps.WriterJudge = func(context.Context, model.Actor, *string, *string) func(model.Route) (bool, error) {
		return func(route model.Route) (bool, error) {
			if route != (model.Route{Kind: "role", ID: role}) {
				return false, fmt.Errorf("unexpected route %v", route)
			}
			if !answers.Load() {
				return false, errors.New("listener unavailable")
			}
			return true, nil
		}
	}
	instance := holding(t, deps).instance
	scan := func() {
		t.Helper()
		if _, err := scanBatch(t.Context(), deps, unfenced{}, instance); err != nil {
			t.Fatalf("scan batch: %v", err)
		}
	}
	scan()
	var attempts int
	if err := database.Pool.QueryRow(t.Context(), `select attempt_count from events where id = $1`, event.ID).Scan(&attempts); err != nil {
		t.Fatal(err)
	}
	owner := []string{
		contracts.LegacyDispatchIssueSubject("T-1", "comment.created"), contracts.DispatchIssueSubject("TT", "T-1", "comment.created"),
	}
	if topics := reachTopicsOf(publisher, event.ID); attempts != 1 || publishedAt(t, database, event.ID) != nil || !slices.Equal(topics, owner) {
		t.Fatalf("first attempt: count %d, topics %v; want one failed attempt with both owner topics and no role copy", attempts, topics)
	}
	answers.Store(true)
	if _, err := database.Pool.Exec(t.Context(), `update events set next_attempt_at = now() where id = $1`, event.ID); err != nil {
		t.Fatalf("make retry due: %v", err)
	}
	scan()
	if topics := reachTopicsOf(publisher, event.ID); publishedAt(t, database, event.ID) == nil || !slices.Equal(topics, append(owner, "notifications.role."+role)) {
		t.Errorf("retry topics %v, want both owner topics once and the role copy", topics)
	}
}

func TestHeldFallbackCopyUsesCurrentWriterReach(t *testing.T) {
	t.Parallel()
	for _, allowed := range []bool{false, true} {
		t.Run(fmt.Sprint(allowed), func(t *testing.T) {
			ctx := poolguard.WithTransactionTracking(t.Context())
			database := storetest.Open(t)
			publisher := &recordingPublisher{}
			deps := Deps{Store: database, Publisher: publisher, Broker: events.NewBroker()}
			commentID := seedHeldFallbackCopy(ctx, t, deps)
			if _, err := database.Pool.Exec(ctx, `
				update events set payload = payload || '{"ask_sessions":["s1","hidden-other","public"]}'::jsonb
				where type = 'comment.created' and payload->>'id' = $1`, commentID); err != nil {
				t.Fatal(err)
			}
			deps.PublicAskSessions = func(context.Context, []string) ([]string, error) {
				return []string{"public"}, nil
			}
			deps.WriterJudge = func(context.Context, model.Actor, *string, *string) func(model.Route) (bool, error) {
				return func(route model.Route) (bool, error) {
					return allowed && route == (model.Route{Kind: "session", ID: "s1"}), nil
				}
			}
			bareOutbox(deps, holdingProcess(t, database)).publishFallbackCopies(ctx, unfenced{})
			const destination = "notifications.agent.s1"
			row := readHeldCopy(t, database, commentID, destination)
			if sent := slices.Contains(topicsOf(publisher.all()), destination); sent != allowed || !row.settled || row.published != allowed {
				t.Errorf("fallback sent=%t, settled=%t, published=%t; writer allowed=%t", sent, row.settled, row.published, allowed)
			}
			if allowed {
				for _, item := range publisher.all() {
					if item.Topic != destination {
						continue
					}
					var reply struct {
						Payload struct {
							AskSessions []string `json:"ask_sessions"`
						} `json:"payload"`
					}
					if err := json.Unmarshal([]byte(item.Payload), &reply); err != nil || !slices.Equal(reply.Payload.AskSessions, []string{"s1", "public"}) {
						t.Errorf("fallback reply payload = %s (%v); want public and the recipient's own ID", item.Payload, err)
					}
				}
			}
		})
	}
}

func TestWriteRecipientsOnlyReportAllowedCopies(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	const role = "legion-tt-t-1-reviewer"
	seedIssue(t, database, "T-1", new("role:"+role))
	writer := model.Actor{Kind: "user", ID: "writer"}
	askID := seedAsk(t, database, "T-1", writer, "Which region goes first?")
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "ask.answered", Notify: true, Actor: writer,
		Payload: map[string]any{"id": askID, "named_targets": []any{"session:reachable", "session:unreadable"}},
	})
	readErr := errors.New("cannot read session access")
	unavailable := true
	deps := withHeldRoles(Deps{Store: database})
	deps.WriterJudge = func(context.Context, model.Actor, *string, *string) func(model.Route) (bool, error) {
		return func(route model.Route) (bool, error) {
			if route.ID == "unreadable" && unavailable {
				return false, readErr
			}
			return route.Kind == "session" && route.ID == "reachable", nil
		}
	}
	for _, wantErr := range []error{readErr, nil} {
		answers, err := SelectWriteDestinations(t.Context(), deps, []int64{event.ID})
		if !errors.Is(err, wantErr) {
			t.Errorf("write recipient error = %v, want %v", err, wantErr)
		}
		if len(answers) != 1 {
			t.Fatalf("found %d write answers, want one", len(answers))
		}
		if items := answers[0].Items; len(items) != 1 || items[0].Kind != "session" || items[0].ID != "reachable" || items[0].State != "routed" {
			t.Errorf("write recipients = %+v, want only reachable marked routed", items)
		}
		if subjects := answers[0].Subjects; !slices.Equal(subjects, []string{
			contracts.LegacyDispatchIssueSubject("T-1", "ask.answered"), contracts.DispatchIssueSubject("TT", "T-1", "ask.answered"),
		}) {
			t.Errorf("write topics = %v, want both owner topics", subjects)
		}
		unavailable = false
	}
	if publishedAt(t, database, event.ID) != nil {
		t.Error("selecting write destinations marked the event published")
	}
}
