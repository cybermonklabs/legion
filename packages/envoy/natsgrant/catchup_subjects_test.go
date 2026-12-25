package natsgrant_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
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

// Dispatch's grant publishes Dispatch's read of a topic's native followers for its own identity
// alone, the subject listenerwire's endpoint builder gives for the machine id in the listener's
// spelling (bus.ListenerSpelling): for a dotted machine id, as a fully qualified host name is, it
// allows the builder's subject and refuses another dotted id's, which a row that writes the id as it
// is, or that allows every identity, would not. Every other grant of grantTable refuses each machine
// id's followers read, and each Dispatch row refuses every id's but its own. A machine id the builder
// refuses gets neither catch-up row, and the builder refuses an identity that holds '*'.
func TestOnlyDispatchsGrantPublishesItsOwnFollowsEndpoint(t *testing.T) {
	t.Parallel()
	const own, other = "dispatch.example.internal", "dispatch-b.example.internal"
	ownSubject, err := listenerwire.CatchupDispatchFollowsSubject(bus.ListenerSpelling(own))
	require.NoError(t, err)
	otherSubject, err := listenerwire.CatchupDispatchFollowsSubject(bus.ListenerSpelling(other))
	require.NoError(t, err)
	require.NotContains(t, ownSubject, own, "the builder's subject writes the dotted id as it is, so it cannot tell a hand-spelled row apart")
	grant := natsgrant.Dispatch(own)
	require.True(t, publishes(grant, ownSubject), "Dispatch(%q) does not publish its own followers read %s", own, ownSubject)
	require.False(t, publishes(grant, otherSubject), "Dispatch(%q) publishes another identity's followers read %s", own, otherSubject)

	ids := []string{"example-host-a", "example-dispatch", "example-hub"}
	for name, grant := range grantTable(t) {
		for _, id := range ids {
			subject, err := listenerwire.CatchupDispatchFollowsSubject(bus.ListenerSpelling(id))
			require.NoError(t, err)
			require.Equal(t, name == "Dispatch("+id+")", publishes(grant, subject), "%s publishing %s", name, subject)
		}
	}

	refused := "dispatch\u00a0example"
	_, err = listenerwire.CatchupDispatchFollowsSubject(bus.ListenerSpelling(refused))
	require.Error(t, err, "the builder takes %q in the listener's spelling", refused)
	for _, entry := range natsgrant.Dispatch(refused).Publish {
		require.False(t, strings.HasPrefix(entry, "envoy.catchup."), "Dispatch(%q), whose identity the builder refuses, holds %q", refused, entry)
	}
	_, err = listenerwire.CatchupDispatchFollowsSubject("a*b")
	require.Error(t, err, "the builder takes an identity that holds *")
}

// No grant of grantTable, in any account, may publish a session's catch-up request: for each of the
// eleven verbs of listenerwire.AllCatchupVerbs, every grant but the ones session users hold, which
// reach catch-up through the session account's import, has a closed publish direction and no publish
// allow entry that collides with envoy.catchup.v1.<verb>.session.>, so a forged request with an
// _R_. reply cannot come from any other account's identity. No grant but the Operator(*) rows may
// publish on the replay's family, envoy.catchup.v1.replay.operator.>, either. The checker itself
// refuses an open direction and an allow entry that reaches either family.
func TestNoGrantPublishesASessionRequestOrTheReplay(t *testing.T) {
	t.Parallel()
	verbs := []listenerwire.CatchupVerb{"tail", "catchup", "inherited", "register", "follow", "unfollow", "retire", "deadletter", "charge", "read", "texts"}
	require.Equal(t, slices.Sorted(slices.Values(verbs)), slices.Sorted(slices.Values(listenerwire.AllCatchupVerbs)), "AllCatchupVerbs is not the eleven session verbs")
	replay := native.CatchupPrefix + listenerwire.CatchupReplayVerb + "." + listenerwire.CatchupOperatorKind + ".>"
	for name, grant := range grantTable(t) {
		if name == "SessionPattern()" || strings.HasPrefix(name, "Session(") {
			continue
		}
		for _, verb := range listenerwire.AllCatchupVerbs {
			require.NoError(t, catchupGrantProblem(name, grant, sessionFamily(verb)))
		}
		if !strings.HasPrefix(name, "Operator(") {
			require.NoError(t, catchupGrantProblem(name, grant, replay))
		}
	}

	unfollow := sessionFamily(listenerwire.CatchupVerbUnfollow)
	for _, row := range []struct {
		entry, family string
		reaches       bool
	}{
		{">", unfollow, true},
		{"envoy.>", unfollow, true},
		{"envoy.catchup.v1.*.session.>", unfollow, true},
		{"envoy.catchup.v1.unfollow.session.ses_a.*", unfollow, true},
		{"envoy.catchup.v1.unfollow.dispatch.*", unfollow, false},
		{"envoy.catchup.v1.read.daemon.*", unfollow, false},
		{"envoy.catchup.v1.replay.operator.*", replay, true},
		{"envoy.catchup.v1.*.operator.>", replay, true},
		{"envoy.catchup.v1.read.>", replay, false},
	} {
		t.Run("control/"+row.entry+" against "+row.family, func(t *testing.T) {
			err := catchupGrantProblem(row.entry, natsgrant.Permissions{Publish: []string{row.entry}, Subscribe: []string{"_INBOX.>"}}, row.family)
			if row.reaches {
				require.ErrorContains(t, err, fmt.Sprintf("publish allow entry %q overlaps %s", row.entry, row.family))
			} else {
				require.NoError(t, err)
			}
		})
	}
	t.Run("control/open publish direction", func(t *testing.T) {
		require.EqualError(t, catchupGrantProblem("open", natsgrant.Permissions{Subscribe: []string{"_INBOX.>"}}, unfollow), "open: open publish direction")
	})
}

// sessionFamily is every subject of verb under the session kind, envoy.catchup.v1.<verb>.session.>.
func sessionFamily(verb listenerwire.CatchupVerb) string {
	return native.CatchupPrefix + string(verb) + ".session.>"
}

// catchupGrantProblem is why grant, of name, may publish a subject of family: an open publish
// direction, or a publish allow entry that collides with family, read as roomGrantProblem reads a
// grant against dispatch.rooms.>. nil when it may publish none.
func catchupGrantProblem(name string, grant natsgrant.Permissions, family string) error {
	if direction, open := natsgrant.OpenDirection(grant); open {
		return fmt.Errorf("%s: open %s direction", name, direction)
	}
	for _, entry := range grant.Publish {
		if natsserver.SubjectsCollide(strings.Fields(entry)[0], family) {
			return fmt.Errorf("%s: publish allow entry %q overlaps %s", name, entry, family)
		}
	}
	return nil
}
