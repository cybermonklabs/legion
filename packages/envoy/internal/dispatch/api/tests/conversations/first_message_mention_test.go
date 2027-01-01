//go:build testhooks

package conversations_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/outbox"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/subjectnames/subjectnamestest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/legionclaim"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/roleresolution"
)

// TestAnUnheldRoleMentionWhoseKeepEndsWithNoHolderSettlesFailed holds the architect's conditions 1
// and 3 for a comment's mention of a Legion role of the comment's own issue that no session holds
// and whose project states no answering,
// through the API's own paths: the comment's creation resolves the mention into the kept form
// (keptForIssueRole) and publishes it once on the role's topic for its first holder, as Dispatch's
// delivery of the comment (publishForRole), and the attempt reads queued under the kept copy's
// envelope, naming no session. When that keep ends with no holder, the listener's expiry notice
// settles the attempt failed through the kept delivery's expiry settlement
// (settleKeptDelivery), clearing its envelope, appending the comment.delivery receipt and telling
// of the end in one comment on the issue, so the person who wrote the comment sees it failed and
// can retry it. With the kept form taken away,
// the attempt fails at once with the listener's no-holder answer and nothing is published; with
// the settlement taken away, the attempt stays queued.
func TestAnUnheldRoleMentionWhoseKeepEndsWithNoHolderSettlesFailed(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	client, err := envoybustest.ConnectOwningStream([]string{url}, envoybustest.WithLogger(envoybustest.Logger(t)))
	if err != nil {
		t.Fatalf("connect the bus client: %v", err)
	}
	testcleanup.Add(t, func() { envoybustest.Close(t, client) })
	listener := apitest.NewKeepingListener(t, client)
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	holders := roleresolution.NewBuckets(client, roleresolution.Windows{})
	go func() {
		defer close(stopped)
		outbox.New(outbox.Deps{
			Store: database, Publisher: client, Broker: events.NewBroker(), Listen: database.Pool.Listener,
			RoleClaims: holders, Sessions: holders, KeptLanes: client,
			Intents: api.ServerBackgroundForTest(served).RelayIntent, Undelivered: api.ServerBackgroundForTest(served).Undelivered,
		}).Run(ctx)
	}()
	testcleanup.Add(t, func() {
		cancel()
		<-stopped
	})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A future reviewer", "before")
	role := legionclaim.RoleToken("test", issue.Key, "reviewer")
	comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Review this change.", "mentions": []map[string]any{{"target": "role:" + role}},
	}))

	deliveries := testserver.SettledCommentDeliveries(t, database, comment.ID)
	copies := listener.Copies()
	if len(copies) != 1 {
		t.Fatalf("the listener kept %d copies of the mention, want one; the attempts are %+v", len(copies), deliveries)
	}
	var item contracts.Envelope
	if err := json.Unmarshal(copies[0].Data, &item); err != nil {
		t.Fatalf("decode the kept copy: %v", err)
	}
	post := listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment, ID: comment.ID}
	if item.Topic != subjectnamestest.RoleTopic(role) || item.Source != "dispatch" || item.SourceEventID != envoybustest.DispatchPostEventID(post) {
		t.Fatalf("the kept copy = topic %q, source %q, source event %q; want Dispatch's delivery of comment %s on %s's topic",
			item.Topic, item.Source, item.SourceEventID, comment.ID, role)
	}
	if len(deliveries) != 1 || deliveries[0].State != model.DeliveryStateQueued || deliveries[0].SessionID != nil ||
		deliveries[0].EnvelopeID == nil || *deliveries[0].EnvelopeID != item.EventID || deliveries[0].Error != nil {
		t.Fatalf("deliveries = %+v, want one queued for the role's first holder under the kept copy's envelope %s, naming no session and no error",
			deliveries, item.EventID)
	}

	stored := copies[0]
	if err := client.PublishKeptCopyExpiry(testwait.Context(t), envoybustest.KeptCopyExpiry{
		EventID: item.EventID, SourceEventID: item.SourceEventID, Role: role,
		Attempt:   envoybustest.KeptCopyAttempt(stored.MsgID, item.DedupeKey, role),
		DedupeKey: item.DedupeKey, Sequence: stored.Sequence,
		KeptAt: stored.Time.UnixMilli(), DroppedAt: stored.Time.Add(time.Hour).UnixMilli(),
	}); err != nil {
		t.Fatalf("store the expiry notice of the kept copy: %v", err)
	}
	failure := model.KeptDeliveryExpiredError(false)
	testwait.Until(t, "the outbox to settle the mention's attempt failed at its copy's expiry", func() ([]model.CommentDelivery, bool) {
		settled := testserver.SettledCommentDeliveries(t, database, comment.ID)
		return settled, len(settled) == 1 && settled[0].State == model.DeliveryStateFailed && settled[0].EnvelopeID == nil &&
			settled[0].Error != nil && *settled[0].Error == failure
	})
	var receipts int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from events where type = 'comment.delivery' and payload->>'comment_id' = $1 and payload->>'state' = 'failed'
	`, comment.ID).Scan(&receipts); err != nil {
		t.Fatalf("count the failed attempt's receipts: %v", err)
	}
	if receipts != 1 {
		t.Fatalf("comment %s has %d failed comment.delivery receipts, want the settlement's one", comment.ID, receipts)
	}
	if comments := apitest.UndeliveredComments(t, database); len(comments) != 1 || !strings.Contains(comments[0], role) {
		t.Fatalf("the undelivered comments are %q, want one that names %s", comments, role)
	}
}
