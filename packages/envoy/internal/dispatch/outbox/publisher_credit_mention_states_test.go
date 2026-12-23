package outbox

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/session"
)

type creditMentionFixture struct {
	comment       string
	checks        []recipientCheck
	heldRows      []string
	held          *model.Event
	heldReached   []string
	settledFailed bool
}

// TestTheCreditsFilterKeepsACreditExactlyWhereAMentionDecidesItsCopy walks a person's comment on
// an issue a session claims through every state a mention of that comment can be in, one row per
// mentionState, and reads what the batch did with the session the comment's document credits and
// nothing else names. That session is the one the credits filter drops
// (addAuthorRoutes.considerCredit), and it is kept exactly where a mention decides its copy
// (mentionDeliveries.decidesCopyFor, mentionDecidesTheCopy): mentionFailed is the one state that
// leaves the copy to the event, and every other state is a mention's.
//
// Every row is read from what the pass did - the event's published_destinations in order
// (checkSessionRecipients), the comment_fallback_copies rows it wrote, the attempts it settled,
// and the event it held back - and never by asking the filter what it would answer: the filter
// calls decidesCopyFor, so a row that compared the two would pass with the rule wrong in both
// places. One decision has two readings on purpose (leftTo reads mentionHolds.state,
// decidesCopyFor reads mentionHolds.named). The rows that seed mentionFailed with no attempt,
// mentionSending, mentionResending and mentionAbandoned each fail when mentionDecidesTheCopy
// answers that state wrongly, in either reading. The row whose mention settled failed pins
// fallbackKeys, the row a fallback row owns pins held, and the mentionSent row pins only that
// keeping costs nothing, for the reason its own comment gives.
//
// The two readings differ by one fold, unpinnedRoleMentions.resendingUnnamed, which
// TestARoleMentionPastItsLeaseLeavesTheCreditsOfAClaimedIssuesDocumentOut pins. The predicate
// and leftTo differ by one input, mentionDeliveries.held, which leftTo answers before any state
// and the predicate does not read at all; that is a row of its own here.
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
			name: "a credit with no attempt of its own is dropped, mentionFailed deciding no copy",
			arrange: func(t *testing.T, database *store.Store, broker *events.Broker, notes string) creditMentionFixture {
				head := seedThreadComment(t, database, "T-1", notes, sami, nil)
				seedMentionDelivery(t, database, head, other.ID, "sent")
				created := appendCommentEvent(t, database, broker, "comment.created", sami,
					model.Comment{ID: head, Anchor: &model.Anchor{ArtifactID: notes}}, other.ID)
				return creditMentionFixture{
					comment: head,
					checks:  []recipientCheck{{event: created, want: []string{claimant.ID}}},
				}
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
					comment: head,
					checks: []recipientCheck{
						{event: created, want: []string{claimant.ID}},
						{event: edited, want: []string{claimant.ID}},
					},
				}
			},
		},
		{
			name: "a credit whose mention settled failed takes the copy, mentionFailed deciding none of it",
			arrange: func(t *testing.T, database *store.Store, broker *events.Broker, notes string) creditMentionFixture {
				head := seedThreadComment(t, database, "T-1", notes, sami, nil)
				seedMentionDelivery(t, database, head, credit.ID, "failed")
				created := appendCommentEvent(t, database, broker, "comment.created", sami,
					model.Comment{ID: head, Anchor: &model.Anchor{ArtifactID: notes}}, credit.ID)
				return creditMentionFixture{
					comment: head,
					checks:  []recipientCheck{{event: created, want: []string{claimant.ID, credit.ID}}},
				}
			},
		},
		{
			name: "a credit whose mention is being sent is kept and holds its event back, mentionSending deciding the copy",
			arrange: func(t *testing.T, database *store.Store, broker *events.Broker, notes string) creditMentionFixture {
				head := seedThreadComment(t, database, "T-1", notes, sami, nil)
				seedMentionDelivery(t, database, head, credit.ID, "pending")
				created := appendCommentEvent(t, database, broker, "comment.created", sami,
					model.Comment{ID: head, Anchor: &model.Anchor{ArtifactID: notes}}, credit.ID)
				return creditMentionFixture{comment: head, held: &created, heldReached: []string{claimant.ID}}
			},
		},
		{
			name: "a credit whose mention is past its lease is kept as a fallback row, mentionResending deciding the copy",
			arrange: func(t *testing.T, database *store.Store, broker *events.Broker, notes string) creditMentionFixture {
				head := seedThreadComment(t, database, "T-1", notes, sami, nil)
				seedMentionDelivery(t, database, head, credit.ID, "resumed")
				created := appendCommentEvent(t, database, broker, "comment.created", sami,
					model.Comment{ID: head, Anchor: &model.Anchor{ArtifactID: notes}}, credit.ID)
				return creditMentionFixture{
					comment:  head,
					checks:   []recipientCheck{{event: created, want: []string{claimant.ID}}},
					heldRows: []string{contracts.LegacyAgentSubject(credit.ID)},
				}
			},
		},
		{
			name: "a credit the mention reached takes no copy of its own, mentionSent deciding the copy",
			arrange: func(t *testing.T, database *store.Store, broker *events.Broker, notes string) creditMentionFixture {
				head := seedThreadComment(t, database, "T-1", notes, sami, nil)
				seedMentionDelivery(t, database, head, credit.ID, "sent")
				created := appendCommentEvent(t, database, broker, "comment.created", sami,
					model.Comment{ID: head, Anchor: &model.Anchor{ArtifactID: notes}}, credit.ID)
				return creditMentionFixture{
					comment: head,
					checks:  []recipientCheck{{event: created, want: []string{claimant.ID}}},
				}
			},
		},
		{
			name: "a credit whose mention was abandoned takes the copy and has its attempt settled, mentionAbandoned deciding the copy",
			arrange: func(t *testing.T, database *store.Store, broker *events.Broker, notes string) creditMentionFixture {
				head := seedThreadComment(t, database, "T-1", notes, sami, nil)
				seedMentionDelivery(t, database, head, credit.ID, "abandoned")
				created := appendCommentEvent(t, database, broker, "comment.created", sami,
					model.Comment{ID: head, Anchor: &model.Anchor{ArtifactID: notes}}, credit.ID)
				return creditMentionFixture{
					comment:       head,
					checks:        []recipientCheck{{event: created, want: []string{claimant.ID, credit.ID}}},
					settledFailed: true,
				}
			},
		},
		{
			name: "a credit a fallback row already owns takes no copy from the event, the row owning it",
			arrange: func(t *testing.T, database *store.Store, broker *events.Broker, notes string) creditMentionFixture {
				head := seedThreadComment(t, database, "T-1", notes, sami, nil)
				seedMentionDelivery(t, database, head, credit.ID, "failed")
				created := appendCommentEvent(t, database, broker, "comment.created", sami,
					model.Comment{ID: head, Anchor: &model.Anchor{ArtifactID: notes}}, credit.ID)
				if _, err := database.Pool.Exec(context.Background(), `
					insert into comment_fallback_copies (comment_id, destination, event_id, session_id)
					values ($1, $2, $3, $4)
				`, head, contracts.LegacyAgentSubject(credit.ID), created.ID, credit.ID); err != nil {
					t.Fatalf("hold the fallback row that owns the credit's destination: %v", err)
				}
				return creditMentionFixture{
					comment:  head,
					checks:   []recipientCheck{{event: created, want: []string{claimant.ID}}},
					heldRows: []string{contracts.LegacyAgentSubject(credit.ID)},
				}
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
			if got := heldDestinations(t, database, fixture.comment); !slices.Equal(got, fixture.heldRows) {
				t.Fatalf("the comment holds fallback rows for %v, want %v: a copy a mention decides past its lease is kept as a row, and one no mention decides is the event's",
					got, fixture.heldRows)
			}
			if !fixture.settledFailed {
				return
			}
			var pending int
			if err := database.Pool.QueryRow(context.Background(), `
				select count(*) from comment_deliveries where comment_id = $1 and state <> 'failed'
			`, fixture.comment).Scan(&pending); err != nil {
				t.Fatalf("read the comment's attempts: %v", err)
			}
			if pending != 0 {
				t.Fatalf("%d attempt(s) of the comment are not settled failed, want none: the copy's own rule settles an abandoned attempt before it publishes the copy (mentionComment.settleAbandoned), so a session dropped before that rule leaves the attempt pending for ever",
					pending)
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

// TestACreditThisReadResolvedTheRoleMentionToKeepsItsCopy is the other side of
// TestARoleMentionPastItsLeaseLeavesTheCreditsOfAClaimedIssuesDocumentOut, and the arm of
// mentionHolds.named that the key's own attempts cannot answer: on an issue a session claims, a
// session a document credits alone keeps its copy when this very read resolved the comment's
// @role: mention to it (unpinnedRoleMentions.state). The attempt names no session - only a
// sender's own resolution pins one - so that session's own attempts read mentionFailed, and what
// names it here is the role's claim, which this batch resolves
// (resolveUnpinnedRoleMentions).
//
// The mutation it fails on is mentionHolds.named simplified to mentionOutcomes.state: with the
// key's own attempts alone the credits filter drops this session, no row is held for it, and the
// comment the mention was on its way to it with reaches it by neither road should that send fail.
// TestARoleMentionPastItsLeaseLeavesTheCreditsOfAClaimedIssuesDocumentOut fails on the other
// mutation, mentionHolds.state in place of named.
//
// The attempt is past the lease the outbox waits a send out for, so the copy it decides is a
// comment_fallback_copies row rather than a wait of the event's: the pass that publishes those
// rows reads the attempts as they stand then, by when the sender has pinned the session it
// resolved (destinations.leftTo, publishFallbackCopies).
func TestACreditThisReadResolvedTheRoleMentionToKeepsItsCopy(t *testing.T) {
	t.Parallel()
	const role = "held-by-the-session-the-document-credits"
	sami := model.Actor{Kind: "user", ID: "sami"}
	claimant := model.Actor{Kind: "session", ID: "session-claimant"}
	credit := model.Actor{Kind: "session", ID: "ses_credits_the_document_and_holds_the_role"}
	target := "role:" + role

	rig := newRoleRig(t)
	rig.database, _ = frozenDatabaseClock(t, rig.database)
	rig.claim(t, role, credit.ID, session.SessionEntry{SelfSubscribed: true})
	seedIssue(t, rig.database, "T-1", nil)
	claimIssue(t, rig.database, "T-1", claimant)
	notes := seedDocument(t, rig.database, new("T-1"), "notes", credit, []model.Actor{credit})
	head := seedThreadComment(t, rig.database, "T-1", notes, sami, nil)
	seedDelivery(t, rig.database, head, target, "", "resumed")
	created := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: sami,
		Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: head, IssueKey: new("T-1"), Author: sami,
			Anchor:   &model.Anchor{ArtifactID: notes},
			Mentions: []model.Mention{{Target: target, Delivery: "steer"}},
		}},
	})

	deps := rig.publisherOn(&recordingPublisher{})
	if _, err := scanBatch(context.Background(), deps, unfenced{}, holding(t, deps).instance); err != nil {
		t.Fatalf("scan batch: %v", err)
	}

	want := []string{contracts.LegacyAgentSubject(claimant.ID)}
	if got := agentTopics(readEventRow(t, rig.database, created.ID).destinations); !slices.Equal(got, want) {
		t.Fatalf("the comment reached sessions %v, want %v: the claimant hears it on its own topic, and the session the mention is on its way to takes the copy that mention decides, not one of the event's",
			got, want)
	}
	rows := []string{contracts.LegacyAgentSubject(credit.ID)}
	if got := heldDestinations(t, rig.database, head); !slices.Equal(got, rows) {
		t.Fatalf("the comment holds fallback rows for %v, want %v: this read resolved the comment's mention of %s to that session, so its copy is the one that mention decides and is kept for the pass that publishes it",
			got, rows, fmt.Sprintf("@%s", target))
	}
}
