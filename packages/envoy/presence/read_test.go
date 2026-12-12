//go:build natslive

package presence_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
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
//   - a key that is no presence key of the session is refused, not read as some instance's;
//   - the user's put and delete of a key are each refused naming the key's subject, and the key
//     keeps its entry;
//   - the control, a user holding the stream info alone, has its read refused naming the stream
//     message get;
//   - a read on a closed connection is an outage.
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
		revision, err := presence.Write(ctx, r.kv, "ses_a", record)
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

	t.Run("a delete or purge marker is no entry", func(t *testing.T) {
		first, second, _ := instanceVectors(t)
		for _, sid := range []string{"ses_deleted", "ses_purged"} {
			for _, v := range []presenceVector{first, second} {
				record := v.record(t)
				record.SessionID = sid
				_, err := presence.Write(ctx, r.kv, sid, record)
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

	t.Run("a session whose one key a stop deleted reads absent", func(t *testing.T) {
		const sid = "ses_stopped"
		first, _, _ := instanceVectors(t)
		record := first.record(t)
		record.SessionID = sid
		_, err := presence.Write(ctx, r.kv, sid, record)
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

	t.Run("a key that is no presence key is refused", func(t *testing.T) {
		// YR decodes to "a" only by ignoring its padding bits, so no id's encoding is YR.
		first, _, _ := instanceVectors(t)
		_, err := r.kv.Put(ctx, "ses_odd.YR", []byte(first.Value))
		require.NoError(t, err)
		_, err = readGranted(t, reader, errs, "ses_odd")
		var refused *presence.Refused
		require.ErrorAs(t, err, &refused)
		require.Contains(t, err.Error(), "ses_odd.YR")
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
