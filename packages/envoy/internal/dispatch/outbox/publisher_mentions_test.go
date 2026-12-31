package outbox

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

func mentionsOf(sessionIDs ...string) []any {
	mentions := make([]any, 0, len(sessionIDs))
	for _, sessionID := range sessionIDs {
		mentions = append(mentions, map[string]any{
			"target": "session:" + sessionID, "delivery": "steer", "session_id": sessionID,
		})
	}
	return mentions
}

func seedMentionDelivery(t *testing.T, database *store.Store, commentID, sessionID, outcome string) {
	t.Helper()
	seedDelivery(t, database, commentID, "session:"+sessionID, sessionID, outcome)
}

func seedDelivery(t *testing.T, database *store.Store, commentID, target, sessionID, outcome string) {
	t.Helper()
	if outcome == "" {
		return
	}
	state, age, claimAge, claimed := outcome, time.Duration(0), time.Duration(0), true
	switch outcome {
	case "pending":
		age, claimAge = -stagedAhead, -stagedAhead
	case "resumed":
		state, age = "pending", model.DeliveryClaimLapse+model.DeliveryClaimLapse/2
		claimAge = age
	case "queued":
		state, age, claimed = "pending", -stagedAhead, false
	}
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		insert into comments (id, issue_key, author, body) values ($1, 'T-1', '{"kind":"user","id":"alice"}', 'A mention.')
		on conflict (id) do nothing
	`, commentID); err != nil {
		t.Fatalf("seed mentioning comment: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'steer')
		on conflict (comment_id, target) do nothing
	`, commentID, target); err != nil {
		t.Fatalf("seed the mention of %s: %v", target, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, created_at, claimed_at)
		values (
			$1, $2,
			(select coalesce(max(attempt), 0) + 1 from comment_deliveries where comment_id = $1 and target = $2),
			'steer', nullif($3, ''), $4, now() - $5::interval, case when $6 then now() - $7::interval end
		)
	`, commentID, target, sessionID, state, age, claimed, claimAge); err != nil {
		t.Fatalf("seed %s delivery of the mention of %s: %v", outcome, target, err)
	}
}

// seedIntents gives each stored attempt of a comment the delivery intent that the comment's write
// commits beside it, on the comment's event and in the attempt's own state, so the outbox decides
// the comment's copies by its mentions.
func seedIntents(t *testing.T, database *store.Store, event model.Event, commentID string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_id, event_owner, event_seq,
			addressee, reason, delivery, dedupe_id, state, settled_at)
		select 'comment', d.comment_id, d.target, d.attempt, $1, 'issue:' || c.issue_key, $2,
		       coalesce(d.session_id, split_part(d.target, ':', 2)), 'mention', d.delivery,
		       d.comment_id::text || ':' || d.target || ':' || m.delivery
		           || case when d.attempt > 1 then ':' || d.attempt else '' end, d.state,
		       case when d.state <> 'pending' then now() end
		from comment_deliveries d
		join comments c on c.id = d.comment_id
		join comment_mentions m on m.comment_id = d.comment_id and m.target = d.target
		where d.comment_id = $3
	`, event.ID, event.Seq, commentID); err != nil {
		t.Fatalf("give comment %s its intents: %v", commentID, err)
	}
}

// seedRetriedDelivery seeds a mention whose first attempt is still pending beside its Retry's. A
// batch relays the intent of neither, so a copy bound for the mention's session finds the mention
// still being sent.
func seedRetriedDelivery(t *testing.T, database *store.Store, commentID, target, sessionID string) {
	t.Helper()
	seedDelivery(t, database, commentID, target, sessionID, "pending")
	seedDelivery(t, database, commentID, target, sessionID, "pending")
}

// settleMentions settles every pending attempt of a comment, and its intent, in state.
func settleMentions(t *testing.T, database *store.Store, commentID, state string) {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		update comment_deliveries set state = $2 where comment_id = $1 and state = 'pending'
	`, commentID, state); err != nil {
		t.Fatalf("settle the attempts of comment %s %s: %v", commentID, state, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		update delivery_intents set state = $2, settled_at = now() where post_id = $1 and state = 'pending'
	`, commentID, state); err != nil {
		t.Fatalf("settle the intents of comment %s %s: %v", commentID, state, err)
	}
}

