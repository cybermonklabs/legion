//go:build natslive

package presence_test

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/presence"
)

func TestReadSessionUnderTheKVReadGrant(t *testing.T) {
	read := natsgrant.KVRead(native.PresenceBucket)
	infoOnly := slices.DeleteFunc(slices.Clone(read), func(entry string) bool { return strings.Contains(entry, ".STREAM.MSG.GET.") })
	readerSeed, readerKey := testnats.User(t)
	stopperSeed, stopperKey := testnats.User(t)
	infoOnlySeed, infoOnlyKey := testnats.User(t)
	r := startRig(t,
		testnats.StaticUser{NKey: readerKey, Publish: read, Subscribe: inbox},
		testnats.StaticUser{NKey: stopperKey, Publish: append(slices.Clone(read), "$KV."+native.PresenceBucket+".>"), Subscribe: inbox},
		testnats.StaticUser{NKey: infoOnlyKey, Publish: infoOnly, Subscribe: inbox},
	)
	ctx := testnats.Context(t)
	reader, errs := r.connect(t, readerSeed)

	type write struct {
		before, after time.Time
		entry         presence.PresenceEntry
	}
	var writes []write
	for _, v := range sessionVectors(t, "ses_a") {
		record := v.record(t)
		before := time.Now()
		revision, err := presence.Write(ctx, r.conn, "ses_a", record)
		require.NoError(t, err)
		writes = append(writes, write{before: before, after: time.Now(), entry: presence.PresenceEntry{
			ClientInstanceID: record.ClientInstanceID, InstanceMissing: record.InstanceMissing(), Revision: revision, Record: &record,
		}})
	}
	require.Len(t, writes, 3, "ses_a's vectors hold two instances and a client with no instance id")

	t.Run("a session with no entry reads absent", func(t *testing.T) {
		session, err := readGranted(t, reader, errs, "ses_absent")
		require.NoError(t, err)
		require.Equal(t, "ses_absent", session.SessionID)
		require.False(t, session.Present)
		require.Empty(t, session.Entries)
	})

	t.Run("a present session reads each instance's entry", func(t *testing.T) {
		session, err := readGranted(t, reader, errs, "ses_a")
		require.NoError(t, err)
		require.Equal(t, "ses_a", session.SessionID)
		require.True(t, session.Present)
		require.Len(t, session.Entries, len(writes))
		for i, entry := range session.Entries {
			w := writes[i]
			require.False(t, entry.StoredAt.Before(w.before) || entry.StoredAt.After(w.after),
				"entry %+v: stored at %s, not between %s and %s, the moments around its write", entry, entry.StoredAt, w.before, w.after)
			entry.StoredAt = time.Time{}
			require.Equal(t, w.entry, entry, "the entries in the order the bucket stored them")
		}
	})

	t.Run("a starting member that answers before the leader hides no entry", func(t *testing.T) {
		member := testnats.StartStartingMember(t, r.cluster.Servers[0].URL(), presenceStream)
		var lists atomic.Int32
		member.Answers(func(ofSubjects bool) bool { return ofSubjects && lists.Add(1) == 1 })
		conn := testnats.Connect(t, member.URL())
		t.Cleanup(conn.Close)
		js, err := jetstream.New(conn, testnats.RequestTimeout(t))
		require.NoError(t, err)
		session, err := presence.ReadSession(ctx, js, "ses_a")
		require.NoError(t, err)
		require.NotZero(t, lists.Load(), "the read's first list of the session's keys did not go to the member")
		require.Len(t, session.Entries, len(writes), "the member holds no session, and the leader holds each instance of ses_a")
		for i, entry := range session.Entries {
			entry.StoredAt = time.Time{}
			require.Equal(t, writes[i].entry, entry)
		}
	})

	t.Run("a session id at the native session-id bound reads its entry, and one a byte past it is refused", func(t *testing.T) {
		sid := "ses_" + strings.Repeat("b", native.NativeSessionIDMaxBytes-len("ses_"))
		first, _, _ := instanceVectors(t)
		record := first.record(t)
		record.SessionID = sid
		revision, err := presence.Write(ctx, r.conn, sid, record)
		require.NoError(t, err)
		session, err := readGranted(t, reader, errs, sid)
		require.NoError(t, err, "the read of a session id of %d bytes", len(sid))
		require.True(t, session.Present)
		require.Len(t, session.Entries, 1)
		require.Equal(t, revision, session.Entries[0].Revision)
		_, err = readGranted(t, reader, errs, sid+"b")
		var refused *presence.Refused
		require.ErrorAs(t, err, &refused, "the read of a session id of %d bytes", len(sid)+1)
	})

	t.Run("a delete or purge marker is no entry", func(t *testing.T) {
		first, second, _ := instanceVectors(t)
		for _, sid := range []string{"ses_deleted", "ses_purged"} {
			for _, v := range []presenceVector{first, second} {
				record := v.record(t)
				record.SessionID = sid
				_, err := presence.Write(ctx, r.conn, sid, record)
				require.NoError(t, err)
			}
		}
		firstKey, err := native.PresenceKey("ses_deleted", first.record(t).ClientInstanceID)
		require.NoError(t, err)
		require.NoError(t, r.kv.Delete(ctx, firstKey))
		for _, v := range []presenceVector{first, second} {
			key, err := native.PresenceKey("ses_purged", v.record(t).ClientInstanceID)
			require.NoError(t, err)
			require.NoError(t, r.kv.Purge(ctx, key))
		}
		deleted, err := readGranted(t, reader, errs, "ses_deleted")
		require.NoError(t, err)
		require.Len(t, deleted.Entries, 1, "the session's deleted key reads as an entry")
		require.Equal(t, second.record(t).ClientInstanceID, deleted.Entries[0].ClientInstanceID)
		purged, err := readGranted(t, reader, errs, "ses_purged")
		require.NoError(t, err)
		require.False(t, purged.Present, "the session's purged keys read as entries: %+v", purged.Entries)
	})

	t.Run("a subject delete marker is no entry", func(t *testing.T) {
		const sid = "ses_marked"
		first, second, _ := instanceVectors(t)
		for _, v := range []presenceVector{first, second} {
			record := v.record(t)
			record.SessionID = sid
			_, err := presence.Write(ctx, r.conn, sid, record)
			require.NoError(t, err)
		}
		firstKey, err := native.PresenceKey(sid, first.record(t).ClientInstanceID)
		require.NoError(t, err)
		_, err = r.js.PublishMsg(ctx, &natsgo.Msg{
			Subject: "$KV." + native.PresenceBucket + "." + firstKey,
			Header:  natsgo.Header{jetstream.MarkerReasonHeader: []string{"MaxAge"}},
		})
		require.NoError(t, err)
		session, err := readGranted(t, reader, errs, sid)
		require.NoError(t, err)
		require.Len(t, session.Entries, 1, "the marker reads as an entry: %+v", session.Entries)
		require.Equal(t, second.record(t).ClientInstanceID, session.Entries[0].ClientInstanceID)
	})

	t.Run("a session whose one key a stop deleted reads absent", func(t *testing.T) {
		const sid = "ses_stopped"
		first, _, _ := instanceVectors(t)
		record := first.record(t)
		record.SessionID = sid
		_, err := presence.Write(ctx, r.conn, sid, record)
		require.NoError(t, err)
		stopper, stopperErrs := r.connect(t, stopperSeed)
		session, err := readGranted(t, stopper, stopperErrs, sid)
		require.NoError(t, err)
		require.Len(t, session.Entries, 1)
		entry := session.Entries[0]
		outcome, err := presence.StopIf(ctx, stopper, sid, presence.StopConditions{
			ClientInstanceID: entry.ClientInstanceID, Revision: entry.Revision, EndedAt: entry.StoredAt,
		})
		require.NoError(t, err)
		require.Equal(t, presence.StopOutcome{Result: presence.Stopped}, outcome)
		stopped, err := readGranted(t, reader, errs, sid)
		require.NoError(t, err)
		require.False(t, stopped.Present, "the stop's delete reads as an entry: %+v", stopped.Entries)
	})

	t.Run("a later page whose request fails is an outage", func(t *testing.T) {
		first, _, _ := instanceVectors(t)
		session, err := standInRead(t, "ses_a", infoPage(2, 0, 1, "n1", first.Key))
		var outage *presence.Outage
		require.ErrorAs(t, err, &outage, "the read whose second page drew no responder answered %+v", session)
		require.ErrorIs(t, err, natsgo.ErrNoResponders)
	})

	t.Run("a page that names no leader is an outage", func(t *testing.T) {
		first, _, _ := instanceVectors(t)
		session, err := standInRead(t, "ses_a", atEachAsk(infoPage(1, 0, subjectsPerPage, "", first.Key))...)
		var outage *presence.Outage
		require.ErrorAs(t, err, &outage, "the read of a page that names no leader answered %+v", session)
		require.Contains(t, err.Error(), "names no leader")
	})

	t.Run("a later page that names no leader is an outage", func(t *testing.T) {
		first, second, _ := instanceVectors(t)
		session, err := standInRead(t, "ses_a", slices.Concat(
			[]string{infoPage(2, 0, 1, "n1", first.Key)},
			atEachAsk(infoPage(2, 1, 1, "", second.Key)),
		)...)
		var outage *presence.Outage
		require.ErrorAs(t, err, &outage, "the read whose second page names no leader answered %+v", session)
		require.Contains(t, err.Error(), "names no leader")
	})

	t.Run("an enumeration short of its total is an outage", func(t *testing.T) {
		first, second, _ := instanceVectors(t)
		session, err := standInRead(t, "ses_a",
			infoPage(3, 0, 2, "n1", first.Key, second.Key),
			infoPage(3, 2, 2, "n1", first.Key),
		)
		var outage *presence.Outage
		require.ErrorAs(t, err, &outage, "the read of an enumeration short of its total answered %+v", session)
		require.Contains(t, err.Error(), "named 2 distinct subjects of the 3")
	})

	t.Run("a page that holds fewer subjects than its limit and the rest of the total is an outage", func(t *testing.T) {
		first, _, _ := instanceVectors(t)
		session, err := standInRead(t, "ses_a", infoPage(3, 0, 2, "n1", first.Key))
		var outage *presence.Outage
		require.ErrorAs(t, err, &outage, "the read of a page short of its limit answered %+v", session)
		require.Contains(t, err.Error(), "a page of at most 2, holds 1")
	})

	t.Run("an enumeration whose total shrinks between pages is an outage", func(t *testing.T) {
		first, second, _ := instanceVectors(t)
		session, err := standInRead(t, "ses_a",
			infoPage(3, 0, 2, "n1", first.Key, second.Key),
			infoPage(2, 2, 2, "n1"),
		)
		var outage *presence.Outage
		require.ErrorAs(t, err, &outage, "the read of an enumeration whose total shrank answered %+v", session)
		require.Contains(t, err.Error(), "counted 3 subjects, then 2")
	})

	t.Run("pages read while the stream stored and removed a message are an outage", func(t *testing.T) {
		keys := make([]string, 4)
		for i, id := range []string{"a", "b", "c", "d"} {
			key, err := native.PresenceKey("ses_a", id)
			require.NoError(t, err)
			keys[i] = key
		}
		require.True(t, slices.IsSorted(keys))
		before, after := streamState{Messages: 3, LastSeq: 10}, streamState{Messages: 3, LastSeq: 11}
		for name, pages := range map[string][]string{
			"the second page shows the change": {
				infoPageIn(before, 3, 0, 2, "n1", keys[0], keys[1]),
				infoPageIn(after, 3, 2, 2, "n1", keys[3]),
				infoPageIn(after, 0, 0, 0, "n1"),
			},
			"only an answer after the last page shows the change": {
				infoPageIn(before, 3, 0, 2, "n1", keys[0], keys[1]),
				infoPageIn(before, 3, 2, 2, "n1", keys[3]),
				infoPageIn(after, 0, 0, 0, "n1"),
			},
		} {
			t.Run(name, func(t *testing.T) {
				session, err := standInRead(t, "ses_a", pages...)
				var outage *presence.Outage
				require.ErrorAs(t, err, &outage, "the read of shifted pages answered %+v", session)
				require.Contains(t, err.Error(), "a page may have shifted")
			})
		}
	})

	t.Run("an answer to another question is an outage and not an absent session", func(t *testing.T) {
		first, _, _ := instanceVectors(t)
		ofAnother, err := native.PresenceKey("ses_another", "a")
		require.NoError(t, err)
		held := infoPage(1, 0, subjectsPerPage, "n1", first.Key)
		for name, row := range map[string]struct{ page, message string }{
			"a page about another stream":   {page: infoPageOf("KV_another", streamState{}, 0, 0, subjectsPerPage, "n1")},
			"the error of another request":  {page: `{"type":"io.nats.jetstream.api.v1.stream_msg_get_response","error":{"code":404,"err_code":10059,"description":"stream not found"}}`},
			"a message of another stream":   {page: held, message: "notifications.agent.ses_a"},
			"the record of another session": {page: held, message: "$KV." + native.PresenceBucket + "." + ofAnother},
			"a page of another session":     {page: infoPage(1, 0, subjectsPerPage, "n1", ofAnother), message: "$KV." + native.PresenceBucket + "." + ofAnother},
		} {
			t.Run(name, func(t *testing.T) {
				s := startStandIn(t)
				s.servePages(t, atEachAsk(row.page)...)
				s.serveLeaderGets(t, func(string) storedMessage { return storedMessage{subject: row.message, sequence: 7} })
				session, err := presence.ReadSession(testnats.Context(t), s.client, "ses_a")
				var outage *presence.Outage
				require.ErrorAs(t, err, &outage, "the read answered %+v", session)
				require.ErrorIs(t, err, bus.ErrOtherAnswer)
			})
		}
	})

	t.Run("an unanswered read is an outage beside a refusal of another request of the stream", func(t *testing.T) {
		s := startStandIn(t)
		asked := make(chan struct{}, 1)
		_, err := s.api.Subscribe("$JS.API.STREAM.INFO."+presenceStream, func(*natsgo.Msg) {
			select {
			case asked <- struct{}{}:
			default:
			}
		})
		require.NoError(t, err)
		require.NoError(t, s.api.FlushWithContext(ctx))
		first, _, _ := instanceVectors(t)
		directGet := "$JS.API.DIRECT.GET." + presenceStream + ".$KV." + native.PresenceBucket + "." + first.Key
		err = refusedRequest(t, s.errs, `Publish to "`+directGet+`"`, func(ctx context.Context) error {
			go func() {
				select {
				case <-asked:
					_ = s.client.Conn().Publish(directGet, nil)
				case <-ctx.Done():
				}
			}()
			_, err := presence.ReadSession(ctx, s.client, "ses_a")
			return err
		})
		var outage *presence.Outage
		require.ErrorAs(t, err, &outage)
		require.ErrorIs(t, err, context.Canceled)
	})

	t.Run("a key that is no presence key is passed over", func(t *testing.T) {
		const sid = "ses_odd"
		first, _, _ := instanceVectors(t)
		_, err := r.kv.Put(ctx, sid+".YR", []byte(first.Value))
		require.NoError(t, err)
		_, err = r.js.Publish(ctx, "$KV."+native.PresenceBucket+"."+sid+".>", []byte(first.Value))
		require.NoError(t, err)
		record := first.record(t)
		record.SessionID = sid
		revision, err := presence.Write(ctx, r.conn, sid, record)
		require.NoError(t, err)
		session, err := readGranted(t, reader, errs, sid)
		require.NoError(t, err)
		require.Len(t, session.Entries, 1, "the read answered %+v", session.Entries)
		require.Equal(t, record.ClientInstanceID, session.Entries[0].ClientInstanceID)
		require.Equal(t, revision, session.Entries[0].Revision)
	})

	t.Run("the grant puts and deletes no key", func(t *testing.T) {
		kv, err := reader.KeyValue(ctx, native.PresenceBucket)
		require.NoError(t, err)
		first, _, _ := instanceVectors(t)
		subject := `Publish to "$KV.` + native.PresenceBucket + "." + first.Key + `"`
		err = refusedRequest(t, errs, subject, func(ctx context.Context) error {
			_, err := kv.Put(ctx, first.Key, []byte(first.Value))
			return err
		})
		require.Error(t, err)
		err = refusedRequest(t, errs, subject, func(ctx context.Context) error { return kv.Delete(ctx, first.Key) })
		require.Error(t, err)
		session, err := readGranted(t, reader, errs, "ses_a")
		require.NoError(t, err)
		require.Len(t, session.Entries, len(writes), "the refused writes changed the session's presence")
		require.Equal(t, writes[0].entry.Revision, session.Entries[0].Revision)
	})

	t.Run("control: a grant of the stream info alone has its read refused", func(t *testing.T) {
		require.Len(t, infoOnly, len(read)-1, "KVRead holds one stream message get")
		js, infoOnlyErrs := r.connect(t, infoOnlySeed)
		err := refusedRequest(t, infoOnlyErrs, `Publish to "$JS.API.STREAM.MSG.GET.KV_`+native.PresenceBucket+`"`, func(ctx context.Context) error {
			_, err := presence.ReadSession(ctx, js, "ses_a")
			return err
		})
		var refused *presence.Refused
		require.ErrorAs(t, err, &refused)
		require.Contains(t, err.Error(), `Publish to "$JS.API.STREAM.MSG.GET.KV_`+native.PresenceBucket+`"`)
	})

	t.Run("a read on a closed connection is an outage", func(t *testing.T) {
		js, _ := r.connect(t, readerSeed)
		js.Conn().Close()
		_, err := presence.ReadSession(ctx, js, "ses_a")
		var outage *presence.Outage
		require.ErrorAs(t, err, &outage)
	})
}

