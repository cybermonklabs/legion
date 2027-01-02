package outbox

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func chooseThread(t *testing.T, database *store.Store, root, session string, follows bool) {
	t.Helper()
	storetest.FollowThreads(t, database, storetest.ThreadFollow{Root: root, Session: session, Follows: follows})
}

func linkFollow(t *testing.T, database *store.Store, ask, session string, follows bool) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ('ask', $1, 'followed_by', 'session', $2, clock_timestamp(), '{"kind":"session","id":"x"}', 0, $3)
	`, ask, session, follows); err != nil {
		t.Fatalf("link %s's follow of ask %s: %v", session, ask, err)
	}
}

func TestASessionThatLeftAThreadIsLeftOutOfItsReplies(t *testing.T) {
	t.Parallel()
	alice := model.Actor{Kind: "user", ID: "alice"}
	claimant := model.Actor{Kind: "session", ID: "session-claimant"}
	writer := model.Actor{Kind: "session", ID: "session-writer"}
	rooter := model.Actor{Kind: "session", ID: "session-rooter"}
	leaver := model.Actor{Kind: "session", ID: "session-leaver"}
	stayer := model.Actor{Kind: "session", ID: "session-stayer"}
	for _, tc := range []struct {
		name    string
		arrange func(t *testing.T, database *store.Store, broker *events.Broker) []recipientCheck
	}{
		{
			name: "a person's reply, its edit and its delete reach the session that stayed and not the one that left",
			arrange: func(t *testing.T, database *store.Store, broker *events.Broker) []recipientCheck {
				root := seedThreadComment(t, database, "T-1", "", alice, nil)
				seedThreadComment(t, database, "T-1", "", leaver, &root)
				seedThreadComment(t, database, "T-1", "", stayer, &root)
				chooseThread(t, database, root, leaver.ID, false)
				reply := seedThreadComment(t, database, "T-1", "", alice, &root)
				created := appendCommentEvent(t, database, broker, "comment.created", alice, model.Comment{ID: reply, ReplyTo: &root})
				edited := appendCommentEvent(t, database, broker, "comment.edited", alice, model.Comment{ID: reply, ReplyTo: &root})
				deleted := appendCommentEvent(t, database, broker, "comment.deleted", alice, model.Comment{ID: reply, ReplyTo: &root})
				return []recipientCheck{
					{event: created, want: []string{stayer.ID}},
					{event: edited, want: []string{stayer.ID}},
					{event: deleted, want: []string{stayer.ID}},
				}
			},
		},
		{
			name: "a session that left the thread its document credits it for is left out on an unclaimed issue",
			arrange: func(t *testing.T, database *store.Store, broker *events.Broker) []recipientCheck {
				spec := seedDocument(t, database, new("T-1"), "spec", writer, []model.Actor{writer, stayer})
				root := seedThreadComment(t, database, "T-1", spec, alice, nil)
				chooseThread(t, database, root, writer.ID, false)
				reply := seedThreadComment(t, database, "T-1", "", alice, &root)
				created := appendCommentEvent(t, database, broker, "comment.created", alice, model.Comment{ID: reply, ReplyTo: &root})
				return []recipientCheck{{event: created, want: []string{stayer.ID}}}
			},
		},
		{
			name: "a session that left the thread and wrote in it after rejoins it",
			arrange: func(t *testing.T, database *store.Store, broker *events.Broker) []recipientCheck {
				root := seedThreadComment(t, database, "T-1", "", alice, nil)
				seedThreadComment(t, database, "T-1", "", leaver, &root)
				chooseThread(t, database, root, leaver.ID, false)
				seedThreadComment(t, database, "T-1", "", leaver, &root)
				reply := seedThreadComment(t, database, "T-1", "", alice, &root)
				created := appendCommentEvent(t, database, broker, "comment.created", alice, model.Comment{ID: reply, ReplyTo: &root})
				return []recipientCheck{{event: created, want: []string{leaver.ID}}}
			},
		},
		{
			name: "a session that follows a thread it never wrote in hears its replies after the sessions that wrote there, whatever the claim",
			arrange: func(t *testing.T, database *store.Store, broker *events.Broker) []recipientCheck {
				claimIssue(t, database, "T-1", claimant)
				root := seedThreadComment(t, database, "T-1", "", alice, nil)
				chooseThread(t, database, root, leaver.ID, true)
				seedThreadComment(t, database, "T-1", "", stayer, &root)
				reply := seedThreadComment(t, database, "T-1", "", alice, &root)
				created := appendCommentEvent(t, database, broker, "comment.created", alice, model.Comment{ID: reply, ReplyTo: &root})
				return []recipientCheck{{event: created, want: []string{claimant.ID, stayer.ID, leaver.ID}}}
			},
		},
		{
			name: "a reply that mentions a session that left the thread is left to the mention once it delivered, and published to when it failed",
			arrange: func(t *testing.T, database *store.Store, broker *events.Broker) []recipientCheck {
				root := seedThreadComment(t, database, "T-1", "", alice, nil)
				seedThreadComment(t, database, "T-1", "", leaver, &root)
				seedThreadComment(t, database, "T-1", "", rooter, &root)
				chooseThread(t, database, root, leaver.ID, false)
				chooseThread(t, database, root, rooter.ID, false)
				sent := seedThreadComment(t, database, "T-1", "", alice, &root)
				seedMentionDelivery(t, database, sent, leaver.ID, "sent")
				failed := seedThreadComment(t, database, "T-1", "", alice, &root)
				seedMentionDelivery(t, database, failed, rooter.ID, "failed")
				delivered := appendCommentEvent(t, database, broker, "comment.created", alice, model.Comment{ID: sent, ReplyTo: &root}, leaver.ID)
				missed := appendCommentEvent(t, database, broker, "comment.created", alice, model.Comment{ID: failed, ReplyTo: &root}, rooter.ID)
				seedIntents(t, database, delivered, sent)
				seedIntents(t, database, missed, failed)
				return []recipientCheck{
					{event: delivered, want: nil},
					{event: missed, want: []string{rooter.ID}},
				}
			},
		},
		{
			name: "a resolution and a reopening skip a root author that left the thread",
			arrange: func(t *testing.T, database *store.Store, broker *events.Broker) []recipientCheck {
				root := seedThreadComment(t, database, "T-1", "", rooter, nil)
				otherRoot := seedThreadComment(t, database, "T-1", "", stayer, nil)
				chooseThread(t, database, root, rooter.ID, false)
				resolved := appendCommentEvent(t, database, broker, "comment.resolved", alice, model.Comment{ID: root})
				reopened := appendCommentEvent(t, database, broker, "comment.reopened", alice, model.Comment{ID: root})
				control := appendCommentEvent(t, database, broker, "comment.reopened", alice, model.Comment{ID: otherRoot})
				return []recipientCheck{
					{event: resolved, want: nil},
					{event: reopened, want: nil},
					{event: control, want: []string{stayer.ID}},
				}
			},
		},
		{
			name: "a writer of the issue's spec that left the thread is left out of its replies on an unclaimed, unrouted issue",
			arrange: func(t *testing.T, database *store.Store, broker *events.Broker) []recipientCheck {
				spec := seedDocument(t, database, new("T-1"), "spec", writer, []model.Actor{writer, stayer})
				makePrimary(t, database, spec)
				root := seedThreadComment(t, database, "T-1", "", alice, nil)
				chooseThread(t, database, root, writer.ID, false)
				reply := seedThreadComment(t, database, "T-1", "", alice, &root)
				created := appendCommentEvent(t, database, broker, "comment.created", alice, model.Comment{ID: reply, ReplyTo: &root})
				edited := appendCommentEvent(t, database, broker, "comment.edited", alice, model.Comment{ID: reply, ReplyTo: &root})
				otherRoot := seedThreadComment(t, database, "T-1", "", alice, nil)
				control := appendCommentEvent(t, database, broker, "comment.created", alice, model.Comment{ID: otherRoot})
				return []recipientCheck{
					{event: created, want: []string{stayer.ID}},
					{event: edited, want: []string{stayer.ID}},
					{event: control, want: []string{writer.ID, stayer.ID}},
				}
			},
		},
		{
			name: "an edit and a delete of a thread's first comment skip a credit of its document that left the thread",
			arrange: func(t *testing.T, database *store.Store, broker *events.Broker) []recipientCheck {
				notes := seedDocument(t, database, new("T-1"), "notes", writer, []model.Actor{writer, stayer})
				root := seedThreadComment(t, database, "T-1", notes, alice, nil)
				chooseThread(t, database, root, writer.ID, false)
				anchored := model.Comment{ID: root, Anchor: &model.Anchor{ArtifactID: notes}}
				edited := appendCommentEvent(t, database, broker, "comment.edited", alice, anchored)
				deleted := appendCommentEvent(t, database, broker, "comment.deleted", alice, anchored)
				return []recipientCheck{
					{event: edited, want: []string{stayer.ID}},
					{event: deleted, want: []string{stayer.ID}},
				}
			},
		},
		{
			name: "a leave made at the very instant of the session's newest comment in the thread stands",
			arrange: func(t *testing.T, database *store.Store, broker *events.Broker) []recipientCheck {
				root := seedThreadComment(t, database, "T-1", "", alice, nil)
				own := seedThreadComment(t, database, "T-1", "", leaver, &root)
				seedThreadComment(t, database, "T-1", "", stayer, &root)
				var written time.Time
				if err := database.Pool.QueryRow(context.Background(), `select created_at from comments where id = $1`, own).Scan(&written); err != nil {
					t.Fatalf("read the instant of the session's comment: %v", err)
				}
				storetest.FollowThreads(t, database, storetest.ThreadFollow{Root: root, Session: leaver.ID, Since: written})
				reply := seedThreadComment(t, database, "T-1", "", alice, &root)
				created := appendCommentEvent(t, database, broker, "comment.created", alice, model.Comment{ID: reply, ReplyTo: &root})
				return []recipientCheck{{event: created, want: []string{stayer.ID}}}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			broker := events.NewBroker()
			seedIssue(t, database, "T-1", nil)
			checkSessionRecipients(t, database, tc.arrange(t, database, broker))
		})
	}
}

// A writer of the issue's spec hears of a question while its newest link does not leave it, whether the recipients
// are chosen at the publish or were recorded at the commit. The same holds for the resolution of its own comment there.
func TestASessionThatLeftAQuestionIsLeftOutOfItsComments(t *testing.T) {
	t.Parallel()
	alice := model.Actor{Kind: "user", ID: "alice"}
	writer := model.Actor{Kind: "session", ID: "session-writer"}
	stayer := model.Actor{Kind: "session", ID: "session-stayer"}
	for name, recorded := range map[string]bool{"chosen at the publish": false, "recorded at the commit": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			broker := events.NewBroker()
			if !recorded {
				broker.LeaveRecipients()
			}
			seedIssue(t, database, "T-1", nil)
			makePrimary(t, database, seedDocument(t, database, new("T-1"), "spec", writer, []model.Actor{writer, stayer}))
			left, again, other := seedAsk(t, database, "T-1", alice, "Ship it?"), seedAsk(t, database, "T-1", alice, "Ship it when?"), seedAsk(t, database, "T-1", alice, "Ship it where?")
			for _, link := range []struct {
				ask     string
				follows bool
			}{{left, true}, {left, false}, {again, false}, {again, true}} {
				linkFollow(t, database, link.ask, writer.ID, link.follows)
			}
			var checks []recipientCheck
			for _, eventType := range []string{"comment.created", "comment.edited", "comment.deleted"} {
				for ask, want := range map[string][]string{left: {stayer.ID}, again: {writer.ID, stayer.ID}, other: {writer.ID, stayer.ID}} {
					checks = append(checks, recipientCheck{event: appendCommentEvent(t, database, broker, eventType, alice, model.Comment{ID: uuid.NewString(), AskID: &ask}), want: want})
				}
			}
			for ask, want := range map[string][]string{left: nil, again: {writer.ID}, other: {writer.ID}} {
				own := seedAskComment(t, database, "T-1", ask, writer)
				checks = append(checks, recipientCheck{event: appendCommentEvent(t, database, broker, "comment.resolved", alice, model.Comment{ID: own, AskID: &ask}), want: want})
			}
			checkSessionRecipients(t, database, checks)
		})
	}
}

func checkFollowersSay(t *testing.T, arrange func(t *testing.T, database *store.Store, broker *events.Broker), want map[string]bool) {
	t.Helper()
	for name, marked := range map[string]bool{"marked": true, "with no mark": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			broker := events.NewBroker()
			if !marked {
				broker.LeaveRecipients()
			}
			arrange(t, database, broker)
			publisher := &recordingPublisher{}
			deps := Deps{Store: database, Publisher: publisher, Broker: events.NewBroker()}
			if _, err := scanBatch(context.Background(), deps, unfenced{}, holding(t, deps).instance); err != nil {
				t.Fatalf("scan batch: %v", err)
			}
			says := map[string]bool{}
			for _, item := range publisher.all() {
				says[item.Topic] = strings.Contains(item.Payload, `"follows_thread":true`)
			}
			for session, follows := range want {
				if got, sent := says[contracts.LegacyAgentSubject(session)]; !sent || got != follows {
					t.Errorf("the copy to %s: sent=%t follows_thread=%t, want sent with %t", session, sent, got, follows)
				}
			}
		})
	}
}

// The copy a failed mention keeps for a session that left the thread is not sent because the
// session follows it, so it does not say so; a follower's copy of the same reply does.
func TestACopyKeptForAFailedMentionOfASessionThatLeftDoesNotSayItFollowsTheThread(t *testing.T) {
	t.Parallel()
	alice := model.Actor{Kind: "user", ID: "alice"}
	leaver := model.Actor{Kind: "session", ID: "session-leaver"}
	stayer := model.Actor{Kind: "session", ID: "session-stayer"}
	for _, eventType := range []string{"comment.created", "comment.edited"} {
		t.Run(eventType, func(t *testing.T) {
			t.Parallel()
			checkFollowersSay(t, func(t *testing.T, database *store.Store, broker *events.Broker) {
				seedIssue(t, database, "T-1", nil)
				root := seedThreadComment(t, database, "T-1", "", alice, nil)
				seedThreadComment(t, database, "T-1", "", leaver, &root)
				seedThreadComment(t, database, "T-1", "", stayer, &root)
				chooseThread(t, database, root, leaver.ID, false)
				reply := seedThreadComment(t, database, "T-1", "", alice, &root)
				seedMentionDelivery(t, database, reply, leaver.ID, "failed")
				event := appendCommentEvent(t, database, broker, eventType, alice, model.Comment{ID: reply, ReplyTo: &root}, leaver.ID)
				if eventType == "comment.created" {
					seedIntents(t, database, event, reply)
				}
			}, map[string]bool{leaver.ID: false, stayer.ID: true})
		})
	}
}

func TestAFollowersCopySaysSoUnlessTheRouteOrTheClaimSendsIt(t *testing.T) {
	t.Parallel()
	alice := model.Actor{Kind: "user", ID: "alice"}
	routed := model.Actor{Kind: "session", ID: "session-routed"}
	claimant := model.Actor{Kind: "session", ID: "session-claimant"}
	follower := model.Actor{Kind: "session", ID: "session-follower"}
	for _, eventType := range []string{"comment.created", "comment.edited", "comment.deleted"} {
		t.Run(eventType, func(t *testing.T) {
			t.Parallel()
			checkFollowersSay(t, func(t *testing.T, database *store.Store, broker *events.Broker) {
				seedIssue(t, database, "T-1", new("session:"+routed.ID))
				claimIssue(t, database, "T-1", claimant)
				root := seedThreadComment(t, database, "T-1", "", alice, nil)
				for _, writer := range []model.Actor{routed, claimant, follower} {
					seedThreadComment(t, database, "T-1", "", writer, &root)
				}
				reply := seedThreadComment(t, database, "T-1", "", alice, &root)
				appendCommentEvent(t, database, broker, eventType, alice, model.Comment{ID: reply, ReplyTo: &root})
			}, map[string]bool{routed.ID: false, claimant.ID: false, follower.ID: true})
		})
	}
}

func TestAFollowersCopySaysSoWhereTheSpecCreditsTheSessionToo(t *testing.T) {
	t.Parallel()
	alice := model.Actor{Kind: "user", ID: "alice"}
	creditedFollower := model.Actor{Kind: "session", ID: "session-credited-follower"}
	credited := model.Actor{Kind: "session", ID: "session-credited"}
	for _, eventType := range []string{"comment.created", "comment.edited", "comment.deleted"} {
		t.Run(eventType, func(t *testing.T) {
			t.Parallel()
			checkFollowersSay(t, func(t *testing.T, database *store.Store, broker *events.Broker) {
				seedIssue(t, database, "T-1", nil)
				seedSpec(t, database, "T-1", credited, []model.Actor{creditedFollower})
				root := seedThreadComment(t, database, "T-1", "", alice, nil)
				seedThreadComment(t, database, "T-1", "", creditedFollower, &root)
				reply := seedThreadComment(t, database, "T-1", "", alice, &root)
				appendCommentEvent(t, database, broker, eventType, alice, model.Comment{ID: reply, ReplyTo: &root})
			}, map[string]bool{creditedFollower.ID: true, credited.ID: false})
		})
	}
}
