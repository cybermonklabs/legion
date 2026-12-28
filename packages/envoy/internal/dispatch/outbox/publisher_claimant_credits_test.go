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

func TestAPersonsCommentOnASessionClaimedIssueObligesTheClaimantAlone(t *testing.T) {
	t.Parallel()
	sami := model.Actor{Kind: "user", ID: "sami"}
	claimant := model.Actor{Kind: "session", ID: "session-claimant"}
	second := model.Actor{Kind: "session", ID: "session-second"}
	for _, tc := range []struct {
		name    string
		arrange func(t *testing.T, database *store.Store, broker *events.Broker) []recipientCheck
	}{
		{
			name: "a person's comment at the head of a thread on another session's document reaches the claimant alone",
			arrange: func(t *testing.T, database *store.Store, broker *events.Broker) []recipientCheck {
				notes := seedDocument(t, database, new("T-1"), "notes", second, []model.Actor{second})
				head := seedThreadComment(t, database, "T-1", notes, sami, nil)
				created := appendCommentEvent(t, database, broker, "comment.created", sami,
					model.Comment{ID: head, Anchor: &model.Anchor{ArtifactID: notes}})
				return []recipientCheck{{event: created, want: []string{claimant.ID}}}
			},
		},
		{
			name: "a person's reply in a thread on another session's document reaches the claimant alone",
			arrange: func(t *testing.T, database *store.Store, broker *events.Broker) []recipientCheck {
				notes := seedDocument(t, database, new("T-1"), "notes", second, []model.Actor{second})
				head := seedThreadComment(t, database, "T-1", notes, sami, nil)
				reply := seedThreadComment(t, database, "T-1", "", sami, &head)
				created := appendCommentEvent(t, database, broker, "comment.created", sami,
					model.Comment{ID: reply, ReplyTo: &head})
				return []recipientCheck{{event: created, want: []string{claimant.ID}}}
			},
		},
		{
			name: "a person's reply reaches the session that wrote in the thread, its document's credit notwithstanding",
			arrange: func(t *testing.T, database *store.Store, broker *events.Broker) []recipientCheck {
				plan := seedDocument(t, database, new("T-1"), "plan", second, []model.Actor{second})
				head := seedThreadComment(t, database, "T-1", plan, second, nil)
				reply := seedThreadComment(t, database, "T-1", "", sami, &head)
				created := appendCommentEvent(t, database, broker, "comment.created", sami,
					model.Comment{ID: reply, ReplyTo: &head})
				return []recipientCheck{{event: created, want: []string{claimant.ID, second.ID}}}
			},
		},
		{
			name: "a person's edit of their comment on another session's document reaches the claimant alone",
			arrange: func(t *testing.T, database *store.Store, broker *events.Broker) []recipientCheck {
				notes := seedDocument(t, database, new("T-1"), "notes", second, []model.Actor{second})
				head := seedThreadComment(t, database, "T-1", notes, sami, nil)
				edited := appendCommentEvent(t, database, broker, "comment.edited", sami,
					model.Comment{ID: head, Anchor: &model.Anchor{ArtifactID: notes}})
				return []recipientCheck{{event: edited, want: []string{claimant.ID}}}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database := storetest.Open(t)
			broker := events.NewBroker()
			seedIssue(t, database, "T-1", nil)
			claimIssue(t, database, "T-1", claimant)
			checkSessionRecipients(t, database, tc.arrange(t, database, broker))
		})
	}
}

func TestARoleMentionPastItsLeaseLeavesTheCreditsOfAClaimedIssuesDocumentOut(t *testing.T) {
	t.Parallel()
	sami := model.Actor{Kind: "user", ID: "sami"}
	claimant := model.Actor{Kind: "session", ID: "session-claimant"}
	second := model.Actor{Kind: "session", ID: "session-second"}
	const unheld = "role:nobody-holds-this-role"

	database, _ := frozenDatabaseClock(t, storetest.Open(t))
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	claimIssue(t, database, "T-1", claimant)
	notes := seedDocument(t, database, new("T-1"), "notes", second, []model.Actor{second})
	head := seedThreadComment(t, database, "T-1", notes, sami, nil)
	seedDelivery(t, database, head, unheld, "", "resumed")
	created := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: sami,
		Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: head, IssueKey: new("T-1"), Author: sami,
			Anchor:   &model.Anchor{ArtifactID: notes},
			Mentions: []model.Mention{{Target: unheld, Delivery: "steer"}},
		}},
	})

	publisher := &recordingPublisher{}
	deps := Deps{Store: database, Publisher: publisher}
	if _, err := scanBatch(context.Background(), deps, unfenced{}, holding(t, deps).instance); err != nil {
		t.Fatalf("scan batch: %v", err)
	}

	owed := agentTopics(readEventRow(t, database, created.ID).destinations)
	rows, err := database.Pool.Query(context.Background(), `
		select destination from comment_fallback_copies where comment_id = $1 and session_id is not null
	`, head)
	if err != nil {
		t.Fatalf("read the rows held for the pass that publishes them: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var destination string
		if err := rows.Scan(&destination); err != nil {
			t.Fatalf("read a held row: %v", err)
		}
		owed = append(owed, destination)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the rows held for the pass that publishes them: %v", err)
	}
	slices.Sort(owed)
	want := []string{contracts.LegacyAgentSubject(claimant.ID)}
	if !slices.Equal(slices.Compact(owed), want) {
		t.Fatalf("the comment is owed to %v, want %v: on an issue a session claims a person's comment obliges the claimant alone, and a role mention nobody holds is no reason to deliver it to the document's credits",
			owed, want)
	}
}
