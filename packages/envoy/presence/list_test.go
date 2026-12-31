//go:build natslive

package presence_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/presence"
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
		"Nats-Last-Sequence": []string{"0"},
	})
	store("ses_empty_status", nil, natsgo.Header{"Status": []string{"503"}})

	r.write(t, "ses_stopped", "process-1")
	r.stop(t, "ses_stopped", "process-1")
	store("ses_expired", nil, natsgo.Header{jetstream.MarkerReasonHeader: []string{"MaxAge"}})
	r.write(t, "ses_half_stopped", "process-1")
	r.stop(t, "ses_half_stopped", "process-1")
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
		return func(subjects []string) []*natsgo.Msg { return []*natsgo.Msg{directMessage(subjects[0], 1), status} }
	}
	losing := func(lost func(answer []*natsgo.Msg) (from, to int)) directAnswer {
		return func(subjects []string) []*natsgo.Msg {
			answer := everyMessage(subjects)
			from, to := lost(answer)
			return slices.Delete(answer, from, to)
		}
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
		"an end that leaves records unsent":         {messageThen(endOfBatch(3, 1, 4)), `"3" unsent`},
		"a message whose stored time does not read": {messageThen(&natsgo.Msg{Header: natsgo.Header{"Nats-Stream": []string{presenceStream}, "Nats-Subject": []string{"$KV.x"}, "Nats-Sequence": []string{"8"}, "Nats-Last-Sequence": []string{"1"}}}), "Nats-Time-Stamp"},
		"its first message lost":                    {losing(func([]*natsgo.Msg) (int, int) { return 0, 1 }), "lost"},
		"a message of its middle lost":              {losing(func(answer []*natsgo.Msg) (int, int) { return len(answer) / 2, len(answer)/2 + 1 }), "lost"},
		"its last message lost":                     {losing(func(answer []*natsgo.Msg) (int, int) { return len(answer) - 2, len(answer) - 1 }), "lost"},
		"every message lost but its end":            {losing(func(answer []*natsgo.Msg) (int, int) { return 0, len(answer) - 1 }), "lost"},
	} {
		t.Run("a second request answered with "+name+" is an outage", func(t *testing.T) {
			s := startStandIn(t)
			s.serve(t, page, page)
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

	noResults := only(directStatus("404", "No Results", nil))
	t.Run("a request whose keys have all left since the list reads the rest", func(t *testing.T) {
		s := startStandIn(t)
		var left atomic.Int64
		answered := s.serveDirectGets(t, func(subjects []string) []*natsgo.Msg {
			left.Store(int64(len(subjects)))
			return noResults(subjects)
		}, everyMessage)
		_, err := s.api.Subscribe("$JS.API.STREAM.INFO."+presenceStream, func(m *natsgo.Msg) {
			_ = m.Respond([]byte(infoPage(fleet-int(left.Load()), 0, subjectsPerPage, "n1", keys[left.Load():]...)))
		})
		require.NoError(t, err)
		require.NoError(t, s.api.FlushWithContext(testnats.Context(t)))
		sessions, err := presence.ListSessions(testnats.Context(t), s.client, time.Now())
		require.NoError(t, err)
		testwait.Receive(t, "the list to ask for the rest", answered)
		require.NotZero(t, left.Load())
		require.Equal(t, ids[left.Load():], sessionIDs(sessions))
	})

	t.Run("a key that the server's own answer leaves out has left", func(t *testing.T) {
		s := startStandIn(t)
		rest := infoPage(fleet-1, 0, subjectsPerPage, "n1", keys[1:]...)
		s.serve(t, page, rest, rest)
		s.serveDirectGets(t, func(subjects []string) []*natsgo.Msg { return everyMessage(subjects[1:]) }, everyMessage)
		sessions, err := presence.ListSessions(testnats.Context(t), s.client, time.Now())
		require.NoError(t, err)
		require.Equal(t, ids[1:], sessionIDs(sessions))
	})
}

func TestAListWaitsForACopyThatHoldsWhatTheKeyListCounted(t *testing.T) {
	const listedTo = 40
	ids := []string{"ses_1", "ses_2", "ses_3"}
	keys := make([]string, len(ids))
	for i, id := range ids {
		key, err := native.PresenceKey(id, "process-1")
		require.NoError(t, err)
		keys[i] = key
	}
	page := infoPageIn(streamState{Messages: uint64(len(ids)), LastSeq: listedTo}, len(ids), 0, subjectsPerPage, "n1", keys...)
	behind := func(subjects []string) []*natsgo.Msg { return everyMessageUpTo(listedTo - 1)(subjects[1:]) }
	noResults := func([]string) []*natsgo.Msg { return []*natsgo.Msg{directStatus("404", "No Results", nil)} }
	current := everyMessageUpTo(listedTo)
	oneShort := func(subjects []string) []*natsgo.Msg { return current(subjects[1:]) }

	for name, answers := range map[string][]directAnswer{
		"a copy at the list's sequence is not asked again":          {current, behind},
		"a copy past the list's sequence is not asked again":        {everyMessageUpTo(listedTo + 1), behind},
		"a copy behind the list is asked again":                     {behind, behind, current},
		"a copy that holds none of the listed keys is asked again":  {noResults, current},
		"a copy that holds none and then too few is asked for more": {noResults, behind, noResults, current},
		"a copy that holds all but one listed key is asked again":   {oneShort, oneShort, current},
	} {
		t.Run(name, func(t *testing.T) {
			s := startStandIn(t)
			s.serve(t, page, page, page)
			s.serveDirectGets(t, answers...)
			sessions, err := presence.ListSessions(testnats.Context(t), s.client, time.Now())
			require.NoError(t, err)
			require.Equal(t, ids, sessionIDs(sessions))
		})
	}

	for name, answer := range map[string]directAnswer{
		"a copy that stays behind":                            behind,
		"a copy that goes on holding none of the listed keys": noResults,
		"a copy that goes on holding all but one listed key":  oneShort,
	} {
		t.Run(name+" is an outage once the caller's time ends", func(t *testing.T) {
			s := startStandIn(t)
			s.serve(t, slices.Repeat([]string{page}, 50)...)
			asked := s.serveDirectGets(t, answer, answer, answer)
			ctx, cancel := context.WithCancel(testnats.Context(t))
			defer cancel()
			go func() {
				select {
				case <-asked:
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
	}
}

func TestAListWhoseConnectionIsReplacedInABatchIsAnOutage(t *testing.T) {
	const fleet = 30
	s := startStandIn(t)
	keys := make([]string, fleet)
	for i := range keys {
		key, err := native.PresenceKey(fmt.Sprintf("ses_%02d", i), "process-1")
		require.NoError(t, err)
		keys[i] = key
	}
	page := infoPage(fleet, 0, subjectsPerPage, "n1", keys...)
	s.serve(t, page, page)
	requests := make(chan *natsgo.Msg, 1)
	_, err := s.api.ChanSubscribe(directGet, requests)
	require.NoError(t, err)
	ctx := testnats.Context(t)
	require.NoError(t, s.api.FlushWithContext(ctx))
	proxy := testnats.StartProxy(t, s.url)
	client, _ := connectJetStream(t, proxy.URL(), s.seed, func(o *natsgo.Options) error {
		o.AllowReconnect, o.MaxReconnect, o.ReconnectWait, o.ReconnectJitter = true, -1, 10*time.Millisecond, 0
		return nil
	})

	type answer struct {
		sessions []presence.SessionPresence
		err      error
	}
	listed := make(chan answer, 1)
	go func() {
		sessions, err := presence.ListSessions(ctx, client, time.Now())
		listed <- answer{sessions, err}
	}()
	request := testwait.Receive(t, "the list's request for the records", requests)
	var asked readRequest
	require.NoError(t, json.Unmarshal(request.Data, &asked))
	batch := everyMessage(asked.MultiLast)
	send := func(messages []*natsgo.Msg) {
		t.Helper()
		for _, message := range messages {
			require.NoError(t, request.RespondMsg(message))
		}
		require.NoError(t, s.api.FlushWithContext(ctx))
	}
	send(batch[:fleet/3])
	proxy.Cut()
	testnats.AwaitNoSubscription(t, s.api, request.Reply)
	send(batch[fleet/3 : 2*fleet/3])
	proxy.Restore()
	testwait.Eventually(t, "the list's connection to subscribe its inbox again", func() bool {
		return len(testnats.Subscriptions(t, s.api, request.Reply)) > 0
	})
	send(batch[2*fleet/3:])

	got := testwait.Receive(t, "the list to end", listed)
	var outage *presence.Outage
	require.ErrorAs(t, got.err, &outage, "the list answered %d of %d sessions", len(got.sessions), fleet)
	require.ErrorContains(t, got.err, "lost")
	require.Nil(t, got.sessions)
}

func TestAKeyThatLeavesBetweenTheListAndTheReadIsNoError(t *testing.T) {
	r := startDispatchWithBucket(t)
	for _, id := range []string{"ses_a", "ses_b", "ses_c"} {
		r.write(t, id, "process-1")
	}
	ctx := testnats.Context(t)
	stream, err := r.js.Stream(ctx, presenceStream)
	require.NoError(t, err)
	proxy := testnats.StartProxy(t, r.url)
	reader, _ := connectJetStream(t, proxy.URL(), r.seed)
	for _, tc := range []struct {
		name  string
		purge []jetstream.StreamPurgeOpt
		want  []string
	}{
		{"one key", []jetstream.StreamPurgeOpt{jetstream.WithPurgeSubject(processMessage(t, "ses_b", "process-1").Subject)}, []string{"ses_a", "ses_c"}},
		{"every key", nil, []string{}},
	} {
		held := proxy.Withhold(directGet, "")
		t.Cleanup(held.Release)
		listed := make(chan error, 1)
		var sessions []presence.SessionPresence
		go func() {
			var err error
			sessions, err = presence.ListSessions(ctx, reader, time.Now())
			listed <- err
		}()
		testwait.Receive(t, "the list's request for the records", held.Held())
		require.NoError(t, stream.Purge(ctx, tc.purge...))
		held.Release()
		require.NoError(t, testwait.Receive(t, "the list to end", listed), "%s left", tc.name)
		require.Equal(t, tc.want, sessionIDs(sessions), "%s left", tc.name)
	}
}
