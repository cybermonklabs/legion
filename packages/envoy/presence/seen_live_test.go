//go:build natslive

package presence_test

import (
	"errors"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/presence"
)

func TestAnEndedProcessWasLastSeenAtItsEnd(t *testing.T) {
	t.Parallel()
	r := startRigOnOneServer(t)
	const sid = "ses_a"
	read := func() presence.Seen {
		t.Helper()
		seen, err := presence.ReadSeen(testnats.Context(t), r.js, sid)
		require.NoError(t, err)
		require.Equal(t, sid, seen.SessionID)
		return seen
	}
	end := func(clientInstanceID string) *natsgo.RawStreamMsg {
		t.Helper()
		require.NoError(t, presence.End(testnats.Context(t), r.conn, sid, clientInstanceID))
		subject, err := native.PresenceKeySubject(sid, clientInstanceID)
		require.NoError(t, err)
		js, err := r.conn.JetStream(testnats.MaxWait(t))
		require.NoError(t, err)
		marker, err := js.GetLastMsg(presenceStream, subject)
		require.NoError(t, err)
		return marker
	}
	never := read()
	require.False(t, never.Present)
	require.True(t, never.Last.IsZero(), "a session that never came was last heard at %s", never.Last)

	r.write(t, sid, "first")
	r.write(t, sid, "second")
	both := read()
	require.Len(t, both.Entries, 2)
	require.True(t, both.Last.Equal(both.Entries[1].StoredAt))

	ended := end("second")
	one := read()
	require.True(t, one.Present)
	require.Len(t, one.Entries, 1)
	require.Equal(t, "first", one.Entries[0].ClientInstanceID)
	require.True(t, one.Last.Equal(ended.Time), "last heard at %s, and the process ended at %s", one.Last, ended.Time)
	require.True(t, one.Last.After(both.Last))

	r.write(t, sid, "first")
	again := read()
	require.True(t, again.Last.Equal(again.Entries[0].StoredAt), "an older marker hides the newer heartbeat")

	ended = end("first")
	gone := read()
	require.False(t, gone.Present)
	require.Empty(t, gone.Entries)
	require.True(t, gone.Last.Equal(ended.Time))
}

func TestASessionThatChangesItsProcessWhileItsLastTimeIsReadIsPresent(t *testing.T) {
	t.Parallel()
	first, second, _ := instanceVectors(t)
	s := startStandIn(t)
	s.serveLeaderGets(t, func(subject string) storedMessage {
		if strings.HasSuffix(subject, first.Key) {
			return storedMessage{sequence: 3, marker: true}
		}
		return storedMessage{sequence: 2}
	})
	s.servePages(t,
		infoPageIn(streamState{Messages: 1, LastSeq: 1}, 1, 0, subjectsPerPage, "n1", first.Key),
		infoPageIn(streamState{Messages: 2, LastSeq: 3}, 2, 0, subjectsPerPage, "n1", first.Key, second.Key),
	)
	seen, err := presence.ReadSeen(testnats.Context(t), s.client, "ses_a")
	require.NoError(t, err)
	require.True(t, seen.Present, "the process that came during the reading is missing")
	require.Len(t, seen.Entries, 1)
	require.EqualValues(t, 2, seen.Entries[0].Revision)
}

func TestTheLastTimeOfASessionWithAnUnreadableProcessIsUnknown(t *testing.T) {
	t.Parallel()
	first, second, _ := instanceVectors(t)
	s := startStandIn(t)
	s.unreadable = []string{"$KV." + native.PresenceBucket + "." + second.Key}
	page := infoPageIn(streamState{Messages: 2, LastSeq: 9}, 2, 0, subjectsPerPage, "n1", first.Key, second.Key)
	s.serve(t, page, page)
	seen, err := presence.ReadSeen(testnats.Context(t), s.client, "ses_a")
	var outage *presence.Outage
	require.True(t, errors.As(err, &outage), "the read answered %+v and %v", seen, err)
	require.ErrorIs(t, err, natsgo.ErrMsgNotFound)
	require.Zero(t, seen)
}

func TestTheLastTimeOfWhatIsNoSessionIsRefused(t *testing.T) {
	t.Parallel()
	s := startStandIn(t)
	_, err := presence.ReadSeen(testnats.Context(t), s.client, "ses_*")
	var refused *presence.Refused
	require.ErrorAs(t, err, &refused)
}
