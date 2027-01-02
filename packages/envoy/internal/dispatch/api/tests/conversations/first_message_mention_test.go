//go:build testhooks

package conversations_test

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestAnUnheldRoleMentionWhoseKeepEndsWithNoHolderSettlesFailed(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	client, err := envoybustest.ConnectOwningStream([]string{url}, envoybustest.WithLogger(envoybustest.Logger(t)))
	if err != nil {
		t.Fatalf("connect the bus client: %v", err)
	}
	testcleanup.Add(t, func() { envoybustest.Close(t, client) })
	stand := envoytest.New(t)
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Envoy: stand})
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		outbox.New(outbox.Deps{
			Store: database, Publisher: client, Broker: api.ServerDepsForTest(served).Events, Listen: database.Pool.Listener,
			RoleHolders: stand.Roles(nil), Sessions: stand.Direct(), RoleSender: api.ServerDepsForTest(served).RoleSender, KeptLanes: client,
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
	sent := apitest.ExpireStoredSend(t, client, stand)
	post := listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment, ID: comment.ID}
	if sent.Role != role || sent.Session != "" || sent.Source != "dispatch" || sent.Post != envoybustest.DispatchPostEventID(post) {
		t.Fatalf("Envoy was sent %+v, want Dispatch's delivery of comment %s to %s, which nobody holds", sent, comment.ID, role)
	}
	if len(deliveries) != 1 || deliveries[0].State != model.DeliveryStateQueued || deliveries[0].SessionID != nil ||
		deliveries[0].EnvelopeID == nil || *deliveries[0].EnvelopeID != sent.EventID || deliveries[0].Error != nil {
		t.Fatalf("deliveries = %+v, want one queued for the role's first holder under the kept copy's envelope %s, naming no session and no error",
			deliveries, sent.EventID)
	}

	failure := rolesend.KeptEnd{FinalReason: apitest.StoredSendEnd}.Failure()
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
