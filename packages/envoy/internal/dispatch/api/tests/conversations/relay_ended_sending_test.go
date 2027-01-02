//go:build testhooks

package conversations_test

import (
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestTheRelaySendsNoPendingAttemptWhoseSendingEnded(t *testing.T) {
	t.Parallel()
	listener, sends := apitest.NewMentionListener(t)
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Clock: clocktest.Held()})
	issue := apitest.CreateInteractionIssue(t, handler, "ENDED", "An attempt whose sending ended", "before")
	comment := apitest.PostMentionOfS1(t, handler, issue.Key, "Look at the pool.")
	intent := testserver.IntentOfPost(t, database, comment)
	apitest.SeedExec(t, database, "the end of the sending, which leaves the attempt pending", `
		update comment_deliveries set send_ended_at = now(), send_outcome = 'refused' where comment_id = $1`, comment)
	stored := `select to_jsonb(d)::text from comment_deliveries d where comment_id = $1`
	before := apitest.StoredText(t, database, "the attempt", stored, comment)

	outcome, err := api.ServerBackgroundForTest(served).RelayIntent(t.Context(), intent, nil, model.Fence{})
	if err != nil || outcome != (model.IntentOutcome{Unsent: true}) {
		t.Errorf("the relay answered %+v, %v, want no outcome and no send", outcome, err)
	}
	if sent := sends.Sent(); len(sent) != 0 {
		t.Errorf("the listener was sent %v, want nothing", sent)
	}
	if after := apitest.StoredText(t, database, "the attempt", stored, comment); after != before {
		t.Errorf("the relay left the attempt\n%s\nwant it as it was\n%s", after, before)
	}
}
