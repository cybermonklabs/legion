//go:build natslive

package presence_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/presence"
)

func TestReadServiceRecordUnderTheKVReadGrant(t *testing.T) {
	t.Parallel()
	seed, key := testnats.User(t)
	r := startRig(t, testnats.StaticUser{NKey: key, Publish: natsgrant.KVRead(native.PresenceBucket), Subscribe: inbox})
	reader, errs := r.connect(t, seed)
	read := func(t *testing.T) (record presence.ServiceRecord, err error) {
		t.Helper()
		err = granted(t, errs, "the read of the service's record", func(ctx context.Context) error {
			record, err = presence.ReadServiceRecord(ctx, reader)
			return err
		})
		return record, err
	}
	put := func(t *testing.T, value []byte) time.Time {
		t.Helper()
		revision, err := r.kv.Put(testnats.Context(t), native.ReadServiceKey, value)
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

	t.Run("a deleted record reads as none", func(t *testing.T) {
		require.NoError(t, r.kv.Delete(testnats.Context(t), native.ReadServiceKey))
		record, err := read(t)
		require.NoError(t, err)
		require.Zero(t, record)
	})
}

func TestAnAbsenceIsKnownOnlyWhileTheServiceWrites(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, time.December, 27, 23, 30, 0, 0, time.UTC)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	for _, row := range []struct {
		name   string
		record presence.ServiceRecord
		known  bool
	}{
		{"no record", presence.ServiceRecord{}, false},
		{"written now, since the live window", presence.ServiceRecord{StoredAt: now, Since: ago(300 * time.Second)}, true},
		{"written now, since a moment less", presence.ServiceRecord{StoredAt: now, Since: ago(300*time.Second - time.Nanosecond)}, false},
		{"last written 90 seconds ago", presence.ServiceRecord{StoredAt: ago(90 * time.Second), Since: ago(time.Hour)}, true},
		{"last written a moment longer ago", presence.ServiceRecord{StoredAt: ago(90*time.Second + time.Nanosecond), Since: ago(time.Hour)}, false},
		{"the first record after a break", presence.ServiceRecord{StoredAt: ago(time.Second), Since: ago(time.Second)}, false},
	} {
		if known := row.record.AbsenceKnown(now); known != row.known {
			t.Errorf("%s: an absence is known: %t, want %t", row.name, known, row.known)
		}
	}
}
