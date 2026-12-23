package session

import (
	"context"
	"errors"
	"testing"

	natsgo "github.com/nats-io/nats.go"
)

type absentCopyKV struct {
	natsgo.KeyValue
	key string
}

func (kv absentCopyKV) Get(key string) (natsgo.KeyValueEntry, error) {
	if key == kv.key {
		return nil, natsgo.ErrKeyNotFound
	}
	return kv.KeyValue.Get(key)
}

func TestAStopRightAfterARegistrationDeletesTheEntryACopyBehindAnswersAbsent(t *testing.T) {
	t.Parallel()
	const instance = "4f1c2a9e8b7d6c5a4f1c2a9e8b7d6c5a"
	for _, tc := range []struct {
		name       string
		registered bool
		stop       func(*SessionRegistry, string) error
	}{
		{"a conditional stop of a registered session (DeleteIf)", true, conditionalStop(instance)},
		{"an unconditional stop of a registered session (Delete)", true, unconditionalStop},
		{"control: a conditional stop of a session with no entry (DeleteIf)", false, conditionalStop(instance)},
		{"control: an unconditional stop of a session with no entry (Delete)", false, unconditionalStop},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reg := openRegistryForInstanceDelete(t)
			const sessionID = "ses_stop_copy_behind"
			if tc.registered {
				putForInstanceDelete(t, reg, sessionID, instance)
			}
			rebuildWatcher(t, reg, wrappedHandle(reg, absentCopyKV{KeyValue: reg.watcher.KV().Legacy(), key: sessionID}), sessionCache{reg})
			if _, err := reg.watcher.KV().Get(sessionID); !errors.Is(err, natsgo.ErrKeyNotFound) {
				t.Fatalf("a direct get of %s through the copy behind = %v, want %v: the copy answers nothing to correct", sessionID, err, natsgo.ErrKeyNotFound)
			}
			if err := tc.stop(reg, sessionID); err != nil {
				t.Fatalf("stop %s: %v", sessionID, err)
			}
			if _, err := reg.watcher.KV().GetFromLeader(context.Background(), sessionID); !errors.Is(err, natsgo.ErrKeyNotFound) {
				t.Fatalf("the bucket's leader holds %s after its stop (read: %v), want no entry: the entry the copy behind answered absent was kept", sessionID, err)
			}
		})
	}
}

type olderCopyKV struct {
	natsgo.KeyValue
	key   string
	older natsgo.KeyValueEntry
}

func (kv olderCopyKV) Get(key string) (natsgo.KeyValueEntry, error) {
	if key == kv.key {
		return kv.older, nil
	}
	return kv.KeyValue.Get(key)
}

func TestAConditionalStopDeletesTheEntryACopyOneWriteBehindAnswers(t *testing.T) {
	t.Parallel()
	const (
		instance  = "7a2e9c4b1d8f6a3e7a2e9c4b1d8f6a3e"
		sessionID = "ses_stop_copy_one_write_behind"
	)
	for _, tc := range []struct {
		name   string
		behind bool
	}{
		{"the copy answers the registration a heartbeat replaced", true},
		{"control: the copy answers the heartbeat, the entry the leader holds", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reg := openRegistryForInstanceDelete(t)
			putForInstanceDelete(t, reg, sessionID, instance)
			registration, err := reg.watcher.KV().Legacy().Get(sessionID)
			if err != nil {
				t.Fatalf("read %s's registration: %v", sessionID, err)
			}
			putForInstanceDelete(t, reg, sessionID, instance)
			heartbeat, err := reg.watcher.KV().GetFromLeader(context.Background(), sessionID)
			if err != nil || heartbeat.Revision() <= registration.Revision() {
				t.Fatalf("the leader's read of %s after its heartbeat = %v (%v), want a revision past the registration's %d", sessionID, heartbeat, err, registration.Revision())
			}
			answered := map[bool]natsgo.KeyValueEntry{true: registration, false: heartbeat}[tc.behind]
			rebuildWatcher(t, reg, wrappedHandle(reg, olderCopyKV{KeyValue: reg.watcher.KV().Legacy(), key: sessionID, older: answered}), sessionCache{reg})
			if read, err := reg.watcher.KV().Get(sessionID); err != nil || read.Revision() != answered.Revision() {
				t.Fatalf("a direct get of %s through the copy = %v (%v), want revision %d: the copy is not as the row needs it", sessionID, read, err, answered.Revision())
			}
			outcome, err := reg.DeleteIf(context.Background(), sessionID, DeleteConditions{ClientInstanceID: instance})
			if err != nil || outcome != EntryDeleted {
				t.Errorf("DeleteIf(%s) = %s (%v), want %s", sessionID, outcome, err, EntryDeleted)
			}
			if _, err := reg.watcher.KV().GetFromLeader(context.Background(), sessionID); !errors.Is(err, natsgo.ErrKeyNotFound) {
				t.Fatalf("the bucket's leader holds %s after its stop (read: %v), want no entry: the stop kept the entry the copy one write behind answered", sessionID, err)
			}
		})
	}
}