func databaseNow(t *testing.T, database *store.Store) time.Time {
	t.Helper()
	var moment time.Time
	if err := database.Pool.QueryRow(testwait.Context(t), `select clock_timestamp()`).Scan(&moment); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	return moment
}

func TestCommentPayloadSuppressesResolvedRouteAndAuthorSessions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	rootID := seedComment(t, database, "T-1", model.Actor{Kind: "session", ID: "mentioned"}, "Root comment", nil)
	routeSuppression := func(id string) map[string]any {
		return map[string]any{
			"id":                          id,
			"mentions":                    mentionsOf("mentioned"),
			"suppress_route":              true,
			"suppressed_route":            "session:mentioned",
			"suppressed_route_session_id": "mentioned",
		}
	}
	authorSuppression := func(id string) map[string]any {
		return map[string]any{
			"id": id, "reply_to": rootID,
			"mentions": mentionsOf("mentioned"),
		}
	}
	for index, tc := range []struct {
		name       string
		route      *string
		payload    map[string]any
		delivery   string
		wantTopics []string
		wantErr    error
	}{
		{
			name:       "suppressed owner route",
			route:      new("session:mentioned"),
			payload:    routeSuppression("00000000-0000-0000-0000-000000000001"),
			delivery:   "sent",
			wantTopics: []string{"notifications.dispatch.issue.T-1.comment.created"},
		},
		{
			name:     "owner route whose mention failed",
			route:    new("session:mentioned"),
			payload:  routeSuppression("00000000-0000-0000-0000-000000000006"),
			delivery: "failed",
			wantTopics: []string{
				"notifications.dispatch.issue.T-1.comment.created",
				"notifications.agent.mentioned",
			},
		},
		{
			name:       "owner route whose mention is still being sent",
			route:      new("session:mentioned"),
			payload:    routeSuppression("00000000-0000-0000-0000-000000000007"),
			delivery:   "pending",
			wantTopics: []string{"notifications.dispatch.issue.T-1.comment.created"},
			wantErr:    errMentionPending,
		},
		{
			name:       "suppressed author route",
			route:      new("session:someone-else"),
			payload:    authorSuppression("00000000-0000-0000-0000-000000000002"),
			delivery:   "sent",
			wantTopics: []string{"notifications.dispatch.issue.T-1.comment.created", "notifications.agent.someone-else"},
		},
		{
			name:     "author route whose mention failed",
			route:    new("session:someone-else"),
			payload:  authorSuppression("00000000-0000-0000-0000-000000000008"),
			delivery: "failed",
			wantTopics: []string{
				"notifications.dispatch.issue.T-1.comment.created",
				"notifications.agent.someone-else",
				"notifications.agent.mentioned",
			},
		},
		{
			name:  "unmentioned owner still receives route",
			route: new("session:someone-else"),
			payload: map[string]any{
				"id": "00000000-0000-0000-0000-000000000003", "reply_to": rootID,
			},
			wantTopics: []string{
				"notifications.dispatch.issue.T-1.comment.created",
				"notifications.agent.someone-else",
				"notifications.agent.mentioned",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seedMentionDelivery(t, database, tc.payload["id"].(string), "mentioned", tc.delivery)
			publisher := &recordingPublisher{}
			event := model.Event{
				ID:        int64(100 + index),
				IssueKey:  new("T-1"),
				Type:      "comment.created",
				Actor:     model.Actor{Kind: "user", ID: "alice"},
				Payload:   tc.payload,
				Notify:    true,
				CreatedAt: fixtureTime,
			}
			seedIntents(t, database, event, tc.payload["id"].(string))
			err := publish(ctx, Deps{Store: database, Publisher: publisher}, event, "", routing{route: tc.route}, map[string]struct{}{})
			if tc.wantErr == nil && err != nil {
				t.Fatalf("publish comment with mention flags: %v", err)
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("publish comment with mention flags returned %v, want %v", err, tc.wantErr)
			}
			if got := topicsOf(publisher.all()); !reflect.DeepEqual(got, tc.wantTopics) {
				t.Fatalf("published topics = %#v, want %#v", got, tc.wantTopics)
			}
		})
	}
}

