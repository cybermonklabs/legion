//go:build natslive

package presence_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/presence"
)

const serverMaxResults = 1024

func TestListSessionsReturnsAWholeFleetUnderDispatchsGrant(t *testing.T) {
	const fleet, gone = 2100, 20
	r := startDispatchWithBucket(t)
	var goneIDs, fleetIDs []string
	for i := range gone {
		goneIDs = append(goneIDs, fmt.Sprintf("ses_gone_%02d", i))
	}
	for i := range fleet {
		fleetIDs = append(fleetIDs, fmt.Sprintf("ses_%04d", i))
	}
	r.publishAll(t, gone, func(i int) *natsgo.Msg { return processMessage(t, goneIDs[i], "process-1") })
	r.publishAll(t, fleet, func(i int) *natsgo.Msg { return processMessage(t, fleetIDs[i], "process-1") })

	requests := r.watchRequests(t)
	started := time.Now()
	sessions, err := r.listSessions(t, started)
	took := time.Since(started)
	require.NoError(t, err)
	batches := directGetBatches(t, requests())
	t.Logf("%d sessions listed in %s, their records in %d requests", len(sessions), took, len(batches))
	require.Greater(t, len(batches), 2)
	require.Equal(t, slices.Concat(fleetIDs, goneIDs), sessionIDs(sessions))
	for _, held := range sessions {
		require.Equal(t, session.Live, held.StateAt(started), "%s", held.SessionID)
	}

	storedAt := func(sid string) time.Time {
		return sessions[slices.Index(sessionIDs(sessions), sid)].Entries[0].StoredAt
	}
	now := storedAt(fleetIDs[0]).Add(session.GoneHorizon)
	require.True(t, storedAt(goneIDs[gone-1]).Before(now.Add(-session.GoneHorizon)))
	later, err := r.listSessions(t, now)
	require.NoError(t, err)
	require.Equal(t, fleetIDs, sessionIDs(later), "the sessions listed once the first %d are gone", gone)
	for _, held := range later {
		require.Equal(t, session.Unresponsive, held.StateAt(now), "%s", held.SessionID)
	}
}

func directGetBatches(t *testing.T, requests []readRequest) [][]string {
	t.Helper()
	var batches [][]string
	for _, request := range requests {
		switch request.subject {
		case directGet:
			require.NotEmpty(t, request.MultiLast)
			require.LessOrEqual(t, len(request.MultiLast), serverMaxResults)
			batches = append(batches, request.MultiLast)
		case "$JS.API.STREAM.INFO." + presenceStream:
			require.Equal(t, "$KV."+native.PresenceBucket+".*.*", request.SubjectsFilter)
		default:
			t.Fatalf("the list made a request on %s", request.subject)
		}
	}
	return batches
}

func TestListSessionsJoinsTheProcessesOfASessionAcrossRequests(t *testing.T) {
	const fleet = 600
	r := startDispatchWithBucket(t)
	ids := make([]string, fleet)
	for i := range ids {
		ids[i] = fmt.Sprintf("ses_%04d", i)
	}
	r.publishAll(t, fleet, func(i int) *natsgo.Msg { return processMessage(t, ids[i], "process-1") })
	r.publishAll(t, fleet-1, func(i int) *natsgo.Msg { return processMessage(t, ids[i+1], "process-2") })

	requests := r.watchRequests(t)
	sessions, err := r.listSessions(t, time.Now())
	require.NoError(t, err)
	batches := directGetBatches(t, requests())
	split := ""
	for i := 1; i < len(batches); i++ {
		last, first := batches[i-1][len(batches[i-1])-1], batches[i][0]
		if sid := strings.Split(last, ".")[2]; sid == strings.Split(first, ".")[2] {
			split = sid
		}
	}
	require.NotEmpty(t, split, "no two requests share a session, so the test shows nothing")
	require.Equal(t, ids, sessionIDs(sessions))
	joined := sessions[slices.Index(ids, split)]
	require.Len(t, joined.Entries, 2, "%s", split)
	for i, process := range []string{"process-1", "process-2"} {
		require.Equal(t, process, joined.Entries[i].ClientInstanceID)
		require.NotNil(t, joined.Entries[i].Record)
		require.Equal(t, processRecord(split, process), *joined.Entries[i].Record)
	}
}