// One member has no Raft node yet: it names itself as the leader and holds nothing. The other had a write error
// and knows no leader: it answers the first asking of each question.
func TestReadSessionBesideAMemberThatDoesNotLead(t *testing.T) {
	r := startRigOnOneServer(t)
	written := r.write(t, "ses_a", "p1")

	t.Run("one that is still starting hides no session", func(t *testing.T) {
		member := testnats.StartStartingMember(t, r.url, presenceStream)
		js, _ := connectJetStream(t, member.URL(), "")
		member.Answers(func(bool) bool { return true })
		session, err := presence.ReadSession(testnats.Context(t), js, "ses_a")
		var outage *presence.Outage
		require.ErrorAs(t, err, &outage, "the read answered %+v", session)
		require.ErrorIs(t, err, bus.ErrNotFromLeader)
	})

	t.Run("one that knows no leader stops no read", func(t *testing.T) {
		js, _ := connectJetStream(t, testnats.StartLeaderlessMember(t, r.url, presenceStream).URL(), "")
		session, err := presence.ReadSession(testnats.Context(t), js, "ses_a")
		require.NoError(t, err)
		require.Len(t, session.Entries, 1)
		require.Equal(t, written.Revision, session.Entries[0].Revision)
	})
}

func TestAnAnswerOfAnotherCopyHidesNoSession(t *testing.T) {
	const copied = "test.another-copy"
	r := startRigOnOneServer(t)
	r.write(t, "ses_a", "p1")
	relay := testnats.StartUnansweredRelayOn(t, r.url, "$JS.API.STREAM.INFO."+presenceStream)
	conn := testnats.Connect(t, r.url)
	t.Cleanup(conn.Close)
	_, err := conn.Subscribe(copied, func(m *natsgo.Msg) {
		_ = m.Respond([]byte(`{"type":"io.nats.jetstream.api.v1.stream_info_response","config":{"name":"` + presenceStream + `","num_replicas":3},"state":{},"cluster":{"leader":"other","leader_since":"2026-01-01T00:00:00Z","replicas":[{"name":"other","current":true}]}}`))
	})
	require.NoError(t, err)
	require.NoError(t, conn.Flush())
	relay.Misdirect(0, math.MaxInt, copied)
	js, _ := connectJetStream(t, relay.URL(), "")
	session, err := presence.ReadSession(testnats.Context(t), js, "ses_a")
	var outage *presence.Outage
	require.ErrorAs(t, err, &outage, "the read answered %+v", session)
	require.ErrorContains(t, err, "is not the stream's leader")
}