func TestCommentRouteSuppressionAppliesOnlyToTheCreationRoute(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	publisher := &recordingPublisher{}
	event := model.Event{
		ID:        101,
		IssueKey:  new("T-1"),
		Type:      "comment.created",
		Actor:     model.Actor{Kind: "user", ID: "alice"},
		Notify:    true,
		CreatedAt: fixtureTime,
		Payload: map[string]any{
			"id":                          "00000000-0000-0000-0000-000000000004",
			"mentions":                    mentionsOf("old-holder"),
			"suppress_route":              true,
			"suppressed_route":            "session:old-holder",
			"suppressed_route_session_id": "old-holder",
		},
	}
	seedMentionDelivery(t, database, "00000000-0000-0000-0000-000000000004", "old-holder", "sent")
	seedIntents(t, database, event, "00000000-0000-0000-0000-000000000004")
	if err := publish(
		context.Background(),
		Deps{Store: database, Publisher: publisher},
		event,
		"",
		routing{route: new("session:new-holder")},
		map[string]struct{}{},
	); err != nil {
		t.Fatalf("publish route-changed comment: %v", err)
	}
	if got, want := topicsOf(publisher.all()), []string{
		"notifications.dispatch.issue.T-1.comment.created",
		"notifications.agent.new-holder",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("route-changed publications = %#v, want %#v", got, want)
	}
}

func TestCommentRouteSuppressionFollowsTheResolvedHolder(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	publisher := &recordingPublisher{}
	event := model.Event{
		ID:        102,
		IssueKey:  new("T-1"),
		Type:      "comment.created",
		Actor:     model.Actor{Kind: "user", ID: "alice"},
		Notify:    true,
		CreatedAt: fixtureTime,
		Payload: map[string]any{
			"id":                          "00000000-0000-0000-0000-000000000005",
			"mentions":                    mentionsOf("s1"),
			"suppress_route":              true,
			"suppressed_route":            "role:reviewer",
			"suppressed_route_session_id": "s1",
		},
	}
	seedMentionDelivery(t, database, "00000000-0000-0000-0000-000000000005", "s1", "sent")
	seedIntents(t, database, event, "00000000-0000-0000-0000-000000000005")
	if err := publish(
		context.Background(),
		Deps{Store: database, Publisher: publisher},
		event,
		"",
		routing{route: new("session:s1")},
		map[string]struct{}{},
	); err != nil {
		t.Fatalf("publish role-to-session route change: %v", err)
	}
	if got, want := topicsOf(publisher.all()), []string{"notifications.dispatch.issue.T-1.comment.created"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("role-to-session publications = %#v, want %#v", got, want)
	}
}

func TestAnUnansweredSessionMentionHoldsTheCopiesOfTheSessionItNames(t *testing.T) {
	t.Parallel()
	const (
		issueTopic  = "notifications.dispatch.issue.T-1.comment.created"
		holderTopic = "notifications.agent." + roleHolder
		routeTopic  = "notifications.role.reviewer"
	)
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	rootID := seedComment(t, database, "T-1", model.Actor{Kind: "session", ID: roleHolder}, "Root comment", nil)
	unpinned := []any{map[string]any{"target": "session:" + roleHolder, "delivery": "steer", "session_id": nil}}
	commentNumber := 0
	for _, tc := range []struct {
		copy     string
		delivery string
		want     []string
		wantErr  error
	}{
		{copy: "author", delivery: "pending", want: []string{issueTopic}, wantErr: errMentionPending},
		{copy: "author", delivery: "queued", want: []string{issueTopic}, wantErr: errMentionPending},
		{copy: "author", delivery: "sent", want: []string{issueTopic}},
		{copy: "author", delivery: "failed", want: []string{issueTopic, holderTopic}},
		{copy: "route", delivery: "pending", want: []string{issueTopic}, wantErr: errMentionPending},
		{copy: "route", delivery: "sent", want: []string{issueTopic}},
		{copy: "route", delivery: "failed", want: []string{issueTopic, routeTopic}},
	} {
		t.Run(tc.copy+" "+tc.delivery, func(t *testing.T) {
			commentNumber++
			commentID := fmt.Sprintf("00000000-0000-0000-0001-%012d", commentNumber)
			payload := map[string]any{"id": commentID, "mentions": unpinned}
			var route *string
			if tc.copy == "author" {
				payload["reply_to"] = rootID
			} else {
				route = new("role:reviewer")
			}
			seedDelivery(t, database, commentID, "session:"+roleHolder, "", tc.delivery)
			publisher := &recordingPublisher{}
			deps := withHeldRoles(Deps{Store: database, Publisher: publisher, Broker: events.NewBroker(), ControllerDeliveryGate: true})
			event := model.Event{
				ID: int64(1000 + commentNumber), IssueKey: new("T-1"), Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "alice"},
				Payload: payload, Notify: true, CreatedAt: fixtureTime,
			}
			seedIntents(t, database, event, commentID)
			err := publish(ctx, deps, event, "", routing{route: route}, map[string]struct{}{})
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("publish returned %v, want %v", err, tc.wantErr)
			}
			if got := topicsOf(publisher.all()); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("published topics = %#v, want %#v", got, tc.want)
			}
		})
	}
}