func TestListSessionsNamesEachLiveSessionAndNoStoppedOne(t *testing.T) {
	r := startDispatchWithBucket(t)
	ctx := testnats.Context(t)
	none, err := r.listSessions(t, time.Now())
	require.NoError(t, err)
	require.Empty(t, none)

	store := func(sid string, value []byte, header natsgo.Header) {
		t.Helper()
		message := processMessage(t, sid, "process-1")
		message.Data, message.Header = value, header
		_, err := r.js.PublishMsg(ctx, message)
		require.NoError(t, err)
	}
	value := func(sid string) []byte { return processMessage(t, sid, "process-1").Data }

	r.write(t, "ses_live", "process-1")
	r.write(t, "ses_nameless", "")
	store("ses_undecoded", []byte(`{}`), nil)
	store("ses_own_status", value("ses_own_status"), natsgo.Header{
		"Status": []string{"404"}, "Description": []string{"No Results"},
		"Nats-Subject": []string{"$KV." + native.PresenceBucket + ".ses_forged.YQ"}, "Nats-Sequence": []string{"none"}, "Nats-Time-Stamp": []string{"never"},
	})
	store("ses_empty_status", nil, natsgo.Header{"Status": []string{"503"}})

	r.write(t, "ses_stopped", "process-1")
	r.stop(t, "ses_stopped")
	store("ses_expired", nil, natsgo.Header{jetstream.MarkerReasonHeader: []string{"MaxAge"}})
	r.write(t, "ses_half_stopped", "process-1")
	r.stop(t, "ses_half_stopped")
	r.write(t, "ses_half_stopped", "process-2")
	for _, key := range []string{"ses_odd.YR", "ses~odd._"} {
		_, err := r.js.Publish(ctx, "$KV."+native.PresenceBucket+"."+key, value("ses_odd"))
		require.NoError(t, err)
	}

	now := time.Now()
	sessions, err := r.listSessions(t, now)
	require.NoError(t, err)
	require.Equal(t, []string{"ses_empty_status", "ses_half_stopped", "ses_live", "ses_nameless", "ses_own_status", "ses_undecoded"}, sessionIDs(sessions))
	decoded := map[string]bool{}
	for _, listed := range sessions {
		require.Equal(t, session.Live, listed.StateAt(now), "%s", listed.SessionID)
		read, err := readGranted(t, r.dispatch, r.errs, listed.SessionID)
		require.NoError(t, err)
		require.Equal(t, read, listed, "the list and the read of %s", listed.SessionID)
		require.Len(t, listed.Entries, 1)
		decoded[listed.SessionID] = listed.Entries[0].Record != nil
	}
	require.Equal(t, map[string]bool{
		"ses_empty_status": false, "ses_half_stopped": true, "ses_live": true, "ses_nameless": true, "ses_own_status": true, "ses_undecoded": false,
	}, decoded)

	t.Run("a value that does not decode still ages", func(t *testing.T) {
		undecoded := sessions[slices.Index(sessionIDs(sessions), "ses_undecoded")]
		stored := undecoded.Entries[0].StoredAt
		require.Equal(t, session.Unresponsive, undecoded.StateAt(stored.Add(301*time.Second)))
		later, err := r.listSessions(t, stored.Add(3601*time.Second))
		require.NoError(t, err)
		require.NotContains(t, sessionIDs(later), "ses_undecoded")
	})
}

func TestListSessionsReadsSessionIDsAtTheirBound(t *testing.T) {
	const fleet = 600
	r := startDispatchWithBucket(t)
	ids := make([]string, fleet)
	for i := range ids {
		prefix := fmt.Sprintf("ses_%03d_", i)
		ids[i] = prefix + strings.Repeat("b", native.NativeSessionIDMaxBytes-len(prefix))
	}
	process := strings.Repeat("p", native.PresenceClientInstanceIDMaxBytes)
	r.publishAll(t, fleet, func(i int) *natsgo.Msg { return processMessage(t, ids[i], process) })
	var keyBytes int
	for _, id := range ids {
		keyBytes += len(processMessage(t, id, process).Subject)
	}
	require.Greater(t, int64(keyBytes), r.dispatch.Conn().MaxPayload(), "one request can hold every key")
	sessions, err := r.listSessions(t, time.Now())
	require.NoError(t, err)
	require.Equal(t, ids, sessionIDs(sessions))
}

func TestAListWithoutTheDirectGetsGrantIsRefused(t *testing.T) {
	seed, key := testnats.User(t)
	r := startDispatchWithBucket(t, testnats.GrantedUser{Public: key, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: natsgrant.KVRead(native.PresenceBucket)},
		Subscribe: testnats.GrantRules{Allow: inbox},
	}})
	r.write(t, "ses_a", "process-1")
	reader, errs := connectJetStream(t, r.url, seed)
	err := refusedRequest(t, errs, `Publish to "`+directGet+`"`, func(ctx context.Context) error {
		_, err := presence.ListSessions(ctx, reader, time.Now())
		return err
	})
	var refused *presence.Refused
	require.ErrorAs(t, err, &refused)
	require.ErrorContains(t, err, directGet)
}

