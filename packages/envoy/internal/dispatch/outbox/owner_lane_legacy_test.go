package outbox

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/poolguard"
)

// An abandoned mention's settle beside an earlier build (protocol 0), whose writer holds the
// comment's issue's row from its first statement and takes no owner lock. The settle's owner call
// only tries the row, rolls the settle back and waits for the row holding nothing, inside the
// scan's statement gate (mentionComment.settleAbandoned, store.RetryHeld). While the row is held
// past several session-level tries, every sample of the settle's backend shows the row wait's own
// statement and no transaction older than one try; once the row is let go the settle writes under
// the issue's owner lock in another transaction than the one it waited in, the scan ends with
// nothing failed, and the attempt is settled failed with one receipt. A build that waits for the
// row inside the settle's transaction keeps that transaction open for as long as the row is held.
func TestASettleBesideAnEarlierBuildWaitsForTheIssuesRowOutsideItsTransaction(t *testing.T) {
	// Not parallel: checks storetest.HeldWaitTransactionBound over the 5.5 s HeldWaitSpan.
	ctx := poolguard.WithTransactionTracking(context.Background())
	database := storetest.Open(t)
	publisher := &recordingPublisher{}
	deps := Deps{Store: database, Publisher: publisher, Broker: events.NewBroker()}
	route := "session:s1"
	seedIssue(t, database, "T-1", &route)
	alice := model.Actor{Kind: "user", ID: "alice"}
	commentID := seedComment(t, database, "T-1", alice, "@s1 are you there?", nil)
	mentioning := appendEvent(t, database, deps.Broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
		Payload: model.CommentEventPayload{
			Comment: model.Comment{
				ID: commentID, IssueKey: new("T-1"), Body: "@s1 are you there?", Mentions: mentionOf("s1"),
			},
			SuppressRoute: true, SuppressedRoute: route, SuppressedRouteSessionID: new("s1"),
		},
	})
	seedMentionDelivery(t, database, commentID, "s1", "abandoned")
	registerEarlierBuild(t, database)
	outbox := holding(t, deps)

	held := storetest.HeldOwnerRow(t, database, store.IssueOwner("T-1"), issueRowWait)
	end, samples := storetest.HoldPastTries(t, database, 0, held, func() scanEnd {
		return outbox.scan(ctx, unfenced{})
	})
	samples.RequireOutside(t, issueRowWait)
	if end.failed || end.fenced || end.natsLost {
		t.Fatalf("the scan ended %+v, want it to end with nothing failed", end)
	}
	if publishedAt(t, database, mentioning.ID) == nil {
		t.Fatalf("event %d was not published", mentioning.ID)
	}
	var state string
	var failure *string
	if err := database.Pool.QueryRow(ctx, `select state, error from comment_deliveries where comment_id = $1`, commentID).Scan(&state, &failure); err != nil {
		t.Fatalf("read the attempt: %v", err)
	}
	if state != "failed" || failure == nil || *failure != mentionAbandonedError {
		t.Fatalf("attempt state %q, error %v; want failed with %q", state, failure, mentionAbandonedError)
	}
	var receipts int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from events where type = 'comment.delivery' and payload ->> 'comment_id' = $1
	`, commentID).Scan(&receipts); err != nil {
		t.Fatalf("count the attempt's receipts: %v", err)
	}
	if receipts != 1 {
		t.Fatalf("the settle wrote %d comment.delivery receipts, want one", receipts)
	}
}

// issueRowWait is the row lock a writer of an issue takes beside an earlier build, `for no key
// update`: the statement a wait for that row runs, outside its transaction
// (store.WaitForOwnerRows), or, in a build that waits inside, in its owner call.
const issueRowWait = `select key from issues where key = any($1::text[]) order by key collate "C" for no key update`

// registerEarlierBuild writes a server_processes row as a live process of a build before the owner
// lock protocol writes it, so every owner lock reads an earlier build in the fleet.
func registerEarlierBuild(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into server_processes (instance, signing_keys, heartbeat_at)
		values (gen_random_uuid(), '{fingerprint}', now())`); err != nil {
		t.Fatalf("register a process of an earlier build: %v", err)
	}
}
