//go:build natslive

package presence_test

import (
	"context"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/listenerwire/native/subjectspec"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/presence"
)

// StopIf's outcomes for a user holding natsgrant.KVRead("envoy_presence") and the delete of a key
// at a revision (a publish on $KV.envoy_presence.>), the Legion daemon's grant on the bucket, on a
// three-server cluster. Each row stops the presence of an ended process with the conditions the
// daemon's read of it gives (ReadSession), and reads the session again after. Each read follows the
// writes before it at once, with no wait for the stream's copies, as only a read at the stream's
// leader is sure to see them:
//   - the process's entry, stored exactly at the moment it ended, is stopped, and a successor under
//     a new instance id keeps its own entry;
//   - a session with no entry is absent;
//   - a session whose only entry is another instance's, the ended process's own key holding a
//     delete marker, is kept as other_instance;
//   - a relaunch under the same key that registered after the process ended, before the stop's
//     read, is kept as registered_after;
//   - the process's own heartbeat, written after the daemon's read and before the stop, is kept as
//     newer_write: the delete at the revision the read answered is refused, where a delete at any
//     revision would remove the heartbeat;
//   - the control, a user holding KVRead alone, has its stop refused naming the key's subject, and
//     the entry stays;
//   - against a stand-in of the stream's JetStream API (startStandIn), which answers the stop's read
//     with the process's entry and captures no publish, a delete the server answers "no
//     responders" is refused when a stream info then shows the bucket's stream gone, and an outage
//     when it shows the stream standing, as one electing a leader answers no publish either.
func TestStopIfOutcomesUnderTheKVReadGrant(t *testing.T) {
	read := natsgrant.KVRead(subjectspec.PresenceBucket)
	daemonSeed, daemonKey := testnats.User(t)
	readOnlySeed, readOnlyKey := testnats.User(t)
	r := startRig(t,
		testnats.StaticUser{NKey: daemonKey, Publish: append(slices.Clone(read), "$KV."+subjectspec.PresenceBucket+".>"), Subscribe: inbox},
		testnats.StaticUser{NKey: readOnlyKey, Publish: read, Subscribe: inbox},
	)
	ctx := testnats.Context(t)
	daemon, daemonErrs := r.connect(t, daemonSeed)
	first, second, missing := instanceVectors(t)

	// write writes v's record as session sid's presence through the admin and returns the revision
	// the bucket stored it at.
	write := func(t *testing.T, sid string, v presenceVector) uint64 {
		t.Helper()
		record := v.record(t)
		record.SessionID = sid
		revision, err := presence.Write(ctx, r.conn, sid, record)
		require.NoError(t, err)
		return revision
	}
	// readOn is the daemon's read of sid (readGranted), failing the test on an error.
	readOn := func(t *testing.T, sid string) presence.SessionPresence {
		t.Helper()
		session, err := readGranted(t, daemon, daemonErrs, sid)
		require.NoError(t, err)
		return session
	}
	// entryOf is the entry of v's instance that the daemon reads in sid.
	entryOf := func(t *testing.T, sid string, v presenceVector) presence.PresenceEntry {
		t.Helper()
		record := v.record(t)
		session := readOn(t, sid)
		at := slices.IndexFunc(session.Entries, func(e presence.PresenceEntry) bool {
			return e.ClientInstanceID == record.ClientInstanceID && e.InstanceMissing == record.InstanceMissing()
		})
		require.GreaterOrEqual(t, at, 0, "the daemon reads no entry of %s in %s: %+v", record.ClientInstanceID, sid, session.Entries)
		return session.Entries[at]
	}
	// conditions are the stop's conditions for the process of v's instance, from entry.
	conditions := func(t *testing.T, v presenceVector, entry presence.PresenceEntry, endedAt time.Time) presence.StopConditions {
		t.Helper()
		record := v.record(t)
		return presence.StopConditions{ClientInstanceID: record.ClientInstanceID, InstanceMissing: record.InstanceMissing(), Revision: entry.Revision, EndedAt: endedAt}
	}

	t.Run("the ended process's entry is stopped and a successor's stays", func(t *testing.T) {
		const sid = "ses_stopped"
		write(t, sid, first)
		successor := write(t, sid, second)
		entry := entryOf(t, sid, first)
		outcome, err := presence.StopIf(ctx, daemon, sid, conditions(t, first, entry, entry.StoredAt))
		require.NoError(t, err)
		require.Equal(t, presence.StopOutcome{Result: presence.Stopped}, outcome)
		session := readOn(t, sid)
		require.Len(t, session.Entries, 1, "the stop left %+v", session.Entries)
		require.Equal(t, successor, session.Entries[0].Revision, "the successor's entry")
	})

	t.Run("a session with no entry is absent", func(t *testing.T) {
		outcome, err := presence.StopIf(ctx, daemon, "ses_never", presence.StopConditions{
			ClientInstanceID: first.record(t).ClientInstanceID, Revision: 1, EndedAt: time.Now(),
		})
		require.NoError(t, err)
		require.Equal(t, presence.StopOutcome{Result: presence.Absent}, outcome)
	})

	t.Run("another instance's presence is kept", func(t *testing.T) {
		const sid = "ses_other"
		write(t, sid, first)
		entry := entryOf(t, sid, first)
		key, err := native.PresenceKey(sid, first.record(t).ClientInstanceID)
		require.NoError(t, err)
		require.NoError(t, r.kv.Delete(ctx, key), "the ended process's own deregistration")
		other := write(t, sid, second)
		outcome, err := presence.StopIf(ctx, daemon, sid, conditions(t, first, entry, time.Now()))
		require.NoError(t, err)
		require.Equal(t, presence.StopOutcome{Result: presence.Kept, Reason: presence.OtherInstance}, outcome)
		session := readOn(t, sid)
		require.Len(t, session.Entries, 1)
		require.Equal(t, other, session.Entries[0].Revision, "the other instance's entry")
	})

	t.Run("a registration after the end is kept", func(t *testing.T) {
		const sid = "ses_relaunched"
		write(t, sid, missing)
		entry := entryOf(t, sid, missing)
		endedAt := entry.StoredAt
		relaunch := write(t, sid, missing)
		latest := entryOf(t, sid, missing)
		require.Equal(t, relaunch, latest.Revision)
		require.True(t, latest.StoredAt.After(endedAt), "the relaunch was stored at %s, not after the end at %s", latest.StoredAt, endedAt)
		outcome, err := presence.StopIf(ctx, daemon, sid, conditions(t, missing, entry, endedAt))
		require.NoError(t, err)
		require.Equal(t, presence.StopOutcome{Result: presence.Kept, Reason: presence.RegisteredAfter}, outcome)
		require.Equal(t, relaunch, entryOf(t, sid, missing).Revision, "the relaunch's entry")
	})

	t.Run("an entry stored after the end is kept at the revision the conditions name", func(t *testing.T) {
		// The daemon's read answered the relaunch's own entry, so the conditions name its revision,
		// but the process ended a moment before the server stored it: a delete at that revision
		// would remove the relaunch's presence.
		const sid = "ses_late"
		relaunch := write(t, sid, first)
		entry := entryOf(t, sid, first)
		require.Equal(t, relaunch, entry.Revision)
		outcome, err := presence.StopIf(ctx, daemon, sid, conditions(t, first, entry, entry.StoredAt.Add(-time.Nanosecond)))
		require.NoError(t, err)
		require.Equal(t, presence.StopOutcome{Result: presence.Kept, Reason: presence.RegisteredAfter}, outcome)
		session := readOn(t, sid)
		require.Len(t, session.Entries, 1, "the stop removed the relaunch's entry")
		require.Equal(t, relaunch, session.Entries[0].Revision, "the relaunch's entry")
	})

	t.Run("a write between the read and the delete is kept", func(t *testing.T) {
		const sid = "ses_heartbeat"
		write(t, sid, first)
		entry := entryOf(t, sid, first)
		heartbeat := write(t, sid, first)
		endedAt := time.Now()
		outcome, err := presence.StopIf(ctx, daemon, sid, conditions(t, first, entry, endedAt))
		require.NoError(t, err)
		require.Equal(t, presence.StopOutcome{Result: presence.Kept, Reason: presence.NewerWrite}, outcome)
		require.Equal(t, heartbeat, entryOf(t, sid, first).Revision, "the heartbeat's entry")
	})

	t.Run("control: a grant without the delete has its stop refused", func(t *testing.T) {
		const sid = "ses_refused"
		readOnly, errs := r.connect(t, readOnlySeed)
		revision := write(t, sid, first)
		entry := entryOf(t, sid, first)
		key, err := native.PresenceKey(sid, first.record(t).ClientInstanceID)
		require.NoError(t, err)
		stop := conditions(t, first, entry, time.Now())
		err = refusedRequest(t, errs, `Publish to "$KV.`+subjectspec.PresenceBucket+"."+key+`"`, func(ctx context.Context) error {
			_, err := presence.StopIf(ctx, readOnly, sid, stop)
			return err
		})
		var refused *presence.Refused
		require.ErrorAs(t, err, &refused)
		require.Equal(t, revision, entryOf(t, sid, first).Revision, "the refused stop's entry")
	})

	t.Run("a delete no stream answers is refused only once the stream is gone", func(t *testing.T) {
		gone := `{"type":"io.nats.jetstream.api.v1.stream_info_response","error":{"code":404,"err_code":10059,"description":"stream not found"}}`
		standing := infoPage(1, 0, subjectsPerPage, "n1", first.Key)
		// stopOnStandIn is the stop of the process of ses_a's first instance against a stand-in
		// whose stream info answers the read with that key alone and then answers stream, and its
		// error. The stand-in stores each entry at the moment it answers, so the process's end, a
		// minute on, comes after the entry.
		stopOnStandIn := func(t *testing.T, stream string) error {
			t.Helper()
			s := startStandIn(t)
			s.serve(t, infoPage(1, 0, subjectsPerPage, "n1", first.Key), stream)
			stop := presence.StopConditions{ClientInstanceID: first.record(t).ClientInstanceID, Revision: 7, EndedAt: time.Now().Add(time.Minute)}
			_, err := presence.StopIf(ctx, s.client, "ses_a", stop)
			return err
		}
		err := stopOnStandIn(t, gone)
		var refused *presence.Refused
		require.ErrorAs(t, err, &refused, "the delete while the stream is gone")
		require.ErrorIs(t, err, natsgo.ErrNoResponders)
		err = stopOnStandIn(t, standing)
		var outage *presence.Outage
		require.ErrorAs(t, err, &outage, "the delete while the stream stands")
		require.ErrorIs(t, err, natsgo.ErrNoResponders)
	})
}
