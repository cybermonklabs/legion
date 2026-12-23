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

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/listenerwire/native/subjectspec"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/presence"
)

// A user whose whole publish grant is natsgrant.KVRead("envoy_presence"), the bucket's stream info
// and its stream message get, reads a session's presence with ReadSession on a three-server
// cluster and changes nothing. That grant holds no consumer and no direct get, so a read through
// either is refused here. Each read follows its writes at once, with no wait for the stream's
// copies, which only a read at the stream's leader is sure to see:
//   - a session with no entry reads absent;
//   - a session with two instances and a client with no instance id reads each one's instance, the
//     revision its write answered and a stored time between the moments around that write;
//   - a key whose last entry is a delete or a purge marker holds no entry, and a session whose one
//     key's last entry is the delete a stopped StopIf wrote reads absent;
//   - a key whose last message is a subject delete marker, which names its reason in
//     Nats-Marker-Reason and no KV-Operation, holds no entry;
//   - a session id at the native session-id bound reads its entry, and one a byte past it is refused;
//   - a key that is no presence key of the session, which no writer through Write makes, is passed
//     over, and the session's own entry is read beside it;
//   - the user's put and delete of a key are each refused naming the key's subject, and the key
//     keeps its entry;
//   - the control, a user holding the stream info alone, has its read refused naming the stream
//     message get;
//   - a read on a closed connection is an outage;
//   - against a stand-in of the stream's JetStream API (standInRead), a later stream info page
//     whose request fails, a page that names no leader, pages that name fewer distinct subjects
//     than the total they count, and pages read while the stream stored and removed a message,
//     which shifts a key past the page that would hold it with the total unchanged, each answer an
//     outage, never a session with fewer keys;
//   - against the stand-in, a read whose stream info goes unanswered is an outage though the same
//     connection draws a permissions violation of another request of the bucket's stream.
func TestReadSessionUnderTheKVReadGrant(t *testing.T) {
	read := natsgrant.KVRead(subjectspec.PresenceBucket)
	infoOnly := slices.DeleteFunc(slices.Clone(read), func(entry string) bool { return strings.Contains(entry, ".STREAM.MSG.GET.") })
	readerSeed, readerKey := testnats.User(t)
	stopperSeed, stopperKey := testnats.User(t)
	infoOnlySeed, infoOnlyKey := testnats.User(t)
	r := startRig(t,
		testnats.StaticUser{NKey: readerKey, Publish: read, Subscribe: inbox},
		testnats.StaticUser{NKey: stopperKey, Publish: append(slices.Clone(read), "$KV."+subjectspec.PresenceBucket+".>"), Subscribe: inbox},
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
			ClientInstanceID: record.ClientInstanceID, InstanceMissing: record.InstanceMissing(), Revision: revision,
		}})
	}
	require.Len(t, writes, 3, "ses_a's vectors hold two instances and a client with no instance id")

	t.Run("a session with no entry reads absent", func(t *testing.T) {
		session, err := readGranted(t, reader, errs, "ses_absent")
		require.NoError(t, err)
		require.False(t, session.Present)
		require.Empty(t, session.Entries)
	})

	t.Run("a present session reads each instance's entry", func(t *testing.T) {
		session, err := readGranted(t, reader, errs, "ses_a")
		require.NoError(t, err)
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

	t.Run("a session id at the native session-id bound reads its entry, and one a byte past it is refused", func(t *testing.T) {
		sid := "ses_" + strings.Repeat("b", subjectspec.NativeSessionIDMaxBytes-len("ses_"))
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
		// A stream with subject delete markers writes one in place of a key's last message that
		// left it, naming why in Nats-Marker-Reason and naming no KV-Operation.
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
			Subject: "$KV." + subjectspec.PresenceBucket + "." + firstKey,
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

	t.Run("a live key past a first page of delete markers is read", func(t *testing.T) {
		const sid = "ses_paged"
		first, _, _ := instanceVectors(t)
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
		session, err := readGranted(t, reader, errs, sid)
		require.NoError(t, err)
		t.Logf("read in %s", time.Since(read))
		require.True(t, session.Present, "the live key past the first page of %d subjects reads as absent", subjectsPerPage)
		require.Len(t, session.Entries, 1)
		require.Equal(t, "zzzz", session.Entries[0].ClientInstanceID)
		require.Equal(t, revision, session.Entries[0].Revision)
	})

	// Failures of the enumeration that a cluster sends only when it is short of a leader or
	// changing under the read, met through a stand-in of the stream's JetStream API
	// (standInRead). Each answers an outage, never a session that holds fewer keys.
	t.Run("a later page whose request fails is an outage", func(t *testing.T) {
		first, _, _ := instanceVectors(t)
		session, err := standInRead(t, "ses_a", infoPage(2, 0, 1, "n1", first.Key))
		var outage *presence.Outage
		require.ErrorAs(t, err, &outage, "the read whose second page drew no responder answered %+v", session)
		require.ErrorIs(t, err, natsgo.ErrNoResponders)
	})

	t.Run("a page that names no leader is an outage", func(t *testing.T) {
		first, _, _ := instanceVectors(t)
		session, err := standInRead(t, "ses_a", infoPage(1, 0, subjectsPerPage, "", first.Key))
		var outage *presence.Outage
		require.ErrorAs(t, err, &outage, "the read of a page that names no leader answered %+v", session)
		require.Contains(t, err.Error(), "names no leader")
	})

	t.Run("a later page that names no leader is an outage", func(t *testing.T) {
		// The first page names its leader; the second, which holds the rest of the total, names
		// none, as a member that answers while the stream has no leader sends it.
		first, second, _ := instanceVectors(t)
		session, err := standInRead(t, "ses_a",
			infoPage(2, 0, 1, "n1", first.Key),
			infoPage(2, 1, 1, "", second.Key),
		)
		var outage *presence.Outage
		require.ErrorAs(t, err, &outage, "the read whose second page names no leader answered %+v", session)
		require.Contains(t, err.Error(), "names no leader")
	})

	t.Run("an enumeration short of its total is an outage", func(t *testing.T) {
		first, second, _ := instanceVectors(t)
		// The second page holds the one subject the rest of the total leaves, and it is a subject
		// the first page named, so the pages name two distinct subjects of the three they count.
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
		// The page counts three subjects and may hold two, yet holds one, as a member answering
		// while the stream changes under the read can send it.
		session, err := standInRead(t, "ses_a", infoPage(3, 0, 2, "n1", first.Key))
		var outage *presence.Outage
		require.ErrorAs(t, err, &outage, "the read of a page short of its limit answered %+v", session)
		require.Contains(t, err.Error(), "a page of at most 2, holds 1")
	})

	t.Run("an enumeration whose total shrinks between pages is an outage", func(t *testing.T) {
		first, second, _ := instanceVectors(t)
		// The first page counts three subjects and holds two; the second counts two, so it holds
		// none past offset 2. A subject that left the stream between the pages moved the rest
		// one place down, and the third subject the first page counted is on no page.
		session, err := standInRead(t, "ses_a",
			infoPage(3, 0, 2, "n1", first.Key, second.Key),
			infoPage(2, 2, 2, "n1"),
		)
		var outage *presence.Outage
		require.ErrorAs(t, err, &outage, "the read of an enumeration whose total shrank answered %+v", session)
		require.Contains(t, err.Error(), "counted 3 subjects, then 2")
	})

	t.Run("pages read while the stream stored and removed a message are an outage", func(t *testing.T) {
		// keys are four presence keys of ses_a, in the order the server pages them. The stream
		// holds the first three when the first page is read; then the first leaves it and the
		// fourth is stored, so the total stays three while the third moves to offset 1, which the
		// second page, from offset 2, passes over. Only the stream's state, each answer's
		// count of messages and last sequence, shows the change: in the second page, or, since
		// the server reads a page's state before its subjects, only in an answer after the last.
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

	t.Run("an unanswered read is an outage beside a refusal of another request of the stream", func(t *testing.T) {
		// The stand-in leaves the read's stream info unanswered. Once it is asked, a direct get of
		// a key, which KVRead does not grant, goes out on the read's connection, so the server's
		// violation names the bucket's stream and no request of the read; the read then ends as its
		// context does.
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
		directGet := "$JS.API.DIRECT.GET." + presenceStream + ".$KV." + subjectspec.PresenceBucket + "." + first.Key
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
		// YR decodes to "a" only by ignoring its padding bits, so no id's encoding is YR, and no
		// writer through Write makes the key.
		const sid = "ses_odd"
		first, _, _ := instanceVectors(t)
		_, err := r.kv.Put(ctx, sid+".YR", []byte(first.Value))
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
		kv, err := reader.KeyValue(ctx, subjectspec.PresenceBucket)
		require.NoError(t, err)
		first, _, _ := instanceVectors(t)
		subject := `Publish to "$KV.` + subjectspec.PresenceBucket + "." + first.Key + `"`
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
		err := refusedRequest(t, infoOnlyErrs, `Publish to "$JS.API.STREAM.MSG.GET.KV_`+subjectspec.PresenceBucket+`"`, func(ctx context.Context) error {
			_, err := presence.ReadSession(ctx, js, "ses_a")
			return err
		})
		var refused *presence.Refused
		require.ErrorAs(t, err, &refused)
		require.Contains(t, err.Error(), `Publish to "$JS.API.STREAM.MSG.GET.KV_`+subjectspec.PresenceBucket+`"`)
	})

	t.Run("a read on a closed connection is an outage", func(t *testing.T) {
		js, _ := r.connect(t, readerSeed)
		js.Conn().Close()
		_, err := presence.ReadSession(ctx, js, "ses_a")
		var outage *presence.Outage
		require.ErrorAs(t, err, &outage)
	})
}
