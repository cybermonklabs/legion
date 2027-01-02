//go:build testhooks

package conversations_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestTheRelaySendsNoPendingAttemptWhoseSendingEnded(t *testing.T) {
	t.Parallel()
	listener := apitest.NewReadAsBeforeListener(t, map[string]apitest.ReadAsBeforeSession{
		"s-takes": {Title: "takes", Capabilities: []string{"steer"}},
	}, nil)
	rig := testserver.NewIntentRig(t, "ENDED", listener, nil, testserver.TestServerOptions{})
	comment, _ := rig.Mention(t, "Look at the pool.", "session:s-takes")
	intent := testserver.IntentOfPost(t, rig.Database, comment)
	apitest.SeedExec(t, rig.Database, "the end of the sending, which leaves the attempt pending", `
		update comment_deliveries set send_ended_at = now(), send_outcome = 'refused' where comment_id = $1`, comment)
	stored := `select to_jsonb(d)::text from comment_deliveries d where comment_id = $1`
	before := apitest.StoredText(t, rig.Database, "the attempt", stored, comment)
	mark := rig.Listened.Mark()

	outcome, err := api.ServerBackgroundForTest(rig.Served).RelayIntent(t.Context(), intent, nil, model.Fence{})
	if err != nil || outcome != (model.IntentOutcome{Unsent: true}) {
		t.Errorf("the relay answered %+v, %v, want no outcome and no send", outcome, err)
	}
	if requests := rig.Listened.Since(mark); len(requests) != 0 {
		t.Errorf("the relay asked the listener %v, want no request", requests)
	}
	if after := apitest.StoredText(t, rig.Database, "the attempt", stored, comment); after != before {
		t.Errorf("the relay left the attempt\n%s\nwant it as it was\n%s", after, before)
	}
}
