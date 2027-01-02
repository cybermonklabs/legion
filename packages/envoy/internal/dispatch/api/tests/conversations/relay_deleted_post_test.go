//go:build testhooks

package conversations_test

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAPostDeletedWhileTheRelayResolvesItIsNotSent: a delete that a build before release 1 commits
// while release 1's relay waits on the listener's resolution of a mention, which sets the post's
// deleted_at and leaves the attempt pending under the relay's claim as that build's guarded delete
// leaves it, is read by the claim that records the resolution. That claim takes no attempt, so the
// listener is sent nothing and stores no frame of the post, and the attempt ends failed with the
// deleted post's error. Production change that fails it: the resolution claim taking the attempt
// whatever its post's deletion, and the frame is stored.
func TestAPostDeletedWhileTheRelayResolvesItIsNotSent(t *testing.T) {
	t.Parallel()
	var hold sync.Once
	resolving, resolved := make(chan struct{}), make(chan struct{})
	var sends atomic.Int32
	listener, _ := apitest.NewBroadcastListener(t, `[{"session_id":"s1","title":"S1","capabilities":["btw","steer"],"last_seen":300}]`, func(_ http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodGet && (strings.HasPrefix(r.URL.Path, "/v1/registry/") || r.URL.Path == "/v1/sessions") {
			hold.Do(func() {
				close(resolving)
				<-resolved
			})
		}
		if r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send" {
			sends.Add(1)
		}
		return false
	})
	handler, database, _, s := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
	issue := apitest.CreateInteractionIssue(t, handler, "DEL", "A mention deleted while it resolves", "before")
	comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Look at the pool.", "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	ctx := context.Background()
	var intentID string
	if err := database.Pool.QueryRow(ctx, `select id::text from delivery_intents where post_id = $1`, comment.ID).Scan(&intentID); err != nil {
		t.Fatalf("read the mention's intent: %v", err)
	}
	intent, _, err := conversations.LoadPendingIntentForTest(ctx, database.Pool, intentID)
	if err != nil {
		t.Fatalf("read the pending intent: %v", err)
	}
	relayed := make(chan error, 1)
	go func() {
		_, err := api.ServerBackgroundForTest(s).RelayIntent(ctx, intent, nil, model.Fence{})
		relayed <- err
	}()
	testwait.Until(t, "the relay's resolution of the mention at the listener", func() (struct{}, bool) {
		select {
		case <-resolving:
			return struct{}{}, true
		default:
			return struct{}{}, false
		}
	})
	apitest.SeedExec(t, database, "the guarded base delete of the post", `
		update comments set body = '', deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}' where id = $1`, comment.ID)
	close(resolved)
	if err := <-relayed; err != nil {
		t.Fatalf("relay the mention: %v", err)
	}
	if sent := sends.Load(); sent != 0 {
		t.Errorf("the listener was sent the deleted post %d times, want none", sent)
	}
	var state string
	var failure *string
	if err := database.Pool.QueryRow(ctx, `
		select state, error from comment_deliveries where comment_id = $1 and target = 'session:s1' and attempt = 1
	`, comment.ID).Scan(&state, &failure); err != nil {
		t.Fatalf("read the mention's attempt: %v", err)
	}
	if state != model.DeliveryStateFailed || failure == nil || *failure != conversations.DeletedPostDeliveryErrorForTest {
		t.Errorf("the mention's attempt ended %s with error %v, want failed with %q", state, failure, conversations.DeletedPostDeliveryErrorForTest)
	}
}
