//go:build natslive

package presence_test

import (
	"context"
	"math"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/presence"
)

func TestReadServiceRecordUnderTheKVReadGrant(t *testing.T) {
	t.Parallel()
	seed, key := testnats.User(t)
	r := startRig(t, testnats.StaticUser{NKey: key, Publish: natsgrant.KVRead(native.PresenceBucket), Subscribe: inbox})
	reader, errs := r.connect(t, seed)
	read := func(t *testing.T) (record presence.ServiceRecord, err error) {
		t.Helper()
		err = granted(t, errs, "the read of the service's record", func(ctx context.Context) error {
			record, err = presence.ReadServiceRecord(ctx, reader, native.ReadServiceKey)
			return err
		})
		return record, err
	}
	var revision uint64
	put := func(t *testing.T, value []byte) time.Time {
		t.Helper()
		var err error
		revision, err = r.kv.Put(testnats.Context(t), native.ReadServiceKey, value)
		require.NoError(t, err)
		r.settle(t)
		entry, err := r.kv.Get(testnats.Context(t), native.ReadServiceKey)
		require.NoError(t, err)
		require.Equal(t, revision, entry.Revision())
		return entry.Created()
	}
	encoded := func(t *testing.T, record native.ReadServiceRecord) []byte {
		t.Helper()
		raw, err := native.EncodeReadServiceRecord(record)
		require.NoError(t, err)
		return raw
	}

	t.Run("a missing record reads as none", func(t *testing.T) {
		record, err := read(t)
		require.NoError(t, err)
		require.Zero(t, record)
	})

	t.Run("the first record counts from its stored time", func(t *testing.T) {
		stored := put(t, encoded(t, native.ReadServiceRecord{}))
		record, err := read(t)
		require.NoError(t, err)
		require.True(t, record.StoredAt.Equal(stored) && record.Since.Equal(stored), "%+v, stored at %s", record, stored)
		require.Equal(t, revision, record.Revision)
	})

	since := time.Date(2026, time.December, 27, 23, 30, 0, 123456789, time.UTC)
	t.Run("a record that rests on one of within 90 seconds counts from the time it names", func(t *testing.T) {
		stored := put(t, encoded(t, native.ReadServiceRecord{Since: since, Previous: time.Now().Add(-60 * time.Second)}))
		record, err := read(t)
		require.NoError(t, err)
		require.True(t, record.StoredAt.Equal(stored) && record.Since.Equal(since), "%+v, stored at %s with since %s", record, stored, since)
	})

	t.Run("a late write on a record from before a break counts from its own stored time", func(t *testing.T) {
		stored := put(t, encoded(t, native.ReadServiceRecord{Since: since, Previous: time.Now().Add(-10 * time.Minute)}))
		record, err := read(t)
		require.NoError(t, err)
		require.True(t, record.StoredAt.Equal(stored) && record.Since.Equal(stored), "%+v, stored at %s with since %s", record, stored, since)
		require.False(t, record.AbsenceKnown(stored.Add(time.Second)), "an absence is known right after a break")
	})

	t.Run("a record stored before the one that it names counts from its own stored time, and so does the next", func(t *testing.T) {
		stored := put(t, encoded(t, native.ReadServiceRecord{Since: since, Previous: time.Now().Add(5 * time.Minute)}))
		record, err := read(t)
		require.NoError(t, err)
		require.True(t, record.StoredAt.Equal(stored) && record.Since.Equal(stored), "%+v, stored at %s with since %s", record, stored, since)

		next := put(t, encoded(t, native.ReadServiceRecord{Since: record.Since, Previous: record.StoredAt}))
		record, err = read(t)
		require.NoError(t, err)
		require.True(t, record.StoredAt.Equal(next) && record.Since.Equal(stored), "%+v, stored at %s after %s", record, next, stored)
		require.False(t, record.AbsenceKnown(next), "an absence is known right after the clock went back")
	})

	t.Run("the listeners' record is one of its own", func(t *testing.T) {
		before, err := read(t)
		require.NoError(t, err)
		at, err := r.kv.Put(testnats.Context(t), native.ListenersKey, encoded(t, native.ReadServiceRecord{Since: since, Previous: time.Now()}))
		require.NoError(t, err)
		r.settle(t)
		listeners, err := presence.ReadServiceRecord(testnats.Context(t), reader, native.ListenersKey)
		require.NoError(t, err)
		require.True(t, listeners.Since.Equal(since) && listeners.Revision == at, "%+v, stored at %d with since %s", listeners, at, since)
		after, err := read(t)
		require.NoError(t, err)
		require.Equal(t, before, after, "the listeners' write changed the read service's record")
		session, err := readGranted(t, reader, errs, native.ListenersKey)
		require.NoError(t, err)
		require.False(t, session.Present)
	})

	t.Run("no session's read meets the record", func(t *testing.T) {
		session, err := readGranted(t, reader, errs, native.ReadServiceKey)
		require.NoError(t, err)
		require.False(t, session.Present)
	})

	t.Run("a record that does not decode is refused", func(t *testing.T) {
		put(t, []byte(`{"protocol":2}`))
		record, err := read(t)
		var refused *presence.Refused
		require.ErrorAs(t, err, &refused)
		require.Zero(t, record)
	})

	t.Run("a deleted record reads as none, at the version of its removal", func(t *testing.T) {
		require.NoError(t, r.kv.Delete(testnats.Context(t), native.ReadServiceKey))
		record, err := read(t)
		require.NoError(t, err)
		require.Equal(t, presence.ServiceRecord{Revision: revision + 1}, record)
		require.False(t, record.AbsenceKnown(time.Now()), "an absence is known with no record")
	})
}

