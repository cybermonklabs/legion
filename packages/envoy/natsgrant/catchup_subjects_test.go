package natsgrant_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsgrant"
)

// Dispatch's grant publishes Dispatch's removal endpoint for its own identity alone, the subject
// listenerwire's endpoint builder gives for the machine id in the listener's spelling
// (bus.ListenerSpelling): for a dotted machine id, as a fully qualified host name is, it allows
// the builder's subject and refuses another dotted id's, which a row that writes the id as it is,
// or that allows every identity, would not. Every other grant of grantTable refuses each machine
// id's endpoint, and each Dispatch row refuses every id's but its own. A machine id the builder
// refuses gets no catch-up row at all. The builder refuses an identity that holds '*', and the
// reply prefix whose replies Dispatch takes sits under ReplyRoot, which catch-up's answering
// identity publishes in.
func TestOnlyDispatchsGrantPublishesItsOwnUnfollowEndpoint(t *testing.T) {
	t.Parallel()
	const own, other = "dispatch.example.internal", "dispatch-b.example.internal"
	ownSubject, err := listenerwire.CatchupDispatchUnfollowSubject(bus.ListenerSpelling(own))
	require.NoError(t, err)
	otherSubject, err := listenerwire.CatchupDispatchUnfollowSubject(bus.ListenerSpelling(other))
	require.NoError(t, err)
	require.NotContains(t, ownSubject, own, "the builder's subject writes the dotted id as it is, so it cannot tell a hand-spelled row apart")
	grant := natsgrant.Dispatch(own)
	require.True(t, publishes(grant, ownSubject), "Dispatch(%q) does not publish its own endpoint %s", own, ownSubject)
	require.False(t, publishes(grant, otherSubject), "Dispatch(%q) publishes another identity's endpoint %s", own, otherSubject)

	ids := []string{"example-host-a", "example-dispatch", "example-hub"}
	for name, grant := range grantTable(t) {
		for _, id := range ids {
			subject, err := listenerwire.CatchupDispatchUnfollowSubject(bus.ListenerSpelling(id))
			require.NoError(t, err)
			require.Equal(t, name == "Dispatch("+id+")", publishes(grant, subject), "%s publishing %s", name, subject)
		}
	}

	refused := "dispatch\u00a0example"
	_, err = listenerwire.CatchupDispatchUnfollowSubject(bus.ListenerSpelling(refused))
	require.Error(t, err, "the builder takes %q in the listener's spelling", refused)
	for _, entry := range natsgrant.Dispatch(refused).Publish {
		require.False(t, strings.HasPrefix(entry, "envoy.catchup."), "Dispatch(%q), whose identity the builder refuses, holds %q", refused, entry)
	}

	_, err = listenerwire.CatchupDispatchUnfollowSubject("a*b")
	require.Error(t, err, "the builder takes an identity that holds *")
	prefix, err := listenerwire.CatchupDispatchReplyPrefix(bus.ListenerSpelling(own))
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(prefix, natsgrant.ReplyRoot+"."), "Dispatch's reply prefix %s is not under %s", prefix, natsgrant.ReplyRoot)
}
