package store

import (
	"errors"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/kvwatch"
)

type interestCopyBehindKV struct {
	natsgo.KeyValue
	key   string
	older natsgo.KeyValueEntry
}

func (kv interestCopyBehindKV) Get(key string) (natsgo.KeyValueEntry, error) {
	if key != kv.key {
		return kv.KeyValue.Get(key)
	}
	if kv.older == nil {
		return nil, natsgo.ErrKeyNotFound
	}
	return kv.older, nil
}

func TestADeregistrationEmptiesTheRowACopyBehindAnswers(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_interest_copy_behind"
	for _, tc := range []struct {
		name   string
		answer func(first, latest natsgo.KeyValueEntry) natsgo.KeyValueEntry
	}{
		{"a copy that has not applied the subscribe answers the record absent", func(_, _ natsgo.KeyValueEntry) natsgo.KeyValueEntry { return nil }},
		{"a copy one write behind answers the row before the last subscribe", func(first, _ natsgo.KeyValueEntry) natsgo.KeyValueEntry { return first }},
		{"control: a current copy answers the row the bucket holds", func(_, latest natsgo.KeyValueEntry) natsgo.KeyValueEntry { return latest }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			conn, cleanup := connectNATS(t)
			defer cleanup()
			r, bucket := coldRegistry(t, conn)
			putInterest(t, bucket, Interest{SessionID: sessionID, MachineID: "m1", Topics: []string{"notifications.agent." + sessionID}}, r.now)
			first, err := bucket.Get(sessionID)
			if err != nil {
				t.Fatalf("read %s's first row: %v", sessionID, err)
			}
			putInterest(t, bucket, Interest{SessionID: sessionID, MachineID: "m1", Topics: []string{"notifications.agent." + sessionID, "notifications.dispatch.issue.CB-1.>"}}, r.now)
			latest, err := bucket.Get(sessionID)
			if err != nil || latest.Revision() <= first.Revision() {
				t.Fatalf("read %s's latest row = %v (%v), want a revision past the first row's %d", sessionID, latest, err, first.Revision())
			}
			answered := tc.answer(first, latest)
			// The watcher is never started, so the cache stays cold and every read of the row is
			// the bucket's.
			r.watcher = kvwatch.New("interest registry", withTwin(interestCopyBehindKV{KeyValue: bucket, key: sessionID, older: answered}, r.watcher.KV()), interestCache{r})
			read, err := r.watcher.KV().Get(sessionID)
			switch {
			case answered == nil && !errors.Is(err, natsgo.ErrKeyNotFound),
				answered != nil && (err != nil || read.Revision() != answered.Revision()):
				t.Fatalf("a direct get of %s through the copy = %v (%v), want %v: the copy is not as the row needs it", sessionID, read, err, answered)
			}
			if _, err := r.Remove(t.Context(), sessionID, nil, RoleReleaseAuthority{Force: true}, nil); err != nil {
				t.Fatalf("deregister %s: %v", sessionID, err)
			}
			requireRowWithNoTopics(t, bucket, sessionID, "m1", "the deregistration")
		})
	}
}
