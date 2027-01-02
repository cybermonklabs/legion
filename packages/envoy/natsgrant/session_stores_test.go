package natsgrant_test

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

func TestNoGrantOfASessionReachesAStore(t *testing.T) {
	t.Parallel()
	session, err := natsgrant.Session("ses_a")
	require.NoError(t, err)
	own, err := native.PresenceKeySubject("ses_a", "a1")
	require.NoError(t, err)
	for name, grant := range map[string]natsgrant.Permissions{
		"Session()":        session,
		"SessionPattern()": natsgrant.SessionPattern(),
		"HeldSession()":    natsgrant.HeldSession(),
	} {
		require.NotEmpty(t, grant.Publish, name)
		require.Empty(t, reachesAStore(grant), "%s publishes on a subject that a store keeps", name)
		grant.Publish = append(slices.Clone(grant.Publish), own)
		require.Equal(t, []string{own}, reachesAStore(grant), "control: %s with a session's own presence", name)
	}
}

func TestNoStoreKeepsAHeartbeat(t *testing.T) {
	t.Parallel()
	require.Empty(t, reachesAStore(natsgrant.Permissions{Publish: []string{natsgrant.CatchupHeartbeats}}), "a store keeps the heartbeats, so its receipt would reach a session as an answer")
}
