//go:build natslive

package presence_test

import (
	"context"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/presence"
)

func TestStopIfOutcomesUnderTheKVReadGrant(t *testing.T) {
	t.Parallel()
	read := natsgrant.KVRead(native.PresenceBucket)
	daemonSeed, daemonKey := testnats.User(t)
	readOnlySeed, readOnlyKey := testnats.User(t)
	r := startRig(t,
		testnats.StaticUser{NKey: daemonKey, Publish: append(slices.Clone(read), "$KV."+native.PresenceBucket+".>"), Subscribe: inbox},
		testnats.StaticUser{NKey: readOnlyKey, Publish: read, Subscribe: inbox},
	)
	ctx := testnats.Context(t)
	daemon, daemonErrs := r.connect(t, daemonSeed)
	first, second, missing := instanceVectors(t)

	write := func(t *testing.T, sid string, v presenceVector) uint64 {
		t.Helper()
		record := v.record(t)
		record.SessionID = sid
		revision, err := presence.Write(ctx, r.conn, sid, record)
		require.NoError(t, err)
		return revision
	}
	readOn := func(t *testing.T, sid string) presence.SessionPresence {
		t.Helper()
		session, err := readGranted(t, daemon, daemonErrs, sid)
		require.NoError(t, err)
		return session
	}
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
		err = refusedRequest(t, errs, `Publish to "$KV.`+native.PresenceBucket+"."+key+`"`, func(ctx context.Context) error {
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

func TestAStopThatTheStreamDidNotAnswerIsAnOutageAndNotANewerWrite(t *testing.T) {
	first, _, _ := instanceVectors(t)
	for name, row := range map[string]struct{ answer, says string }{
		"its lookup failed": {testnats.LookupFailedAnswer, testnats.LookupFailed},
		"another stream refused it": {
			`{"error":{"code":400,"err_code":10071,"description":"wrong last sequence: 8"},"stream":"KV_another","seq":0}`, "KV_another",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := startStandIn(t)
			s.serve(t, infoPage(1, 0, subjectsPerPage, "n1", first.Key))
			testnats.RespondOn(t, s.api, "$KV."+native.PresenceBucket+"."+first.Key, row.answer)
			outcome, err := presence.StopIf(testnats.Context(t), s.client, "ses_a", presence.StopConditions{
				ClientInstanceID: first.record(t).ClientInstanceID, Revision: 7, EndedAt: time.Now().Add(time.Minute),
			})
			var outage *presence.Outage
			require.ErrorAs(t, err, &outage, "the stop answered %+v", outcome)
			require.ErrorContains(t, err, row.says)
			require.Zero(t, outcome)
		})
	}
}

func TestStopIfNeedsTheStoppedProcessesOwnRecordAlone(t *testing.T) {
	first, second, _ := instanceVectors(t)
	both := infoPage(2, 0, subjectsPerPage, "n1", first.Key, second.Key)
	onlyFirst := infoPage(1, 0, subjectsPerPage, "n1", first.Key)
	stopSecond := func(t *testing.T, unreadable []presenceVector, pages ...string) (presence.StopOutcome, error) {
		t.Helper()
		s := startStandIn(t)
		for _, v := range unreadable {
			s.unreadable = append(s.unreadable, "$KV."+native.PresenceBucket+"."+v.Key)
		}
		_, err := s.api.Subscribe("$KV."+native.PresenceBucket+"."+second.Key, func(m *natsgo.Msg) {
			_ = m.Respond([]byte(`{"stream":"` + presenceStream + `","seq":8}`))
		})
		require.NoError(t, err)
		s.serve(t, pages...)
		return presence.StopIf(testnats.Context(t), s.client, "ses_a", presence.StopConditions{
			ClientInstanceID: second.record(t).ClientInstanceID, Revision: 7, EndedAt: time.Now().Add(time.Minute),
		})
	}
	for name, pages := range map[string][]string{
		"another process's record is listed and cannot be read":       {both, both},
		"another process's record cannot be read and no list answers": {both},
	} {
		t.Run(name, func(t *testing.T) {
			outcome, err := stopSecond(t, []presenceVector{first}, pages...)
			require.NoError(t, err)
			require.Equal(t, presence.StopOutcome{Result: presence.Stopped}, outcome)
		})
	}
	for name, tc := range map[string]struct {
		unreadable []presenceVector
		pages      []string
	}{
		"its own record is listed and cannot be read":                     {[]presenceVector{second}, []string{both, both}},
		"its own record left and another process's record cannot be read": {[]presenceVector{first, second}, []string{both, onlyFirst}},
		"it holds no record and another process's record cannot be read":  {[]presenceVector{first}, []string{onlyFirst, onlyFirst}},
	} {
		t.Run(name, func(t *testing.T) {
			outcome, err := stopSecond(t, tc.unreadable, tc.pages...)
			var outage *presence.Outage
			require.ErrorAs(t, err, &outage, "the stop answered %+v", outcome)
			require.ErrorIs(t, err, natsgo.ErrMsgNotFound)
		})
	}
}
