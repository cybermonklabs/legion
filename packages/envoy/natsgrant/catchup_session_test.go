package natsgrant_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

var catchupContext = strings.Repeat("c4", 32)

func catchupSession(t *testing.T) natsgrant.Permissions {
	t.Helper()
	grant, err := natsgrant.CatchupSession("ses_a", catchupContext)
	require.NoError(t, err)
	return grant
}

func TestASessionsCatchupGrantIsExactly(t *testing.T) {
	t.Parallel()
	require.Equal(t, natsgrant.Permissions{
		Publish:   []string{"envoy.catchup.v1.heartbeat.session.ses_a." + catchupContext},
		Subscribe: []string{"_INBOX_envoy.session.ses_a." + catchupContext + ".catchup.>"},
	}, catchupSession(t))
}

func TestASessionsCatchupGrantNamesOneSessionAndOneContext(t *testing.T) {
	t.Parallel()
	for name, caller := range map[string]struct{ sid, ctx string }{
		"a wildcard session":     {"*", catchupContext},
		"a session with a dot":   {"ses.a", catchupContext},
		"a wildcard context":     {"ses_a", "*"},
		"a context of no digest": {"ses_a", "ctx"},
	} {
		grant, err := natsgrant.CatchupSession(caller.sid, caller.ctx)
		require.Error(t, err, name)
		require.Zero(t, grant, name)
	}
}

func TestNoGrantOfASessionReachesAStore(t *testing.T) {
	t.Parallel()
	session, err := natsgrant.Session("ses_a")
	require.NoError(t, err)
	for name, grant := range map[string]natsgrant.Permissions{
		"Session()":        session,
		"SessionPattern()": natsgrant.SessionPattern(),
		"HeldSession()":    natsgrant.HeldSession(),
		"CatchupSession()": catchupSession(t),
	} {
		require.NotEmpty(t, grant.Publish, name)
		require.Empty(t, reachesAStore(grant), "%s publishes on a subject that a store keeps", name)
	}

	own, err := native.PresenceKeySubject("ses_a", "a1")
	require.NoError(t, err)
	grant := catchupSession(t)
	grant.Publish = append(grant.Publish, own)
	require.Equal(t, []string{own}, reachesAStore(grant), "control: a session that writes its own presence")
}
