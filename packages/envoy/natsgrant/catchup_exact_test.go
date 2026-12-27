package natsgrant_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
)

// The storage kind's grant holds the calls that catch-up's storage account may import and no other:
// the leader reads of eight streams, the calls on its two durables and on its readers of
// ENVOY_MAILBOXES, the writes of catch-up's own records and the read of fan-out's readiness key.
func TestCatchupStoreIsExactly(t *testing.T) {
	t.Parallel()
	require.Equal(t, natsgrant.Permissions{
		Publish: []string{
			"envoy.catchup-queue.v1.session.*.*",
			"$KV.envoy_context_records.>",
			"$KV.envoy_sender_budget.*",
			"$KV.envoy_session_positions.p.*",
			"notifications.envoy.deadletter.*.*",
			"notifications.envoy.notice.>",
			"notifications.envoy.control.catchup.witness",
			"notifications.envoy.control.catchup.visibility",
			"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS",
			"$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS",
			"$JS.API.STREAM.INFO.ENVOY_MAILBOXES",
			"$JS.API.STREAM.MSG.GET.ENVOY_MAILBOXES",
			"$JS.API.STREAM.INFO.ENVOY_CONTROL",
			"$JS.API.STREAM.MSG.GET.ENVOY_CONTROL",
			"$JS.API.STREAM.INFO.KV_envoy_context_records",
			"$JS.API.STREAM.MSG.GET.KV_envoy_context_records",
			"$JS.API.STREAM.INFO.ENVOY_CATCHUP_REQUESTS",
			"$JS.API.STREAM.MSG.GET.ENVOY_CATCHUP_REQUESTS",
			"$JS.API.STREAM.INFO.KV_envoy_transfers",
			"$JS.API.STREAM.MSG.GET.KV_envoy_transfers",
			"$JS.API.STREAM.INFO.KV_envoy_session_positions",
			"$JS.API.STREAM.MSG.GET.KV_envoy_session_positions",
			"$JS.API.STREAM.INFO.KV_envoy_sender_budget",
			"$JS.API.STREAM.MSG.GET.KV_envoy_sender_budget",
			"$JS.API.CONSUMER.INFO.ENVOY_CATCHUP_REQUESTS.envoy-catchup",
			"$JS.API.CONSUMER.MSG.NEXT.ENVOY_CATCHUP_REQUESTS.envoy-catchup",
			"$JS.ACK.ENVOY_CATCHUP_REQUESTS.envoy-catchup.*.*.*.*.*",
			"$JS.ACK.*.*.ENVOY_CATCHUP_REQUESTS.envoy-catchup.*.*.*.*.>",
			"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.catchup-retirements",
			"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.catchup-retirements",
			"$JS.ACK.ENVOY_NOTIFICATIONS.catchup-retirements.*.*.*.*.*",
			"$JS.ACK.*.*.ENVOY_NOTIFICATIONS.catchup-retirements.*.*.*.*.>",
			"$JS.API.CONSUMER.CREATE.ENVOY_MAILBOXES.*",
			"$JS.API.CONSUMER.CREATE.ENVOY_MAILBOXES.*.>",
			"$JS.API.CONSUMER.MSG.NEXT.ENVOY_MAILBOXES.*",
			"$JS.API.CONSUMER.DELETE.ENVOY_MAILBOXES.*",
			"$JS.API.DIRECT.GET.KV_envoy_fanout.$KV.envoy_fanout.readiness",
		},
		Subscribe: []string{"_INBOX.>"},
	}, natsgrant.CatchupStore(), "CatchupStore()")
}

// The answering kind's grant publishes its replies, its frames, its replicas' ping, the read of its
// own user and its request to the role service, denies each store account's reply prefix, and
// subscribes the requests catch-up answers and its own replies, and holds no other subject.
func TestCatchupAnswerIsExactly(t *testing.T) {
	t.Parallel()
	grant, err := natsgrant.CatchupAnswer("catchup-grant")
	require.NoError(t, err)
	require.Equal(t, natsgrant.Permissions{
		Publish: []string{
			"_R_.>",
			"_INBOX_envoy.>",
			"envoy.live.session.>",
			"$SRV.PING.envoy-catchup",
			"$SYS.REQ.USER.INFO",
			"envoy.roles.v1.successors.catchup.catchup-grant",
		},
		PublishDeny: []string{
			"_INBOX_envoy.*.*.notifications.>",
			"_INBOX_envoy.*.*.mailboxes.>",
			"_INBOX_envoy.*.*.legacy.>",
			"_INBOX_envoy.*.*.roleclaims.>",
			"_INBOX_envoy.*.*.cistate.>",
			"_INBOX_envoy.*.*.roleleases.>",
			"_INBOX_envoy.*.*.rolesuccession.>",
			"_INBOX_envoy.*.*.presence.>",
			"_INBOX_envoy.*.*.redelivery.>",
			"_INBOX_envoy.*.*.store.>",
		},
		Subscribe: []string{
			"envoy.catchup.v1.*.session.>",
			"envoy.catchup.v1.read.>",
			"envoy.catchup.v1.read.daemon.*",
			"envoy.catchup.v1.replay.operator.*",
			"envoy.catchup.v1.unfollow.dispatch.*",
			"envoy.catchup.v1.follows.dispatch.*",
			"$SRV.PING.envoy-catchup",
			"$SRV.PING.envoy-catchup.*",
			"_INBOX_envoy.catchup.catchup-grant.>",
		},
	}, grant, "CatchupAnswer()")
}