func TestARouteSuppressedByAnUnansweredMentionsTargetFollowsThatMention(t *testing.T) {
	t.Parallel()
	const (
		issueTopic = "notifications.dispatch.issue.T-1.comment.created"
		routeTopic = "notifications.role.reviewer"
	)
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	commentNumber := 0
	for _, tc := range []struct {
		route    string
		delivery string
		want     []string
		wantErr  error
	}{
		{route: "role:reviewer", delivery: "pending", want: []string{issueTopic}, wantErr: errMentionPending},
		{route: "role:reviewer", delivery: "sent", want: []string{issueTopic}},
		{route: "role:reviewer", delivery: "failed", want: []string{issueTopic, routeTopic}},
		{route: "session:" + roleHolder, delivery: "sent", want: []string{issueTopic}},
		{route: "session:s2", delivery: "sent", want: []string{issueTopic, "notifications.agent.s2"}},
	} {
		t.Run(tc.route+" "+tc.delivery, func(t *testing.T) {
			commentNumber++
			commentID := fmt.Sprintf("00000000-0000-0000-0002-%012d", commentNumber)
			sessionID := ""
			if tc.delivery != "pending" {
				sessionID = roleHolder
			}
			seedDelivery(t, database, commentID, "role:reviewer", sessionID, tc.delivery)
			publisher := &recordingPublisher{}
			event := model.Event{
				ID: int64(1000 + commentNumber), IssueKey: new("T-1"), Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "alice"},
				Payload: map[string]any{
					"id":               commentID,
					"mentions":         []any{map[string]any{"target": "role:reviewer", "delivery": "steer", "session_id": nil}},
					"suppress_route":   true,
					"suppressed_route": "role:reviewer",
				},
				Notify: true, CreatedAt: fixtureTime,
			}
			seedIntents(t, database, event, commentID)
			err := publish(ctx, withHeldRoles(Deps{Store: database, Publisher: publisher, ControllerDeliveryGate: true}), event, "", routing{route: new(tc.route)}, map[string]struct{}{})
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("publish returned %v, want %v", err, tc.wantErr)
			}
			if got := topicsOf(publisher.all()); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("published topics = %#v, want %#v", got, tc.want)
			}
		})
	}
}

