//go:build natslive

package presence_test

import (
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
)

func TestANewerProcessThatIsListedAndCannotBeReadIsListedAgainFirst(t *testing.T) {
	const own, newer, newest = "01942a53-6b1e-7c3d-8e5f-0123456789ab", "01942a53-6b1f-7c3d-8e5f-0123456789ab", "01942a53-6b20-7c3d-8e5f-0123456789ab"
	keys := make([]string, 3)
	for i, id := range []string{own, newer, newest} {
		var err error
		keys[i], err = native.PresenceKey("ses_a", id)
		require.NoError(t, err)
	}
	all := infoPage(3, 0, subjectsPerPage, "n1", keys...)
	reads := func(t *testing.T, again string) (string, error) {
		s := startStandIn(t)
		s.unreadable = []string{"$KV." + native.PresenceBucket + "." + keys[2]}
		s.serve(t, all, again)
		return presence.NewerProcess(testnats.Context(t), s.client, "ses_a", own, time.Now().Add(-time.Minute))
	}
	t.Run("one that is still listed is no word that none runs", func(t *testing.T) {
		id, err := reads(t, all)
		var outage *presence.Outage
		require.ErrorAs(t, err, &outage, "the read answered %q", id)
		require.ErrorIs(t, err, natsgo.ErrMsgNotFound)
		require.ErrorContains(t, err, keys[2])
	})
	t.Run("one that has expired between the two reads counts no more", func(t *testing.T) {
		id, err := reads(t, infoPage(2, 0, subjectsPerPage, "n1", keys[:2]...))
		require.NoError(t, err)
		require.Equal(t, newer, id)
	})
}
