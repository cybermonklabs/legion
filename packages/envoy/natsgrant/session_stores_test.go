package natsgrant_test

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestNoGrantOfASessionReachesAStore(t *testing.T) {
	t.Parallel()
	session, err := natsgrant.Session("ses_a")
	require.NoError(t, err)
	own, err := native.PresenceKeySubject("ses_a", "a1")
	require.NoError(t, err)
	stored := storedByStream(t)
	for name, grant := range map[string]natsgrant.Permissions{
		"Session()":        session,
		"SessionPattern()": natsgrant.SessionPattern(),
		"HeldSession()":    natsgrant.HeldSession(),
	} {
		require.NotEmpty(t, grant.Publish, name)
		require.Empty(t, storedBy(grant, stored), "%s publishes on a subject that a store keeps", name)
		grant.Publish = append(slices.Clone(grant.Publish), own)
		require.Equal(t, []string{own + " is stored by KV_" + native.PresenceBucket}, storedBy(grant, stored), "control: %s with a session's own presence", name)
	}
}

func TestNoStoreKeepsAHeartbeat(t *testing.T) {
	t.Parallel()
	require.Empty(t, storedBy(natsgrant.Permissions{Publish: []string{natsgrant.CatchupHeartbeats}}, storedByStream(t)), "a store keeps the heartbeats, so its receipt would reach a session as an answer")
}
