//go:build natslive

package presence_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
)

func TestReadSessionsAnswersEachNamedSessionUnderDispatchsGrant(t *testing.T) {
	r := startDispatchWithBucket(t)
	two := []presence.PresenceEntry{r.write(t, "ses_two", "process-1"), r.write(t, "ses_two", "process-2")}
	missing := []presence.PresenceEntry{r.write(t, "ses_missing", "")}
	r.write(t, "ses_stopped", "process-1")
	r.stop(t, "ses_stopped")
	r.write(t, "ses_unasked", "process-1")

	asked := []string{"ses_two", "ses_missing", "ses_stopped"}
	for len(asked) < listenerwire.MaxSessionQueryIDs {
		asked = append(asked, fmt.Sprintf("ses_none_%d", len(asked)))
	}
	want := map[string]presence.SessionPresence{}
	for _, sid := range asked {
		want[sid] = presence.SessionPresence{SessionID: sid, Entries: []presence.PresenceEntry{}}
	}
	want["ses_two"] = presence.SessionPresence{SessionID: "ses_two", Present: true, Entries: two}
	want["ses_missing"] = presence.SessionPresence{SessionID: "ses_missing", Present: true, Entries: missing}

	requests := r.watchRequests(t)
	sessions, err := r.readSessions(t, asked...)
	require.NoError(t, err)
	made := requests()
	for _, session := range sessions {
		for i := range session.Entries {
			require.WithinDuration(t, time.Now(), session.Entries[i].StoredAt, time.Hour)
			session.Entries[i].StoredAt = time.Time{}
		}
	}
	require.Equal(t, want, sessions)

	keys := "$KV." + native.PresenceBucket + "."
	var listed []string
	for _, request := range made {
		named := request.SubjectsFilter
		switch request.subject {
		case "$JS.API.STREAM.INFO." + presenceStream:
			sid, ok := strings.CutSuffix(strings.TrimPrefix(named, keys), ".*")
			require.True(t, ok, "a list of keys asked for %q", named)
			listed = append(listed, sid)
		case "$JS.API.STREAM.MSG.GET." + presenceStream:
			named = request.LastBySubject
		default:
			t.Fatalf("the read made a request on %s", request.subject)
		}
		sid, _, _ := strings.Cut(strings.TrimPrefix(named, keys), ".")
		require.Contains(t, asked, sid, "a request on %s asked for %q, which names no session of the read", request.subject, named)
	}
	require.ElementsMatch(t, asked, listed, "the sessions whose keys the read listed")
}

func TestAListedKeyWithNoReadableRecordIsAbsentOnlyWhereItLeft(t *testing.T) {
	first, second, _ := instanceVectors(t)
	unread := "$KV." + native.PresenceBucket + "." + first.Key
	both := infoPage(2, 0, subjectsPerPage, "n1", first.Key, second.Key)
	for name, read := range map[string]func(ctx context.Context, s *standIn) (presence.SessionPresence, error){
		"ReadSession": func(ctx context.Context, s *standIn) (presence.SessionPresence, error) {
			return presence.ReadSession(ctx, s.client, "ses_a")
		},
		"ReadSessions": func(ctx context.Context, s *standIn) (presence.SessionPresence, error) {
			sessions, err := presence.ReadSessions(ctx, s.client, []string{"ses_a"})
			if err != nil {
				require.Nil(t, sessions, "a read that failed answered sessions")
			}
			return sessions["ses_a"], err
		},
	} {
		t.Run(name+" of a key that left between the two reads", func(t *testing.T) {
			s := startStandIn(t)
			s.unreadable = []string{unread}
			s.serve(t, both, infoPage(1, 0, subjectsPerPage, "n1", second.Key))
			session, err := read(testnats.Context(t), s)
			require.NoError(t, err)
			require.True(t, session.Present)
			require.Len(t, session.Entries, 1, "the read answered %+v", session.Entries)
			require.Equal(t, second.record(t).ClientInstanceID, session.Entries[0].ClientInstanceID)
		})
		t.Run(name+" of a session whose one key left between the two reads", func(t *testing.T) {
			s := startStandIn(t)
			s.unreadable = []string{unread}
			s.serve(t, infoPage(1, 0, subjectsPerPage, "n1", first.Key), infoPage(0, 0, subjectsPerPage, "n1"))
			session, err := read(testnats.Context(t), s)
			require.NoError(t, err)
			require.Equal(t, "ses_a", session.SessionID)
			require.False(t, session.Present, "the read answered %+v", session.Entries)
		})
		t.Run(name+" of a key that is still listed", func(t *testing.T) {
			s := startStandIn(t)
			s.unreadable = []string{unread}
			s.serve(t, both, both)
			session, err := read(testnats.Context(t), s)
			var outage *presence.Outage
			require.ErrorAs(t, err, &outage, "the read answered %+v", session)
			require.ErrorIs(t, err, natsgo.ErrMsgNotFound)
			require.ErrorContains(t, err, first.Key)
		})
		t.Run(name+" of a key whose second listing fails", func(t *testing.T) {
			s := startStandIn(t)
			s.unreadable = []string{unread}
			s.serve(t, both)
			session, err := read(testnats.Context(t), s)
			var outage *presence.Outage
			require.ErrorAs(t, err, &outage, "the read answered %+v", session)
			require.ErrorIs(t, err, natsgo.ErrNoResponders)
		})
	}
}

func TestReadSessionsAnswersNoSessionWhereOneCannotBeRead(t *testing.T) {
	s := startStandIn(t)
	_, err := s.api.Subscribe("$JS.API.STREAM.INFO."+presenceStream, func(m *natsgo.Msg) {
		var request readRequest
		_ = json.Unmarshal(m.Data, &request)
		answer := infoPage(0, 0, subjectsPerPage, "n1")
		if strings.Contains(request.SubjectsFilter, ".ses_unreadable.") {
			answer = `{"type":"io.nats.jetstream.api.v1.stream_info_response","error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`
		}
		_ = m.Respond([]byte(answer))
	})
	require.NoError(t, err)
	require.NoError(t, s.api.FlushWithContext(testnats.Context(t)))
	readable := []string{"ses_1", "ses_2"}
	sessions, err := presence.ReadSessions(testnats.Context(t), s.client, readable)
	require.NoError(t, err)
	require.Len(t, sessions, len(readable))
	sessions, err = presence.ReadSessions(testnats.Context(t), s.client, slices.Insert(readable, 1, "ses_unreadable"))
	var outage *presence.Outage
	require.ErrorAs(t, err, &outage)
	require.ErrorContains(t, err, "ses_unreadable")
	require.Nil(t, sessions)
}

func TestAMissingBucketIsRefusedAndNeverAbsent(t *testing.T) {
	r := startDispatch(t)
	requireMissing := func(t *testing.T, err error) {
		t.Helper()
		var refused *presence.Refused
		require.ErrorAs(t, err, &refused)
		require.ErrorContains(t, err, "stream not found")
	}
	t.Run("ReadSession", func(t *testing.T) {
		_, err := readGranted(t, r.dispatch, r.errs, "ses_a")
		requireMissing(t, err)
	})
	t.Run("ReadSessions", func(t *testing.T) {
		sessions, err := r.readSessions(t, "ses_a", "ses_b")
		requireMissing(t, err)
		require.Nil(t, sessions)
	})
	t.Run("ListSessions", func(t *testing.T) {
		sessions, err := r.listSessions(t, time.Now())
		requireMissing(t, err)
		require.Nil(t, sessions)
	})
}