func TestAConditionalStopDeletesItsOwnEntryWhereACopyBehindHoldsAnotherInstances(t *testing.T) {
	t.Parallel()
	const (
		stopping  = "3c8e1a5f9b2d7c4e3c8e1a5f9b2d7c4e"
		other     = "9d4b2f7a1c6e8b3d9d4b2f7a1c6e8b3d"
		sessionID = "ses_stop_copy_other_instance"
	)
	for _, tc := range []struct {
		name   string
		behind bool
	}{
		{"the copy holds the other instance's registration the stopping instance replaced", true},
		{"control: a current copy holds the other instance's registration", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reg := openRegistryForInstanceDelete(t)
			putForInstanceDelete(t, reg, sessionID, other)
			others, err := reg.watcher.KV().Legacy().Get(sessionID)
			if err != nil {
				t.Fatalf("read %s's registration by instance %s: %v", sessionID, other, err)
			}
			if tc.behind {
				putForInstanceDelete(t, reg, sessionID, stopping)
			}
			rebuildWatcher(t, reg, wrappedHandle(reg, olderCopyKV{KeyValue: reg.watcher.KV().Legacy(), key: sessionID, older: others}), sessionCache{reg})
			if read, err := reg.watcher.KV().Get(sessionID); err != nil || read.Revision() != others.Revision() {
				t.Fatalf("a direct get of %s through the copy = %v (%v), want revision %d: the copy is not as the row needs it", sessionID, read, err, others.Revision())
			}
			want := map[bool]DeleteOutcome{true: EntryDeleted, false: EntryKeptForAnotherInstance}[tc.behind]
			outcome, err := reg.DeleteIf(context.Background(), sessionID, DeleteConditions{ClientInstanceID: stopping})
			if err != nil || outcome != want {
				t.Errorf("DeleteIf(%s) for instance %s = %s (%v), want %s", sessionID, stopping, outcome, err, want)
			}
			_, err = reg.watcher.KV().GetFromLeader(context.Background(), sessionID)
			switch {
			case tc.behind && !errors.Is(err, natsgo.ErrKeyNotFound):
				t.Fatalf("the bucket's leader holds %s after its stop (read: %v), want no entry: the stop kept the stopping instance's entry on the copy's record of another instance", sessionID, err)
			case !tc.behind && err != nil:
				t.Fatalf("the bucket's leader read of %s after the stop = %v, want the other instance's registration kept", sessionID, err)
			}
		})
	}
}

func conditionalStop(instance string) func(*SessionRegistry, string) error {
	return func(reg *SessionRegistry, sessionID string) error {
		outcome, err := reg.DeleteIf(context.Background(), sessionID, DeleteConditions{ClientInstanceID: instance})
		if err != nil {
			return err
		}
		if outcome != EntryDeleted {
			return errors.New("DeleteIf answered " + outcome.String() + ", want " + EntryDeleted.String())
		}
		return nil
	}
}

func unconditionalStop(reg *SessionRegistry, sessionID string) error {
	return reg.Delete(context.Background(), sessionID)
}