func TestReadSessionRefusesACrossedAnswer(t *testing.T) {
	r := startRigOnOneServer(t)
	const get, info, empty = "$JS.API.STREAM.MSG.GET.", "$JS.API.STREAM.INFO.", "EMPTY"
	testnats.CreateStreamOn(t, r.conn, natsgo.StreamConfig{Name: empty, Subjects: []string{"empty.>"}})
	r.write(t, "ses_other", "p1")
	written := r.write(t, "ses_asked", "p1")
	for name, row := range map[string]struct{ api, other string }{
		"a record of another session":         {get, ""},
		"a page of another session's keys":    {info, ""},
		"an empty page of a stream beside it": {info, empty},
	} {
		for others, refused := range map[int]bool{1: false, 2: true} {
			t.Run(fmt.Sprintf("%s, %d", name, others), func(t *testing.T) {
				left := others
				relay := testnats.StartPublishRewriteRelayOn(t, r.url, row.api+presenceStream, func(request []byte) ([]byte, error) {
					if row.other != "" || left == 0 {
						return request, nil
					}
					left--
					return bytes.Replace(request, []byte("ses_asked"), []byte("ses_other"), 1), nil
				})
				if row.other != "" {
					relay.Misdirect(0, others, row.api+row.other)
				}
				js, _ := connectJetStream(t, relay.URL(), "")
				session, err := presence.ReadSession(testnats.Context(t), js, "ses_asked")
				if refused {
					var outage *presence.Outage
					require.ErrorAs(t, err, &outage, "the read answered %+v", session)
					require.ErrorIs(t, err, bus.ErrOtherAnswer)
				} else {
					require.NoError(t, err)
					require.Len(t, session.Entries, 1)
					require.Equal(t, written.Revision, session.Entries[0].Revision)
				}
				require.Equal(t, 2, relay.Sent())
			})
		}
	}
}