func TestAListAnswersEverySessionOrAnError(t *testing.T) {
	const fleet = serverMaxResults + 1
	keys := make([]string, fleet)
	ids := make([]string, fleet)
	for i := range keys {
		ids[i] = fmt.Sprintf("ses_%04d", i)
		key, err := native.PresenceKey(ids[i], "process-1")
		require.NoError(t, err)
		keys[i] = key
	}
	page := infoPage(fleet, 0, subjectsPerPage, "n1", keys...)
	messageThen := func(status *natsgo.Msg) directAnswer {
		return func(subjects []string) []*natsgo.Msg { return []*natsgo.Msg{directMessage(subjects[0]), status} }
	}
	only := func(status *natsgo.Msg) directAnswer {
		return func([]string) []*natsgo.Msg { return []*natsgo.Msg{status} }
	}

	for name, tc := range map[string]struct {
		second directAnswer
		names  string
	}{
		"an error":                                  {only(directStatus("500", "store failed", nil)), "500 store failed"},
		"an error after a message":                  {messageThen(directStatus("500", "store failed", nil)), "500 store failed"},
		"404 Message Not Found":                     {only(directStatus("404", "Message Not Found", nil)), "404 Message Not Found"},
		"404 Message Not Found after a message":     {messageThen(directStatus("404", "Message Not Found", nil)), "404 Message Not Found"},
		"404 No Results after a message":            {messageThen(directStatus("404", "No Results", nil)), "404 No Results"},
		"an end that leaves records unsent":         {messageThen(endOfBatch(3)), "3"},
		"a message whose stored time does not read": {messageThen(&natsgo.Msg{Header: natsgo.Header{"Nats-Stream": []string{presenceStream}, "Nats-Subject": []string{"$KV.x"}, "Nats-Sequence": []string{"8"}}}), "Nats-Time-Stamp"},
	} {
		t.Run("a second request answered with "+name+" is an outage", func(t *testing.T) {
			s := startStandIn(t)
			s.serve(t, page)
			s.serveDirectGets(t, everyMessage, tc.second)
			sessions, err := presence.ListSessions(testnats.Context(t), s.client, time.Now())
			var outage *presence.Outage
			require.ErrorAs(t, err, &outage)
			require.ErrorContains(t, err, tc.names)
			require.Nil(t, sessions, "a list that failed answered %d sessions", len(sessions))
		})
	}

	t.Run("a second request whose answer has no end is an outage", func(t *testing.T) {
		s := startStandIn(t)
		s.serve(t, page)
		sent := s.serveDirectGets(t, everyMessage, func(subjects []string) []*natsgo.Msg {
			answer := everyMessage(subjects)
			return answer[:len(answer)-1]
		})
		ctx, cancel := context.WithCancel(testnats.Context(t))
		defer cancel()
		go func() {
			select {
			case <-sent:
				cancel()
			case <-ctx.Done():
			}
		}()
		sessions, err := presence.ListSessions(ctx, s.client, time.Now())
		var outage *presence.Outage
		require.ErrorAs(t, err, &outage)
		require.ErrorIs(t, err, context.Canceled)
		require.Nil(t, sessions, "a list that failed answered %d sessions", len(sessions))
	})

	t.Run("a request that nothing answers is an outage", func(t *testing.T) {
		s := startStandIn(t)
		s.serve(t, page)
		sessions, err := presence.ListSessions(testnats.Context(t), s.client, time.Now())
		var outage *presence.Outage
		require.ErrorAs(t, err, &outage)
		require.ErrorIs(t, err, natsgo.ErrNoResponders)
		require.Nil(t, sessions)
	})

	t.Run("a request whose keys have all left since the list reads the rest", func(t *testing.T) {
		s := startStandIn(t)
		s.serve(t, page)
		var left []string
		s.serveDirectGets(t, func(subjects []string) []*natsgo.Msg {
			left = subjects
			return []*natsgo.Msg{directStatus("404", "No Results", nil)}
		}, everyMessage)
		sessions, err := presence.ListSessions(testnats.Context(t), s.client, time.Now())
		require.NoError(t, err)
		require.NotEmpty(t, left)
		require.Equal(t, ids[len(left):], sessionIDs(sessions))
	})

	t.Run("a key that the answer leaves out has left", func(t *testing.T) {
		s := startStandIn(t)
		s.serve(t, page)
		s.serveDirectGets(t, func(subjects []string) []*natsgo.Msg { return everyMessage(subjects[1:]) }, everyMessage)
		sessions, err := presence.ListSessions(testnats.Context(t), s.client, time.Now())
		require.NoError(t, err)
		require.Equal(t, ids[1:], sessionIDs(sessions))
	})
}