func TestAnAnswerWithoutAMessageIsAnOutageOfTheServiceRecord(t *testing.T) {
	t.Parallel()
	conn := testnats.Connect(t, testnats.URL(t))
	const prefix = "no-message"
	testnats.RespondOn(t, conn, prefix+".STREAM.MSG.GET.KV_"+native.PresenceBucket, `{"stream":"KV_OTHER","seq":77}`)
	js, err := jetstream.NewWithAPIPrefix(conn, prefix)
	require.NoError(t, err)
	record, err := presence.ReadServiceRecord(testnats.Context(t), js, native.ReadServiceKey)
	require.ErrorIs(t, err, jetstream.ErrInvalidJetStreamResponse)
	require.Zero(t, record)
}

func TestTheLastServiceRecordIsNeverThatOfAnotherKey(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	conn := testnats.Connect(t, uri)
	testnats.CreateKeyValueOn(t, conn, &natsgo.KeyValueConfig{Bucket: native.PresenceBucket})
	ctx := testnats.Context(t)
	revisions := map[string]uint64{}
	for _, key := range []string{native.ReadServiceKey, native.ListenersKey} {
		revision, err := presence.WriteServiceRecord(ctx, conn, key, presence.ServiceRecord{})
		require.NoError(t, err)
		revisions[key] = revision
	}
	subject := func(key string) string { return directGet + ".$KV." + native.PresenceBucket + "." + key }
	relay := testnats.StartUnansweredRelayOn(t, uri, subject(native.ReadServiceKey))
	misled := testnats.Connect(t, relay.URL())
	record, err := presence.LastServiceRecord(ctx, misled, native.ReadServiceKey)
	require.NoError(t, err)
	require.Equal(t, revisions[native.ReadServiceKey], record.Revision)

	relay.Misdirect(0, math.MaxInt, subject(native.ListenersKey))
	record, err = presence.LastServiceRecord(ctx, misled, native.ReadServiceKey)
	var outage *presence.Outage
	require.ErrorAs(t, err, &outage, "the read answered %+v", record)
	require.ErrorIs(t, err, bus.ErrOtherAnswer)
}