func nextAttempt(t *testing.T, database *store.Store, eventID int64) (attempts int, due *time.Time) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select attempt_count, next_attempt_at from events where id = $1
	`, eventID).Scan(&attempts, &due); err != nil {
		t.Fatalf("read the event's next attempt: %v", err)
	}
	return attempts, due
}

func waitsFromScan(due *time.Time, before, after time.Time) bool {
	return due != nil && !due.Before(before.Add(mentionPendingDelay)) && !due.After(after.Add(mentionPendingDelay))
}

func TestAScanDefersAClaimantCopyWhileItsMentionIsBeingSent(t *testing.T) {
	t.Parallel()
	const (
		issueTopic    = "notifications.dispatch.issue.T-1.comment.created"
		projectTopic  = "notifications.dispatch.issue.TT.T-1.comment.created"
		claimantTopic = "notifications.agent.session-claimant"
	)
	for _, tc := range []struct {
		settled string
		want    []string
	}{
		{settled: "failed", want: []string{issueTopic, projectTopic, claimantTopic}},
		{settled: "sent", want: []string{issueTopic, projectTopic}},
		{settled: "queued", want: []string{issueTopic, projectTopic}},
	} {
		t.Run(tc.settled, func(t *testing.T) {
			ctx := poolguard.WithTransactionTracking(context.Background())
			database := storetest.Open(t)
			broker := events.NewBroker()
			seedIssue(t, database, "T-1", nil)
			claimIssue(t, database, "T-1", model.Actor{Kind: "session", ID: "session-claimant"})
			alice := model.Actor{Kind: "user", ID: "alice"}
			commentID := seedComment(t, database, "T-1", alice, "@session-claimant ship it.", nil)
			event := appendEvent(t, database, broker, model.Event{
				IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
				Payload: model.CommentEventPayload{Comment: model.Comment{
					ID: commentID, IssueKey: new("T-1"), Body: "@session-claimant ship it.",
					Mentions: mentionOf("session-claimant"),
				}},
			})
			seedRetriedDelivery(t, database, commentID, "session:session-claimant", "session-claimant")
			seedIntents(t, database, event, commentID)
			publisher := &recordingPublisher{}
			outbox := holding(t, Deps{Store: database, Publisher: publisher})

			before := databaseNow(t, database)
			outbox.scan(ctx, unfenced{})
			after := databaseNow(t, database)
			if got := topicsOf(publisher.all()); !reflect.DeepEqual(got, []string{issueTopic, projectTopic}) {
				t.Fatalf("topics while the mention is pending = %#v, want the issue subjects alone", got)
			}
			if at := publishedAt(t, database, event.ID); at != nil {
				t.Fatalf("published_at = %v while the claimant copy waits on the mention", at)
			}
			attempts, due := nextAttempt(t, database, event.ID)
			if attempts != 0 {
				t.Fatalf("attempt_count = %d after a deferral, want 0", attempts)
			}
			if !waitsFromScan(due, before, after) {
				t.Fatalf("next_attempt_at = %v, want mentionPendingDelay = %v from the scan", due, mentionPendingDelay)
			}
			if destinations, _ := publishedDestinations(t, database, event.ID); !reflect.DeepEqual(destinations, []string{issueTopic, projectTopic}) {
				t.Fatalf("published_destinations = %#v, want the issue subjects alone", destinations)
			}

			settleMentions(t, database, commentID, tc.settled)
			if _, err := database.Pool.Exec(ctx, `update events set next_attempt_at = null where id = $1`, event.ID); err != nil {
				t.Fatalf("make the event due: %v", err)
			}
			outbox.scan(ctx, unfenced{})
			if got := topicsOf(publisher.all()); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("topics after the mention was %s = %#v, want %#v", tc.settled, got, tc.want)
			}
			if publishedAt(t, database, event.ID) == nil {
				t.Fatalf("published_at is null after the mention was %s", tc.settled)
			}
			if attempts, _ := nextAttempt(t, database, event.ID); attempts != 0 {
				t.Fatalf("attempt_count = %d after the deferral resolved, want 0", attempts)
			}
		})
	}
}

func TestAHeldBackClaimantCopyDefersNoAttemptThatFailedElsewhere(t *testing.T) {
	t.Parallel()
	const (
		issueTopic   = "notifications.dispatch.issue.T-1.comment.created"
		projectTopic = "notifications.dispatch.issue.TT.T-1.comment.created"
		authorTopic  = "notifications.agent.writer"
	)
	for _, tc := range []struct {
		name       string
		failTopics map[string]error
		state      outcomeState
		reached    []string
	}{
		{
			name:       "a denied role route backs the event off",
			failTopics: map[string]error{roleTopic: denial(roleTopic)},
			state:      backedOff,
			reached:    []string{issueTopic, projectTopic, authorTopic},
		},
		{
			name:       "an unavailable connection releases the event",
			failTopics: map[string]error{authorTopic: fmt.Errorf("bus: %w", envoybustest.ErrUnavailable)},
			state:      released,
			reached:    []string{issueTopic, projectTopic, roleTopic},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := poolguard.WithTransactionTracking(context.Background())
			database := storetest.Open(t)
			broker := events.NewBroker()
			route := "role:reviewer"
			seedIssue(t, database, "T-1", &route)
			claimIssue(t, database, "T-1", model.Actor{Kind: "session", ID: "session-claimant"})
			alice := model.Actor{Kind: "user", ID: "alice"}
			root := seedComment(t, database, "T-1", model.Actor{Kind: "session", ID: "writer"}, "Draft", nil)
			commentID := seedComment(t, database, "T-1", alice, "@session-claimant ship it.", &root)
			event := appendEvent(t, database, broker, model.Event{
				IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
				Payload: model.CommentEventPayload{Comment: model.Comment{
					ID: commentID, IssueKey: new("T-1"), Body: "@session-claimant ship it.", ReplyTo: &root,
					Mentions: mentionOf("session-claimant"),
				}},
			})
			seedRetriedDelivery(t, database, commentID, "session:session-claimant", "session-claimant")
			seedIntents(t, database, event, commentID)
			publisher := &countingPublisher{failTopics: tc.failTopics}

			deps := withHeldRoles(Deps{Store: database, Publisher: publisher, ControllerDeliveryGate: true})
			before := databaseNow(t, database)
			if _, err := scanBatch(ctx, deps, unfenced{}, holding(t, deps).instance); err != nil {
				t.Fatalf("scan the attempt's batch: %v", err)
			}
			after := databaseNow(t, database)
			got := publisher.attempted()
			plain := slices.DeleteFunc(slices.Clone(got), func(topic string) bool { return topic == roleTopic })
			if !reflect.DeepEqual(plain, []string{issueTopic, authorTopic, projectTopic}) || countOf(got, roleTopic) != 1 {
				t.Fatalf("topics sent = %#v, want every destination but the held-back claimant copy", got)
			}
			if at := publishedAt(t, database, event.ID); at != nil {
				t.Fatalf("published_at = %v, though the attempt did not finish", at)
			}
			if destinations, _ := publishedDestinations(t, database, event.ID); !reflect.DeepEqual(destinations, tc.reached) {
				t.Fatalf("published_destinations = %#v, want the destinations reached, %#v", destinations, tc.reached)
			}
			attempts, due := nextAttempt(t, database, event.ID)
			switch tc.state {
			case backedOff:
				if attempts != 1 {
					t.Fatalf("attempt_count = %d, want the one backed-off attempt, not a deferral's 0", attempts)
				}
				if due == nil || due.Before(before.Add(retry.Delay(1))) || due.After(after.Add(retry.Delay(1))) {
					t.Fatalf("next_attempt_at = %v, want retry.Delay(1) = %v from the scan, not mentionPendingDelay",
						due, retry.Delay(1))
				}
			case released:
				if attempts != 0 || due != nil {
					t.Fatalf("attempt_count = %d and next_attempt_at = %v, want the claim released: 0 and none", attempts, due)
				}
			}
		})
	}
}

func TestARetryReachesTheClaimantTheScanReads(t *testing.T) {
	t.Parallel()
	const issueTopic = "notifications.dispatch.issue.T-1.message.created"
	const projectTopic = "notifications.dispatch.issue.TT.T-1.message.created"
	for _, tc := range []struct {
		name  string
		moved model.Actor
		want  []string
	}{
		{
			name:  "the claim moved to another session",
			moved: model.Actor{Kind: "session", ID: "session-new"},
			want:  []string{issueTopic, projectTopic, "notifications.agent.session-new"},
		},
		{
			name:  "the claim moved to a person",
			moved: model.Actor{Kind: "user", ID: "bob"},
			want:  []string{issueTopic, projectTopic},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := poolguard.WithTransactionTracking(context.Background())
			database := storetest.Open(t)
			broker := events.NewBroker()
			seedIssue(t, database, "T-1", nil)
			claimIssue(t, database, "T-1", model.Actor{Kind: "session", ID: "session-old"})
			event := appendEvent(t, database, broker, model.Event{
				IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
				Payload: model.MessageEventPayload{Message: model.Message{
					ID: "5a660655-04ad-4ce0-8a9b-93dd03c412b7", IssueKey: new("T-1"), Body: "Ship it.",
				}},
			})
			publisher := &recordingPublisher{failTopic: "notifications.agent.session-old"}
			deps := Deps{Store: database, Publisher: publisher, ControllerDeliveryGate: true}
			holder := holding(t, deps).instance
			if _, err := scanBatch(ctx, deps, unfenced{}, holder); err != nil {
				t.Fatalf("scan the first attempt's batch: %v", err)
			}
			if attempts, _ := nextAttempt(t, database, event.ID); attempts != 1 {
				t.Fatalf("attempt_count = %d after the failed attempt, want 1", attempts)
			}

			claimIssue(t, database, "T-1", tc.moved)
			publisher.setFailTopic("")
			if _, err := database.Pool.Exec(ctx, `update events set next_attempt_at = null where id = $1`, event.ID); err != nil {
				t.Fatalf("make the retry due: %v", err)
			}
			if _, err := scanBatch(ctx, deps, unfenced{}, holder); err != nil {
				t.Fatalf("scan the retry's batch: %v", err)
			}
			if got := topicsOf(publisher.all()); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("topics of the retry = %#v, want %#v", got, tc.want)
			}
			if publishedAt(t, database, event.ID) == nil {
				t.Fatal("published_at is null after the retry")
			}
		})
	}
}

func TestTheCopyOfAFailedMentionCarriesTheMentionsDedupeKey(t *testing.T) {
	t.Parallel()
	const (
		issueTopic     = "notifications.dispatch.issue.T-1.comment.created"
		mentionedTopic = "notifications.agent.mentioned"
		otherTopic     = "notifications.agent.someone-else"
		eventKey       = "dispatch-106"
	)
	for _, tc := range []struct {
		name      string
		commentID string
		viaRoute  bool
		seed      func(t *testing.T, database *store.Store, commentID string)
		stored    func(t *testing.T, database *store.Store, commentID string)
		wantKey   string
	}{
		{
			name:      "failed under two targets, as the route",
			commentID: "00000000-0000-0000-0004-000000000001",
			viaRoute:  true,
			seed: func(t *testing.T, database *store.Store, commentID string) {
				seedDelivery(t, database, commentID, "session:mentioned", "mentioned", "failed")
				seedDelivery(t, database, commentID, "role:reviewer", "mentioned", "failed")
			},
			wantKey: "agent.mentioned.00000000-0000-0000-0004-000000000001:role:reviewer:steer",
		},
		{
			name:      "failed under two targets, as the claimant route",
			commentID: "00000000-0000-0000-0004-000000000002",
			seed: func(t *testing.T, database *store.Store, commentID string) {
				seedDelivery(t, database, commentID, "session:mentioned", "mentioned", "failed")
				seedDelivery(t, database, commentID, "role:reviewer", "mentioned", "failed")
			},
			wantKey: "agent.mentioned.00000000-0000-0000-0004-000000000002:role:reviewer:steer",
		},
		{
			name:      "two failed attempts of one target in two modes",
			commentID: "00000000-0000-0000-0004-000000000003",
			seed: func(t *testing.T, database *store.Store, commentID string) {
				seedDelivery(t, database, commentID, "session:mentioned", "mentioned", "failed")
				seedDelivery(t, database, commentID, "session:mentioned", "mentioned", "failed")
				if _, err := database.Pool.Exec(context.Background(), `
					update comment_deliveries set delivery = 'btw' where comment_id = $1 and attempt = 2
				`, commentID); err != nil {
					t.Fatalf("retry the mention in another mode: %v", err)
				}
			},
			wantKey: "agent.mentioned.00000000-0000-0000-0004-000000000003:session:mentioned:steer:2",
		},
		{
			name:      "a failed attempt 2 that an older build keyed as the first",
			commentID: "00000000-0000-0000-0004-000000000004",
			seed: func(t *testing.T, database *store.Store, commentID string) {
				seedDelivery(t, database, commentID, "session:mentioned", "mentioned", "failed")
				seedDelivery(t, database, commentID, "session:mentioned", "mentioned", "failed")
			},
			stored: func(t *testing.T, database *store.Store, commentID string) {
				laterExec(t, database, "the key an older build gave each attempt", `
					update delivery_intents set dedupe_id = $2 where post_id = $1
				`, commentID, model.CommentMentionIdempotencyKey(commentID, "session:mentioned", "steer", 1))
			},
			wantKey: "agent.mentioned.00000000-0000-0000-0004-000000000004:session:mentioned:steer",
		},
		{
			// The message that the later release carried may have reached the session under that key,
			// with the text before the edit that mentions the role.
			name:      "a failed attempt that the later release keyed as the message it carried",
			commentID: "00000000-0000-0000-0004-000000000005",
			seed: func(t *testing.T, database *store.Store, commentID string) {
				seedDelivery(t, database, commentID, "role:reviewer", "mentioned", "failed")
			},
			stored: func(t *testing.T, database *store.Store, commentID string) {
				laterExec(t, database, "the key the later release gave the attempt", `
					update delivery_intents set dedupe_id = $2 where post_id = $1
				`, commentID, model.MessageIdempotencyKey(commentID, "steer"))
			},
			wantKey: "agent.mentioned.00000000-0000-0000-0004-000000000005:role:reviewer:steer",
		},
		{
			// Neither the sweep nor the adoption takes the first attempt any more, so nothing settles it.
			name:      "an older build's attempt past the window, beside another session's failed Retry",
			commentID: "00000000-0000-0000-0004-000000000006",
			seed: func(t *testing.T, database *store.Store, commentID string) {
				seedDelivery(t, database, commentID, "role:reviewer", "mentioned", "pending")
				seedDelivery(t, database, commentID, "role:reviewer", "new-holder", "failed")
			},
			stored: func(t *testing.T, database *store.Store, commentID string) {
				laterExec(t, database, "the age of the older build's attempt", `
					update comment_deliveries set created_at = now() - interval '73 hours', claimed_at = now() - interval '73 hours'
					where comment_id = $1 and attempt = 1
				`, commentID)
				laterExec(t, database, "the intent that build did not write", `
					delete from delivery_intents where post_id = $1 and attempt = 1
				`, commentID)
			},
			wantKey: eventKey,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := poolguard.WithTransactionTracking(context.Background())
			database := storetest.Open(t)
			seedIssue(t, database, "T-1", nil)
			tc.seed(t, database, tc.commentID)
			payload := map[string]any{
				"id": tc.commentID,
				"mentions": append(mentionsOf("mentioned"), map[string]any{
					"target": "role:reviewer", "delivery": "steer", "session_id": "mentioned",
				}),
			}
			route, claimant := "session:someone-else", "mentioned"
			if tc.viaRoute {
				route, claimant = "session:mentioned", "someone-else"
				payload["suppress_route"] = true
				payload["suppressed_route"] = "session:mentioned"
				payload["suppressed_route_session_id"] = "mentioned"
			}
			event := model.Event{
				ID: 106, IssueKey: new("T-1"), Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "alice"},
				Payload: payload, Notify: true, CreatedAt: fixtureTime,
			}
			seedIntents(t, database, event, tc.commentID)
			if tc.stored != nil {
				tc.stored(t, database, tc.commentID)
			}
			publisher := &recordingPublisher{}
			deps := Deps{Store: database, Publisher: publisher, Broker: events.NewBroker()}
			if err := publish(ctx, deps, event, "", routing{route: &route, claimant: claimant}, map[string]struct{}{}); err != nil {
				t.Fatalf("publish the comment: %v", err)
			}
			keys := map[string]string{}
			for _, item := range publisher.all() {
				if item.EventID != eventKey {
					t.Errorf("%s: event_id = %q, want the event's own %q", item.Topic, item.EventID, eventKey)
				}
				if err := item.Validate(); err != nil {
					t.Errorf("%s: envelope invalid: %v", item.Topic, err)
				}
				if !contracts.DedupeKeyNamesTheUpstreamEvent(item) {
					t.Errorf("%s: dedupe key %q is not one a host claims", item.Topic, item.DedupeKey)
				}
				keys[item.Topic] = item.DedupeKey
			}
			want := map[string]string{issueTopic: eventKey, otherTopic: eventKey, mentionedTopic: tc.wantKey}
			if !reflect.DeepEqual(keys, want) {
				t.Fatalf("dedupe keys by topic = %#v, want %#v", keys, want)
			}
		})
	}
}

func TestCommentEnvelopeCorrelatesRepliesUnlessTheyReplyToAnAsk(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		event   model.Event
		wantRef string
	}{
		{
			name: "plain comment reply",
			event: model.Event{
				ID: 1, IssueKey: new("T-1"), Type: "comment.answered", CreatedAt: fixtureTime,
				Payload: map[string]any{"reply_to": "00000000-0000-0000-0000-000000000010"},
			},
			wantRef: "00000000-0000-0000-0000-000000000010",
		},
		{
			name: "ask reply wins over comment parent",
			event: model.Event{
				ID: 2, IssueKey: new("T-1"), Type: "comment.created", CreatedAt: fixtureTime,
				Payload: map[string]any{
					"reply_to": "00000000-0000-0000-0000-000000000010", "ask_id": "00000000-0000-0000-0000-000000000020",
				},
			},
			wantRef: "00000000-0000-0000-0000-000000000020",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			item, err := envelope(tc.event, "", nil)
			if err != nil {
				t.Fatalf("create comment envelope: %v", err)
			}
			if item.InReplyTo != tc.wantRef {
				t.Fatalf("comment envelope InReplyTo = %q, want %q", item.InReplyTo, tc.wantRef)
			}
			if err := item.Validate(); err != nil {
				t.Fatalf("comment envelope validation: %v", err)
			}
		})
	}
}
