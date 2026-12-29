package outbox

import (
	"context"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

type creditMentionFixture struct {
	checks      []recipientCheck
	held        *model.Event
	heldReached []string
}

func TestTheCreditsFilterKeepsACreditExactlyWhereAMentionDecidesItsCopy(t *testing.T) {
	t.Parallel()
	sami := model.Actor{Kind: "user", ID: "sami"}
	claimant := model.Actor{Kind: "session", ID: "session-claimant"}
	credit := model.Actor{Kind: "session", ID: "session-credit"}
	other := model.Actor{Kind: "session", ID: "session-other"}
	for _, tc := range []struct {
		name    string
		arrange func(t *testing.T, database *store.Store, broker *events.Broker, notes string) creditMentionFixture
	}{
		{
			name: "a credit no mention names is dropped",
			arrange: func(t *testing.T, database *store.Store, broker *events.Broker, notes string) creditMentionFixture {
				head := seedThreadComment(t, database, "T-1", notes, sami, nil)
				seedMentionDelivery(t, database, head, other.ID, "sent")
				created := appendCommentEvent(t, database, broker, "comment.created", sami,
					model.Comment{ID: head, Anchor: &model.Anchor{ArtifactID: notes}}, other.ID)
				seedIntents(t, database, created, head)
				return creditMentionFixture{checks: []recipientCheck{{event: created, want: []string{claimant.ID}}}}
			},
		},
		{
			name: "a credit of a comment that names no mention is dropped by its creation and by its edit",
			arrange: func(t *testing.T, database *store.Store, broker *events.Broker, notes string) creditMentionFixture {
				head := seedThreadComment(t, database, "T-1", notes, sami, nil)
				anchored := model.Comment{ID: head, Anchor: &model.Anchor{ArtifactID: notes}}
				created := appendCommentEvent(t, database, broker, "comment.created", sami, anchored)
				edited := appendCommentEvent(t, database, broker, "comment.edited", sami, anchored)
				return creditMentionFixture{
					checks: []recipientCheck{
						{event: created, want: []string{claimant.ID}},
						{event: edited, want: []string{claimant.ID}},
					},
				}
			},
		},
		{
			name: "a credit whose mention settled failed takes the copy",
			arrange: func(t *testing.T, database *store.Store, broker *events.Broker, notes string) creditMentionFixture {
				head := seedThreadComment(t, database, "T-1", notes, sami, nil)
				seedMentionDelivery(t, database, head, credit.ID, "failed")
				created := appendCommentEvent(t, database, broker, "comment.created", sami,
					model.Comment{ID: head, Anchor: &model.Anchor{ArtifactID: notes}}, credit.ID)
				seedIntents(t, database, created, head)
				return creditMentionFixture{checks: []recipientCheck{{event: created, want: []string{claimant.ID, credit.ID}}}}
			},
		},
		{
			name: "a credit whose mention is being sent is kept and holds its event back",
			arrange: func(t *testing.T, database *store.Store, broker *events.Broker, notes string) creditMentionFixture {
				head := seedThreadComment(t, database, "T-1", notes, sami, nil)
				seedRetriedDelivery(t, database, head, "session:"+credit.ID, credit.ID)
				created := appendCommentEvent(t, database, broker, "comment.created", sami,
					model.Comment{ID: head, Anchor: &model.Anchor{ArtifactID: notes}}, credit.ID)
				seedIntents(t, database, created, head)
				return creditMentionFixture{held: &created, heldReached: []string{claimant.ID}}
			},
		},
		{
			name: "a credit the mention reached takes no copy of its own",
			arrange: func(t *testing.T, database *store.Store, broker *events.Broker, notes string) creditMentionFixture {
				head := seedThreadComment(t, database, "T-1", notes, sami, nil)
				seedMentionDelivery(t, database, head, credit.ID, "sent")
				created := appendCommentEvent(t, database, broker, "comment.created", sami,
					model.Comment{ID: head, Anchor: &model.Anchor{ArtifactID: notes}}, credit.ID)
				seedIntents(t, database, created, head)
				return creditMentionFixture{checks: []recipientCheck{{event: created, want: []string{claimant.ID}}}}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			broker := events.NewBroker()
			seedIssue(t, database, "T-1", nil)
			claimIssue(t, database, "T-1", claimant)
			notes := seedDocument(t, database, new("T-1"), "notes", credit, []model.Actor{credit})
			fixture := tc.arrange(t, database, broker, notes)
			if fixture.held != nil {
				checkEventHeldForItsMention(t, database, *fixture.held, fixture.heldReached)
			} else {
				checkSessionRecipients(t, database, fixture.checks)
			}
		})
	}
}

func checkEventHeldForItsMention(t *testing.T, database *store.Store, event model.Event, reached []string) {
	t.Helper()
	publisher := &recordingPublisher{}
	deps := Deps{Store: database, Publisher: publisher, Broker: events.NewBroker()}
	if _, err := scanBatch(context.Background(), deps, unfenced{}, holding(t, deps).instance); err != nil {
		t.Fatalf("scan batch: %v", err)
	}
	if at := publishedAt(t, database, event.ID); at != nil {
		t.Fatalf("%s event %d was published at %v while the mention of a session the document credits was being sent, want it held: the credit's copy stays in the list and the event waits for that send",
			event.Type, event.ID, at)
	}
	want := make([]string, 0, len(reached))
	for _, sessionID := range reached {
		want = append(want, contracts.LegacyAgentSubject(sessionID))
	}
	destinations, _ := publishedDestinations(t, database, event.ID)
	if got := agentTopics(destinations); !slices.Equal(got, want) {
		t.Fatalf("%s event %d reached sessions %v, want %v (every topic: %v)", event.Type, event.ID, got, want, destinations)
	}
}
