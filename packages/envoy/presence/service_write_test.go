//go:build natslive

package presence_test

import (
	"context"
	"errors"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/presence"
)

type storageLogin struct {
	rig  *rig
	conn *natsgo.Conn
	errs <-chan error
}

func startStorageLogin(t *testing.T) *storageLogin {
	t.Helper()
	seed, key := testnats.User(t)
	grant := natsgrant.CatchupStore()
	r := startRigOn(t, bucketStream(), testnats.StaticUser{NKey: key, Publish: grant.Publish, Subscribe: grant.Subscribe})
	conn, errs := connectSeed(t, r.cluster.URL(), seed, natsgo.CustomInboxPrefix(natsgrant.CatchupStoreInbox))
	return &storageLogin{rig: r, conn: conn, errs: errs}
}

func (s *storageLogin) last(t *testing.T) (record presence.ServiceRecord) {
	t.Helper()
	require.NoError(t, granted(t, s.errs, "the storage login's read of the service's record", func(ctx context.Context) error {
		var err error
		record, err = presence.LastServiceRecord(ctx, s.conn, native.ReadServiceKey)
		return err
	}))
	return record
}

func (s *storageLogin) write(t *testing.T, last presence.ServiceRecord) (revision uint64, err error) {
	t.Helper()
	err = granted(t, s.errs, "the storage login's write of the service's record", func(ctx context.Context) error {
		revision, err = presence.WriteServiceRecord(ctx, s.conn, native.ReadServiceKey, last)
		return err
	})
	return revision, err
}

func (s *storageLogin) stored(t *testing.T) presence.ServiceRecord {
	t.Helper()
	record, err := presence.ReadServiceRecord(testnats.Context(t), s.rig.js, native.ReadServiceKey)
	require.NoError(t, err)
	s.rig.settle(t)
	return record
}

func TestTheServicesRecordUnderItsStorageGrant(t *testing.T) {
	t.Parallel()
	s := startStorageLogin(t)
	require.Zero(t, s.last(t), "no record is stored yet")

	revision, err := s.write(t, presence.ServiceRecord{})
	require.NoError(t, err)
	first := s.stored(t)
	require.Equal(t, revision, first.Revision)
	require.True(t, first.Since.Equal(first.StoredAt), "the first record counts from its own stored time: %+v", first)
	require.Equal(t, first, s.last(t), "the direct get and the leader's get read one record")

	_, err = s.write(t, first)
	require.NoError(t, err)
	second := s.stored(t)
	require.True(t, second.Since.Equal(first.Since) && second.StoredAt.After(first.StoredAt), "the second record rests on the first: %+v after %+v", second, first)

	_, err = s.write(t, first)
	require.ErrorIs(t, err, jetstream.ErrKeyRevisionMismatch, "a write on a version that another write has replaced")
	require.Equal(t, second, s.stored(t), "the refused write changed the record")

	late := second
	late.StoredAt = late.StoredAt.Add(-10 * time.Minute)
	_, err = s.write(t, late)
	require.NoError(t, err)
	after := s.stored(t)
	require.True(t, after.Since.Equal(after.StoredAt), "a record that rests on one of ten minutes ago counts from its own stored time: %+v", after)

	require.NoError(t, s.rig.kv.Delete(testnats.Context(t), native.ReadServiceKey))
	s.rig.settle(t)
	removed := s.last(t)
	require.Equal(t, presence.ServiceRecord{Revision: after.Revision + 1}, removed)
	_, err = s.write(t, removed)
	require.NoError(t, err)
	again := s.stored(t)
	require.True(t, again.Since.Equal(again.StoredAt), "a record after a removal counts from its own stored time: %+v", again)
}

func TestTheStorageLoginLearnsWhatTheBucketLacks(t *testing.T) {
	t.Parallel()
	s := startStorageLogin(t)
	const readLimit = 3 * time.Second
	until := func(t *testing.T, lacks error) {
		t.Helper()
		testwait.Until(t, "the storage login to learn: "+lacks.Error(), func() (error, bool) {
			ctx, cancel := context.WithTimeout(testnats.Context(t), readLimit)
			defer cancel()
			_, err := presence.LastServiceRecord(ctx, s.conn, native.ReadServiceKey)
			return err, errors.Is(err, lacks)
		})
	}
	require.NoError(t, s.rig.js.DeleteStream(testnats.Context(t), presenceStream))
	until(t, presence.ErrNoBucket)

	stream := bucketStream()
	stream.AllowDirect = false
	s.rig.cluster.CreateStream(t, stream)
	until(t, presence.ErrNoDirectGet)
	info, err := s.rig.js.Stream(testnats.Context(t), presenceStream)
	require.NoError(t, err)
	require.Zero(t, info.CachedInfo().State.LastSeq, "the storage login wrote to learn it")
}