func TestReadSessionReadsALiveKeyPastAFirstPageOfDeleteMarkers(t *testing.T) {
	r := startDispatchWithBucket(t)
	ctx := testnats.Context(t)
	const sid = "ses_paged"
	first, _, _ := instanceVectors(t)
	_, err := presence.Write(ctx, r.conn, "ses_a", first.record(t))
	require.NoError(t, err)
	record := first.record(t)
	record.SessionID = sid
	record.ClientInstanceID = "zzzz"
	live, err := record.Key()
	require.NoError(t, err)
	markerKey := func(i int) string { return fmt.Sprintf("%s.A%06d", sid, i) }
	require.Greater(t, live, markerKey(subjectsPerPage-1), "the live key sorts past every marker")
	started := time.Now()
	r.deleteMarkers(t, subjectsPerPage, markerKey)
	revision, err := presence.Write(ctx, r.conn, sid, record)
	require.NoError(t, err)
	t.Logf("%d delete markers and the live key %s written in %s", subjectsPerPage, live, time.Since(started))
	read := time.Now()
	session, err := readGranted(t, r.dispatch, r.errs, sid)
	require.NoError(t, err)
	t.Logf("read in %s", time.Since(read))
	require.True(t, session.Present, "the live key past the first page of %d subjects reads as absent", subjectsPerPage)
	require.Len(t, session.Entries, 1)
	require.Equal(t, "zzzz", session.Entries[0].ClientInstanceID)
	require.Equal(t, revision, session.Entries[0].Revision)
}
