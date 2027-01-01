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
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/presence"
)

func TestReadSessionsAnswersEachNamedSessionUnderDispatchsGrant(t *testing.T) {
	r := startDispatchWithBucket(t)
	two := []presence.PresenceEntry{r.write(t, "ses_two", "process-1"), r.write(t, "ses_two", "process-2")}
	missing := []presence.PresenceEntry{r.write(t, "ses_missing", "")}
	r.write(t, "ses_stopped", "process-1")
	r.stop(t, "ses_stopped", "process-1")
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

func TestASessionThatChangesItsProcessDuringAReadIsPresent(t *testing.T) {
	r := startDispatchWithBucket(t)
	ctx := testnats.Context(t)
	stream, err := r.js.Stream(ctx, presenceStream)
	require.NoError(t, err)
	proxy := testnats.StartProxy(t, r.url)
	reader, _ := connectJetStream(t, proxy.URL(), r.seed)
	r.write(t, "ses_steady", "process-0")

	reads := map[string]struct {
		request string
		read    func(sid string) (presence.SessionPresence, error)
	}{
		"ReadSession": {"$JS.API.STREAM.MSG.GET." + presenceStream, func(sid string) (presence.SessionPresence, error) {
			return presence.ReadSession(ctx, reader, sid)
		}},
		"ListSessions": {directGet, func(sid string) (presence.SessionPresence, error) {
			sessions, err := presence.ListSessions(ctx, reader, time.Now())
			if at := slices.Index(sessionIDs(sessions), sid); at >= 0 {
				return sessions[at], err
			}
			return presence.SessionPresence{SessionID: sid}, err
		}},
	}
	ends := map[string]func(t *testing.T, sid, process string){
		"stopped": r.stop,
		"left": func(t *testing.T, sid, process string) {
			require.NoError(t, stream.Purge(ctx, jetstream.WithPurgeSubject(processMessage(t, sid, process).Subject)))
		},
	}
	type answer struct {
		session presence.SessionPresence
		err     error
	}
	const crashed = "process-crashed"
	for name, read := range reads {
		for ended, end := range ends {
			for row, tc := range []struct {
				name      string
				beside    []string
				processes []string
			}{
				{"once", nil, []string{"process-0", "process-1"}},
				{"twice", nil, []string{"process-0", "process-1", "process-2"}},
				{"and back", nil, []string{"process-0", "process-1", "process-0"}},
				{"once beside a crashed process's record", []string{crashed}, []string{"process-0", "process-1"}},
			} {
				t.Run(fmt.Sprintf("%s of a session that changes it %s, the old record %s", name, tc.name, ended), func(t *testing.T) {
					sid := fmt.Sprintf("ses_%s_%s_%d", name, ended, row)
					for _, process := range append(tc.beside, tc.processes[0]) {
						r.write(t, sid, process)
					}
					held := proxy.Withhold(read.request, "")
					t.Cleanup(func() { held.Release() })
					answered := make(chan answer, 1)
					go func() {
						session, err := read.read(sid)
						answered <- answer{session, err}
					}()
					last := len(tc.processes) - 1
					for i := 1; i <= last; i++ {
						testwait.UntilBeforeAnswer(t, "the read's request for the records", "the read", answered, func() (struct{}, bool) {
							select {
							case <-held.Held():
								return struct{}{}, true
							default:
								return struct{}{}, false
							}
						})
						r.write(t, sid, tc.processes[i])
						end(t, sid, tc.processes[i-1])
						current := held
						if i < last {
							held = proxy.Withhold(read.request, "")
						}
						current.Release()
					}
					got := testwait.Receive(t, "the read to end", answered)
					require.NoError(t, got.err)
					processes := []string{}
					for _, entry := range got.session.Entries {
						processes = append(processes, entry.ClientInstanceID)
					}
					require.Equal(t, append(tc.beside, tc.processes[last]), processes, "the processes read of a session whose current one held a record all the time")
				})
			}
		}
	}
}

func TestASessionStoppedBeforeAReadCostsNoOtherList(t *testing.T) {
	const stopped = 400
	r := startDispatchWithBucket(t)
	r.write(t, "ses_live", "process-1")
	r.deleteMarkers(t, stopped, func(i int) string {
		key, err := native.PresenceKey(fmt.Sprintf("ses_stopped_%03d", i), "process-1")
		require.NoError(t, err)
		return key
	})
	const info, get = "$JS.API.STREAM.INFO." + presenceStream, "$JS.API.STREAM.MSG.GET." + presenceStream
	for sid, want := range map[string]struct {
		present  bool
		requests []string
	}{
		"ses_live":        {true, []string{info, get}},
		"ses_stopped_007": {false, []string{info, get}},
		"ses_stopped_399": {false, []string{info, get}},
		"ses_never":       {false, []string{info}},
	} {
		requests := r.watchRequests(t)
		session, err := readGranted(t, r.dispatch, r.errs, sid)
		require.NoError(t, err)
		require.Equal(t, want.present, session.Present, "%s", sid)
		require.Equal(t, want.requests, requestSubjects(requests()), "the requests of the read of %s", sid)
	}
	requests := r.watchRequests(t)
	sessions, err := r.listSessions(t, time.Now())
	require.NoError(t, err)
	require.Equal(t, []string{"ses_live"}, sessionIDs(sessions))
	require.Equal(t, []string{info, directGet}, requestSubjects(requests()), "the requests of a list beside %d stopped sessions", stopped)
}

func TestAReadListsTheKeysAgainWhereAMarkerIsNewerThanItsList(t *testing.T) {
	first, second, _ := instanceVectors(t)
	keys := []string{first.Key, second.Key}
	const newest = 2
	markers := func(subject string) storedMessage {
		return storedMessage{sequence: 1 + slices.Index(keys, strings.TrimPrefix(subject, "$KV."+native.PresenceBucket+".")), marker: true}
	}
	reads := map[string]func(ctx context.Context, s *standIn) (present bool, err error){
		"ReadSession": func(ctx context.Context, s *standIn) (bool, error) {
			session, err := presence.ReadSession(ctx, s.client, "ses_a")
			return session.Present, err
		},
		"ListSessions": func(ctx context.Context, s *standIn) (bool, error) {
			sessions, err := presence.ListSessions(ctx, s.client, time.Now())
			return len(sessions) > 0, err
		},
	}
	onePage := func(lastSeq uint64) []string {
		return []string{infoPageIn(streamState{Messages: 2, LastSeq: lastSeq}, 2, 0, subjectsPerPage, "n1", keys...)}
	}
	twoPages := func(lastSeq uint64) []string {
		state := streamState{Messages: 2, LastSeq: lastSeq}
		return []string{infoPageIn(state, 2, 0, 1, "n1", keys[0]), infoPageIn(state, 2, 1, 1, "n1", keys[1]), infoPageIn(state, 0, 0, 0, "n1")}
	}
	start := func(t *testing.T) *standIn {
		s := startStandIn(t)
		s.serveLeaderGets(t, markers)
		s.serveDirectGets(t, directAnswerOf(newest, markers))
		return s
	}
	for name, read := range reads {
		for of, pages := range map[string][]string{
			"one page, a marker at its last sequence, is not made again":    onePage(newest),
			"one page, a marker past its last sequence, is made again":      append(onePage(newest-1), onePage(newest)...),
			"two pages, a marker at their last sequence, is not made again": twoPages(newest),
			"two pages, a marker past their last sequence, is made again":   append(twoPages(newest-1), twoPages(newest)...),
		} {
			t.Run(name+": a list of "+of, func(t *testing.T) {
				s := start(t)
				s.servePages(t, pages...)
				present, err := read(testnats.Context(t), s)
				require.NoError(t, err)
				require.False(t, present)
				require.EqualValues(t, len(pages), s.served.Load(), "the pages of keys that the read asked for")
			})
		}
		t.Run(name+": a marker past every list ends with the caller's time", func(t *testing.T) {
			s := start(t)
			ctx, cancel := context.WithCancel(testnats.Context(t))
			defer cancel()
			_, err := s.api.Subscribe("$JS.API.STREAM.INFO."+presenceStream, func(m *natsgo.Msg) {
				if s.served.Add(1) == 3 {
					cancel()
				}
				_ = m.Respond([]byte(onePage(newest - 1)[0]))
			})
			require.NoError(t, err)
			require.NoError(t, s.api.FlushWithContext(ctx))
			_, err = read(ctx, s)
			var outage *presence.Outage
			require.ErrorAs(t, err, &outage)
			require.ErrorIs(t, err, context.Canceled)
		})
	}
}

func TestAReadOfAChangedSessionReadsItsOtherKeysAgain(t *testing.T) {
	const before, renewed, stopped = 3, 1001, 1002
	first, second, _ := instanceVectors(t)
	keys := []string{first.Key, second.Key}
	slices.Sort(keys)
	fillers := make([]string, 519)
	for i := range fillers {
		key, err := native.PresenceKey(fmt.Sprintf("ses_0_%03d", i), "process-1")
		require.NoError(t, err)
		fillers[i] = key
	}
	for name, tc := range map[string]struct {
		keys []string
		read func(ctx context.Context, s *standIn) (presence.SessionPresence, error)
	}{
		"ReadSession": {keys, func(ctx context.Context, s *standIn) (presence.SessionPresence, error) {
			return presence.ReadSession(ctx, s.client, "ses_a")
		}},
		"ListSessions": {slices.Concat(fillers, keys), func(ctx context.Context, s *standIn) (presence.SessionPresence, error) {
			sessions, err := presence.ListSessions(ctx, s.client, time.Now())
			require.NoError(t, err)
			require.Len(t, sessions, len(fillers)+1)
			return sessions[len(fillers)], nil
		}},
	} {
		t.Run(name, func(t *testing.T) {
			s := startStandIn(t)
			stored := func(subject string) storedMessage {
				switch key := strings.TrimPrefix(subject, "$KV."+native.PresenceBucket+"."); key {
				case keys[0]:
					if s.served.Load() == 1 {
						return storedMessage{sequence: before}
					}
					return storedMessage{sequence: renewed}
				case keys[1]:
					return storedMessage{sequence: stopped, marker: true}
				default:
					return storedMessage{sequence: 10 + slices.Index(fillers, key)}
				}
			}
			var asked [][]string
			s.serveLeaderGets(t, stored)
			s.serveDirectGets(t, func(subjects []string) []*natsgo.Msg {
				asked = append(asked, subjects)
				return directAnswerOf(stopped, stored)(subjects)
			})
			page := func(lastSeq uint64) string {
				return infoPageIn(streamState{Messages: uint64(len(tc.keys)), LastSeq: lastSeq}, len(tc.keys), 0, subjectsPerPage, "n1", tc.keys...)
			}
			s.servePages(t, page(renewed-1), page(stopped))
			session, err := tc.read(testnats.Context(t), s)
			require.NoError(t, err)
			require.Len(t, session.Entries, 1)
			require.EqualValues(t, renewed, session.Entries[0].Revision, "the record that the other process stored during the read")
			if name == "ListSessions" {
				require.Len(t, asked, 3)
				require.Len(t, asked[1], 1, "one request read both keys of the session, so the first read is not one that a server gives")
				require.Len(t, asked[2], 2, "the keys read again")
			}
		})
	}
}

func requestSubjects(requests []readRequest) []string {
	subjects := make([]string, len(requests))
	for i, request := range requests {
		subjects[i] = request.subject
	}
	return subjects
}