func TestTheStorageLoginAsksThePresencesStreamOnlyForItsStateAndSingleValues(t *testing.T) {
	t.Parallel()
	s := startStorageLogin(t)
	record := instanceRecord(t)
	require.NoError(t, granted(t, s.errs, "the storage login's write of a presence", func(ctx context.Context) error {
		_, err := presence.Write(ctx, s.conn, record.SessionID, record)
		return err
	}))
	js, err := jetstream.New(s.conn, testnats.RequestTimeout(t))
	require.NoError(t, err)
	var session presence.SessionPresence
	require.NoError(t, granted(t, s.errs, "the storage login's read of a presence", func(ctx context.Context) error {
		session, err = presence.ReadSession(ctx, js, record.SessionID)
		return err
	}))
	require.Len(t, session.Entries, 1)
	require.Equal(t, &record, session.Entries[0].Record)

	key, err := native.PresenceKeySubject(record.SessionID, record.ClientInstanceID)
	require.NoError(t, err)
	refused := []string{directGet, directGet + "." + key, "$JS.API.CONSUMER.CREATE." + presenceStream + ".c." + key}
	for _, verb := range []string{"CREATE", "UPDATE", "DELETE", "PURGE", "SNAPSHOT", "RESTORE", "MSG.DELETE", "PEER.REMOVE", "PEER.EVACUATE", "LEADER.STEPDOWN", "CANCEL_MOVE"} {
		refused = append(refused, "$JS.API.STREAM."+verb+"."+presenceStream)
	}
	for _, verb := range []string{"CREATE", "NAMES", "LIST"} {
		refused = append(refused, "$JS.API.CONSUMER."+verb+"."+presenceStream)
	}
	for _, verb := range []string{"DURABLE.CREATE", "INFO", "DELETE", "PAUSE", "MSG.NEXT", "RESET", "UNPIN", "LEADER.STEPDOWN", "PEER.REMOVE", "PEER.EVACUATE"} {
		refused = append(refused, "$JS.API.CONSUMER."+verb+"."+presenceStream+".c")
	}
	for _, subject := range refused {
		require.Error(t, refusedRequest(t, s.errs, `Publish to "`+subject+`"`, func(ctx context.Context) error {
			_, err := s.conn.RequestWithContext(ctx, subject, nil)
			return err
		}))
	}
}

func instanceRecord(t *testing.T) native.Presence {
	t.Helper()
	first, _, _ := instanceVectors(t)
	return first.record(t)
}

func TestTheEndOfAProcessRemovesItsPresenceAlone(t *testing.T) {
	t.Parallel()
	s := startStorageLogin(t)
	first, second, missing := instanceVectors(t)
	for _, v := range []presenceVector{first, second, missing, first} {
		_, err := presence.Write(testnats.Context(t), s.rig.conn, "ses_a", v.record(t))
		require.NoError(t, err)
	}
	end := func(t *testing.T, sid, instance string) {
		t.Helper()
		require.NoError(t, granted(t, s.errs, "the storage login's end of a process", func(ctx context.Context) error {
			return presence.End(ctx, s.conn, sid, instance)
		}))
	}
	end(t, "ses_a", first.record(t).ClientInstanceID)
	session, err := presence.ReadSession(testnats.Context(t), s.rig.js, "ses_a")
	require.NoError(t, err)
	var left []string
	for _, entry := range session.Entries {
		left = append(left, entry.ClientInstanceID)
	}
	require.ElementsMatch(t, []string{second.record(t).ClientInstanceID, ""}, left)

	end(t, "ses_a", first.record(t).ClientInstanceID)
	end(t, "ses_never", "a1")

	_, err = presence.Write(testnats.Context(t), s.rig.conn, "ses_a", first.record(t))
	require.NoError(t, err, "a presence is written again after its end")
	session, err = presence.ReadSession(testnats.Context(t), s.rig.js, "ses_a")
	require.NoError(t, err)
	require.Len(t, session.Entries, 3)
}
