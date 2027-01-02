//go:build natslive

package presence_test

import (
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/presence"
)

func TestANewerProcessThatIsListedAndCannotBeReadIsNoWordThatNoneRuns(t *testing.T) {
	const own, newer = "01942a53-6b1e-7c3d-8e5f-0123456789ab", "01942a53-6b1f-7c3d-8e5f-0123456789ab"
	s := startStandIn(t)
	ownKey, err := native.PresenceKey("ses_a", own)
	require.NoError(t, err)
	newerKey, err := native.PresenceKey("ses_a", newer)
	require.NoError(t, err)
	s.unreadable = []string{"$KV." + native.PresenceBucket + "." + newerKey}
	s.serve(t, infoPage(2, 0, subjectsPerPage, "n1", ownKey, newerKey))
	id, err := presence.NewerProcess(testnats.Context(t), s.client, "ses_a", own, time.Now().Add(-time.Minute))
	var outage *presence.Outage
	require.ErrorAs(t, err, &outage, "the read answered %q", id)
	require.ErrorIs(t, err, natsgo.ErrMsgNotFound)
	require.ErrorContains(t, err, newerKey)
}
